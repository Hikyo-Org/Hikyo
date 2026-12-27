package ci_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// moduleDownloadReusePath is all of the Go module cache that the Actions entries archive: the
// extracted tree is rebuilt from it on first use, which makes the entry about 44% smaller.
const moduleDownloadReusePath = "~/go/pkg/mod/cache/download"

// releaseSnapshotRunsOn is the one reviewed runs-on of release-snapshot: its publishing runs stay
// GitHub-hosted (docs/development/ci.md, "Blacksmith runners").
const releaseSnapshotRunsOn = "${{ (github.event_name == 'workflow_dispatch' || github.event_name == 'schedule' || github.event_name == 'repository_dispatch') && github.ref == 'refs/heads/main' && 'ubuntu-latest' || github.run_attempt == 1 && needs.changes.outputs.linux || 'ubuntu-latest' }}"

// populateModuleReuseInline is the frozen run text of test_core's "Populate shared Go module cache"
// step. It moved into scripts/ci/populate-go-module-cache.sh so the two go-mod-v2 writers share it;
// the normaliser below requires the reviewed one-line call and restores this text for hashing.
const populateModuleReuseInline = "go mod download\ntool_module_dir=\"$RUNNER_TEMP/go-tool-modules\"\nmkdir -p \"$tool_module_dir\"\ncd \"$tool_module_dir\"\ngo mod init ci-tools\nwhile IFS= read -r module; do\n  go mod edit -require=\"$module\"\ndone < \"$GITHUB_WORKSPACE/scripts/ci/go-tool-modules.txt\"\ngo mod download all\n"

type coverageBaseline struct {
	Version int               `json:"inventory_version"`
	Source  string            `json:"source_commit"`
	Domains []string          `json:"full_domains"`
	Jobs    map[string]string `json:"jobs"`
}

