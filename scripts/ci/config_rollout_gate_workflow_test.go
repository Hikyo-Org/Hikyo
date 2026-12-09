package ci_test

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// #1669 wires a release gate: the release workflow's validation job refuses a
// commit without a green strict rehearsal, and the rehearsal workflow refuses to
// count a compatibility-profile run or a revision off its branch. These tests pin
// that wiring so a skip, a fail-open or a dropped step cannot go unnoticed.

func loadGateWorkflow(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("../../.github/workflows/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var workflow map[string]any
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	return workflow
}

func gateWorkflowJob(workflow map[string]any, name string) (map[string]any, error) {
	jobs, ok := workflow["jobs"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("workflow has no jobs")
	}
	job, ok := jobs[name].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("job %s is missing", name)
	}
	return job, nil
}

// stepIndex returns the position of the one step with this name, and an error for none or several.
func stepIndex(job map[string]any, name string) (int, error) {
	steps, ok := job["steps"].([]any)
	if !ok {
		return -1, fmt.Errorf("job has malformed steps")
	}
	index := -1
	for i, value := range steps {
		step, ok := value.(map[string]any)
		if ok && step["name"] == name {
			if index >= 0 {
				return -1, fmt.Errorf("step %q appears twice", name)
			}
			index = i
		}
	}
	if index < 0 {
		return -1, fmt.Errorf("step %q is missing", name)
	}
	return index, nil
}

func stepAt(job map[string]any, index int) map[string]any {
	return job["steps"].([]any)[index].(map[string]any)
}

// requireBlocking rejects any key that lets a step or its job fail open or be skipped.
func requireBlocking(holder map[string]any, what string) error {
	for _, key := range []string{"if", "continue-on-error"} {
		if _, present := holder[key]; present {
			return fmt.Errorf("%s must not set %s", what, key)
		}
	}
	return nil
}

func requireReleaseGate(workflow map[string]any) error {
	job, err := gateWorkflowJob(workflow, "validation")
	if err != nil {
		return err
	}
	if err := requireBlocking(job, "the release validation job"); err != nil {
		return err
	}
	green, err := stepIndex(job, "Require complete source validation for the identical landed commit")
	if err != nil {
		return err
	}
	gate, err := stepIndex(job, "Require a green strict config-rollout rehearsal of the release commit")
	if err != nil {
		return err
	}
	if gate != green+1 {
		return fmt.Errorf("the rehearsal gate must directly follow the green-main gate")
	}
	want := map[string]any{
		"name": "Require a green strict config-rollout rehearsal of the release commit",
		"env":  map[string]any{"GH_TOKEN": "${{ github.token }}"},
		"run":  `./scripts/release/require-config-rollout-rehearsal.sh "$GITHUB_REPOSITORY" "$GITHUB_SHA"`,
	}
	if got := stepAt(job, gate); !reflect.DeepEqual(got, want) {
		return fmt.Errorf("the rehearsal gate step changed: %v", got)
	}
	return nil
}

func requireRehearsalWiring(workflow map[string]any) error {
	dispatch, err := gateWorkflowJob(workflow, "dispatch-dev")
	if err != nil {
		return err
	}
	if dispatch["if"] != "github.event_name == 'schedule'" {
		return fmt.Errorf("dispatch-dev must run on the schedule only")
	}
	if !reflect.DeepEqual(dispatch["permissions"], map[string]any{"actions": "write"}) {
		return fmt.Errorf("dispatch-dev must hold actions: write and nothing else")
	}
	steps, _ := dispatch["steps"].([]any)
	if len(steps) != 1 {
		return fmt.Errorf("dispatch-dev must have exactly one step")
	}
	only, _ := steps[0].(map[string]any)
	if _, uses := only["uses"]; uses {
		return fmt.Errorf("dispatch-dev runs no checkout or action")
	}
	if run, _ := only["run"].(string); !strings.Contains(run, `gh workflow run config-rollout-rehearsal.yml --ref dev -f revision="$sha"`) {
		return fmt.Errorf("dispatch-dev must dispatch the rehearsal on dev")
	}

	job, err := gateWorkflowJob(workflow, "rehearsal")
	if err != nil {
		return err
	}
	if job["if"] != "github.event_name == 'workflow_dispatch'" {
		return fmt.Errorf("the rehearsal job must run on dispatch only")
	}
	ancestry, err := stepIndex(job, "Require the revision to be on the dispatched branch")
	if err != nil {
		return err
	}
	if err := requireBlocking(stepAt(job, ancestry), "the ancestry step"); err != nil {
		return err
	}
	if stepAt(job, ancestry)["run"] != `git merge-base --is-ancestor HEAD "origin/$GITHUB_REF_NAME"` {
		return fmt.Errorf("the ancestry check changed")
	}
	// The ancestry check must precede every step that executes revision code.
	build, err := stepIndex(job, "Build the signed candidate")
	if err != nil {
		return err
	}
	run, err := stepIndex(job, "Run the rehearsal")
	if err != nil {
		return err
	}
	strict, err := stepIndex(job, "Require that the rehearsal enrolled the strict authority")
	if err != nil {
		return err
	}
	if ancestry >= build || build >= run || run >= strict {
		return fmt.Errorf("ancestry, build, rehearsal and strict check are out of order")
	}
	strictStep := stepAt(job, strict)
	if err := requireBlocking(strictStep, "the strict-authority step"); err != nil {
		return err
	}
	script, _ := strictStep["run"].(string)
	for _, required := range []string{
		`jq -e '.rollout.authority | .compat == false and (.keyIDs | length) == 2'`,
		"exit 1",
	} {
		if !strings.Contains(script, required) {
			return fmt.Errorf("the strict-authority step lost %q", required)
		}
	}
	if strings.Contains(script, "|| true") {
		return fmt.Errorf("the strict-authority step fails open")
	}
	return nil
}

