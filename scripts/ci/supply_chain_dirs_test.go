package ci_test

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

// A directory a derived code input names is an input too, not only the code files under it: a
// script that renders `chart/hikyo` reads its templates and Chart.yaml. A line names a directory
// without reading it only in the forms supplyChainDirMention lists; every other mention counts.

// supplyChainTokens splits text into path-like tokens and also yields each token that starts with
// a single dash without it, so the default of `${1:-chart/hikyo}` is read as `chart/hikyo`.
func supplyChainTokens(s string) []string {
	var out []string
	for _, t := range supplyChainTokensAt(s, 0) {
		out = append(out, t.text)
	}
	return out
}

// supplyChainTok is a path-like token and its byte offset in the text it came from.
type supplyChainTok struct {
	text string
	off  int
}

// supplyChainTokensAt is supplyChainTokens with each token's offset (shifted by base).
func supplyChainTokensAt(s string, base int) []supplyChainTok {
	var out []supplyChainTok
	for _, loc := range supplyChainToken.FindAllStringIndex(s, -1) {
		t := s[loc[0]:loc[1]]
		out = append(out, supplyChainTok{t, base + loc[0]})
		if len(t) > 1 && t[0] == '-' && t[1] != '-' {
			out = append(out, supplyChainTok{t[1:], base + loc[0] + 1})
		}
	}
	return out
}

var (
	supplyChainCaseArm = regexp.MustCompile(`^\s*(\(?\s*[\w./*@?\[\]+:'"-]+(?:\s*\|\s*[\w./*@?\[\]+:'"-]+)*)\s*\)`)
	// A Go tool with a subcommand that takes packages, in shell or as a Python argument list. A lone
	// `go` is also a word grep looks for.
	supplyChainGoWord  = regexp.MustCompile(`(?:\bgo|GO_BIN|bootstrap_go)[}"]*\s+(?:-C\s+\S+\s+)?(?:build|run|test|list|vet|install)\s|["']go["'],\s*["'](?:build|run|test|list|vet|install)["'],`)
	supplyChainGrepPat = regexp.MustCompile(`\bgrep\s+(?:-[A-Za-z-]+\s+)*(?:-e\s+)?(?:'([^']*)'|"([^"]*)")`)
	supplyChainEcho    = regexp.MustCompile(`^(?:printf|echo)\b[^|;&]*["'][^"']*`)
)

var supplyChainQuoted = regexp.MustCompile(`"[^"]*"|'[^']*'`)

