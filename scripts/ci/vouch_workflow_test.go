package ci_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type vouchWorkflow struct {
	Name        string                 `yaml:"name"`
	On          map[string]yaml.Node   `yaml:"on"`
	Permissions map[string]string      `yaml:"permissions"`
	Concurrency map[string]any         `yaml:"concurrency"`
	Jobs        map[string]vouchJob    `yaml:"jobs"`
	Extra       map[string]interface{} `yaml:",inline"`
}

type vouchJob struct {
	If          string            `yaml:"if"`
	Environment string            `yaml:"environment"`
	Timeout     int               `yaml:"timeout-minutes"`
	Needs       string            `yaml:"needs"`
	Outputs     map[string]string `yaml:"outputs"`
	Permissions map[string]string `yaml:"permissions"`
	Steps       []struct {
		ID      string            `yaml:"id"`
		Timeout int               `yaml:"timeout-minutes"`
		If      string            `yaml:"if"`
		Uses    string            `yaml:"uses"`
		Run     string            `yaml:"run"`
		With    map[string]string `yaml:"with"`
		Env     map[string]string `yaml:"env"`
	} `yaml:"steps"`
}

func readVouchWorkflow(t *testing.T, name string) vouchWorkflow {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var workflow vouchWorkflow
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	return workflow
}

// A trusted allowlist edit on main reconciles open PRs. It reads and cancels
// runs, never checks out contributor code, and one run decides at a time.
func TestRefreshVouchesWorkflowContract(t *testing.T) {
	workflow := readVouchWorkflow(t, "ci-refresh-vouches.yml")
	var push struct {
		Branches []string `yaml:"branches"`
		Paths    []string `yaml:"paths"`
	}
	node := workflow.On["push"]
	if err := node.Decode(&push); err != nil || len(workflow.On) != 1 || workflow.Name != "ci-refresh-vouches" ||
		!reflect.DeepEqual(push.Branches, []string{"main"}) || !reflect.DeepEqual(push.Paths, []string{".github/VOUCHED.td"}) {
		t.Fatalf("the reconcile starts only from an allowlist edit pushed to main: %+v", workflow.On)
	}
	if len(workflow.Permissions) != 0 || workflow.Permissions == nil {
		t.Fatalf("the token grants belong to the job, so the workflow default is empty: %v", workflow.Permissions)
	}
	if !reflect.DeepEqual(workflow.Concurrency, map[string]any{"group": "ci-refresh-vouches", "cancel-in-progress": false, "queue": "max"}) {
		t.Fatalf("one reconcile at a time, none dropped: %v", workflow.Concurrency)
	}
	job := workflow.Jobs["reconcile"]
	if len(workflow.Jobs) != 1 || job.If != "github.ref == 'refs/heads/main' && !github.event.deleted" || job.Environment != "" ||
		!reflect.DeepEqual(job.Permissions, map[string]string{"actions": "write", "contents": "read", "pull-requests": "read"}) {
		t.Fatalf("the job runs on main with exactly the cancel and rerun grant: %+v", job)
	}
	// The script waits up to 25 minutes for active runs on a grant.
	if job.Timeout < 30 || job.Timeout > 45 {
		t.Fatalf("the timeout must cover the script's wait: %d", job.Timeout)
	}
	checkout := job.Steps[0]
	if checkout.With["ref"] != "${{ github.sha }}" || checkout.With["persist-credentials"] != "false" || checkout.With["sparse-checkout"] != "scripts/ci" || checkout.With["fetch-depth"] != "0" {
		t.Fatalf("it reads the pushed commit's trusted tooling without credentials: %v", checkout.With)
	}
	if build := job.Steps[1]; build.Run != "bash scripts/ci/build-queue-publisher.sh" || build.Timeout <= 0 || build.Timeout >= job.Timeout {
		t.Fatalf("the publisher build is bounded below the job: %+v", build)
	}
	last := job.Steps[len(job.Steps)-1]
	if last.Run != "python3 scripts/ci/refresh_vouches.py" || !reflect.DeepEqual(last.Env, map[string]string{
		"GH_REPO": "${{ github.repository }}", "GH_TOKEN": "${{ github.token }}", "BEFORE": "${{ github.event.before }}",
	}) {
		t.Fatalf("the workflow token alone drives the reconcile: %+v", last)
	}
}

