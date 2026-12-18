package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

// The tidy script and its stub-gh fixture: real git and go, no network.
func TestDependabotTidyFixture(t *testing.T) {
	if output, err := exec.CommandContext(t.Context(), "sh", "dependabot-tidy_test.sh").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

// dependabot-tidy runs go on pull request files, so only the apply job may hold
// the App environment, and no pull request event may start it.
func TestDependabotTidyWorkflowContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/dependabot-tidy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		On          map[string]any    `yaml:"on"`
		Permissions map[string]string `yaml:"permissions"`
		Jobs        map[string]struct {
			Environment string            `yaml:"environment"`
			Permissions map[string]string `yaml:"permissions"`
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
	}
}
