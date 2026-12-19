package ci_test

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

//go:embed testdata/analysis-shards-step-legacy.sh
var legacyShardPlanningFixture string

//go:embed testdata/analysis-shards-step-all.sh
var completeShardPlanningFixture string

//go:embed testdata/analysis-shards-legacy.go.txt
var legacyShardPlannerSource string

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

func TestCompleteShardWorkflowProvenanceAndMigration(t *testing.T) {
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
	inventory := exec.Command("go", "list", "-json", "./...")
	inventory.Dir = root
	metadata, err := inventory.Output()
	if err != nil {
		t.Fatal(err)
	}
	newSource, err := os.ReadFile(filepath.Join(root, "scripts/ci/analysis-shards-go/main.go"))
	if err != nil {
		t.Fatal(err)
	}
	oldSource := []byte(legacyShardPlannerSource)
	if got := fmt.Sprintf("%x", sha256.Sum256(oldSource)); got != "1349c193de1ca689aa322bb71affdea4e287a972af38d0d5530a6978e22b2d3c" {
		t.Fatal("embedded trusted legacy source differs from the migration allowlist")
	}
	pinnedSource := withLegacyRaceWeights(t, newSource, oldSource)
	// Recalibration may also split more suites (#1746). The frozen planner,
	// given the current split set, decides which targets those suites hold,
	// so the code under test never defines its own reference.
	splitUnion := legacyRaceUnion(t, withCurrentRaceTargets(t, oldSource, newSource), metadata)
	const badBulk = `package main
import ("fmt"; "os")
func main() { if len(os.Args)==2 && os.Args[1]=="--supports-all-v1" { fmt.Println("analysis-shards-all-v1"); return }; os.Exit(2) }
`
	const malformedBulk = `package main
import ("fmt"; "os")
func main() { if len(os.Args)==2 && os.Args[1]=="--supports-all-v1" { fmt.Println("analysis-shards-all-v1"); return }; fmt.Println("{}") }
`
	type workflowScenario struct {
		name, event, ref string
		source           []byte
		wantSuccess      bool
		wantCalls        int
	}
	runScenario := func(t *testing.T, scenario workflowScenario) map[string]jsontext.Value {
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
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		actual := map[string]jsontext.Value{}
		for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			key, value, ok := strings.Cut(line, "=")
			if !ok || actual[key] != nil || !jsontext.Value(value).IsValid() {
				t.Fatal("invalid or duplicate workflow output")
			}
			actual[key] = jsontext.Value(value)
		}
		if len(actual) != 5 {
			t.Fatal("workflow lost complete matrix outputs")
		}
		return actual
	}
	// Build the immutable legacy reference even when -run selects only a bulk
	// subtest. A failed legacy execution must stop the parent comparison test.
	expected := runScenario(t, workflowScenario{
		name: "fixed legacy reference", event: "merge_group", source: oldSource,
		wantSuccess: true, wantCalls: 31,
	})
	for _, scenario := range []workflowScenario{
		{"known legacy base", "merge_group", "", oldSource, true, 31},
		{"new trusted base", "merge_group", "", pinnedSource, true, 1},
		{"trusted main", "workflow_dispatch", "refs/heads/main", pinnedSource, true, 1},
		{"authenticated release tag", "push", "refs/tags/v1.2.3", pinnedSource, true, 1},
		{"recalibrated trusted base", "merge_group", "", newSource, true, 1},
		{"recalibrated trusted main", "workflow_dispatch", "refs/heads/main", newSource, true, 1},
		{"nonmain manual", "workflow_dispatch", "refs/heads/topic", newSource, false, 0},
		{"unknown legacy source", "merge_group", "", append(append([]byte(nil), oldSource...), '\n'), false, 0},
		{"bulk error has no fallback", "merge_group", "", []byte(badBulk), false, 0},
		{"malformed bulk plan", "merge_group", "", []byte(malformedBulk), false, 0},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			actual := runScenario(t, scenario)
			if !scenario.wantSuccess {
				return
			}
			// Recalibrated weights move the real planner's race targets between
			// shards, so it must cover the same targets and match every other
			// output. Weight-pinned sources may move them too: split suites now
			// scale by every weighted entry, so legacy weights for tests this
			// tree no longer has change the shares by design (#1746). The legacy
			// source itself must match exactly.
			if bytes.Equal(scenario.source, newSource) || bytes.Equal(scenario.source, pinnedSource) {
				want := raceTargetUnion(t, expected["race_plan"])
				if bytes.Equal(scenario.source, newSource) {
					want = splitUnion
				}
				if !reflect.DeepEqual(raceTargetUnion(t, actual["race_plan"]), want) {
					t.Fatal("legacy and bulk race plans cover different targets on the same candidate inventory")
				}
				actual["race_plan"] = expected["race_plan"]
				// Weighted isolation shards move tests between shards too (#1957),
				// but must still run exactly the legacy hash plan's tests.
				if !reflect.DeepEqual(isolationUnion(t, actual["isolation_plan"]), isolationUnion(t, expected["isolation_plan"])) {
					t.Fatal("legacy and bulk isolation plans cover different tests on the same candidate inventory")
				}
				actual["isolation_plan"] = expected["isolation_plan"]
			}
			if !reflect.DeepEqual(actual, expected) {
				t.Fatal("legacy and bulk outputs differ on the same candidate inventory")
			}
		})
	}
}

