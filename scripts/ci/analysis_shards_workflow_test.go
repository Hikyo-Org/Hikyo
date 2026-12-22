package ci_test

import (
	"bytes"
	_ "embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

//go:embed testdata/analysis-shards-step-legacy.sh
var legacyShardPlanningFixture string

//go:embed testdata/analysis-shards-step-all.sh
var completeShardPlanningFixture string

var legacyShardPlanningRun = shardPlanningFixtureBody(legacyShardPlanningFixture)
var completeShardPlanningRun = shardPlanningFixtureBody(completeShardPlanningFixture)

// Standalone fixtures declare Bash for linting. Remove only that exact header
// so every byte of the embedded workflow body remains covered by comparisons.
func shardPlanningFixtureBody(fixture string) string {
	body, ok := strings.CutPrefix(fixture, "#!/usr/bin/env bash\n")
	if !ok {
		panic("shard planning fixture must declare Bash")
	}
	return body
}

// Scheduling changes may conserve the old inventory only through this exact,
// separately executed transformation. Other conditions, inputs and outputs
// remain covered by the original complete-job fingerprint.
func normalizeCompleteShardPlanning(job map[string]any) error {
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("analysis planner has no steps")
	}
	found := false
	for _, value := range steps {
		step, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("analysis planner has malformed steps")
		}
		if step["name"] != "Plan complete test, race, and fuzz shards" {
			continue
		}
		expected := map[string]any{
			"name": "Plan complete test, race, and fuzz shards", "id": "plan", "run": completeShardPlanningRun,
			"env": map[string]any{
				"BASE_SHA":   "${{ github.event.merge_group.base_sha }}",
				"EVENT_NAME": "${{ github.event_name }}",
			},
		}
		if found || !reflect.DeepEqual(step, expected) {
			return fmt.Errorf("analysis planner changed its approved complete-plan execution contract")
		}
		found = true
		step["run"] = legacyShardPlanningRun
	}
	if !found {
		return fmt.Errorf("complete shard planning step is missing")
	}
	return nil
}

// shardPlan is the bulk planner's output, decoded so plans compare by value
// rather than by serialization.
type shardPlan struct {
	RacePlan      [][]string `json:"race_plan"`
	FuzzPlan      [][]string `json:"fuzz_plan"`
	IsolationPlan [][]string `json:"isolation_plan"`
	RaceShards    []int      `json:"race_shards"`
	Shards        []int      `json:"shards"`
}

