// review-lint reports, on the lines a branch adds, defects that recurred in
// pull request review and that the text of a line is enough to show. Each rule
// names the reviews it came from. The rest of what reviewers find needs reading:
// see .agents/skills/coderabbit-preflight.
//
//	review-lint BASE [HEAD]
//
// It reads both commits from the object database, so the checkout it runs in
// does not matter. A line that is right as it stands says so, on that line or in
// a comment on the line above: "review-lint: allow RULE: reason".
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// added is one line the branch adds.
type added struct {
	path   string
	number int
	text   string
}

type rule struct {
	name    string
	message string
	match   func(added) bool
}

type finding struct {
	path    string
	number  int
	rule    string
	message string
	from    int    // the first line of the command it is about, when not number
	target  string // the file a dead link points at
}

func (f finding) String() string {
	return fmt.Sprintf("%s:%d: %s: %s", f.path, f.number, f.rule, f.message)
}

var (
	boundaryDuration = regexp.MustCompile(`time\.Duration\([^()]*[A-Za-z_*][^()]*(\([^()]*\))?[^()]*\)\s*\*\s*time\.(Second|Minute|Hour|Millisecond)`)
	contextDeadline  = regexp.MustCompile(`context\.With(Timeout|Deadline)`)
	nameOnlyDiff     = regexp.MustCompile(`\bgit\s(?:[^|;&]*\s)?diff\s[^|;&]*--name-only\b`)
	shebang          = regexp.MustCompile(`^#!\S*(?:/| )(?:ba|da)?sh\b`)
	homePath         = regexp.MustCompile(`(?:/Users|/home)/([A-Za-z][\w.-]*)/`)
	commentLine      = regexp.MustCompile(`^\s*(#|//|/\*|\*|<!--|--)`)
	allowed          = regexp.MustCompile(`review-lint: allow ([a-z-]+): \S`)
)

// Accounts that belong to an image, a runner or an example, not to a person.
var sharedHomes = []string{"runner", "hikyo", "nonroot", "node", "user", "you", "me", "alice", "example"}

const (
	renameBlind = "a rename hides the old path; add --no-renames"
	maskedPipe  = "without pipefail a failure here reads as empty output; store the output first, or use bash with pipefail"
)

var rules = []rule{
	{"em-dash", "AGENTS.md rules out em dashes; use a comma, a colon or two sentences", func(l added) bool { // #1464
		return !generated(l.path) && strings.Contains(l.text, "\u2014")
	}},
	{"boundary-duration", "a number from a request or provider can overflow here; range-check it first, as internal/server/duration.go does", func(l added) bool { // #822, #825, #826, #830
		return production(l.path) && (strings.HasPrefix(l.path, "internal/server/") || strings.HasPrefix(l.path, "internal/adapter/")) && boundaryDuration.MatchString(l.text)
	}},
	{"detached-context", "work detached from cancellation needs its own deadline; wrap it in context.WithTimeout", func(l added) bool { // #2128, #2316
		return production(l.path) && strings.Contains(l.text, "context.WithoutCancel(") && !contextDeadline.MatchString(l.text) // review-lint: allow detached-context: the rule itself
	}},
	{"rename-blind-diff", renameBlind, func(l added) bool { // #1606; shell files are parsed, see shellFindings
		return yaml(l.path) && !strings.HasPrefix(strings.TrimSpace(l.text), "#") && nameOnlyDiff.MatchString(l.text) && !strings.Contains(l.text, "--no-renames")
	}},
	{"home-path", "a personal home directory does not belong in the repository", func(l added) bool { // #882, #924
		if !shell(l.path) && !yaml(l.path) && !markdown(l.path) {
			return false
		}
		return slices.ContainsFunc(homePath.FindAllStringSubmatch(l.text, -1), func(m []string) bool { return !slices.Contains(sharedHomes, m[1]) })
	}},
}

func generated(p string) bool {
	return strings.Contains(p, "testdata/") || strings.HasSuffix(p, ".gen.go") || strings.HasSuffix(p, "_gen.go")
}
func production(p string) bool {
	return strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") && !generated(p)
}
func shell(p string) bool {
	return strings.HasSuffix(p, ".sh") || strings.HasSuffix(p, ".sh.in") || strings.HasPrefix(p, ".githooks/")
}

