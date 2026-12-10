package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The planner splits the suites keyed in raceTargetSeconds and
// test-race-packages.sh admits target filters only for its own list. Run the
// real scheduler on one filtered entry per split suite so the two lists cannot
// drift apart, and check that raceSequentialSuites run after the pool, the
// order raceShardWallSeconds models.
func TestRaceSchedulerAcceptsEveryPlannedSplitSuite(t *testing.T) {
	work := t.TempDir()
	// Inside a race shard the outer scheduler exports its own timing directory;
	// the nested run must never write synthetic records into that artifact.
	outer := t.TempDir()
	t.Setenv("RACE_TIMINGS_DIR", outer)
	const module = "example.com/hikyo"
	inventory := []string{module + "/internal/isolation", module + "/cmd/whole"}
	shard := []string{}
	for _, relative := range slices.Sorted(maps.Keys(raceTargetSeconds)) {
		inventory = append(inventory, module+"/"+relative)
		shard = append(shard, module+"/"+relative+"\t^(TestOne|TestTwo)$")
	}
	shard = append(shard, module+"/cmd/whole")
	writeSchedulerFile(t, filepath.Join(work, "inventory"), inventory)
	writeSchedulerFile(t, filepath.Join(work, "shard"), shard)
	stub := `#!/usr/bin/env bash
set -euo pipefail
case "$1" in
list)
  if [[ "$2" == ./... ]]; then cat "$SCHEDULER_INVENTORY"; else printf '` + module + `/%s\n' "${2#./}"; fi ;;
test)
  printf '%s\n' "$*" >>"$SCHEDULER_EXECUTED"
  printf '{"Action":"pass","Package":"%s"}\n' "${!#}" ;;
*) exit 96 ;;
esac
`
	bin := filepath.Join(work, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeSchedulerFile(t, filepath.Join(bin, "go"), []string{stub})
	if err := os.Chmod(filepath.Join(bin, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), "bash", "../test-race-packages.sh", filepath.Join(work, "shard"))
	command.Env = append(schedulerFreeEnvironment(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"RUNNER_TEMP="+work,
		"TMPDIR="+work,
		"RACE_TIMINGS_DIR="+filepath.Join(work, "timings"),
		"SCHEDULER_INVENTORY="+filepath.Join(work, "inventory"),
		"SCHEDULER_EXECUTED="+filepath.Join(work, "executed"),
	)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("scheduler rejected a planned split suite: %v\n%s", err, output)
	}
	if leaked, err := os.ReadDir(outer); err != nil || len(leaked) != 0 {
		t.Fatalf("nested scheduler wrote %d entries into the outer timing directory (%v)", len(leaked), err)
	}
	walls, err := filepath.Glob(filepath.Join(work, "timings", "*.wall.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(work, "timings", "assigned.json")); err != nil || len(walls) != len(shard) {
		t.Fatalf("timing records: assigned.json %v, %d wall records, want %d under %s", err, len(walls), len(shard), work)
	}
	raw, err := os.ReadFile(filepath.Join(work, "executed"))
	if err != nil {
		t.Fatal(err)
	}
	executed := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(executed) != len(shard) {
		t.Fatalf("scheduler ran %d invocations, want %d:\n%s", len(executed), len(shard), raw)
	}
	// Concurrent entries finish in any order; sequential suites come last.
	tail := executed[len(executed)-len(raceSequentialSuites):]
	for _, call := range executed {
		fields := strings.Fields(call)
		relative := strings.TrimPrefix(fields[len(fields)-1], module+"/")
		_, split := raceTargetSeconds[relative]
		if split != strings.Contains(call, " -run ^(TestOne|TestTwo)$ ") {
			t.Errorf("invocation %q lost or gained its target filter", call)
		}
		if raceSequentialSuites[relative] != slices.Contains(tail, call) {
			t.Errorf("invocation %q ran in the wrong phase; sequential suites %v run after the pool", call, slices.Sorted(maps.Keys(raceSequentialSuites)))
		}
	}
}

// schedulerFreeEnvironment drops the state test-race-packages.sh reads or a race
// shard exports (RACE_*, runner and GitHub job variables, the temporary directory
// and the database its go test would reach), so a nested run cannot inherit the
// outer shard's scheduler state.
func schedulerFreeEnvironment() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return name == "TMPDIR" || name == "HIKYO_TEST_POSTGRES_DSN" ||
			strings.HasPrefix(name, "RACE_") || strings.HasPrefix(name, "RUNNER_") || strings.HasPrefix(name, "GITHUB_")
	})
}

func writeSchedulerFile(t *testing.T, path string, lines []string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