// supplyChainDirMention returns why the occurrence of the directory dir (written as token, at byte
// offset off of line) names it without reading its contents, or "" when it may read it. The
// exemption belongs to the occurrence, not to the line: `[ -d x ] && find x` exempts the first x and
// counts the second.
func (r supplyChainRepo) supplyChainDirMention(line, token string, off int) string {
	trimmed := strings.TrimSpace(line)
	lead := strings.Index(line, trimmed)
	inside := func(a, b int) bool { return off >= lead+a && off < lead+b }
	q := regexp.QuoteMeta(token)
	// The end of the first command of the trimmed line.
	segEnd := len(trimmed)
	if i := strings.IndexAny(trimmed, "|;&"); i >= 0 {
		segEnd = i
	}
	if m := supplyChainCaseArm.FindStringSubmatchIndex(trimmed); m != nil && !strings.ContainsAny(trimmed[m[2]:m[3]], "$=") && strings.Contains(trimmed[m[2]:m[3]], token) && inside(m[2], m[3]) {
		return "a case pattern: a path to classify, not to read"
	}
	for _, m := range supplyChainGrepPat.FindAllStringSubmatchIndex(line, -1) {
		for g := 2; g <= 4; g += 2 {
			// A double-quoted pattern (group 4) runs its command substitutions before grep starts.
			if m[g] >= 0 && g == 4 && (strings.Contains(line[m[g]:m[g+1]], "`") || strings.Contains(line[m[g]:m[g+1]], "$(")) {
				continue
			}
			if m[g] >= 0 && off >= m[g] && off < m[g+1] && strings.Contains(line[m[g]:m[g+1]], token) {
				return "a grep pattern: text searched for, not a file searched"
			}
		}
	}
	// A quoted message of printf or echo, or the quoted expectation of require_line, that does not
	// run a command substitution. Only text between the quotes is exempt, not the rest of the line.
	quotedText := func(from, to int) bool {
		for _, m := range supplyChainQuoted.FindAllStringIndex(trimmed[from:to], -1) {
			a, b := from+m[0], from+m[1]
			substitutes := trimmed[a] == '"' && (strings.Contains(trimmed[a:b], "`") || strings.Contains(trimmed[a:b], "$("))
			if inside(a, b) && !substitutes && strings.Contains(trimmed[a:b], token) {
				return true
			}
		}
		return false
	}
	if supplyChainEcho.MatchString(trimmed) && quotedText(0, segEnd) {
		return "quoted message text"
	}
	if m := regexp.MustCompile(`^require_(?:line|text)\s+\S+`).FindStringIndex(trimmed); m != nil && quotedText(m[1], len(trimmed)) {
		return "a quoted expectation about a script's text"
	}
	// The first segment ends at a command substitution, which runs before mkdir does.
	if regexp.MustCompile(`^mkdir\b`).MatchString(trimmed) && inside(0, supplyChainSegments(trimmed)[0][1]) {
		return "mkdir: creates the directory, reads nothing"
	}
	for _, m := range regexp.MustCompile(`(?:\[|\btest)\s+(?:!\s+)?-[de]\s+["']?(`+q+`)["']?\s*(?:\]|&&|\|\||;)`).FindAllStringSubmatchIndex(line, -1) {
		if off >= m[2] && off < m[3] {
			return "an existence test: the directory is not read"
		}
	}
	for _, m := range regexp.MustCompile(`(?:\[\[?|\btest)[^\]]*((?:==|!=|=~|\s=\s)\s*["']?[^"'\]]*`+q+`)`).FindAllStringSubmatchIndex(line, -1) {
		if off >= m[2] && off < m[3] && len(supplyChainSegments(line[m[2]:m[3]])) == 1 {
			return "a string compared with an argument or output: not a path read"
		}
	}
	return ""
}

// goWordBefore reports a Go tool invocation in the command that holds offset off, before it.
func goWordBefore(line string, off int) bool {
	seg := line[:off]
	if i := strings.LastIndexAny(seg, "|;&"); i >= 0 {
		seg = seg[i+1:]
	}
	return supplyChainGoWord.MatchString(seg)
}

// goDirMention reports a Go tool package argument (`go build ./cmd/x`): the directory is compiled
// Go code, scoped by the classifier's Go domain (any .go file selects the test domain) rather than
// listed, as supplyChainGoDomain already does for the packages the job tests. The Go tool must
// precede the argument in its own command.
func (r supplyChainRepo) goDirMention(line, token, dir string, off int) bool {
	if !goWordBefore(line, off) || !regexp.MustCompile(`(?:^|["'\s])\./`+regexp.QuoteMeta(strings.TrimPrefix(token, "./"))+`(?:["'\s);]|$)`).MatchString(line) {
		return false
	}
	for f := range r.files {
		if strings.HasSuffix(f, ".go") && pathDir(f) == dir {
			return true
		}
	}
	return false
}

func pathDir(f string) string {
	if i := strings.LastIndex(f, "/"); i >= 0 {
		return f[:i]
	}
	return "."
}

// supplyChainDirNames is what one derived code file names, line by line.
type supplyChainDirNames struct {
	read   map[string]string   // directory -> a line that may read it
	exempt map[string][]string // directory -> why each mention only names it
	goDirs map[string]bool     // Go package arguments: Go domain, not listed
}

