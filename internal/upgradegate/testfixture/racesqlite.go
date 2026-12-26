package testfixture

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture/racesqlite"
)

// RaceSQLiteEnv, RaceSQLiteSkippedMarker and RaceSQLiteReachedMarker are the
// scheduler's contract, owned by racesqlite.
const (
	RaceSQLiteEnv           = racesqlite.Env
	RaceSQLiteSkippedMarker = racesqlite.SkippedMarker
	RaceSQLiteReachedMarker = racesqlite.ReachedMarker
)

// SkipSQLiteUnderRace marks a test that opens a SQLite engine; see racesqlite.Skip.
func SkipSQLiteUnderRace(t testing.TB) {
	t.Helper()
	racesqlite.Skip(t)
}