// The routine bot detects candidates without the protected environment, then
// merges only through it with an App token minted in the merge job, on a
// successful dev-gate callback.
func TestRoutineBotWorkflowContract(t *testing.T) {
	workflow := readVouchWorkflow(t, "ci-routine-bot.yml")
	var run struct {
		Workflows []string `yaml:"workflows"`
		Types     []string `yaml:"types"`
	}
	node := workflow.On["workflow_run"]
	if err := node.Decode(&run); err != nil || len(workflow.On) != 1 || workflow.Name != "ci-routine-bot" ||
		!reflect.DeepEqual(run.Workflows, []string{"gate-dev"}) || !reflect.DeepEqual(run.Types, []string{"completed"}) {
		t.Fatalf("it follows only a completed gate-dev run: %+v", workflow.On)
	}
	if len(workflow.Permissions) != 0 || workflow.Permissions == nil {
		t.Fatalf("the workflow default grants nothing: %v", workflow.Permissions)
	}
	detect, merge := workflow.Jobs["detect"], workflow.Jobs["merge"]
	const guard = "vars.CI_ROUTINE_BOTS == 'true' && github.ref == 'refs/heads/main' && github.event.workflow_run.conclusion == 'success' && " +
		"github.event.workflow_run.path == '.github/workflows/ci-dev-gate.yml' && github.event.workflow_run.head_repository.id == github.repository_id && " +
		"github.event.workflow_run.event == 'workflow_run'"
	if len(workflow.Jobs) != 2 || !reflect.DeepEqual(strings.Fields(detect.If), strings.Fields(guard)) || detect.Environment != "" || detect.Timeout != 3 ||
		!reflect.DeepEqual(detect.Permissions, map[string]string{"actions": "read", "pull-requests": "read"}) {
		t.Fatalf("the guard and a read-only token, without the protected environment, pin the detection: %+v", detect)
	}
	// The candidate selection decides what the merge job may touch: pin its pieces.
	var selection string
	for _, step := range detect.Steps {
		if step.ID == "candidates" {
			selection = step.Run
		}
		if strings.HasPrefix(step.Uses, "actions/checkout@") || strings.Contains(step.Run, "APP_TOKEN") {
			t.Fatalf("detection checks out nothing and holds no write token: %+v", step)
		}
	}
	for _, piece := range []string{`select(.conclusion=="success" and (.name|startswith("dev-publish-"))) | .name[12:]`,
		`select(.user.id==49699333) | .head.sha`, `grep -Fxf "$RUNNER_TEMP/deps"`, `base=dev`, `attempts/$ATTEMPT/jobs`} {
		if !strings.Contains(selection, piece) {
			t.Fatalf("candidate selection lost %q:\n%s", piece, selection)
		}
	}
	if detect.Outputs["found"] != "${{ steps.candidates.outputs.found }}" || detect.Outputs["matched"] != "${{ steps.candidates.outputs.matched }}" {
		t.Fatalf("detection hands the matched heads to the merge job: %v", detect.Outputs)
	}
	if merge.Needs != "detect" || merge.If != "needs.detect.outputs.found == 'true'" || merge.Environment != "nightly-release" || merge.Timeout < 10 ||
		!reflect.DeepEqual(merge.Permissions, map[string]string{"contents": "read", "actions": "read", "checks": "read", "pull-requests": "read"}) {
		t.Fatalf("only the merge job enters the protected environment, long enough for the publisher build: %+v", merge)
	}
	var minted, merged, built bool
	for _, step := range merge.Steps {
		switch {
		case strings.Contains(step.Run, "python3 scripts/ci/routine_bot.py"):
			merged = step.Env["APP_TOKEN"] == "${{ steps.app.outputs.token }}" && step.Env["GH_TOKEN"] == "${{ github.token }}" &&
				step.Env["MATCHED"] == "${{ needs.detect.outputs.matched }}"
		case strings.HasPrefix(step.Uses, "actions/create-github-app-token@"):
			minted = step.With["permission-contents"] == "write" && step.With["permission-pull-requests"] == "write" && len(step.With) == 6 &&
				step.With["repositories"] == "${{ github.event.repository.name }}"
		case step.Run == "bash scripts/ci/build-queue-publisher.sh":
			built = step.Timeout > 0 && step.Timeout < merge.Timeout
		case strings.HasPrefix(step.Uses, "actions/checkout@"):
			if step.With["ref"] != "${{ github.sha }}" || step.With["persist-credentials"] != "false" || step.With["sparse-checkout"] != "scripts/ci" {
				t.Fatalf("it runs main's tooling, never a PR head: %v", step.With)
			}
		}
	}
	if !minted || !merged || !built {
		t.Fatal("the App token is minted in the merge job only, scoped to contents and pull requests, only the merge step uses it, and the publisher build is bounded")
	}
}