// supplyChainBareReader matches the commands whose operand is read as a tree. A bare word (`web`,
// `docs`, `release`) is also prose, a variable name or a subcommand (`gh api`), so it names a
// directory only as the operand of one of these.
var supplyChainBareReader = regexp.MustCompile(`(?:^|[;&|(` + "`" + `{]\s*|\b(?:then|do|else)\s+)(?:[A-Za-z_]\w*=\S*\s+)*(?:find|ls|cp|tar|rsync|tree|du|cat|diff|rg|cd|pushd|git\s+archive|grep\s+(?:-\S*\s+)*?-\S*[rR]\S*)\b[^|;&]*$` +
	// A directory handed to a package manager or git as its working directory.
	`|(?:--dir|--prefix|--cwd|-C)(?:=|\s+)["']?$`)

// logicalLineAt is the shell line at a byte offset with its backslash continuations joined, and
// the offset's position in that joined line.
func logicalLineAt(content string, at int) (string, int) {
	lines := strings.Split(content, "\n")
	n, orig := 0, 0
	for ; orig < len(lines) && n+len(lines[orig])+1 <= at; orig++ {
		n += len(lines[orig]) + 1
	}
	if orig >= len(lines) {
		return "", 0
	}
	first := orig
	for first > 0 && strings.HasSuffix(lines[first-1], "\\") {
		first--
	}
	line, off := "", 0
	for j := first; j < len(lines); j++ {
		if j == orig {
			off = len(line) + at - n
		}
		if !strings.HasSuffix(lines[j], "\\") || j+1 >= len(lines) {
			line += lines[j]
			break
		}
		line += strings.TrimSuffix(lines[j], "\\") + " "
	}
	return line, off
}

// classify records one mention of dir, written as token at byte offset off of line, in the right bucket.
func (out supplyChainDirNames) classify(r supplyChainRepo, line, token, dir string, off int) {
	switch why := r.supplyChainDirMention(line, token, off); {
	case why != "":
		out.exempt[dir] = append(out.exempt[dir], why)
	case r.goDirMention(line, token, dir, off):
		out.goDirs[dir] = true
	default:
		out.read[dir] = strings.TrimSpace(line)
	}
}

func (r supplyChainRepo) dirNames(code, content string) (supplyChainDirNames, error) {
	out := supplyChainDirNames{read: map[string]string{}, exempt: map[string][]string{}, goDirs: map[string]bool{}}
	for _, line := range strings.Split(strings.ReplaceAll(content, "\\\n", " "), "\n") {
		for _, tk := range supplyChainTokensAt(line, 0) {
			token := tk.text
			dir, ok := r.resolve(token, code)
			if !ok || !r.isDir(dir) || strings.Trim(token, "./-") == "" {
				continue // `.`, `..` and `/` are positions, not names
			}
			if !strings.Contains(strings.Trim(token, "./-"), "/") {
				// Bare word: a variable name or prose unless it is a reader's operand.
				before := line[:tk.off]
				if strings.HasSuffix(before, "$") || strings.HasSuffix(before, "${") || !supplyChainBareReader.MatchString(before) {
					continue
				}
			}
			out.classify(r, line, token, dir, tk.off)
		}
	}
	// A directory reached through a variable (`$repo_root/release/trust`) or `__file__`. The
	// script's own ancestors are navigation (`cd "$script_dir/.."`), not a read.
	refs, err := r.varRefsAt(code, content)
	if err != nil {
		return out, err
	}
	for _, ref := range refs {
		if !r.isDir(ref.path) || strings.HasPrefix(path.Dir(code)+"/", ref.path+"/") {
			continue
		}
		if ref.at < 0 {
			out.read[ref.path] = "a Python path expression"
			continue
		}
		line, off := logicalLineAt(content, ref.at)
		token := ref.path
		if m := supplyChainVarRef.FindStringSubmatch(content[ref.at:]); m != nil {
			token = strings.TrimRight(m[2], ".,:;")
			off += len(m[0]) - len(m[2])
		}
		if r.goVarDirMention(line, ref.path, off) {
			out.goDirs[ref.path] = true
			continue
		}
		out.classify(r, line, token, ref.path, off)
	}
	for _, reasons := range out.exempt {
		sort.Strings(reasons)
	}
	return out, nil
}

