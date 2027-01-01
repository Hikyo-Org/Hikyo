package main

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCompletePlanMatchesIndividualModes(t *testing.T) {
	packages, err := listPackages("../../..")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planAll(packages, packages, 12, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range []struct {
		kind string
		plan [][]string
	}{{"race", plan.RacePlan}, {"fuzz", plan.FuzzPlan}, {"isolation", plan.IsolationPlan}} {
		for index, want := range family.plan {
			var output bytes.Buffer
			opts := options{shard: index, shardCount: len(family.plan)}
			switch family.kind {
			case "race":
				err = writeRaceShard(&output, packages, opts)
			case "fuzz":
				err = writeFuzzShard(&output, packages, opts)
			case "isolation":
				err = writeIsolationShard(&output, packages, opts, false)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(want, "\n") + "\n"; got != output.String() {
				t.Fatalf("%s shard %d changed assignments, order or filters", family.kind, index)
			}
		}
	}
	for index, got := range plan.RaceShards {
		if got != index {
			t.Fatal("race indices must cover every emitted shard in order")
		}
	}
	if !reflect.DeepEqual(plan.Shards, []int{0, 1, 2}) {
		t.Fatal("fuzz and isolation indices must cover every emitted shard")
	}
}

// The real command must inventory once; a missing family or bad target must
// not leave a partial object that downstream matrices can mistake for a plan.
func TestAllCommandInventoryAndRefusals(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"extra", "internal/isolation"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"extra/extra_test.go":                  "package extra\nimport \"testing\"\nfunc FuzzExtra(f *testing.F) {}\n",
		"internal/isolation/isolation_test.go": "package isolation\nimport \"testing\"\nfunc TestOne(t *testing.T) {}\n",
	}
	for path, contents := range files {
		if err := os.WriteFile(filepath.Join(root, path), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	inventory := filepath.Join(root, "inventory.json")
	var data bytes.Buffer
	for _, dir := range []string{"extra", "internal/isolation"} {
		pkg := packageInfo{ImportPath: "example.com/" + dir, Dir: filepath.Join(root, dir), TestGoFiles: []string{filepath.Base(dir) + "_test.go"}}
		pkg.Module = &struct{ Dir string }{Dir: root}
		if err := json.MarshalEncode(jsontext.NewEncoder(&data, stableJSON), pkg); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(inventory, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(root, "calls")
	stub := filepath.Join(root, "go")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nset -eu\ntest \"$*\" = 'list -json ./...'\nprintf 'list\\n' >>\"$PLANNER_CALLS\"\ncat \"$PLANNER_INVENTORY\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GO_BIN", stub)
	t.Setenv("PLANNER_CALLS", calls)
	t.Setenv("PLANNER_INVENTORY", inventory)
	args := []string{"all", "--root", root, "--race-shards", "1", "--shards", "1"}
	var output bytes.Buffer
	if err := run(args, &output); err != nil {
		t.Fatal(err)
	}
	var plan completePlan
	if err := json.Unmarshal(output.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plan.FuzzPlan, [][]string{{"example.com/extra\tFuzzExtra"}}) || !reflect.DeepEqual(plan.IsolationPlan, [][]string{{"TestOne"}}) {
		t.Fatal("command lost discovered targets")
	}
	seen, err := os.ReadFile(calls)
	if err != nil || string(seen) != "list\n" {
		t.Fatalf("complete command must inventory exactly once: %q, %v", seen, err)
	}
	for name, bad := range map[string][]string{
		"missing counts": {"all"}, "negative": {"all", "--race-shards", "-1", "--shards", "1"},
		"unbounded":      {"all", "--race-shards", "257", "--shards", "1"},
		"extra argument": append(append([]string(nil), args...), "extra"),
		"empty shard":    {"all", "--root", root, "--race-shards", "2", "--shards", "1"},
	} {
		t.Run(name, func(t *testing.T) {
			var partial bytes.Buffer
			if err := run(bad, &partial); err == nil || partial.Len() != 0 {
				t.Fatalf("invalid complete plan must fail without output: %v, %q", err, partial.String())
			}
		})
	}
	if err := os.WriteFile(filepath.Join(root, "internal/isolation/isolation_test.go"), []byte("package isolation\nfunc TestBroken(\n"), 0600); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := run(args, &output); err == nil || output.Len() != 0 {
		t.Fatal("target discovery errors must not publish partial output")
	}
}

func TestAllCapabilityDoesNotInventory(t *testing.T) {
	t.Setenv("GO_BIN", filepath.Join(t.TempDir(), "must-not-execute"))
	var output bytes.Buffer
	if err := run([]string{"--supports-all-v1"}, &output); err != nil || output.String() != "analysis-shards-all-v1\n" {
		t.Fatalf("capability probe: %v, %q", err, output.String())
	}
}

// TestRacePlanBalancesRepository plans this repository's race shards at the
// ci.yml count and logs each predicted duration; run with -v after
// regenerating the weights.
func TestRacePlanBalancesRepository(t *testing.T) {
	packages, err := listPackages("../../..")
	if err != nil {
		t.Fatal(err)
	}
	shards, err := planRace(packages, raceShardCount(t))
	if err != nil {
		t.Fatal(err)
	}
	relative := map[string]string{}
	for _, pkg := range packages {
		relative[pkg.ImportPath] = pkg.relativePath
	}
	limit := raceShardJobSeconds(t)
	if timeout := raceGoTestTimeoutSeconds(t); raceInvocationBudgetSeconds > timeout/2 {
		t.Fatalf("race invocation budget %.0fs exceeds half of the %.0fs go test -timeout in test-race-packages.sh", raceInvocationBudgetSeconds, timeout)
	}
	total, longest := 0.0, 0.0
	for index, shard := range shards {
		wall := raceShardWallSeconds(shard, relative)
		t.Logf("shard %d: predicted %.0fs (sequential %.0fs, pool %.0fs, longest pool entry %.0fs), scheduled wall %.0fs",
			index, shard.cost(), shard.sequential, shard.pool, shard.longest, wall)
		total += shard.cost()
		longest = max(longest, shard.cost())
		if planned := wall*raceVarianceFactor + raceJobOverheadSeconds; planned > limit {
			t.Errorf("shard %d schedules %.0fs, %.0fs with variance and job overhead, over the %.0fs race_shard job timeout", index, wall, planned, limit)
		}
		// The budget fallback is silent; fail here so a recalibration that
		// saturates it splits the package or adds race shards instead.
		for path, seconds := range shard.seconds {
			if seconds+raceProcessSetupSeconds > raceInvocationBudgetSeconds {
				t.Errorf("shard %d plans %.0fs for %s, over the %.0fs invocation budget", index, seconds+raceProcessSetupSeconds, path, raceInvocationBudgetSeconds)
			}
		}
	}
	if mean := total / float64(len(shards)); longest > mean*1.1 {
		t.Fatalf("longest shard predicts %.0fs, over 110%% of the %.0fs mean", longest, mean)
	}
}

// raceVarianceFactor covers hosted run-to-run spread: one unchanged
// internal/app target list took 779 s to over 1200 s, single invocations ran
// 0.44 to 1.76 times their weights, and merge group 45168962693's race shard 6
// ran about 1.2 times its scheduled wall until the job timeout cancelled it.
const raceVarianceFactor = 1.5

// raceShardWallSeconds schedules a shard the way test-race-packages.sh runs it:
// unfiltered packages and the concurrent split suites through xargs -P 2 in
// shard order, each on the first free lane, then the filtered app and service
// suites one at a time. Every invocation pays raceProcessSetupSeconds.
func raceShardWallSeconds(shard raceShard, relative map[string]string) float64 {
	var lanes [2]float64
	serial := 0.0
	for _, line := range raceShardLines(shard) {
		path, _, _ := strings.Cut(line, "\t")
		seconds := shard.seconds[path] + raceProcessSetupSeconds
		if raceSequentialSuites[relative[path]] {
			serial += seconds
			continue
		}
		free := 0
		if lanes[1] < lanes[0] {
			free = 1
		}
		lanes[free] += seconds
	}
	return max(lanes[0], lanes[1]) + serial
}

// raceShardCount reads the race_count the analysis_shards step passes to the
// planner in ci.yml.
func raceShardCount(t *testing.T) int {
	t.Helper()
	count, err := workflowRaceShardCount("../../..")
	if err != nil {
		t.Fatal(err)
	}
	return count
}

// raceJobOverheadSeconds allows for race_shard steps outside test-race-packages.sh
// (checkout, toolchain, cache restore, PostgreSQL, artifact upload): 61 to 104 s
// per job in ci-dev run 44901528773.
const raceJobOverheadSeconds = 120.0

// raceShardJobSeconds reads the race_shard job's timeout-minutes from ci.yml.
func raceShardJobSeconds(t *testing.T) float64 {
	t.Helper()
	workflow, err := os.ReadFile("../../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^  race_shard:\n(?:    .*\n|\n)*?    timeout-minutes: (\d+)\n`).FindSubmatch(workflow)
	if match == nil {
		t.Fatal("ci.yml race_shard job has no timeout-minutes")
	}
	minutes, err := strconv.Atoi(string(match[1]))
	if err != nil {
		t.Fatal(err)
	}
	return float64(minutes) * 60
}

// raceGoTestTimeoutSeconds reads the race go test -timeout from
// test-race-packages.sh, which every planned invocation must finish within.
func raceGoTestTimeoutSeconds(t *testing.T) float64 {
	t.Helper()
	script, err := os.ReadFile("../../../scripts/ci/test-race-packages.sh")
	if err != nil {
		t.Fatal(err)
	}
	matches := regexp.MustCompile(`go test -json -race [^\n]*-timeout=(\S+)`).FindAllSubmatch(script, -1)
	if len(matches) != 1 {
		t.Fatal("test-race-packages.sh must run exactly one go test -race with -timeout")
	}
	timeout, err := time.ParseDuration(string(matches[0][1]))
	if err != nil {
		t.Fatal(err)
	}
	return timeout.Seconds()
}

// Split targets share startup, while an additional process consumes overhead.
func TestRacePlanChargesSetupOncePerPackage(t *testing.T) {
	pkg := &packageInfo{ImportPath: "example/internal/app", relativePath: "internal/app"}
	shard := raceShard{seconds: map[string]float64{}}
	first := raceUnit{pkg: pkg, seconds: 100}
	shard = shard.with(first)
	shard.seconds[pkg.ImportPath] = first.seconds
	shard = shard.with(raceUnit{pkg: pkg, seconds: 50})
	if want := 150 + raceProcessSetupSeconds; shard.cost() != want {
		t.Fatalf("split suite cost = %v, want %v", shard.cost(), want)
	}
	peer := &packageInfo{ImportPath: "example/internal/service", relativePath: "internal/service"}
	shard = shard.with(raceUnit{pkg: peer, seconds: 10})
	if want := 160 + 2*raceProcessSetupSeconds; shard.cost() != want {
		t.Fatalf("additional package cost = %v, want %v", shard.cost(), want)
	}
}

func TestRacePlanChargesSetupInPool(t *testing.T) {
	pkg := &packageInfo{ImportPath: "example/pool", relativePath: "pool"}
	shard := raceShard{seconds: map[string]float64{}}
	shard = shard.with(raceUnit{pkg: pkg, seconds: 100})
	shard.seconds[pkg.ImportPath] = 100
	shard = shard.with(raceUnit{pkg: pkg, seconds: 50})
	if want := 150 + raceProcessSetupSeconds; shard.cost() != want || shard.pool != want {
		t.Fatalf("pooled split suite = %+v, want cost/pool %v", shard, want)
	}
	peer := &packageInfo{ImportPath: "example/peer", relativePath: "peer"}
	shard = shard.with(raceUnit{pkg: peer, seconds: 100})
	if want := 250 + 2*raceProcessSetupSeconds; shard.pool != want {
		t.Fatalf("pooled work = %v, want %v", shard.pool, want)
	}
}

// A split target leaves the cheapest shard when it would push that shard's
// invocation past the budget, and falls back to cost when no shard fits.
func TestRacePlanKeepsInvocationsWithinBudget(t *testing.T) {
	app := &packageInfo{ImportPath: "example/internal/app", relativePath: "internal/app"}
	peer := &packageInfo{ImportPath: "example/peer", relativePath: "peer"}
	// Place units the way planRace does: totals first, then the package seconds.
	place := func(pkg *packageInfo, seconds float64) raceShard {
		shard := raceShard{seconds: map[string]float64{}}.with(raceUnit{pkg: pkg, seconds: seconds})
		shard.seconds[pkg.ImportPath] += seconds
		return shard
	}
	shards := []raceShard{place(app, raceInvocationBudgetSeconds-50), place(peer, 2000)}
	if got := bestRaceShard(shards, raceUnit{pkg: app, seconds: 100}); got != 1 {
		t.Fatalf("over-budget target went to shard %d, want 1", got)
	}
	if got := bestRaceShard(shards, raceUnit{pkg: app, seconds: 10}); got != 0 {
		t.Fatalf("in-budget target went to shard %d, want 0", got)
	}
	// Setup counts: 550 + 40 fits without it, but 550 + 40 + 20 does not.
	if got := bestRaceShard(shards, raceUnit{pkg: app, seconds: 40}); got != 1 {
		t.Fatalf("target over budget only with setup went to shard %d, want 1", got)
	}
	// 550 + 30 + 20 lands exactly on the budget, which still fits.
	if got := bestRaceShard(shards, raceUnit{pkg: app, seconds: 30}); got != 0 {
		t.Fatalf("target exactly at the budget went to shard %d, want 0", got)
	}
	if got := bestRaceShard(shards, raceUnit{pkg: peer, seconds: raceInvocationBudgetSeconds}); got != 0 {
		t.Fatalf("oversized unit went to shard %d, want the cheapest shard 0", got)
	}
	// A fitting shard keeps the unit even when a later shard is cheaper.
	reversed := []raceShard{place(peer, 2000), place(app, raceInvocationBudgetSeconds-50)}
	if got := bestRaceShard(reversed, raceUnit{pkg: app, seconds: 100}); got != 0 {
		t.Fatalf("cheaper over-budget shard took the target from fitting shard 0: got %d", got)
	}
}

// Two xargs lanes take entries in shard order, each on the first free lane,
// and the filtered app suite runs after them; cost() would allow only 695 s
// for this pool, but the scheduled lanes end at 780 s.
func TestRaceShardWallSecondsFollowsTheScheduler(t *testing.T) {
	shard := raceShard{seconds: map[string]float64{}, targets: map[string][]string{}}
	relative := map[string]string{}
	for path, seconds := range map[string]float64{"a": 450, "b": 400, "c": 340, "d": 120, "internal/app": 300} {
		pkg := &packageInfo{ImportPath: "example/" + path, relativePath: path}
		relative[pkg.ImportPath] = path
		shard = shard.with(raceUnit{pkg: pkg, seconds: seconds})
		shard.seconds[pkg.ImportPath] += seconds
	}
	// Lanes: a 470, b 420, then c joins b (780) and d joins a (610).
	if got, want := raceShardWallSeconds(shard, relative), 780.0+320; got != want {
		t.Fatalf("scheduled wall = %v, want %v", got, want)
	}
}

// A split suite's weights scale to its CI total over every weighted entry, so
// targets absent from this tree (deleted, or not yet merged here) cannot
// inflate the ones that remain: half the weighted targets are absent below,
// and the present ones keep their own weights instead of doubling past the
// invocation budget.
func TestRacePlanDoesNotInflateTargetsBesideAbsentOnes(t *testing.T) {
	dir := t.TempDir()
	source := "package split\n\nimport \"testing\"\n\n"
	for _, name := range []string{"TestA", "TestB", "TestC", "TestD"} {
		source += "func " + name + "(t *testing.T) {}\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "split_test.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	const rel = "fixture/split"
	racePackageSeconds[rel] = 800
	raceTargetSeconds[rel] = map[string]float64{
		"TestA": 450, "TestB": 50, "TestC": 50, "TestD": 50,
		"TestE": 50, "TestF": 50, "TestG": 50, "TestH": 50,
	}
	t.Cleanup(func() {
		delete(racePackageSeconds, rel)
		delete(raceTargetSeconds, rel)
	})
	pkg := packageInfo{ImportPath: "example/" + rel, Dir: dir, TestGoFiles: []string{"split_test.go"}, relativePath: rel}
	shards, err := planRace([]packageInfo{pkg}, 4)
	if err != nil {
		t.Fatal(err)
	}
	total := 0.0
	for index, shard := range shards {
		seconds := shard.seconds[pkg.ImportPath]
		total += seconds
		if seconds+raceProcessSetupSeconds > raceInvocationBudgetSeconds {
			t.Errorf("shard %d plans %.0fs for the split suite, over the %.0fs invocation budget", index, seconds+raceProcessSetupSeconds, raceInvocationBudgetSeconds)
		}
	}
	if total != 600 {
		t.Errorf("the present targets plan %.0fs, want their own 600s", total)
	}
}

// Floating-point sums depend on their order, and map order is random: every
// plan of one tree must still carry the same seconds to the last bit, or two
// nearly equal shards swap places between runs.
func TestRacePlanIsTheSameOnEveryRun(t *testing.T) {
	dir := t.TempDir()
	const rel = "fixture/ordered"
	source := "package split\n\nimport \"testing\"\n\n"
	weights := map[string]float64{}
	for index := range 20 {
		name := fmt.Sprintf("Test%02d", index)
		source += "func " + name + "(t *testing.T) {}\n"
		weights[name] = 1.1 + float64(index)*0.37
	}
	if err := os.WriteFile(filepath.Join(dir, "split_test.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	racePackageSeconds[rel] = 100
	raceTargetSeconds[rel] = weights
	t.Cleanup(func() {
		delete(racePackageSeconds, rel)
		delete(raceTargetSeconds, rel)
	})
	pkg := packageInfo{ImportPath: "example/" + rel, Dir: dir, TestGoFiles: []string{"split_test.go"}, relativePath: rel}
	first, err := planRace([]packageInfo{pkg}, 4)
	if err != nil {
		t.Fatal(err)
	}
	for range 50 {
		again, err := planRace([]packageInfo{pkg}, 4)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(first, again) {
			t.Fatalf("two plans of one tree differ:\n%v\n%v", first, again)
		}
	}
}

// A recalibration can drop every target of a split suite (each measured at a
// second or less) while keeping the suite split. Its discovered targets then
// keep the one-second fallback instead of dividing the package total by zero.
func TestRacePlanKeepsTheFallbackWhenASplitSuiteHasNoWeights(t *testing.T) {
	dir := t.TempDir()
	source := "package split\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\nfunc TestB(t *testing.T) {}\n"
	if err := os.WriteFile(filepath.Join(dir, "split_test.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	const rel = "fixture/emptysplit"
	racePackageSeconds[rel] = 800
	raceTargetSeconds[rel] = map[string]float64{}
	t.Cleanup(func() {
		delete(racePackageSeconds, rel)
		delete(raceTargetSeconds, rel)
	})
	pkg := packageInfo{ImportPath: "example/" + rel, Dir: dir, TestGoFiles: []string{"split_test.go"}, relativePath: rel}
	shards, err := planRace([]packageInfo{pkg}, 2)
	if err != nil {
		t.Fatal(err)
	}
	total := 0.0
	for _, shard := range shards {
		total += shard.seconds[pkg.ImportPath]
	}
	if total != 2 {
		t.Errorf("two unweighted targets plan %vs, want the 1 s fallback each", total)
	}
}

// The budget holds for the shard count ci.yml's analysis_shards step plans.
func TestIsolationPlanStaysWithinBudget(t *testing.T) {
	workflow, err := os.ReadFile("../../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	counts := regexp.MustCompile(`(?m)^\s+shard_count=([0-9]+)$`).FindAllSubmatch(workflow, -1)
	if len(counts) != 1 {
		t.Fatalf("ci.yml has %d shard_count assignments, want 1", len(counts))
	}
	shardCount, err := strconv.Atoi(string(counts[0][1]))
	if err != nil {
		t.Fatal(err)
	}
	packages, err := listPackages("../../..")
	if err != nil {
		t.Fatal(err)
	}
	tests, err := discoverIsolationTargets(packages, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("isolation weights from %s", isolationWeightsSource)
	for index, names := range planIsolation(tests, shardCount) {
		seconds := 0.0
		for _, name := range names {
			seconds += raceSeconds(isolationTestSeconds, name)
		}
		t.Logf("isolation shard %d: %d tests, modelled %.0fs", index, len(names), seconds)
		if seconds > isolationShardBudgetSeconds {
			t.Errorf("isolation shard %d models %.0fs, over the %.0fs budget; regenerate isolationTestSeconds from the isolation shard logs of a green run: go run ./scripts/ci/analysis-shards-go isolation-weights --root . --logs DIR --source TEXT (steps in the body of PR #2009 and the comment above isolationWeightsSource)", index, seconds, isolationShardBudgetSeconds)
		}
	}
}

func TestIsolationWeightsRegenerateFromLogs(t *testing.T) {
	root := t.TempDir()
	planner := filepath.Join(root, "scripts/ci/analysis-shards-go")
	for _, dir := range []string{planner, filepath.Join(root, "internal/isolation")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"go.mod":                                "module example.com/weights\n\ngo 1.22\n",
		"internal/isolation/isolation_test.go":  "package isolation\nimport \"testing\"\nfunc TestSlow(t *testing.T) {}\nfunc TestFast(t *testing.T) {}\nfunc TestParallel(t *testing.T) {}\nfunc TestSlashed(t *testing.T) {}\nfunc TestWide(t *testing.T) {}\nfunc TestShared(t *testing.T) {}\n",
		"scripts/ci/analysis-shards-go/main.go": "package main\n\nconst isolationWeightsSource = \"\"\n\nvar isolationTestSeconds = map[string]float64{}\n",
	}
	for path, text := range files {
		if err := os.WriteFile(filepath.Join(root, path), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	logs := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(logs, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"--root", root, "--logs", logs, "--source", "two runs"}
	write("a.log", "2026-12-19T07:08:30.05Z --- PASS: TestSlow (4.00s)\n2026-12-19T07:08:30.05Z     --- PASS: TestSlow/sqlite (9.00s)\n")
	err := runIsolationWeights(args, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "TestFast") || strings.Contains(err.Error(), "TestSlow,") {
		t.Fatalf("partial logs must be refused naming TestFast, got %v", err)
	}
	write("b.log", "2026-12-19T08:08:30.05Z --- PASS: TestSlow (6.00s)\n2026-12-19T08:08:30.05Z --- PASS: TestFast (0.50s)\n")
	// Paused subtests run after the parent's body, together: the parent's 1 s
	// excludes them, so the longest is added; a sequential one is not. The
	// same holds one level down: a's 25 s excludes its paused x (5 s), so a
	// is 30 s and the parent 31 s.
	// A test no longer discovered (TestGone) is not written. A slash in a
	// subtest's own name (TestSlashed/a/b) still belongs to TestSlashed: 7 s.
	// Five paused 2 s subtests over four slots take two waves, 4 s (TestWide).
	// A paused top-level test shares the four slots with the shard's others: its
	// 1 s, a's 4 s and b's 7 s of slot time cost the shard 3 s (TestShared).
	write("c.log", `=== RUN   TestParallel
=== RUN   TestParallel/a
=== PAUSE TestParallel/a
=== RUN   TestParallel/b
=== PAUSE TestParallel/b
=== RUN   TestParallel/seq
=== CONT  TestParallel/a
=== RUN   TestParallel/a/x
=== PAUSE TestParallel/a/x
=== CONT  TestParallel/b
=== CONT  TestParallel/a/x
--- PASS: TestParallel (1.00s)
    --- PASS: TestParallel/seq (0.50s)
    --- PASS: TestParallel/b (20.00s)
        --- PASS: TestParallel/a/x (5.00s)
    --- PASS: TestParallel/a (25.00s)
--- PASS: TestGone (9.00s)
=== RUN   TestSlashed
=== RUN   TestSlashed/a/b
=== PAUSE TestSlashed/a/b
=== CONT  TestSlashed/a/b
--- PASS: TestSlashed (1.00s)
    --- PASS: TestSlashed/a/b (6.00s)
=== RUN   TestWide
--- PASS: TestWide (0.00s)
    --- PASS: TestWide/1 (2.00s)
    --- PASS: TestWide/2 (2.00s)
    --- PASS: TestWide/3 (2.00s)
    --- PASS: TestWide/4 (2.00s)
    --- PASS: TestWide/5 (2.00s)
=== PAUSE TestWide/1
=== PAUSE TestWide/2
=== PAUSE TestWide/3
=== PAUSE TestWide/4
=== PAUSE TestWide/5
=== RUN   TestShared
=== PAUSE TestShared
=== CONT  TestShared
=== RUN   TestShared/a
=== PAUSE TestShared/a
=== RUN   TestShared/b
=== PAUSE TestShared/b
--- PASS: TestShared (1.00s)
    --- PASS: TestShared/a (4.00s)
    --- PASS: TestShared/b (7.00s)
`)
	if err := runIsolationWeights(args, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(planner, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	// gofmt aligns the table, so compare with runs of spaces collapsed.
	flat := strings.Join(strings.Fields(string(got)), " ")
	if !strings.Contains(flat, `"TestSlow": 5.0,`) || !strings.Contains(flat, `"TestFast": 0.5,`) || !strings.Contains(flat, `"TestParallel": 31.0,`) || !strings.Contains(flat, `"TestSlashed": 7.0,`) || !strings.Contains(flat, `"TestWide": 4.0,`) || !strings.Contains(flat, `"TestShared": 3.0,`) || strings.Contains(flat, "TestGone") || strings.Contains(flat, "TestSlow/") || !strings.Contains(flat, `"two runs"`) {
		t.Fatalf("unexpected weights:\n%s", got)
	}
}

func TestFuzzShardsFillEveryShardTheyCan(t *testing.T) {
	targets := []fuzzTarget{{relativeDir: "a", name: "FuzzA1"}, {relativeDir: "a", name: "FuzzA2"}, {relativeDir: "b", name: "FuzzB"}, {relativeDir: "c", name: "FuzzC"}}
	for _, count := range []int{1, 2, 3} {
		shard := fuzzShards(targets, count)
		used := map[int]bool{}
		for _, dir := range []string{"a", "b", "c"} {
			if shard[dir] < 0 || shard[dir] >= count {
				t.Fatalf("%d shards: %s on shard %d", count, dir, shard[dir])
			}
			used[shard[dir]] = true
		}
		if len(used) != count {
			t.Fatalf("%d shards: only %d hold a package: %v", count, len(used), shard)
		}
	}
	// A count hashing already fills keeps the hash plan.
	for _, dir := range []string{"a", "b", "c"} {
		if got, want := fuzzShards(targets, 1)[dir], shardFor("fuzz", dir, 1); got != want {
			t.Fatalf("one shard moved %s to %d, want %d", dir, got, want)
		}
	}
	// More shards than packages cannot be filled; planAll refuses the empty one.
	if shard := fuzzShards(targets, 4); len(shard) != 3 {
		t.Fatalf("four shards: %v", shard)
	}
}

func TestFuzzShardsKeepTheSixShardHashPlan(t *testing.T) {
	packages, err := listPackages("../../..")
	if err != nil {
		t.Fatal(err)
	}
	targets, err := discoverFuzzTargets(packages)
	if err != nil {
		t.Fatal(err)
	}
	for dir, shard := range fuzzShards(targets, 6) {
		if want := shardFor("fuzz", dir, 6); shard != want {
			t.Fatalf("six shards moved %s to %d, want the hash plan's %d", dir, shard, want)
		}
	}
	for _, count := range []int{7, 8} {
		used := map[int]bool{}
		shards := fuzzShards(targets, count)
		for _, shard := range shards {
			used[shard] = true
		}
		if len(used) != count {
			t.Fatalf("%d shards: %d hold fuzz packages", count, len(used))
		}
		for dir, preferred := range preferredShards["fuzz"] {
			if shard, ok := shards[dir]; ok && shard != preferred%count {
				t.Fatalf("%d shards moved pinned %s to %d, want %d", count, dir, shard, preferred%count)
			}
		}
	}
}

func TestPlanCoverageRefusesMissingAndDuplicateTargets(t *testing.T) {
	packages, err := listPackages("../../..")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planAll(packages, packages, 19, 7)
	if err != nil {
		t.Fatal(err)
	}
	fuzz, err := discoverFuzzTargets(packages)
	if err != nil {
		t.Fatal(err)
	}
	isolation, err := discoverIsolationTargets(packages, false)
	if err != nil {
		t.Fatal(err)
	}
	clone := func() completePlan {
		copied := plan
		for _, family := range []*[][]string{&copied.RacePlan, &copied.FuzzPlan, &copied.IsolationPlan} {
			shards := make([][]string, len(*family))
			for index, shard := range *family {
				shards[index] = slices.Clone(shard)
			}
			*family = shards
		}
		return copied
	}
	for name, mutate := range map[string]func(*completePlan){
		"isolation test dropped": func(p *completePlan) { p.IsolationPlan[0] = p.IsolationPlan[0][1:] },
		"isolation test twice":   func(p *completePlan) { p.IsolationPlan[1] = append(p.IsolationPlan[1], p.IsolationPlan[0][0]) },
		"race line twice":        func(p *completePlan) { p.RacePlan[1] = append(p.RacePlan[1], p.RacePlan[0][0]) },
		"race line dropped":      func(p *completePlan) { p.RacePlan[0] = p.RacePlan[0][1:] },
		"fuzz target dropped":    func(p *completePlan) { p.FuzzPlan[0] = p.FuzzPlan[0][1:] },
		"unknown isolation test": func(p *completePlan) { p.IsolationPlan[0] = append(p.IsolationPlan[0], "TestNoSuchTest") },
		"malformed split filter": func(p *completePlan) { p.RacePlan[0] = append(p.RacePlan[0], "example.com/x\tTestA") },
	} {
		t.Run(name, func(t *testing.T) {
			mutated := clone()
			mutate(&mutated)
			if err := checkPlanCoverage(packages, fuzz, isolation, mutated); err == nil {
				t.Fatal("coverage check accepted the mutated plan")
			}
		})
	}
	if err := checkPlanCoverage(packages, fuzz, isolation, clone()); err != nil {
		t.Fatalf("the real plan was refused: %v", err)
	}
}

// Cut 8 of docs/adr/ci-coverage-cuts.md: a narrowed merge group races only the
// named packages, but every one of their targets, in as few shards as the budget
// allows, and leaves the other families alone.
func TestRacePackagesPlanEveryTargetOfOnlyThosePackages(t *testing.T) {
	const module = "github.com/Hikyo-Org/hikyo/"
	// One real inventory, replayed for every plan below.
	listing, err := exec.CommandContext(t.Context(), "go", "list", "-json", "../../../...").Output()
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "go")
	if err := os.WriteFile(stub+".json", listing, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stub, []byte("#!/bin/sh\ncat \"$0.json\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GO_BIN", stub)
	plan := func(args ...string) (completePlan, error) {
		var output bytes.Buffer
		var result completePlan
		if err := run(append([]string{"all", "--root", "../../..", "--race-shards", "19", "--shards", "7"}, args...), &output); err != nil {
			return result, err
		}
		return result, json.Unmarshal(output.Bytes(), &result)
	}
	full, err := plan()
	if err != nil {
		t.Fatal(err)
	}
	targets := func(p completePlan, only []string) []string {
		var all []string
		for _, shard := range p.RacePlan {
			for _, line := range shard {
				pkg, filter, split := strings.Cut(line, "\t")
				if only != nil && !slices.Contains(only, pkg) {
					continue
				}
				if !split {
					all = append(all, pkg)
					continue
				}
				for _, name := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(filter, "^("), ")$"), "|") {
					all = append(all, pkg+" "+name)
				}
			}
		}
		slices.Sort(all)
		return all
	}
	for name, tt := range map[string]struct {
		packages []string
		split    bool
	}{
		"small":       {[]string{module + "scripts/ci/pr-gate", module + "scripts/ci/queue-report"}, false},
		"split suite": {[]string{module + "scripts/ci", module + "scripts/ci/pr-gate"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			narrowed, err := plan("--race-packages", strings.Join(tt.packages, ","))
			if err != nil {
				t.Fatal(err)
			}
			if got, want := targets(narrowed, nil), targets(full, tt.packages); len(want) == 0 || !reflect.DeepEqual(got, want) {
				t.Fatalf("raced targets differ from the full plan's:\n got %v\nwant %v", got, want)
			}
			if len(narrowed.RaceShards) != len(narrowed.RacePlan) || (len(narrowed.RacePlan) > 1) != tt.split || len(narrowed.RacePlan) >= 19 {
				t.Fatalf("planned %d race shards with indices %v, want more than one: %v", len(narrowed.RacePlan), narrowed.RaceShards, tt.split)
			}
			packages, err := listPackages("../../..")
			if err != nil {
				t.Fatal(err)
			}
			if packages, err = selectPackages(packages, tt.packages); err != nil {
				t.Fatal(err)
			}
			if tt.split {
				fewer, err := planRace(packages, len(narrowed.RacePlan)-1)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.ContainsFunc(fewer, func(shard raceShard) bool { return shard.cost() > raceInvocationBudgetSeconds }) {
					t.Fatalf("planned %d race shards, but one fewer fits the budget", len(narrowed.RacePlan))
				}
				if count, err := raceShardsNeeded(packages, len(fewer)); err != nil || count > len(fewer) {
					t.Fatalf("planned %d race shards over the limit of %d: %v", count, len(fewer), err)
				}
			}
			if !reflect.DeepEqual(narrowed.FuzzPlan, full.FuzzPlan) || !reflect.DeepEqual(narrowed.IsolationPlan, full.IsolationPlan) {
				t.Fatal("narrowing race changed another family")
			}
		})
	}
	for name, packages := range map[string]string{
		"unknown":   module + "scripts/ci,example.com/none",
		"duplicate": module + "scripts/ci," + module + "scripts/ci",
		// A package the detector never runs would leave an empty shard.
		"race excluded": module + "internal/lint",
	} {
		if _, err := plan("--race-packages", packages); err == nil {
			t.Errorf("%s package list was accepted", name)
		}
	}
	racePackageSeconds["over/budget"] = 2 * raceInvocationBudgetSeconds
	defer delete(racePackageSeconds, "over/budget")
	if count, err := raceShardsNeeded([]packageInfo{{ImportPath: "x", relativePath: "over/budget"}}, 19); err != nil || count != 1 {
		t.Fatalf("a package no shard can fit needs one shard, got %d (%v)", count, err)
	}
}
