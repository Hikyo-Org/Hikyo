package ci_test

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Mutations from the CodeRabbit review of #1759: each one escaped a supply-chain guard.

// A grep pattern is text, but a command substitution inside it runs before grep does.
func TestSupplyChainGrepSubstitutionReadsTheDirectory(t *testing.T) {
	repo := newSupplyChainRepo(map[string]string{"tools/run.sh": "", "docs/site/a.md": ""})
	for line, read := range map[string]bool{
		`grep "$(find docs/site -type f)" patterns.txt`: true,
		"grep \"`ls docs/site`\" patterns.txt":          true,
		`grep -e "$(cat docs/site/*)" patterns.txt`:     true,
		`grep 'docs/site' patterns.txt`:                 false,
		`grep "docs/site" patterns.txt`:                 false,
		`grep '$(find docs/site -type f)' patterns.txt`: false, // single quotes run nothing
	} {
		names, err := repo.dirNames("tools/run.sh", line+"\n")
		if err != nil {
			t.Fatal(err)
		}
		if got := names.read["docs/site"] != ""; got != read {
			t.Errorf("%q: read=%t, want %t", line, got, read)
		}
	}
}

// //go:embed takes Go-quoted patterns, which may hold spaces.
func TestSupplyChainGoEmbedQuotedPatterns(t *testing.T) {
	repo := newSupplyChainRepo(map[string]string{
		"p/a_test.go":              "package p\nimport _ \"embed\"\n//go:embed \"assets/test policy.txt\" `assets/raw policy.txt` plain.txt \"all:dir x\"\nvar x string\n",
		"p/assets/test policy.txt": "", "p/assets/raw policy.txt": "", "p/plain.txt": "", "p/dir x/y.json": "",
	})
	res, err := repo.goExecs("p", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"p/assets/test policy.txt", "p/assets/raw policy.txt", "p/plain.txt", "p/dir x/y.json"} {
		if res.data[f] == "" {
			t.Errorf("embedded %q is not derived: %v", f, res.data)
		}
	}
	for _, bad := range []string{`"assets/gone policy.txt"`, `"unterminated`} {
		missing := supplyChainWithAppended(repo, map[string]string{"p/b_test.go": "package p\n//go:embed " + bad + "\nvar y string\n"})
		if _, err := missing.goExecs("p", nil); err == nil {
			t.Errorf("pattern %s names no tracked file and was accepted", bad)
		}
	}
}