// script also knows a shell script without an extension, by its first line.
func script(p, body string) bool {
	return shell(p) || path.Ext(p) == "" && shebang.MatchString(body)
}
func yaml(p string) bool     { return strings.HasSuffix(p, ".yml") || strings.HasSuffix(p, ".yaml") }
func markdown(p string) bool { return strings.HasSuffix(p, ".md") || strings.HasSuffix(p, ".mdx") }

// allows reports whether the finding's lines, or the line above them, say that
// the rule does not apply there.
func allows(content string, f finding) bool {
	lines := strings.Split(content, "\n")
	from := f.number
	if f.from > 0 {
		from = min(from, f.from)
	}
	for i := max(from-1, 1); i <= f.number && i <= len(lines); i++ {
		if i < from && !commentLine.MatchString(lines[i-1]) {
			continue // the comment at the end of another line speaks for that line
		}
		if m := allowed.FindStringSubmatch(lines[i-1]); m != nil && m[1] == f.rule {
			return true
		}
	}
	return false
}

// shellFindings parses a script and reports, for commands on added lines, a
// pipeline that hides a failing gh, git or curl (#1622, #2025) and a list of
// changed files that misses renames (#1606).
func shellFindings(file, content string, added map[int]bool) []finding {
	first := func(from, to uint) int {
		for i := int(from); i <= int(to); i++ { //nolint:gosec // line numbers of a parsed file
			if added[i] {
				return i
			}
		}
		return 0
	}
	script, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(content), file)
	if err != nil {
		line := 1
		for line < strings.Count(content, "\n") && !added[line] {
			line++
		}
		return []finding{{path: file, number: line, rule: "shell-syntax", message: "cannot parse this script: " + err.Error()}}
	}
	pipefail, undone := false, false
	syntax.Walk(script, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok && commandName(call) == "set" {
			for i, word := range call.Args[1:] { // set -o pipefail, never undone by set +o pipefail
				if text(word) == "pipefail" {
					on := strings.HasPrefix(text(call.Args[i]), "-")
					pipefail, undone = on && !undone, undone || !on
				}
			}
		}
		return true
	})
	var found []finding
	seen := map[*syntax.CallExpr]bool{}
	syntax.Walk(script, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.BinaryCmd:
			if pipefail || strings.HasSuffix(file, "_test.sh") || !pipes(n) {
				return true
			}
			// Only the last command of a pipeline decides its result.
			for _, call := range calls(n.X) {
				if name := commandName(call); seen[call] || name != "gh" && name != "$GH_BIN" && name != "git" && name != "curl" {
					continue
				}
				seen[call] = true
				if at := first(call.Pos().Line(), n.OpPos.Line()); at > 0 {
					found = append(found, finding{path: file, number: at, rule: "masked-pipeline", message: maskedPipe, from: int(call.Pos().Line())}) //nolint:gosec // a line number
				}
			}
		case *syntax.CallExpr:
			if commandName(n) != "git" {
				return true
			}
			has := func(arg string) bool {
				return slices.ContainsFunc(n.Args, func(w *syntax.Word) bool { return text(w) == arg })
			}
			if has("diff") && has("--name-only") && !has("--no-renames") {
				if at := first(n.Pos().Line(), n.End().Line()); at > 0 {
					found = append(found, finding{path: file, number: at, rule: "rename-blind-diff", message: renameBlind, from: int(n.Pos().Line())}) //nolint:gosec // a line number
				}
			}
		}
		return true
	})
	return found
}

func pipes(cmd *syntax.BinaryCmd) bool { return cmd.Op == syntax.Pipe || cmd.Op == syntax.PipeAll }

// calls are the commands whose failure stmt can report, under set -e those before
// the last one too.
func calls(stmt *syntax.Stmt) []*syntax.CallExpr {
	all := func(stmts []*syntax.Stmt) (found []*syntax.CallExpr) {
		for _, s := range stmts {
			found = append(found, calls(s)...)
		}
		return found
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		return []*syntax.CallExpr{cmd}
	case *syntax.Subshell:
		return all(cmd.Stmts)
	case *syntax.Block:
		return all(cmd.Stmts)
	case *syntax.BinaryCmd:
		return append(calls(cmd.X), calls(cmd.Y)...)
	}
	return nil
}

