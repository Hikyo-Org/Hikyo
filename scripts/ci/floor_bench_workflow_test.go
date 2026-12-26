package ci_test

import (
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

func TestReleaseFloorBenchPRUsesRequiredValidation(t *testing.T) {
	repoRoot := repositoryRoot(t)
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(repoRoot, path))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	var floor struct {
		On map[string]yaml.Node `yaml:"on"`
	}
	if err := yaml.Unmarshal(read(".github/workflows/floor-bench.yml"), &floor); err != nil {
		t.Fatal(err)
	}
	if _, ok := floor.On["workflow_call"]; !ok {
		t.Fatal("floor benchmark must remain reusable by required validation")
	}
	if len(floor.On) != 1 {
		t.Fatalf("floor measurements must have one reusable entrypoint without duplicate tag runs: %v", floor.On)
	}

	var validation mainValidationWorkflow
	if err := yaml.Unmarshal(read(".github/workflows/ci.yml"), &validation); err != nil {
		t.Fatal(err)
	}
	job := validation.Jobs["floor-bench"]
	if job.Uses != "./.github/workflows/floor-bench.yml" || !reflect.DeepEqual(workflowPlanJobs(job.If), []string{"floor-bench"}) {
		t.Fatalf("required validation must call the planned floor benchmark, got %+v", job)
	}
	if !reflect.DeepEqual(job.With, map[string]string{"revision": "${{ inputs.revision }}", "development": "${{ inputs.development }}"}) {
		t.Fatal("required floor measurement must inherit CI's validated immutable revision")
	}
	dependencies, err := workflowNeeds(job.Needs)
	if err != nil || !reflect.DeepEqual(dependencies, []string{"changes"}) {
		t.Fatalf("floor benchmark must depend on the change plan: %v, %v", dependencies, err)
	}
	dependencies, err = workflowNeeds(validation.Jobs["ci-required"].Needs)
	if err != nil || !slices.Contains(dependencies, "floor-bench") {
		t.Fatalf("required aggregate must include the floor benchmark: %v, %v", dependencies, err)
	}

	var jobRegistry registry
	if err := json.Unmarshal(read("scripts/ci/ci-job-registry.json"), &jobRegistry); err != nil {
		t.Fatal(err)
	}
	// Required wherever planned except merge groups (ci-coverage-cuts, cut 3).
	if rule := jobRegistry.Jobs["floor-bench"]; rule.RequiredGate != "planned-off-queue" || !reflect.DeepEqual(rule.PlanJobs, []string{"floor-bench"}) {
		t.Fatalf("floor benchmark must remain a planned required gate outside the queue, got %+v", rule)
	}

	classifier := exec.Command("sh", filepath.Join(repoRoot, "scripts/ci/classify-changed-paths.sh"), "--files")
	classifier.Dir = repoRoot
	classifier.Stdin = strings.NewReader(".github/workflows/floor-bench.yml\n")
	output, err := classifier.Output()
	if err != nil {
		t.Fatalf("classify floor workflow change: %v", err)
	}
	var plan map[string]bool
	if err := json.Unmarshal(output, &plan); err != nil {
		t.Fatalf("parse floor workflow change plan: %v", err)
	}
	if !plan["floor-bench"] {
		t.Fatal("a floor workflow change must select its required benchmark")
	}
	for _, job := range jobRegistry.PathClasses["full"] {
		if !plan[job] {
			t.Errorf("a workflow change must select the full validation plan, missing %s", job)
		}
	}
}

