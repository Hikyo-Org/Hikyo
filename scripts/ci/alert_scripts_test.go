package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The scheduled watchdogs run these scripts; their fixtures stub gh.
func TestAlertScriptFixtures(t *testing.T) {
	for _, fixture := range []string{"check-workflow-startup_test.sh"} {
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

// alertWorkflows open their alert inline (the checkout providing scripts/ci may be
// what failed) and close it with close-alert-issue.sh once the check passes.
var alertWorkflows = []string{"security-feed-freshness.yml", "startup-report.yml"}

type alertSteps struct{ open, closeTitle string }

func readAlertSteps(t *testing.T, name string) alertSteps {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var steps alertSteps
	closer := regexp.MustCompile(`^scripts/ci/close-alert-issue\.sh '([^']+)' `)
	for _, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if strings.Contains(step.Run, "gh issue create") {
				if steps.open != "" {
					t.Fatalf("%s has more than one step that opens an issue", name)
				}
				steps.open = step.Run
			}
			if m := closer.FindStringSubmatch(step.Run); m != nil {
				steps.closeTitle = m[1]
			}
		}
	}
	if steps.open == "" || steps.closeTitle == "" {
		t.Fatalf("%s needs an inline open step and a close-alert-issue.sh step", name)
	}
	return steps
}

var alertLine = regexp.MustCompile(`(?m)^(title|body)=.*\n`)

// One open implementation: the workflows' open steps differ only in title and body.
func TestAlertOpenStepsAreIdentical(t *testing.T) {
	first := alertLine.ReplaceAllString(readAlertSteps(t, alertWorkflows[0]).open, "")
	for _, name := range alertWorkflows[1:] {
		if other := alertLine.ReplaceAllString(readAlertSteps(t, name).open, ""); other != first {
			t.Errorf("%s's open step differs from %s's beyond title and body:\n%s\n---\n%s", name, alertWorkflows[0], other, first)
		}
	}
}

// Each case is a listing of open issues by page, and the writes the open step
// and close-alert-issue.sh must make for the workflow's title. A person, another
// app or a User with the bot's id cannot hold the alert; the server's creator
// filter is ignored (ignoreCreator) where it would otherwise hide that.
func TestAlertOpenAndClose(t *testing.T) {
	const repo = "Hikyo-Org/Hikyo"
	for _, name := range alertWorkflows {
		steps := readAlertSteps(t, name)
		title := regexp.MustCompile(`(?m)^title='([^']+)'$`).FindStringSubmatch(steps.open)
		if title == nil {
			t.Fatalf("%s: the open step names its issue in a title='...' line", name)
		}
		if steps.closeTitle != title[1] {
			t.Fatalf("%s: the close step closes %q, but the open step opens %q", name, steps.closeTitle, title[1])
		}
		body := evalAlertBody(t, steps.open)
		issue := func(number int, title, login string, id int, kind string, pr bool) string {
			fields := `{"number":` + strconv.Itoa(number) + `,"title":` + strconv.Quote(title) +
				`,"user":{"login":` + strconv.Quote(login) + `,"id":` + strconv.Itoa(id) + `,"type":"` + kind + `"}`
			if pr {
				fields += `,"pull_request":{}`
			}
			return fields + "}"
		}
		bot := func(number int, title string) string {
			return issue(number, title, "github-actions[bot]", 41898282, "Bot", false)
		}
		created := []string{"issue create --repo " + repo + " --title " + title[1] + " --body " + body}
		comment := func(n string) string { return "issue comment " + n + " --repo " + repo + " --body " + body }
		closed := func(n string) string { return "issue close " + n + " --repo " + repo + " --comment recovered" }
		for _, tc := range []struct {
			name          string
			pages         string
			ignoreCreator bool
			open, close   []string
		}{
			{"none open", `[[]]`, false, created, nil},
			{"bot issue", `[[` + bot(7, title[1]) + `]]`, false, []string{comment("7")}, []string{closed("7")}},
			{"bot issue with another title", `[[` + bot(7, title[1]+" (old)") + `]]`, false, created, nil},
			{"person's issue", `[[` + issue(5, title[1], "someone", 5, "User", false) + `]]`, true, created, nil},
			{"another app's issue", `[[` + issue(5, title[1], "dependabot[bot]", 49699333, "Bot", false) + `]]`, true, created, nil},
			{"user with the bot's id", `[[` + issue(5, title[1], "impostor", 41898282, "User", false) + `]]`, true, created, nil},
			{"bot pull request", `[[` + issue(7, title[1], "github-actions[bot]", 41898282, "Bot", true) + `]]`, false, created, nil},
			{"bot issue on page 2", `[[` + bot(6, "other") + `],[` + bot(7, title[1]) + `]]`, false, []string{comment("7")}, []string{closed("7")}},
			{"two bot issues", `[[` + bot(7, title[1]) + `,` + bot(9, title[1]) + `]]`, false, []string{comment("7"), comment("9")}, []string{closed("7"), closed("9")}},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				if writes, err := runAlert(t, "bash", []string{"-e", "-c", steps.open}, tc.pages, tc.ignoreCreator); err != nil || !slices.Equal(writes, tc.open) {
					t.Errorf("open step: %v\n got %q\nwant %q", err, writes, tc.open)
				}
				helper := filepath.Join(repositoryRoot(t), "scripts/ci/close-alert-issue.sh")
				if writes, err := runAlert(t, "sh", []string{helper, title[1], "recovered"}, tc.pages, tc.ignoreCreator); err != nil || !slices.Equal(writes, tc.close) {
					t.Errorf("close: %v\n got %q\nwant %q", err, writes, tc.close)
				}
			})
		}
		t.Run(name+"/failed listing", func(t *testing.T) {
			if writes, err := runAlert(t, "bash", []string{"-e", "-c", steps.open}, "", false); err == nil || len(writes) > 0 {
				t.Errorf("open step: a failed listing read as no issue (%v): %q", err, writes)
			}
			helper := filepath.Join(repositoryRoot(t), "scripts/ci/close-alert-issue.sh")
			if writes, err := runAlert(t, "sh", []string{helper, title[1], "recovered"}, "", false); err == nil || len(writes) > 0 {
				t.Errorf("close: a failed listing was accepted (%v): %q", err, writes)
			}
		})
	}
}