// commandName is the command a call runs: its name, or "$NAME" for a variable.
// It looks through command and timeout.
func commandName(call *syntax.CallExpr) string {
	args := call.Args
	for len(args) > 0 {
		switch name := text(args[0]); {
		case name == "command":
			args = args[1:]
		case name == "timeout" || name == "gtimeout":
			args = args[1:]
			for len(args) > 1 && strings.HasPrefix(text(args[0]), "-") {
				if option := text(args[0]); option == "-k" || option == "-s" {
					args = args[1:] // its value
				}
				args = args[1:]
			}
			args = args[min(1, len(args)):] // the duration
		default:
			return name
		}
	}
	return ""
}

// text is a word without its quotes: a literal, or "$NAME" for one variable.
func text(word *syntax.Word) string {
	parts := word.Parts
	if len(parts) == 1 {
		switch quoted := parts[0].(type) {
		case *syntax.SglQuoted:
			return quoted.Value
		case *syntax.DblQuoted:
			parts = quoted.Parts
		}
	}
	if len(parts) != 1 {
		return ""
	}
	switch part := parts[0].(type) {
	case *syntax.Lit:
		return part.Value
	case *syntax.ParamExp:
		if part.Param != nil {
			return "$" + part.Param.Value
		}
	}
	return ""
}

func checkLine(l added) []finding {
	var found []finding
	for _, r := range rules {
		if r.match(l) {
			found = append(found, finding{path: l.path, number: l.number, rule: r.name, message: r.message})
		}
	}
	return found
}

var (
	diffTarget = regexp.MustCompile(`^\+\+\+ (?:b/(.*?)|/dev/null)\t?$`)
	diffHunk   = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
)