// goVarDirMention is goDirMention for `go run "$script_dir/tool"`: a Go tool invocation on the line and a
// directory of Go files.
func (r supplyChainRepo) goVarDirMention(line, dir string, off int) bool {
	if !goWordBefore(line, off) {
		return false
	}
	for f := range r.files {
		if strings.HasSuffix(f, ".go") && pathDir(f) == dir {
			return true
		}
	}
	return false
}

// supplyChainDirExemption is one directory a derived code input names but the job never reads
// through it. kind selects the structural check TestSupplyChainDirExemptionsHoldStructurally runs.
type supplyChainDirExemption struct {
	kind, why string
	with      string // the fixture file, for kinds that need one
}

const (
	dirFixtureLacks  = "fixture lacks"  // the hook runs only in the temporary repository the signature fixture (with) builds, which has no such directory
	dirNeverExecuted = "never executed" // supplyChainRunMentions finds no step, derived script or selected Go test that may run it
	dirViaHook       = "via the hook"   // only the pre-push hook runs it, and the hook runs only in the fixture's (with) repository, which has no copy of it and no such directory
	dirDataTable     = "data table"     // every mention sits inside one single-quoted assignment
	dirPathspec      = "git pathspec"   // every mention is a pathspec of a git diff written to a file
)

// supplyChainHookFixture is the only fixture the job runs that executes the pre-push hook. It builds
// a temporary repository from `.githooks scripts/ci scripts/git` alone. scripts/git/pre-push_test.sh,
// which builds web and clients/ts, is run by no step of the job.
const supplyChainHookFixture = "scripts/ci/check-commit-signatures_test.sh"

// supplyChainDirNamedNotRead lists, per derived code input, directories it names that no fixture of
// the job reads through it. Every other directory a script names is an input. Exemptions here are
// structural facts, held by TestSupplyChainDirExemptionsHoldStructurally.
var supplyChainDirNamedNotRead = map[string]map[string]supplyChainDirExemption{
	".githooks/pre-push": {
		"web":        {dirFixtureLacks, "find runs in the repository the signature fixture builds, not in the checkout", supplyChainHookFixture},
		"clients/ts": {dirFixtureLacks, "find runs in the repository the signature fixture builds, not in the checkout", supplyChainHookFixture},
	},
	"scripts/ci/build-spa.sh": {
		"web":        {dirNeverExecuted, "built by the SPA jobs, which this job does not run", ""},
		"clients/ts": {dirNeverExecuted, "installed by the SPA jobs, which this job does not run", ""},
	},
	"scripts/ci/check-client-skew.sh": {
		"clients/ts": {dirNeverExecuted, "archived by the client-skew job, which this job does not run", ""},
	},
	"scripts/ci/storybook-suite.sh": {
		"web":        {dirViaHook, "only the hook runs the suite, and the signature fixture's repository holds no copy of it and no change under the Storybook inputs", supplyChainHookFixture},
		"clients/ts": {dirViaHook, "only the hook runs the suite, and the signature fixture's repository holds no copy of it and no change under the Storybook inputs", supplyChainHookFixture},
	},
	"scripts/compose-demo.sh": {
		"install/compose/demo": {dirNeverExecuted, "run by the compose-demo job, which this job does not run", ""},
	},
	"scripts/ci/golangci-lint-new.sh": {
		"desktop": {dirViaHook, "only the hook runs the script, and the signature fixture's repository holds no copy of it and no desktop module", supplyChainHookFixture},
	},
	"scripts/ci/chart-network-policy.sh": {
		"scripts/ci": {dirPathspec, "pathspec of the evidence patch the kind job records", ""},
	},
	"scripts/ci/go-affected-packages.sh": {
		"docs/release/measurements":      {dirDataTable, "a changed-path prefix to package table matched against changed paths", ""},
		"internal/store/queries":         {dirDataTable, "a changed-path prefix to package table matched against changed paths", ""},
		"internal/bench":                 {dirDataTable, "a changed-path prefix to package table matched against changed paths", ""},
		"internal/isolation":             {dirDataTable, "a changed-path prefix to package table matched against changed paths", ""},
		"internal/operator/api/v1alpha1": {dirDataTable, "a changed-path prefix to package table matched against changed paths", ""},
	},
	"scripts/ci/go-affected-test.sh": {
		"internal/isolation": {dirDataTable, "a package list filtered out of the go test run", ""},
		"scripts/ci":         {dirDataTable, "a package list filtered out of the go test run", ""},
	},
}

