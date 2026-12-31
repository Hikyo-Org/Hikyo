package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLineRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, text string
		want             string // the one rule expected, or none
	}{
		{"em dash", "docs/a.md", "one \u2014 two", "em-dash"},
		{"em dash in generated code", "api/apigen/apigen.gen.go", "// one \u2014 two", ""},

		{"request seconds", "internal/server/transit.go", "delay = time.Duration(*req.Body.DelaySeconds) * time.Second", "boundary-duration"},
		{"converted seconds", "internal/adapter/x/client.go", "d := time.Duration(int64(n)) * time.Second", "boundary-duration"},
		{"constant seconds", "internal/server/transit.go", "delay = time.Duration(30) * time.Second", ""},
		{"seconds away from a boundary", "internal/service/ssh.go", "d := time.Duration(n) * time.Second", ""},
		{"seconds in a test", "internal/server/transit_test.go", "d := time.Duration(n) * time.Second", ""},

		{"detached", "internal/service/audit.go", "ctx = context.WithoutCancel(ctx)", "detached-context"}, // review-lint: allow detached-context: the fixture
		{"detached with a deadline", "internal/service/audit.go", "ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)", ""},

		{"rename blind in a workflow", ".github/workflows/a.yml", `run: git -C x diff --name-only a b`, "rename-blind-diff"},
		{"renames off in a workflow", ".github/workflows/a.yml", `run: git diff --no-renames --name-only a b`, ""},
		{"a tree diff has no renames", ".github/workflows/a.yml", `run: git diff-tree --name-only a b`, ""},

		{"macOS home", "docs/a.md", "run it in /Users/jane/code", "home-path"}, // review-lint: allow home-path: the fixture
		{"Linux home", "scripts/a.sh", "cd /home/jane/code", "home-path"},      // review-lint: allow home-path: the fixture
		{"runner home", ".github/workflows/a.yml", "path: /home/runner/work", ""},
		{"home in code", "web/src/a.ts", "'/Users/jane/code'", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ruleNames(checkLine(added{path: tc.path, number: 1, text: tc.text})); got != tc.want {
				t.Fatalf("rules %q, want %q", got, tc.want)
			}
		})
	}
}

func ruleNames(found []finding) string {
	var names []string
	for _, f := range found {
		names = append(names, f.rule)
	}
	return strings.Join(names, " ")
}

