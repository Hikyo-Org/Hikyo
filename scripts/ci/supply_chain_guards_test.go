package ci_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
)

const supplyChainInputList = "scripts/ci/supply-chain-fixture-inputs.txt"

// Listed on top of the derived inputs: the list itself, the workflow that wires
// the job, and the replay runner. A change to any of them can break the PR job.
var supplyChainListExtras = []string{supplyChainInputList, ".github/workflows/ci-feedback.yml", "scripts/ci/run-job-steps/"}

func supplyChainListEntries(raw string) []string {
	var entries []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			entries = append(entries, line)
		}
	}
	return entries
}

// supplyChainListMisses returns the derived inputs (Go packages excluded: they
// are scoped to the test domain) that no list entry selects.
func supplyChainListMisses(entries []string, inputs map[string]string) []string {
	var misses []string
	for p, origin := range inputs {
		if supplyChainGoDomain(p) {
			continue
		}
		covered := false
		for _, entry := range entries {
			if strings.HasSuffix(entry, "/") {
				covered = covered || strings.HasPrefix(p+"/", entry)
			} else {
				covered = covered || p == entry
			}
		}
		if !covered {
			misses = append(misses, fmt.Sprintf("%s (from %s) has no entry in %s", p, origin, supplyChainInputList))
		}
	}
	sort.Strings(misses)
	return misses
}

// supplyChainExpandDirs replaces each directory input (a Go package stays: it is scoped to the test
// domain) by the tracked files under it, so the list guard names the file a missing entry would
// leave out: a template under chart/hikyo, not only the directory.
func supplyChainExpandDirs(r supplyChainRepo, inputs map[string]string) map[string]string {
	out := map[string]string{}
	for p, origin := range inputs {
		if !r.isDir(p) || supplyChainGoDomain(p) {
			out[p] = origin
			continue
		}
		for _, f := range supplyChainFilesOf(r, p) {
			if _, own := inputs[f]; !own {
				out[f] = fmt.Sprintf("under directory input %s, from %s", p, origin)
			}
		}
	}
	for p, origin := range inputs {
		if _, ok := out[p]; !ok && !r.isDir(p) {
			out[p] = origin
		}
	}
	return out
}

// supplyChainListExcess returns the directory entries, other than the extras and the pinned tools
// (read by a name built at run time), that cover a tracked file no derived input is: such an entry
// runs the fixtures for changes they do not read. Go files are the test domain's business.
func supplyChainListExcess(entries []string, r supplyChainRepo, inputs map[string]string) []string {
	var excess []string
	for _, entry := range entries {
		if !strings.HasSuffix(entry, "/") || entry == supplyChainPinDir || slices.Contains(supplyChainListExtras, entry) {
			continue
		}
		for _, f := range supplyChainFilesOf(r, strings.TrimSuffix(entry, "/")) {
			if _, ok := inputs[f]; !ok && !supplyChainGoDomain(f) {
				excess = append(excess, fmt.Sprintf("entry %s covers %s, which no fixture reads: list narrower paths", entry, f))
				break
			}
		}
	}
	return excess
}

func readSupplyChainList(t *testing.T, root string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, supplyChainInputList))
	if err != nil {
		t.Fatal(err)
	}
	return supplyChainListEntries(string(raw))
}

type supplyChainTree struct {
	root    string
	repo    supplyChainRepo
	runs    map[string]string
	derived supplyChainDerivation
}

// supplyChainShared is the working tree's derivation. Tests read it and change only copies.
var (
	supplyChainOnce   sync.Once
	supplyChainShared *supplyChainTree
)

func supplyChainDerived(t *testing.T) (string, supplyChainRepo, map[string]string, supplyChainDerivation) {
	t.Helper()
	supplyChainOnce.Do(func() {
		root := repositoryRoot(t)
		ci, err := os.ReadFile(filepath.Join(root, ".github/workflows/ci.yml"))
		if err != nil {
			t.Fatal(err)
		}
		repo := supplyChainRepository(t, root)
		runs := supplyChainRuns(t, ci)
		derived, err := deriveSupplyChain(repo, runs, supplyChainGoExecs, supplyChainGoUnresolved)
		if err != nil {
			t.Fatal(err)
		}
		supplyChainAddImportedEmbeds(t, root, repo, runs, &derived)
		supplyChainShared = &supplyChainTree{root, repo, runs, derived}
	})
	s := supplyChainShared
	if s == nil {
		t.Fatal("the supply chain derivation failed in the first test that needed it")
	}
	return s.root, s.repo, s.runs, s.derived
}

func TestSupplyChainInputListCoversEveryInput(t *testing.T) {
	root, repo, _, derived := supplyChainDerived(t)
	inputs := supplyChainExpandDirs(repo, derived.inputs)
	entries := readSupplyChainList(t, root)
	for _, miss := range supplyChainListMisses(entries, inputs) {
		t.Error(miss)
	}
	for _, extra := range supplyChainListExtras {
		found := false
		for _, entry := range entries {
			found = found || entry == extra
		}
		if !found {
			t.Errorf("%s lost its declared entry %s", supplyChainInputList, extra)
		}
	}
	// An entry no derived input uses selects the fixtures for a change they do not read: the list is
	// exact, so each entry other than a declared extra must cover an input.
	for _, entry := range entries {
		extra, used := false, false
		for _, e := range supplyChainListExtras {
			extra = extra || e == entry
		}
		for p := range inputs {
			if !supplyChainGoDomain(p) {
				used = used || (strings.HasSuffix(entry, "/") && strings.HasPrefix(p+"/", entry)) || p == entry
			}
		}
		if !extra && !used {
			t.Errorf("entry %s covers no derived input: drop it, or find why the derivation no longer reaches it", entry)
		}
	}
	for _, excess := range supplyChainListExcess(entries, repo, inputs) {
		t.Error(excess)
	}
	// An entry for a path that no longer exists silently selects nothing.
	seen := map[string]bool{}
	for _, entry := range entries {
		if seen[entry] {
			t.Errorf("duplicate entry %s", entry)
		}
		seen[entry] = true
		if _, ok := repo.files[entry]; !ok && !repo.isDir(strings.TrimSuffix(entry, "/")) {
			t.Errorf("entry %s names no tracked file or directory", entry)
		}
	}
}

// supplyChainNamedNotRead removes a path from the inputs on the word of a
// comment, so each entry must stay true to its script: the script is a tracked
// input that still names the path, and the derivation really leaves the path out.
func TestSupplyChainNamedNotReadIsCurrent(t *testing.T) {
	_, repo, _, derived := supplyChainDerived(t)
	for script, paths := range supplyChainNamedNotRead {
		content, ok := repo.files[script]
		if !ok {
			t.Errorf("supplyChainNamedNotRead names %s, which is not a tracked script", script)
			continue
		}
		if _, ok := derived.inputs[script]; !ok {
			t.Errorf("supplyChainNamedNotRead names %s, which is not an input of the job", script)
		}
		for p, why := range paths {
			if why == "" {
				t.Errorf("%s: %s needs a reason", script, p)
			}
			if _, ok := repo.files[p]; !ok {
				t.Errorf("%s: %s is not a tracked file", script, p)
			}
			if !strings.Contains(content, p) {
				t.Errorf("%s no longer names %s: drop the entry", script, p)
			}
			if origin, ok := derived.inputs[p]; ok {
				t.Errorf("%s is still an input (%s) although %s only names it", p, origin, script)
			}
		}
	}
}

// supplyChainCheckerRef is a reference to $checker (bare, braced, quoted or not) or to the script itself.
var supplyChainCheckerRef = regexp.MustCompile(`"?(?:\$(?:checker\b|\{checker\})|[^\s"']*check-parity-issues\.sh)"?`)

// supplyChainQuotedOrComment matches a quoted part, an escape or a trailing comment of a shell line. An
// unclosed quote runs to the end, so a # in a multi-line string cuts nothing.
var supplyChainQuotedOrComment = regexp.MustCompile(`"(?:[^"\\]|\\.)*(?:"|$)|'[^']*(?:'|$)|\\.|(?:^|\s)#.*`)

// supplyChainParityCallErrors returns how many checker calls (any spelling) the parity fixture makes and the
// calls whose registry argument may be empty: `${1:-...}` treats an empty argument as unset, so such
// a call reads the real api/parity.yaml. An argument is provably non-empty only when it is quoted and
// has a literal path part ("$tmp/own.yaml"); a bare variable is refused, since proving every
// binding of it non-empty needs a shell parser.
func supplyChainParityCallErrors(lines []string) (calls int, bad []string) {
	for _, l := range lines {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "checker=") {
			continue
		}
		l = supplyChainQuotedOrComment.ReplaceAllStringFunc(l, func(part string) string {
			if strings.HasPrefix(strings.TrimSpace(part), "#") {
				return ""
			}
			return part
		})
		for _, loc := range supplyChainCheckerRef.FindAllStringIndex(l, -1) {
			calls++
			if m := supplyChainQuotedArg.FindStringSubmatch(l[loc[1]:]); m == nil || !supplyChainHasLiteralPath(m[1]) {
				bad = append(bad, strings.TrimSpace(l))
				break
			}
		}
	}
	return calls, bad
}

// A word made only of plain variables and literal path characters.
const supplyChainPathWord = `(?:\$\w+|\$\{\w+\}|[A-Za-z0-9_./-])*`