// Fingerprint complete execution configuration, including job conditions,
// dependencies, matrices, fail-open settings, and every step input/environment.
// Only the changed source guard/aggregate are excluded. Exact base
// plumbing is normalized below; its runtime trust is covered independently.
func coverageDigests(raw []byte, candidate bool) (map[string]string, error) {
	var workflow struct {
		Jobs map[string]map[string]any `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		return nil, err
	}
	digests := make(map[string]string)
	for name, job := range workflow.Jobs {
		if name == "changes" { // classifier/full-plan policy has separate mutation tests
			continue
		}
		if steps, exists := job["steps"].([]any); exists {
			kept := make([]any, 0, len(steps))
			for _, value := range steps {
				step, ok := value.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("%s has malformed step configuration", name)
				}
				if step["name"] == "Validate the immutable caller revision" || step["name"] == "Require every validation job" {
					continue
				}
				if candidate {
					// Merge groups are now the only event with a trusted base; the
					// frozen digests still hold the earlier selector.
					allowed := map[string]string{
						"analysis_shards": "Plan complete test, race, and fuzz shards",
						"race_shard":      "Race detector (all packages except the isolation suite)",
					}
					if step["name"] == allowed[name] {
						if env, ok := step["env"].(map[string]any); ok && env["BASE_SHA"] == "${{ github.event.merge_group.base_sha }}" {
							env["BASE_SHA"] = "${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha }}"
						}
					}
				}
				kept = append(kept, step)
			}
			job["steps"] = kept
		}
		encoded, err := json.Marshal(job, jsonwire.Stable)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(encoded)
		digests[name] = hex.EncodeToString(digest[:])
	}
	return digests, nil
}

func requireBaselineCoverage(raw []byte, baseline coverageBaseline) error {
	// Main 48087bde06fd28546dfbca9bfb5b7c16f5b13002 (#884) added this
	// mandatory demo gate. Require its complete configuration first, then omit
	// only that exact additive step when comparing the unchanged e4 inventory.
	// Replacing the old hashes would conceal an unrelated execution reduction.
	var workflow struct {
		Jobs map[string]map[string]any `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		return err
	}
	// Before any normalizer deletes a step: see requireModuleOriginsPlacement.
	if err := requireModuleOriginsPlacement(workflow.Jobs["supply-chain-checks"]); err != nil {
		return err
	}
	// The explicit dev caller propagates a source-authority boolean only. Keep
	// the frozen full-suite inventory and all measurement steps unchanged.
	floorWith, ok := workflow.Jobs["floor-bench"]["with"].(map[string]any)
	if !ok || floorWith["development"] != "${{ inputs.development }}" {
		return fmt.Errorf("floor benchmark lost exact development source binding")
	}
	delete(floorWith, "development")
	// Cut 3 of docs/adr/ci-coverage-cuts.md moves the floor off the merge queue
	// only; every other caller still measures it where planned. Require exactly
	// that condition, then restore the frozen one for hashing.
	if workflow.Jobs["floor-bench"]["if"] != "${{ fromJSON(needs.changes.outputs.plan)['floor-bench'] && github.event_name != 'merge_group' }}" {
		return fmt.Errorf("floor benchmark may skip only the merge queue")
	}
	workflow.Jobs["floor-bench"]["if"] = "${{ fromJSON(needs.changes.outputs.plan)['floor-bench'] }}"
	// Dev runner headroom only delays jobs. Every shard still runs, and other
	// callers stay uncapped, so the frozen execution inventory is unchanged.
	for name, limit := range map[string]string{"web": "6", "isolation_shard": "3", "race_shard": "7"} {
		strategy, ok := workflow.Jobs[name]["strategy"].(map[string]any)
		if !ok || strategy["max-parallel"] != "${{ inputs.development && "+limit+" || 256 }}" {
			return fmt.Errorf("%s lost its dev-only runner headroom", name)
		}
		delete(strategy, "max-parallel")
	}
	// Cut 8 of docs/adr/ci-coverage-cuts.md: a merge group that plans no full race
	// still races the packages its change can affect.
	const narrowedRace = "${{ fromJSON(needs.changes.outputs.plan).race || needs.changes.outputs.race_packages != '' }}"
	if workflow.Jobs["race_shard"]["if"] != narrowedRace {
		return fmt.Errorf("race_shard must run for the full race plan and for the affected packages")
	}
	workflow.Jobs["race_shard"]["if"] = "${{ fromJSON(needs.changes.outputs.plan).race }}"
	if err := normalizeDevRaceDispatch(workflow.Jobs["race_shard"]); err != nil {
		return err
	}
	// The Blacksmith watchdog reruns a rescued run in full, which uploads every artifact name again;
	// overwrite keeps that from failing the moved jobs. It changes no execution: require it, then drop it.
	for _, name := range []string{"race_shard", "release-snapshot", "web"} {
		steps, ok := workflow.Jobs[name]["steps"].([]any)
		if !ok {
			return fmt.Errorf("%s job is missing; its artifact uploads must set overwrite: true", name)
		}
		for _, value := range steps {
			step, _ := value.(map[string]any)
			if uses, _ := step["uses"].(string); !strings.HasPrefix(uses, "actions/upload-artifact@") {
				continue
			}
			with, _ := step["with"].(map[string]any)
			if with == nil || with["overwrite"] != true {
				return fmt.Errorf("%s artifact upload must set overwrite: true for full reruns", name)
			}
			// The flow log check below owns that upload's overwrite, which predates the watchdog.
			if with["path"] != "web/e2e/.runs/pinned.log" {
				delete(with, "overwrite")
			}
		}
	}
	if err := normalizeRetiredDCOStep(workflow.Jobs["preflight"]); err != nil {
		return err
	}
	if err := normalizeSelfConfigReportAddition(workflow.Jobs["preflight"]); err != nil {
		return err
	}
	if err := normalizeRetiredGateFixtureNames(workflow.Jobs["supply-chain-checks"]); err != nil {
		return err
	}
	if err := normalizeRetiredForkGateFixture(workflow.Jobs["supply-chain-checks"]); err != nil {
		return err
	}
	if err := normalizeCompleteShardPlanning(workflow.Jobs["analysis_shards"]); err != nil {
		return err
	}
	if err := normalizeSecurityAdditions(workflow.Jobs); err != nil {
		return err
	}
	if err := normalizeImpactAdditions(workflow.Jobs); err != nil {
		return err
	}
	if err := normalizeMailFixtureAddition(workflow.Jobs); err != nil {
		return err
	}
	if err := normalizeDynamicRenewalFixture(workflow.Jobs["isolation_shard"]); err != nil {
		return err
	}
	if err := normalizeOldPostgresFixture(workflow.Jobs); err != nil {
		return err
	}
	if err := normalizeFlociEmulatorAddition(workflow.Jobs["isolation_shard"]); err != nil {
		return err
	}
	if err := normalizeIsolationDeadline(workflow.Jobs["isolation_shard"]); err != nil {
		return err
	}
	if err := normalizeRaceTimingsCheck(workflow.Jobs["race_shard"]); err != nil {
		return err
	}
	if err := normalizeSharedRaceReuse(workflow.Jobs["race_shard"]); err != nil {
		return err
	}
	if err := normalizeGoReuseDiskPreparation(workflow.Jobs); err != nil {
		return err
	}
	if err := normalizePlainPassTestReuse(workflow.Jobs["race_shard"]); err != nil {
		return err
	}
	if err := normalizeReleaseSnapshotReuseRemoval(workflow.Jobs["release-snapshot"]); err != nil {
		return err
	}
	if err := normalizeAWSSandboxShellcheck(workflow.Jobs["lint"]); err != nil {
		return err
	}
	if err := normalizePinnedToolReuse(workflow.Jobs); err != nil {
		return err
	}
	if err := normalizeSnapshotConcurrency(workflow.Jobs["release-snapshot"]); err != nil {
		return err
	}
	if err := normalizeKindLanes(workflow.Jobs["k8s-e2e"]); err != nil {
		return err
	}
	if err := normalizeTestCoreSerial(workflow.Jobs); err != nil {
		return err
	}
	if err := normalizeGitOpsFixtureAddition(workflow.Jobs["supply-chain-checks"]); err != nil {
		return err
	}
	if err := normalizeModuleOriginsAddition(workflow.Jobs["supply-chain-checks"]); err != nil {
		return err
	}
	if err := normalizeWindowsAppTestsAddition(workflow.Jobs["scan-xplat"]); err != nil {
		return err
	}
	if err := normalizeWindowsVetAddition(workflow.Jobs["scan-xplat"]); err != nil {
		return err
	}
	if err := restoreMacOSLeg(workflow.Jobs["scan-xplat"]); err != nil {
		return err
	}
	// The feedback fixtures execute the real documentation checker. Pin its
	// owner runtime before the fixtures, and normalize only this exact addition.
	expectedNode := map[string]any{
		"name": "Select pinned Node for feedback fixtures",
		"uses": "actions/setup-node@949feb2413d6458794dcd2491c4babbbce0c15c1",
		"with": map[string]any{"node-version-file": ".nvmrc"},
	}
	// #1046 adds mandatory trusted-release fixtures. Require their complete
	// unconditional, fail-closed setup and execution before omitting this exact
	// addition from the unchanged historical execution inventory.
	expectedRelease := map[string]any{
		"name": "Trusted release admission contract fixtures",
		"run": "python3 -m venv \"$RUNNER_TEMP/release-admission-checks\"\n" +
			"\"$RUNNER_TEMP/release-admission-checks/bin/pip\" install -r scripts/ci/release-admission/requirements.txt\n" +
			"\"$RUNNER_TEMP/release-admission-checks/bin/python\" -B scripts/ci/release-admission/run_checks.py --unit\n",
	}
	lintSteps, ok := workflow.Jobs["lint"]["steps"].([]any)
	if !ok {
		return fmt.Errorf("lint lost feedback fixture tooling")
	}
	keptLint := make([]any, 0, len(lintSteps))
	pinnedNode := false
	trustedRelease := false
	for _, value := range lintSteps {
		step, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("lint has malformed step configuration")
		}
		if step["name"] == expectedNode["name"] {
			if pinnedNode || !reflect.DeepEqual(step, expectedNode) {
				return fmt.Errorf("feedback fixtures require exactly one unconditional pinned Node setup")
			}
			pinnedNode = true
		} else if step["name"] == expectedRelease["name"] {
			if trustedRelease || !reflect.DeepEqual(step, expectedRelease) {
				return fmt.Errorf("trusted release fixtures require exactly one unconditional fail-closed setup and execution step")
			}
			trustedRelease = true
		} else {
			if step["name"] == "Fast feedback refusal and deadline fixtures" && !pinnedNode {
				return fmt.Errorf("pinned Node must precede feedback fixture execution")
			}
			keptLint = append(keptLint, step)
		}
	}
	if !pinnedNode {
		return fmt.Errorf("feedback fixtures lost pinned Node setup")
	}
	if !trustedRelease {
		return fmt.Errorf("lint lost mandatory trusted release admission contract fixtures")
	}
	workflow.Jobs["lint"]["steps"] = keptLint
	// PR886 moves the same five-package benchmark smoke into required core
	// validation, reusing its compiled packages. It is additive to this frozen
	// inventory, and must not become skipped, fail-open, narrowed, or duplicated.
	additions := map[string]map[string]any{
		// PR883 transfers all feedback supervisor/refusal fixtures from fast
		// feedback into full validation. Require the exact unconditional step.
		"lint": {
			"name": "Fast feedback refusal and deadline fixtures",
			"run":  "bash scripts/ci/fast-feedback_test.sh",
		},
		// #1902 keeps the flow instances' server logs from a failed leg. Unlike the
		// traces and flow-log names, this step is not in the frozen baseline: it is
		// required exactly as written (including the per-attempt name) and removed
		// before hashing, so the baseline hash does not depend on it.
		"web": {
			"name": "Upload e2e server logs", "if": "failure()",
			"uses": "actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9",
			"with": map[string]any{
				"name": "e2e-server-logs-${{ matrix.project }}-${{ matrix.group }}-${{ github.run_attempt }}",
				"path": "web/test-results/server-*.log", "if-no-files-found": "warn",
				"retention-days": 7,
			},
		},
		"storybook": {
			"name": "Static demo accounts and interactions", "working-directory": "web",
			"run": "pnpm run build:demo\npnpm run test:demo\n",
		},
		"test_core": {
			"name": "Exercise every benchmark once",
			"run":  "go test -run '^$' -bench . -benchtime=1x ./internal/crypto/ ./internal/dotenv/ ./internal/scanning/ ./internal/server/ ./internal/service/",
		},
		// #1037 adds the external receiver rehearsal. Require the exact
		// unconditional command without replacing the historical job digest.
		"supply-chain-checks": {
			"name": "Independent audit receiver rehearsal",
			"run":  "python3 -I -B -m unittest discover -s scripts/ops/audit-collector -p 'test_*.py'",
		},
		// Cut 7 of docs/adr/ci-coverage-cuts.md: the gate repeats the queue plan,
		// whose promotion proof is a Go program. The step runs no repository code.
		"ci-required": {
			"name": "Install Go for the queue planner", "if": "github.event_name == 'merge_group'",
			"uses": "actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e",
			"with": map[string]any{"go-version-file": "go.mod", "cache": false},
		},
		// Cut 8: the repeated plan also runs `go list` for the package selector. The job
		// name ends at the space, so one job can require two steps.
		"ci-required modules": {
			"name": "Restore the Go module cache for the queue planner", "if": "github.event_name == 'merge_group'",
			"uses": "actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9",
			"with": map[string]any{
				"path":         "~/go/pkg/mod/cache/download",
				"key":          "go-mod-v2-${{ runner.os }}-${{ hashFiles('go.mod', 'go.sum', 'scripts/ci/go-tool-modules.txt') }}",
				"restore-keys": "go-mod-v2-${{ runner.os }}-",
			},
		},
	}
	for key, expected := range additions {
		jobName, _, _ := strings.Cut(key, " ")
		steps, ok := workflow.Jobs[jobName]["steps"].([]any)
		if !ok {
			return fmt.Errorf("%s lost mandatory additive validation", jobName)
		}
		kept := make([]any, 0, len(steps))
		found := 0
		for _, value := range steps {
			step, ok := value.(map[string]any)
			if !ok {
				return fmt.Errorf("%s has malformed step configuration", jobName)
			}
			if step["name"] == expected["name"] {
				if !reflect.DeepEqual(step, expected) {
					return fmt.Errorf("%s additive validation lost its exact fail-closed configuration", jobName)
				}
				found++
			} else {
				kept = append(kept, step)
			}
		}
		if found != 1 {
			return fmt.Errorf("%s requires exactly one mandatory additive validation step, got %d", jobName, found)
		}
		workflow.Jobs[jobName]["steps"] = kept
	}
	// The Actions cache budget (docs/development/ci.md) moved two cache settings; neither changes what
	// a job runs. Require the reviewed form, then restore the frozen one for hashing:
	//   - every module cache step archives ~/go/pkg/mod/cache/download only, never the whole tree;
	//   - the k8s-e2e job compiles without DWARF (a job-level GOFLAGS) and keys its build cache with
	//     the nodwarf marker.
	for name, job := range workflow.Jobs {
		steps, _ := job["steps"].([]any)
		for _, value := range steps {
			step, ok := value.(map[string]any)
			if !ok {
				return fmt.Errorf("%s has malformed step configuration", name)
			}
			with, _ := step["with"].(map[string]any)
			switch with["path"] {
			case "~/go/pkg/mod":
				return fmt.Errorf("%s archives the whole module tree; only the download cache is archived", name)
			case moduleDownloadReusePath:
				with["path"] = "~/go/pkg/mod"
			}
		}
	}
	// #1954 names the failure traces per run attempt so a re-run leg's upload cannot
	// collide with the first attempt's. Require the reviewed name, then restore the frozen one.
	tracesName := "playwright-traces-${{ matrix.project }}-${{ matrix.group }}"
	traces := 0
	webSteps, _ := workflow.Jobs["web"]["steps"].([]any)
	for _, value := range webSteps {
		step, _ := value.(map[string]any)
		with, _ := step["with"].(map[string]any)
		if with["path"] != "web/test-results/" {
			continue
		}
		traces++
		if with["name"] != tracesName+"-${{ github.run_attempt }}" {
			return fmt.Errorf("web traces upload must be named per run attempt: %v", with["name"])
		}
		with["name"] = tracesName
	}
	if traces != 1 {
		return fmt.Errorf("web requires exactly one Playwright traces upload, got %d", traces)
	}
	// The flow run log is uploaded with overwrite so a re-run replaces it; the
	// closure job merges exactly the matrix's legs (scripts/ci/merge-flow-logs.sh).
	// Require both, then restore the frozen upload and merge step.
	flowName := "flow-log-${{ matrix.project }}-${{ matrix.group }}"
	flows := 0
	for _, value := range webSteps {
		step, _ := value.(map[string]any)
		with, _ := step["with"].(map[string]any)
		if with["path"] != "web/e2e/.runs/pinned.log" {
			continue
		}
		flows++
		if with["name"] != flowName || with["overwrite"] != true {
			return fmt.Errorf("web flow log upload must overwrite its per-leg artifact: %v", with)
		}
		delete(with, "overwrite")
	}
	if flows != 1 {
		return fmt.Errorf("web requires exactly one flow log upload, got %d", flows)
	}
	mergeRun := flowLogMergeRun()
	merges := 0
	closureSteps, _ := workflow.Jobs["web-closure"]["steps"].([]any)
	for _, value := range closureSteps {
		step, _ := value.(map[string]any)
		if step["name"] != "Merge run logs" {
			continue
		}
		merges++
		if step["run"] != mergeRun {
			return fmt.Errorf("web-closure must merge each leg's latest flow log: %v", step["run"])
		}
		step["run"] = `cat flow-logs/flow-log-*/pinned.log > "$GITHUB_WORKSPACE/merged-pinned.log"`
	}
	if merges != 1 {
		return fmt.Errorf("web-closure requires exactly one flow log merge step, got %d", merges)
	}
	if err := normalizeRaceCoveredCorePool(workflow.Jobs["test_core"]); err != nil {
		return err
	}
	if core, ok := workflow.Jobs["test_core"]; ok {
		populate := 0
		for _, value := range core["steps"].([]any) {
			step, _ := value.(map[string]any)
			if step["name"] != "Populate shared Go module cache" {
				continue
			}
			populate++
			if !reflect.DeepEqual(step, map[string]any{"name": "Populate shared Go module cache", "run": "./scripts/ci/populate-go-module-cache.sh"}) {
				return fmt.Errorf("test_core must populate the module cache with exactly the shared script, unconditionally")
			}
			step["run"] = populateModuleReuseInline
		}
		if populate != 1 {
			return fmt.Errorf("test_core must have exactly one module cache populate step, got %d", populate)
		}
	}
	if k8s, ok := workflow.Jobs["k8s-e2e"]; ok {
		if !reflect.DeepEqual(k8s["env"], map[string]any{"GOFLAGS": "-gcflags=all=-dwarf=false"}) {
			return fmt.Errorf("k8s-e2e must compile without DWARF")
		}
		delete(k8s, "env")
		for _, value := range k8s["steps"].([]any) {
			step, _ := value.(map[string]any)
			if with, _ := step["with"].(map[string]any); with != nil {
				if key, _ := with["key"].(string); strings.HasPrefix(key, "go-k8s-e2e-v2-") {
					if !strings.HasSuffix(key, "-nodwarf") {
						return fmt.Errorf("k8s-e2e build cache key must carry the nodwarf marker")
					}
					with["key"] = strings.TrimSuffix(key, "-nodwarf")
				}
			}
		}
	}
	// The slowest jobs take their runner from the changes job (docs/development/ci.md, "Blacksmith
	// runners"); where a job runs does not change what it runs. Require the reviewed form, then restore
	// ubuntu-latest for hashing.
	for _, name := range []string{"isolation_shard", "k8s-e2e", "race_shard", "release-snapshot", "test_core", "web"} {
		job, ok := workflow.Jobs[name]
		want := "${{ github.run_attempt == 1 && needs.changes.outputs.linux || 'ubuntu-latest' }}"
		if name == "release-snapshot" {
			want = releaseSnapshotRunsOn
		}
		if !ok || job["runs-on"] != want {
			return fmt.Errorf("%s must take its runner from the changes job", name)
		}
		job["runs-on"] = "ubuntu-latest"
		// These two jobs had no timeout in the baseline; the bound added with the paid runners is
		// a reviewed addition, so require it and drop it before hashing.
		if name == "release-snapshot" || name == "test_core" {
			reviewed := map[string]string{"release-snapshot": "40", "test_core": "45"}[name]
			if v, has := job["timeout-minutes"]; !has || fmt.Sprint(v) != reviewed {
				return fmt.Errorf("%s must declare timeout-minutes %s", name, reviewed)
			}
			delete(job, "timeout-minutes")
		}
	}
	// Accept only the reviewed action runtime upgrades, then restore their
	// frozen pins for hashing. Every other step setting remains fingerprinted.
	actionPins := map[string][2]string{
		"actions/upload-artifact@":   {"cf430e030ddbb5b0abf93d22962f4752f3646cd9", "ea165f8d65b6e75b540449e92b4886f43607fa02"},
		"actions/download-artifact@": {"9000827ccba6bdab643e8b6fd33ac0654aef8333", "3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c"},
		"actions/setup-node@":        {"949feb2413d6458794dcd2491c4babbbce0c15c1", "2028fbc5c25fe9cf00d9f06a71cc4710d4507903"},
	}
	for name, job := range workflow.Jobs {
		steps, _ := job["steps"].([]any)
		for _, value := range steps {
			step, ok := value.(map[string]any)
			if !ok {
				return fmt.Errorf("%s has malformed step configuration", name)
			}
			uses, _ := step["uses"].(string)
			for prefix, pins := range actionPins {
				if strings.HasPrefix(uses, prefix) {
					if uses != prefix+pins[0] {
						return fmt.Errorf("%s requires the reviewed action pin: %s", name, uses)
					}
					step["uses"] = prefix + pins[1]
				}
			}
		}
	}
	normalized, err := yaml.Marshal(workflow)
	if err != nil {
		return err
	}
	actual, err := coverageDigests(normalized, true)
	if err != nil {
		return err
	}
	for name, expected := range baseline.Jobs {
		if actual[name] != expected {
			return fmt.Errorf("%s no longer conserves baseline execution configuration and checks", name)
		}
	}
	return nil
}

