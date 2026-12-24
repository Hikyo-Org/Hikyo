package ci_test

import (
	"fmt"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestModuleOriginFixtures(t *testing.T) {
	t.Parallel()
	if output, err := exec.CommandContext(t.Context(), "sh", "verify-module-origins_test.sh").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

// DEC-26 adds one blocking merge-group step. Require it exactly, once, before
// omitting it from the frozen execution inventory.
var moduleOriginsExpected = map[string]any{
	"name": "Verify new module pins against their VCS origins",
	"if":   "github.event_name == 'merge_group'",
	"env":  map[string]any{"BASE_SHA": "${{ github.event.merge_group.base_sha }}"},
	"run": "set -euo pipefail\n" +
		"git fetch --no-tags --depth=1 origin \"$BASE_SHA\"\n" +
		"# The base's copy judges the candidate; its own copy only while the\n" +
		"# base has none.\n" +
		"script=\"$RUNNER_TEMP/verify-module-origins.sh\"\n" +
		"if git cat-file -e \"$BASE_SHA:scripts/ci/verify-module-origins.sh\"; then\n" +
		"  git show \"$BASE_SHA:scripts/ci/verify-module-origins.sh\" >\"$script\"\n" +
		"else\n" +
		"  cp scripts/ci/verify-module-origins.sh \"$script\"\n" +
		"fi\n" +
		"bash \"$script\" \"$BASE_SHA\"\n",
}

func normalizeModuleOriginsAddition(job map[string]any) error {
	steps, index, err := moduleOriginsStep(job)
	if err != nil {
		return err
	}
	job["steps"] = slices.Delete(slices.Clone(steps), index, index+1)
	return nil
}

// requireModuleOriginsPlacement checks the step order as written. Other
// normalizers delete their own additions, so a candidate-controlled step
// placed before the check would vanish before the baseline comparison. Only
// the revision guard (required first by validation_checkout_workflow_test.go),
// then checkout and setup-go (pinned by the baseline) may precede it.
func requireModuleOriginsPlacement(job map[string]any) error {
	_, index, err := moduleOriginsStep(job)
	if err == nil && index != 3 {
		err = fmt.Errorf("module origin check must be the fourth step, after revision validation, checkout and setup-go")
	}
	return err
}

func moduleOriginsStep(job map[string]any) ([]any, int, error) {
	steps, ok := job["steps"].([]any)
	if !ok {
		return nil, 0, fmt.Errorf("supply-chain-checks has malformed steps")
	}
	index := slices.IndexFunc(steps, func(step any) bool { return reflect.DeepEqual(step, moduleOriginsExpected) })
	if index < 0 {
		return nil, 0, fmt.Errorf("supply-chain-checks lost its blocking module origin check")
	}
	// Nothing the candidate controls may run before the check.
	if index == 0 {
		return nil, 0, fmt.Errorf("module origin check has no toolchain")
	}
	previous, _ := steps[index-1].(map[string]any)
	if uses, _ := previous["uses"].(string); !strings.HasPrefix(uses, "actions/setup-go@") {
		return nil, 0, fmt.Errorf("module origin check must run directly after setup-go")
	}
	return steps, index, nil
}
