package ci_test

import (
	"fmt"
	"os/exec"
	"reflect"
	"slices"
	"testing"
)

func TestModuleOriginFixtures(t *testing.T) {
	if output, err := exec.Command("sh", "verify-module-origins_test.sh").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

// DEC-26 adds one blocking merge-group step. Require it exactly, once, before
// omitting it from the frozen execution inventory.
func normalizeModuleOriginsAddition(job map[string]any) error {
	expected := map[string]any{
		"name": "Verify new module pins against their VCS origins",
		"if":   "github.event_name == 'merge_group'",
		"env":  map[string]any{"BASE_SHA": "${{ github.event.merge_group.base_sha }}"},
		"run":  "git fetch --no-tags --depth=1 origin \"$BASE_SHA\"\n./scripts/ci/verify-module-origins.sh \"$BASE_SHA\"\n",
	}
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("supply-chain-checks has malformed steps")
	}
	index := slices.IndexFunc(steps, func(step any) bool { return reflect.DeepEqual(step, expected) })
	if index < 0 {
		return fmt.Errorf("supply-chain-checks lost its blocking module origin check")
	}
	job["steps"] = slices.Delete(slices.Clone(steps), index, index+1)
	return nil
}
