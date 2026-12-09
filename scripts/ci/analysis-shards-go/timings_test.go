package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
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
	if wall {
		record := fmt.Sprintf(`{"Package":"x","Filter":"","WallSeconds":1,"ExitCode":%d}`, exitCode)
		if err := os.WriteFile(filepath.Join(dir, name+".wall.json"), []byte(record), 0o600); err != nil {
			t.Fatal(err)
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
	stream := timingEvent(0, "start", "internal/app", "", 0) +
		timingEvent(0, "run", "internal/app", "TestActualDefaultDevCLIStartsAndRestarts", 0) +
		timingEvent(300*time.Second, "pass", "internal/app", "TestActualDefaultDevCLIStartsAndRestarts", 300) +
		timingEvent(300*time.Second, "run", "internal/app", "TestFixtureUntimedSlowTarget", 0) +
		timingEvent(700*time.Second, "output", "internal/app", "TestFixtureUntimedSlowTarget", 0) +
		`{"Time":"2026-12-08T10:11:4` // killed mid-write
	writeTimings(t, dir, "invocation.cancel", stream, 0, false)
	_, err := checkTimings(dir)
	if err == nil || !strings.Contains(err.Error(), "TestFixtureUntimedSlowTarget") || !strings.Contains(err.Error(), "race-weights") {
		t.Fatalf("an untimed 400 s target in a cancelled stream must fail with the regenerate command, got %v", err)
	}
	if strings.Contains(err.Error(), "TestActualDefaultDevCLIStartsAndRestarts") {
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
	app := timingEvent(0, "start", "internal/app", "", 0) +
		timingEvent(0, "run", "internal/app", "TestFixtureUntimedQuickTarget", 0) +
		timingEvent(30*time.Second, "pass", "internal/app", "TestFixtureUntimedQuickTarget", 30) +
		timingEvent(0, "run", "internal/app", "TestActualDefaultDevCLIStartsAndRestarts", 0) +
		timingEvent(900*time.Second, "pass", "internal/app", "TestActualDefaultDevCLIStartsAndRestarts", 900) +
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
	second := timingEvent(0, "run", "internal/app", "TestActualDefaultDevCLIStartsAndRestarts", 0) +
		timingEvent(42*time.Second, "pass", "internal/app", "TestActualDefaultDevCLIStartsAndRestarts", 42) +
		timingEvent(42*time.Second, "pass", "internal/app", "", 200)
	writeTimings(t, filepath.Join(dir, "race-timings-1"), "invocation.b", second, 0, true)
	whole := timingEvent(0, "start", "internal/buildcompat", "", 0) +
		timingEvent(3*time.Second, "pass", "internal/buildcompat", "", 3.5)
	writeTimings(t, filepath.Join(dir, "race-timings-1"), "invocation.c", whole, 0, true)

	packages, targets, err := regenerateRaceWeights("../../..", dir)
	if err != nil {
		t.Fatal(err)
	}
	if packages["internal/app"] != 300 || packages["internal/buildcompat"] != 3.5 {
		t.Fatalf("package totals must sum across shards: app %v, buildcompat %v", packages["internal/app"], packages["internal/buildcompat"])
	}
	if packages["api"] != racePackageSeconds["api"] {
		t.Fatal("an unobserved package keeps its prior estimate")
	}
	app := targets["internal/app"]
	if app["TestFixtureNew"] != 150 || app["TestFixtureParallel"] != 20 || app["TestActualDefaultDevCLIStartsAndRestarts"] != 42 {
		t.Fatalf("observed targets: new %v, paused %v, re-measured %v", app["TestFixtureNew"], app["TestFixtureParallel"], app["TestActualDefaultDevCLIStartsAndRestarts"])
	}
	if _, ok := app["TestFixtureTiny"]; ok {
		t.Fatal("targets of one second or less stay on the fallback")
	}
	if _, ok := app["TestFixtureNew/sub"]; ok {
		t.Fatal("subtests are not targets")
	}
	if app["TestAdminAuthResourceOwnership"] != raceTargetSeconds["internal/app"]["TestAdminAuthResourceOwnership"] {
		t.Fatal("an unobserved target keeps its prior weight")
	}
	if raceTargetSeconds["internal/app"]["TestActualDefaultDevCLIStartsAndRestarts"] == 42 {
		t.Fatal("regeneration must not mutate the compiled tables")
	}
}

func TestRaceWeightsRefusesIncompleteRuns(t *testing.T) {
	stream := timingEvent(0, "start", "internal/buildcompat", "", 0) +
		timingEvent(3*time.Second, "pass", "internal/buildcompat", "", 3)
	for name, write := range map[string]func(dir string){
		"failed invocation": func(dir string) { writeTimings(t, dir, "invocation.a", stream, 1, true) },
		"missing wall":      func(dir string) { writeTimings(t, dir, "invocation.a", stream, 0, false) },
		"no timings":        func(string) {},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(dir)
			if _, _, err := regenerateRaceWeights("../../..", dir); err == nil {
				t.Fatal("weights come only from a run whose race invocations all passed")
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
