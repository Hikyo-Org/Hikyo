package ci_test

import (
	"fmt"
	"os"
	"os/exec"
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

// strictAuthorityProgram is the jq predicate the strict-authority step must run.
const strictAuthorityProgram = `.rollout.authority | (.compat // false) == false and ((.keyIDs // []) | map(split("-sha256:")[0])) == ["ed25519", "mldsa65"] and (.required // ["ed25519", "mldsa65"]) == ["ed25519", "mldsa65"] and (.generation // 1) > 0`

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
	if _, present := job["continue-on-error"]; present {
		return fmt.Errorf("the rehearsal job must not set continue-on-error")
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
	// The run title names inputs.revision and the release gate matches that title,
	// so the job must check out exactly that commit, right before the ancestry check.
	steps, _ = job["steps"].([]any)
	for index, value := range steps {
		step, _ := value.(map[string]any)
		uses, _ := step["uses"].(string)
		if index == ancestry-1 && !strings.HasPrefix(uses, "actions/checkout@") {
			return fmt.Errorf("the ancestry check must directly follow the checkout")
		}
		if !strings.HasPrefix(uses, "actions/checkout@") {
			continue
		}
		with, _ := step["with"].(map[string]any)
		if index != ancestry-1 || with["ref"] != "${{ inputs.revision }}" {
			return fmt.Errorf("the job must check out inputs.revision once, before the ancestry check")
		}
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
	for index, what := range map[int]string{build: "the build step", run: "the rehearsal step"} {
		if err := requireBlocking(stepAt(job, index), what); err != nil {
			return err
		}
	}
	strictStep := stepAt(job, strict)
	if err := requireBlocking(strictStep, "the strict-authority step"); err != nil {
		return err
	}
	script, _ := strictStep["run"].(string)
	for _, required := range []string{
		"jq -e '" + strictAuthorityProgram + "'",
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
		"job fail-open", "build skipped", "build fail-open", "run skipped", "run fail-open",
		"ancestry removed", "ancestry loosened", "checkout head", "second checkout", "dispatch checks out", "dispatch widened", "dispatch always", "dispatch elsewhere",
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
				step["run"] = strings.Replace(step["run"].(string), "(.compat // false) == false and ", "", 1)
			case "job fail-open":
				rehearsal["continue-on-error"] = true
			case "build skipped", "build fail-open", "run skipped", "run fail-open":
				name := "Build the signed candidate"
				if strings.HasPrefix(mutation, "run") {
					name = "Run the rehearsal"
				}
				index, _ := stepIndex(rehearsal, name)
				if strings.HasSuffix(mutation, "skipped") {
					stepAt(rehearsal, index)["if"] = "false"
				} else {
					stepAt(rehearsal, index)["continue-on-error"] = true
				}
			case "ancestry removed":
				rehearsal["steps"] = append(steps[:ancestry], steps[ancestry+1:]...)
			case "ancestry loosened":
				stepAt(rehearsal, ancestry)["run"] = `git merge-base --is-ancestor HEAD "origin/$GITHUB_REF_NAME" || true`
			case "checkout head":
				stepAt(rehearsal, ancestry-1)["with"].(map[string]any)["ref"] = "${{ github.sha }}"
			case "second checkout":
				second := map[string]any{"uses": "actions/checkout@v7", "with": map[string]any{"ref": "${{ github.sha }}"}}
				rehearsal["steps"] = append(append(append([]any{}, steps[:ancestry+1]...), second), steps[ancestry+1:]...)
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

// The predicate accepts both strict representations the chart accepts and
// refuses the compatibility profile and any incomplete pair.
func TestStrictAuthorityPredicate(t *testing.T) {
	ed := "ed25519-sha256:" + strings.Repeat("a", 64)
	ml := "mldsa65-sha256:" + strings.Repeat("b", 64)
	for _, tc := range []struct {
		name      string
		authority string
		strict    bool
	}{
		{"harness form", fmt.Sprintf(`{"compat": false, "keyIDs": [%q, %q]}`, ed, ml), true},
		{"chart form", fmt.Sprintf(`{"generation": 1, "required": ["ed25519", "mldsa65"], "keyIDs": [%q, %q]}`, ed, ml), true},
		{"compat profile", `{"compat": true}`, false},
		{"compat with keys", fmt.Sprintf(`{"compat": true, "keyIDs": [%q, %q]}`, ed, ml), false},
		{"no authority", `null`, false},
		{"Ed25519 only", fmt.Sprintf(`{"keyIDs": [%q]}`, ed), false},
		{"ML-DSA only", fmt.Sprintf(`{"required": ["mldsa65"], "keyIDs": [%q]}`, ml), false},
		{"wrong order", fmt.Sprintf(`{"keyIDs": [%q, %q]}`, ml, ed), false},
		{"generation zero", fmt.Sprintf(`{"generation": 0, "keyIDs": [%q, %q]}`, ed, ml), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "jq", "-e", strictAuthorityProgram)
			cmd.Stdin = strings.NewReader(`{"rollout": {"authority": ` + tc.authority + `}}`)
			err := cmd.Run()
			if (err == nil) != tc.strict {
				t.Fatalf("strict=%v, jq error %v", tc.strict, err)
			}
		})
	}
}
