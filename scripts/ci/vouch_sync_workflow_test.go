package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The sync script and its stub-gh fixture: one branch and one pull request per author.
func TestVouchSyncFixture(t *testing.T) {
	t.Parallel()
	if output, err := exec.CommandContext(t.Context(), "sh", "vouch-sync_test.sh").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

// vouch-sync holds the App token and runs on pull_request_target, so it must run
// only the default branch's script, never interpolate event data into a shell,
// serialise its runs, and keep actions: write on the relay and dispatch jobs alone.
func TestVouchSyncWorkflowContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/vouch-sync.yml"))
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
				Uses string `yaml:"uses"`
				Run  string `yaml:"run"`
				With map[string]any
			}
		}
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"schedule", "workflow_dispatch", "pull_request_target"} {
		if _, ok := workflow.On[event]; !ok {
			t.Errorf("missing trigger %s", event)
		}
	}
	if len(workflow.On) != 3 {
		t.Errorf("unexpected triggers: %v", workflow.On)
	}
	if workflow.Permissions["contents"] != "read" || len(workflow.Permissions) != 1 {
		t.Errorf("top-level permissions: %v", workflow.Permissions)
	}
	// GitHub keeps one pending run per group. A label event's run in the shared group could
	// replace the pending sync that a `vouched` label started, and then skip.
	if workflow.Concurrency.Group != "${{ github.event_name == 'pull_request_target' && format('vouch-sync-relay-{0}', github.run_id) || 'vouch-sync' }}" || workflow.Concurrency.CancelInProgress {
		t.Errorf("concurrency: %+v", workflow.Concurrency)
	}
	// Only the relay runs on pull_request_target (the App environment admits main
	// only); every other job is excluded there. Only sync holds the environment
	// and so mints a token, and only when the read-only plan found work.
	for _, name := range []string{"relay", "plan", "sync", "dispatch"} {
		if _, ok := workflow.Jobs[name]; !ok {
			t.Fatalf("missing job %s", name)
		}
	}
	if len(workflow.Jobs) != 4 {
		t.Errorf("unexpected jobs: %v", workflow.Jobs)
	}
	relay := workflow.Jobs["relay"]
	if !strings.Contains(relay.If, "pull_request_target") || !strings.Contains(relay.If, "'vouched'") || len(relay.Steps) != 1 || relay.Steps[0].Uses != "" || !strings.Contains(relay.Steps[0].Run, "gh workflow run vouch-sync.yml --ref \"$DEFAULT_BRANCH\"") {
		t.Errorf("relay must be one checkout-free step started for the vouched label: %+v", relay)
	}
	if got := workflow.Jobs["plan"].If; got != "github.event_name != 'pull_request_target'" {
		t.Errorf("plan must skip pull_request_target: %q", got)
	}
	if sync := workflow.Jobs["sync"]; sync.Environment != "nightly-release" || sync.Needs != "plan" || sync.If != "needs.plan.outputs.changed == 'true'" {
		t.Errorf("sync must follow a plan that found changes: %+v", sync)
	}
	for _, name := range []string{"relay", "plan", "dispatch"} {
		if workflow.Jobs[name].Environment != "" {
			t.Errorf("job %s must not use an environment", name)
		}
	}
	if d := workflow.Jobs["dispatch"]; d.Needs != "plan" || !strings.Contains(d.If, "needs.plan.outputs.admit") {
		t.Errorf("dispatch must use the plan's admit list: %+v", d)
	}
	for name, job := range workflow.Jobs {
		_, writesActions := job.Permissions["actions"]
		if writesActions != (name == "dispatch" || name == "relay") {
			t.Errorf("job %s: actions permission %v", name, job.Permissions)
		}
		for _, step := range job.Steps {
			if strings.Contains(step.Run, "${{") {
				t.Errorf("job %s interpolates an expression into a script: %q", name, step.Run)
			}
			if strings.HasPrefix(step.Uses, "actions/checkout@") && (step.With["ref"] != "${{ github.event.repository.default_branch }}" || step.With["persist-credentials"] != false) {
				t.Errorf("job %s checks out something other than the default branch without dropping credentials", name)
			}
		}
	}
}