// ci.yml no longer runs on pull_request, where this step's condition was the only
// way it ran, so no ci-merge-group/ci-dev/ci-main job lost it. Queue and dev
// admission still enforce DCO. Restore exactly that step for the frozen digest.
func normalizeRetiredDCOStep(job map[string]any) error {
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("preflight has malformed steps")
	}
	for _, value := range steps {
		if step, ok := value.(map[string]any); ok && step["name"] == frozenDCOStep["name"] {
			return fmt.Errorf("preflight must not regain the pull_request-only DCO step")
		}
	}
	job["steps"] = append(steps, frozenDCOStep)
	return nil
}

// Three named tests pinned the deleted ci-candidate and ci-pr-gate workflows.
// Only those names leave the -run list; the frozen digest keeps the earlier text.
func normalizeRetiredGateFixtureNames(job map[string]any) error {
	const (
		prefix  = "go test -count=1 ./scripts/ci/pr-gate\ngo test -count=1 ./scripts/ci -run "
		current = prefix + `'^(TestRequiredJobCannotSkipOnPullRequests|TestMergeGroupWorkflowRetainsRequiredValidation|TestPullRequestTargetCannotReachValidationGraph)$'` + "\n"
		frozen  = prefix + `'^(TestPRGateWorkflowTrust|TestRequiredJobCannotSkipOnPullRequests|TestPRValidationWorkflowAdmission|TestGateReconciliationWorkflowTrust|TestMergeGroupWorkflowRetainsRequiredValidation|TestPullRequestTargetCannotReachValidationGraph)$'` + "\n"
	)
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("supply-chain-checks has malformed steps")
	}
	for _, value := range steps {
		if step, ok := value.(map[string]any); ok && step["name"] == "Completion-driven PR gate and workflow trust fixtures" {
			if step["run"] != current {
				return fmt.Errorf("supply-chain-checks changed its gate and workflow trust fixtures")
			}
			step["run"] = frozen
			return nil
		}
	}
	return fmt.Errorf("supply-chain-checks lost its gate and workflow trust fixtures")
}

