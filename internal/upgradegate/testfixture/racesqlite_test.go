package testfixture

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture/racesqlite"
)

// Each mode runs in a child process so Skip's t.Skip and t.Log are observable.
func TestSkipSQLiteUnderRaceFollowsModeAndBuild(t *testing.T) {
	if mode, ok := os.LookupEnv("RACESQLITE_CHILD"); ok {
		t.Setenv(RaceSQLiteEnv, mode)
		SkipSQLiteUnderRace(t)
		return
	}
	for _, mode := range []string{"", "skip", "plain", "other"} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSkipSQLiteUnderRaceFollowsModeAndBuild$", "-test.v")
		cmd.Env = append(os.Environ(), "RACESQLITE_CHILD="+mode)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("mode %q: %v\n%s", mode, err, out)
		}
		skipped := strings.Contains(string(out), RaceSQLiteSkippedMarker) && strings.Contains(string(out), "--- SKIP")
		reached := strings.Contains(string(out), RaceSQLiteReachedMarker)
		if want := mode == "skip" && racesqlite.Racing; skipped != want {
			t.Errorf("mode %q race=%v: skipped=%v, want %v\n%s", mode, racesqlite.Racing, skipped, want, out)
		}
		if want := mode == "plain" && !racesqlite.Racing; reached != want {
			t.Errorf("mode %q race=%v: reached=%v, want %v\n%s", mode, racesqlite.Racing, reached, want, out)
		}
	}
}

// The trusted scheduler matches the markers as literal lines and sets Env;
// drift between the two would make every merge-group shard fail closed.
func TestRaceSchedulerUsesTheseMarkers(t *testing.T) {
	raw, err := os.ReadFile("../../../scripts/ci/test-race-packages.sh")
	if err != nil {
		t.Fatal(err)
	}
	scheduler := string(raw)
	for _, want := range []string{
		"skipped_marker='" + RaceSQLiteSkippedMarker + "'",
		"reached_marker='" + RaceSQLiteReachedMarker + "'",
		"export " + RaceSQLiteEnv + "=skip",
		RaceSQLiteEnv + "=plain go test",
	} {
		if !strings.Contains(scheduler, want) {
			t.Errorf("scheduler lacks %q", want)
		}
	}
}
