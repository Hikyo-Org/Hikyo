package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The scheduled watchdogs run these scripts; their fixtures stub gh.
func TestAlertScriptFixtures(t *testing.T) {
	for _, fixture := range []string{"check-workflow-startup_test.sh", "alert-issue_test.sh"} {
		t.Run(fixture, func(t *testing.T) {
			if output, err := exec.CommandContext(t.Context(), "sh", fixture).CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
		})
	}
}

// The watchdog finds workflows by text, so a trigger written in a form its
// match misses would go unwatched. Every workflow whose parsed `on` names
// pull_request_target must be in its list.
func TestStartupWatchdogCoversEveryPullRequestTargetWorkflow(t *testing.T) {
	root := repositoryRoot(t)
	output, err := exec.CommandContext(t.Context(), "sh", "check-workflow-startup.sh", "--list", filepath.Join(root, ".github/workflows")).Output()
	if err != nil {
		t.Fatal(err)
	}
	listed := strings.Fields(string(output))
	paths, err := filepath.Glob(filepath.Join(root, ".github/workflows/*.y*ml"))
	if err != nil || len(paths) == 0 {
		t.Fatal("no workflows found")
	}
	triggered := 0
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		// Decoding to Go values resolves anchors, aliases and merge keys.
		var workflow struct {
			On any `yaml:"on"`
		}
		if err := yaml.Unmarshal(raw, &workflow); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var events []string
		switch on := workflow.On.(type) {
		case string:
			events = []string{on}
		case []any:
			for _, event := range on {
				name, ok := event.(string)
				if !ok {
					t.Fatalf("%s: unexpected trigger %v", path, event)
				}
				events = append(events, name)
			}
		case map[string]any:
			for name := range on {
				events = append(events, name)
			}
		default:
			t.Fatalf("%s: unexpected `on` of type %T", path, on)
		}
		if !slices.Contains(events, "pull_request_target") {
			continue
		}
		triggered++
		if !slices.Contains(listed, filepath.Base(path)) {
			t.Errorf("%s triggers on pull_request_target but check-workflow-startup.sh does not watch it", filepath.Base(path))
		}
	}
	if triggered == 0 {
		t.Fatal("no workflow triggers on pull_request_target, so the watchdog has nothing to watch")
	}
}
