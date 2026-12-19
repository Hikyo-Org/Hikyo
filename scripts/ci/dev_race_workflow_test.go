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

type devRaceStep struct {
	Name string            `yaml:"name"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	Env  map[string]string `yaml:"env"`
	With map[string]string `yaml:"with"`
}

type devRaceWorkflow struct {
	Name        string               `yaml:"name"`
	On          map[string]yaml.Node `yaml:"on"`
	Permissions map[string]string    `yaml:"permissions"`
	Jobs        map[string]struct {
		If          string            `yaml:"if"`
		Needs       any               `yaml:"needs"`
		Uses        string            `yaml:"uses"`
		With        map[string]any    `yaml:"with"`
		Secrets     any               `yaml:"secrets"`
		Permissions map[string]string `yaml:"permissions"`
		Steps       []devRaceStep     `yaml:"steps"`
	} `yaml:"jobs"`
}

func writeScopes(permissions map[string]string) []string {
	var scopes []string
	for scope, level := range permissions {
		if level != "read" {
			scopes = append(scopes, scope+": "+level)
		}
	}
	return scopes
}

// The dispatcher is the only job that may start workflows, the run itself reads only, the two
// report jobs write issues and nothing else, and no secret reaches the reusable graph.
func TestDevTipRaceWorkflowPolicy(t *testing.T) {
	workflow, raw := decodeWorkflow[devRaceWorkflow](t, "ci-dev-race.yml")
	if workflow.Name != "ci-dev-race" {
		t.Fatalf("the race run must not be mistaken for ci-dev: %q", workflow.Name)
	}
	if len(workflow.On) != 2 {
		t.Fatalf("only schedule and workflow_dispatch may start the race run: %v", workflow.On)
	}
	for _, event := range []string{"schedule", "workflow_dispatch"} {
		if _, ok := workflow.On[event]; !ok {
			t.Fatalf("missing trigger %s", event)
		}
	}
	if !reflect.DeepEqual(workflow.Permissions, map[string]string{"contents": "read"}) {
		t.Fatalf("top-level permissions must be contents: read only: %v", workflow.Permissions)
	}
	if strings.Contains(string(raw), "inherit") || strings.Contains(string(raw), "secrets:") {
		t.Fatal("the race run must not pass secrets to the reusable graph")
	}
	if len(workflow.Jobs) != 5 {
		t.Fatalf("unexpected jobs: %v", workflow.Jobs)
	}
	for name, job := range workflow.Jobs {
		scopes := writeScopes(job.Permissions)
		switch name {
		case "dispatch-dev":
			if !reflect.DeepEqual(job.Permissions, map[string]string{"actions": "write"}) {
				t.Fatalf("dispatcher permissions: %v", job.Permissions)
			}
		case "report", "report-dispatch":
			if !reflect.DeepEqual(scopes, []string{"issues: write"}) {
				t.Fatalf("%s may write issues only: %v", name, job.Permissions)
			}
		default:
			if len(scopes) != 0 {
				t.Fatalf("%s must not hold write permissions: %v", name, scopes)
			}
		}
	}
	report := workflow.Jobs["report"]
	if !reflect.DeepEqual(report.Needs, []any{"guard", "race-run"}) || report.If != "always() && needs.guard.result == 'success'" {
		t.Fatalf("the verdict must wait for the race run and exist only after the guard passed: %+v", report)
	}
	reportDispatch := workflow.Jobs["report-dispatch"]
	if reportDispatch.Needs != "dispatch-dev" || reportDispatch.If != "always() && needs.dispatch-dev.result != 'skipped'" {
		t.Fatalf("the dispatch issue must follow every dispatch that ran, and only those: %+v", reportDispatch)
	}
	for name, want := range map[string]string{"report": "${{ needs.race-run.result }}", "report-dispatch": "${{ needs.dispatch-dev.result == 'success' && 'dispatched' || 'dispatch_failed' }}"} {
		job := workflow.Jobs[name]
		if len(job.Steps) != 2 || job.Steps[0].With["persist-credentials"] != "false" || job.Steps[1].Run != "./scripts/ci/report-dev-race-status.sh" {
			t.Fatalf("%s must check out without credentials and run the reporter only: %+v", name, job.Steps)
		}
		if verdict := job.Steps[1].Env["VERDICT"]; verdict != want || strings.Contains(job.Steps[1].Run, "${{") {
			t.Fatalf("%s must pass its verdict through the environment: %q", name, verdict)
		}
	}
	if _, ok := reportDispatch.Steps[1].Env["RUN_ID"]; ok {
		t.Fatal("the dispatch issue has one writer per day and needs no run ID")
	}
	// A write token must never run dev's code: both reporters run the default branch's script,
	// and the dev SHA reaches it as data.
	for _, name := range []string{"report", "report-dispatch"} {
		if ref := workflow.Jobs[name].Steps[0].With["ref"]; ref != "${{ github.event.repository.default_branch }}" {
			t.Fatalf("%s must check out the default branch: %q", name, ref)
		}
	}
	if head := report.Steps[1].Env["HEAD_SHA"]; head != "${{ github.sha }}" {
		t.Fatalf("the verdict job must pass the dev SHA as data: %q", head)
	}
	dispatch := workflow.Jobs["dispatch-dev"]
	if dispatch.If != "github.event_name == 'schedule' && github.ref == 'refs/heads/main'" || len(dispatch.Steps) != 1 || dispatch.Steps[0].Uses != "" {
		t.Fatalf("the dispatcher must be one checkout-free step started by main's schedule: %+v", dispatch)
	}
	if strings.Contains(dispatch.Steps[0].Run, "${{") || strings.Contains(dispatch.Steps[0].Run, "github.event") {
		t.Fatal("the dispatcher must interpolate nothing into its shell")
	}
	if dispatch.Steps[0].Run != "gh workflow run ci-dev-race.yml --ref dev" {
		t.Fatalf("the dispatcher must only dispatch the workflow on dev: %q", dispatch.Steps[0].Run)
	}
	if _, ok := workflow.On["workflow_dispatch"]; !ok || strings.Contains(string(raw), "inputs.") {
		t.Fatal("the dispatch takes no inputs: the guard binds the run to dev's ref")
	}
	race := workflow.Jobs["race-run"]
	wantWith := map[string]any{"revision": "${{ github.sha }}", "development": true, "race_only": true}
	if race.Uses != "./.github/workflows/ci.yml" || race.Needs != "guard" || !reflect.DeepEqual(race.With, wantWith) || race.Secrets != nil ||
		!reflect.DeepEqual(race.Permissions, map[string]string{"actions": "read", "contents": "read", "pull-requests": "read"}) {
		t.Fatalf("the race run must call the read-only graph in race-only mode after the guard: %+v", race)
	}
	if guard := workflow.Jobs["guard"]; guard.If != "github.event_name == 'workflow_dispatch'" || len(guard.Steps) != 1 || strings.Contains(guard.Steps[0].Run, "${{") {
		t.Fatalf("the guard must interpolate nothing into its shell: %+v", guard)
	}
}

func runShell(t *testing.T, script string, dir string, env map[string]string, path string) (string, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "bash", "-e", "-o", "pipefail", "-c", script)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + path, "HOME=" + dir}
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	output, err := cmd.CombinedOutput()
	return string(output), err
}

// The guard refuses a dispatch on any ref but dev: a failing guard fails the run, so a refused
// dispatch can never read as a green race run.
func TestDevTipRaceGuardRefusesAnythingButDev(t *testing.T) {
	workflow, _ := decodeWorkflow[devRaceWorkflow](t, "ci-dev-race.yml")
	guard := workflow.Jobs["guard"].Steps[0].Run
	for name, tc := range map[string]struct {
		ref  string
		want bool
	}{
		"dev":           {"refs/heads/dev", true},
		"main ref":      {"refs/heads/main", false},
		"feature ref":   {"refs/heads/feature", false},
		"dev lookalike": {"refs/heads/dev-2", false},
		"tag ref":       {"refs/tags/v1.0.0", false},
	} {
		t.Run(name, func(t *testing.T) {
			output, err := runShell(t, guard, t.TempDir(), map[string]string{"GITHUB_REF": tc.ref}, os.Getenv("PATH"))
			if (err == nil) != tc.want {
				t.Fatalf("guard allowed=%v, want %v: %s", err == nil, tc.want, output)
			}
		})
	}
}

// The dispatcher dispatches the workflow on dev and nothing else, and a failed dispatch fails the job.
func TestDevTipRaceDispatcherFailsWhenTheDispatchFails(t *testing.T) {
	workflow, _ := decodeWorkflow[devRaceWorkflow](t, "ci-dev-race.yml")
	dispatch := workflow.Jobs["dispatch-dev"].Steps[0].Run
	for name, tc := range map[string]struct {
		fail bool
		want bool
	}{"dispatch works": {false, true}, "dispatch fails": {true, false}} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			calls := filepath.Join(dir, "calls")
			stub := "#!/bin/sh\necho \"$*\" >>\"$CALLS\"\n[ \"$FAIL\" != true ] || exit 1\n"
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			fail := "false"
			if tc.fail {
				fail = "true"
			}
			output, err := runShell(t, dispatch, dir, map[string]string{"CALLS": calls, "FAIL": fail}, dir+":"+os.Getenv("PATH"))
			if (err == nil) != tc.want {
				t.Fatalf("dispatcher succeeded=%v, want %v: %s", err == nil, tc.want, output)
			}
			recorded, _ := os.ReadFile(calls)
			if string(recorded) != "workflow run ci-dev-race.yml --ref dev\n" {
				t.Fatalf("wrong dispatch: %q", recorded)
			}
		})
	}
}

// The race-only run must reach the reusable graph only as a dispatch on dev with development
// on (for the dev runner caps), and its classifier plans race alone while a dev push plans
// everything but race.
func TestRaceOnlyModeIsBoundToTheDevDispatch(t *testing.T) {
	ci, _ := decodeWorkflow[mainValidationWorkflow](t, "ci.yml")
	guard := ci.Jobs["changes"].Steps[0].Run
	sha, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	base := func() map[string]string {
		return map[string]string{
			"GITHUB_REPOSITORY": "Hikyo-Org/Hikyo", "EVENT_REPOSITORY": "Hikyo-Org/Hikyo", "EVENT_REPOSITORY_ID": "10",
			"GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF": "refs/heads/dev", "GITHUB_SHA": sha,
			"SOURCE_REVISION": sha, "DEVELOPMENT": "true", "RACE_ONLY": "true", "DEFAULT_BRANCH": "main", "TAG_DELETED": "",
		}
	}
	for name, tc := range map[string]struct {
		mutate func(map[string]string)
		want   bool
	}{
		"dev dispatch":        {func(map[string]string) {}, true},
		"main dispatch":       {func(e map[string]string) { e["GITHUB_REF"] = "refs/heads/main" }, false},
		"feature dispatch":    {func(e map[string]string) { e["GITHUB_REF"] = "refs/heads/feature" }, false},
		"moved tip":           {func(e map[string]string) { e["SOURCE_REVISION"] = other }, false},
		"development off":     {func(e map[string]string) { e["DEVELOPMENT"] = "false" }, false},
		"dev push":            {func(e map[string]string) { e["GITHUB_EVENT_NAME"], e["TAG_DELETED"] = "push", "false" }, false},
		"schedule on dev":     {func(e map[string]string) { e["GITHUB_EVENT_NAME"] = "schedule" }, false},
		"repository dispatch": {func(e map[string]string) { e["GITHUB_EVENT_NAME"] = "repository_dispatch" }, false},
		"merge group":         {func(e map[string]string) { e["GITHUB_EVENT_NAME"], e["MERGE_GROUP_SHA"] = "merge_group", sha }, false},
		"pull request":        {func(e map[string]string) { e["GITHUB_EVENT_NAME"] = "pull_request" }, false},
		"unknown mode":        {func(e map[string]string) { e["RACE_ONLY"] = "maybe" }, false},
		"main dispatch normal": {func(e map[string]string) {
			e["DEVELOPMENT"], e["RACE_ONLY"], e["GITHUB_REF"] = "false", "false", "refs/heads/main"
		}, true},
		"normal dev push": {func(e map[string]string) {
			e["GITHUB_EVENT_NAME"], e["RACE_ONLY"], e["TAG_DELETED"] = "push", "false", "false"
		}, true},
		"dev dispatch without race only": {func(e map[string]string) { e["RACE_ONLY"] = "false" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			env := base()
			tc.mutate(env)
			output, err := runShell(t, guard, t.TempDir(), env, os.Getenv("PATH"))
			if (err == nil) != tc.want {
				t.Fatalf("revision guard allowed=%v, want %v: %s", err == nil, tc.want, output)
			}
		})
	}
}

// Runs the real classifier step against a throwaway repository whose origin/dev is its tip.
func TestClassifierPlansRaceOnlyOnDevDispatchAndNoRaceOnDevPush(t *testing.T) {
	root := repositoryRoot(t)
	ci, _ := decodeWorkflow[mainValidationWorkflow](t, "ci.yml")
	var classify string
	for _, step := range ci.Jobs["changes"].Steps {
		if step.Name == "Classify changed paths" {
			classify = step.Run
		}
	}
	if classify == "" {
		t.Fatal("classifier step moved")
	}
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(filepath.Join(repo, "scripts/ci"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"classify-changed-paths.sh", "ci-job-registry.json"} {
		data, err := os.ReadFile(filepath.Join(root, "scripts/ci", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "scripts/ci", name), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "dev")
	git("add", ".")
	git("commit", "-q", "-m", "tip")
	tip := git("rev-parse", "HEAD")
	git("update-ref", "refs/remotes/origin/dev", tip)

	plan := func(env map[string]string) (map[string]bool, error) {
		t.Helper()
		output := filepath.Join(t.TempDir(), "output")
		env["GITHUB_OUTPUT"], env["SOURCE_REVISION"] = output, tip
		if out, err := runShell(t, classify, repo, env, os.Getenv("PATH")); err != nil {
			return nil, &execError{out}
		}
		raw, _ := os.ReadFile(output)
		var got map[string]bool
		line := strings.TrimPrefix(strings.TrimSpace(string(raw)), "plan=")
		if err := yaml.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("plan output %q: %v", raw, err)
		}
		return got, nil
	}
	devPush, err := plan(map[string]string{"EVENT_NAME": "push", "GITHUB_REF": "refs/heads/dev", "DEVELOPMENT": "true", "RACE_ONLY": "false"})
	if err != nil {
		t.Fatal(err)
	}
	if len(devPush) == 0 || devPush["race"] {
		t.Fatalf("a dev push must plan no race: %v", devPush)
	}
	for key, value := range devPush {
		if key != "race" && !value {
			t.Fatalf("a dev push must still plan %s", key)
		}
	}
	tagPush, err := plan(map[string]string{"EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "DEVELOPMENT": "false", "RACE_ONLY": "false"})
	if err == nil {
		t.Fatalf("a non-dev, non-tag push must not classify: %v", tagPush)
	}
	raceOnly, err := plan(map[string]string{"EVENT_NAME": "workflow_dispatch", "GITHUB_REF": "refs/heads/dev", "DEVELOPMENT": "true", "RACE_ONLY": "true"})
	if err != nil {
		t.Fatal(err)
	}
	// The dev push override (.race = false) lives in the push branch: a race-only run with
	// development on still plans race, and nothing else.
	if !raceOnly["race"] || len(raceOnly) != len(devPush) {
		t.Fatalf("race-only must plan the race domain: %v", raceOnly)
	}
	for key, value := range raceOnly {
		if key != "race" && value {
			t.Fatalf("race-only must not plan %s", key)
		}
	}
	// The race-only source conditions live in the revision guard (the test above), not here.
}

type execError struct{ output string }

func (e *execError) Error() string { return e.output }

// ci-required maps the two relaxed modes to their own checker events and nothing else.
func TestRequiredJobsMapsOnlyTheDevModesToRelaxedEvents(t *testing.T) {
	ci, _ := decodeWorkflow[mainValidationWorkflow](t, "ci.yml")
	var run string
	for _, step := range ci.Jobs["ci-required"].Steps {
		if step.Name == "Require every validation job" {
			run = step.Run
		}
	}
	for _, want := range []string{
		`if [ "${RACE_ONLY:-false}" = true ]; then`, "checker_event=race_only",
		`if [ "${DEVELOPMENT:-false}" = true ]; then checker_event=push_dev; fi`,
	} {
		if !strings.Contains(run, want) {
			t.Fatalf("ci-required lost %q", want)
		}
	}
	if strings.Count(run, "checker_event=push_dev") != 1 || strings.Count(run, "checker_event=race_only") != 1 {
		t.Fatal("only one path may select each relaxed checker event")
	}
}

// The race-only run takes the dev caps: race_shard's `inputs.development && 7` applies to it,
// ci-required maps it to the race_only checker event before the dev push one. The classifier
// test above pins that web, isolation and floor-bench are not planned for it.
func TestRaceOnlyRunTakesTheDevRaceCap(t *testing.T) {
	var ci struct {
		Jobs map[string]struct {
			Strategy struct {
				MaxParallel string `yaml:"max-parallel"`
			} `yaml:"strategy"`
		} `yaml:"jobs"`
	}
	ciWorkflow, raw := decodeWorkflow[mainValidationWorkflow](t, "ci.yml")
	if err := yaml.Unmarshal(raw, &ci); err != nil {
		t.Fatal(err)
	}
	if got := ci.Jobs["race_shard"].Strategy.MaxParallel; got != "${{ inputs.development && 7 || 256 }}" {
		t.Fatalf("race_shard cap: %q", got)
	}
	workflow, _ := decodeWorkflow[devRaceWorkflow](t, "ci-dev-race.yml")
	if with := workflow.Jobs["race-run"].With; with["development"] != true || with["race_only"] != true {
		t.Fatalf("the race-only run must set development (cap 7) and race_only: %v", with)
	}
	// ci-required: race_only wins over the dev push mapping for a run that has both inputs on.
	var run string
	for _, step := range ciWorkflow.Jobs["ci-required"].Steps {
		if step.Name == "Require every validation job" {
			run = step.Run
		}
	}
	race := strings.Index(run, `if [ "${RACE_ONLY:-false}" = true ]; then`)
	push := strings.Index(run, `elif [[ "$GITHUB_EVENT_NAME" =~`)
	dev := strings.Index(run, "checker_event=push_dev")
	if race < 0 || push < race || dev < push || !strings.Contains(run[race:push], "checker_event=race_only") {
		t.Fatal("ci-required must test race_only before the dev push mapping")
	}
}
