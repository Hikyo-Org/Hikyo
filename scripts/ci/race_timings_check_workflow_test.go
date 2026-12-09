package ci_test

import (
	"fmt"
	"maps"
	"reflect"
	"testing"
)

const raceTimingsCheckStep = "Check race timings against planner weights"

// raceTimingsCheck is the exact step that follows the timings upload. It runs
// under always() so a shard cancelled at its job timeout still names the
// untimed work in its streamed go test -json (#1746).
var raceTimingsCheck = map[string]any{
	"name": raceTimingsCheckStep,
	"if":   "always()",
	"run":  `go run ./scripts/ci/analysis-shards-go check-race-timings --root . --timings "$RUNNER_TEMP/hikyo-race-timings"`,
}

// normalizeRaceTimingsCheck requires the check exactly once, directly after
// the timings upload, then removes it: it reads timings and adds a failure
// condition but runs no tests, so the frozen execution inventory is unchanged.
func normalizeRaceTimingsCheck(job map[string]any) error {
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("race_shard lost its steps")
	}
	found := -1
	for index, value := range steps {
		step, ok := value.(map[string]any)
		if !ok || step["name"] != raceTimingsCheckStep {
			continue
		}
		if found >= 0 || !reflect.DeepEqual(step, raceTimingsCheck) {
			return fmt.Errorf("race_shard must run the exact race timings check once")
		}
		found = index
	}
	if found < 1 {
		return fmt.Errorf("race_shard must check its race timings after uploading them")
	}
	if previous, _ := steps[found-1].(map[string]any); previous["name"] != "Upload race target timings" {
		return fmt.Errorf("race_shard must check its race timings directly after uploading them")
	}
	job["steps"] = append(steps[:found:found], steps[found+1:]...)
	return nil
}

func TestRaceTimingsCheckIsExactAndAlwaysRuns(t *testing.T) {
	upload := map[string]any{"name": "Upload race target timings", "if": "always()"}
	other := map[string]any{"name": "Remove CI PostgreSQL"}
	if err := normalizeRaceTimingsCheck(map[string]any{"steps": []any{upload, maps.Clone(raceTimingsCheck), other}}); err != nil {
		t.Fatal(err)
	}
	for name, steps := range map[string][]any{
		"missing":       {upload, other},
		"before upload": {maps.Clone(raceTimingsCheck), upload, other},
		"duplicated":    {upload, maps.Clone(raceTimingsCheck), maps.Clone(raceTimingsCheck)},
		"skipped on timeout": {upload, func() map[string]any {
			step := maps.Clone(raceTimingsCheck)
			step["if"] = "success()"
			return step
		}()},
		"continue on error": {upload, func() map[string]any {
			step := maps.Clone(raceTimingsCheck)
			step["continue-on-error"] = true
			return step
		}()},
	} {
		t.Run(name, func(t *testing.T) {
			if err := normalizeRaceTimingsCheck(map[string]any{"steps": steps}); err == nil {
				t.Fatal("an altered race timings check must not normalize")
			}
		})
	}
}