// The reconciliation script served only the deleted ci-fork, ci-control and
// ci-gate-reconcile workflows. Restore its fixture step for the frozen digest.
func normalizeRetiredForkGateFixture(job map[string]any) error {
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("supply-chain-checks has malformed steps")
	}
	frozen := map[string]any{"name": "Fork gate reconciliation fixture", "run": "./scripts/ci/reconcile-fork-gate_test.sh"}
	at := -1
	for i, value := range steps {
		step, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("supply-chain-checks has malformed step configuration")
		}
		switch step["name"] {
		case frozen["name"]:
			return fmt.Errorf("supply-chain-checks must not regain the retired fork gate fixture")
		case "Completion-driven PR gate and workflow trust fixtures":
			at = i
		}
	}
	if at < 0 {
		return fmt.Errorf("supply-chain-checks lost its gate and workflow trust fixtures")
	}
	job["steps"] = slices.Insert(steps, at, any(frozen))
	return nil
}

var frozenDCOStep = map[string]any{
	"name": "Require DCO sign-off on every PR commit",
	"if":   "${{ !cancelled() && (github.event_name == 'pull_request' || github.event_name == 'pull_request_target') }}",
	"env": map[string]any{
		"BASE_SHA":  "${{ github.event.pull_request.base.sha }}",
		"HEAD_SHA":  "${{ github.event.pull_request.head.sha }}",
		"PR_AUTHOR": "${{ github.event.pull_request.user.login }}",
	},
	"run": "trusted_dco=\"$RUNNER_TEMP/check-dco.sh\"\n" +
		"git show \"$BASE_SHA:scripts/ci/check-dco.sh\" >\"$trusted_dco\"\n" +
		"chmod +x \"$trusted_dco\"\n" +
		"if [ \"$PR_AUTHOR\" = \"dependabot[bot]\" ]; then\n" +
		"  export DCO_EXEMPT_AUTHOR='dependabot[bot] <49699333+dependabot[bot]@users.noreply.github.com>'\n" +
		"fi\n" +
		"\"$trusted_dco\" \"$BASE_SHA\" \"$HEAD_SHA\"\n",
}

// The race build cache moved from one restore/save pair per shard to a single
// shared cache that only ci-race-cache.yml writes. Require exactly the shared
// restore step and no cache writer in race_shard, then rewrite the job to the
// frozen per-shard shape so any other race_shard change still moves its digest.
func normalizeSharedRaceReuse(job map[string]any) error {
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("race_shard lost its steps")
	}
	sharedRestore := map[string]any{
		"name": "Restore race Go cache",
		"uses": reuseRestoreAction,
		"with": map[string]any{
			"path":         "~/.cache/go-build",
			"key":          sharedRaceReuseKey,
			"restore-keys": sharedRaceReuseRestoreKeys,
		},
	}
	frozenRestore := map[string]any{
		"name": "Restore race Go cache",
		"id":   "race-go-cache",
		"uses": reuseRestoreAction,
		"with": map[string]any{
			"path":         "~/.cache/go-build",
			"key":          "go-race-v2-shard-${{ matrix.shard }}-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-${{ hashFiles('go.mod', 'go.sum') }}-${{ hashFiles('scripts/ci/analysis-shards-go/main.go') }}",
			"restore-keys": "go-race-v2-shard-${{ matrix.shard }}-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-",
		},
	}
	frozenSave := map[string]any{
		"name": "Save race Go cache (trusted main validation only)",
		"if":   "success() && steps.race-go-cache.outputs.cache-hit != 'true' && (github.event_name == 'workflow_dispatch' || github.event_name == 'schedule' || github.event_name == 'repository_dispatch') && github.ref == 'refs/heads/main'",
		"uses": reuseSaveAction,
		"with": map[string]any{
			"path": "~/.cache/go-build",
			"key":  "${{ steps.race-go-cache.outputs.cache-primary-key }}",
		},
	}
	restored, anchored := 0, 0
	normalized := make([]any, 0, len(steps)+1)
	for _, value := range steps {
		step, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("race_shard has malformed step configuration")
		}
		if uses, _ := step["uses"].(string); strings.HasPrefix(uses, "actions/cache/save@") || strings.HasPrefix(uses, "actions/cache@") {
			return fmt.Errorf("race_shard must not write the race cache; ci-race-cache.yml is its only writer")
		}
		if step["name"] == "Restore race Go cache" {
			if !reflect.DeepEqual(step, sharedRestore) {
				return fmt.Errorf("race_shard must restore exactly the shared race cache")
			}
			restored++
			normalized = append(normalized, frozenRestore)
			continue
		}
		normalized = append(normalized, step)
		if step["name"] == "Upload race target timings" {
			anchored++
			normalized = append(normalized, frozenSave)
		}
	}
	if restored != 1 || anchored != 1 {
		return fmt.Errorf("race_shard requires exactly one shared cache restore after one timings upload, got %d and %d", restored, anchored)
	}
	job["steps"] = normalized
	return nil
}

// plainPassTestReuseRestore is the exact step the race shard adds for the
// non-race pass that reruns the SQLite tests its merge-group race run skipped:
// a read-only restore of the shared go-test-v2 entry, in merge groups only
// because full race runs have no plain pass. Its disk preparation is checked by
// normalizeGoReuseDiskPreparation.
var plainPassTestReuseRestore = map[string]any{
	"name": "Restore shared test Go cache for the plain SQLite pass",
	"if":   "github.event_name == 'merge_group'",
	"uses": reuseRestoreAction,
	"with": map[string]any{
		"path":         "~/.cache/go-build",
		"key":          "go-test-v2-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-${{ hashFiles('go.mod', 'go.sum', 'scripts/ci/go-tool-modules.txt') }}",
		"restore-keys": "go-test-v2-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-\n",
	},
}

// normalizePlainPassTestReuse removes exactly the go-test-v2 restore directly
// after the race cache restore, once disk preparation has been normalized. It
// only speeds up the plain pass's build; any other form is refused.
func normalizePlainPassTestReuse(job map[string]any) error {
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("race_shard lost its steps")
	}
	for i, value := range steps {
		if step, _ := value.(map[string]any); step != nil && step["name"] == "Restore race Go cache" {
			if i+1 >= len(steps) || !reflect.DeepEqual(steps[i+1], plainPassTestReuseRestore) {
				return fmt.Errorf("race_shard must restore exactly the shared test cache directly after the race cache")
			}
			job["steps"] = append(append([]any{}, steps[:i+1]...), steps[i+2:]...)
			return nil
		}
	}
	return fmt.Errorf("race_shard lost its race cache restore")
}

func mutatePlainPassTestReuse(j map[string]map[string]any, mutate func(map[string]any)) {
	for _, value := range j["race_shard"]["steps"].([]any) {
		if step := value.(map[string]any); step["name"] == plainPassTestReuseRestore["name"] {
			mutate(step)
		}
	}
}

