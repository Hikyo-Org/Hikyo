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
	for _, t := range supplyChainToken.FindAllString(s, -1) {
		out = append(out, t)
		if len(t) > 1 && t[0] == '-' && t[1] != '-' {
			out = append(out, t[1:])
		}
	}
	return out
}

var (
	supplyChainCaseArm = regexp.MustCompile(`^\s*([^)\s][^)]*)\)`)
	supplyChainGoWord  = regexp.MustCompile(`\bgo\b|GO_BIN|bootstrap_go|\bfetch\b`)
	supplyChainGrepPat = regexp.MustCompile(`\bgrep\s+(?:-[A-Za-z-]+\s+)*(?:-e\s+)?(?:'([^']*)'|"([^"]*)")`)
	supplyChainEcho    = regexp.MustCompile(`^(?:printf|echo)\b[^|;&]*["'][^"']*`)
)

// supplyChainDirMention returns why a line names the directory dir (written as token) without
// reading its contents, or "" when it may read it.
func (r supplyChainRepo) supplyChainDirMention(line, token string) string {
	trimmed := strings.TrimSpace(line)
	q := regexp.QuoteMeta(token)
	if m := supplyChainCaseArm.FindStringSubmatch(trimmed); m != nil && strings.Contains(m[1], token) && !strings.ContainsAny(m[1], "$=") {
		return "a case pattern: a path to classify, not to read"
	}
	if m := supplyChainGrepPat.FindStringSubmatch(line); m != nil && strings.Contains(m[1]+m[2], token) {
		return "a grep pattern: text searched for, not a file searched"
	}
	if supplyChainEcho.MatchString(trimmed) && regexp.MustCompile(`^(?:printf|echo)\b[^|;&]*["'][^"']*`+q).MatchString(trimmed) {
		return "quoted message text"
	}
	if regexp.MustCompile(`^require_(?:line|text)\s+\S+(?:\s+\S+)*?\s+(?:'[^']*|"[^"]*)` + q).MatchString(trimmed) {
		return "a quoted expectation about a script's text"
	}
	if regexp.MustCompile(`^mkdir\b[^|;&]*\s["']?` + q).MatchString(trimmed) {
		return "mkdir: creates the directory, reads nothing"
	}
	if regexp.MustCompile(`(?:\[|\btest)\s+(?:!\s+)?-[de]\s+["']?` + q + `["']?\s*(?:\]|&&|\|\||;)`).MatchString(line) {
		return "an existence test: the directory is not read"
	}
	if regexp.MustCompile(`(?:\[\[?|\btest)[^\]]*(?:==|!=|=~|\s=\s)\s*["']?[^"']*` + q).MatchString(line) {
		return "a string compared with an argument or output: not a path read"
	}
	return ""
}