func TestShellFindings(t *testing.T) {
	t.Parallel()
	const sh = "#!/bin/sh\nset -eu\n"
	for _, tc := range []struct {
		name, file, script string
		want               string
	}{
		{"gh", "a.sh", sh + `tag=$(gh release list | head -n 1)`, "masked-pipeline"},
		{"curl", "a.sh", sh + `curl -fsS "$url" | jq .`, "masked-pipeline"},
		{"the GH_BIN override", "a.sh", sh + `"$GH_BIN" api x | grep y`, "masked-pipeline"},
		{"in a condition", "a.sh", sh + `if git ls-files | grep -q x; then :; fi`, "masked-pipeline"},
		{"in a loop condition", "a.sh", sh + `while git log | grep -q x; do :; done`, "masked-pipeline"},
		{"in backticks with an assignment", "a.sh", sh + "n=`FOO=1 git log | wc -l`", "masked-pipeline"},
		{"a hash in an argument", "a.sh", sh + `git log --grep "#1" | head`, "masked-pipeline"},
		{"continued", "a.sh", sh + "\"$GH_BIN\" api x --jq \\\n\t'any(.[])' | grep -Fx true || return 0", "masked-pipeline"},
		{"three commands report once", "a.sh", sh + `git log | sort | uniq`, "masked-pipeline"},
		{"in the hook", ".githooks/pre-push", sh + `git log | head`, "masked-pipeline"},
		{"in a subshell", "a.sh", sh + `(cd x && git log) | head -1`, "masked-pipeline"},
		{"in the middle", "a.sh", sh + `printf x | gh api --input - y | jq .`, "masked-pipeline"},
		{"before the last in a subshell", "a.sh", sh + `(cd x; git log >f; cat f) | wc -l`, "masked-pipeline"},
		{"only the last command", "a.sh", sh + `(cd x; cat f) | git hash-object --stdin`, ""},
		{"under timeout", "a.sh", sh + `timeout -k 1 5 gh api y | jq .`, "masked-pipeline"},
		{"under a variable timeout", "a.sh", sh + `timeout -s TERM "$limit" "$GH_BIN" api y | jq .`, "masked-pipeline"},
		{"pipefail undone later", "a.sh", "set -o pipefail\nset +o pipefail\n" + `gh api x | jq .`, "masked-pipeline"},
		{"pipefail switched off", "a.sh", "set +o pipefail\n" + `gh api x | jq .`, "masked-pipeline"},
		{"pipefail", "a.sh", "set -euo pipefail\n" + `gh release list | head -n 1`, ""},
		{"pipefail only in a comment", "a.sh", sh + "# sh has no pipefail\ngit log | head", "masked-pipeline"},
		{"a fixture", "a_test.sh", sh + `git log | head`, ""},
		{"jq pipe in single quotes", "a.sh", sh + `gh api x --jq '.[] | .name'`, ""},
		{"jq pipe in double quotes", "a.sh", sh + `gh api x --jq ".[] | .name"`, ""},
		{"or", "a.sh", sh + `git fetch origin || echo offline | tee log`, ""},
		{"the recommended fix", "a.sh", sh + `out=$(git log) && printf '%s' "$out" | head`, ""},
		{"git reads the pipe", "a.sh", sh + `printf x | git hash-object --stdin`, ""},
		{"a comment", "a.sh", sh + `# git ls-files | grep x`, ""},

		{"rename blind", "a.sh", sh + `git diff --name-only "$a" "$b" >"$out"`, "rename-blind-diff"},
		{"rename blind across lines", "a.sh", sh + "git -C x diff \\\n\t--name-only a b", "rename-blind-diff"},
		{"a pathspec does not help", "a.sh", sh + `git diff --name-only a b -- scripts/`, "rename-blind-diff"},
		{"rename blind in quotes", "a.sh", sh + `git diff "--name-only" a b`, "rename-blind-diff"},
		{"renames off", "a.sh", sh + `git diff --no-renames --name-only a b`, ""},
		{"a tree diff", "a.sh", sh + `git diff-tree --name-only a b`, ""},
		{"unparsable", "a.sh", sh + `if true; then`, "shell-syntax"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			all := map[int]bool{}
			for i := range strings.Count(tc.script, "\n") + 1 {
				all[i+1] = true
			}
			if got := ruleNames(shellFindings(tc.file, tc.script+"\n", all)); got != tc.want {
				t.Fatalf("rules %q, want %q", got, tc.want)
			}
			if got := ruleNames(shellFindings(tc.file, tc.script+"\n", map[int]bool{1: true})); got != "" && got != "shell-syntax" {
				t.Fatalf("reported %q on lines the branch did not add", got)
			}
		})
	}
}

// Only the added part of a command is reported, on the first line that is new.
func TestShellFindingsNameTheAddedLine(t *testing.T) {
	t.Parallel()
	script := "#!/bin/sh\ngh api x \\\n\t--jq .y |\n\tgrep z\n"
	for line, want := range map[int]int{2: 2, 3: 3, 4: 0} {
		got := 0
		for _, f := range shellFindings("a.sh", script, map[int]bool{line: true}) {
			got = f.number
		}
		if got != want {
			t.Errorf("line %d added: reported line %d, want %d", line, got, want)
		}
	}
}

func TestAllowNeedsTheRuleAndAReason(t *testing.T) {
	t.Parallel()
	f := finding{number: 4, from: 3, rule: "em-dash"}
	for content, want := range map[string]bool{
		"\n\n\nx // review-lint: allow em-dash: a quoted title":     true,
		"\n\nx \\ # review-lint: allow em-dash: a quoted title\n y": true,
		"\n# review-lint: allow em-dash: a quoted title\nx \\\n y":  true,
		"# review-lint: allow em-dash: too far above\n\nx \\\n y":   false,
		"\n\n\nx // review-lint: allow home-path: another rule":     false,
		"\n\n\nx // review-lint: allow em-dash:":                    false,
		"\n\n\nx\n// review-lint: allow em-dash: below, not above":  false,
	} {
		if got := allows(content, f); got != want {
			t.Errorf("%q: allowed=%t, want %t", content, got, want)
		}
	}
}