func readCoverageBaseline(t *testing.T) (coverageBaseline, []byte) {
	t.Helper()
	root := repositoryRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "scripts/ci/testdata/full-suite-baseline.json"))
	if err != nil {
		t.Fatal(err)
	}
	var baseline coverageBaseline
	if err = json.Unmarshal(data, &baseline); err != nil {
		t.Fatal(err)
	}
	if baseline.Version != 2 || baseline.Source != "e4bf44e5ce66237f58f81bdb965c2e548a6285a1" {
		t.Fatal("coverage inventory lost its measured pre-split source or execution schema")
	}
	raw, err := os.ReadFile(filepath.Join(root, ".github/workflows/ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return baseline, raw
}

func TestFullValidationConservesBaselineCoverage(t *testing.T) {
	baseline, raw := readCoverageBaseline(t)
	var registry struct {
		Classes map[string][]string `json:"path_classes"`
	}
	data, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci/ci-job-registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &registry); err != nil {
		t.Fatal(err)
	}
	// The desktop domain (#1215) left full validation on 2026-11-25; the baseline
	// domains are exactly what remains.
	if !reflect.DeepEqual(registry.Classes["full"], baseline.Domains) {
		t.Fatal("full validation must preserve all baseline validation domains")
	}
	if err = requireBaselineCoverage(raw, baseline); err != nil {
		t.Fatal(err)
	}
}

func TestTrustedReleaseFixtureCoverageAdditionIsExact(t *testing.T) {
	baseline, original := readCoverageBaseline(t)
	for _, mutation := range []string{
		"unmutated", "removed", "duplicated", "renamed", "skipped", "conditional",
		"fail-open step", "fail-open command", "missing setup", "missing pinned install",
		"unpinned install", "runner Python", "missing unit mode", "narrowed checks",
		"duplicated command", "setup after install", "changed environment", "changed directory",
		"skipped job", "fail-open job", "removed baseline check",
	} {
		t.Run(mutation, func(t *testing.T) {
			var workflow struct {
				Jobs map[string]map[string]any `yaml:"jobs"`
			}
			if err := yaml.Unmarshal(original, &workflow); err != nil {
				t.Fatal(err)
			}
			job := workflow.Jobs["lint"]
			steps := job["steps"].([]any)
			index := -1
			for i, value := range steps {
				if value.(map[string]any)["name"] == "Trusted release admission contract fixtures" {
					if index != -1 {
						t.Fatal("fixture owner is duplicated")
					}
					index = i
				}
			}
			if index == -1 {
				t.Fatal("fixture owner is missing")
			}
			step := steps[index].(map[string]any)
			run := step["run"].(string)
			lines := strings.Split(strings.TrimSuffix(run, "\n"), "\n")
			if len(lines) != 3 {
				t.Fatal("expected setup, pinned install, and unit execution")
			}
			switch mutation {
			case "unmutated":
			case "removed":
				job["steps"] = append(steps[:index], steps[index+1:]...)
			case "duplicated":
				job["steps"] = append(steps, step)
			case "renamed":
				step["name"] = "Renamed release fixtures"
			case "skipped":
				step["if"] = "false"
			case "conditional":
				step["if"] = "github.event_name == 'pull_request'"
			case "fail-open step":
				step["continue-on-error"] = true
			case "fail-open command":
				step["run"] = strings.TrimSuffix(run, "\n") + " || true\n"
			case "missing setup":
				step["run"] = strings.Join(lines[1:], "\n") + "\n"
			case "missing pinned install":
				step["run"] = lines[0] + "\n" + lines[2] + "\n"
			case "unpinned install":
				step["run"] = strings.Replace(run, "-r scripts/ci/release-admission/requirements.txt", "PyYAML jsonschema cryptography", 1)
			case "runner Python":
				step["run"] = strings.Replace(run, `"$RUNNER_TEMP/release-admission-checks/bin/python"`, "python3", 1)
			case "missing unit mode":
				step["run"] = strings.Replace(run, " --unit", "", 1)
			case "narrowed checks":
				step["run"] = strings.Replace(run, "run_checks.py --unit", "test_trusted_source.py", 1)
			case "duplicated command":
				step["run"] = run + lines[2] + "\n"
			case "setup after install":
				step["run"] = lines[1] + "\n" + lines[0] + "\n" + lines[2] + "\n"
			case "changed environment":
				step["env"] = map[string]any{"PYTHONPATH": "untrusted"}
			case "changed directory":
				step["working-directory"] = "scripts/ci/release-admission"
			case "skipped job":
				job["if"] = "false"
			case "fail-open job":
				job["continue-on-error"] = true
			case "removed baseline check":
				for i, value := range steps {
					if value.(map[string]any)["name"] == "Actionlint" {
						job["steps"] = append(steps[:i], steps[i+1:]...)
						break
					}
				}
			default:
				t.Fatal("unknown mutation")
			}
			raw, err := yaml.Marshal(workflow)
			if err != nil {
				t.Fatal(err)
			}
			err = requireBaselineCoverage(raw, baseline)
			if mutation == "unmutated" {
				if err != nil {
					t.Fatalf("exact mandatory addition must conserve baseline: %v", err)
				}
			} else if err == nil {
				t.Fatal("release fixture mutation escaped the frozen execution inventory")
			}
		})
	}
}