func TestReleaseGateWiringIsExact(t *testing.T) {
	for _, mutation := range []string{"unmutated", "removed", "skipped", "fail-open", "reordered", "job skipped", "other script"} {
		t.Run(mutation, func(t *testing.T) {
			workflow := loadGateWorkflow(t, "release.yml")
			job, err := gateWorkflowJob(workflow, "validation")
			if err != nil {
				t.Fatal(err)
			}
			index, err := stepIndex(job, "Require a green strict config-rollout rehearsal of the release commit")
			if err != nil {
				t.Fatal(err)
			}
			step := stepAt(job, index)
			steps := job["steps"].([]any)
			switch mutation {
			case "removed":
				job["steps"] = append(steps[:index], steps[index+1:]...)
			case "skipped":
				step["if"] = "false"
			case "fail-open":
				step["continue-on-error"] = true
			case "reordered":
				steps[index], steps[index-1] = steps[index-1], steps[index]
			case "job skipped":
				job["if"] = "false"
			case "other script":
				step["run"] = "./scripts/release/require-green-main.sh \"$GITHUB_REPOSITORY\" \"$GITHUB_SHA\""
			}
			if err := requireReleaseGate(workflow); (err == nil) != (mutation == "unmutated") {
				t.Fatalf("%s: %v", mutation, err)
			}
		})
	}
}

func TestRehearsalWorkflowWiringIsExact(t *testing.T) {
	for _, mutation := range []string{
		"unmutated", "strict removed", "strict skipped", "strict fail-open", "strict compat allowed",
		"ancestry removed", "ancestry loosened", "dispatch checks out", "dispatch widened", "dispatch always", "dispatch elsewhere",
	} {
		t.Run(mutation, func(t *testing.T) {
			workflow := loadGateWorkflow(t, "config-rollout-rehearsal.yml")
			rehearsal, err := gateWorkflowJob(workflow, "rehearsal")
			if err != nil {
				t.Fatal(err)
			}
			dispatch, err := gateWorkflowJob(workflow, "dispatch-dev")
			if err != nil {
				t.Fatal(err)
			}
			strictName := "Require that the rehearsal enrolled the strict authority"
			ancestryName := "Require the revision to be on the dispatched branch"
			strict, _ := stepIndex(rehearsal, strictName)
			ancestry, _ := stepIndex(rehearsal, ancestryName)
			steps := rehearsal["steps"].([]any)
			switch mutation {
			case "strict removed":
				rehearsal["steps"] = append(steps[:strict], steps[strict+1:]...)
			case "strict skipped":
				stepAt(rehearsal, strict)["if"] = "false"
			case "strict fail-open":
				stepAt(rehearsal, strict)["continue-on-error"] = true
			case "strict compat allowed":
				step := stepAt(rehearsal, strict)
				step["run"] = strings.Replace(step["run"].(string), ".compat == false", ".compat == true", 1)
			case "ancestry removed":
				rehearsal["steps"] = append(steps[:ancestry], steps[ancestry+1:]...)
			case "ancestry loosened":
				stepAt(rehearsal, ancestry)["run"] = `git merge-base --is-ancestor HEAD "origin/$GITHUB_REF_NAME" || true`
			case "dispatch checks out":
				dispatch["steps"] = append([]any{map[string]any{"uses": "actions/checkout@v7"}}, dispatch["steps"].([]any)...)
			case "dispatch widened":
				dispatch["permissions"] = map[string]any{"actions": "write", "contents": "write"}
			case "dispatch always":
				delete(dispatch, "if")
			case "dispatch elsewhere":
				rehearsal["if"] = "github.event_name == 'schedule'"
			}
			if err := requireRehearsalWiring(workflow); (err == nil) != (mutation == "unmutated") {
				t.Fatalf("%s: %v", mutation, err)
			}
		})
	}
}