// isolationUnion lists every test an isolation plan runs, sorted, one entry per
// occurrence, so duplicates and omissions both change the result.
func isolationUnion(t *testing.T, plan jsontext.Value) []string {
	t.Helper()
	var shards [][]string
	if err := json.Unmarshal(plan, &shards); err != nil {
		t.Fatal(err)
	}
	var union []string
	for _, shard := range shards {
		union = append(union, shard...)
	}
	sort.Strings(union)
	return union
}

// raceTargetUnion lists every package and filtered target a race plan runs, one
// entry per occurrence, so duplicates and omissions both change the result.
func raceTargetUnion(t *testing.T, plan jsontext.Value) []string {
	t.Helper()
	var shards [][]string
	if err := json.Unmarshal(plan, &shards); err != nil {
		t.Fatal(err)
	}
	var union []string
	for _, shard := range shards {
		for _, line := range shard {
			pkg, filter, split := strings.Cut(line, "\t")
			if !split {
				union = append(union, pkg)
				continue
			}
			names, ok := strings.CutPrefix(filter, "^(")
			names, closed := strings.CutSuffix(names, ")$")
			if !ok || !closed {
				t.Fatalf("malformed race filter %q", line)
			}
			for _, name := range strings.Split(names, "|") {
				union = append(union, pkg+"\t"+name)
			}
		}
	}
	sort.Strings(union)
	return union
}

// withCurrentRaceTargets gives the frozen planner the current planner's split
// suites, keeping its own discovery and placement code.
func withCurrentRaceTargets(t *testing.T, legacy, current []byte) []byte {
	t.Helper()
	pattern := regexp.MustCompile(`(?s)\nvar raceTargetSeconds = map\[string\]map\[string\]float64\{\n.*?\n\}\n`)
	table := pattern.FindAll(current, -1)
	if len(table) != 1 || len(pattern.FindAll(legacy, -1)) != 1 {
		t.Fatal("race target table must occur once in each planner")
	}
	return pattern.ReplaceAllLiteral(legacy, table[0])
}

// legacyRaceUnion runs a legacy-protocol planner over the candidate inventory
// for every race shard the workflow plans and returns its race-target union.
func legacyRaceUnion(t *testing.T, source, inventory []byte) []string {
	t.Helper()
	count := regexp.MustCompile(`(?m)^race_count=(\d+)$`).FindStringSubmatch(completeShardPlanningRun)
	if count == nil {
		t.Fatal("planning step sets no race_count")
	}
	work := t.TempDir()
	planner, sourcePath, inventoryPath, goStub := filepath.Join(work, "planner"), filepath.Join(work, "planner.go"), filepath.Join(work, "inventory.json"), filepath.Join(work, "go-list")
	for path, contents := range map[string][]byte{
		sourcePath: source, inventoryPath: inventory,
		goStub: []byte("#!/bin/sh\nset -eu\ntest \"$*\" = 'list -json ./...'\ncat \"$PLANNER_INVENTORY\"\n"),
	} {
		if err := os.WriteFile(path, contents, 0700); err != nil {
			t.Fatal(err)
		}
	}
	build := exec.CommandContext(t.Context(), "go", "build", "-o", planner, sourcePath)
	build.Dir = work
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build reference planner: %v\n%s", err, out)
	}
	shards, err := strconv.Atoi(count[1])
	if err != nil {
		t.Fatal(err)
	}
	var plan [][]string
	for shard := range shards {
		command := exec.CommandContext(t.Context(), planner, "race", "--root", ".", "--shard", fmt.Sprint(shard), "--shards", count[1])
		command.Dir = work
		command.Env = append(os.Environ(), "GO_BIN="+goStub, "PLANNER_INVENTORY="+inventoryPath)
		out, err := command.Output()
		if err != nil {
			t.Fatalf("reference planner shard %d: %v", shard, err)
		}
		plan = append(plan, strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"))
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	return raceTargetUnion(t, encoded)
}

// withLegacyRaceWeights splices the frozen planner's race weight tables into
// the current planner and disables the invocation budget, so the bulk protocol
// must reproduce the legacy race placement byte for byte on any inventory.
func withLegacyRaceWeights(t *testing.T, current, legacy []byte) []byte {
	t.Helper()
	for _, table := range []string{
		`(?s)\nvar racePackageSeconds = map\[string\]float64\{\n.*?\n\}\n`,
		`(?s)\nvar raceTargetSeconds = map\[string\]map\[string\]float64\{\n.*?\n\}\n`,
	} {
		pattern := regexp.MustCompile(table)
		frozen := pattern.FindAll(legacy, -1)
		if len(frozen) != 1 || len(pattern.FindAll(current, -1)) != 1 {
			t.Fatalf("race weight table %s must occur once in each planner", table)
		}
		current = pattern.ReplaceAllLiteral(current, frozen[0])
	}
	budget := regexp.MustCompile(`(?m)^const raceInvocationBudgetSeconds = .*$`)
	if len(budget.FindAll(current, -1)) != 1 {
		t.Fatal("race invocation budget constant must occur once in the planner")
	}
	return budget.ReplaceAllLiteral(current, []byte("const raceInvocationBudgetSeconds = 1e300"))
}