func TestCoverageInventoryRejectsExecutionReductions(t *testing.T) {
	t.Parallel()
	baseline, original := readCoverageBaseline(t)
	if err := requireBaselineCoverage(original, baseline); err != nil {
		t.Fatalf("unmutated workflow must conserve baseline coverage: %v", err)
	}
	for name, mutation := range map[string]func(map[string]map[string]any){
		"narrow complete shard counts": func(j map[string]map[string]any) {
			mutateShardPlanningStep(j, "run", replaceShardPlanningRunText("race_count=19", "race_count=6"))
		},
		"use candidate planner": func(j map[string]map[string]any) {
			mutateShardPlanningStep(j, "run", replaceShardPlanningRunText("git show \"$BASE_SHA:scripts/ci/analysis-shards-go/main.go\"", "git show \"HEAD:scripts/ci/analysis-shards-go/main.go\""))
		},
		"module cache archives the whole tree": func(j map[string]map[string]any) {
			for _, step := range j["supply-chain-checks"]["steps"].([]any) {
				if with, _ := step.(map[string]any)["with"].(map[string]any); with["path"] == moduleDownloadReusePath {
					with["path"] = "~/go/pkg/mod"
				}
			}
		},
		"k8s-e2e compiles with DWARF": func(j map[string]map[string]any) { delete(j["k8s-e2e"], "env") },
		"module cache populate is conditional": func(j map[string]map[string]any) {
			for _, step := range j["test_core"]["steps"].([]any) {
				if s := step.(map[string]any); s["name"] == "Populate shared Go module cache" {
					s["if"] = "false"
				}
			}
		},
		"module cache populate is a private copy": func(j map[string]map[string]any) {
			for _, step := range j["test_core"]["steps"].([]any) {
				if s := step.(map[string]any); s["name"] == "Populate shared Go module cache" {
					s["run"] = "go mod download\n"
				}
			}
		},
		"k8s-e2e build cache loses the marker": func(j map[string]map[string]any) {
			for _, step := range j["k8s-e2e"]["steps"].([]any) {
				if with, _ := step.(map[string]any)["with"].(map[string]any); with != nil {
					if key, _ := with["key"].(string); strings.HasPrefix(key, "go-k8s-e2e-v2-") {
						with["key"] = strings.TrimSuffix(key, "-nodwarf")
					}
				}
			}
		},
		"fail open complete planning": func(j map[string]map[string]any) { mutateShardPlanningStep(j, "continue-on-error", true) },
		"skip complete planning":      func(j map[string]map[string]any) { mutateShardPlanningStep(j, "if", "false") },
		"queue gate loses PR metadata permission": func(j map[string]map[string]any) {
			delete(j["ci-required"]["permissions"].(map[string]any), "pull-requests")
		},
		"queue gate gains PR writes": func(j map[string]map[string]any) {
			j["ci-required"]["permissions"].(map[string]any)["pull-requests"] = "write"
		},
		"skip impact fixtures": func(j map[string]map[string]any) {
			for _, step := range j["supply-chain-checks"]["steps"].([]any) {
				s := step.(map[string]any)
				if s["name"] == "Staged impact CI fixtures" {
					s["if"] = "false"
				}
			}
		},
		"narrow impact fixtures": func(j map[string]map[string]any) {
			for _, step := range j["supply-chain-checks"]["steps"].([]any) {
				s := step.(map[string]any)
				if s["name"] == "Staged impact CI fixtures" {
					s["run"] = "true"
				}
			}
		},
		"remove source artifact job": func(j map[string]map[string]any) {
			delete(j, "source-artifact-security")
		},
		"fail open source artifact job": func(j map[string]map[string]any) {
			j["source-artifact-security"]["continue-on-error"] = true
		},
		"source artifact job skips app build": func(j map[string]map[string]any) {
			j["source-artifact-security"]["needs"] = []any{"changes"}
		},
		"source artifact job changes plan": func(j map[string]map[string]any) {
			j["source-artifact-security"]["if"] = "${{ fromJSON(needs.changes.outputs.plan).web }}"
		},
		"source artifact job loses caller guard": func(j map[string]map[string]any) {
			j["source-artifact-security"]["steps"] = j["source-artifact-security"]["steps"].([]any)[1:]
		},
		"source artifact job is not required": func(j map[string]map[string]any) {
			needs := j["ci-required"]["needs"].([]any)
			for i, need := range needs {
				if need == "source-artifact-security" {
					j["ci-required"]["needs"] = append(needs[:i], needs[i+1:]...)
					return
				}
			}
		},
		"source artifact evidence uploads on failure": func(j map[string]map[string]any) {
			steps := j["source-artifact-security"]["steps"].([]any)
			steps[len(steps)-1].(map[string]any)["if"] = "always()"
		},
		"source artifact cleanup skips failure": func(j map[string]map[string]any) {
			steps := j["source-artifact-security"]["steps"].([]any)
			steps[len(steps)-2].(map[string]any)["if"] = "success()"
		},
		"increase original web Go timeout": func(j map[string]map[string]any) {
			j["web-go"]["timeout-minutes"] = 30
		},
		"remove fixture Node pin": func(j map[string]map[string]any) {
			steps := j["lint"]["steps"].([]any)
			for i, value := range steps {
				if value.(map[string]any)["name"] == "Select pinned Node for feedback fixtures" {
					j["lint"]["steps"] = append(steps[:i], steps[i+1:]...)
					return
				}
			}
		},
		"skip fixture Node pin":           func(j map[string]map[string]any) { mutateFeedbackNodeStep(j, "if", "false") },
		"fail open fixture Node pin":      func(j map[string]map[string]any) { mutateFeedbackNodeStep(j, "continue-on-error", true) },
		"unversioned fixture Node action": func(j map[string]map[string]any) { mutateFeedbackNodeStep(j, "uses", "actions/setup-node@v6") },
		"runner-default fixture Node": func(j map[string]map[string]any) {
			mutateFeedbackNodeStep(j, "with", map[string]any{"node-version": "latest"})
		},
		"fixture Node pin too late": func(j map[string]map[string]any) {
			steps := j["lint"]["steps"].([]any)
			for i, value := range steps {
				if value.(map[string]any)["name"] == "Select pinned Node for feedback fixtures" {
					steps[i], steps[i+1] = steps[i+1], steps[i]
					return
				}
			}
		},
		"remove feedback fixtures": func(j map[string]map[string]any) {
			steps := j["lint"]["steps"].([]any)
			for i, value := range steps {
				if value.(map[string]any)["name"] == "Fast feedback refusal and deadline fixtures" {
					j["lint"]["steps"] = append(steps[:i], steps[i+1:]...)
					return
				}
			}
		},
		"skip the narrowed race": func(j map[string]map[string]any) {
			j["race_shard"]["if"] = "${{ fromJSON(needs.changes.outputs.plan).race }}"
		},
		"race only the narrowed list": func(j map[string]map[string]any) {
			j["race_shard"]["if"] = "${{ needs.changes.outputs.race_packages != '' }}"
		},
		"cap race beyond dev runs":    func(j map[string]map[string]any) { j["race_shard"]["strategy"].(map[string]any)["max-parallel"] = 7 },
		"skip feedback fixtures":      func(j map[string]map[string]any) { mutateFeedbackFixtureStep(j, "if", "false") },
		"fail open feedback fixtures": func(j map[string]map[string]any) { mutateFeedbackFixtureStep(j, "continue-on-error", true) },
		"drop supervisor fixtures":    func(j map[string]map[string]any) { mutateFeedbackFixtureStep(j, "run", "true") },
		"remove serial core job":      func(j map[string]map[string]any) { delete(j, "test_core_serial") },
		"skip serial core job":        func(j map[string]map[string]any) { j["test_core_serial"]["if"] = "false" },
		"fail open serial core job":   func(j map[string]map[string]any) { j["test_core_serial"]["continue-on-error"] = true },
		"serial core is not required": func(j map[string]map[string]any) { removeNeed(j["ci-required"], "test_core_serial") },
		"serial core loses caller guard": func(j map[string]map[string]any) {
			j["test_core_serial"]["steps"] = j["test_core_serial"]["steps"].([]any)[1:]
		},
		"serial core step fails open": func(j map[string]map[string]any) { mutateSerialCoreStep(j, "continue-on-error", true) },
		"serial core step is skipped": func(j map[string]map[string]any) { mutateSerialCoreStep(j, "if", "false") },
		"serial core step replaced by pool mode (drops app and lint, runs pool twice)": func(j map[string]map[string]any) {
			mutateSerialCoreStep(j, "run", "./scripts/ci/test-core-packages.sh pool")
		},
		"skip floor bench everywhere": func(j map[string]map[string]any) { j["floor-bench"]["if"] = "false" },
		"skip floor bench on dev pushes": func(j map[string]map[string]any) {
			j["floor-bench"]["if"] = "${{ fromJSON(needs.changes.outputs.plan)['floor-bench'] && !inputs.development }}"
		},
		"skip core pool everywhere": func(j map[string]map[string]any) { mutateCorePoolStep(j, "if", "false") },
		"skip core pool on dev pushes too": func(j map[string]map[string]any) {
			mutateCorePoolStep(j, "if", "${{ !fromJSON(needs.changes.outputs.plan).race }}")
		},
		"fail open core pool": func(j map[string]map[string]any) { mutateCorePoolStep(j, "continue-on-error", true) },
		"skip core package fixture": func(j map[string]map[string]any) {
			for _, value := range j["test_core"]["steps"].([]any) {
				if step := value.(map[string]any); step["name"] == "Core package selection fixture" {
					step["if"] = "${{ github.event_name != 'merge_group' }}"
				}
			}
		},
		"serial lanes drop lint with race": func(j map[string]map[string]any) {
			j["test_core_serial"]["strategy"].(map[string]any)["matrix"].(map[string]any)["lane"] = `${{ fromJSON(github.event_name == 'merge_group' && (fromJSON(needs.changes.outputs.plan).race && '[]' || '["app","packaged","lint"]') || '["serial"]') }}`
		},
		"skip job":      func(j map[string]map[string]any) { j["test_core"]["if"] = "false" },
		"job fail open": func(j map[string]map[string]any) { j["test_core"]["continue-on-error"] = true },
		"narrow platform matrix": func(j map[string]map[string]any) {
			j["scan-xplat"]["strategy"] = map[string]any{"matrix": map[string]any{"os": []any{"ubuntu-latest"}}}
		},
		"remove dependency":     func(j map[string]map[string]any) { j["test_core"]["needs"] = []any{} },
		"change reusable input": func(j map[string]map[string]any) { j["floor-bench"]["with"].(map[string]any)["revision"] = "HEAD" },
		"narrow step environment": func(j map[string]map[string]any) {
			for _, value := range j["race_shard"]["steps"].([]any) {
				step := value.(map[string]any)
				if step["name"] == "Race detector (all packages except the isolation suite)" {
					step["env"].(map[string]any)["RACE_SHARD"] = "0"
				}
			}
		},
		"race cache restore reads a per-shard key": func(j map[string]map[string]any) {
			mutateRaceReuseRestore(j, "key", "go-race-v2-shard-${{ matrix.shard }}-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-${{ hashFiles('go.mod', 'go.sum') }}")
		},
		"race cache restore ignores go.sum": func(j map[string]map[string]any) {
			mutateRaceReuseRestore(j, "key", strings.Replace(sharedRaceReuseKey, "'go.mod', 'go.sum'", "'go.mod'", 1))
		},
		"race cache restore prefix widens": func(j map[string]map[string]any) {
			mutateRaceReuseRestore(j, "restore-keys", "go-race-v2-")
		},
		"race cache restore reads another path": func(j map[string]map[string]any) {
			mutateRaceReuseRestore(j, "path", "~/go/pkg/mod")
		},
		"plain-pass test cache reads another key": func(j map[string]map[string]any) {
			mutatePlainPassTestReuse(j, func(step map[string]any) { step["with"].(map[string]any)["key"] = "go-race-v2-plain" })
		},
		"plain-pass test cache restore becomes a save": func(j map[string]map[string]any) {
			mutatePlainPassTestReuse(j, func(step map[string]any) {
				step["uses"] = strings.Replace(step["uses"].(string), "actions/cache/restore@", "actions/cache@", 1)
			})
		},
		"plain-pass test cache restore is disabled": func(j map[string]map[string]any) {
			mutatePlainPassTestReuse(j, func(step map[string]any) { step["if"] = "false" })
		},
		"plain-pass test cache restore skips merge groups": func(j map[string]map[string]any) {
			mutatePlainPassTestReuse(j, func(step map[string]any) { step["if"] = "github.event_name != 'merge_group'" })
		},
		"plain-pass test cache restore runs outside merge groups too": func(j map[string]map[string]any) {
			mutatePlainPassTestReuse(j, func(step map[string]any) { delete(step, "if") })
		},
		"plain-pass test cache restore moves before the race cache": func(j map[string]map[string]any) {
			// Move the plain-pass restore with its disk step directly before the
			// race restore: the disk rule still holds, so only the adjacency check
			// can refuse it.
			var moved, rest []any
			for _, value := range j["race_shard"]["steps"].([]any) {
				if name := value.(map[string]any)["name"]; name == plainPassTestReuseRestore["name"] || name == goReuseDiskStep {
					moved = append(moved, value)
				} else {
					rest = append(rest, value)
				}
			}
			for i, value := range rest {
				if value.(map[string]any)["name"] == "Restore race Go cache" {
					j["race_shard"]["steps"] = append(append(append([]any{}, rest[:i]...), moved...), rest[i:]...)
					return
				}
			}
		},
		"race cache restore is removed": func(j map[string]map[string]any) {
			steps := j["race_shard"]["steps"].([]any)
			for i, value := range steps {
				if value.(map[string]any)["name"] == "Restore race Go cache" {
					j["race_shard"]["steps"] = append(steps[:i], steps[i+1:]...)
					return
				}
			}
		},
		"race cache restore is skipped": func(j map[string]map[string]any) {
			for _, value := range j["race_shard"]["steps"].([]any) {
				if step := value.(map[string]any); step["name"] == "Restore race Go cache" {
					step["if"] = "false"
				}
			}
		},
		"race shard re-adds a cache save": func(j map[string]map[string]any) {
			steps := j["race_shard"]["steps"].([]any)
			j["race_shard"]["steps"] = append(steps, map[string]any{
				"name": "Save race Go cache (trusted main validation only)",
				"uses": reuseSaveAction,
				"with": map[string]any{"path": "~/.cache/go-build", "key": sharedRaceReuseKey},
			})
		},
		"race shard writes the cache with the combined action": func(j map[string]map[string]any) {
			steps := j["race_shard"]["steps"].([]any)
			j["race_shard"]["steps"] = append(steps, map[string]any{
				"uses": "actions/cache@55cc8345863c7cc4c66a329aec7e433d2d1c52a9",
				"with": map[string]any{"path": "~/.cache/go-build", "key": sharedRaceReuseKey},
			})
		},
		"remove race detector": func(j map[string]map[string]any) {
			steps := j["race_shard"]["steps"].([]any)
			for i, value := range steps {
				if value.(map[string]any)["name"] == "Race detector (all packages except the isolation suite)" {
					j["race_shard"]["steps"] = append(steps[:i], steps[i+1:]...)
					return
				}
			}
		},
		"skip race detector": func(j map[string]map[string]any) {
			for _, value := range j["race_shard"]["steps"].([]any) {
				if step := value.(map[string]any); step["name"] == "Race detector (all packages except the isolation suite)" {
					step["if"] = "false"
				}
			}
		},
		"step fail open": func(j map[string]map[string]any) {
			j["test_core"]["steps"].([]any)[1].(map[string]any)["continue-on-error"] = true
		},
		"disable step": func(j map[string]map[string]any) {
			j["test_core"]["steps"].([]any)[1].(map[string]any)["if"] = "false"
		},
		"change action input": func(j map[string]map[string]any) {
			j["test_core"]["steps"].([]any)[1].(map[string]any)["with"].(map[string]any)["ref"] = "HEAD"
		},
		"remove upstream demo gate": func(j map[string]map[string]any) {
			steps := j["storybook"]["steps"].([]any)
			for i, value := range steps {
				if value.(map[string]any)["name"] == "Static demo accounts and interactions" {
					j["storybook"]["steps"] = append(steps[:i], steps[i+1:]...)
					return
				}
			}
		},
		"remove benchmark smoke": func(j map[string]map[string]any) {
			steps := j["test_core"]["steps"].([]any)
			for i, value := range steps {
				if value.(map[string]any)["name"] == "Exercise every benchmark once" {
					j["test_core"]["steps"] = append(steps[:i], steps[i+1:]...)
					return
				}
			}
		},
		"skip benchmark smoke":      func(j map[string]map[string]any) { mutateBenchmarkStep(j, "if", "false") },
		"fail open benchmark smoke": func(j map[string]map[string]any) { mutateBenchmarkStep(j, "continue-on-error", true) },
		"narrow benchmark smoke": func(j map[string]map[string]any) {
			mutateBenchmarkStep(j, "run", "go test -run '^$' -bench . -benchtime=1x ./internal/crypto/")
		},
		"skip upstream demo gate":      func(j map[string]map[string]any) { mutateDemoStep(j, "if", "false") },
		"fail open upstream demo gate": func(j map[string]map[string]any) { mutateDemoStep(j, "continue-on-error", true) },
		"remove demo browser tests":    func(j map[string]map[string]any) { mutateDemoStep(j, "run", "pnpm run build:demo\n") },
		// Another normalizer deletes this fixture, so only the as-written order catches these.
		"candidate fixture between setup-go and module origin check": func(j map[string]map[string]any) {
			moveFixtureBeforeModuleOrigins(j, 0)
		},
		"candidate fixture before setup-go": func(j map[string]map[string]any) {
			moveFixtureBeforeModuleOrigins(j, 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			var workflow struct {
				Jobs map[string]map[string]any `yaml:"jobs"`
			}
			if err := yaml.Unmarshal(original, &workflow); err != nil {
				t.Fatal(err)
			}
			mutation(workflow.Jobs)
			raw, err := yaml.Marshal(workflow)
			if err != nil {
				t.Fatal(err)
			}
			if err := requireBaselineCoverage(raw, baseline); err == nil {
				t.Fatal("coverage reduction escaped the frozen execution inventory")
			}
		})
	}
}