// supplyChainLineIsData reports whether line lies inside a single-quoted assignment (`name='...'`)
// of content, possibly spanning lines.
func supplyChainLineIsData(content string, line int) bool {
	lines := strings.Split(content, "\n")
	assign := regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_]*='[^']*$`)
	whole := regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_]*='[^']*'\s*$`)
	if whole.MatchString(lines[line]) {
		return true
	}
	for i := line; i >= 0; i-- {
		if assign.MatchString(lines[i]) {
			for j := i + 1; j < len(lines); j++ {
				if strings.Contains(lines[j], "'") {
					return j >= line
				}
			}
		}
		if i < line && strings.Contains(lines[i], "'") {
			return false
		}
	}
	return false
}

// supplyChainDirExemptionError checks the fact one supplyChainDirNamedNotRead entry rests on.
// runScan finds where the job may run a script (supplyChainRunScanOf).
func supplyChainDirExemptionError(script, dir string, ex supplyChainDirExemption, r supplyChainRepo, runs map[string]string, runScan func(name string, skip ...string) (supplyChainRunScan, error)) error {
	content := r.files[script]
	lines := strings.Split(content, "\n")
	// The fixture must be run by the job, build its repository from the three directories and
	// name neither the directory the exemption is about nor the script (no copy of it).
	// The fixture is run by the job: a step names it, or a derived script or selected Go test may run it.
	fixtureRuns := func() error {
		scan, err := runScan(path.Base(ex.with), ex.with)
		if err != nil {
			return err
		}
		if len(scan.runs) == 0 {
			return fmt.Errorf("nothing in the job runs %s, which the exemption of %s in %s rests on", ex.with, dir, script)
		}
		return nil
	}
	fixtureErr := func(names ...string) error {
		if err := fixtureRuns(); err != nil {
			return err
		}
		fixture := r.files[ex.with]
		if !regexp.MustCompile(`(?m)^mkdir -p "\$repo/\.githooks" "\$repo/scripts/ci" "\$repo/scripts/git"$`).MatchString(fixture) {
			return fmt.Errorf("%s no longer builds its repository from .githooks scripts/ci scripts/git alone", ex.with)
		}
		for _, line := range strings.Split(withoutCommentLines(ex.with, fixture), "\n") {
			if err := supplyChainFixtureCopyErr(r, ex.with, line); err != nil {
				return err
			}
			for _, name := range append([]string{dir, "web", "clients/ts"}, names...) {
				if regexp.MustCompile(`(?:^|[\s"'/=])` + regexp.QuoteMeta(name) + `(?:/|[\s"']|$)`).MatchString(line) {
					return fmt.Errorf("%s names %s, so its repository may hold it: %s", ex.with, name, strings.TrimSpace(line))
				}
			}
		}
		return nil
	}
	switch ex.kind {
	case dirNeverExecuted:
		scan, err := runScan(path.Base(script), script)
		if err != nil {
			return err
		}
		if len(scan.runs) > 0 {
			return fmt.Errorf("%s may be run by the job, so its read of %s counts:\n%s", script, dir, strings.Join(scan.runs, "\n"))
		}
	case dirFixtureLacks:
		if err := fixtureErr(); err != nil {
			return err
		}
		// Nothing but the fixture runs the hook: no step, derived script or Go test names it as a command.
		scan, err := runScan(script, ex.with)
		if err != nil {
			return err
		}
		if len(scan.runs) > 0 {
			return fmt.Errorf("%s may be run in the checkout:\n%s", script, strings.Join(scan.runs, "\n"))
		}
	case dirViaHook:
		if err := fixtureErr(path.Base(script)); err != nil {
			return err
		}
		const hook = ".githooks/pre-push"
		if entry, ok := supplyChainDirNamedNotRead[hook]; !ok || len(entry) == 0 {
			return fmt.Errorf("%s rests on the hook running only in the fixture, which supplyChainDirNamedNotRead[%s] no longer records", script, hook)
		}
		// Only the hook may run the suite (the hook's own run is checked by its entries).
		scan, err := runScan(path.Base(script), script, hook)
		if err != nil {
			return err
		}
		if len(scan.runs) > 0 {
			return fmt.Errorf("%s may be run besides the hook:\n%s", script, strings.Join(scan.runs, "\n"))
		}
	case dirDataTable, dirPathspec:
		named := 0
		for i, l := range lines {
			if strings.HasPrefix(strings.TrimSpace(l), "#") {
				continue
			}
			for _, token := range supplyChainTokens(l) {
				if q, ok := r.resolve(token, script); !ok || q != dir || strings.Trim(token, "./-") == "" {
					continue
				}
				named++
				if ex.kind == dirDataTable && !supplyChainLineIsData(content, i) {
					return fmt.Errorf("%s:%d names %s outside a single-quoted data assignment: %s", script, i+1, dir, strings.TrimSpace(l))
				}
				if ex.kind == dirPathspec && !regexp.MustCompile(`^git\s+diff\b.*\s--\s.*>\s*\S+`).MatchString(strings.TrimSpace(l)) {
					return fmt.Errorf("%s:%d names %s outside the pathspec of a git diff written to a file: %s", script, i+1, dir, strings.TrimSpace(l))
				}
			}
		}
		if named == 0 {
			return fmt.Errorf("%s no longer names %s: drop the entry", script, dir)
		}
	default:
		return fmt.Errorf("unknown exemption kind %q for %s %s", ex.kind, script, dir)
	}
	return nil
}