// evalAlertBody returns the open step's body with RUN_URL set, and requires the
// body to link the run.
func evalAlertBody(t *testing.T, script string) string {
	t.Helper()
	line := regexp.MustCompile(`(?m)^body=.*$`).FindString(script)
	command := exec.CommandContext(t.Context(), "bash", "-c", line+`; printf %s "$body"`)
	command.Env = append(os.Environ(), "RUN_URL="+alertRunURL)
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	body := string(output)
	if !strings.Contains(body, alertRunURL) {
		t.Fatalf("the alert body does not link the failed run: %q", body)
	}
	return body
}

const alertRunURL = "https://github.com/Hikyo-Org/Hikyo/actions/runs/1"

// runAlert runs one alert command in an empty directory (no checkout) with a
// stub gh. The stub answers only the paginated open-issue listing, from pages,
// applying the creator filter unless ignoreCreator; empty pages fail the listing.
// It returns the writes, each as its space-joined arguments.
func runAlert(t *testing.T, shell string, args []string, pages string, ignoreCreator bool) ([]string, error) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	stub := `#!/bin/sh
case "$*" in
'api --paginate --slurp repos/Hikyo-Org/Hikyo/issues?state=open&creator=github-actions%5Bbot%5D&per_page=100')
	[ -n "$PAGES" ] || { echo 'gh: server error (HTTP 500)' >&2; exit 1; }
	if [ -n "$IGNORE_CREATOR" ]; then printf '%s\n' "$PAGES"; else printf '%s\n' "$PAGES" | jq -c 'map(map(select(.user.login == "github-actions[bot]")))'; fi ;;
'issue create '* | 'issue comment '* | 'issue close '*) printf '%s\n' "$*" >>"$WRITES" ;;
*) echo "unexpected gh call: $*" >&2; exit 2 ;;
esac
`
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	writes := filepath.Join(dir, "writes")
	ignore := ""
	if ignoreCreator {
		ignore = "1"
	}
	command := exec.CommandContext(t.Context(), shell, args...)
	command.Dir = dir
	command.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "WRITES="+writes,
		"PAGES="+pages, "IGNORE_CREATOR="+ignore, "GITHUB_REPOSITORY=Hikyo-Org/Hikyo", "RUN_URL="+alertRunURL)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Logf("%s", output)
	}
	raw, readErr := os.ReadFile(writes)
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
	var lines []string
	if len(raw) > 0 {
		lines = strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	}
	return lines, err
}