// os.ReadDir("fixtures") reads the same directory as os.ReadDir("./fixtures").
func TestSupplyChainGoBareDirectoryArgument(t *testing.T) {
	repo := newSupplyChainRepo(map[string]string{
		"p/a_test.go": `package p
import ("os"; "testing")
func TestBare(t *testing.T) { os.ReadDir("fixtures"); os.ReadDir("nothing"); os.ReadDir(".."); os.ReadDir(".") }
`,
		"p/fixtures/rules.json": "", "other/x.json": "",
	})
	res, err := repo.goExecs("p", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.data["p/fixtures/rules.json"] == "" || len(res.data) != 1 || len(res.unresolved) != 0 {
		t.Errorf("want only p/fixtures/rules.json: data %v unresolved %v", res.data, res.unresolved)
	}
}

// A -run filter the shell expands cannot be compiled as the literal text.
func TestSupplyChainRunFilterMustBeLiteral(t *testing.T) {
	for _, filter := range []string{`"$tests"`, `$tests`, `"${tests}"`, `"$(cat f)"`, `"^$prefix"`, `"$1"`, `"$@"`, `'^TestA$'"$more"`, `^Test$more`, `$'^TestSelected$'`, `$"^TestSelected"`, `"^TestSelected\$"`, `^TestSelected\$`} {
		if _, err := supplyChainGoRuns(map[string]string{"s": "go test ./internal/app -run " + filter}); err == nil {
			t.Errorf("-run %s was accepted as a literal filter", filter)
		}
	}
	for _, filter := range []string{`'^TestSelected$'`, `"^TestSelected$"`, `^TestSelected$`, `'^(TestA$|TestB$)'`, `"^(TestA$|TestB$)"`} {
		runs, err := supplyChainGoRuns(map[string]string{"s": "go test ./internal/app -run " + filter})
		if err != nil || runs["internal/app"] == nil || !runs["internal/app"].MatchString("TestSelected") && !runs["internal/app"].MatchString("TestA") {
			t.Errorf("literal -run %s was refused or lost: %v %v", filter, runs, err)
		}
	}
}

// The checker falls back to the real registry on an empty argument, however it is spelled.
func TestSupplyChainParityCallGuardRequiresANonEmptyArgument(t *testing.T) {
	_, repo, _, _ := supplyChainDerived(t)
	real := strings.Split(repo.files["scripts/ci/check-parity-issues_test.sh"], "\n")
	for _, probe := range [][]string{
		{`registry_override=''`, `"$checker" "$registry_override"`},
		{`x=""`, `"$checker" "$x"`},
		{`"$checker" "$never_assigned"`},
		{`"$checker" "${never_assigned}"`},
		{`x="$work/a.yaml"`, `x=`, `"$checker" "$x"`},
		{`x="$work/a.yaml"`, `read -r x`, `"$checker" "$x"`},
		{`for x in $list; do`, `"$checker" "$x"`},
		{`x="$other"`, `"$checker" "$x"`},
		{`"$checker" "$a$b"`},
		{`"$checker" "$(true)"`},
		{`"$checker" "${x:+$work/a.yaml}"`},
		{`registry_override='' "$checker" "$registry_override"`},
		{`x="$work/a.yaml" "$checker" "$x"`},
		{`if false; then x="$work/a.yaml"; fi`, `"$checker" "$x"`},
		{`( x="$work/a.yaml" )`, `"$checker" "$x"`},
		{`"$checker" "$x"`, `x="$work/a.yaml"`},
		{`	x="$work/a.yaml"`, `"$checker" "$x"`},
		{`: "${x:=}"`, `if false; then`, `x="$work/a.yaml"`, `fi`, `"$checker" "$x"`},
	} {
		if _, bad := supplyChainParityCallErrors(append(append([]string(nil), real...), probe...)); len(bad) != 1 {
			t.Errorf("%q: an argument that may be empty was accepted: %v", probe, bad)
		}
	}
	for _, probe := range [][]string{{`"$checker" "$work/own.yaml"`}, {`"$checker" "${work}/own.yaml" extra`}} {
		if _, bad := supplyChainParityCallErrors(append(append([]string(nil), real...), probe...)); len(bad) != 0 {
			t.Errorf("%q: a non-empty argument was refused: %v", probe, bad)
		}
	}
}

// A directory used above its variable's assignment is still a candidate.
func TestSupplyChainShellFallbackKeepsDirectories(t *testing.T) {
	repo := newSupplyChainRepo(map[string]string{
		"tools/run.sh":      "#!/bin/sh\nscan() { find \"$root/assets\" -type f; }\nroot=$(dirname \"$0\")/../lib\nscan\n",
		"lib/assets/a.json": "",
	})
	d, err := deriveSupplyChain(repo, map[string]string{"s": "./tools/run.sh"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.inputs["lib/assets"] == "" {
		t.Errorf("lib/assets is not a directory input: %v", d.inputs)
	}
}

// A data file the job reads under a directory input is probed itself: a rule that sends only that
// file elsewhere leaves the directory's own fallback intact.
func TestSupplyChainClassifierProbesConsumedData(t *testing.T) {
	t.Parallel()
	root, repo, _, derived := supplyChainDerived(t)
	registry := filepath.Join(root, "scripts/ci/ci-job-registry.json")
	const file = "chart/hikyo/templates/networkpolicy.yaml"
	bad := strings.Join(supplyChainUncovered(t, supplyChainNarrowedClassifier(t, root, file), registry, repo, derived), "\n")
	if !strings.Contains(bad, file) || strings.Contains(bad, "chart/hikyo/probe") {
		t.Fatalf("narrowing %s escaped the classifier guard or flagged the directory fallback: %q", file, bad)
	}
	// A file that is not the directory's sample (#1763 item 12), with the chart as the only input.
	const other = "chart/hikyo/templates/_helpers.tpl"
	chart := supplyChainWithAllData(repo, supplyChainDerivation{inputs: map[string]string{"chart/hikyo": "check-chart.sh"}})
	if got := supplyChainUncovered(t, supplyChainNarrowedClassifier(t, root, other), registry, repo, chart); len(got) != 1 || !strings.HasPrefix(got[0], other+" ") {
		t.Fatalf("narrowing %s escaped the classifier guard: %q", other, got)
	}
}

// supplyChainNarrowedClassifier writes a copy of the classifier that sends file alone elsewhere.
func supplyChainNarrowedClassifier(t *testing.T, root, file string) string {
	t.Helper()
	classifier, err := os.ReadFile(filepath.Join(root, "scripts/ci/classify-changed-paths.sh"))
	if err != nil {
		t.Fatal(err)
	}
	mutated := string(classifier)
	for anchor, with := range map[string]string{
		"\t\tcase \"$path\" in\n\t\tapi/openapi.yaml |":               "\t\tcase \"$path\" in\n\t\t" + file + ") ;;\n\t\tapi/openapi.yaml |",
		"\t\tcase \"$path\" in\n\t\t# No root lane builds the nested": "\t\tcase \"$path\" in\n\t\t" + file + ")\n\t\t\tselect_class docs\n\t\t\t;;\n\t\t# No root lane builds the nested",
	} {
		if !strings.Contains(mutated, anchor) {
			t.Fatalf("classifier lost the case the mutation anchors to: %q", anchor)
		}
		mutated = strings.Replace(mutated, anchor, with, 1)
	}
	narrowed := filepath.Join(t.TempDir(), "classify.sh")
	if err := os.WriteFile(narrowed, []byte(mutated), 0o600); err != nil {
		t.Fatal(err)
	}
	return narrowed
}

// A for-loop word list runs the script if the body runs the loop variable.
func TestSupplyChainRunScanFollowsLoopVariables(t *testing.T) {
	t.Parallel()
	_, repo, runs, derived := supplyChainDerived(t)
	goRuns, err := supplyChainGoRuns(runs)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		probe string
		runs  bool
	}{
		"one line":     {"for p in './scripts/ci/build-spa.sh'; do \"$p\"; done\n", true},
		"multi line":   {"for p in './scripts/ci/build-spa.sh'; do\n\t\"$p\"\ndone\n", true},
		"braced":       {"for p in './scripts/ci/build-spa.sh'; do\n\tsh \"${p}\"\ndone\n", true},
		"copied":       {"for p in './scripts/ci/build-spa.sh'; do\n\tq=$p\n\t\"$q\"\ndone\n", true},
		"data only":    {"for p in './scripts/ci/build-spa.sh'; do\n\texpect_plan name '{}' \"$p\"\n\tgrep -q x \"$p\"\n\techo \"$p\"\ndone\n", false},
		"other prefix": {"for p in './scripts/ci/build-spa.sh'; do\n\techo \"$p\"\n\t\"$prog\"\ndone\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			mutated := supplyChainWithAppended(repo, map[string]string{"scripts/ci/check-chart.sh": "\n" + tc.probe})
			got, err := supplyChainRunScanOf(mutated, runs, derived, goRuns, "build-spa.sh", "scripts/ci/build-spa.sh")
			if err != nil {
				t.Fatal(err)
			}
			if (len(got.runs) > 0) != tc.runs {
				t.Errorf("runs=%v, want a run: %t", got.runs, tc.runs)
			}
		})
	}
}

// An imported package's embeds are guarded like its Go source, not listed; a tested package's own
// embeds stay inputs.
func TestSupplyChainImportedEmbedsAreGuardedNotListed(t *testing.T) {
	_, _, _, derived := supplyChainDerived(t)
	for _, f := range []string{"api/openapi.yaml", "internal/buildcompat/development.json", "internal/store/upgrade/genesis/sqlite.json", "internal/service/common-passwords.txt"} {
		if derived.importedEmbeds[f] == "" || derived.inputs[f] != "" {
			t.Errorf("%s: imported embed of %q, input from %q; want guarded and not listed", f, derived.importedEmbeds[f], derived.inputs[f])
		}
	}
	if derived.inputs["scripts/ci/testdata/analysis-shards-step-all.sh"] == "" {
		t.Error("scripts/ci/testdata/analysis-shards-step-all.sh is embedded by a tested package and is not an input")
	}
}

// Sending an imported embed only to the fixtures, away from the Go test job, fails the guard.
func TestSupplyChainClassifierSendsImportedEmbedsToTest(t *testing.T) {
	t.Parallel()
	root, _, _, derived := supplyChainDerived(t)
	classifier, err := os.ReadFile(filepath.Join(root, "scripts/ci/classify-changed-paths.sh"))
	if err != nil {
		t.Fatal(err)
	}
	const file = "internal/buildcompat/development.json"
	const anchor = "\t\tcase \"$path\" in\n\t\t# No root lane builds the nested"
	if !strings.Contains(string(classifier), anchor) {
		t.Fatalf("classifier lost the case the mutation anchors to: %q", anchor)
	}
	narrowed := filepath.Join(t.TempDir(), "classify.sh")
	mutated := strings.Replace(string(classifier), anchor, "\t\tcase \"$path\" in\n\t\t"+file+")\n\t\t\tselect_class supply-chain-data\n\t\t\t;;\n\t\t# No root lane builds the nested", 1)
	if err := os.WriteFile(narrowed, []byte(mutated), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := supplyChainUncoveredImportedEmbeds(t, narrowed, filepath.Join(root, "scripts/ci/ci-job-registry.json"), derived)
	if len(bad) != 1 || !strings.HasPrefix(bad[0], file+" ") {
		t.Fatalf("narrowing %s escaped the imported-embed guard: %q", file, bad)
	}
}

func supplyChainIsData(f string) bool { return !isCode(f) && path.Ext(f) != ".go" }

// Every directory input that holds data has a sample the classifier guard probes.
func TestSupplyChainDataDirectoriesHaveASample(t *testing.T) {
	_, repo, _, derived := supplyChainDerived(t)
	for p := range derived.inputs {
		if !repo.isDir(p) || supplyChainGoPackages[p] {
			continue
		}
		data := false
		for _, f := range supplyChainFilesOf(repo, p) {
			data = data || supplyChainIsData(f)
		}
		sample := supplyChainConsumedData[p]
		if _, tracked := repo.files[sample]; data && (!tracked || !strings.HasPrefix(sample, p+"/") || !supplyChainIsData(sample)) {
			t.Errorf("supplyChainConsumedData[%q] = %q: name a tracked data file the job reads under it", p, sample)
		}
	}
	for p := range supplyChainConsumedData {
		if _, ok := derived.inputs[p]; !ok {
			t.Errorf("supplyChainConsumedData names %s, which is not an input", p)
		}
	}
}

// A go list that cannot load the packages must fail the derivation, not return no embeds.
func TestSupplyChainImportedEmbedsFailWhenGoListFails(t *testing.T) {
	root, repo, _, _ := supplyChainDerived(t)
	if got, err := supplyChainImportedEmbeds(root, repo, []string{"no/such/package"}, nil); err == nil {
		t.Fatalf("go list of a missing package was accepted: %v", got)
	}
}

// The run scan treats a variable handed to expect_plan or expect_selected as data, which holds only
// while those helpers do nothing but hand their arguments to the classifier.
func TestSupplyChainDataHelpersMustNotRunArguments(t *testing.T) {
	_, repo, _, _ := supplyChainDerived(t)
	const file = "scripts/ci/classify-changed-paths_test.sh"
	if bad := supplyChainDataHelperErrors(repo); len(bad) != 0 {
		t.Fatalf("the unmodified tree must pass: %v", bad)
	}
	files := map[string]string{}
	for k, v := range repo.files {
		files[k] = v
	}
	files[file] = strings.Replace(files[file], "\tpath=$3\n", "\tpath=$3\n\t\"$3\"\n", 1)
	for name, mutated := range map[string]supplyChainRepo{
		"expect_selected runs its path": newSupplyChainRepo(files),
		"another script redefines it":   supplyChainWithAppended(repo, map[string]string{"scripts/ci/check-chart.sh": "\nexpect_plan() { \"$@\"; }\n"}),
		"function keyword, no parens":   supplyChainWithAppended(repo, map[string]string{"scripts/ci/check-chart.sh": "\nfunction expect_plan { \"$@\"; }\n"}),
	} {
		if len(supplyChainDataHelperErrors(mutated)) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Every checker call on a line is checked, not only the first.
func TestSupplyChainParityGuardChecksEveryCallOnALine(t *testing.T) {
	if _, bad := supplyChainParityCallErrors([]string{`"$checker" "$work/a.yaml"; "$checker" "" || :`}); len(bad) != 1 {
		t.Errorf("an empty second call on the line was accepted: %v", bad)
	}
}

// A -run filter belongs to its own go test command; a second command on the line runs every test.
func TestSupplyChainRunFilterStaysWithItsCommand(t *testing.T) {
	if runs, err := supplyChainGoRuns(map[string]string{"s": "go test ./internal/app -run '^TestA$' && go test ./internal/app"}); err == nil {
		t.Errorf("two go test commands on one filtered line were accepted: %v", runs)
	}
}

// A directory pattern skips . and _ files unless it carries all:, as go:embed does.
func TestSupplyChainEmbedDirectoryHonoursAll(t *testing.T) {
	r := newSupplyChainRepo(map[string]string{"p/x.go": "", "p/data/visible.txt": "", "p/data/.hidden.txt": "", "p/data/sub/_skip.txt": ""})
	for pattern, want := range map[string]int{"data": 1, "all:data": 3, "data/.hidden.txt": 1, "data/*": 2} {
		if got := r.goEmbedFiles("p", pattern); len(got) != want {
			t.Errorf("//go:embed %s: got %v, want %d files", pattern, got, want)
		}
	}
}

// A file both read by a fixture and embedded by a compiled-only package keeps both roles.
func TestSupplyChainImportedEmbedKeepsRoutingWhenAlsoAnInput(t *testing.T) {
	d := supplyChainDerivation{inputs: map[string]string{"internal/buildcompat/development.json": "read by a fixture"}}
	supplyChainSplitEmbeds(map[string]string{"internal/buildcompat/development.json": "internal/buildcompat", "scripts/ci/x.json": "scripts/ci"}, []string{"scripts/ci"}, &d)
	if d.importedEmbeds["internal/buildcompat/development.json"] != "internal/buildcompat" || d.inputs["internal/buildcompat/development.json"] != "read by a fixture" {
		t.Errorf("imported embed lost a role: inputs %v imported %v", d.inputs, d.importedEmbeds)
	}
	if d.inputs["scripts/ci/x.json"] == "" || d.importedEmbeds["scripts/ci/x.json"] != "" {
		t.Errorf("a tested package's embed is not an input only: inputs %v imported %v", d.inputs, d.importedEmbeds)
	}
}

// Mutations from #1761 and #1763, the later CodeRabbit rounds.

// A read that names nothing tracked is unresolved even when another call reads a tracked file whose
// path ends in the same name; a component of a Join that resolved as a whole is not.
func TestSupplyChainGoUnresolvedReadIsNotClearedByAnotherCall(t *testing.T) {
	repo := newSupplyChainRepo(map[string]string{
		"p/a_test.go": `package p
import ("os"; "path/filepath"; "testing")
const file = "y.json"
func TestDirect(t *testing.T) { os.ReadFile("gone.json"); os.ReadFile("testdata/gone.json") }
func TestJoined(t *testing.T) { os.ReadFile("lost.json"); os.ReadFile(filepath.Join(root, "data", name)); os.ReadFile(filepath.Join(root, "data", "lost.json")) }
func TestHelper(t *testing.T) { read(t, "away.json"); read(t, "testdata/away.json") }
func TestWhole(t *testing.T) { os.ReadFile(filepath.Join(root, "data", "x.json")); os.ReadFile(filepath.Join(root, "data/sub", file)) }
func read(t *testing.T, p string) { os.ReadFile(p) }
`,
		"p/testdata/gone.json": "", "p/testdata/away.json": "", "data/lost.json": "", "data/x.json": "", "data/sub/y.json": "",
	})
	res, err := repo.goExecs("p", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`p/a_test.go:TestDirect "gone.json"`, `p/a_test.go:TestHelper "away.json"`, `p/a_test.go:TestJoined "lost.json"`}
	if got := slices.Sorted(maps.Keys(res.unresolved)); !slices.Equal(got, want) {
		t.Errorf("unresolved = %q, want %q", got, want)
	}
}

// A tracked file without an extension beside the test is read like any other; an untracked bare
// word stays a word.
func TestSupplyChainGoExtensionlessRead(t *testing.T) {
	repo := newSupplyChainRepo(map[string]string{
		"p/a_test.go": "package p\nimport (\"os\"; \"testing\")\nfunc TestBare(t *testing.T) { os.ReadFile(\"NOTICE\"); os.ReadFile(\"nothing\"); _ = \"HELD\" }\n",
		"p/NOTICE":    "", "p/HELD": "", "NOTICE": "",
	})
	res, err := repo.goExecs("p", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.data["p/NOTICE"] == "" || len(res.data) != 1 || len(res.unresolved) != 0 {
		t.Errorf("want only p/NOTICE: data %v unresolved %v", res.data, res.unresolved)
	}
}

// Shell punctuation glued to a package or a filter is not part of it.
func TestSupplyChainGoTestWordsEndAtShellPunctuation(t *testing.T) {
	for _, run := range []string{"go test ./internal/app;", "(go test ./internal/app)", "go test ./internal/app&& echo y", `go test "./internal/app"`, "go test ./internal/app -run ^TestA$;", "(go test ./internal/app -run ^TestA$)"} {
		runs, err := supplyChainGoRuns(map[string]string{"s": run})
		if err != nil {
			t.Fatal(err)
		}
		filter, ok := runs["internal/app"]
		if !ok || len(runs) != 1 || (filter != nil) != strings.Contains(run, "-run") || (filter != nil && !filter.MatchString("TestA")) {
			t.Errorf("%q: got %v", run, runs)
		}
	}
}

// A conditional reassignment leaves two directories the variable may hold; both are inputs, also
// through a variable derived from it.
func TestSupplyChainConditionalReassignmentKeepsBothDirectories(t *testing.T) {
	for name, tc := range map[string]struct {
		script string
		want   []string
	}{
		"direct":  {"root=$(dirname \"$0\")/../one\nif x; then\n\troot=$(dirname \"$0\")/../two\nfi\nfind \"$root/assets\" -type f\n", []string{"one/assets", "two/assets"}},
		"derived": {"root=$(dirname \"$0\")/../one\nif x; then\n\troot=$(dirname \"$0\")/../two\nfi\nlib=$root/assets\nfind \"$lib/sub\" -type f\n", []string{"one/assets/sub", "two/assets/sub"}},
		"cleared": {"root=$(dirname \"$0\")/../one\nif x; then\n\troot=/elsewhere\nfi\nlib=$root/assets\nfind \"$lib/sub\" -type f\n", []string{"one/assets/sub"}},
	} {
		repo := newSupplyChainRepo(map[string]string{"tools/run.sh": tc.script, "one/assets/sub/a.json": "", "two/assets/sub/b.json": ""})
		inputs, err := supplyChainInputs(repo, map[string]string{"s": "./tools/run.sh"})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range tc.want {
			if inputs[want] == "" {
				t.Errorf("%s: %s is not an input: %v", name, want, inputs)
			}
		}
	}
}

// The segment scan must not copy the rest of the line at every byte.
func TestSupplyChainSegmentsDoNotCopyPerByte(t *testing.T) {
	line := strings.Repeat("x", 4096)
	if n := testing.AllocsPerRun(1, func() { supplyChainSegments(line) }); n > 16 {
		t.Errorf("%v allocations for one %d-byte command", n, len(line))
	}
}