func TestDeadLinks(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"docs/a.md": "",
		"docs/b.md": "# Top\n## A `code` title, twice!\n## A code title, twice\n```\n# not a heading\n```\n<a id=\"named\"></a>\n" +
			"## Q &amp; A\n## Use &lt;name&gt; here\n## `a &amp; b`\n## `hikyo login <instance-url>`\n## _emph_ and **bold** snake_case\n\nSetext title\n---\n",
		"docs/two words.md": "", "docs/x&y.md": "",
	}
	names := []string{"docs/a.md", "docs/b.md", "docs/two words.md", "docs/x&y.md", "scripts/x.sh"}
	set := tree{files: withDirectories(names), read: func(p string) (string, error) { return files[p], nil }}
	for link, dead := range map[string]bool{
		"b.md": false, "./b.md#top": false, "../scripts": false, "/docs/b.md": false, "https://example.com/x": false,
		"b.md#a-code-title-twice": false, "b.md#a-code-title-twice-1": false, "b.md#named": false, "../scripts/x.sh#L3": false,
		"b.md#hikyo-login-instance-url": false, "b.md#emph-and-bold-snake_case": false, "b.md#setext-title": false, "two%20words.md": false,
		"b.md#q--a": false, "b.md#use-name-here": false, "b.md#a-amp-b": false, "x&amp;y.md": false, "b.md?plain=1#L1": false,
		"c.md": true, "b.md#absent": true, "b.md#not-a-heading": true, "/docs/x/": true, "#absent": true, "b.md#a-code-title-twice-2": true,
	} {
		for _, text := range []string{"see [it](" + link + ")\n", "[it]: " + link + "\n"} {
			found, err := deadLinks("docs/a.md", text, set)
			if err != nil {
				t.Fatal(err)
			}
			if (len(found) == 1) != dead {
				t.Errorf("%q: %v, want dead=%t", text, found, dead)
			}
		}
	}
	found, err := deadLinks("docs/a.md", "```\n[it](c.md)\n```\n`[it](c.md)`\n[^1]: a note\n[Note]: this is a remark\n", set)
	if err != nil || len(found) != 0 {
		t.Errorf("text that is not a link was reported: %v, %v", found, err)
	}
	found, err = deadLinks("docs/a.md", "```not a fence```\n[it](c.md 'title')\n", set)
	if err != nil || len(found) != 1 {
		t.Errorf("a dead link after inline code: %v, %v", found, err)
	}
}

