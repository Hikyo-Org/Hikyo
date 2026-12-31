package ci_test

import (
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The write holder must stay merged-dev only, hold no write but issues (plus the
// pull-requests read its lookup needs), run no repository code and take the PR
// body only as data. It runs on the push a
// merge makes, because GitHub's default policy blocks pull_request_target in public
// repositories (#1697).
func TestDevCloseIssuesWorkflowBoundary(t *testing.T) {
	workflow := readYAMLMap(t, "dev-close-issues.yml")
	if want := (yamlMap{"push": yamlMap{"branches": []any{"dev"}}}); !reflect.DeepEqual(workflow["on"], want) {
		t.Fatalf("triggers = %v", workflow["on"])
	}
	jobs := jobsOf(workflow)
	job := asMap(jobs["close"])
	if len(jobs) != 1 || !reflect.DeepEqual(workflow["permissions"], yamlMap{"contents": "read"}) ||
		!reflect.DeepEqual(job["permissions"], yamlMap{"contents": "read", "issues": "write", "pull-requests": "read"}) {
		t.Fatalf("jobs or permissions widened: %v", workflow)
	}
	if _, ok := job["if"]; ok {
		t.Fatalf("job condition = %v; the script selects the pull request", job["if"])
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
	// #20 is closed, #30 is a pull request, #40 cannot be read and #50 cannot be closed. The markdown
	// call records the text it was sent and answers with GitHub's recorded render. The commit's
	// pull requests are $GH_PULLS.
	const stub = `#!/usr/bin/env bash
if [ "$1 $2 $3 $4 $5" = "api markdown -f mode=markdown -f" ]; then
	printf '%s' "${6#text=}" >"$GH_TEXT"
	[ "$GH_HTML" != fail ] || exit 1
	printf '%s' "$GH_HTML"
elif [ "$1" = api ]; then
	case "$2" in
		repos/o/r/commits/abc123/pulls?per_page=100) json=$GH_PULLS ;;
		# "edited" is when a pull request's description last changed, relative to its merge.
		graphql) json=$(jq -c '{data: {repository: {pullRequest: {lastEditedAt: ({after: "2026-01-03T00:00:00Z", same: "2026-01-02T00:00:00Z"}[.[0].edited // ""] // "2026-01-01T00:00:00Z"), mergedAt: "2026-01-02T00:00:00Z"}}}}' <<<"$GH_PULLS") ;;
		*/20) json='{"state":"closed"}' ;;
		*/30) json='{"state":"open","pull_request":{}}' ;;
		*/40) exit 1 ;;
		*) json='{"state":"open"}' ;;
	esac
	jq -r "$4" <<<"$json"
else
	printf '%s\n' "$*" >>"$GH_LOG"
	[ "$3" != 50 ] || exit 1
fi
`
	for _, tc := range []struct {
		// html is what GitHub's markdown API returned for body.
		name, body, html string
		closed           []string
		fails            bool
		// pulls overrides the commit's pull requests; nil means one merged PR #99 with body.
		pulls []map[string]any
	}{
		{"every keyword form", "close #1 closes #2\nClosed #3, FIX #4 fixes: #5 fixed #6 resolve #7 Resolves #8 resolved #9.", "<p>close #1 closes #2\nClosed #3, FIX #4 fixes: #5 fixed #6 resolve #7 Resolves #8 resolved #9.</p>\n", []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}, false, nil},
		{"each issue once", "Closes #1\r\nfixes #1", "<p>Closes #1\nfixes #1</p>\n", []string{"1"}, false, nil},
		{"only a keyword directly before a bare number", "See #1, prefix #2, disclosed #3, closes owner/repo#4, fixes https://github.com/o/r/issues/5, closes#6, closes\n#7, closes #8a, closes `x` #9", "<p>See #1, prefix #2, disclosed #3, closes owner/repo#4, fixes <a href=\"https://github.com/o/r/issues/5\">https://github.com/o/r/issues/5</a>, closes#6, closes\n#7, closes #8a, closes <code>x</code> #9</p>\n", nil, false, nil},
		// The link text is a number of whatever repository the link points at.
		{"a linked number is not bare", "Closes [#1](https://github.com/other/repo/issues/1), closes #2", "<p>Closes <a href=\"https://github.com/other/repo/issues/1\">#1</a>, closes #2</p>\n", []string{"2"}, false, nil},
		{"comments and code are ignored", "<!-- Closes #1 -->\n```\nfixes #2\n```\n~~~\nfixes #3\n~~~\n`closes #4`\n<!-- closes #5", "\n<pre><code>fixes #2\n</code></pre>\n<pre><code>fixes #3\n</code></pre>\n<p><code>closes #4</code></p>\n", nil, false, nil},
		{"indented code is ignored", "    fixes #2\n\tfixes #3\ntext\n\n    closes #4\n   closes #1\n\n  \tcloses #5", "<pre><code>fixes #2\nfixes #3\n</code></pre>\n<p>text</p>\n<pre><code>closes #4\n</code></pre>\n<p>closes #1</p>\n<pre><code>closes #5\n</code></pre>\n", []string{"1"}, false, nil},
		{"a fence closes only on a valid closing line", "```\n```bash\ncloses #1\n```\ncloses #2\n\n~~~\n~~~ y\ncloses #3\n~~~\n\n````\n```\ncloses #4\n````\ncloses #5", "<pre><code>```bash\ncloses #1\n</code></pre>\n<p>closes #2</p>\n<pre><code>~~~ y\ncloses #3\n</code></pre>\n<pre><code>```\ncloses #4\n</code></pre>\n<p>closes #5</p>\n", []string{"2", "5"}, false, nil},
		{"a closer must start the line and stand alone", "```\n    ```\ncloses #3\n> ```\ncloses #2\n```  closes #1", "<pre><code>    ```\ncloses #3\n&gt; ```\ncloses #2\n```  closes #1\n</code></pre>\n", nil, false, nil},
		{"inline code spans lines within a paragraph", "a ` b\ncloses #4 ` c ` d\n\n``a\ncloses #1\n`` closes #3", "<p>a <code>b closes #4</code> c ` d</p>\n<p><code>a closes #1 </code> closes #3</p>\n", []string{"3"}, false, nil},
		{"a comment opener inside a fence is code", "```\n<!--\n```\ncloses #1", "<pre><code>&lt;!--\n</code></pre>\n<p>closes #1</p>\n", []string{"1"}, false, nil},
		{"a fence quoted in inline code opens none", "Quote ``a ``` b`` or `x ``` y`\nCloses #5", "<p>Quote <code>a ``` b</code> or <code>x ``` y</code>\nCloses #5</p>\n", []string{"5"}, false, nil},
		{"a blockquoted keyword counts", "> closes #6", "<blockquote>\n<p>closes #6</p>\n</blockquote>\n", []string{"6"}, false, nil},
		{"closed issues and pull requests are left alone", "closes #20, closes #30, closes #1", "<p>closes #20, closes #30, closes #1</p>\n", []string{"1"}, false, nil},
		{"an unreadable issue fails the run after the others", "closes #40, closes #41", "<p>closes #40, closes #41</p>\n", []string{"41"}, true, nil},
		{"nested raw code is masked whole", "<pre>a<pre>b</pre>Closes #5</pre> closes #1\n\n<code>a<code>b</code>Closes #6</code> fixes #2", "<pre>a<pre>b</pre>Closes #5</pre> closes #1\n<p><code>a<code>b</code>Closes #6</code> fixes #2</p>\n", []string{"1", "2"}, false, nil},
		{"raw code-styled tags are masked", "<tt>Closes #19</tt> <samp>Closes #18</samp> <kbd>fixes #17</kbd> closes #3", "<p><tt>Closes #19</tt> <samp>Closes #18</samp> <kbd>fixes #17</kbd> closes #3</p>\n", []string{"3"}, false, nil},
		// GitHub balances its output; this synthetic render pins the fallback.
		{"an unclosed code opener masks the rest", "x", "<p>x <code>open closes #7</p>\n", nil, false, nil},
		{"a failed close fails the run after the others", "closes #50, closes #51", "<p>closes #50, closes #51</p>\n", []string{"50", "51"}, true, nil},
		{"a failed render fails the run", "closes #1", "fail", nil, true, nil},
		{"empty body", "", "", nil, false, nil},
		{"trailing newlines reach the renderer", "Closes #1\n\n", "<p>Closes #1</p>\n", []string{"1"}, false, nil},
		{"a push with no merged pull request fails", "", "", nil, true, []map[string]any{}},
		{"a pull request merged as another commit does not count", "", "", nil, true, []map[string]any{
			{"number": 98, "body": "closes #1", "merged_at": "t", "merge_commit_sha": "other", "base": map[string]any{"ref": "dev"}, "user": map[string]any{"login": "a"}}}},
		{"a pull request into another base does not count", "", "", nil, true, []map[string]any{
			{"number": 98, "body": "closes #1", "merged_at": "t", "merge_commit_sha": "abc123", "base": map[string]any{"ref": "main"}, "user": map[string]any{"login": "a"}}}},
		{"an unmerged pull request does not count", "", "", nil, true, []map[string]any{
			{"number": 98, "body": "closes #1", "merged_at": nil, "merge_commit_sha": "abc123", "base": map[string]any{"ref": "dev"}, "user": map[string]any{"login": "a"}}}},
		{"a null body closes nothing", "", "", nil, false, []map[string]any{
			{"number": 98, "body": nil, "merged_at": "t", "merge_commit_sha": "abc123", "base": map[string]any{"ref": "dev"}, "user": map[string]any{"login": "a"}}}},
		{"a description edited after the merge fails", "", "<p>closes #1</p>\n", nil, true, []map[string]any{
			{"number": 98, "body": "closes #1", "edited": "after", "merged_at": "t", "merge_commit_sha": "abc123", "base": map[string]any{"ref": "dev"}, "user": map[string]any{"login": "a"}}}},
		{"a description edited in the merge's second fails", "", "<p>closes #1</p>\n", nil, true, []map[string]any{
			{"number": 98, "body": "closes #1", "edited": "same", "merged_at": "t", "merge_commit_sha": "abc123", "base": map[string]any{"ref": "dev"}, "user": map[string]any{"login": "a"}}}},
		{"dependabot bodies are ignored", "", "<p>closes #1</p>\n", nil, false, []map[string]any{
			{"number": 98, "body": "closes #1", "merged_at": "t", "merge_commit_sha": "abc123", "base": map[string]any{"ref": "dev"}, "user": map[string]any{"login": "dependabot[bot]"}}}},
		{"body is data", "closes #1 $(touch pwned) `touch pwned`\n\"; touch pwned <b>x</b>", "<p>closes #1 $(touch pwned) <code>touch pwned</code>\n\"; touch pwned <b>x</b></p>\n", []string{"1"}, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			pulls := tc.pulls
			if pulls == nil {
				pulls = []map[string]any{{"number": 99, "body": tc.body, "merged_at": "t", "merge_commit_sha": "abc123", "base": map[string]any{"ref": "dev"}, "user": map[string]any{"login": "a"}}}
			}
			pullsJSON, err := json.Marshal(pulls)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-c", run)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"GH_LOG="+filepath.Join(dir, "log"), "GH_REPO=o/r", "MERGE_SHA=abc123", "GH_PULLS="+string(pullsJSON),
				"GH_TEXT="+filepath.Join(dir, "text"), "GH_HTML="+tc.html)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Fatal(err)
			}
			if (err != nil) != tc.fails {
				t.Fatalf("err = %v:\n%s", err, out)
			}
			// The script selects one pull request, the case's first. It is rendered, with its
			// body verbatim (a null body is empty, never "null"), exactly when the case passes
			// and that pull request is not Dependabot's.
			wantRender := tc.pulls == nil
			if len(pulls) > 0 && !tc.fails {
				user, _ := pulls[0]["user"].(map[string]any)
				wantRender = user["login"] != "dependabot[bot]"
			}
			text, err := os.ReadFile(filepath.Join(dir, "text"))
			if (err == nil) != wantRender || (wantRender && string(text) != tc.body) {
				t.Fatalf("rendered text = %q, %v; want rendered %v with %q", text, err, wantRender, tc.body)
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