// goDirMention reports a Go tool package argument (`go build ./cmd/x`): the directory is compiled
// Go code, scoped by the classifier's Go domain (any .go file selects the test domain) rather than
// listed, as supplyChainGoDomain already does for the packages the job tests.
func (r supplyChainRepo) goDirMention(line, token, dir string) bool {
	if !supplyChainGoWord.MatchString(line) || !regexp.MustCompile(`(?:^|["'\s])\./`+regexp.QuoteMeta(strings.TrimPrefix(token, "./"))+`(?:["'\s);]|$)`).MatchString(line) {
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
var supplyChainBareReader = regexp.MustCompile(`(?:^|[;&|(` + "`" + `{]\s*|\b(?:then|do|else)\s+)(?:find|ls|cp|tar|rsync|tree|du|cat|diff|git\s+archive)\b[^|;&]*$`)

// logicalLine is the shell line at a byte offset with its backslash continuations joined.
func logicalLine(content string, at int) string {
	lines := strings.Split(content, "\n")
	n, i := 0, 0
	for i = 0; i < len(lines) && n+len(lines[i])+1 <= at; i++ {
		n += len(lines[i]) + 1
	}
	for i > 0 && strings.HasSuffix(lines[i-1], "\\") {
		i--
	}
	line := lines[i]
	for strings.HasSuffix(lines[i], "\\") && i+1 < len(lines) {
		i++
		line = strings.TrimSuffix(line, "\\") + " " + lines[i]
	}
	return line
}

// classify records one mention of dir, written as token on line, in the right bucket.
func (out supplyChainDirNames) classify(r supplyChainRepo, line, token, dir string) {
	switch why := r.supplyChainDirMention(line, token); {
	case why != "":
		out.exempt[dir] = append(out.exempt[dir], why)
	case r.goDirMention(line, token, dir):
		out.goDirs[dir] = true
	default:
		out.read[dir] = strings.TrimSpace(line)
	}
}

func (r supplyChainRepo) dirNames(code, content string) (supplyChainDirNames, error) {
	out := supplyChainDirNames{read: map[string]string{}, exempt: map[string][]string{}, goDirs: map[string]bool{}}
	for _, line := range strings.Split(strings.ReplaceAll(content, "\\\n", " "), "\n") {
		for _, loc := range supplyChainToken.FindAllStringIndex(line, -1) {
			for _, token := range supplyChainTokens(line[loc[0]:loc[1]]) {
				dir, ok := r.resolve(token, code)
				if !ok || !r.isDir(dir) || strings.Trim(token, "./-") == "" {
					continue // `.`, `..` and `/` are positions, not names
				}
				if !strings.Contains(strings.Trim(token, "./-"), "/") {
					// Bare word: a variable name or prose unless it is a reader's operand.
					before := line[:loc[0]]
					if strings.HasSuffix(before, "$") || strings.HasSuffix(before, "${") || !supplyChainBareReader.MatchString(before) {
						continue
					}
				}
				out.classify(r, line, token, dir)
			}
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
		line := logicalLine(content, ref.at)
		token := ref.path
		if m := supplyChainVarRef.FindStringSubmatch(content[ref.at:]); m != nil {
			token = strings.TrimRight(m[2], ".,:;")
		}
		if r.goVarDirMention(line, ref.path) {
			out.goDirs[ref.path] = true
			continue
		}
		out.classify(r, line, token, ref.path)
	}
	for _, reasons := range out.exempt {
		sort.Strings(reasons)
	}
	return out, nil
}

// goVarDirMention is goDirMention for `go run "$script_dir/tool"`: a Go tool word on the line and a
// directory of Go files.
func (r supplyChainRepo) goVarDirMention(line, dir string) bool {
	if !supplyChainGoWord.MatchString(line) {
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
	dirFixtureTree   = "fixture tree"   // the script runs only inside a tree its fixture builds (with names the fixture)
	dirNeverExecuted = "never executed" // no step, Go test or executed script runs it
	dirStubbed       = "stubbed"        // the fixture (with) writes a stub over the script
	dirDataTable     = "data table"     // every mention sits inside one single-quoted assignment
	dirPathspec      = "git pathspec"   // every mention is a pathspec of a git diff written to a file
)

// supplyChainDirNamedNotRead lists, per derived code input, directories it names that no fixture of
// the job reads through it. Every other directory a script names is an input. Exemptions here are
// structural facts, held by TestSupplyChainDirExemptionsHoldStructurally.
var supplyChainDirNamedNotRead = map[string]map[string]supplyChainDirExemption{
	".githooks/pre-push": {
		"web":        {dirFixtureTree, "find runs in the repository the hook fixture builds, not in the checkout", "scripts/git/pre-push_test.sh"},
		"clients/ts": {dirFixtureTree, "find runs in the repository the hook fixture builds, not in the checkout", "scripts/git/pre-push_test.sh"},
	},
	"scripts/ci/build-spa.sh": {
		"web":        {dirNeverExecuted, "built by the SPA jobs, which this job does not run", ""},
		"clients/ts": {dirNeverExecuted, "installed by the SPA jobs, which this job does not run", ""},
	},
	"scripts/ci/check-client-skew.sh": {
		"clients/ts": {dirNeverExecuted, "archived by the client-skew job, which this job does not run", ""},
	},
	"scripts/ci/storybook-suite.sh": {
		"clients/ts": {dirStubbed, "the hook fixture replaces the suite with a stub that only logs", "scripts/git/pre-push_test.sh"},
	},
	"scripts/compose-demo.sh": {
		"install/compose/demo": {dirNeverExecuted, "run by the compose-demo job, which this job does not run", ""},
	},
	"scripts/ci/chart-network-policy.sh": {
		"scripts/ci": {dirPathspec, "pathspec of the evidence patch the kind job records", ""},
	},
	"scripts/ci/go-affected-packages.sh": {
		"internal/bench":                 {dirDataTable, "a changed-path prefix to package table matched against changed paths", ""},
		"internal/isolation":             {dirDataTable, "a changed-path prefix to package table matched against changed paths", ""},
		"internal/operator/api/v1alpha1": {dirDataTable, "a changed-path prefix to package table matched against changed paths", ""},
	},
	"scripts/ci/go-affected-test.sh": {
		"internal/isolation": {dirDataTable, "a package list filtered out of the go test run", ""},
		"scripts/ci":         {dirDataTable, "a package list filtered out of the go test run", ""},
	},
}

// supplyChainExecuted returns the tracked code files the job may run: the code its steps and
// selected Go tests reach, followed through every command word of every such file. It
// over-approximates (a name matches every tracked file with that base name, a dynamic name every
// script beside the caller) so that "not executed" is never claimed wrongly.
func supplyChainExecuted(r supplyChainRepo, runs map[string]string, d supplyChainDerivation) map[string]bool {
	byBase := map[string][]string{}
	for f := range r.files {
		if isCode(f) {
			byBase[path.Base(f)] = append(byBase[path.Base(f)], f)
		}
	}
	executed := map[string]bool{}
	var queue []string
	mark := func(f string) {
		if !executed[f] {
			executed[f] = true

			queue = append(queue, f)
		}
	}
	// Roots: what the steps name (and the code under a directory they name) and the scripts a
	// selected Go test is declared to exec. Scripts a Go test merely names are not followed.
	for p, origin := range d.inputs {
		if _, step := runs[origin]; step || strings.HasPrefix(origin, "declared exec") {
			for _, f := range supplyChainFilesOf(r, p) {
				if isCode(f) && !supplyChainGoPackages[p] {
					mark(f)
				}
			}
		}
	}
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		if supplyChainSampleSources[f] {
			continue // names paths as data
		}
		for _, word := range supplyChainCommandWords(withoutCommentLines(f, r.files[f])) {
			word = strings.Trim(word, `"'`)
			base := path.Base(word)
			if regexp.MustCompile(`[^A-Za-z0-9_./$@+{}-]`).MatchString(word) || (!strings.Contains(word, "/") && !isCode(word)) {
				continue // a command or function name, not a script path
			}
			if strings.Contains(base, "$") {
				continue // shortcut: a name built at run time is not followed; list the directory if one runs a script that reads it
			}
			for _, g := range byBase[base] {
				mark(g)
			}
		}
	}
	return executed
}

var supplyChainInterpreters = map[string]bool{"sh": true, "bash": true, "python3": true, "python": true, "perl": true, "node": true, "source": true, ".": true, "exec": true, "command": true, "xargs": true, "env": true, "time": true, "nice": true, "sudo": true}

// supplyChainCommandWords returns the words a shell or Python text may execute: the first word of
// each command and the first non-flag word after an interpreter. A variable that is assigned a
// path stands for the path's base name.
func supplyChainCommandWords(content string) []string {
	assigned := map[string]string{}
	for _, m := range supplyChainAssign.FindAllStringSubmatch(content, -1) {
		assigned[m[1]] = strings.Trim(strings.TrimSpace(m[2]), `"'`)
	}
	var words []string
	separator := regexp.MustCompile(`&&|\|\||[;&|(){}` + "`" + `]|\b(?:then|do|else)\b`)
	for _, line := range strings.Split(strings.ReplaceAll(content, "\\\n", " "), "\n") {
		for _, segment := range separator.Split(line, -1) {
			fields := strings.Fields(segment)
			for i := 0; i < len(fields); i++ {
				w := fields[i]
				switch {
				case regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`).MatchString(w) || w == "!" || w == "if" || w == "while" || w == "until" || strings.HasPrefix(w, "-"):
					continue
				}
				if v := strings.Trim(w, `"'`); strings.HasPrefix(v, "$") && !strings.Contains(v, "/") {
					if val, ok := assigned[strings.Trim(v, "${}")]; ok {
						w = val
					}
				}
				words = append(words, w)
				if !supplyChainInterpreters[strings.Trim(w, `"'`)] {
					break
				}
			}
		}
	}
	return words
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

func supplyChainDirExemptionError(script, dir string, ex supplyChainDirExemption, r supplyChainRepo, runs map[string]string, executed map[string]bool) error {
	content := r.files[script]
	lines := strings.Split(content, "\n")
	switch ex.kind {
	case dirNeverExecuted:
		if executed[script] {
			return fmt.Errorf("%s is executed by the job, so its read of %s counts", script, dir)
		}
	case dirFixtureTree:
		if !regexp.MustCompile(`(?m)^\s*mkdir\b[^\n]*\s` + regexp.QuoteMeta(dir) + `(\s|$)`).MatchString(r.files[ex.with]) {
			return fmt.Errorf("%s no longer builds %s in its own tree", ex.with, dir)
		}
		for step, run := range runs {
			if strings.Contains(run, script) {
				return fmt.Errorf("step %q runs %s in the checkout", step, script)
			}
		}
	case dirStubbed:
		if !regexp.MustCompile(`(?m)^\s*cat >` + regexp.QuoteMeta(script) + ` <<`).MatchString(r.files[ex.with]) {
			return fmt.Errorf("%s no longer writes a stub over %s", ex.with, script)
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