// supplyChainFixtureCopy is the one way the signature fixture may fill its repository: a cp of one
// file named relative to the fixture.
var (
	supplyChainFixtureCopy = regexp.MustCompile(`^cp "\$\(dirname "\$0"\)/([^"$]+)" "\$repo/[^"$]*"$`)
	supplyChainTreeCopy    = regexp.MustCompile(`(?:^|[\s;&|(])(?:cp|rsync|tar|ln|ditto|install|git\s+(?:clone|worktree|archive|checkout|restore))(?:\s|$)`)
)

// supplyChainFixtureCopyErr fails a fixture line that may copy a tree (`cp -R "$(dirname "$0")/../.."`
// names neither web nor clients/ts but copies both) or a file that is not tracked.
func supplyChainFixtureCopyErr(r supplyChainRepo, fixture, line string) error {
	line = strings.TrimSpace(line)
	if m := supplyChainFixtureCopy.FindStringSubmatch(line); m != nil {
		if _, ok := r.files[path.Join(path.Dir(fixture), m[1])]; ok {
			return nil
		}
		return fmt.Errorf("%s copies %s, which is not one tracked file: %s", fixture, m[1], line)
	}
	if supplyChainTreeCopy.MatchString(line) {
		return fmt.Errorf("%s copies files in a form other than one tracked file, so its repository may hold a tree: %s", fixture, line)
	}
	return nil
}