func TestReleaseFloorBenchImmutableSourceContract(t *testing.T) {
	read := func(name string) mainValidationWorkflow {
		t.Helper()
		got, _ := decodeWorkflow[mainValidationWorkflow](t, name)
		return got
	}
	floor := read("floor-bench.yml")
	var contract struct {
		Inputs map[string]struct {
			Required bool   `yaml:"required"`
			Type     string `yaml:"type"`
			Default  *bool  `yaml:"default"`
		} `yaml:"inputs"`
	}
	call := floor.On["workflow_call"]
	if err := call.Decode(&contract); err != nil {
		t.Fatal(err)
	}
	if len(contract.Inputs) != 2 || !contract.Inputs["revision"].Required || contract.Inputs["revision"].Type != "string" || contract.Inputs["development"].Required || contract.Inputs["development"].Type != "boolean" || contract.Inputs["development"].Default == nil || *contract.Inputs["development"].Default {
		t.Fatal("reusable floor proof requires an immutable revision and an optional boolean development input")
	}
	if !reflect.DeepEqual(read("release.yml").Jobs["floor-bench"].With, map[string]string{"revision": "${{ github.sha }}"}) {
		t.Fatal("stable release must measure its exact tag event SHA")
	}
	steps := floor.Jobs["measure"].Steps
	if len(steps) < 3 {
		t.Fatal("floor source guard must precede both checkout lanes")
	}
	guard := steps[0]
	expectedEnv := map[string]string{
		"SOURCE_REVISION":     "${{ inputs.revision }}",
		"DEVELOPMENT":         "${{ inputs.development || false }}",
		"TAG_DELETED":         "${{ github.event.deleted }}",
		"EVENT_REPOSITORY":    "${{ github.event.repository.full_name }}",
		"EVENT_REPOSITORY_ID": "${{ github.event.repository.id }}",
		"DEFAULT_BRANCH":      "${{ github.event.repository.default_branch }}",
		"MERGE_GROUP_SHA":     "${{ github.event.merge_group.head_sha }}",
	}
	if guard.Name != "Validate the immutable caller or tag revision" || guard.Run == "" || guard.If != "" || !reflect.DeepEqual(guard.Env, expectedEnv) {
		t.Fatal("floor guard must independently bind input to authenticated event metadata")
	}
	for index, expected := range []struct{ condition, revision string }{
		{"github.event_name != 'push'", "${{ inputs.revision }}"},
		{"github.event_name == 'push'", "${{ github.sha }}"},
	} {
		step := steps[index+1]
		if step.Uses != "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1" || step.If != expected.condition || step.With["ref"] != expected.revision || step.With["persist-credentials"] != "false" {
			t.Fatalf("floor checkout lane %d lost its immutable source contract", index)
		}
	}
	measured, uploaded := false, false
	for _, step := range steps[3:] {
		if strings.HasPrefix(step.Uses, "actions/checkout@") || strings.HasPrefix(step.Uses, "actions/cache@") || strings.HasPrefix(step.Uses, "actions/cache/save@") {
			t.Fatal("floor measurement must not change source or write a shared cache")
		}
		if strings.HasPrefix(step.Uses, "actions/setup-go@") && step.With["cache"] != "false" {
			t.Fatal("floor Go setup must remain cache free")
		}
		measured = measured || step.Run == `./scripts/bench/floor.sh "$RUNNER_TEMP/floor-bench"`
		if strings.HasPrefix(step.Uses, "actions/upload-artifact@") {
			uploaded = step.If == "always()" && step.With["name"] == "floor-bench-${{ inputs.revision || github.sha }}-${{ github.run_attempt }}" && step.With["retention-days"] == "90" && step.With["if-no-files-found"] == "error" && step.With["overwrite"] == ""
		}
	}
	if !measured || !uploaded {
		t.Fatal("full floor measurement and exact-source evidence must remain intact")
	}
	// Exercise the floor guard itself: the main validation guard is a separate script.
	for _, event := range []string{"pull_request", "merge_group", "workflow_dispatch", "schedule", "repository_dispatch", "push", "pull_request_target", "workflow_run"} {
		for _, ref := range []string{"refs/heads/main", "refs/heads/feature", "refs/tags/v1.2.3", "refs/tags/"} {
			for _, mutation := range []string{"valid", "wrong-revision", "missing-revision", "mutable-ref", "uppercase-sha", "invalid-tag-sha", "wrong-repository", "missing-repository-id", "wrong-base-repository", "wrong-base-id", "missing-head-repository", "missing-head-id", "missing-pr", "wrong-merge-sha", "same-repository-head"} {
				t.Run(event+"/"+ref+"/"+mutation, func(t *testing.T) {
					head, merge := strings.Repeat("a", 40), strings.Repeat("b", 40)
					source := merge
					env := map[string]string{"GITHUB_EVENT_NAME": event, "GITHUB_REF": ref, "GITHUB_SHA": merge, "GITHUB_REPOSITORY": "Hikyo-Org/Hikyo", "SOURCE_REVISION": source, "EVENT_REPOSITORY": "Hikyo-Org/Hikyo", "EVENT_REPOSITORY_ID": "10", "PR_BASE_SHA": strings.Repeat("d", 40), "MERGE_GROUP_SHA": merge}
					want := event == "merge_group" ||
						(ref == "refs/heads/main" && (event == "workflow_dispatch" || event == "schedule" || event == "repository_dispatch")) ||
						(event == "push" && ref == "refs/tags/v1.2.3")
					switch mutation {
					case "wrong-revision":
						env["SOURCE_REVISION"] = strings.Repeat("c", 40)
						want = false
					case "missing-revision":
						env["SOURCE_REVISION"] = ""
						want = event == "push" && ref == "refs/tags/v1.2.3"
					case "mutable-ref", "uppercase-sha":
						env["SOURCE_REVISION"] = "main"
						if mutation == "uppercase-sha" {
							env["SOURCE_REVISION"] = strings.Repeat("A", 40)
						}
						want = false
					case "invalid-tag-sha":
						env["GITHUB_SHA"] = strings.Repeat("B", 40)
						if event == "push" {
							env["SOURCE_REVISION"] = ""
						}
						want = false
					case "wrong-repository", "missing-repository-id":
						env["EVENT_REPOSITORY"] = "other/Hikyo"
						if mutation == "missing-repository-id" {
							env["EVENT_REPOSITORY"] = "Hikyo-Org/Hikyo"
							env["EVENT_REPOSITORY_ID"] = ""
						}
						want = false
					case "wrong-merge-sha":
						env["MERGE_GROUP_SHA"] = head
						want = want && event != "merge_group"
					}
					cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", guard.Run)
					cmd.Env = append(os.Environ(), "DEVELOPMENT=false")
					for key, value := range env {
						cmd.Env = append(cmd.Env, key+"="+value)
					}
					if output, err := cmd.CombinedOutput(); (err == nil) != want {
						t.Fatalf("floor source allowed=%v, want %v: %v %s", err == nil, want, err, output)
					}
				})
			}
		}
	}
}

