package ci_test

import (
	"fmt"
	"os"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

// #1692 added the report freshness gate to preflight. Require its exact two
// steps, once each, before omitting them from the frozen execution inventory.
func normalizeSelfConfigReportAddition(job map[string]any) error {
	const condition = "${{ !cancelled() && fromJSON(needs.changes.outputs.plan).generated }}"
	expected := []map[string]any{
		{
			"uses": "actions/setup-node@949feb2413d6458794dcd2491c4babbbce0c15c1",
			"if":   condition,
			"with": map[string]any{"node-version-file": ".nvmrc"},
		},
		{
			"name": "Self-configuration report is fresh",
			"if":   condition,
			"run":  "./scripts/ci/check-self-config-report.sh",
		},
	}
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("preflight has malformed steps")
	}
	var kept []any
	found := 0
	for _, step := range steps {
		if found < len(expected) && reflect.DeepEqual(step, expected[found]) {
			found++
			continue
		}
		kept = append(kept, step)
	}
	if found != len(expected) {
		return fmt.Errorf("preflight lost the exact self-configuration report gate")
	}
	job["steps"] = kept
	return nil
}

func TestSelfConfigReportAdditionIsExact(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []string{"unmutated", "removed", "skipped", "fail-open", "duplicated"} {
		t.Run(mutation, func(t *testing.T) {
			var workflow struct {
				Jobs map[string]map[string]any `yaml:"jobs"`
			}
			if err := yaml.Unmarshal(raw, &workflow); err != nil {
				t.Fatal(err)
			}
			job := workflow.Jobs["preflight"]
			steps := job["steps"].([]any)
			index := -1
			for i, value := range steps {
				if value.(map[string]any)["name"] == "Self-configuration report is fresh" {
					index = i
				}
			}
			if index < 0 {
				t.Fatal("report gate is missing")
			}
			step := steps[index].(map[string]any)
			switch mutation {
			case "removed":
				job["steps"] = append(steps[:index], steps[index+1:]...)
			case "skipped":
				step["if"] = "false"
			case "fail-open":
				step["run"] = step["run"].(string) + " || true"
			case "duplicated":
				job["steps"] = append(steps, step)
			}
			err := normalizeSelfConfigReportAddition(job)
			if mutation == "duplicated" {
				// The extra copy survives normalization and fails the frozen digest.
				if err != nil || len(job["steps"].([]any)) != len(steps)-1 {
					t.Fatalf("duplicate gate was omitted: %v", err)
				}
				return
			}
			if (err == nil) != (mutation == "unmutated") {
				t.Fatalf("%s: %v", mutation, err)
			}
		})
	}
}
