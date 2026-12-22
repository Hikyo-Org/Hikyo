package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The tidy script against a local origin, a stub go and a stub gh.
func TestDependabotDesktopTidyFixture(t *testing.T) {
	if output, err := exec.CommandContext(t.Context(), "sh", "dependabot-desktop-tidy_test.sh").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

// dependabot-desktop-tidy holds the App token, so it must run only the default
// branch's script on schedule or dispatch, never interpolate expressions into a
// shell, and keep the environment (and so the token) off the job that runs
// `go mod tidy` on pull request content.
func TestDependabotDesktopTidyWorkflowContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/dependabot-desktop-tidy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		On          map[string]any `yaml:"on"`
		Permissions map[string]string
		Concurrency struct {
			Group            string `yaml:"group"`
			CancelInProgress bool   `yaml:"cancel-in-progress"`
		}
		Jobs map[string]struct {
			If          string            `yaml:"if"`
			Needs       any               `yaml:"needs"`
			Environment string            `yaml:"environment"`
			Permissions map[string]string `yaml:"permissions"`
			Steps       []struct {
				If   string `yaml:"if"`
				Uses string `yaml:"uses"`
				Run  string `yaml:"run"`
				Env  map[string]string
				With map[string]any
			}
		}
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	_, scheduled := workflow.On["schedule"]
	_, dispatched := workflow.On["workflow_dispatch"]
	if !scheduled || !dispatched || len(workflow.On) != 2 {
		t.Errorf("triggers must be schedule and workflow_dispatch only: %v", workflow.On)
	}
	if workflow.Permissions["contents"] != "read" || len(workflow.Permissions) != 1 {
		t.Errorf("top-level permissions: %v", workflow.Permissions)
	}
	if workflow.Concurrency.Group != "dependabot-desktop-tidy" || workflow.Concurrency.CancelInProgress {
		t.Errorf("concurrency: %+v", workflow.Concurrency)
	}
	if len(workflow.Jobs) != 2 {
		t.Fatalf("unexpected jobs: %v", workflow.Jobs)
	}
	tidy := workflow.Jobs["tidy"]
	if tidy.Environment != "" {
		t.Error("tidy must not use an environment")
	}
	// A partial failure still uploads and pushes what was tidied, and dev may need
	// a newer Go than main's.
	for _, step := range tidy.Steps {
		if strings.HasPrefix(step.Uses, "actions/upload-artifact@") && step.If != "${{ !cancelled() && steps.tidy.outputs.changed == 'true' }}" {
			t.Errorf("upload must survive a partial tidy failure: %q", step.If)
		}
		if strings.Contains(step.Run, "dependabot-desktop-tidy.sh tidy") && step.Env["GOTOOLCHAIN"] != "auto" {
			t.Errorf("tidy step GOTOOLCHAIN: %q", step.Env["GOTOOLCHAIN"])
		}
	}
	if push := workflow.Jobs["push"]; push.Environment != "nightly-release" || push.Needs != "tidy" || push.If != "${{ !cancelled() && needs.tidy.outputs.changed == 'true' }}" {
		t.Errorf("push must follow a tidy that found changes: %+v", push)
	}
	for name, job := range workflow.Jobs {
		for scope, access := range job.Permissions {
			if access != "read" {
				t.Errorf("job %s: %s: %s (writes go through the App token)", name, scope, access)
			}
		}
		for _, step := range job.Steps {
			if strings.Contains(step.Run, "${{") {
				t.Errorf("job %s interpolates an expression into a script: %q", name, step.Run)
			}
			if strings.HasPrefix(step.Uses, "actions/checkout@") && (step.With["ref"] != "${{ github.event.repository.default_branch }}" || step.With["persist-credentials"] != false) {
				t.Errorf("job %s checks out something other than the default branch without dropping credentials", name)
			}
			if strings.HasPrefix(step.Uses, "actions/create-github-app-token@") && name != "push" {
				t.Errorf("job %s mints an App token", name)
			}
		}
	}
}
