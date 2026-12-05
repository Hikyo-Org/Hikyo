package ci_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const windowsAppTestsStepName = "Windows platform-neutral app tests"

const windowsAppTestsScript = `set -euo pipefail
tests=(TestBackupExportRefusesStrayArguments TestBackupKeygenRefusesStrayArguments TestUpgradeVerbsNameStrayArguments TestExportRefusalsNameFlagsNotEnvironment)
pattern=$(IFS='|'; echo "${tests[*]}")
go test -count=1 -v -run "^($pattern)\$" ./internal/app | tee "$RUNNER_TEMP/windows-app-tests.log"
for name in "${tests[@]}"; do
  grep -q "^--- PASS: $name (" "$RUNNER_TEMP/windows-app-tests.log" || { echo "$name did not run and pass" >&2; exit 1; }
done
`

// #1393 runs four platform-neutral internal/app tests on the Windows leg of
// scan-xplat. It is additive to the frozen inventory: require it exactly once,
// right after the Windows vet step, then omit it for the digest comparison.
func normalizeWindowsAppTestsAddition(job map[string]any) error {
	expected := map[string]any{
		"name":  windowsAppTestsStepName,
		"if":    "${{ runner.os == 'Windows' }}",
		"shell": "bash",
		"run":   windowsAppTestsScript,
	}
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("scan-xplat lost its steps")
	}
	kept := make([]any, 0, len(steps))
	found := false
	previous := ""
	for _, value := range steps {
		step, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("scan-xplat has malformed step configuration")
		}
		name, _ := step["name"].(string)
		if name != windowsAppTestsStepName {
			kept = append(kept, step)
			previous = name
			continue
		}
		if found || !reflect.DeepEqual(step, expected) || previous != windowsVetStepName {
			return fmt.Errorf("scan-xplat requires exactly one fail-closed Windows app test step after the Windows vet step")
		}
		found = true
	}
	if !found {
		return fmt.Errorf("scan-xplat lost its mandatory Windows app test step")
	}
	job["steps"] = kept
	return nil
}

func TestWindowsAppTestsAdditionIsExact(t *testing.T) {
	baseline, original := readCoverageBaseline(t)
	for _, mutation := range []string{"unchanged", "removed", "fail open", "test dropped", "pass check dropped"} {
		t.Run(mutation, func(t *testing.T) {
			var workflow struct {
				Jobs map[string]map[string]any `yaml:"jobs"`
			}
			if err := yaml.Unmarshal(original, &workflow); err != nil {
				t.Fatal(err)
			}
			job := workflow.Jobs["scan-xplat"]
			steps := job["steps"].([]any)
			index := -1
			for i, value := range steps {
				if value.(map[string]any)["name"] == windowsAppTestsStepName {
					index = i
				}
			}
			if index < 0 {
				t.Fatal("missing Windows app test step")
			}
			step := steps[index].(map[string]any)
			switch mutation {
			case "unchanged":
			case "removed":
				job["steps"] = append(append([]any{}, steps[:index]...), steps[index+1:]...)
			case "fail open":
				step["continue-on-error"] = true
			case "test dropped":
				step["run"] = strings.Replace(windowsAppTestsScript, " TestUpgradeVerbsNameStrayArguments", "", 1)
			case "pass check dropped":
				step["run"] = windowsAppTestsScript[:strings.Index(windowsAppTestsScript, "for name")]
			}
			raw, err := yaml.Marshal(workflow)
			if err != nil {
				t.Fatal(err)
			}
			if err := requireBaselineCoverage(raw, baseline); (err == nil) != (mutation == "unchanged") {
				t.Fatalf("coverage conservation after %q: %v", mutation, err)
			}
		})
	}
}
