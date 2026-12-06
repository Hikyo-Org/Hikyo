package ci_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The write holder must stay merged-dev only, hold no more than the issue write,
// run no repository code and take the PR body only as data.
func TestDevCloseIssuesWorkflowBoundary(t *testing.T) {
	workflow := readYAMLMap(t, "dev-close-issues.yml")
	if want := (yamlMap{"pull_request_target": yamlMap{"types": []any{"closed"}, "branches": []any{"dev"}}}); !reflect.DeepEqual(workflow["on"], want) {
		t.Fatalf("triggers = %v", workflow["on"])
	}
	jobs := jobsOf(workflow)
	job := asMap(jobs["close"])
	if len(jobs) != 1 || !reflect.DeepEqual(workflow["permissions"], yamlMap{"contents": "read"}) ||
		!reflect.DeepEqual(job["permissions"], yamlMap{"contents": "read", "issues": "write"}) {
		t.Fatalf("jobs or permissions widened: %v", workflow)
	}
	if want := "${{ github.event.pull_request.merged == true && github.event.pull_request.user.login != 'dependabot[bot]' }}"; job["if"] != want {
		t.Fatalf("job condition = %v", job["if"])
	}
	if len(stepsOf(job)) != 1 {
		t.Fatal("expected only the closing step: no checkout, no action")
	}
	if err := checkPlainSteps("close", job, "name", "env", "run"); err != nil {
		t.Fatal(err)
	}
}

func TestDevCloseIssuesScript(t *testing.T) {
	run, _ := stepsOf(asMap(jobsOf(readYAMLMap(t, "dev-close-issues.yml"))["close"]))[0]["run"].(string)
	// #20 is closed, #30 is a pull request and #40 cannot be read.
	const stub = `#!/usr/bin/env bash
if [ "$1" = api ]; then
	case "$2" in
		*/20) json='{"state":"closed"}' ;;
		*/30) json='{"state":"open","pull_request":{}}' ;;
		*/40) exit 1 ;;
		*) json='{"state":"open"}' ;;
	esac
	jq -r "$4" <<<"$json"
else
	printf '%s\n' "$*" >>"$GH_LOG"
fi
`
	for _, tc := range []struct {
		name, body string
		closed     []string
		fails      bool
	}{
		{"every keyword form", "close #1 closes #2\nClosed #3, FIX #4 fixes: #5 fixed #6 resolve #7 Resolves #8 resolved #9.", []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}, false},
		{"each issue once", "Closes #1\r\nfixes #1", []string{"1"}, false},
		{"only a keyword directly before a bare number", "See #1, prefix #2, disclosed #3, closes owner/repo#4, fixes https://github.com/o/r/issues/5, closes#6, closes\n#7, closes #8a, closes `x` #9", nil, false},
		{"quoted text is ignored", "<!-- Closes #1 -->\n```\nfixes #2\n```\n~~~\nfixes #3\n~~~\n`closes #4`\n<!-- closes #5", nil, false},
		{"indented code is ignored", "    fixes #2\n\tfixes #3\ntext\n\n    closes #4\n   closes #1", []string{"1"}, false},
		{"double backtick code is ignored", "``closes #4`` and `` a ` closes #6 `` closes #1", []string{"1"}, false},
		{"masking adds no indentation", "   `label` closes #1\n   <!-- note --> closes #2", []string{"1", "2"}, false},
		{"a shorter fence does not close a longer one", "````\n```\ncloses #1\n```\n````\n~~~~\n~~~\ncloses #2\n~~~~\ncloses #3", []string{"3"}, false},
		{"a fence run in mid-line closes nothing", "```\necho \"```\"\ncloses #1\n> ```\ncloses #2", []string{"2"}, false},
		{"multiline inline code is ignored", "``a\ncloses #1\n`` and `b\r\ncloses #2` closes #3", []string{"3"}, false},
		{"a stray backtick pairs with nothing past a blank line", "a ` b\n\ncloses #1\n\nc ` d", []string{"1"}, false},
		// Known limit: an unclosed comment opener inside a fence hides the rest, leaving issues open.
		{"known limit: comment opener inside a fence", "```\n<!--\n```\ncloses #1", nil, false},
		{"a fence quoted in inline code opens none", "Quote ``a ``` b`` or `x ``` y`\nCloses #5", []string{"5"}, false},
		{"closed issues and pull requests are left alone", "closes #20, closes #30, closes #1", []string{"1"}, false},
		{"an unreadable issue fails the run after the others", "closes #40, closes #41", []string{"41"}, true},
		{"empty body", "", nil, false},
		{"body is data", "closes #1 $(touch pwned) `touch pwned`\n\"; touch pwned", []string{"1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-c", run)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"GH_LOG="+filepath.Join(dir, "log"), "GH_REPO=o/r", "PR_NUMBER=99", "MERGE_SHA=abc123", "PR_BODY="+tc.body)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Fatal(err)
			}
			if (err != nil) != tc.fails {
				t.Fatalf("err = %v:\n%s", err, out)
			}
			var want strings.Builder
			for _, number := range tc.closed {
				want.WriteString("issue close " + number + " --reason completed --comment Closed by #99, merged into dev as abc123\n")
			}
			log, err := os.ReadFile(filepath.Join(dir, "log"))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if string(log) != want.String() {
				t.Fatalf("closes:\n%s\nwant:\n%s\noutput:\n%s", log, want.String(), out)
			}
			if _, err := os.Stat(filepath.Join(dir, "pwned")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("the body was executed")
			}
		})
	}
}