func TestCompleteShardWorkflowProvenanceAndMigration(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)
	workflow := readConsolidatedWorkflow(t, "ci")
	var script string
	for _, step := range workflow.Jobs["analysis_shards"].Steps {
		if step.Name == "Plan complete test, race, and fuzz shards" {
			script = step.Run
		}
	}
	if script != completeShardPlanningRun {
		t.Fatal("workflow must use the separately verified complete-plan protocol")
	}
	counts := map[string]string{}
	for _, name := range []string{"race_count", "shard_count"} {
		m := regexp.MustCompile(`(?m)^` + name + `=(\d+)$`).FindStringSubmatch(completeShardPlanningRun)
		if m == nil {
			t.Fatalf("planning step sets no %s", name)
		}
		counts[name] = m[1]
	}
	inventory := exec.Command("go", "list", "-json", "./...")
	inventory.Dir = root
	metadata, err := inventory.Output()
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(filepath.Join(root, "scripts/ci/analysis-shards-go/main.go"))
	if err != nil {
		t.Fatal(err)
	}
	const noCapability = `package main
import "os"
func main() { os.Exit(2) }
`
	const badBulk = `package main
import ("fmt"; "os")
func main() { if len(os.Args)==2 && os.Args[1]=="--supports-all-v1" { fmt.Println("analysis-shards-all-v1"); return }; os.Exit(2) }
`
	const malformedBulk = `package main
import ("fmt"; "os")
func main() { if len(os.Args)==2 && os.Args[1]=="--supports-all-v1" { fmt.Println("analysis-shards-all-v1"); return }; fmt.Println("{}") }
`
	// A well-formed plan with one shard per family is a stale shard count.
	const staleCount = `package main
import ("fmt"; "os")
func main() { if len(os.Args)==2 && os.Args[1]=="--supports-all-v1" { fmt.Println("analysis-shards-all-v1"); return }; fmt.Println("{\"fuzz_plan\":[[\"a\"]],\"isolation_plan\":[[\"a\"]],\"race_plan\":[[\"a\"]],\"race_shards\":[0],\"shards\":[0]}") }
`
	type workflowScenario struct {
		name, event, ref string
		source           []byte
		wantSuccess      bool
		wantCalls        int
	}
	// reference runs the trusted planner directly over the same inventory.
	reference := func(t *testing.T, work string, source []byte, goStub string) shardPlan {
		t.Helper()
		planner, sourcePath := filepath.Join(work, "reference-planner"), filepath.Join(work, "reference-planner.go")
		if err := os.WriteFile(sourcePath, source, 0600); err != nil {
			t.Fatal(err)
		}
		build := exec.CommandContext(t.Context(), "go", "build", "-o", planner, sourcePath)
		build.Dir = work
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build reference planner: %v\n%s", err, out)
		}
		command := exec.CommandContext(t.Context(), planner, "all", "--root", ".", "--race-shards", counts["race_count"], "--shards", counts["shard_count"])
		command.Dir = work
		command.Env = append(os.Environ(), "GO_BIN="+goStub, "PLANNER_CALLS="+filepath.Join(work, "reference-calls"), "PLANNER_INVENTORY="+filepath.Join(work, "inventory.json"))
		out, err := command.Output()
		if err != nil {
			t.Fatalf("reference planner: %v", err)
		}
		var plan shardPlan
		if err := json.Unmarshal(out, &plan); err != nil {
			t.Fatal(err)
		}
		return plan
	}
	runScenario := func(t *testing.T, scenario workflowScenario) {
		t.Helper()
		work := t.TempDir()
		trusted := filepath.Join(work, "trusted.go")
		output := filepath.Join(work, "outputs")
		marker := filepath.Join(work, "candidate-executed")
		calls := filepath.Join(work, "calls")
		inventoryPath := filepath.Join(work, "inventory.json")
		goStub := filepath.Join(work, "go-list")
		candidatePath := filepath.Join(work, "scripts/ci/analysis-shards-go/main.go")
		if err := os.MkdirAll(filepath.Dir(candidatePath), 0700); err != nil {
			t.Fatal(err)
		}
		candidate := []byte("package main\nimport \"os\"\nfunc main(){ os.WriteFile(os.Getenv(\"CANDIDATE_MARKER\"), []byte(\"executed\"), 0600); os.Exit(1) }\n")
		if scenario.event == "workflow_dispatch" || scenario.event == "push" {
			// The caller guard authenticates main or the canonical release tag,
			// and the release classifier verifies its peeled main ancestry.
			candidate = scenario.source
		}
		for path, contents := range map[string][]byte{
			trusted: scenario.source, inventoryPath: metadata, candidatePath: candidate,
			goStub: []byte("#!/bin/sh\nset -eu\ntest \"$*\" = 'list -json ./...'\nprintf 'list\\n' >>\"$PLANNER_CALLS\"\ncat \"$PLANNER_INVENTORY\"\n"),
		} {
			if err := os.WriteFile(path, contents, 0700); err != nil {
				t.Fatal(err)
			}
		}
		command := exec.Command("bash", "-c", "git() { test \"$1\" = show && test \"$2\" = \"$BASE_SHA:scripts/ci/analysis-shards-go/main.go\" && cat \"$TRUSTED_SOURCE\"; }\n"+script)
		command.Dir = work
		command.Env = append(os.Environ(), "EVENT_NAME="+scenario.event, "GITHUB_REF="+scenario.ref,
			"BASE_SHA="+strings.Repeat("a", 40), "RUNNER_TEMP="+work, "GITHUB_OUTPUT="+output,
			"TRUSTED_SOURCE="+trusted, "GO_BIN="+goStub, "PLANNER_CALLS="+calls,
			"PLANNER_INVENTORY="+inventoryPath, "CANDIDATE_MARKER="+marker)
		logs, runErr := command.CombinedOutput()
		if (runErr == nil) != scenario.wantSuccess {
			t.Fatalf("success=%t, error=%v\n%s", scenario.wantSuccess, runErr, logs)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatal("candidate planner code executed")
		}
		callBytes, err := os.ReadFile(calls)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if got := bytes.Count(callBytes, []byte("list\n")); got != scenario.wantCalls {
			t.Fatalf("package inventories=%d, want %d", got, scenario.wantCalls)
		}
		data, err := os.ReadFile(output)
		if !scenario.wantSuccess {
			if err == nil && len(data) != 0 {
				t.Fatal("refused planning wrote partial downstream outputs")
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		outputs := map[string]jsontext.Value{}
		for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			key, value, ok := strings.Cut(line, "=")
			if !ok || outputs[key] != nil || !jsontext.Value(value).IsValid() {
				t.Fatal("invalid or duplicate workflow output")
			}
			outputs[key] = jsontext.Value(value)
		}
		if len(outputs) != 5 {
			t.Fatal("workflow lost complete matrix outputs")
		}
		encoded, err := json.Marshal(outputs)
		if err != nil {
			t.Fatal(err)
		}
		var actual shardPlan
		if err := json.Unmarshal(encoded, &actual); err != nil {
			t.Fatal(err)
		}
		// The workflow must publish exactly what the trusted source plans.
		if want := reference(t, work, scenario.source, goStub); !reflect.DeepEqual(actual, want) {
			t.Fatal("workflow outputs differ from the trusted planner's own plan on the same inventory")
		}
		if want := counts["shard_count"]; fmt.Sprint(len(actual.IsolationPlan), len(actual.FuzzPlan)) != want+" "+want {
			t.Fatalf("workflow planned %d isolation and %d fuzz shards, want %s", len(actual.IsolationPlan), len(actual.FuzzPlan), want)
		}
	}
	for _, scenario := range []workflowScenario{
		{"trusted merge-group base", "merge_group", "", source, true, 1},
		{"trusted main", "workflow_dispatch", "refs/heads/main", source, true, 1},
		{"authenticated release tag", "push", "refs/tags/v1.2.3", source, true, 1},
		{"nonmain manual", "workflow_dispatch", "refs/heads/topic", source, false, 0},
		{"base planner without bulk capability fails closed", "merge_group", "", []byte(noCapability), false, 0},
		{"bulk error has no fallback", "merge_group", "", []byte(badBulk), false, 0},
		{"malformed bulk plan", "merge_group", "", []byte(malformedBulk), false, 0},
		{"stale shard count", "merge_group", "", []byte(staleCount), false, 0},
	} {
		t.Run(scenario.name, func(t *testing.T) { runScenario(t, scenario) })
	}
}
