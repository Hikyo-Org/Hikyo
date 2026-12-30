package ci_test

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// One rule decides whether the job may run a script it only names (supplyChainTextOnly, and the
// "never executed" directory exemptions): every mention of the script's name in a step, in a
// derived shell or Python input and in a selected Go test must be a form that cannot run it, or the
// guard fails. A form that is not recognized counts as a run, so a wrapper (`timeout 600 "$dir/x.sh"`,
// `nohup`, a shell function), a Go `exec.Command("sh", "x.sh")` or a helper call (`gateCommand`) is
// found without being listed.

var (
	supplyChainCaseLine = regexp.MustCompile(`^[\w./*@-]+(\s*\|\s*[\w./*@-]+)*\s*[)\\]$`)
	// expect_plan 'name' '<json>' 'path'...: every argument is single-quoted data for the classifier fixture.
	supplyChainExpectPlan = regexp.MustCompile(`^expect_plan(?:\s+'[^']*')+\s*$`)
	// for x in 'a' 'b'; do: a word list of single-quoted data (the continuation lines are joined).
	// The loop variable then stands for each word, as an assigned variable does.
	supplyChainForList = regexp.MustCompile(`^for\s+(\w+)\s+in(?:\s+'[^']*')+\s*;\s*do$`)
	// name=value on its own: the variable now stands for the path, and its uses are mentions too. A
	// command after the value (`FOO=1 ./x.sh`) makes the line a run, not an assignment.
	supplyChainAlias = regexp.MustCompile(`^\s*(?:(?:local|export|readonly)\s+)?([A-Za-z_]\w*)=(?:"[^"]*"|'[^']*'|[^\s"';&|]+)*\s*$`)
	// A case pattern stands right after `case ... in` or after an arm ends (`;;`, `;&`, `;;&`).
	supplyChainArmOpener = regexp.MustCompile(`(?:^case\b.*\bin|;;&?|;&)$`)
	// An echo or printf whose output a shell runs: its quoted text is a command, not a message.
	supplyChainPipedRun  = regexp.MustCompile(`\|\s*(?:(?:env|exec|command|sudo)\s+)*(?:sh|bash|zsh|dash|ksh|eval|source|xargs|parallel|\.)(?:\s|$)`)
	supplyChainLeadWords = regexp.MustCompile(`^(?:(?:if|elif|while|until|then|do|else|!)\s+|[({]\s*)+`)
)

// supplyChainSegments splits a shell line into its commands at `&&`, `||`, `;`, `|`, `&`, a
// backtick and `$(`. A separator inside quotes does not split (the quote is data), except `$(` and
// a backtick, which run a command even inside double quotes. It returns the [start, end) offsets.
func supplyChainSegments(line string) [][2]int {
	masked := []byte(line)
	quote := byte(0)
	for i := 0; i < len(masked); i++ {
		c := masked[i]
		switch {
		case c == '\\' && quote != '\'' && i+1 < len(masked):
			// An escaped quote opens or closes nothing.
			if i++; quote != 0 && strings.IndexByte(";&|", masked[i]) >= 0 {
				masked[i] = '_'
			}
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0 && strings.IndexByte(";&|", c) >= 0:
			masked[i] = '_'
		}
	}
	var out [][2]int
	start, text := 0, string(masked)
	for i := 0; i < len(text); i++ {
		n := 1
		switch {
		case strings.HasPrefix(text[i:], "&&"), strings.HasPrefix(text[i:], "||"), strings.HasPrefix(text[i:], "$("):
			n = 2
		case strings.IndexByte(";&|`", text[i]) >= 0:
		default:
			continue
		}
		out = append(out, [2]int{start, i})
		start, i = i+n, i+n-1
	}
	return append(out, [2]int{start, len(line)})
}

