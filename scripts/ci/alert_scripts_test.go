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
	t.Parallel()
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
	var triggered []string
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
		triggered = append(triggered, filepath.Base(path))
	}
	if len(triggered) == 0 {
		t.Fatal("no workflow triggers on pull_request_target, so the watchdog has nothing to watch")
	}
	slices.Sort(listed)
	slices.Sort(triggered)
	if !slices.Equal(listed, triggered) {
		t.Errorf("check-workflow-startup.sh watches %v, but the workflows triggering on pull_request_target are %v", listed, triggered)
	}
}

// An alert workflow opens its issue inline in a step that runs on failure (the
// checkout providing scripts/ci may be what failed) and closes it with
// close-alert-issue.sh in a step that runs on success. Every workflow that uses
// the helper is one; none may be skipped by a hard-coded list.
type alertWorkflow struct {
	name, open, title, body string
	close, closeComment     string
}

type alertStep struct {
	Name string            `yaml:"name"`
	If   string            `yaml:"if"`
	Env  map[string]string `yaml:"env"`
	Run  string            `yaml:"run"`
}

const (
	alertRepo   = "o/r"
	alertRunURL = "https://github.com/o/r/actions/runs/1"
	runURLExpr  = "${{ github.server_url }}/${{ github.repository }}/actions/runs/${{ github.run_id }}"
)

// A title line and a body line that only set text: escapes are limited to
// backtick, quote, backslash and dollar, and the only expansion is $RUN_URL.
var (
	alertTitleLine = regexp.MustCompile(`(?m)^title='([^'\n]+)'\n`)
	bodyText       = "(?:[^\"$\\\\`\\n]|\\\\[`\"\\\\$])*"
	alertBodyLine  = regexp.MustCompile(`(?m)^body="` + bodyText + `\$RUN_URL` + bodyText + `"\n`)
	alertCloseRun  = regexp.MustCompile(`^scripts/ci/close-alert-issue\.sh '([^'\n]+)' ("` + bodyText + `\$RUN_URL` + bodyText + `")$`)
)

