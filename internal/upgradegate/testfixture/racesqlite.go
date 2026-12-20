package testfixture

// SkipSQLiteUnderRace lets the merge queue's race run leave SQLite-engine
// tests to a plain (non-race) pass of the same shard. The SQLite driver is the
// C engine translated to Go, so instrumenting it dominates race time.
// Compiling it without the detector instead (-gcflags=modernc.org/...=-race=false)
// is unsound: see cut 4 of docs/adr/ci-coverage-cuts.md.

import (
	"os"
	"testing"
)

// RaceSQLiteEnv is set only by the trusted race scheduler, scripts/ci/test-race-packages.sh:
// "skip" for its race pass in a merge group, "plain" for the non-race pass that
// runs exactly the tests the race pass skipped. Any other value changes nothing.
const RaceSQLiteEnv = "HIKYO_RACE_SQLITE"

// The scheduler matches these exact lines in go test -json output to prove
// that the plain pass reached every test the race pass skipped. A merge group
// runs the base commit's scheduler against the head's tests, so never change
// them in one step: the scheduler refuses any other racesqlite line.
const (
	RaceSQLiteSkippedMarker = "racesqlite: SQLite engine left to the plain pass"
	RaceSQLiteReachedMarker = "racesqlite: SQLite engine reached in the plain pass"
)

// SkipSQLiteUnderRace marks a test that opens a SQLite engine. Under the race
// detector in the scheduler's skip mode it skips the test; in the plain mode
// it records that the test ran.
func SkipSQLiteUnderRace(t testing.TB) {
	t.Helper()
	switch os.Getenv(RaceSQLiteEnv) {
	case "skip":
		if raceEnabled {
			t.Skip(RaceSQLiteSkippedMarker)
		}
	case "plain":
		if !raceEnabled {
			t.Log(RaceSQLiteReachedMarker)
		}
	}
}