// parseDiff reads a -U0 diff. It counts each hunk's lines, so an added line that
// looks like a diff header is still read as content.
func parseDiff(diff string) (lines []added, created []string, err error) {
	var file string
	isNew := false
	removed, plus, number := 0, 0, 0
	for text := range strings.SplitSeq(diff, "\n") {
		switch {
		case removed > 0 && strings.HasPrefix(text, "-"):
			removed--
		case plus > 0 && strings.HasPrefix(text, "+"):
			lines = append(lines, added{path: file, number: number, text: strings.TrimSuffix(text[1:], "\r")})
			plus--
			number++
		case strings.HasPrefix(text, `\`):
		case removed > 0 || plus > 0:
			return nil, nil, fmt.Errorf("unexpected line inside a hunk of %s: %q", file, text)
		case strings.HasPrefix(text, "diff --git "):
			file, isNew = "", false
		case strings.HasPrefix(text, "new file mode "):
			isNew = true
		case strings.HasPrefix(text, "+++ "):
			m := diffTarget.FindStringSubmatch(text)
			if m == nil {
				return nil, nil, fmt.Errorf("unsupported path in %q", text)
			}
			if file = m[1]; isNew && file != "" {
				created = append(created, file)
			}
		case strings.HasPrefix(text, "@@ "):
			m := diffHunk.FindStringSubmatch(text)
			if m == nil {
				return nil, nil, fmt.Errorf("unsupported hunk %q", text)
			}
			if removed, err = count(m[1]); err != nil {
				return nil, nil, err
			}
			if number, err = strconv.Atoi(m[2]); err != nil {
				return nil, nil, err
			}
			if plus, err = count(m[3]); err != nil {
				return nil, nil, err
			}
		}
	}
	return lines, created, nil
}

func count(text string) (int, error) {
	if text == "" {
		return 1, nil
	}
	return strconv.Atoi(text)
}

var (
	inlineCode = regexp.MustCompile("`[^`]*`")
	link       = regexp.MustCompile(`\]\(<?([^)\s>]+)>?(?:\s+(?:"[^"]*"|'[^']*'))?\)`)
	definition = regexp.MustCompile(`^ {0,3}\[[^\]^][^\]]*\]:\s*<?([^\s>]+)>?(?:\s+["'(].*)?\s*$`)
	external   = regexp.MustCompile(`^(?:[a-z][a-z0-9+.-]*:|//)`)
	lineAnchor = regexp.MustCompile(`^L\d+(-L\d+)?$`)
	heading    = regexp.MustCompile(`^ {0,3}#{1,6}\s+(.*?)\s*#*\s*$`)
	underline  = regexp.MustCompile(`^ {0,3}(=+|-+)\s*$`)
	emphasis   = regexp.MustCompile(`\*+|\b_+|_+\b`)
	linkText   = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	htmlTag    = regexp.MustCompile(`<[^>]+>`)
	htmlAnchor = regexp.MustCompile(`\b(?:id|name)="([^"]+)"`)
	slugDrop   = regexp.MustCompile(`[^\p{L}\p{N}\p{M}_\- ]`)
)

// outsideFences calls visit for each line of a Markdown file that is not in a
// fenced code block.
func outsideFences(content string, visit func(number int, text string)) {
	fence := ""
	number := 0
	for text := range strings.SplitSeq(content, "\n") {
		number++
		trimmed := strings.TrimSpace(text)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if run := len(trimmed) - len(strings.TrimLeft(trimmed, "`")); run >= 3 && !strings.Contains(trimmed[run:], "`") {
			fence = trimmed[:run]
			continue
		}
		if run := len(trimmed) - len(strings.TrimLeft(trimmed, "~")); run >= 3 {
			fence = trimmed[:run]
			continue
		}
		visit(number, text)
	}
}

// anchors returns the fragments GitHub gives a Markdown file.
func anchors(content string) map[string]bool {
	set := map[string]bool{}
	seen := map[string]int{}
	add := func(text string) {
		slug := slugOf(text)
		if n := seen[slug]; n > 0 {
			set[fmt.Sprintf("%s-%d", slug, n)] = true
		} else {
			set[slug] = true
		}
		seen[slug]++
	}
	before := ""
	outsideFences(content, func(_ int, text string) {
		for _, m := range htmlAnchor.FindAllStringSubmatch(text, -1) {
			set[m[1]] = true
		}
		m := heading.FindStringSubmatch(text)
		switch {
		case m != nil:
			add(m[1])
			text = ""
		case underline.MatchString(text) && strings.TrimSpace(before) != "":
			add(strings.TrimSpace(before))
			text = ""
		}
		before = text
	})
	return set
}

// slugOf is the fragment of one heading: its rendered text in lower case, with
// spaces as hyphens and other punctuation dropped. Code keeps its characters.
func slugOf(text string) string {
	var plain strings.Builder
	for i, part := range strings.Split(text, "`") {
		if i%2 == 0 {
			part = html.UnescapeString(emphasis.ReplaceAllString(htmlTag.ReplaceAllString(linkText.ReplaceAllString(part, "$1"), ""), ""))
		}
		plain.WriteString(part)
	}
	return strings.ReplaceAll(slugDrop.ReplaceAllString(strings.ToLower(plain.String()), ""), " ", "-")
}

// tree is the set of files links may point at.
type tree struct {
	files map[string]bool // files and directories, slash-separated
	read  func(string) (string, error)
}

// deadLinks reports links in one Markdown file whose target file or heading does
// not exist (#969, #1241, #1461, #1659). The documentation site has its own link
// form and its own check (docs/site/scripts/prepare-content.mjs).
func deadLinks(file, content string, t tree) ([]finding, error) {
	if !strings.HasSuffix(file, ".md") || strings.HasPrefix(file, "docs/site/src/") {
		return nil, nil
	}
	var found []finding
	var failed error
	outsideFences(content, func(number int, text string) {
		plain := inlineCode.ReplaceAllString(text, "")
		for _, m := range append(link.FindAllStringSubmatch(plain, -1), definition.FindAllStringSubmatch(plain, -1)...) {
			if external.MatchString(m[1]) {
				continue
			}
			target, fragment, _ := strings.Cut(html.UnescapeString(m[1]), "#")
			target, _, _ = strings.Cut(target, "?")
			target, err := url.PathUnescape(target)
			if err == nil {
				fragment, err = url.PathUnescape(fragment)
			}
			if err != nil {
				found = append(found, finding{path: file, number: number, rule: "dead-link", message: "bad escape in " + m[1]})
				continue
			}
			resolved := file
			if strings.HasPrefix(target, "/") {
				resolved = strings.Trim(target, "/")
			} else if target != "" {
				resolved = path.Join(path.Dir(file), target)
			}
			if !t.files[resolved] {
				found = append(found, finding{path: file, number: number, rule: "dead-link", message: "no file at " + m[1], target: resolved})
				continue
			}
			if fragment == "" || !strings.HasSuffix(resolved, ".md") || lineAnchor.MatchString(fragment) {
				continue
			}
			body, err := t.read(resolved)
			if err != nil {
				failed = errors.Join(failed, err)
				continue
			}
			if !anchors(body)[fragment] {
				found = append(found, finding{path: file, number: number, rule: "dead-link", message: "no heading for " + m[1], target: resolved})
			}
		}
	})
	return found, failed
}

func withDirectories(files []string) map[string]bool {
	set := map[string]bool{".": true}
	for _, file := range files {
		for ; file != "." && !set[file]; file = path.Dir(file) {
			set[file] = true
		}
	}
	return set
}

func git(ctx context.Context, args ...string) (string, error) { return gitWith(ctx, nil, args...) }

func gitWith(ctx context.Context, env []string, args ...string) (string, error) {
	var out, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.quotePath=false"}, args...)...) //nolint:gosec // fixed git binary, no shell; the revisions come from the developer's own command line
	cmd.Stdout, cmd.Stderr = &out, &stderr
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

func check(ctx context.Context, base, head string) ([]finding, error) {
	mergeBase, err := git(ctx, "merge-base", base, head)
	if err != nil {
		return nil, err
	}
	mergeBase = strings.TrimSpace(mergeBase)
	diff, err := git(ctx, "diff", "-U0", "--inter-hunk-context=0", "--no-color", "--no-ext-diff", "--find-renames", "--src-prefix=a/", "--dst-prefix=b/", mergeBase, head)
	if err != nil {
		return nil, err
	}
	lines, created, err := parseDiff(diff)
	if err != nil {
		return nil, err
	}
	listing, err := git(ctx, "ls-tree", "-r", "-z", "--name-only", "--full-tree", head)
	if err != nil {
		return nil, err
	}
	cache := map[string]string{}
	read := func(file string) (string, error) {
		if body, ok := cache[file]; ok {
			return body, nil
		}
		body, err := git(ctx, "show", head+":"+file)
		if err == nil {
			cache[file] = body
		}
		return body, err
	}
	t := tree{files: withDirectories(strings.Split(strings.TrimSuffix(listing, "\x00"), "\x00")), read: read}

	var found []finding
	for _, file := range created {
		if strings.HasPrefix(file, "docs/") && !strings.HasPrefix(file, "docs/site/public/") && strings.HasSuffix(file, ".html") { // #882, #883, #917
			found = append(found, finding{path: file, number: 1, rule: "docs-html", message: "AGENTS.md: commit documentation in Markdown only"})
		}
	}
	addedLines := map[string]map[int]bool{}
	for _, l := range lines {
		if addedLines[l.path] == nil {
			addedLines[l.path] = map[int]bool{}
		}
		addedLines[l.path][l.number] = true
		found = append(found, checkLine(l)...)
	}
	for file, numbers := range addedLines {
		if !shell(file) && path.Ext(file) != "" {
			continue
		}
		body, err := read(file)
		if err != nil {
			return nil, err
		}
		if !script(file, body) {
			continue
		}
		found = append(found, shellFindings(file, body, numbers)...)
	}
	dead, err := changedLinks(ctx, mergeBase, head, t, addedLines)
	if err != nil {
		return nil, err
	}
	spaces, err := whitespace(ctx, mergeBase, head)
	if err != nil {
		return nil, err
	}
	found = append(append(found, dead...), spaces...)
	var kept []finding
	for _, f := range found {
		body, err := read(f.path)
		if err != nil {
			return nil, err
		}
		if !allows(body, f) {
			kept = append(kept, f)
		}
	}
	found = kept
	slices.SortFunc(found, func(a, b finding) int {
		if c := strings.Compare(a.path, b.path); c != 0 {
			return c
		}
		return a.number - b.number
	})
	return found, nil
}

// changedLinks reports dead links on added lines, and dead links in any page to a
// Markdown file this branch changed or to anything it moved or removed.
func changedLinks(ctx context.Context, mergeBase, head string, t tree, addedLines map[string]map[int]bool) ([]finding, error) {
	pagesChanged, err := git(ctx, "diff", "--no-renames", "--name-only", "-z", mergeBase, head, "--", "*.md")
	if err != nil {
		return nil, err
	}
	removed, err := git(ctx, "diff", "--no-renames", "--name-only", "-z", "--diff-filter=D", mergeBase, head)
	if err != nil || pagesChanged+removed == "" {
		return nil, err
	}
	changed := map[string]bool{}
	pages := map[string]bool{}
	search := []string{"grep", "--no-color", "-z", "-l", "-F"}
	for name := range strings.SplitSeq(strings.TrimSuffix(pagesChanged+removed, "\x00"), "\x00") {
		if t.files[name] {
			pages[name] = true
		}
		// The file, and each directory that is gone with it.
		for ; !changed[name]; name = path.Dir(name) {
			changed[name] = true
			search = append(search, "-e", path.Base(name), "-e", url.PathEscape(path.Base(name)))
			if t.files[path.Dir(name)] {
				break
			}
		}
	}
	linking, err := git(ctx, append(search, head, "--", "*.md")...)
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) { // 1: no page names them
		return nil, err
	}
	for name := range strings.SplitSeq(strings.TrimSuffix(linking, "\x00"), "\x00") {
		if _, name, ok := strings.Cut(name, ":"); ok {
			pages[name] = true
		}
	}
	var found []finding
	for page := range pages {
		body, err := t.read(page)
		if err != nil {
			return nil, err
		}
		dead, err := deadLinks(page, body, t)
		if err != nil {
			return nil, err
		}
		for _, f := range dead {
			if addedLines[page][f.number] || changed[f.target] {
				found = append(found, f)
			}
		}
	}
	return found, nil
}

var whitespaceError = regexp.MustCompile(`^(.+):(\d+): (trailing whitespace|space before tab in indent|indent with spaces|tab in indent|new blank line at EOF|leftover conflict marker)\b`)

// whitespace is git diff --check with git's default rules, which .gitattributes at
// head can turn off for a file whose bytes matter ("path -whitespace").
// shortcut: git before 2.41 ignores GIT_ATTR_SOURCE and reads the checkout's
// .gitattributes; drop this note when that is the oldest git supported.
func whitespace(ctx context.Context, mergeBase, head string) ([]finding, error) {
	out, err := gitWith(ctx, []string{"GIT_ATTR_SOURCE=" + head}, "-c", "core.whitespace=blank-at-eol,blank-at-eof,space-before-tab",
		"diff", "--check", "--no-color", "--no-ext-diff", mergeBase, head)
	if err == nil {
		return nil, nil
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 { // 2: problems, listed on stdout
		return nil, err
	}
	var found []finding
	for text := range strings.Lines(out) {
		m := whitespaceError.FindStringSubmatch(text)
		if m == nil || strings.HasPrefix(text, "+") {
			continue
		}
		number, err := strconv.Atoi(m[2])
		if err != nil {
			return nil, err
		}
		found = append(found, finding{path: m[1], number: number, rule: "whitespace", message: m[3]})
	}
	if found == nil {
		return nil, fmt.Errorf("cannot read the output of git diff --check: %s", out)
	}
	return found, nil
}

func run(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) < 1 || len(args) > 2 {
		return 2, errors.New("usage: review-lint BASE [HEAD]")
	}
	// From the top: git reads pathspecs, and prints paths, relative to here.
	top, err := git(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return 2, err
	}
	if err := os.Chdir(strings.TrimSuffix(top, "\n")); err != nil {
		return 2, err
	}
	head := "HEAD"
	if len(args) == 2 {
		head = args[1]
	}
	found, err := check(ctx, args[0], head)
	if err != nil {
		return 2, err
	}
	for _, f := range found {
		if _, err := fmt.Fprintln(out, f); err != nil {
			return 2, err
		}
	}
	if len(found) > 0 {
		return 1, fmt.Errorf("%d finding(s); fix them, or say why a line is right with \"review-lint: allow RULE: reason\" on it or above it", len(found))
	}
	return 0, nil
}

func main() {
	code, err := run(context.Background(), os.Args[1:], os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "review-lint:", err)
	}
	os.Exit(code)
}
