package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const fixtureModule = "github.com/Hikyo-Org/hikyo/"

// timingEvent writes one go test -json line the way test-race-packages.sh tees it.
func timingEvent(at time.Duration, action, pkg, test string, elapsed float64) string {
	stamp := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).Add(at).Format(time.RFC3339Nano)
	line := fmt.Sprintf(`{"Time":%q,"Action":%q,"Package":%q`, stamp, action, fixtureModule+pkg)
	if test != "" {
		line += fmt.Sprintf(`,"Test":%q`, test)
	}
	if action == "pass" || action == "fail" || action == "skip" {
		line += fmt.Sprintf(`,"Elapsed":%g`, elapsed)
	}
	return line + "}\n"
}

func writeTimings(t *testing.T, dir, name, stream string, exitCode int, wall bool) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(stream), 0o600); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(filepath.Base(dir), "race-timings-") {
		if _, err := os.Stat(filepath.Join(dir, "assigned.json")); errors.Is(err, fs.ErrNotExist) {
			assign(t, dir, `{"Package":"x","Filter":""}`)
		}
	}
	if wall {
		record := fmt.Sprintf(`{"Package":"x","Filter":"","WallSeconds":1,"ExitCode":%d}`, exitCode)
		if err := os.WriteFile(filepath.Join(dir, name+".wall.json"), []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// assign writes a shard's assigned invocation list, as test-race-packages.sh
// does before it runs anything.
func assign(t *testing.T, dir string, entries ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assigned.json"), []byte("["+strings.Join(entries, ",")+"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// weightedAppTargets returns n targets the compiled tables weigh, so fixtures
// do not depend on particular test names surviving a regeneration.
func weightedAppTargets(t *testing.T, n int) []string {
	t.Helper()
	names := slices.Sorted(maps.Keys(raceTargetSeconds["internal/app"]))
	if len(names) < n {
		t.Fatalf("internal/app weighs %d targets, want at least %d", len(names), n)
	}
	return names[:n]
}

// fillRaceShards gives every race shard ci.yml runs, except those listed, one
// small passing invocation, so a fixture is a complete run.
func fillRaceShards(t *testing.T, dir string, except ...int) {
	t.Helper()
	stream := timingEvent(0, "start", "internal/fixturefill", "", 0) +
		timingEvent(time.Second, "pass", "internal/fixturefill", "", 1)
	for index := range raceShardCount(t) {
		if !slices.Contains(except, index) {
			writeTimings(t, filepath.Join(dir, fmt.Sprintf("race-timings-%d", index)), "invocation.fill", stream, 0, true)
		}
	}
}

func checkTimings(dir string) (string, error) {
	var output bytes.Buffer
	err := run([]string{"check-race-timings", "--root", "../../..", "--timings", dir}, &output)
	return output.String(), err
}

// A shard cancelled at its job timeout leaves a stream without terminal
// events or a wall record. The check must still see the untimed target.
func TestCheckRaceTimingsFailsOnAnUntimedTargetInACancelledStream(t *testing.T) {
	dir := t.TempDir()
	weighted := weightedAppTargets(t, 1)[0]
	stream := timingEvent(0, "start", "internal/app", "", 0) +
		timingEvent(0, "run", "internal/app", weighted, 0) +
		timingEvent(300*time.Second, "pass", "internal/app", weighted, 300) +
		timingEvent(300*time.Second, "run", "internal/app", "TestFixtureUntimedSlowTarget", 0) +
		timingEvent(700*time.Second, "output", "internal/app", "TestFixtureUntimedSlowTarget", 0) +
		`{"Time":"2026-12-08T10:11:4` // killed mid-write
	writeTimings(t, dir, "invocation.cancel", stream, 0, false)
	_, err := checkTimings(dir)
	if err == nil || !strings.Contains(err.Error(), "TestFixtureUntimedSlowTarget") || !strings.Contains(err.Error(), "race-weights") {
		t.Fatalf("an untimed 400 s target in a cancelled stream must fail with the regenerate command, got %v", err)
	}
	if strings.Contains(err.Error(), weighted) {
		t.Fatalf("a weighted target is not untimed: %v", err)
	}
}

func TestCheckRaceTimingsFailsOnAnUntimedWholePackage(t *testing.T) {
	dir := t.TempDir()
	stream := timingEvent(0, "start", "internal/fixtureonly", "", 0) +
		timingEvent(90*time.Second, "pass", "internal/fixtureonly", "", 90)
	writeTimings(t, dir, "invocation.pkg", stream, 0, true)
	if _, err := checkTimings(dir); err == nil || !strings.Contains(err.Error(), "internal/fixtureonly") {
		t.Fatalf("an untimed 90 s package must fail, got %v", err)
	}
}

func TestCheckRaceTimingsAcceptsSmallUntimedWork(t *testing.T) {
	dir := t.TempDir()
	weighted := weightedAppTargets(t, 1)[0]
	app := timingEvent(0, "start", "internal/app", "", 0) +
		timingEvent(0, "run", "internal/app", "TestFixtureUntimedQuickTarget", 0) +
		timingEvent(30*time.Second, "pass", "internal/app", "TestFixtureUntimedQuickTarget", 30) +
		timingEvent(0, "run", "internal/app", weighted, 0) +
		timingEvent(900*time.Second, "pass", "internal/app", weighted, 900) +
		timingEvent(900*time.Second, "pass", "internal/app", "", 930)
	writeTimings(t, filepath.Join(dir, "race-timings-0"), "invocation.app", app, 0, true)
	whole := timingEvent(0, "start", "internal/fixtureonly", "", 0) +
		timingEvent(20*time.Second, "pass", "internal/fixtureonly", "", 20)
	writeTimings(t, filepath.Join(dir, "race-timings-1"), "invocation.pkg", whole, 0, true)
	if output, err := checkTimings(dir); err != nil {
		t.Fatalf("timed targets and under-limit untimed work must pass: %v", err)
	} else if !strings.Contains(output, "2 invocations") {
		t.Fatalf("the check must report what it read, got %q", output)
	}
}

func TestCheckRaceTimingsRefusesAnEmptyDirectory(t *testing.T) {
	if _, err := checkTimings(t.TempDir()); err == nil {
		t.Fatal("a shard with no timings must not pass the check")
	}
}

func TestRaceWeightsMergesObservations(t *testing.T) {
	dir := t.TempDir()
	first := timingEvent(0, "run", "internal/app", "TestFixtureNew", 0) +
		timingEvent(0, "run", "internal/app", "TestFixtureNew/sub", 0) +
		timingEvent(150*time.Second, "pass", "internal/app", "TestFixtureNew/sub", 149) +
		timingEvent(150*time.Second, "pass", "internal/app", "TestFixtureNew", 150) +
		timingEvent(150*time.Second, "run", "internal/app", "TestFixtureParallel", 0) +
		timingEvent(150*time.Second, "pause", "internal/app", "TestFixtureParallel", 0) +
		timingEvent(150*time.Second, "cont", "internal/app", "TestFixtureParallel", 0) +
		timingEvent(230*time.Second, "pass", "internal/app", "TestFixtureParallel", 80) +
		timingEvent(230*time.Second, "pass", "internal/app", "TestFixtureTiny", 0.5) +
		timingEvent(230*time.Second, "pass", "internal/app", "", 100)
	writeTimings(t, filepath.Join(dir, "race-timings-0"), "invocation.a", first, 0, true)
	names := weightedAppTargets(t, 2)
	remeasured, unobserved := names[0], names[1]
	if raceTargetSeconds["internal/app"][remeasured] == 42 {
		t.Fatalf("pick a re-measured value other than %s's compiled weight", remeasured)
	}
	second := timingEvent(0, "run", "internal/app", remeasured, 0) +
		timingEvent(42*time.Second, "pass", "internal/app", remeasured, 42) +
		timingEvent(42*time.Second, "pass", "internal/app", "", 200)
	writeTimings(t, filepath.Join(dir, "race-timings-1"), "invocation.b", second, 0, true)
	whole := timingEvent(0, "start", "internal/buildcompat", "", 0) +
		timingEvent(3*time.Second, "pass", "internal/buildcompat", "", 3.5)
	writeTimings(t, filepath.Join(dir, "race-timings-1"), "invocation.c", whole, 0, true)
	fillRaceShards(t, dir)

	packages, targets, err := regenerateRaceWeights("../../..", dir)
	if err != nil {
		t.Fatal(err)
	}
	if packages["internal/app"] != 300 || packages["internal/buildcompat"] != 3.5 {
		t.Fatalf("package totals must sum across shards: app %v, buildcompat %v", packages["internal/app"], packages["internal/buildcompat"])
	}
	unobservedPackage := ""
	for _, pkg := range slices.Sorted(maps.Keys(racePackageSeconds)) {
		if pkg != "internal/app" && pkg != "internal/buildcompat" {
			unobservedPackage = pkg
			break
		}
	}
	if unobservedPackage == "" || packages[unobservedPackage] != racePackageSeconds[unobservedPackage] {
		t.Fatal("an unobserved package keeps its prior estimate")
	}
	app := targets["internal/app"]
	if app["TestFixtureNew"] != 150 || app["TestFixtureParallel"] != 20 || app[remeasured] != 42 {
		t.Fatalf("observed targets: new %v, paused %v, re-measured %v", app["TestFixtureNew"], app["TestFixtureParallel"], app[remeasured])
	}
	if _, ok := app["TestFixtureTiny"]; ok {
		t.Fatal("targets of one second or less stay on the fallback")
	}
	if _, ok := app["TestFixtureNew/sub"]; ok {
		t.Fatal("subtests are not targets")
	}
	if app[unobserved] != raceTargetSeconds["internal/app"][unobserved] {
		t.Fatal("an unobserved target keeps its prior weight")
	}
	if raceTargetSeconds["internal/app"][remeasured] == 42 {
		t.Fatal("regeneration must not mutate the compiled tables")
	}
}

func TestRaceWeightsRefusesIncompleteRuns(t *testing.T) {
	stream := timingEvent(0, "start", "internal/buildcompat", "", 0) +
		timingEvent(3*time.Second, "pass", "internal/buildcompat", "", 3)
	shard := func(dir string, index int) string { return filepath.Join(dir, fmt.Sprintf("race-timings-%d", index)) }
	last := raceShardCount(t) - 1
	for name, test := range map[string]struct {
		write func(dir string)
		want  string
	}{
		"failed invocation": {func(dir string) {
			fillRaceShards(t, dir)
			writeTimings(t, shard(dir, 0), "invocation.a", stream, 1, true)
		}, "did not pass"},
		"missing wall": {func(dir string) {
			fillRaceShards(t, dir)
			writeTimings(t, shard(dir, 0), "invocation.a", stream, 0, false)
		}, "no wall record"},
		"no timings": {func(string) {}, "no race invocation timings"},
		"empty stream": {func(dir string) {
			fillRaceShards(t, dir)
			writeTimings(t, shard(dir, 0), "invocation.b", "", 0, true)
		}, "did not pass"},
		"missing interior shard": {func(dir string) { fillRaceShards(t, dir, 2) }, "lacks race-timings-2 "},
		"missing trailing shard": {func(dir string) { fillRaceShards(t, dir, last) }, fmt.Sprintf("lacks race-timings-%d ", last)},
		"extra shard": {func(dir string) {
			fillRaceShards(t, dir)
			writeTimings(t, shard(dir, last+1), "invocation.a", stream, 0, true)
		}, "beyond the"},
		"assigned invocation never ran": {func(dir string) {
			fillRaceShards(t, dir)
			assign(t, shard(dir, 0), `{"Package":"x","Filter":""}`, `{"Package":"example/internal/app","Filter":"^(TestCut)$"}`)
		}, "did not finish its assigned"},
		"no assigned list": {func(dir string) {
			fillRaceShards(t, dir)
			if err := os.Remove(filepath.Join(shard(dir, 1), "assigned.json")); err != nil {
				t.Fatal(err)
			}
		}, "has no assigned.json"},
		"empty assigned list": {func(dir string) {
			fillRaceShards(t, dir)
			assign(t, shard(dir, 1))
		}, "lists no assigned invocations"},
		"malformed assigned list": {func(dir string) {
			fillRaceShards(t, dir)
			if err := os.WriteFile(filepath.Join(shard(dir, 1), "assigned.json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "is not a list of assigned invocations"},
		"outside a shard directory": {func(dir string) {
			fillRaceShards(t, dir)
			writeTimings(t, dir, "invocation.a", stream, 0, true)
		}, "not in a race-timings-N directory"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			test.write(dir)
			if _, _, err := regenerateRaceWeights("../../..", dir); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("weights come only from every shard of a run whose race invocations all passed; want %q, got %v", test.want, err)
			}
		})
	}
}

// The committed tables are exactly what race-weights writes, so a
// regeneration diff shows only measured changes.
func TestRaceWeightsRenderMatchesTheCommittedPlanner(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := renderRaceWeights(source, racePackageSeconds, raceTargetSeconds, raceWeightsSource)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rendered, source) {
		t.Fatal("main.go's weight tables differ from race-weights output; regenerate them with race-weights")
	}
}

// An invocation cancelled before go test printed anything did no work and
// must not hide the untimed work of the invocation the timeout cut off.
func TestCheckRaceTimingsSkipsAnEmptyStream(t *testing.T) {
	dir := t.TempDir()
	writeTimings(t, dir, "invocation.empty", "", 0, false)
	slow := timingEvent(0, "run", "internal/app", "TestFixtureUntimedSlowTarget", 0) +
		timingEvent(400*time.Second, "output", "internal/app", "TestFixtureUntimedSlowTarget", 0)
	writeTimings(t, dir, "invocation.slow", slow, 0, false)
	if _, err := checkTimings(dir); err == nil || !strings.Contains(err.Error(), "TestFixtureUntimedSlowTarget") {
		t.Fatalf("an empty stream must not stop the check, got %v", err)
	}
}

// go test -json also emits build output without a Package, and blank lines
// are harmless.
func TestCheckRaceTimingsIgnoresBuildOutputAndBlankLines(t *testing.T) {
	dir := t.TempDir()
	stream := `{"ImportPath":"x","Action":"build-output","Output":"# x\n"}` + "\n\n" +
		timingEvent(0, "start", "internal/fixtureonly", "", 0) +
		timingEvent(5*time.Second, "pass", "internal/fixtureonly", "", 5)
	writeTimings(t, dir, "invocation.a", stream, 0, true)
	if _, err := checkTimings(dir); err != nil {
		t.Fatal(err)
	}
}

func TestCheckRaceTimingsRefusesAStreamWithTwoPackages(t *testing.T) {
	dir := t.TempDir()
	stream := timingEvent(0, "start", "internal/fixtureonly", "", 0) +
		timingEvent(0, "start", "internal/fixtureother", "", 0)
	writeTimings(t, dir, "invocation.a", stream, 0, true)
	if _, err := checkTimings(dir); err == nil || !strings.Contains(err.Error(), "one package") {
		t.Fatalf("a stream holding two packages must be refused, got %v", err)
	}
}

// A paused target cut off by the timeout is quartered like a finished one:
// 400 s of a parallel target is 100 s of planner weight.
func TestCheckRaceTimingsQuartersAPausedTargetCutOff(t *testing.T) {
	dir := t.TempDir()
	stream := timingEvent(0, "run", "internal/app", "TestFixtureUntimedParallel", 0) +
		timingEvent(0, "pause", "internal/app", "TestFixtureUntimedParallel", 0) +
		timingEvent(0, "cont", "internal/app", "TestFixtureUntimedParallel", 0) +
		timingEvent(400*time.Second, "output", "internal/app", "TestFixtureUntimedParallel", 0)
	writeTimings(t, dir, "invocation.a", stream, 0, false)
	if _, err := checkTimings(dir); err == nil || !strings.Contains(err.Error(), "TestFixtureUntimedParallel 100s") {
		t.Fatalf("a cut-off paused target must count a quarter of its run, got %v", err)
	}
}

// The planner already gives an unlisted target one second, so 70 targets of
// 1.5 s are 35 s of untimed work, not 105 s.
func TestCheckRaceTimingsCountsOnlyTimeBeyondTheFallback(t *testing.T) {
	dir := t.TempDir()
	var stream strings.Builder
	for index := range 70 {
		name := fmt.Sprintf("TestFixtureUntimedShort%d", index)
		stream.WriteString(timingEvent(0, "run", "internal/app", name, 0))
		stream.WriteString(timingEvent(1500*time.Millisecond, "pass", "internal/app", name, 1.5))
	}
	stream.WriteString(timingEvent(105*time.Second, "pass", "internal/app", "", 105))
	writeTimings(t, dir, "invocation.a", stream.String(), 0, true)
	if _, err := checkTimings(dir); err != nil {
		t.Fatalf("the fallback second of each target is weighed: %v", err)
	}
}

// The planner weighs an unlisted whole package at one second, so only the time
// beyond that is untimed: 61 s is at the limit and passes, 62 s fails.
func TestCheckRaceTimingsDeductsTheWholePackageFallback(t *testing.T) {
	for seconds, fails := range map[float64]bool{60.5: false, 61: false, 62: true} {
		dir := t.TempDir()
		stream := timingEvent(0, "start", "internal/fixtureonly", "", 0) +
			timingEvent(time.Duration(seconds*float64(time.Second)), "pass", "internal/fixtureonly", "", seconds)
		writeTimings(t, dir, "invocation.pkg", stream, 0, true)
		if _, err := checkTimings(dir); (err != nil) != fails {
			t.Errorf("an untimed %gs whole package: err %v, want failure %v", seconds, err, fails)
		}
	}
}

// A complete run whose only failure is the timing check is what regeneration is
// for: every assigned invocation passed, so its weights are taken.
func TestRaceWeightsAcceptsACompleteRunThatFailsOnlyTheTimingCheck(t *testing.T) {
	dir := t.TempDir()
	fillRaceShards(t, dir)
	stream := timingEvent(0, "start", "internal/fixtureonly", "", 0) +
		timingEvent(90*time.Second, "pass", "internal/fixtureonly", "", 90)
	writeTimings(t, filepath.Join(dir, "race-timings-0"), "invocation.slow", stream, 0, true)
	if _, err := checkTimings(filepath.Join(dir, "race-timings-0")); err == nil {
		t.Fatal("setup: the untimed 90 s package must fail the timing check")
	}
	packages, _, err := regenerateRaceWeights("../../..", dir)
	if err != nil {
		t.Fatalf("a complete passing run must regenerate even when the timing check fails: %v", err)
	}
	if packages["internal/fixtureonly"] != 90 {
		t.Fatalf("internal/fixtureonly weighs %v, want the observed 90", packages["internal/fixtureonly"])
	}
}

// A paused parallel target waits for the sequential tests before it resumes;
// that wait is not its work. Cut off while still paused, it ran for nothing;
// cut off after resuming, only the time since cont counts (then quartered).
func TestCheckRaceTimingsExcludesThePausedWaitOfACutOffTarget(t *testing.T) {
	weighted := weightedAppTargets(t, 1)[0]
	for name, tc := range map[string]struct {
		stream string
		want   string
	}{
		"still paused": {timingEvent(0, "run", "internal/app", "TestFixtureUntimedParallel", 0) +
			timingEvent(0, "pause", "internal/app", "TestFixtureUntimedParallel", 0) +
			timingEvent(0, "run", "internal/app", weighted, 0) +
			timingEvent(500*time.Second, "pass", "internal/app", weighted, 500), ""},
		"resumed": {timingEvent(0, "run", "internal/app", "TestFixtureUntimedParallel", 0) +
			timingEvent(0, "pause", "internal/app", "TestFixtureUntimedParallel", 0) +
			timingEvent(0, "run", "internal/app", weighted, 0) +
			timingEvent(400*time.Second, "pass", "internal/app", weighted, 400) +
			timingEvent(400*time.Second, "cont", "internal/app", "TestFixtureUntimedParallel", 0) +
			timingEvent(700*time.Second, "output", "internal/app", "TestFixtureUntimedParallel", 0), "TestFixtureUntimedParallel 75s"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeTimings(t, dir, "invocation.a", tc.stream, 0, false)
			_, err := checkTimings(dir)
			if tc.want == "" && err != nil {
				t.Fatalf("a target cut off while paused did no work, got %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("a resumed cut-off target counts only its run since cont, want %q, got %v", tc.want, err)
			}
		})
	}
}

// A cancelled stream holds no time after its last event, so a target still running
// there, or an unweighed whole package, may have run far longer than it shows. The
// check must say the timing is incomplete, never that it is within the limit (#1758).
func TestCheckRaceTimingsReportsIncompleteCoverageForACutOffInvocation(t *testing.T) {
	for name, stream := range map[string]string{
		"cont last": timingEvent(0, "run", "internal/app", "TestFixtureUntimedParallel", 0) +
			timingEvent(0, "pause", "internal/app", "TestFixtureUntimedParallel", 0) +
			timingEvent(400*time.Second, "cont", "internal/app", "TestFixtureUntimedParallel", 0),
		"run last":      timingEvent(400*time.Second, "run", "internal/app", "TestFixtureUntimedSlowTarget", 0),
		"whole package": timingEvent(0, "start", "internal/fixtureonly", "", 0),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeTimings(t, dir, "invocation.cancel", stream, 0, false)
			output, err := checkTimings(dir)
			if err == nil || !strings.Contains(err.Error(), "incomplete timing coverage") {
				t.Fatalf("a cut-off invocation must not pass as within the limit, got %q, %v", output, err)
			}
		})
	}
}

// go test prints no event for a target cut off by a panic or os.Exit, but the
// package's closing event still says when it ended.
func TestCheckRaceTimingsTimesATargetTheClosedPackageLeftOpen(t *testing.T) {
	dir := t.TempDir()
	stream := timingEvent(0, "run", "internal/app", "TestFixtureUntimedExit", 0) +
		timingEvent(time.Second, "fail", "internal/app", "", 1)
	writeTimings(t, dir, "invocation.exit", stream, 1, true)
	if _, err := checkTimings(dir); err != nil {
		t.Fatalf("a closed stream is completely timed, got %v", err)
	}
}

// A target over the limit must not hide the one still running at the cutoff.
func TestCheckRaceTimingsNamesBothTheSlowAndTheCutOffTarget(t *testing.T) {
	dir := t.TempDir()
	stream := timingEvent(0, "run", "internal/app", "TestFixtureUntimedSlowTarget", 0) +
		timingEvent(70*time.Second, "pass", "internal/app", "TestFixtureUntimedSlowTarget", 70) +
		timingEvent(70*time.Second, "run", "internal/app", "TestFixtureUntimedSilent", 0)
	writeTimings(t, dir, "invocation.cancel", stream, 0, false)
	_, err := checkTimings(dir)
	if err == nil || !strings.Contains(err.Error(), "TestFixtureUntimedSlowTarget") || !strings.Contains(err.Error(), "cut off while running: TestFixtureUntimedSilent") {
		t.Fatalf("both targets must be reported, got %v", err)
	}
}