// Merge groups run the protected base's checker and registry. While the base
// still gates floor-bench as "planned", ci-required adapts only a skipped
// merge-group floor-bench for it; a measured, failed or missing one, or any
// result under the current base, keeps the exact cut 3 rule.
func TestFloorBenchOffQueueTrustedBaseMigration(t *testing.T) {
	root := repositoryRoot(t)
	ci, _ := decodeWorkflow[mainValidationWorkflow](t, "ci.yml")
	gate := ""
	for _, step := range ci.Jobs["ci-required"].Steps {
		if step.Name == "Require every validation job" {
			gate = step.Run
		}
	}
	checker, err := os.ReadFile(filepath.Join(root, "scripts/ci/check-required-jobs.sh"))
	if err != nil || gate == "" {
		t.Fatalf("missing checker or required-job gate: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "scripts/ci/ci-job-registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	var current registry
	if err := json.Unmarshal(raw, &current); err != nil {
		t.Fatal(err)
	}
	encode := func(value any) []byte {
		t.Helper()
		data, err := json.Marshal(value, jsonwire.Stable)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	for _, baseKind := range []string{"current", "predates-off-queue"} {
		for _, scenario := range []string{"skipped", "measured", "failure", "missing", "docs-only"} {
			t.Run(baseKind+"/"+scenario, func(t *testing.T) {
				base := cloneRegistry(t, current)
				if baseKind == "predates-off-queue" {
					base.Jobs["floor-bench"] = jobRule{RequiredGate: "planned", PlanJobs: []string{"floor-bench"}}
				}
				plan := map[string]bool{}
				for _, key := range current.PathClasses["full"] {
					plan[key] = scenario != "docs-only" || key == "docs"
				}
				results := map[string]map[string]string{}
				for name, rule := range current.Jobs {
					if directGate(rule.RequiredGate) {
						results[name] = map[string]string{"result": expectedResult(rule, "merge_group", plan)}
					}
				}
				switch scenario {
				case "measured":
					results["floor-bench"]["result"] = "success"
				case "failure":
					results["floor-bench"]["result"] = "failure"
				case "missing":
					delete(results, "floor-bench")
				}
				work := t.TempDir()
				scriptDir := filepath.Join(work, "scripts", "ci")
				if err := os.MkdirAll(scriptDir, 0o755); err != nil {
					t.Fatal(err)
				}
				write := func(name string, data []byte) {
					t.Helper()
					if err := os.WriteFile(filepath.Join(scriptDir, name), data, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				git := func(args ...string) string {
					t.Helper()
					cmd := exec.CommandContext(t.Context(), "git", args...)
					cmd.Dir = work
					out, err := cmd.CombinedOutput()
					if err != nil {
						t.Fatalf("git %v: %v: %s", args, err, out)
					}
					return strings.TrimSpace(string(out))
				}
				write("check-required-jobs.sh", checker)
				write("ci-job-registry.json", encode(base))
				if scenario == "docs-only" {
					decision := encode(map[string]any{"mode": "docs", "plan": plan})
					write("plan-merge-group.sh", []byte("#!/bin/sh\nprintf '%s\\n' '"+string(decision)+"'\n"))
					write("classify-changed-paths.sh", []byte("#!/bin/sh\nexit 0\n"))
				}
				git("init", "--quiet")
				git("add", "scripts/ci")
				baseTree := git("write-tree")
				cmd := exec.CommandContext(t.Context(), "bash", "-e", "-o", "pipefail", "-c", gate)
				cmd.Dir = work
				cmd.Env = append(os.Environ(), "RUNNER_TEMP="+t.TempDir(), "GITHUB_EVENT_NAME=merge_group",
					"BASE_SHA="+baseTree, "NEEDS_JSON="+string(encode(results)), "PLAN_JSON="+string(encode(plan)))
				out, err := cmd.CombinedOutput()
				accept := scenario == "skipped" || scenario == "docs-only"
				if (err == nil) != accept {
					t.Fatalf("accepted %v want %v: %s", err == nil, accept, out)
				}
			})
		}
	}
}