// The tool on real commits: only what the branch adds counts, from the given
// head and not from the checkout, whatever the developer's git settings are.
func TestRunReadsTheRange(t *testing.T) {
	t.Chdir(t.TempDir())
	config := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(config, []byte("[color]\n\tui = always\n[diff]\n\tinterHunkContext = 9\n\tnoprefix = true\n[core]\n\twhitespace = -trailing-space\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR"} {
		t.Setenv(name, "") // restores the value afterwards
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	command := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func() {
		t.Helper()
		command("add", "-A")
		command("-c", "user.name=F", "-c", "user.email=f@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "x")
	}
	lint := func(base, head string) (int, []string) {
		t.Helper()
		var out strings.Builder
		code, err := run(t.Context(), []string{base, head}, &out)
		if code == 2 || (code == 1) != (err != nil) {
			t.Fatalf("exit %d with error %v", code, err)
		}
		var got []string
		for line := range strings.Lines(out.String()) {
			parts := strings.SplitN(line, ":", 4)
			got = append(got, parts[0]+":"+parts[1]+strings.TrimSuffix(parts[2], ":"))
		}
		return code, got
	}
	command("init", "-q", "-b", "main")
	write("docs/old.md", "old \u2014 line\n[dead](gone.md)\n")
	write("docs/untouched.md", "[section](guide.md#a-section)\n[dead](gone.md)\n")
	write("docs/guide.md", "## A section\n")
	write("docs/existing.html", "<p>\n")
	write("docs/sub/page.md", "text\n")
	write("scripts/gone.py", "pass\n")
	write("docs/links.md", "[directory](sub/)\n[script](../scripts/gone.py)\n")
	commit()
	command("switch", "-q", "-c", "work")
	write("docs/old.md", "old \u2014 line\n[dead](gone.md)\nnew \u2014 line \n++ b/looks-like-a-header\n[dead](gone.md)\n")
	write("docs/guide.md", "## A renamed section\n")
	write("docs/existing.html", "<p>edited\n")
	command("rm", "-q", "docs/sub/page.md", "scripts/gone.py")
	write(".gitattributes", "docs/art.txt -whitespace\n")
	write("docs/art.txt", "spaces matter   \n")
	write("docs/page.html", "<p>\n")
	write("docs/kept.html", "<!-- review-lint: allow docs-html: generated by a tool -->\n")
	write("docs/site/public/page.html", "<p>\n")
	write("scripts/tool", "#!/bin/sh\ngit log | head\n")
	write("scripts/data", "git log | head\n")
	write("scripts/a.sh", "#!/bin/sh\ngit log | head\n# review-lint: allow masked-pipeline: only a preview\ngit log | head\n")
	commit()
	command("switch", "-q", "main")
	write("docs/later.md", "a commit after the merge base \u2014 not the branch's\n")
	commit()
	write("docs/old.md", "uncommitted \u2014 edit\n")

	t.Chdir("docs") // the directory it runs in does not matter
	code, got := lint("main", "work")
	want := []string{
		"docs/links.md:1 dead-link", "docs/links.md:2 dead-link",
		"docs/old.md:3 em-dash", "docs/old.md:3 whitespace", "docs/old.md:5 dead-link",
		"docs/page.html:1 docs-html", "docs/untouched.md:1 dead-link", "scripts/a.sh:2 masked-pipeline", "scripts/tool:2 masked-pipeline",
	}
	if code != 1 || !slices.Equal(got, want) {
		t.Fatalf("exit %d, found %q, want %q", code, got, want)
	}
	if code, got := lint("main", "main"); code != 0 || len(got) != 0 {
		t.Fatalf("an empty range: exit %d, %v", code, got)
	}
	if code, err := run(t.Context(), []string{"absent", "work"}, io.Discard); code != 2 || err == nil {
		t.Fatalf("an unknown base: exit %d, %v", code, err)
	}
}

// Every tracked script, so a push is never refused for syntax the parser lacks.
func TestRepositoryScriptsParse(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "..")
	scripts := 0
	for _, file := range trackedFiles(t, root) {
		if info, err := os.Lstat(filepath.Join(root, file)); err != nil || !info.Mode().IsRegular() || !shell(file) && filepath.Ext(file) != "" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		if !script(file, string(body)) {
			continue
		}
		scripts++
		for _, f := range shellFindings(file, string(body), map[int]bool{}) {
			t.Error(f)
		}
	}
	if scripts < 50 {
		t.Fatalf("read only %d scripts", scripts)
	}
}

func trackedFiles(t *testing.T, root string) []string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "ls-files", "-z")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

// Every link in the repository. A pull request that changes only Markdown does not
// run Go tests; there the pre-push hook reports the links it breaks.
func TestRepositoryLinksResolve(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "..")
	files := trackedFiles(t, root)
	read := func(name string) (string, error) {
		body, err := os.ReadFile(filepath.Join(root, name))
		return string(body), err
	}
	set := tree{files: withDirectories(files), read: read}
	pages := 0
	for _, file := range files {
		if !strings.HasSuffix(file, ".md") {
			continue
		}
		body, err := read(file)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		found, err := deadLinks(file, body, set)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range found {
			t.Error(f)
		}
	}
	if pages < 100 {
		t.Fatalf("read only %d Markdown files", pages)
	}
}
