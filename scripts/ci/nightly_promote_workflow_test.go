package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type promoteWorkflow struct {
	On          map[string]yaml.Node `yaml:"on"`
	Permissions map[string]string    `yaml:"permissions"`
	Jobs        map[string]struct {
		If              string            `yaml:"if"`
		Environment     string            `yaml:"environment"`
		Permissions     map[string]string `yaml:"permissions"`
		Concurrency     map[string]any    `yaml:"concurrency"`
		ContinueOnError any               `yaml:"continue-on-error"`
		Steps           []struct {
			Name            string            `yaml:"name"`
			If              string            `yaml:"if"`
			ID              string            `yaml:"id"`
			Uses            string            `yaml:"uses"`
			Run             string            `yaml:"run"`
			Env             map[string]string `yaml:"env"`
			With            map[string]string `yaml:"with"`
			TimeoutMinutes  int               `yaml:"timeout-minutes"`
			ContinueOnError any               `yaml:"continue-on-error"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func readPromoteWorkflow(t *testing.T, name string) (promoteWorkflow, string) {
	t.Helper()
	workflow, raw := decodeWorkflow[promoteWorkflow](t, name)
	return workflow, string(raw)
}

func TestNightlyPromotionWorkflowBoundaries(t *testing.T) {
	workflow, raw := readPromoteWorkflow(t, "nightly-promote.yml")
	if !strings.Contains(raw, "\nname: nightly-promote\n") {
		t.Fatal("the workflow display name changed")
	}
	if len(workflow.On) != 4 || len(workflow.Permissions) != 0 {
		t.Fatal("promotion must have only dev push, schedule, manual and landing triggers and no default token permissions")
	}
	var schedule []struct {
		Cron string `yaml:"cron"`
	}
	scheduleNode := workflow.On["schedule"]
	if err := scheduleNode.Decode(&schedule); err != nil || len(schedule) != 1 || schedule[0].Cron != "17 22 * * *" {
		t.Fatalf("promotion must run once a day well before the 02:00 nightly: %v %v", schedule, err)
	}
	if dispatch := workflow.On["workflow_dispatch"]; dispatch.Kind != yaml.ScalarNode || dispatch.Tag != "!!null" {
		t.Fatal("the manual trigger must take no inputs")
	}
	var landing struct {
		Branches []string `yaml:"branches"`
		Types    []string `yaml:"types"`
	}
	landingNode := workflow.On["pull_request_target"]
	if err := landingNode.Decode(&landing); err != nil || !reflect.DeepEqual(landing.Branches, []string{"main"}) || !reflect.DeepEqual(landing.Types, []string{"closed"}) {
		t.Fatalf("the landing handler must see only closed pull requests into main: %+v %v", landing, err)
	}

	promote := workflow.Jobs["promote"]
	var trigger map[string][]string
	node := workflow.On["workflow_run"]
	if err := node.Decode(&trigger); err != nil || !reflect.DeepEqual(trigger, map[string][]string{
		"workflows": {"ci-dev"}, "branches": {"dev"}, "types": {"requested"},
	}) {
		t.Fatal("only a dev integration request may start queue-first promotion")
	}
	const conditionPromote = `github.ref == 'refs/heads/main' &&
      (github.event_name == 'schedule' || github.event_name == 'workflow_dispatch' ||
       (vars.CI_QUEUE_FIRST == 'true' &&
        ((github.event_name == 'workflow_run' && github.event.workflow_run.event == 'push' &&
          github.event.workflow_run.path == '.github/workflows/ci-dev.yml' &&
          github.event.workflow_run.head_repository.id == github.repository_id &&
          github.event.workflow_run.head_branch == 'dev') ||
         (github.event_name == 'pull_request_target' && github.event.pull_request.merged == true &&
          github.event.pull_request.head.repo.full_name == github.repository &&
          github.event.pull_request.base.ref == 'main' &&
          github.event.pull_request.user.id == 320493937 &&
          startsWith(github.event.pull_request.head.ref, 'release/nightly-')))))`
	if len(workflow.Jobs) != 3 || !reflect.DeepEqual(strings.Fields(promote.If), strings.Fields(conditionPromote)) {
		t.Fatalf("unexpected promotion authority: %s", promote.If)
	}
	if promote.Environment != "nightly-release" || promote.Concurrency["group"] != "nightly-promote" || promote.Concurrency["cancel-in-progress"] != false || promote.Concurrency["queue"] != "max" ||
		!reflect.DeepEqual(promote.Permissions, map[string]string{"actions": "read", "checks": "read", "contents": "read", "pull-requests": "read"}) {
		t.Fatal("promotion must hold the protected environment, run one at a time and read with the workflow token only")
	}
	promoteEnv := map[string]string{"GH_TOKEN": "${{ github.token }}", "APP_TOKEN": "${{ steps.app.outputs.token }}", "GH_REPO": "${{ github.repository }}"}
	var minted, ran, backmerged bool
	for _, step := range promote.Steps {
		switch {
		case strings.HasPrefix(step.Uses, "actions/checkout@"):
			// Trusted tooling at the triggering commit, never a dev ref.
			if step.With["ref"] != "${{ github.sha }}" || step.With["persist-credentials"] != "false" {
				t.Fatalf("promotion may only check out main's own commit without credentials: %v", step.With)
			}
		case strings.HasPrefix(step.Uses, "actions/setup-go@"):
			if step.With["cache"] != "false" {
				t.Fatal("promotion must not use Go caches")
			}
		case strings.HasPrefix(step.Uses, "actions/create-github-app-token@"):
			minted = step.With["client-id"] == "${{ vars.NIGHTLY_RELEASE_APP_CLIENT_ID }}" &&
				step.With["private-key"] == "${{ secrets.NIGHTLY_RELEASE_APP_PRIVATE_KEY }}" &&
				step.With["permission-contents"] == "write" && step.With["permission-pull-requests"] == "write" && len(step.With) == 6
		case step.Run == "./scripts/release/nightly-backmerge.sh":
			// Before promotion, which must still run when this fails.
			// Its own deadline leaves promotion time inside the job's 15 minutes.
			backmerged = !ran && step.If == "github.event_name == 'schedule' || github.event_name == 'workflow_dispatch'" && step.TimeoutMinutes == 5 && reflect.DeepEqual(step.Env, promoteEnv)
		case step.Run != "":
			queuedEnv := map[string]string{"GH_TOKEN": "${{ github.token }}", "APP_TOKEN": "${{ steps.app.outputs.token }}", "GH_REPO": "${{ github.repository }}", "CI_QUEUE_FIRST": "${{ vars.CI_QUEUE_FIRST }}", "PROMOTION_PAUSED": "${{ vars.NIGHTLY_PROMOTION_PAUSED }}"}
			ran = step.Run == "./scripts/release/nightly-promote.sh" && backmerged &&
				step.If == "${{ !cancelled() && steps.app.outcome == 'success' }}" && reflect.DeepEqual(step.Env, queuedEnv)
		default:
			t.Fatalf("unexpected promotion step %q", step.Name)
		}
	}
	if !minted || !ran || !backmerged {
		t.Fatal("promotion must mint a contents and pull-requests App token, back-merge main into dev, then run the reviewed promotion script even if that failed")
	}
	if strings.Contains(raw, "permission-workflows") || strings.Contains(raw, "refs/heads/dev") {
		t.Fatal("promotion must not request workflow writes or name dev as a ref to execute")
	}

	// A hotfix landing on main opens the back-merge at once, from main's own commit.
	backmerge := workflow.Jobs["backmerge"]
	const backmergeCondition = "github.event_name == 'pull_request_target' && github.ref == 'refs/heads/main' && github.event.pull_request.merged == true && github.event.pull_request.head.repo.full_name == github.repository && github.event.pull_request.base.ref == 'main' && !startsWith(github.event.pull_request.head.ref, 'release/nightly-')"
	if strings.Join(strings.Fields(backmerge.If), " ") != backmergeCondition {
		t.Fatalf("the back-merge must require a merged same-repository pull request into main that is not a promotion: %q", backmerge.If)
	}
	if backmerge.Environment != "nightly-release" || backmerge.Concurrency["group"] != "nightly-promote" || backmerge.Concurrency["cancel-in-progress"] != false || backmerge.Concurrency["queue"] != "max" ||
		!reflect.DeepEqual(backmerge.Permissions, map[string]string{"contents": "read", "pull-requests": "read"}) || len(backmerge.Steps) != 3 {
		t.Fatal("the back-merge must hold the protected environment, share promotion's lock and read with the workflow token only")
	}
	if step := backmerge.Steps[0]; !strings.HasPrefix(step.Uses, "actions/checkout@") || step.With["ref"] != "${{ github.sha }}" || step.With["persist-credentials"] != "false" {
		t.Fatalf("the back-merge may only check out main's own commit without credentials: %v", backmerge.Steps[0].With)
	}
	if step := backmerge.Steps[1]; !strings.HasPrefix(step.Uses, "actions/create-github-app-token@") || step.ID != "app" ||
		step.With["client-id"] != "${{ vars.NIGHTLY_RELEASE_APP_CLIENT_ID }}" || step.With["private-key"] != "${{ secrets.NIGHTLY_RELEASE_APP_PRIVATE_KEY }}" ||
		step.With["permission-contents"] != "write" || step.With["permission-pull-requests"] != "write" || len(step.With) != 6 {
		t.Fatalf("the back-merge must mint a contents and pull-requests App token: %v", step.With)
	}
	if step := backmerge.Steps[2]; step.Run != "./scripts/release/nightly-backmerge.sh" || !reflect.DeepEqual(step.Env, promoteEnv) {
		t.Fatal("the back-merge must run only the reviewed script with the workflow and App tokens")
	}

	landed := workflow.Jobs["landed"]
	const condition = "github.event_name == 'pull_request_target' && github.event.pull_request.merged == true && github.event.pull_request.head.repo.full_name == github.repository && github.event.pull_request.base.ref == 'main' && startsWith(github.event.pull_request.head.ref, 'release/nightly-') && github.event.pull_request.user.id == 320493937"
	if strings.Join(strings.Fields(landed.If), " ") != condition {
		t.Fatalf("landing must require a merged same-repository promotion into main: %q", landed.If)
	}
	if !reflect.DeepEqual(landed.Permissions, map[string]string{"contents": "write"}) || len(landed.Steps) != 1 || landed.Steps[0].Uses != "" ||
		!reflect.DeepEqual(landed.Steps[0].Env, map[string]string{"GH_TOKEN": "${{ github.token }}", "GH_REPO": "${{ github.repository }}", "QUEUE_FIRST": "${{ vars.CI_QUEUE_FIRST }}", "HEAD_REF": "${{ github.event.pull_request.head.ref }}", "PROMOTION_PAUSED": "${{ vars.NIGHTLY_PROMOTION_PAUSED }}"}) {
		t.Fatal("landing must be a single checkout-free step with the workflow token and the branch name in env")
	}
	for _, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if strings.Contains(step.Run, "${{") {
				t.Fatalf("expression expanded inside a shell script: %q", step.Run)
			}
		}
	}
	for _, required := range []string{`^release/nightly-[0-9]{8}-[0-9a-f]{7}$`, "event_type=nightly-release", `git/refs/heads/$HEAD_REF`} {
		if !strings.Contains(landed.Steps[0].Run, required) {
			t.Fatalf("landing lost %q", required)
		}
	}
	// A promotion that was queued before a pause fails its landing, after the usual work.
	for paused, wantFailure := range map[string]bool{"": false, "true": true} {
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\necho \"$*\" >>\"$RUNNER_TEMP/calls\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(t.Context(), "bash", "-c", landed.Steps[0].Run)
		command.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "RUNNER_TEMP="+bin, "GH_REPO=o/r", "QUEUE_FIRST=", "HEAD_REF=release/nightly-20270104-abcdef0", "PROMOTION_PAUSED="+paused)
		out, err := command.CombinedOutput()
		calls, _ := os.ReadFile(filepath.Join(bin, "calls"))
		if (err != nil) != wantFailure || strings.Contains(string(out), "::error::") != wantFailure || strings.Count(string(calls), "\n") != 2 {
			t.Fatalf("landing with pause %q: %v, calls %q\n%s", paused, err, calls, out)
		}
	}
}

// Nightly builds exactly the commit that triggered it, from main's tooling, and
// no longer selects a source or splits its build.
func TestNightlyBuildsOnlyTheTriggeringMainCommit(t *testing.T) {
	workflow, raw := readPromoteWorkflow(t, "nightly.yml")
	for _, removed := range []string{"source_mode", "source-mode", "refs/heads/dev", "--mode dev", "nightly-main-bridge", "nightly-build", "--require-dev-policy", "workflow_dispatch"} {
		if strings.Contains(raw, removed) {
			t.Fatalf("nightly.yml still carries %q", removed)
		}
	}
	checkouts := 0
	for name, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if !strings.HasPrefix(step.Uses, "actions/checkout@") {
				continue
			}
			checkouts++
			// The container job names the commit the publish job pinned to github.sha.
			if ref := step.With["ref"]; ref != "${{ github.sha }}" && !(name == "container" && ref == "${{ needs.publish.outputs.commit }}") {
				t.Fatalf("nightly.yml/%s checks out %q instead of its triggering commit", name, ref)
			}
		}
	}
	if checkouts == 0 || !strings.Contains(raw, `test "$commit" = "$GITHUB_SHA"`) {
		t.Fatal("nightly must pin its checkout to github.sha")
	}
}

// A red promotion must turn the nightly red without blocking its publication.
func TestNightlyReportsBrokenPromotion(t *testing.T) {
	workflow, _ := readPromoteWorkflow(t, "nightly.yml")
	health, ok := workflow.Jobs["promotion-health"]
	if !ok || health.If != "github.ref == 'refs/heads/main'" || !reflect.DeepEqual(health.Permissions, map[string]string{"actions": "read", "contents": "read"}) || len(health.Steps) != 2 {
		t.Fatal("promotion-health must be a main-only, read-only job with a checkout and one script step")
	}
	// continue-on-error would hide a red promotion as surely as skipping the job.
	if health.ContinueOnError != nil {
		t.Fatal("promotion-health must not set continue-on-error")
	}
	for _, step := range health.Steps {
		if step.ContinueOnError != nil {
			t.Fatalf("promotion-health step %q must not set continue-on-error", step.Name)
		}
	}
	raw, _ := decodeWorkflow[struct {
		Jobs map[string]struct {
			Needs yaml.Node `yaml:"needs"`
		} `yaml:"jobs"`
	}](t, "nightly.yml")
	if raw.Jobs["promotion-health"].Needs.Kind != 0 {
		t.Fatal("promotion-health must not be a prerequisite or depend on the build, so hotfix builds still publish")
	}
	for name, job := range raw.Jobs {
		needs := []string{job.Needs.Value}
		for _, child := range job.Needs.Content {
			needs = append(needs, child.Value)
		}
		for _, need := range needs {
			if need == "promotion-health" {
				t.Fatalf("%s waits for promotion-health", name)
			}
		}
	}
	if step := health.Steps[0]; !strings.HasPrefix(step.Uses, "actions/checkout@") || step.With["ref"] != "${{ github.sha }}" || step.With["persist-credentials"] != "false" {
		t.Fatalf("promotion-health may only check out main's own commit without credentials: %v", step.With)
	}
	if step := health.Steps[1]; step.Uses != "" || step.Run != "./scripts/release/promotion-health.sh" ||
		!reflect.DeepEqual(step.Env, map[string]string{"GH_TOKEN": "${{ github.token }}", "GH_REPO": "${{ github.repository }}", "PROMOTION_PAUSED": "${{ vars.NIGHTLY_PROMOTION_PAUSED }}"}) {
		t.Fatal("promotion-health must run only the reviewed script with the workflow token")
	}
}