// supplyChainTextMention classifies the mentions of name on one line of a derived code input: "" when
// any of them may run it, else why none can. A mention cannot run it when it is a case pattern, data
// of the classifier fixture, an operand or pattern of a grep command, or inside the quoted message
// of an echo or printf command that substitutes nothing. Each occurrence is judged in its own
// command, so a grep or echo on the line does not exempt a run beside it.
func supplyChainTextMention(line, name string) string {
	trimmed := strings.TrimSpace(line)
	if supplyChainCaseLine.MatchString(trimmed) {
		return "a case pattern: a path to classify, not to run"
	}
	if supplyChainExpectPlan.MatchString(trimmed) {
		return "single-quoted data of the classifier fixture"
	}
	if supplyChainForList.MatchString(trimmed) {
		return "a for-loop word list of single-quoted data"
	}
	why, segments := "", supplyChainSegments(line)
	for from := 0; ; {
		i := strings.Index(line[from:], name)
		if i < 0 {
			break
		}
		off := from + i
		from = off + len(name)
		reason := ""
		for _, seg := range segments {
			if off < seg[0] || off >= seg[1] {
				continue
			}
			text := line[seg[0]:seg[1]]
			body := strings.TrimLeft(text, " \t")
			for {
				stripped := supplyChainLeadWords.ReplaceAllString(body, "")
				if stripped == body {
					break
				}
				body = stripped
			}
			word := strings.Fields(body + " ")[0]
			bodyStart := seg[0] + strings.LastIndex(text, body)
			switch {
			case word == "[" || word == "[[" || word == "test":
				reason = "a file test: nothing is run"
			case (word == "expect_plan" || word == "expect_selected") && strings.HasPrefix(name, "$"):
				reason = "a path handed to the classifier fixture as data"
			case word == "require_line" || word == "require_text":
				reason = "a quoted expectation about the file's text"
			case word == "grep" || word == "egrep" || word == "fgrep":
				reason = "a grep pattern or operand: the file is read as text"
			case (word == "echo" || word == "printf") && !supplyChainPipedRun.MatchString(line) &&
				!strings.HasSuffix(line[:seg[0]], "$(") && !strings.HasSuffix(line[:seg[0]], "`"):
				// Output piped into a shell or substituted into a command line may be run.
				for _, q := range supplyChainQuoted.FindAllStringIndex(body, -1) {
					a, b := bodyStart+q[0], bodyStart+q[1]
					if off >= a && off < b {
						reason = "quoted message text"
					}
				}
			}
		}
		if reason == "" {
			return ""
		}
		why = reason
	}
	return why
}

// supplyChainArmPositions marks the lines where a case pattern may stand. A pattern-shaped line
// anywhere else (`./x.sh)` closing a subshell) is a command.
func supplyChainArmPositions(lines []string) []bool {
	out, open := make([]bool, len(lines)), false
	for i, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			out[i], open = open, supplyChainArmOpener.MatchString(t)
		}
	}
	return out
}

// supplyChainRunScan is every place the job may run the script whose name is name, and how many
// derived inputs name it at all (in any form).
type supplyChainRunScan struct {
	runs  []string
	named int
}

// supplyChainRunMentions scans the steps, the derived shell and Python inputs (a file in skip is
// not scanned: it is text-only itself, or its own run is what the caller establishes) and the Go
// tests the job selects. In Go a literal that holds the name counts when it is an argument of an
// exec call, or of a call of a package-level function that execs (gateCommand); a literal a test
// only compares or reads as text does not. A declared opaque exec (supplyChainGoExecs) counts when
// it lists the script.
func supplyChainRunMentions(r supplyChainRepo, runs map[string]string, d supplyChainDerivation, goRuns map[string]*regexp.Regexp, declared map[string][]string, name string, skip map[string]bool) (scan supplyChainRunScan, err error) {
	for step, run := range runs {
		if strings.Contains(run, name) {
			scan.named++
			scan.runs = append(scan.runs, fmt.Sprintf("step %q names it", step))
		}
	}
	seen := map[string]bool{}
	for p := range d.inputs {
		if supplyChainGoPackages[p] && r.isDir(p) {
			continue // only the scripts its selected tests reach are read, and each is an input of its own
		}
		for _, f := range supplyChainFilesOf(r, p) {
			if !isCode(f) || skip[f] || seen[f] {
				continue
			}
			seen[f] = true
			lines := strings.Split(strings.ReplaceAll(withoutCommentLines(f, r.files[f]), "\\\n", " "), "\n")
			var aliases []string
			arms := supplyChainArmPositions(lines)
			mayRun := func(i int, l, n string) bool {
				return supplyChainTextMention(l, n) == "" || (supplyChainCaseLine.MatchString(strings.TrimSpace(l)) && !arms[i])
			}
			for i, l := range lines {
				if !strings.Contains(l, name) {
					continue
				}
				scan.named++
				if m := supplyChainAlias.FindStringSubmatch(l); m != nil && len(supplyChainSegments(l)) == 1 {
					aliases = append(aliases, m[1]) // the assignment runs nothing; its uses are judged below
				} else if m := supplyChainForList.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
					aliases = append(aliases, m[1])
				} else if mayRun(i, l, name) {
					scan.runs = append(scan.runs, fmt.Sprintf("%s may run it: %s", f, strings.TrimSpace(l)))
				}
			}
			// A variable assigned the path stands for it: each of its uses is a mention as well,
			// and a variable assigned from it stands for the path too.
			followed := map[string]bool{}
			for n := 0; n < len(aliases); n++ {
				alias := aliases[n]
				if followed[alias] {
					continue
				}
				followed[alias] = true
				// ${x}, and ${x:-y} or ${x%/*}: an operator still expands the variable.
				use := regexp.MustCompile(`\$(?:` + alias + `\b|\{` + alias + `\b[^}]*\})`)
				for i, l := range lines {
					refs := use.FindAllString(l, -1)
					if refs == nil {
						continue
					}
					slices.Sort(refs)
					refs = slices.Compact(refs) // mayRun checks every occurrence of a spelling
					if m := supplyChainAlias.FindStringSubmatch(l); m != nil {
						aliases = append(aliases, m[1])
					} else if slices.ContainsFunc(refs, func(ref string) bool { return mayRun(i, l, ref) }) {
						scan.runs = append(scan.runs, fmt.Sprintf("%s may run it through $%s: %s", f, alias, strings.TrimSpace(l)))
					}
				}
			}
		}
	}
	for dir, filter := range goRuns {
		pkg, err := parseGoPackage(r, dir)
		if err != nil {
			return scan, err
		}
		for _, n := range pkg.closure(filter) {
			site := n.file + ":" + n.name
			holds := func(lits []string) bool {
				for _, lit := range lits {
					if strings.Contains(lit, name) {
						return true
					}
				}
				return false
			}
			for _, lit := range n.lits {
				if strings.Contains(lit, name) {
					scan.named++
					break
				}
			}
			for _, e := range n.execs {
				if holds(e.args) {
					scan.runs = append(scan.runs, fmt.Sprintf("%s execs it", site))
				}
			}
			calls := make([]string, 0, len(n.helperLits))
			for callee := range n.helperLits {
				calls = append(calls, callee)
			}
			sort.Strings(calls)
			for _, callee := range calls {
				lits := append([]string(nil), n.helperLits[callee]...)
				for _, ref := range n.helperRefs[callee] {
					lits = append(lits, pkg.valueLits(ref, map[string]bool{})...)
				}
				if !holds(lits) {
					continue
				}
				for _, h := range pkg.callees(callee) {
					if h.execer {
						scan.runs = append(scan.runs, fmt.Sprintf("%s hands it to %s, which execs", site, strings.TrimPrefix(callee, ".")))
						break
					}
				}
			}
		}
	}
	for site, scripts := range declared {
		if !d.opaque[site] {
			continue
		}
		for _, script := range scripts {
			if strings.Contains(script, name) {
				scan.runs = append(scan.runs, fmt.Sprintf("the declared exec at %s runs it", site))
			}
		}
	}
	sort.Strings(scan.runs)
	return scan, nil
}

