package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// A failed checkout also fails the job, but leaves no scripts/ci: each step that
// opens an alert must still open or update its issue without the shared helper.
func TestAlertStepsReportWithoutCheckout(t *testing.T) {
	root := repositoryRoot(t)
	paths, err := filepath.Glob(filepath.Join(root, ".github/workflows/*.y*ml"))
	if err != nil {
		t.Fatal(err)
	}
	titled := regexp.MustCompile(`(?m)^title='([^']+)'$`)
	found := 0
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "alert-issue.sh") {
			continue
		}
		var workflow struct {
			Jobs map[string]struct {
				Steps []struct {
					Name string `yaml:"name"`
					Run  string `yaml:"run"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(raw, &workflow); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		opens := 0
		for _, job := range workflow.Jobs {
			for _, step := range job.Steps {
				if !strings.Contains(step.Run, "alert-issue.sh open") && !strings.Contains(step.Run, "gh issue create") {
					continue
				}
				opens++
				t.Run(filepath.Base(path)+"/"+step.Name, func(t *testing.T) {
					title := titled.FindStringSubmatch(step.Run)
					if title == nil {
						t.Fatalf("the step names its issue in a title='...' line:\n%s", step.Run)
					}
					if log, err := runWatchdogAlertStep(t, step.Run, title[1], "none", false); err != nil || !strings.Contains(log, "gh issue create --repo Hikyo-Org/Hikyo --title "+title[1]+" --body ") {
						t.Errorf("without a checkout and with no open issue, no issue was created (%v):\n%s", err, log)
					}
					if log, err := runWatchdogAlertStep(t, step.Run, title[1], "bot", false); err != nil || !strings.Contains(log, "gh issue comment 7 --repo Hikyo-Org/Hikyo --body ") || strings.Contains(log, "issue create") {
						t.Errorf("without a checkout, the open bot issue was not updated (%v):\n%s", err, log)
					}
					if log, err := runWatchdogAlertStep(t, step.Run, title[1], "person", false); err != nil || !strings.Contains(log, "gh issue create ") || strings.Contains(log, "issue comment") {
						t.Errorf("without a checkout, someone else's issue with the same title suppressed the alert (%v):\n%s", err, log)
					}
					if log, err := runWatchdogAlertStep(t, step.Run, title[1], "fail", false); err == nil || strings.Contains(log, "issue create") {
						t.Errorf("without a checkout, a failed listing read as no issue:\n%s", log)
					}
					if log, err := runWatchdogAlertStep(t, step.Run, title[1], "none", true); err != nil || !strings.HasPrefix(log, "helper open "+title[1]+" ") || strings.Contains(log, "gh ") {
						t.Errorf("with a checkout, the shared helper was not used (%v):\n%s", err, log)
					}
				})
			}
		}
		// A workflow that closes its alert through the helper must also open it.
		if opens == 0 {
			t.Errorf("%s uses alert-issue.sh but has no step that opens its issue", filepath.Base(path))
		}
		found += opens
	}
	if found == 0 {
		t.Fatal("no workflow step opens an alert issue")
	}
}

// runWatchdogAlertStep runs a step's script as Actions does (bash -e) in a fresh
// directory, with gh stubbed and, for a checkout, a stub helper. The listing is
// none, an open bot issue #7 or a person's #8 with the title, or a failed request.
// It returns the logged gh and helper calls.
func runWatchdogAlertStep(t *testing.T, script, title, listing string, checkout bool) (string, error) {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls.log")
	bin := filepath.Join(dir, "bin")
	stub := `#!/bin/sh
printf 'gh %s\n' "$*" >>"$CALLS"
[ "$1" = api ] || exit 0
case $LISTING in
none) echo '[[]]' ;;
bot) jq -n --arg title "$TITLE" '[[{number: 7, title: $title, user: {login: "github-actions[bot]", id: 41898282, type: "Bot"}}]]' ;;
person) jq -n --arg title "$TITLE" '[[{number: 8, title: $title, user: {login: "someone", id: 5, type: "User"}}]]' ;;
*) echo 'gh: server error (HTTP 500)' >&2; exit 1 ;;
esac
`
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	if checkout {
		helper := filepath.Join(dir, "scripts/ci/alert-issue.sh")
		if err := os.MkdirAll(filepath.Dir(helper), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf 'helper %s\\n' \"$*\" >>\"$CALLS\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	command := exec.CommandContext(t.Context(), "bash", "-e", "-c", script)
	command.Dir = dir
	command.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "CALLS="+calls,
		"LISTING="+listing, "TITLE="+title, "GITHUB_REPOSITORY=Hikyo-Org/Hikyo", "RUN_URL=https://example.invalid/run")
	output, err := command.CombinedOutput()
	logged, readErr := os.ReadFile(calls)
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
	return string(logged) + string(output), err
}