// Unvouching dispatches gate-dev for that one PR. It runs only on the unlabel
// event for `vouched`, holds only actions: write and checks out no head code.
func TestUnvouchDispatchesDevGateWithoutCheckout(t *testing.T) {
	workflow := readVouchWorkflow(t, "ci-dev-unvouched.yml")
	var trigger struct {
		Branches []string `yaml:"branches"`
		Types    []string `yaml:"types"`
	}
	node := workflow.On["pull_request_target"]
	if err := node.Decode(&trigger); err != nil || len(workflow.On) != 1 || workflow.Name != "gate-dev-unvouched" ||
		!reflect.DeepEqual(trigger.Types, []string{"unlabeled"}) || !reflect.DeepEqual(trigger.Branches, []string{"dev"}) {
		t.Fatalf("it starts only from an unlabel event of a dev PR: %+v", workflow.On)
	}
	if workflow.Permissions == nil || len(workflow.Permissions) != 0 {
		t.Fatalf("the workflow default grants nothing: %v", workflow.Permissions)
	}
	if workflow.Concurrency["group"] != "gate-dev-unvouched-${{ github.event.pull_request.number }}" || workflow.Concurrency["cancel-in-progress"] != false {
		t.Fatalf("one dispatch at a time per PR, none dropped: %v", workflow.Concurrency)
	}
	job := workflow.Jobs["dispatch"]
	if len(workflow.Jobs) != 1 || job.If != "github.event.label.name == 'vouched'" || job.Environment != "" || job.Timeout <= 0 ||
		!reflect.DeepEqual(job.Permissions, map[string]string{"actions": "write"}) {
		t.Fatalf("only the vouched label, with only the dispatch grant: %+v", job)
	}
	if len(job.Steps) != 1 || job.Steps[0].Uses != "" || strings.Join(strings.Fields(job.Steps[0].Run), " ") != `gh api -X POST "repos/$GH_REPO/actions/workflows/ci-dev-gate.yml/dispatches" -f ref="$DEFAULT_BRANCH" -f "inputs[pr_number]=$PR"` {
		t.Fatalf("it checks out nothing and dispatches gate-dev for the PR from the default branch: %+v", job.Steps)
	}
	// The dispatch input must stay the one gate-dev accepts.
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/ci-dev-gate.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var gate struct {
		On map[string]yaml.Node `yaml:"on"`
	}
	if err := yaml.Unmarshal(raw, &gate); err != nil {
		t.Fatal(err)
	}
	var dispatch struct {
		Inputs map[string]struct {
			Type string `yaml:"type"`
		} `yaml:"inputs"`
	}
	dispatchNode := gate.On["workflow_dispatch"]
	if err := dispatchNode.Decode(&dispatch); err != nil || dispatch.Inputs["pr_number"].Type != "string" {
		t.Fatalf("gate-dev no longer accepts pr_number: %v", err)
	}
}
