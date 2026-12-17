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
	Permissions map[string]string `yaml:"permissions"`
	Steps       []struct {
		If   string            `yaml:"if"`
		Uses string            `yaml:"uses"`
		Run  string            `yaml:"run"`
		With map[string]string `yaml:"with"`
		Env  map[string]string `yaml:"env"`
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
	last := job.Steps[len(job.Steps)-1]
	if last.Run != "python3 scripts/ci/refresh_vouches.py" || !reflect.DeepEqual(last.Env, map[string]string{
		"GH_REPO": "${{ github.repository }}", "GH_TOKEN": "${{ github.token }}", "BEFORE": "${{ github.event.before }}",
	}) {
		t.Fatalf("the workflow token alone drives the reconcile: %+v", last)
	}
}

// The routine bot merges only through the protected environment and an App token
// minted for the steps that need it, on a successful dev-gate callback.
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
	job := workflow.Jobs["merge"]
	const guard = "vars.CI_ROUTINE_BOTS == 'true' && github.ref == 'refs/heads/main' && github.event.workflow_run.conclusion == 'success' && " +
		"github.event.workflow_run.path == '.github/workflows/ci-dev-gate.yml' && github.event.workflow_run.head_repository.id == github.repository_id && " +
		"github.event.workflow_run.event == 'workflow_run'"
	if len(workflow.Jobs) != 1 || !reflect.DeepEqual(strings.Fields(job.If), strings.Fields(guard)) || job.Environment != "nightly-release" || job.Timeout != 3 ||
		!reflect.DeepEqual(job.Permissions, map[string]string{"contents": "read", "actions": "read", "checks": "read", "pull-requests": "read"}) {
		t.Fatalf("the guard, protected environment and read-only token pin the bot: %+v", job)
	}
	var minted, merged bool
	for _, step := range job.Steps {
		switch {
		case step.Run == "python3 scripts/ci/routine_bot.py":
			merged = step.If == "steps.candidates.outputs.found == 'true'" && step.Env["APP_TOKEN"] == "${{ steps.app.outputs.token }}" && step.Env["GH_TOKEN"] == "${{ github.token }}"
		case strings.HasPrefix(step.Uses, "actions/create-github-app-token@"):
			minted = step.If == "steps.candidates.outputs.found == 'true'" &&
				step.With["permission-contents"] == "write" && step.With["permission-pull-requests"] == "write" && len(step.With) == 6 &&
				step.With["repositories"] == "${{ github.event.repository.name }}"
		case strings.HasPrefix(step.Uses, "actions/checkout@"):
			if step.With["ref"] != "${{ github.sha }}" || step.With["persist-credentials"] != "false" || step.With["sparse-checkout"] != "scripts/ci" {
				t.Fatalf("it runs main's tooling, never a PR head: %v", step.With)
			}
		}
	}
	if !minted || !merged {
		t.Fatal("the App token is minted only once a candidate exists, scoped to contents and pull requests, and only the merge step uses it")
	}
}