// supplyChainRunScanOf is supplyChainRunMentions for the real tree, skipping the text-only files.
func supplyChainRunScanOf(r supplyChainRepo, runs map[string]string, d supplyChainDerivation, goRuns map[string]*regexp.Regexp, name string, also ...string) (supplyChainRunScan, error) {
	skip := map[string]bool{}
	for f := range supplyChainTextOnly {
		skip[f] = true
	}
	for _, f := range also {
		skip[f] = true
	}
	return supplyChainRunMentions(r, runs, d, goRuns, supplyChainGoExecs, name, skip)
}

// supplyChainDataHelpers pins the body (SHA-256) of each helper whose arguments the run scan treats
// as data: both only pipe them to the classifier. After reviewing an edit that keeps that true,
// update the digest.
var supplyChainDataHelpers = map[string]string{
	"expect_plan":     "c77744d275d8ccb934d2013b3d3b78ea89ba538a9f555e656cfa9fbea3c0d571",
	"expect_selected": "521904bccde5f41822833c90a18aa25e9205b1a848e46e26a1d03f3ce2f34b3c",
}

// Either spelling bash accepts: `name()` (optionally after `function`) or `function name` without parentheses.
var supplyChainDataHelperDef = regexp.MustCompile(`(?m)^[ \t]*(?:function[ \t]+(expect_plan|expect_selected)\b|(expect_plan|expect_selected)[ \t]*\(\))`)

// supplyChainDataHelperErrors reports a data helper defined anywhere but in the classifier fixture,
// with another body, or not at all.
func supplyChainDataHelperErrors(r supplyChainRepo) (bad []string) {
	const home = "scripts/ci/classify-changed-paths_test.sh"
	found := map[string]bool{}
	for f, content := range r.files {
		if !isCode(f) {
			continue
		}
		for _, loc := range supplyChainDataHelperDef.FindAllStringSubmatchIndex(content, -1) {
			g := 2 // the `function name` spelling, else `name()`
			if loc[g] < 0 {
				g = 4
			}
			name := content[loc[g]:loc[g+1]]
			body, _, closed := strings.Cut(content[loc[0]:], "\n}\n")
			if f != home || !closed || fmt.Sprintf("%x", sha256.Sum256([]byte(body+"\n}\n"))) != supplyChainDataHelpers[name] {
				bad = append(bad, fmt.Sprintf("%s defines %s other than as the pinned data helper", f, name))
				continue
			}
			found[name] = true
		}
	}
	for name := range supplyChainDataHelpers {
		if !found[name] {
			bad = append(bad, fmt.Sprintf("%s no longer defines the pinned %s", home, name))
		}
	}
	sort.Strings(bad)
	return bad
}