func TestCoverageInventoryRejectsArtifactTransferChanges(t *testing.T) {
	baseline, original := readCoverageBaseline(t)
	upload := "actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9"
	download := "actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333"
	for _, fixture := range []struct {
		name, before, after string
	}{
		{"mutable upload", upload, "actions/upload-artifact@v7"},
		{"mutable download", download, "actions/download-artifact@v8"},
		{"old upload runtime", upload, "actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02"},
		{"old download runtime", download, "actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c"},
		{"fail-open upload", upload, upload + "\n        continue-on-error: true"},
		{"missing files ignored", "if-no-files-found: error", "if-no-files-found: ignore"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			if !strings.Contains(string(original), fixture.before) {
				t.Fatal("artifact transfer mutation target missing")
			}
			raw := []byte(strings.Replace(string(original), fixture.before, fixture.after, 1))
			if err := requireBaselineCoverage(raw, baseline); err == nil {
				t.Fatal("artifact transfer change escaped the frozen execution inventory")
			}
		})
	}
}

func replaceShardPlanningRunText(old, replacement string) string {
	if old == replacement || strings.Count(completeShardPlanningRun, old) != 1 {
		panic("planner mutation must replace exactly one matching target")
	}
	return strings.Replace(completeShardPlanningRun, old, replacement, 1)
}

func mutateShardPlanningStep(jobs map[string]map[string]any, key string, value any) {
	var target map[string]any
	for _, item := range jobs["analysis_shards"]["steps"].([]any) {
		step := item.(map[string]any)
		if step["name"] == "Plan complete test, race, and fuzz shards" {
			if target != nil {
				panic("complete shard planning step is duplicated")
			}
			target = step
		}
	}
	if target == nil {
		panic("complete shard planning step not found")
	}
	if reflect.DeepEqual(target[key], value) {
		panic("planner mutation must change its target")
	}
	target[key] = value
}