func alertWorkflows(t *testing.T) []alertWorkflow {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(repositoryRoot(t), ".github/workflows/*.y*ml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflows []alertWorkflow
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "close-alert-issue.sh") {
			continue
		}
		name := filepath.Base(path)
		var parsed struct {
			Jobs map[string]struct {
				Steps []alertStep `yaml:"steps"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var open, closer []alertStep
		for _, job := range parsed.Jobs {
			for _, step := range job.Steps {
				if strings.Contains(step.Run, "gh issue create") {
					open = append(open, step)
				}
				if strings.Contains(step.Run, "close-alert-issue.sh") {
					closer = append(closer, step)
				}
			}
		}
		if len(open) != 1 || len(closer) != 1 {
			t.Fatalf("%s: want one inline open step and one close-alert-issue.sh step, have %d and %d", name, len(open), len(closer))
		}
		if open[0].If != "failure()" {
			t.Errorf("%s: the open step must run on failure, has if: %q", name, open[0].If)
		}
		if closer[0].If != "" && closer[0].If != "success()" {
			t.Errorf("%s: the close step must run only on success, has if: %q", name, closer[0].If)
		}
		for _, step := range []alertStep{open[0], closer[0]} {
			if step.Env["RUN_URL"] != runURLExpr || step.Env["GH_TOKEN"] != "${{ github.token }}" {
				t.Errorf("%s: step %q must set RUN_URL to this run and GH_TOKEN to the job token, has %v", name, step.Name, step.Env)
			}
		}
		titles := alertTitleLine.FindAllStringSubmatch(open[0].Run, -1)
		bodies := alertBodyLine.FindAllString(open[0].Run, -1)
		if len(titles) != 1 || len(bodies) != 1 {
			t.Fatalf("%s: the open step needs exactly one plain title='...' line and one body=\"...$RUN_URL...\" line", name)
		}
		closing := alertCloseRun.FindStringSubmatch(strings.TrimSpace(closer[0].Run))
		if closing == nil {
			t.Fatalf("%s: the close step must be exactly close-alert-issue.sh '<title>' \"<comment with $RUN_URL>\", has %q", name, closer[0].Run)
		}
		if closing[1] != titles[0][1] {
			t.Errorf("%s: the close step closes %q, but the open step opens %q", name, closing[1], titles[0][1])
		}
		workflows = append(workflows, alertWorkflow{
			name: name, open: open[0].Run, title: titles[0][1], body: expandRunURL(t, "body="+strings.TrimPrefix(strings.TrimSuffix(bodies[0], "\n"), "body=")),
			close: closer[0].Run, closeComment: expandRunURL(t, "body="+closing[2]),
		})
	}
	if len(workflows) < 2 {
		t.Fatalf("want the alert workflows security-feed-freshness.yml and startup-report.yml, found %d", len(workflows))
	}
	return workflows
}

// expandRunURL evaluates a body="..." assignment with this test's RUN_URL.
func expandRunURL(t *testing.T, assignment string) string {
	t.Helper()
	command := exec.CommandContext(t.Context(), "bash", "-c", assignment+`; printf %s "$body"`)
	command.Env = append(os.Environ(), "RUN_URL="+alertRunURL)
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(output)
}

// One open implementation: the open steps differ only in their title and body lines.
func TestAlertOpenStepsAreIdentical(t *testing.T) {
	workflows := alertWorkflows(t)
	strip := func(run string) string {
		return alertBodyLine.ReplaceAllString(alertTitleLine.ReplaceAllString(run, ""), "")
	}
	first := strip(workflows[0].open)
	for _, other := range workflows[1:] {
		if got := strip(other.open); got != first {
			t.Errorf("%s's open step differs from %s's beyond title and body:\n%s\n---\n%s", other.name, workflows[0].name, got, first)
		}
	}
}

// Each case is a listing of open issues by page, and the writes the open step and
// the close step must make. A person, another app, or an account with only some of
// the bot's login, id and type cannot hold the alert; the server's creator filter
// (by login) is ignored (ignoreCreator) where it would otherwise hide that.
func TestAlertOpenAndClose(t *testing.T) {
	for _, workflow := range alertWorkflows(t) {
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
		title := workflow.title
		created := []string{"issue create --repo " + alertRepo + " --title " + title + " --body " + workflow.body}
		comment := func(n string) string {
			return "issue comment " + n + " --repo " + alertRepo + " --body " + workflow.body
		}
		closed := func(n string) string {
			return "issue close " + n + " --repo " + alertRepo + " --comment " + workflow.closeComment
		}
		for _, tc := range []struct {
			name          string
			pages         string
			ignoreCreator bool
			open, close   []string
		}{
			{"none open", `[[]]`, false, created, nil},
			{"bot issue", `[[` + bot(7, title) + `]]`, false, []string{comment("7")}, []string{closed("7")}},
			{"bot issue with another title", `[[` + bot(7, title+" (old)") + `]]`, false, created, nil},
			{"person's issue", `[[` + issue(5, title, "someone", 5, "User", false) + `]]`, true, created, nil},
			{"another app's issue", `[[` + issue(5, title, "dependabot[bot]", 49699333, "Bot", false) + `]]`, true, created, nil},
			{"user with the bot's id", `[[` + issue(5, title, "impostor", 41898282, "User", false) + `]]`, true, created, nil},
			{"bot's login with another id", `[[` + issue(5, title, "github-actions[bot]", 49699333, "Bot", false) + `]]`, false, created, nil},
			{"bot's login and id as a user", `[[` + issue(5, title, "github-actions[bot]", 41898282, "User", false) + `]]`, false, created, nil},
			{"bot pull request", `[[` + issue(7, title, "github-actions[bot]", 41898282, "Bot", true) + `]]`, false, created, nil},
			{"bot issue on page 2", `[[` + bot(6, "other") + `],[` + bot(7, title) + `]]`, false, []string{comment("7")}, []string{closed("7")}},
			{"two bot issues", `[[` + bot(7, title) + `,` + bot(9, title) + `]]`, false, []string{comment("7"), comment("9")}, []string{closed("7"), closed("9")}},
		} {
			t.Run(workflow.name+"/"+tc.name, func(t *testing.T) {
				for _, step := range []struct {
					kind, run string
					want      []string
				}{{"open", workflow.open, tc.open}, {"close", workflow.close, tc.close}} {
					if writes, err := runWatchdogAlert(t, step.run, tc.pages, tc.ignoreCreator); err != nil || !slices.Equal(writes, step.want) {
						t.Errorf("%s step: %v\n got %q\nwant %q", step.kind, err, writes, step.want)
					}
				}
			})
		}
		// A listing that fails, or answers with something other than pages of
		// issues, must stop the step: it must never read as "no issue".
		for _, unreadable := range []string{"", "not json", `{"message":"Bad credentials"}`, `[[1]]`, `[{"number":7}]`} {
			t.Run(workflow.name+"/unreadable listing "+strconv.Quote(unreadable), func(t *testing.T) {
				for _, run := range []string{workflow.open, workflow.close} {
					if writes, err := runWatchdogAlert(t, run, "raw:"+unreadable, false); err == nil || len(writes) > 0 {
						t.Errorf("a listing of %q was accepted (%v), writes %q, by:\n%s", unreadable, err, writes, run)
					}
				}
			})
		}
	}
}

// runWatchdogAlert runs a step's script as Actions does (bash -e) with gh stubbed, in
// a directory holding only scripts/ci/close-alert-issue.sh (the open step must not
// need it). The stub answers only the paginated open-issue listing, from pages,
// filtering by creator login unless ignoreCreator; "raw:" pages are sent as they
// are, and "raw:" alone fails the request. It returns each write's arguments.
func runWatchdogAlert(t *testing.T, script, pages string, ignoreCreator bool) ([]string, error) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	stub := `#!/bin/sh
case "$*" in
'api --paginate --slurp repos/o/r/issues?state=open&creator=github-actions%5Bbot%5D&per_page=100')
	case $PAGES in
	raw:) echo 'gh: server error (HTTP 500)' >&2; exit 1 ;;
	raw:*) printf '%s\n' "${PAGES#raw:}" ;;
	*) if [ -n "$IGNORE_CREATOR" ]; then printf '%s\n' "$PAGES"; else printf '%s\n' "$PAGES" | jq -c 'map(map(select(.user.login == "github-actions[bot]")))'; fi ;;
	esac ;;
'issue create '* | 'issue comment '* | 'issue close '*) printf '%s\n' "$*" >>"$WRITES" ;;
*) echo "unexpected gh call: $*" >&2; exit 2 ;;
esac
`
	helper, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci/close-alert-issue.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for file, content := range map[string][]byte{filepath.Join(bin, "gh"): []byte(stub), filepath.Join(dir, "scripts/ci/close-alert-issue.sh"): helper} {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, content, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writes := filepath.Join(dir, "writes")
	ignore := ""
	if ignoreCreator {
		ignore = "1"
	}
	command := exec.CommandContext(t.Context(), "bash", "-e", "-c", script)
	command.Dir = dir
	command.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "WRITES="+writes,
		"PAGES="+pages, "IGNORE_CREATOR="+ignore, "GITHUB_REPOSITORY="+alertRepo, "RUN_URL="+alertRunURL)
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