var (
	supplyChainQuotedArg = regexp.MustCompile(`^ "(` + supplyChainPathWord + `)"(?:[\s;)<>|&]|$)`)
	supplyChainPlainVar  = regexp.MustCompile(`\$\w+|\$\{\w+\}`)
	supplyChainPathPart  = regexp.MustCompile(`/[A-Za-z0-9_.-]`)
)

func supplyChainHasLiteralPath(word string) bool {
	return supplyChainPathPart.MatchString(supplyChainPlainVar.ReplaceAllString(word, ""))
}

// Each supplyChainNamedNotRead and supplyChainTextOnly exemption is true because of a fact about
// the scripts, checked here; if the fact stops holding the path becomes an input again (drop the
// exemption and list the path).
func TestSupplyChainExemptionsHoldStructurally(t *testing.T) {
	_, repo, runs, derived := supplyChainDerived(t)
	lines := func(file string) []string { return strings.Split(repo.files[file], "\n") }
	first := func(file, substr string) int {
		for i, l := range lines(file) {
			if strings.Contains(l, substr) {
				return i
			}
		}
		return -1
	}
	// check-parity-issues.sh falls back to api/parity.yaml only when it gets no argument; the
	// fixture never calls it without one.
	const parityTest, parity = "scripts/ci/check-parity-issues_test.sh", "scripts/ci/check-parity-issues.sh"
	if first(parity, "registry=${1:-") < 0 {
		t.Errorf("%s no longer takes the registry from its first argument with a default", parity)
	}
	calls, bad := supplyChainParityCallErrors(lines(parityTest))
	for _, l := range bad {
		t.Errorf("%s calls the checker without a registry argument of its own: %s", parityTest, l)
	}
	if calls == 0 {
		t.Errorf("%s no longer calls the checker through $checker", parityTest)
	}
	for _, bad := range supplyChainDataHelperErrors(repo) {
		t.Error(bad)
	}
	// check-api-freeze.sh reads api/openapi.yaml only after its early exits, and the fixture runs a
	// copy inside a clone, overwriting the spec before the first run that gets that far.
	const freezeTest, freeze = "scripts/ci/check-api-freeze_test.sh", "scripts/ci/check-api-freeze.sh"
	spec := first(freeze, "api/openapi.yaml")
	for _, early := range []string{"does not exist", "does not resolve to a commit"} {
		if at := first(freeze, early); at < 0 || at > spec {
			t.Errorf("%s reads api/openapi.yaml (line %d) before its early exit %q (line %d)", freeze, spec+1, early, at+1)
		}
	}
	if first(freeze, `repo_root=$(CDPATH='' cd -- "$(dirname "$0")/../.." && pwd)`) < 0 || first(freeze, `cd "$repo_root"`) < 0 {
		t.Errorf("%s no longer runs from the checkout that holds the script", freeze)
	}
	if first(freezeTest, `guard="$tmp/repo/scripts/ci/check-api-freeze.sh"`) < 0 || first(freezeTest, `git clone --quiet --shared --no-tags "$repo_root" "$tmp/repo"`) < 0 {
		t.Errorf("%s no longer runs a copy of the guard inside a clone", freezeTest)
	}
	overwrite := first(freezeTest, `cp "$fixture_root/base.yaml" api/openapi.yaml`)
	for i, l := range lines(freezeTest) {
		if strings.Contains(l, "$guard") && (overwrite < 0 || i < overwrite) &&
			!strings.Contains(l, "dormant_output=$($guard)") && !strings.Contains(l, "invalid_tag_output=$($guard 2>&1)") {
			t.Errorf("%s:%d runs the guard before the spec is overwritten, and not to reach an early exit: %s", freezeTest, i+1, strings.TrimSpace(l))
		}
	}
	// The fixture itself touches api/openapi.yaml only to overwrite or stage its own copy in the
	// clone, or in a quoted expectation: any other line could read the real spec.
	copyTo := regexp.MustCompile(`^cp "[^"]+" api/openapi\.yaml$`)
	for i, l := range lines(freezeTest) {
		if line := strings.TrimSpace(l); strings.Contains(l, "api/openapi.yaml") && !copyTo.MatchString(line) && line != "git add api/openapi.yaml" && !strings.HasPrefix(line, "'") {
			t.Errorf("%s:%d names api/openapi.yaml other than as a copy destination, a stage or a quoted expectation: %s", freezeTest, i+1, line)
		}
	}
	// report-dco.sh names CONTRIBUTING.md only inside a URL of the comment it posts.
	const dco = "scripts/ci/report-dco.sh"
	urls := regexp.MustCompile(`https?://\S*CONTRIBUTING\.md`)
	named := 0
	for _, l := range lines(dco) {
		if strings.Contains(l, "CONTRIBUTING.md") {
			named++
			if !urls.MatchString(l) {
				t.Errorf("%s names CONTRIBUTING.md outside a URL: %s", dco, strings.TrimSpace(l))
			}
		}
	}
	if named == 0 {
		t.Errorf("%s no longer names CONTRIBUTING.md: drop the entry", dco)
	}
	// supplyChainTextOnly files are run by no step of the job, by no derived shell or Python input
	// that is not itself text-only, and by no selected Go test: every mention is a form that cannot
	// run them (supplyChainRunMentions, one rule shared with the never-executed directory exemptions).
	goRuns, err := supplyChainGoRuns(runs)
	if err != nil {
		t.Fatal(err)
	}
	for textOnly := range supplyChainTextOnly {
		scan, err := supplyChainRunScanOf(repo, runs, derived, goRuns, path.Base(textOnly), textOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range scan.runs {
			t.Errorf("text-only %s may be run: %s", textOnly, run)
		}
		if scan.named == 0 {
			t.Errorf("no derived input names text-only %s any more: drop it from supplyChainTextOnly", textOnly)
		}
	}
}

// The forms in which a text-only file may be named, and the lines that would run it.
func TestSupplyChainTextMentionForms(t *testing.T) {
	const name = "verify-docs.sh"
	for line, allowed := range map[string]bool{
		`printf '%s\n' "$block" | grep -F 'run: ./scripts/ci/verify-docs.sh' >/dev/null ||`:  true,
		`grep -F 'x' "$repo_root/scripts/ci/verify-docs.sh" >/dev/null; then`:                true,
		"\t\tscripts/ci/verify-docs.sh | scripts/ci/check-docs-live*.sh | scripts/ci/x*.sh)": true,
		`	printf 'docs CI uses verify-docs.sh setup\n' >&2`:                                  true,
		`./scripts/ci/verify-docs.sh`:                                                        false,
		`"$repo_root/scripts/ci/verify-docs.sh"`:                                             false,
		`bash scripts/ci/verify-docs.sh --x`:                                                 false,
		`if x; then scripts/ci/verify-docs.sh; fi`:                                           false,
		`sh -c "$(dirname "$0")/verify-docs.sh"`:                                             false,
		`xargs scripts/ci/verify-docs.sh`:                                                    false,
		// One occurrence per command: a grep, echo or test beside a run does not exempt the run.
		`grep -q x f && scripts/ci/verify-docs.sh`:                  false,
		`echo "docs"; scripts/ci/verify-docs.sh`:                    false,
		`timeout 600 "$d/verify-docs.sh"`:                           false,
		`nohup "$d/verify-docs.sh" &`:                               false,
		`[ -x "$d/verify-docs.sh" ] && "$d/verify-docs.sh"`:         false,
		`[ -x "$repo_root/scripts/ci/verify-docs.sh" ] || {`:        true,
		`require_line "$d/verify-docs.sh" 'pnpm run test'`:          true,
		`expect_plan 'docs' '["docs"]' 'scripts/ci/verify-docs.sh'`: true,
		`for p in 'a' 'scripts/ci/verify-docs.sh' 'b'; do`:          true,
		`for p in 'a' "$x/verify-docs.sh"; do`:                      false,
	} {
		if got := supplyChainTextMention(line, name) != ""; got != allowed {
			t.Errorf("%q: allowed=%t, want %t", line, got, allowed)
		}
	}
}

// Prove each guard can fail on its own: break the classifier, then the list,
// each in a copy, and require only that guard to name what escaped. A fixture
// added in an uncovered area must trip both.
func TestSupplyChainGuardsFailIndependently(t *testing.T) {
	t.Parallel()
	root, repo, runs, derived := supplyChainDerived(t)
	inputs := supplyChainExpandDirs(repo, derived.inputs)
	entries := readSupplyChainList(t, root)
	registry := filepath.Join(root, "scripts/ci/ci-job-registry.json")
	realClassifier := filepath.Join(root, "scripts/ci/classify-changed-paths.sh")
	classifier, err := os.ReadFile(realClassifier)
	if err != nil {
		t.Fatal(err)
	}
	narrow := func(t *testing.T, pattern string) string {
		t.Helper()
		const anchor = "\t\tcase \"$path\" in\n\t\t# No root lane builds the nested"
		if !strings.Contains(string(classifier), anchor) {
			t.Fatal("classifier lost the case the mutation anchors to")
		}
		mutated := strings.Replace(string(classifier), anchor,
			"\t\tcase \"$path\" in\n\t\t"+pattern+")\n\t\t\tselect_class docs\n\t\t\t;;\n\t\t# No root lane builds the nested", 1)
		file := filepath.Join(t.TempDir(), "classify.sh")
		if err := os.WriteFile(file, []byte(mutated), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	without := func(drop string) []string {
		var kept []string
		for _, entry := range entries {
			if entry != drop {
				kept = append(kept, entry)
			}
		}
		if len(kept) == len(entries) {
			t.Fatalf("list has no entry %s to remove", drop)
		}
		return kept
	}
	mentions := func(lines []string, want string) bool { return strings.Contains(strings.Join(lines, "\n"), want) }

	t.Run("classifier narrowed away, list intact", func(t *testing.T) {
		bad := supplyChainUncovered(t, narrow(t, ".githooks/*"), registry, repo, derived)
		if !mentions(bad, ".githooks/pre-push") {
			t.Fatalf("narrowing .githooks/* escaped the classifier guard: %v", bad)
		}
		if misses := supplyChainListMisses(entries, inputs); len(misses) != 0 {
			t.Fatalf("the list guard tripped on a classifier change: %v", misses)
		}
	})
	t.Run("path removed from the list, classifier intact", func(t *testing.T) {
		misses := supplyChainListMisses(without(".githooks/pre-push"), inputs)
		if !mentions(misses, ".githooks/pre-push") {
			t.Fatalf("removing the hook from the list escaped the list guard: %v", misses)
		}
		if bad := supplyChainUncovered(t, realClassifier, registry, repo, derived); len(bad) != 0 {
			t.Fatalf("the classifier guard tripped on a list change: %v", bad)
		}
	})
	// #1744: ci-dev-gate.yml and ci-feedback-retarget.yml are read by the job's Go tests but were
	// not listed. Every workflow a selected test reads or globs is derived, so the directory entry
	// is required, and spelling the workflows out one by one must name whichever one is missing.
	t.Run("workflow files read by selected Go tests", func(t *testing.T) {
		for _, workflow := range []string{".github/workflows/ci-dev-gate.yml", ".github/workflows/ci-feedback-retarget.yml"} {
			if origin := inputs[workflow]; !strings.HasPrefix(origin, "go test ./scripts/ci") {
				t.Fatalf("%s is not derived from a Go test read (origin %q)", workflow, origin)
			}
		}
		if misses := supplyChainListMisses(without(".github/workflows/"), inputs); !mentions(misses, "ci-dev-gate.yml") || !mentions(misses, "ci-feedback-retarget.yml") {
			t.Fatalf("removing the workflows directory entry escaped the list guard: %v", misses)
		}
		spelled := append([]string(nil), without(".github/workflows/")...)
		for f := range repo.files {
			if path.Dir(f) == ".github/workflows" && path.Ext(f) == ".yml" && f != ".github/workflows/ci-dev-gate.yml" && f != ".github/workflows/ci-feedback.yml" {
				spelled = append(spelled, f)
			}
		}
		if misses := supplyChainListMisses(spelled, inputs); len(misses) != 1 || !mentions(misses, "ci-dev-gate.yml") {
			t.Fatalf("a list naming every workflow but ci-dev-gate.yml must miss exactly it: %v", misses)
		}
	})
	// The data directories that selected Go tests read or compile: web/e2e/flows (a WalkDir of a
	// directory literal), each package's testdata (a name built at run time) and an embedded file.
	t.Run("data directories of selected Go tests", func(t *testing.T) {
		for _, tc := range []struct{ file, origin, entry string }{
			{"web/e2e/flows/account.spec.ts", "go test ./scripts/ci reads it via webFlowInventory", "web/e2e/flows/"},
			{"scripts/ci/pr-gate/testdata/live-pull-1245.json", "testdata of go test ./scripts/ci/pr-gate", "scripts/ci/pr-gate/testdata/"},
			{"scripts/ci/testdata/analysis-shards-step-all.sh", "go:embed testdata/analysis-shards-step-all.sh", "scripts/ci/testdata/"},
		} {
			if origin := inputs[tc.file]; !strings.HasPrefix(origin, tc.origin) {
				t.Fatalf("%s is not derived from %q (origin %q)", tc.file, tc.origin, origin)
			}
			if misses := supplyChainListMisses(without(tc.entry), inputs); !mentions(misses, tc.file) {
				t.Fatalf("removing %s escaped the list guard: %v", tc.entry, misses)
			}
		}
	})
	// #1750: check-chart.sh renders the whole chart (`chart=${1:-chart/hikyo}`), so a template no
	// entry names must fail the list guard, not only chart/hikyo/values.yaml.
	t.Run("chart directory entry removed from the list", func(t *testing.T) {
		const script = "scripts/ci/check-chart.sh"
		names, err := repo.dirNames(script, withoutCommentLines(script, repo.files[script]))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := derived.inputs["chart/hikyo"]; !ok || names.read["chart/hikyo"] == "" {
			t.Fatalf("chart/hikyo is not an input read by %s: %v", script, names.read)
		}
		misses := supplyChainListMisses(without("chart/hikyo/"), inputs)
		for _, want := range []string{"chart/hikyo/templates/networkpolicy.yaml", "chart/hikyo/Chart.yaml", "chart/hikyo/templates/_helpers.tpl"} {
			if !mentions(misses, want) {
				t.Fatalf("removing chart/hikyo/ left %s unflagged: %v", want, misses)
			}
		}
	})
	t.Run("directory entry covering unrelated files", func(t *testing.T) {
		if excess := supplyChainListExcess(entries, repo, inputs); len(excess) != 0 {
			t.Fatalf("the unmodified list must pass: %v", excess)
		}
		if excess := supplyChainListExcess(append([]string{"api/"}, entries...), repo, inputs); len(excess) != 1 || !mentions(excess, "api/") {
			t.Fatalf("api/ covers files no fixture reads and was accepted: %v", excess)
		}
	})
	t.Run("directory entry removed from the list", func(t *testing.T) {
		if misses := supplyChainListMisses(without("scripts/deploy/"), inputs); !mentions(misses, "scripts/deploy") {
			t.Fatalf("removing a directory entry escaped the list guard: %v", misses)
		}
	})
	// #1735: a classifier rule that excludes one file the job consumes under a
	// directory input, while the directory's own fallback rule stays, must trip
	// the classifier guard. test_render_gitops.py is read only through
	// `unittest discover -s scripts/deploy`, so it is no input of its own.
	t.Run("classifier narrowed for one consumed directory descendant", func(t *testing.T) {
		const consumed = "scripts/deploy/test_render_gitops.py"
		if _, own := derived.inputs[consumed]; own {
			t.Fatalf("%s became an input of its own; pick another consumed descendant", consumed)
		}
		found := false
		for _, f := range derived.consumed["scripts/deploy"] {
			found = found || f == consumed
		}
		if !found {
			t.Fatalf("the derivation no longer records %s as consumed: %v", consumed, derived.consumed["scripts/deploy"])
		}
		bad := supplyChainUncovered(t, narrow(t, consumed), registry, repo, derived)
		if !mentions(bad, consumed) || mentions(bad, "input scripts/deploy ") {
			t.Fatalf("narrowing %s escaped the classifier guard or flagged the directory fallback: %v", consumed, bad)
		}
	})
	t.Run("script consumed through a Go test, list entry removed or classifier narrowed", func(t *testing.T) {
		const script = "scripts/ci/check-client-skew.sh"
		if origin := inputs[script]; !strings.HasPrefix(origin, "go test ./scripts/ci ") {
			t.Fatalf("%s is no longer derived from a Go test (origin %q); pick another", script, origin)
		}
		if misses := supplyChainListMisses(without(script), inputs); !mentions(misses, script) {
			t.Fatalf("removing a Go-derived script from the list escaped the list guard: %v", misses)
		}
		if bad := supplyChainUncovered(t, narrow(t, script), registry, repo, derived); !mentions(bad, script) {
			t.Fatalf("narrowing a Go-derived script escaped the classifier guard: %v", bad)
		}
	})
	t.Run("new fixture in an uncovered area trips both", func(t *testing.T) {
		files := map[string]string{"web/new-fixture_test.sh": "#!/bin/sh\n"}
		for k, v := range repo.files {
			files[k] = v
		}
		extended := newSupplyChainRepo(files)
		withNew := map[string]string{"New fixture": "./web/new-fixture_test.sh"}
		for k, v := range runs {
			withNew[k] = v
		}
		extendedDerived, err := deriveSupplyChain(extended, withNew, supplyChainGoExecs, supplyChainGoUnresolved)
		if err != nil {
			t.Fatal(err)
		}
		extendedInputs := extendedDerived.inputs
		if bad := supplyChainUncovered(t, realClassifier, registry, extended, extendedDerived); !mentions(bad, "web/new-fixture_test.sh") {
			t.Fatalf("a new fixture escaped the classifier guard: %v", bad)
		}
		if misses := supplyChainListMisses(entries, extendedInputs); !mentions(misses, "web/new-fixture_test.sh") {
			t.Fatalf("a new fixture escaped the list guard: %v", misses)
		}
	})
	t.Run("new fixture naming no path", func(t *testing.T) {
		withNew := map[string]string{"New fixture": "make check"}
		for k, v := range runs {
			withNew[k] = v
		}
		if _, err := supplyChainInputs(repo, withNew); err == nil {
			t.Fatal("a fixture that names no input was accepted")
		}
	})
}

// A tracked root file a step names is an input; a bare word that is only a root
// directory name is not.
func TestSupplyChainDerivationKeepsRootFiles(t *testing.T) {
	repo := newSupplyChainRepo(map[string]string{
		"scripts/ci/fixture.sh": "#!/bin/sh\n", "fixture-policy.json": "", "chart/values.yaml": "",
	})
	inputs, err := supplyChainInputs(repo, map[string]string{"Fixture": "./scripts/ci/fixture.sh fixture-policy.json chart"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"scripts/ci/fixture.sh", "fixture-policy.json"} {
		if _, ok := inputs[want]; !ok {
			t.Errorf("derivation dropped %s: %v", want, inputs)
		}
	}
	if _, ok := inputs["chart"]; ok {
		t.Errorf("a bare directory word became an input: %v", inputs)
	}
}

// The selector runs in the PR's merge commit, whose first parent is the base.
func TestSupplyChainSelectionScript(t *testing.T) {
	script, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci/select-supply-chain-fixtures.sh"))
	if err != nil {
		t.Fatal(err)
	}
	job := func(step string) string {
		return "jobs:\n  other:\n    steps:\n      - run: other\n  supply-chain-checks:\n    steps:\n      - run: " + step + "\n  later:\n    steps:\n      - run: later\n"
	}
	const workflow = ".github/workflows/ci.yml"
	base := map[string]string{
		supplyChainInputList: "# comment\nhooks/pre-push\nfixtures/\n" + supplyChainInputList + "\n",
		workflow:             job("./fixtures/a.sh"),
		"hooks/pre-push":     "1", "fixtures/a.sh": "1", "unrelated.txt": "1",
	}
	run := func(t *testing.T, files, change map[string]string) ([]byte, error) {
		t.Helper()
		dir := t.TempDir()
		repoGit := func(args ...string) {
			full := append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "diff.renames=true"}, args...)
			if out, err := exec.CommandContext(context.Background(), "git", full...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		write := func(files map[string]string) {
			for name, content := range files {
				full := filepath.Join(dir, name)
				if content == "" { // an empty value removes the file, so a change can be a rename
					if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
						t.Fatal(err)
					}
					continue
				}
				if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		repoGit("init", "-q")
		write(files)
		repoGit("add", "-A")
		repoGit("commit", "-q", "-m", "base")
		write(change)
		repoGit("add", "-A")
		repoGit("commit", "-q", "--allow-empty", "-m", "change")
		cmd := exec.CommandContext(context.Background(), "sh", "-s")
		cmd.Dir = dir
		// Pinned for the selector's own git: a user's global diff.renames=false must not hide a missing --no-renames.
		cmd.Env = append(os.Environ(), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=diff.renames", "GIT_CONFIG_VALUE_0=true")
		cmd.Stdin = strings.NewReader(string(script))
		return cmd.CombinedOutput()
	}
	for name, tc := range map[string]struct {
		change map[string]string
		want   string
	}{
		"listed file":                             {map[string]string{"hooks/pre-push": "2"}, "run=true"},
		"listed file renamed away":                {map[string]string{"hooks/pre-push": "", "elsewhere.txt": "1"}, "run=true"},
		"file under listed directory":             {map[string]string{"fixtures/deep/new.sh": "2"}, "run=true"},
		"unlisted file":                           {map[string]string{"unrelated.txt": "2"}, "run=false"},
		"non-ASCII path under a listed directory": {map[string]string{"fixtures/caf\u00e9.py": "2"}, "run=true"},
		"non-ASCII path outside every entry":      {map[string]string{"other/caf\u00e9.py": "2"}, "run=false"},
		"quoted path git cannot print raw":        {map[string]string{"other/a\"b.txt": "2"}, "run=true"},
		"another job changed":                     {map[string]string{workflow: strings.Replace(job("./fixtures/a.sh"), "run: other", "run: changed", 1)}, "run=false"},
		"job step changed":                        {map[string]string{workflow: job("./fixtures/b.sh")}, "run=true"},
		"list edited by the PR":                   {map[string]string{supplyChainInputList: "unrelated.txt\n"}, "run=true"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := run(t, base, tc.change)
			if err != nil {
				t.Fatalf("selector failed: %v\n%s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("empty list fails closed", func(t *testing.T) {
		files := map[string]string{supplyChainInputList: "\n", workflow: job("x")}
		if out, err := run(t, files, nil); err == nil {
			t.Fatalf("an empty input list selected %q instead of failing", out)
		}
	})
}

// fetch-pinned-tool.sh reads pinned-tools/<name>.pin by a name built at run time, so no token names the pin.
// The directory is listed whole: any mention of the script in a scanned step or script (comments included) needs it.
const supplyChainPinDir = "scripts/ci/pinned-tools/"

func supplyChainPinMisses(entries []string, runs map[string]string, repo supplyChainRepo, inputs map[string]string) []string {
	var misses []string
	mentioned := ""
	for name, run := range runs {
		if strings.Contains(run, "fetch-pinned-tool.sh") {
			mentioned = "step " + name
		}
	}
	// The same code files the derivation scans: an input file, or the code files under an input directory.
	for p := range inputs {
		for _, f := range supplyChainFilesOf(repo, p) {
			if isCode(f) && strings.Contains(repo.files[f], "fetch-pinned-tool.sh") {
				mentioned = f
			}
		}
	}
	listed := false
	for _, entry := range entries {
		listed = listed || entry == supplyChainPinDir
	}
	if mentioned != "" && !listed {
		misses = append(misses, fmt.Sprintf("%s mentions fetch-pinned-tool.sh but %s lacks %s", mentioned, supplyChainInputList, supplyChainPinDir))
	}
	for f := range repo.files {
		if filepath.Ext(f) == ".pin" && !strings.HasPrefix(f, supplyChainPinDir) {
			misses = append(misses, f+" is a pin file outside "+supplyChainPinDir)
		}
	}
	sort.Strings(misses)
	return misses
}

func TestSupplyChainPinnedToolsDirectoryIsListed(t *testing.T) {
	root, repo, runs, derived := supplyChainDerived(t)
	inputs := derived.inputs
	entries := readSupplyChainList(t, root)
	for _, miss := range supplyChainPinMisses(entries, runs, repo, inputs) {
		t.Error(miss)
	}
	var without []string
	for _, e := range entries {
		if e != supplyChainPinDir {
			without = append(without, e)
		}
	}
	if len(supplyChainPinMisses(without, runs, repo, inputs)) == 0 {
		t.Error("dropping the pinned-tools entry must fail the guard")
	}
	// Only a script under a directory input mentions the helper; the helper itself is not scanned.
	nested := newSupplyChainRepo(map[string]string{"tools/run.sh": "#!/usr/bin/env bash\n\"$x\"/fetch-pinned-tool.sh helm out\n"})
	if len(supplyChainPinMisses(without, nil, nested, map[string]string{"tools": "step"})) == 0 {
		t.Error("a mention in a code file under a directory input must fail the guard without the pinned-tools entry")
	}
	stray := newSupplyChainRepo(map[string]string{"scripts/ci/other/x.pin": ""})
	if len(supplyChainPinMisses(entries, nil, stray, nil)) == 0 {
		t.Error("a pin file outside the pinned-tools directory must fail the guard")
	}
}

// A script that assigns a variable to its own directory (or the repository
// root) names files through it; those must be inputs, and an unresolvable
// reference through such a variable must fail instead of being dropped.
func TestSupplyChainDerivationResolvesSelfDirVariables(t *testing.T) {
	run := map[string]string{"Fixture": "./tools/run.sh"}
	repo := newSupplyChainRepo(map[string]string{
		"tools/run.sh": "#!/usr/bin/env bash\n" +
			"script_dir=$(CDPATH='' cd -- \"$(dirname \"$0\")\" && pwd)\n" +
			"root=$(CDPATH='' cd -- \"$script_dir/..\" && pwd)\n" +
			"here=$(dirname \"${BASH_SOURCE[0]}\")\n" +
			"top=$(git rev-parse --show-toplevel)\n" +
			"\"$script_dir/helper.sh\"\n${script_dir}/../lib/x.sh\n\"$root/lib/y.sh\"\n\"$here/z.py\"\n\"$top/cfg/w.sh\"\n" +
			"src=$root/lib\n\"$src/y.sh\"\n\"$tmp/scratch.sh\"\n",
		"tools/helper.sh": "", "lib/x.sh": "", "lib/y.sh": "", "tools/z.py": "", "cfg/w.sh": "",
	})
	inputs, err := supplyChainInputs(repo, run)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"tools/helper.sh", "lib/x.sh", "lib/y.sh", "tools/z.py", "cfg/w.sh"} {
		if _, ok := inputs[want]; !ok {
			t.Errorf("derivation dropped %s: %v", want, inputs)
		}
	}
	missing := newSupplyChainRepo(map[string]string{
		"tools/run.sh": "script_dir=$(dirname \"$0\")\n\"$script_dir/gone.sh\"\n",
	})
	_, err = supplyChainInputs(missing, run)
	if err == nil || !strings.Contains(err.Error(), "tools/run.sh") || !strings.Contains(err.Error(), "$script_dir/gone.sh") {
		t.Errorf("an unresolvable self-directory reference must fail naming file and token, got %v", err)
	}
	foreign := newSupplyChainRepo(map[string]string{"tools/run.sh": "\"$script_dir/gone.sh\"\n"})
	if _, err := supplyChainInputs(foreign, run); err != nil {
		t.Errorf("a variable the script does not assign to its own directory is not a file reference: %v", err)
	}
}

// A consumed Python file names repository files relative to __file__; those are
// inputs too, and an unresolvable code reference fails like it does in shell.
func TestSupplyChainDerivationResolvesPythonSelfDirReferences(t *testing.T) {
	run := map[string]string{"Fixture": "python3 -m unittest discover -s tools/suite"}
	repo := newSupplyChainRepo(map[string]string{
		"tools/suite/test_a.py": "from pathlib import Path\n" +
			"ROOT = Path(__file__).parents[1]\n" +
			"a = ROOT / \"check.py\"\n" +
			"b = Path(__file__).with_name(\"sibling.py\")\n" +
			"c = Path(__file__).resolve().parent.joinpath(\"data\", \"d.sh\")\n" +
			"d = Path(__file__).resolve().parents[2] / 'cfg' / 'e.sh'\n" +
			"text = Path(__file__).read_bytes()\n",
		"tools/check.py": "", "tools/suite/sibling.py": "", "tools/suite/data/d.sh": "", "cfg/e.sh": "",
	})
	inputs, err := supplyChainInputs(repo, run)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"tools/check.py", "tools/suite/sibling.py", "tools/suite/data/d.sh", "cfg/e.sh"} {
		if _, ok := inputs[want]; !ok {
			t.Errorf("derivation dropped %s: %v", want, inputs)
		}
	}
	// A bare directory expression is no reference; a with_name variable that names a directory is.
	refs, err := pyRefs("tools/suite/test_a.py", "ROOT = Path(__file__).parents[1]\nSPEC = Path(__file__).with_name('spec')\nx = SPEC / \"f.py\"\ny = Path(__file__).parent.parent / \"up.py\"\nz = self.ROOT / 'not.py'\n")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(refs)
	if want := []string{"tools/suite/spec", "tools/suite/spec/f.py", "tools/up.py"}; !reflect.DeepEqual(refs, want) {
		t.Errorf("pyRefs = %v, want %v", refs, want)
	}
	if _, err := pyRefs("a/b.py", "R = Path(__file__).parent\nR = Path(__file__).parents[1]\n"); err == nil {
		t.Error("a Python variable assigned two different paths was accepted")
	}
	missing := newSupplyChainRepo(map[string]string{
		"tools/suite/test_a.py": "ROOT = Path(__file__).parents[1]\nx = ROOT / \"gone.py\"\n",
	})
	_, err = supplyChainInputs(missing, run)
	if err == nil || !strings.Contains(err.Error(), "tools/suite/test_a.py") || !strings.Contains(err.Error(), "gone.py") {
		t.Errorf("an unresolvable Python reference must fail naming file and path, got %v", err)
	}
}

// verify-docs.sh is only grepped by check-cache-policy_test.sh, never run by the
// job, so the scripts its own steps run must not widen the trigger.
func TestSupplyChainTextOnlySourcesDoNotWidenTheTrigger(t *testing.T) {
	root, _, _, derived := supplyChainDerived(t)
	inputs := derived.inputs
	if _, ok := inputs["scripts/ci/verify-docs.sh"]; !ok {
		t.Error("verify-docs.sh is grepped by a fixture and must stay an input")
	}
	for _, page := range []string{"scripts/ci/check-docs-live_test.sh", "scripts/ci/check-doc-status.mjs", "scripts/ci/merge-security-feed_test.sh", "scripts/ci/check-security-feed-freshness_test.sh"} {
		if origin, ok := inputs[page]; ok {
			t.Errorf("%s became an input through %s", page, origin)
		}
		for _, entry := range readSupplyChainList(t, root) {
			if entry == page {
				t.Errorf("%s has a list entry, so a docs-only change would run the fixtures", page)
			}
		}
	}
}

// A script that points script_dir at a fixture (ceremony_test.sh does) stops
// naming real files through it until it assigns its own directory again, and a
// dirname with a trailing path maps to that path, not to the bare directory.
func TestSupplyChainDerivationFollowsReassignmentAndSuffixes(t *testing.T) {
	run := map[string]string{"Fixture": "./tools/run.sh"}
	repo := newSupplyChainRepo(map[string]string{
		"tools/run.sh": "early() { \"$script_dir/d.sh\"; }\n" +
			"script_dir=$(CDPATH='' cd -- \"$(dirname \"$0\")\" && pwd)\n" +
			"cp \"$script_dir/a.sh\" x\n" +
			"script_dir=$fixture_dir/repo/scripts/release\n" +
			"cat >\"$script_dir/gone.sh\" <<'SH'\nSH\n" +
			"script_dir=$(dirname \"$0\")\n" +
			"\"$script_dir/b.sh\"\n" +
			"libs=$(dirname \"$0\")/../lib\n\"$libs/c.sh\"\n" +
			"helper=$(dirname \"$0\")/a.sh\n\"$helper/gone.sh\"\n",
		"tools/a.sh": "", "tools/b.sh": "", "lib/c.sh": "", "tools/d.sh": "",
	})
	inputs, err := supplyChainInputs(repo, run)
	if err != nil {
		t.Fatal(err)
	}
	// d.sh is named above the assignment (a function body), which position
	// alone would skip; reassigned names that match nothing tracked stay silent.
	for _, want := range []string{"tools/a.sh", "tools/b.sh", "lib/c.sh", "tools/d.sh"} {
		if _, ok := inputs[want]; !ok {
			t.Errorf("derivation dropped %s: %v", want, inputs)
		}
	}
}

// Gap 3 of #1744 asked that a self-directory variable the derivation cannot place fail rather than
// be skipped. The derivation keeps every directory a name was ever assigned as a candidate, so a
// use it cannot place by position (a branch, a function-local assignment, text in a heredoc) still
// selects the tracked file under each candidate: it over-selects and never skips, and an
// unplaceable use that matches nothing tracked names no file, so there is nothing to fail on.
func TestSupplyChainDerivationNeverSkipsAnUnplacedSelfDirUse(t *testing.T) {
	run := map[string]string{"Fixture": "./tools/run.sh"}
	for name, script := range map[string]string{
		"if/else branch":               "if [ -n \"$X\" ]; then\n script_dir=$(dirname \"$0\")\nelse\n script_dir=/elsewhere\nfi\n\"$script_dir/a.sh\"\n",
		"local in a function":          "f() {\n local script_dir=$(dirname \"$0\")\n :\n}\nscript_dir=/elsewhere\n\"$script_dir/a.sh\"\n",
		"assignment text in a heredoc": "script_dir=/elsewhere\ncat <<'EOF'\nscript_dir=$(dirname \"$0\")\nEOF\nscript_dir=/elsewhere\n\"$script_dir/a.sh\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			repo := newSupplyChainRepo(map[string]string{"tools/run.sh": script, "tools/a.sh": ""})
			inputs, err := supplyChainInputs(repo, run)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := inputs["tools/a.sh"]; !ok {
				t.Errorf("an unplaced use of the script directory was skipped: %v", inputs)
			}
		})
	}
	// Nothing tracked under any candidate: no file to name, and no error.
	repo := newSupplyChainRepo(map[string]string{"tools/run.sh": "if x; then script_dir=$(dirname \"$0\"); else script_dir=/e; fi\n\"$script_dir/none.sh\"\n"})
	if _, err := supplyChainInputs(repo, run); err != nil {
		t.Errorf("an unplaced use naming nothing tracked failed: %v", err)
	}
}

// A path named only in a comment is not read; check-cache-policy_test.sh cites
// docs/development/ci.md that way, which must not make a docs page an input.
func TestSupplyChainDerivationSkipsCommentLines(t *testing.T) {
	run := map[string]string{"Fixture": "./tools/run.sh"}
	repo := newSupplyChainRepo(map[string]string{
		"tools/run.sh": "#!/bin/sh\nscript_dir=$(dirname \"$0\")\n" +
			"# keeps the entry small (docs/guide.md, $script_dir/gone.sh).\n" +
			"  # indented: docs/other.md\n" +
			"cat docs/read.md \"$script_dir/real.sh\" # trailing: docs/tail.md\n",
		"tools/real.sh": "true\n",
		"docs/guide.md": "x", "docs/other.md": "x", "docs/read.md": "x", "docs/tail.md": "x",
		"tools/check.py": "# Path(__file__).parent / 'gone.py'\nprint('docs/read.md')\n",
	})
	inputs, err := supplyChainInputs(repo, run)
	if err != nil {
		t.Fatalf("a comment-only reference failed the derivation: %v", err)
	}
	for _, p := range []string{"docs/read.md", "tools/real.sh", "docs/tail.md"} {
		if _, ok := inputs[p]; !ok {
			t.Errorf("%s is read by code and must stay an input", p)
		}
	}
	for _, p := range []string{"docs/guide.md", "docs/other.md"} {
		if origin, ok := inputs[p]; ok {
			t.Errorf("%s is named only in a comment but became an input through %s", p, origin)
		}
	}
}

// A #-leading line inside a heredoc or a Python triple-quoted string is data,
// not a comment: a path it names must stay an input.
func TestSupplyChainDerivationKeepsHashLinesInData(t *testing.T) {
	run := map[string]string{"Fixture": "./tools/run.sh tools/check.py"}
	repo := newSupplyChainRepo(map[string]string{
		"tools/run.sh": "cat >\"$tmp/list\" <<'EOF'\n# docs/heredoc.md\nEOF\n" +
			"cat <<-END\n\t# docs/tabbed.md\n\tEND\n# docs/comment.md\n",
		"tools/check.py":  "TEXT = \"\"\"\n# docs/python.md\n\"\"\"\n# docs/pycomment.md\n",
		"docs/heredoc.md": "x", "docs/tabbed.md": "x", "docs/python.md": "x",
		"docs/comment.md": "x", "docs/pycomment.md": "x",
	})
	inputs, err := supplyChainInputs(repo, run)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"docs/heredoc.md", "docs/tabbed.md", "docs/python.md"} {
		if _, ok := inputs[p]; !ok {
			t.Errorf("%s is named by a #-leading data line and must stay an input", p)
		}
	}
	for _, p := range []string{"docs/comment.md", "docs/pycomment.md"} {
		if _, ok := inputs[p]; ok {
			t.Errorf("%s is named only in a comment and must not be an input", p)
		}
	}
}

// TestSupplyChainDirExemptionsHoldStructurally holds every supplyChainDirNamedNotRead entry to the
// fact it rests on, and every Go package argument to the Go domain.
func TestSupplyChainDirExemptionsHoldStructurally(t *testing.T) {
	t.Parallel()
	root, repo, runs, derived := supplyChainDerived(t)
	goRuns, err := supplyChainGoRuns(runs)
	if err != nil {
		t.Fatal(err)
	}
	runScan := func(name string, skip ...string) (supplyChainRunScan, error) {
		return supplyChainRunScanOf(repo, runs, derived, goRuns, name, skip...)
	}
	for script, dirs := range supplyChainDirNamedNotRead {
		content, ok := repo.files[script]
		if !ok || !isCode(script) {
			t.Errorf("supplyChainDirNamedNotRead names %s, which is not a tracked script", script)
			continue
		}
		if _, ok := derived.inputs[script]; !ok && !strings.HasPrefix(script, "scripts/ci/") {
			t.Logf("%s is not itself an input; the entry only matters while something derives it", script)
		}
		names, err := repo.dirNames(script, withoutCommentLines(script, content))
		if err != nil {
			t.Fatal(err)
		}
		for dir, ex := range dirs {
			if ex.why == "" || !repo.isDir(dir) {
				t.Errorf("%s: %s needs a reason and must be a tracked directory", script, dir)
				continue
			}
			if _, named := names.read[dir]; !named {
				t.Errorf("%s no longer names %s as a possible read: drop the entry", script, dir)
			}
			if err := supplyChainDirExemptionError(script, dir, ex, repo, runs, runScan); err != nil {
				t.Error(err)
			}
		}
	}
	// A Go package argument is Go domain: a .go file under it must select the job or the test domain.
	classifier := filepath.Join(root, "scripts/ci/classify-changed-paths.sh")
	registry := filepath.Join(root, "scripts/ci/ci-job-registry.json")
	for _, bad := range supplyChainUncoveredGoDirs(t, classifier, registry, derived) {
		t.Error(bad)
	}
}

// Each exempt form must exempt only a mention that cannot read the tree: a command that reads the
// directory (cp, helm, find, grep over it, git archive) keeps it an input.
func TestSupplyChainDirMentionForms(t *testing.T) {
	repo := newSupplyChainRepo(map[string]string{"chart/hikyo/Chart.yaml": "", "cmd/hikyo/main.go": "", "web/a.ts": ""})
	for _, tc := range []struct {
		line, token string
		exempt      bool
		last        bool // judge the last occurrence of the token, not the first
	}{
		{`	./chart/hikyo) printf 'x\n' ;;`, "chart/hikyo", true, false},
		{`grep -F 'go build ./cmd/hikyo' "$f"`, "cmd/hikyo", true, false},
		{`printf 'checking chart/hikyo\n'`, "chart/hikyo", true, false},
		{`mkdir -p web chart/hikyo`, "chart/hikyo", true, false},
		{`[ -d chart/hikyo ] && echo y`, "chart/hikyo", true, false},
		{`[ "$*" = 'run chart/hikyo' ]`, "chart/hikyo", true, false},
		{`require_line "$script" 'cd "$repo_root/web"'`, "web", true, false},
		{`cp -R chart/hikyo "$work/c"`, "chart/hikyo", false, false},
		{`helm template x chart/hikyo --values v`, "chart/hikyo", false, false},
		{`grep -r secret chart/hikyo`, "chart/hikyo", false, false},
		{`git archive "$commit" chart/hikyo | tar -x`, "chart/hikyo", false, false},
		{`find chart/hikyo -name '*.yaml'`, "chart/hikyo", false, false},
		{`chart=${1:-chart/hikyo}`, "chart/hikyo", false, false},
		// An exemption covers its own occurrence: the first is exempt, the second reads.
		{`[ -d chart/hikyo ] && find chart/hikyo -type f`, "chart/hikyo", true, false},
		{`[ -d chart/hikyo ] && find chart/hikyo -type f`, "chart/hikyo", false, true},
		{`echo "chart/hikyo"; cat chart/hikyo`, "chart/hikyo", true, false},
		{`echo "chart/hikyo"; cat chart/hikyo`, "chart/hikyo", false, true},
		{`grep 'chart/hikyo' f && cp -R chart/hikyo w`, "chart/hikyo", false, true},
		{`mkdir -p chart/hikyo && ls chart/hikyo`, "chart/hikyo", false, true},
	} {
		off := strings.Index(tc.line, tc.token)
		if tc.last {
			off = strings.LastIndex(tc.line, tc.token)
		}
		if got := repo.supplyChainDirMention(tc.line, tc.token, off) != ""; got != tc.exempt {
			t.Errorf("%q (offset %d): exempt=%t, want %t", tc.line, off, got, tc.exempt)
		}
	}
	goAt := func(line string) int { return strings.LastIndex(line, "./cmd/hikyo") + 2 }
	for line, want := range map[string]bool{
		`go build -o "$work/h" ./cmd/hikyo`:         true,
		`cp -R ./cmd/hikyo "$work"`:                 false,
		`go build ./cmd/hikyo && cp -R ./cmd/hikyo`: false, // the copy is a command of its own
		`"$GO_BIN" -C "$root" run -p 2 ./cmd/hikyo`: true,
		`"${GO_BIN:-go}" run ./cmd/hikyo`:           true,
		`run(["go", "test", "-v", "./cmd/hikyo"])`:  true,
		`grep -R go ./cmd/hikyo`:                    false, // go is the pattern
		`grep -R "go build" ./cmd/hikyo`:            false,
	} {
		if got := repo.goDirMention(line, "cmd/hikyo", "cmd/hikyo", goAt(line)); got != want {
			t.Errorf("%q: Go domain=%t, want %t", line, got, want)
		}
	}
}

// The default of ${1:-chart/hikyo} and a directory a script is handed must make the whole directory
// an input, so a change under chart/hikyo/templates selects the job (#1750).
func TestSupplyChainDirectoryDefaultsAreInputs(t *testing.T) {
	repo := newSupplyChainRepo(map[string]string{
		"scripts/ci/check-chart.sh":                "#!/bin/sh\nchart=${1:-chart/hikyo}\nhelm template x \"$chart\"\n",
		"chart/hikyo/Chart.yaml":                   "",
		"chart/hikyo/templates/networkpolicy.yaml": "",
		"scripts/ci/prose.sh":                      "#!/bin/sh\n# chart/hikyo is documented in docs\nprintf 'see chart/hikyo\\n'\ngh api repos/x\n",
		"docs/a.md":                                "",
	})
	d, err := deriveSupplyChain(repo, map[string]string{"check": "./scripts/ci/check-chart.sh\n./scripts/ci/prose.sh"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if origin, ok := d.inputs["chart/hikyo"]; !ok || origin != "scripts/ci/check-chart.sh" {
		t.Fatalf("chart/hikyo is not an input from check-chart.sh: %v", d.inputs)
	}
	if _, bare := d.inputs["docs"]; bare {
		t.Errorf("a prose word became an input: %v", d.inputs)
	}
	misses := supplyChainListMisses([]string{"scripts/ci/check-chart.sh", "scripts/ci/prose.sh"}, supplyChainExpandDirs(repo, d.inputs))
	if !strings.Contains(strings.Join(misses, "\n"), "chart/hikyo/templates/networkpolicy.yaml") {
		t.Errorf("a list without the directory must name the template: %v", misses)
	}
}

// Mutation: the parity fixture with one more checker call that reaches the real registry (finding 1
// of the #1748 re-review: `"$checker" ""` passed because the old check only required a quote).
func TestSupplyChainParityCallGuardRejectsAnEmptyRegistry(t *testing.T) {
	_, repo, _, _ := supplyChainDerived(t)
	real := strings.Split(repo.files["scripts/ci/check-parity-issues_test.sh"], "\n")
	if _, bad := supplyChainParityCallErrors(real); len(bad) != 0 {
		t.Fatalf("the real fixture must pass: %v", bad)
	}
	for _, call := range []string{`"$checker" ""`, `"$checker" ''`, `"$checker"`, `"$checker" "" extra`, `"$checker" $registry`, `$checker ""`, `"${checker}" ""`, `${checker} ''`, `$checker`, `"$script_dir/check-parity-issues.sh"`, `./scripts/ci/check-parity-issues.sh ""`, `"$script_dir"/check-parity-issues.sh "$registry"`, `echo "a # b"; "$checker" ""`, `echo "a # "; "$checker" "" # c`} {
		if _, bad := supplyChainParityCallErrors(append(append([]string(nil), real...), call)); len(bad) != 1 {
			t.Errorf("a call %s reaching the real registry was accepted: %v", call, bad)
		}
	}
	for _, line := range []string{`"$checker" "$tmp/own.yaml"`, `"$checker" "$tmp/own.yaml" # check-parity-issues.sh uses a fixture registry`, `"$script_dir/check-parity-issues.sh" "$tmp/own.yaml"`, `	# check-parity-issues.sh reads the real registry`} {
		if _, bad := supplyChainParityCallErrors(append(append([]string(nil), real...), line)); len(bad) != 0 {
			t.Errorf("%s was refused: %v", line, bad)
		}
	}
}

// Mutation: an exempt mention of a directory and a read of it on one line. The exemption belongs to
// the occurrence it covers, not to the line (finding 4 of the #1748 re-review: appending
// `[ -d docs/site ] && find docs/site -type f` to check-chart.sh passed every guard).
func TestSupplyChainDirMentionExemptsOnlyItsOwnOccurrence(t *testing.T) {
	repo := newSupplyChainRepo(map[string]string{"tools/run.sh": "", "docs/site/a.md": "", "web/a.ts": ""})
	for name, tc := range map[string]struct{ line, dir string }{
		"existence test then find":    {`[ -d docs/site ] && find docs/site -type f`, "docs/site"},
		"bare operand after a test":   {`[ -d web ] && find web -type f`, "web"},
		"echo then cat":               {`echo "checking docs/site"; cat docs/site`, "docs/site"},
		"echo then a command in it":   {`echo "files: $(ls docs/site)"`, "docs/site"},
		"grep pattern then a copy":    {`grep 'docs/site' f && cp -R docs/site "$work"`, "docs/site"},
		"grep pattern, same operand":  {`grep -q 'docs/site' docs/site`, "docs/site"},
		"single-line case arm":        {`docs/site) cp -R docs/site "$work" ;;`, "docs/site"},
		"mkdir then find":             {`mkdir -p docs/site && find docs/site`, "docs/site"},
		"string test then a read":     {`[ "$x" = y ] && cat docs/site`, "docs/site"},
		"string test, quoted operand": {`[ "$*" = 'run docs/site' ] && cat docs/site`, "docs/site"},
		"quoted expectation then cat": {`require_line "$s" 'docs/site'; cat docs/site`, "docs/site"},
		"mkdir of a substitution":     {`mkdir -p "$tmp/$(find docs/site -type d | head -n 1)"`, "docs/site"},
		"mkdir of backticks":          {"mkdir -p `ls docs/site`", "docs/site"},
		"mkdir of an escaped quote":   {`mkdir -p "$tmp/a\""; ls docs/site`, "docs/site"},
		"mkdir of a bare escape":      {`mkdir -p a\"; ls docs/site`, "docs/site"},
		"string test, substitution":   {`[ "$x" = "$(ls docs/site)" ]`, "docs/site"},
	} {
		t.Run(name, func(t *testing.T) {
			names, err := repo.dirNames("tools/run.sh", tc.line+"\n")
			if err != nil {
				t.Fatal(err)
			}
			if names.read[tc.dir] == "" {
				t.Errorf("%q: a read of %s on the same line as an exempt mention was exempted (exempt %v)", tc.line, tc.dir, names.exempt[tc.dir])
			}
		})
	}
	// The same mentions alone stay exempt, so the guard is not simply stricter everywhere.
	for _, line := range []string{`[ -d docs/site ] && echo y`, `echo "checking docs/site"`, `grep 'docs/site' f`, `docs/site) printf 'x\n' ;;`, `mkdir -p docs/site`, `[ "$*" = 'run docs/site' ]`, `require_line "$s" 'docs/site'`} {
		names, err := repo.dirNames("tools/run.sh", line+"\n")
		if err != nil {
			t.Fatal(err)
		}
		if names.read["docs/site"] != "" || len(names.exempt["docs/site"]) == 0 {
			t.Errorf("%q: a lone exempt mention was counted as a read: %v", line, names.read)
		}
	}
	// A real script: the chart script with the probe appended must name docs/site as a read.
	_, real, _, _ := supplyChainDerived(t)
	const script = "scripts/ci/check-chart.sh"
	names, err := real.dirNames(script, withoutCommentLines(script, real.files[script])+"\n[ -d docs/site ] && find docs/site -type f\n")
	if err != nil {
		t.Fatal(err)
	}
	if names.read["docs/site"] == "" {
		t.Errorf("the probe appended to %s was not counted as a read of docs/site: %v", script, names.read)
	}
}

// supplyChainWithAppended returns a copy of the repository where each file gets the text appended
// (a new file is created), the shape of a probe a later change could add.
func supplyChainWithAppended(repo supplyChainRepo, appended map[string]string) supplyChainRepo {
	files := map[string]string{}
	for k, v := range repo.files {
		files[k] = v
	}
	for k, v := range appended {
		files[k] += v
	}
	return newSupplyChainRepo(files)
}

// Mutations of finding 5 of the #1748 re-review: a script a derived input starts to run through a
// wrapper the old "executed" walk did not follow (timeout, nohup, stdbuf, flock, a shell function),
// through a Go exec of a named script, or through a helper that execs (gateCommand), must fail the
// never-executed exemptions and the text-only guard; the unmodified tree passes both.
func TestSupplyChainRunScanFindsWrappedAndGoRuns(t *testing.T) {
	t.Parallel()
	_, repo, runs, derived := supplyChainDerived(t)
	goRuns, err := supplyChainGoRuns(runs)
	if err != nil {
		t.Fatal(err)
	}
	const spa = "scripts/ci/build-spa.sh"
	scan := func(r supplyChainRepo, name string, skip ...string) supplyChainRunScan {
		t.Helper()
		got, err := supplyChainRunScanOf(r, runs, derived, goRuns, name, skip...)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, name := range []string{"build-spa.sh", "check-client-skew.sh", "compose-demo.sh", "k8s-e2e.sh", "install-corepack.sh", "verify-docs.sh"} {
		if got := scan(repo, name, "scripts/ci/"+name); len(got.runs) != 0 {
			t.Fatalf("the unmodified tree may run %s: %v", name, got.runs)
		}
	}
	const probeHead = "\nscript_dir=$(dirname -- \"$0\")\n"
	shell := map[string]string{
		"timeout":          probeHead + "timeout 600 \"$script_dir/build-spa.sh\"\n",
		"nohup":            probeHead + "nohup \"$script_dir/build-spa.sh\" &\n",
		"stdbuf":           probeHead + "stdbuf -oL \"$script_dir/build-spa.sh\"\n",
		"flock":            probeHead + "flock /tmp/x \"$script_dir/build-spa.sh\"\n",
		"shell function":   "\nrun() { \"$@\"; }\nrun ./scripts/ci/build-spa.sh\n",
		"after a grep":     "\ngrep -q x f && ./scripts/ci/build-spa.sh\n",
		"after an echo":    "\necho \"building\"; ./scripts/ci/build-spa.sh\n",
		"alias":            "\nspa=./scripts/ci/build-spa.sh\n\"$spa\"\n",
		"env prefix":       "\nFOO=1 ./scripts/ci/build-spa.sh\n",
		"subshell close":   "\n(cd web &&\n./scripts/ci/build-spa.sh)\n",
		"printf to sh":     "\nprintf '%s\\n' \"./scripts/ci/build-spa.sh\" | sh\n",
		"echo substituted": "\n\"$(echo ./scripts/ci/build-spa.sh)\"\n",
		"alias default":    "\nspa=./scripts/ci/build-spa.sh\n\"${spa:-:}\"\n",
		"alias after text": "\nspa=./scripts/ci/build-spa.sh\ngrep -q x \"$spa\" && \"${spa:-:}\"\n",
	}
	for name, probe := range shell {
		t.Run("shell "+name, func(t *testing.T) {
			mutated := supplyChainWithAppended(repo, map[string]string{"scripts/ci/check-chart.sh": probe})
			if got := scan(mutated, "build-spa.sh", spa); len(got.runs) == 0 {
				t.Fatalf("a wrapped run of build-spa.sh in a derived script was not found")
			}
			ex := supplyChainDirNamedNotRead[spa]["web"]
			runScan := func(n string, skip ...string) (supplyChainRunScan, error) {
				return supplyChainRunScanOf(mutated, runs, derived, goRuns, n, skip...)
			}
			if err := supplyChainDirExemptionError(spa, "web", ex, mutated, runs, runScan); err == nil {
				t.Errorf("the never-executed exemption of %s accepted a run of it", spa)
			}
		})
	}
	// Text-only files: the same probes aimed at them.
	for _, textOnly := range []string{"scripts/ci/verify-docs.sh", "scripts/ci/k8s-e2e.sh", "scripts/ci/install-corepack.sh"} {
		mutated := supplyChainWithAppended(repo, map[string]string{"scripts/ci/check-chart.sh": "\ntimeout 600 \"$script_dir/" + path.Base(textOnly) + "\"\n"})
		if got := scan(mutated, path.Base(textOnly), textOnly); len(got.runs) == 0 {
			t.Errorf("a wrapped run of text-only %s was not found", textOnly)
		}
	}
	goProbes := map[string]map[string]string{
		"exec.Command of the script": {"scripts/ci/zz_probe_test.go": "package ci_test\nimport (\"os/exec\"; \"testing\")\nfunc TestMainValidationWorkflowPolicyProbe(t *testing.T) { exec.Command(\"sh\", \"build-spa.sh\") }\n"},
		"a helper that execs":        {"scripts/ci/pr-gate/zz_probe_test.go": "package main\nimport \"testing\"\nfunc TestProbeGate(t *testing.T) { _ = gateCommand(nil, \"sh\", \"scripts/ci/build-spa.sh\") }\n"},
	}
	for name, files := range goProbes {
		t.Run("go "+name, func(t *testing.T) {
			mutated := supplyChainWithAppended(repo, files)
			got := scan(mutated, "build-spa.sh", spa)
			if len(got.runs) == 0 {
				t.Fatalf("a Go test that runs build-spa.sh was not found")
			}
			runScan := func(n string, skip ...string) (supplyChainRunScan, error) {
				return supplyChainRunScanOf(mutated, runs, derived, goRuns, n, skip...)
			}
			if err := supplyChainDirExemptionError(spa, "web", supplyChainDirNamedNotRead[spa]["web"], mutated, runs, runScan); err == nil {
				t.Errorf("the never-executed exemption of %s accepted a Go test that runs it", spa)
			}
		})
	}
	// A Go test that only names or reads the script as text does not run it.
	text := supplyChainWithAppended(repo, map[string]string{"scripts/ci/zz_probe_test.go": "package ci_test\nimport (\"os\"; \"strings\"; \"testing\")\nfunc TestMainValidationWorkflowPolicyText(t *testing.T) { b, _ := os.ReadFile(\"build-spa.sh\"); _ = strings.Contains(string(b), \"build-spa.sh\") }\n"})
	if got := scan(text, "build-spa.sh", spa); len(got.runs) != 0 {
		t.Errorf("a Go test that only reads the script was counted as running it: %v", got.runs)
	}
}

// Mutations of finding 6: the pre-push and Storybook exemptions rest on the signature fixture, the
// one fixture of the job that runs the hook, building a repository without web or clients/ts. The
// unmodified tree passes; each of these must fail.
func TestSupplyChainHookExemptionsRestOnTheSignatureFixture(t *testing.T) {
	t.Parallel()
	_, repo, runs, derived := supplyChainDerived(t)
	goRuns, err := supplyChainGoRuns(runs)
	if err != nil {
		t.Fatal(err)
	}
	const hook, suite = ".githooks/pre-push", "scripts/ci/storybook-suite.sh"
	check := func(r supplyChainRepo, steps map[string]string, script, dir string, ex supplyChainDirExemption) error {
		runScan := func(n string, skip ...string) (supplyChainRunScan, error) {
			return supplyChainRunScanOf(r, steps, derived, goRuns, n, skip...)
		}
		return supplyChainDirExemptionError(script, dir, ex, r, steps, runScan)
	}
	cases := []struct{ script, dir string }{{hook, "web"}, {hook, "clients/ts"}, {suite, "clients/ts"}}
	for _, c := range cases {
		if err := check(repo, runs, c.script, c.dir, supplyChainDirNamedNotRead[c.script][c.dir]); err != nil {
			t.Fatalf("the unmodified tree failed %s %s: %v", c.script, c.dir, err)
		}
	}
	// The fixture scripts/git/pre-push_test.sh builds web and clients/ts but no step runs it.
	for _, c := range cases {
		ex := supplyChainDirNamedNotRead[c.script][c.dir]
		ex.with = "scripts/git/pre-push_test.sh"
		if err := check(repo, runs, c.script, c.dir, ex); err == nil {
			t.Errorf("%s %s: an exemption resting on a fixture no step runs was accepted", c.script, c.dir)
		}
	}
	withoutStep := map[string]string{}
	for step, run := range runs {
		if !strings.Contains(run, supplyChainHookFixture) {
			withoutStep[step] = run
		}
	}
	withStep := func(extra string) map[string]string {
		m := map[string]string{"Probe": extra}
		for k, v := range runs {
			m[k] = v
		}
		return m
	}
	fixture := supplyChainHookFixture
	for name, mutation := range map[string]struct {
		repo  supplyChainRepo
		steps map[string]string
	}{
		"no step runs the fixture":        {repo, withoutStep},
		"the fixture creates web":         {supplyChainWithAppended(repo, map[string]string{fixture: "\nmkdir -p \"$repo/web\"\n"}), runs},
		"the fixture creates clients/ts":  {supplyChainWithAppended(repo, map[string]string{fixture: "\nmkdir -p \"$repo/clients/ts\"\n"}), runs},
		"the fixture copies the suite":    {supplyChainWithAppended(repo, map[string]string{fixture: "\ncp \"$(dirname \"$0\")/storybook-suite.sh\" \"$repo/scripts/ci/\"\n"}), runs},
		"the fixture copies the tree":     {supplyChainWithAppended(repo, map[string]string{fixture: "\ncp -R \"$(dirname \"$0\")/../..\" \"$repo/src\"\n"}), runs},
		"the fixture rsyncs the tree":     {supplyChainWithAppended(repo, map[string]string{fixture: "\nrsync -a \"$(dirname \"$0\")/../../\" \"$repo/\"\n"}), runs},
		"the fixture copies a directory":  {supplyChainWithAppended(repo, map[string]string{fixture: "\ncp \"$(dirname \"$0\")/../../web\" \"$repo/\"\n"}), runs},
		"a step runs the hook":            {repo, withStep("./.githooks/pre-push")},
		"a derived script runs the hook":  {supplyChainWithAppended(repo, map[string]string{"scripts/ci/check-chart.sh": "\ntimeout 60 \"$repo_root/.githooks/pre-push\"\n"}), runs},
		"a derived script runs the suite": {supplyChainWithAppended(repo, map[string]string{"scripts/ci/check-chart.sh": "\nnohup scripts/ci/storybook-suite.sh &\n"}), runs},
		"a Go test runs the hook":         {supplyChainWithAppended(repo, map[string]string{"scripts/ci/zz_probe_test.go": "package ci_test\nimport (\"os/exec\"; \"testing\")\nfunc TestMainValidationWorkflowPolicyProbe(t *testing.T) { exec.Command(\"sh\", \".githooks/pre-push\") }\n"}), runs},
	} {
		failed := false
		for _, c := range cases {
			failed = failed || check(mutation.repo, mutation.steps, c.script, c.dir, supplyChainDirNamedNotRead[c.script][c.dir]) != nil
		}
		if !failed {
			t.Errorf("%s: every hook exemption still held", name)
		}
	}
}

// Mutation (finding 7): a bare top-level directory is read through cd, pushd, a package manager's
// --dir or --prefix, git -C, a recursive grep or rg; each makes it an input, while a bare word that
// is prose, a pattern or a variable name does not.
func TestSupplyChainBareDirectoryOperands(t *testing.T) {
	repo := newSupplyChainRepo(map[string]string{"tools/run.sh": "", "web/a.ts": "", "clients/ts/b.ts": ""})
	for _, tc := range []struct{ line, dir string }{
		{`grep -rlq x web`, "web"},
		{`grep -R x web`, "web"},
		{`(cd clients && pnpm install --frozen-lockfile)`, "clients"},
		{`cd web`, "web"},
		{`pushd web >/dev/null`, "web"},
		{`pnpm --dir web install`, "web"},
		{`pnpm --dir=web install`, "web"},
		{`pnpm --prefix web run test`, "web"},
		{`git -C web status`, "web"},
		{`rg TODO web`, "web"},
		{`cd clients; pnpm install`, "clients"},
		{`find web/ -type f -exec cat {} +`, "web"},
		{`ls web/`, "web"},
		{`CDPATH= cd web && pnpm install`, "web"},
		{`GIT_DIR=x git -C web status`, "web"},
	} {
		names, err := repo.dirNames("tools/run.sh", tc.line+"\n")
		if err != nil {
			t.Fatal(err)
		}
		if names.read[tc.dir] == "" {
			t.Errorf("%q: the read of %s was not seen (read %v, exempt %v)", tc.line, tc.dir, names.read, names.exempt)
		}
	}
	for _, line := range []string{`echo web`, `grep -q web file`, `grep x file | cut -d: -f1 web_x`, `printf 'cd web\n'`, `gh api web`, `web=1`, `x=$web`, `msg="see web"`} {
		names, err := repo.dirNames("tools/run.sh", line+"\n")
		if err != nil {
			t.Fatal(err)
		}
		if len(names.read) != 0 {
			t.Errorf("%q: a bare word that reads nothing became a read: %v", line, names.read)
		}
	}
}