func mutateDemoStep(jobs map[string]map[string]any, key string, value any) {
	for _, step := range jobs["storybook"]["steps"].([]any) {
		if step.(map[string]any)["name"] == "Static demo accounts and interactions" {
			step.(map[string]any)[key] = value
			return
		}
	}
}

func mutateBenchmarkStep(jobs map[string]map[string]any, key string, value any) {
	for _, step := range jobs["test_core"]["steps"].([]any) {
		if step.(map[string]any)["name"] == "Exercise every benchmark once" {
			step.(map[string]any)[key] = value
			return
		}
	}
}

func mutateRaceReuseRestore(jobs map[string]map[string]any, key string, value any) {
	for _, step := range jobs["race_shard"]["steps"].([]any) {
		if s := step.(map[string]any); s["name"] == "Restore race Go cache" {
			s["with"].(map[string]any)[key] = value
			return
		}
	}
	panic("race cache restore step not found")
}

func mutateFeedbackFixtureStep(jobs map[string]map[string]any, key string, value any) {
	for _, step := range jobs["lint"]["steps"].([]any) {
		if step.(map[string]any)["name"] == "Fast feedback refusal and deadline fixtures" {
			step.(map[string]any)[key] = value
			return
		}
	}
}

func mutateFeedbackNodeStep(jobs map[string]map[string]any, key string, value any) {
	for _, step := range jobs["lint"]["steps"].([]any) {
		if step.(map[string]any)["name"] == "Select pinned Node for feedback fixtures" {
			step.(map[string]any)[key] = value
			return
		}
	}
}

func TestShardPlanningMutationGuards(t *testing.T) {
	step := func() map[string]any {
		return map[string]any{"name": "Plan complete test, race, and fuzz shards", "run": completeShardPlanningRun}
	}
	jobs := func(steps ...any) map[string]map[string]any {
		return map[string]map[string]any{"analysis_shards": {"steps": steps}}
	}
	for name, mutation := range map[string]func(){
		"missing step":    func() { mutateShardPlanningStep(jobs(), "if", "false") },
		"duplicated step": func() { mutateShardPlanningStep(jobs(step(), step()), "if", "false") },
		"unchanged value": func() { mutateShardPlanningStep(jobs(step()), "run", completeShardPlanningRun) },
		"missing text":    func() { replaceShardPlanningRunText("missing planner mutation target", "replacement") },
		"unchanged text":  func() { replaceShardPlanningRunText("race_count=19", "race_count=19") },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("ineffective or ambiguous planner mutation must fail")
				}
			}()
			mutation()
		})
	}
}

func removeNeed(job map[string]any, name string) {
	needs := job["needs"].([]any)
	for i, need := range needs {
		if need == name {
			job["needs"] = append(needs[:i], needs[i+1:]...)
			return
		}
	}
}

func mutateCorePoolStep(j map[string]map[string]any, key string, value any) {
	for _, step := range j["test_core"]["steps"].([]any) {
		if s := step.(map[string]any); s["name"] == "Test all packages except the sharded isolation suite" {
			s[key] = value
		}
	}
}

func mutateSerialCoreStep(j map[string]map[string]any, key string, value any) {
	for _, step := range j["test_core_serial"]["steps"].([]any) {
		if s := step.(map[string]any); s["name"] == "Test internal/app and internal/lint serially" {
			s[key] = value
		}
	}
}

// moveFixtureBeforeModuleOrigins moves the pinned-tool fixture to sit `back`
// steps before the module origin check.
func moveFixtureBeforeModuleOrigins(j map[string]map[string]any, back int) {
	steps := j["supply-chain-checks"]["steps"].([]any)
	fixture := slices.IndexFunc(steps, func(s any) bool { return s.(map[string]any)["name"] == "Pinned tool fetch fixture" })
	moved := slices.Delete(slices.Clone(steps), fixture, fixture+1)
	check := slices.IndexFunc(moved, func(s any) bool { return reflect.DeepEqual(s, moduleOriginsExpected) })
	j["supply-chain-checks"]["steps"] = slices.Insert(moved, check-back, steps[fixture])
}

// Reconstruct the original all-in-one invocation only after proving the queue
// schedules every independent environment and no lane may fail silently.
func normalizeKindLanes(job map[string]any) error {
	const name = `${{ matrix.lane == 'all' && 'k8s-e2e' || format('k8s-e2e ({0})', matrix.lane) }}`
	const lanes = `${{ fromJSON(github.event_name == 'merge_group' && '["operator","chart","replacements"]' || '["all"]') }}`
	expected := map[string]interface{}{"fail-fast": false, "matrix": map[string]string{"lane": lanes}}
	data, err := yaml.Marshal(expected)
	if err != nil {
		return err
	}
	actual, err := yaml.Marshal(job["strategy"])
	if err != nil || string(data) != string(actual) || job["name"] != name {
		return fmt.Errorf("incomplete kind queue matrix")
	}
	delete(job, "name")
	delete(job, "strategy")
	for _, raw := range job["steps"].([]interface{}) {
		step := raw.(map[string]interface{})
		if step["name"] == "Operator kind e2e" && step["run"] == `./scripts/ci/k8s-e2e.sh "$LANE"` &&
			reflect.DeepEqual(step["env"], map[string]interface{}{"LANE": "${{ matrix.lane }}"}) {
			step["run"] = "./scripts/ci/k8s-e2e.sh"
			delete(step, "env")
			return nil
		}
	}
	return fmt.Errorf("missing kind lane invocation")
}

// The daily race run of the dev tip (ci-dev-race.yml) is a workflow_dispatch on refs/heads/dev.
// The revision guard admits that ref only for race_only, so the scheduler step's own
// trusted-ref check also names dev. Only that one disjunct is restored for hashing.
func normalizeDevRaceDispatch(job map[string]any) error {
	const (
		current = `[[ "$GITHUB_REF" = refs/heads/main || "$GITHUB_REF" = refs/heads/dev || "$EVENT_NAME" = push ]]`
		frozen  = `[[ "$GITHUB_REF" = refs/heads/main || "$EVENT_NAME" = push ]]`
	)
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("race_shard lost its steps")
	}
	found := false
	for _, value := range steps {
		step, ok := value.(map[string]any)
		if !ok || step["name"] != "Race detector (all packages except the isolation suite)" {
			continue
		}
		run, _ := step["run"].(string)
		if found || strings.Count(run, current) != 1 {
			return fmt.Errorf("race_shard must name the dev ref in its scheduler check exactly once")
		}
		step["run"] = strings.Replace(run, current, frozen, 1)
		found = true
	}
	if !found {
		return fmt.Errorf("race_shard lost its race detector step")
	}
	return nil
}

// Cut 2 of docs/adr/ci-coverage-cuts.md: a merge group's race shards run the
// pool's packages (same PostgreSQL), so the queue skips the non-race pool. Only
// that exact condition is accepted: every other event, dev pushes included,
// still runs it, and the fixture that ran in the same step stays unconditional.
// Restore the frozen single step for hashing.
func normalizeRaceCoveredCorePool(job map[string]any) error {
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("test_core has malformed step configuration")
	}
	fixture := map[string]any{"name": "Core package selection fixture", "run": "./scripts/ci/test-core-packages_test.sh"}
	pool := map[string]any{
		"name": "Test all packages except the sharded isolation suite",
		"if":   "${{ github.event_name != 'merge_group' || !fromJSON(needs.changes.outputs.plan).race }}",
		"env":  map[string]any{"HIKYO_TEST_POSTGRES_DSN": "postgres://hikyo:hikyo@127.0.0.1:5432/hikyo_test"},
		"run":  "./scripts/ci/test-core-packages.sh",
	}
	for i := 0; i+1 < len(steps); i++ {
		if reflect.DeepEqual(steps[i], fixture) && reflect.DeepEqual(steps[i+1], pool) {
			frozen := map[string]any{
				"name": pool["name"], "env": pool["env"],
				"run": "./scripts/ci/test-core-packages_test.sh\n./scripts/ci/test-core-packages.sh\n",
			}
			job["steps"] = slices.Concat(steps[:i], []any{frozen}, steps[i+2:])
			return nil
		}
	}
	return fmt.Errorf("test_core lost its core package fixture or race-covered pool step")
}
