package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The tidy script and its stub-gh fixture: real git and go, no network.
func TestDependabotTidyFixture(t *testing.T) {
	if output, err := exec.CommandContext(t.Context(), "sh", "dependabot-tidy_test.sh").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

// dependabot-tidy runs go on pull request files, so go runs only in plan, which
// has no write token; only apply holds the App environment, only when plan found
// work; no pull request event starts it; and runs never overlap.
func TestDependabotTidyWorkflowContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/dependabot-tidy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		On          map[string]any    `yaml:"on"`
		Permissions map[string]string `yaml:"permissions"`
		Concurrency struct {
			Group            string `yaml:"group"`
			CancelInProgress bool   `yaml:"cancel-in-progress"`
		} `yaml:"concurrency"`
		Jobs map[string]struct {
			If          string            `yaml:"if"`
			Environment string            `yaml:"environment"`
			Permissions map[string]string `yaml:"permissions"`
			Steps       []struct {
				Uses string         `yaml:"uses"`
				With map[string]any `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	for event := range workflow.On {
		if event != "schedule" && event != "workflow_dispatch" {
			t.Errorf("unexpected trigger %s", event)
		}
	}
	if len(workflow.Permissions) != 1 || workflow.Permissions["contents"] != "read" {
		t.Errorf("top-level permissions: %v", workflow.Permissions)
	}
	// TIDY_* are the script's fixture seams; GOSUMDB=off would drop verification.
	if strings.Contains(string(raw), "TIDY_GO") || strings.Contains(string(raw), "TIDY_REMOTE") {
		t.Error("the workflow must not set the fixture's TIDY_GOPROXY, TIDY_GOSUMDB or TIDY_REMOTE")
	}
	if workflow.Concurrency.Group != "dependabot-tidy" || workflow.Concurrency.CancelInProgress {
		t.Errorf("concurrency: %+v", workflow.Concurrency)
	}
	if len(workflow.Jobs) != 2 {
		t.Fatalf("jobs: want plan and apply, got %d", len(workflow.Jobs))
	}
	if !strings.Contains(workflow.Jobs["apply"].If, "needs.plan.outputs.prs != ''") {
		t.Errorf("apply must run only when plan found work: %q", workflow.Jobs["apply"].If)
	}
	for name, job := range workflow.Jobs {
		want := ""
		if name == "apply" {
			want = "nightly-release"
		}
		if job.Environment != want {
			t.Errorf("job %s environment %q, want %q", name, job.Environment, want)
		}
		for scope, level := range job.Permissions {
			if level != "read" {
				t.Errorf("job %s has %s: %s; writes go through the App token", name, scope, level)
			}
		}
		for _, step := range job.Steps {
			if name == "apply" && strings.HasPrefix(step.Uses, "actions/setup-go@") {
				t.Error("apply must not run go next to the App token")
			}
			if strings.HasPrefix(step.Uses, "actions/checkout@") &&
				(step.With["ref"] != "${{ github.event.repository.default_branch }}" || step.With["persist-credentials"] != false) {
				t.Errorf("job %s checkout must take the default branch without credentials: %v", name, step.With)
			}
		}
	}
}
