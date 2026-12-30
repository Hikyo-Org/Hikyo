package ci_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The reader's cache family comes from the PR's base branch, which the PR author cannot pick
// without targeting that branch, and its entry from the lane's own Go scope.
const (
	feedbackReuseABIPrefix     = "go-feedback-v2-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-"
	feedbackReaderFamilyOnly   = "${{ github.event.pull_request.base.ref == 'dev' && 'dev' || 'main' }}-"
	feedbackReaderFamily       = feedbackReaderFamilyOnly + "${{ fromJSON(steps.plan.outputs.plan).lanes[matrix.lane].goScope }}-"
	feedbackCLIReaderCondition = "fromJSON(steps.plan.outputs.plan).lanes[matrix.lane].prerequisites.go && fromJSON(steps.plan.outputs.plan).lanes[matrix.lane].goScope == 'application'"
	// The CLI entry is optional: a short budget skips only its restore (the probe reports it, never fails), and the
	// lane runs its checks. The application restore keeps its failing reserve.
	feedbackCLIBudgetName = "Check budget before CLI Go build cache restore"
	feedbackCLIBudgetRun  = `bash "$FAST_FEEDBACK_TOOLS_DIR/feedback-budget.sh" --probe 60`
	feedbackCLIReaderGate = feedbackCLIReaderCondition + " && steps.cli-cache-budget.outputs.ok == 'true'"
)

func TestFeedbackWorkflowPreservesLatestUsefulCommitAndImmutableBootstrap(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/ci-feedback.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := requireFeedbackWorkflow(raw); err != nil {
		t.Fatal(err)
	}
}

func requireFeedbackWorkflow(raw []byte) error {
	var got struct {
		Concurrency struct {
			Group  string `yaml:"group"`
			Cancel bool   `yaml:"cancel-in-progress"`
		} `yaml:"concurrency"`
		Permissions map[string]string `yaml:"permissions"`
		Jobs        map[string]struct {
			Uses     string            `yaml:"uses"`
			Needs    interface{}       `yaml:"needs"`
			Name     string            `yaml:"name"`
			If       string            `yaml:"if"`
			Timeout  int               `yaml:"timeout-minutes"`
			Continue bool              `yaml:"continue-on-error"`
			Strategy map[string]any    `yaml:"strategy"`
			Env      map[string]string `yaml:"env"`
			Steps    []struct {
				Name      string            `yaml:"name"`
				ID        string            `yaml:"id"`
				Run       string            `yaml:"run"`
				Uses      string            `yaml:"uses"`
				If        string            `yaml:"if"`
				With      map[string]string `yaml:"with"`
				Env       map[string]string `yaml:"env"`
				Directory string            `yaml:"working-directory"`
				Timeout   int               `yaml:"timeout-minutes"`
				Continue  bool              `yaml:"continue-on-error"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &got); err != nil {
		return err
	}
	if got.Concurrency.Group != "ci-feedback-${{ github.event.pull_request.number }}-${{ github.event.action == 'edited' && github.event.changes.base.ref.from == '' && github.run_id || 'admitted' }}" || !got.Concurrency.Cancel {
		return fmt.Errorf("new useful PR revisions must supersede older feedback; skipped metadata edits must remain isolated")
	}
	if !reflect.DeepEqual(got.Permissions, map[string]string{"contents": "read"}) {
		return fmt.Errorf("feedback execution must remain read-only")
	}
	job := got.Jobs["feedback"]
	// The name must differ from the legacy metadata-skip spelling: pr-gate ignores
	// a lone skipped job of that name, and an all-skipped run must not be ignored.
	if job.Name != "feedback (${{ matrix.lane }})" {
		return fmt.Errorf("an all-skipped run must not look like an ignored metadata edit to the gate")
	}
	if job.Needs != nil || job.If != supplyChainMetadataGuard {
		return fmt.Errorf("push/open/reopen and genuine base edits must run; metadata-only edits must skip")
	}
	if _, ok := got.Jobs["eligibility"]; ok || len(got.Jobs) != 4 || job.Timeout != 12 {
		return fmt.Errorf("all feedback runners include setup in their four-minute fast-feedback budgets; expected feedback, selection, replay and aggregate, with no eligibility job")
	}
	if err := requireSupplyChainFeedbackJobs(raw); err != nil {
		return err
	}
	expectedStrategy := map[string]any{"fail-fast": false, "matrix": map[string]any{"lane": []any{"go", "tooling", "frontend"}}}
	if job.Continue || !reflect.DeepEqual(job.Strategy, expectedStrategy) {
		return fmt.Errorf("all complete lanes must run independently and succeed; failure must not cancel sibling evidence")
	}
	if len(job.Steps) < 4 {
		return fmt.Errorf("feedback lost its bootstrap or execution steps")
	}
	// The vet deferred by static-invariants.sh runs last, on the exact head, outside the 220 s deadline.
	vetStep := job.Steps[len(job.Steps)-1]
	if vetStep.Name != "Run the scoped vet deferred from fast feedback" || vetStep.If != "steps.feedback.outputs.vet_deferred != ''" || vetStep.Continue || vetStep.Timeout != 8 ||
		vetStep.Run != `go test -count=1 -timeout=7m -run '^TestVetDriverChangedPackages$' ./internal/lint` ||
		!reflect.DeepEqual(vetStep.Env, map[string]string{"HIKYO_VET_PACKAGES": "${{ steps.feedback.outputs.vet_deferred }}"}) {
		return fmt.Errorf("a vet deferred from fast feedback must run, and fail the job, in the step after it; skipped only when nothing was deferred")
	}
	finalStep := job.Steps[len(job.Steps)-2]
	if finalStep.ID != "feedback" {
		return fmt.Errorf("the fast-feedback step must be named feedback so the deferred vet can read its output")
	}
	if finalStep.If != "" || finalStep.Continue || finalStep.Run != `bash "$FAST_FEEDBACK_TOOLS_DIR/fast-feedback.sh" --lane="$FEEDBACK_LANE" --go-scope="$FEEDBACK_GO_SCOPE"` || !reflect.DeepEqual(finalStep.Env, map[string]string{
		"FEEDBACK_LANE":     "${{ fromJSON(steps.plan.outputs.plan).lanes[matrix.lane].lane }}",
		"FEEDBACK_GO_SCOPE": "${{ fromJSON(steps.plan.outputs.plan).lanes[matrix.lane].goScope }}",
	}) {
		return fmt.Errorf("each runner must execute its actual selected lane, not rerun all checks or skip a lane")
	}
	if job.Env["GOFLAGS"] != "-gcflags=all=-dwarf=false" {
		return fmt.Errorf("feedback must select the compact compiler cache ABI")
	}
	if job.Env["GOCACHE"] != "${{ github.workspace }}/.ci-cache/go-feedback-compact" {
		return fmt.Errorf("feedback must compile using its dedicated bounded cache")
	}
	if job.Env["FAST_FEEDBACK_TOOLS_DIR"] != "${{ github.workspace }}/feedback-tools/scripts/ci" || job.Env["FAST_FEEDBACK_HEAD"] != "${{ github.event.pull_request.head.sha }}" {
		return fmt.Errorf("immutable informational helper and exact head must be separate")
	}
	if job.Steps[1].With["ref"] != "${{ github.sha }}" || job.Steps[1].With["path"] != "feedback-tools" || job.Steps[3].With["ref"] != "${{ github.event.pull_request.head.sha }}" || job.Steps[3].With["path"] != "source" {
		return fmt.Errorf("old PR heads must bootstrap feedback from the immutable merge revision without changing tested source")
	}
	if job.Steps[0].Directory != "${{ github.workspace }}" || job.Steps[0].Name != "Start the cumulative feedback budget" || !strings.Contains(job.Steps[0].Run, "+ 220") || job.Env["FAST_FEEDBACK_BASE"] != "" {
		return fmt.Errorf("setup must consume the cumulative deadline; stale event base metadata is not the comparison owner")
	}
	if job.Steps[1].With["fetch-depth"] != "2" {
		return fmt.Errorf("immutable tooling must retain the synthetic merge's actual parents")
	}
	var pinnedBase, buildReader, cliReader, cliBudget, runnerABI bool
	buildReaders, cliReaders := 0, 0
	for _, step := range job.Steps {
		if step.Name == feedbackCLIBudgetName {
			cliBudget = step.ID == "cli-cache-budget" && step.If == feedbackCLIReaderCondition && !step.Continue && len(step.Env) == 0 && step.Run == feedbackCLIBudgetRun
		}
		if step.Name == "Select fast feedback domains" {
			pinnedBase = step.ID == "plan" && step.If == "" && !step.Continue && strings.Contains(step.Run, "rev-parse HEAD^1") && strings.Contains(step.Run, `test "$(git -C ../feedback-tools rev-parse HEAD^2)" = "$FAST_FEEDBACK_HEAD"`) && strings.Contains(step.Run, `export FAST_FEEDBACK_BASE="$base"`) && strings.Contains(step.Run, `plan=$(bash "$FAST_FEEDBACK_TOOLS_DIR/fast-feedback.sh" --plan)`)
		}
		if step.Name == "Select Go build cache runner ABI" {
			runnerABI = step.ID == "runner-cache-abi" && step.If == feedbackPrerequisiteCondition("go") && step.Run == `bash "$FAST_FEEDBACK_TOOLS_DIR/feedback-budget.sh" "$FAST_FEEDBACK_TOOLS_DIR/export-runner-cache-abi.sh"`
		}
		if step.With["path"] == ".ci-cache/go-feedback-compact" && step.Name != "Restore bounded feedback Go cache" && step.Name != "Restore bounded feedback CLI Go cache" {
			return fmt.Errorf("every build-cache reader must satisfy the exact Go-only compatibility contract")
		}
		if step.Name == "Restore bounded feedback CLI Go cache" {
			cliReaders++
			cliReader = step.Uses == "actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9" &&
				step.If == feedbackCLIReaderGate &&
				!step.Continue && reflect.DeepEqual(step.With, map[string]string{
				"path":         ".ci-cache/go-feedback-compact",
				"key":          feedbackReuseABIPrefix + feedbackReaderFamilyOnly + "cli-${{ hashFiles('feedback-tools/go.mod', 'feedback-tools/go.sum', 'feedback-tools/scripts/ci/go-tool-modules.txt') }}-${{ env.FAST_FEEDBACK_BASE }}",
				"restore-keys": feedbackReuseABIPrefix + feedbackReaderFamilyOnly + "cli-",
			})
		}
		if step.Name == "Restore bounded feedback Go cache" {
			buildReaders++
			buildReader = step.Uses == "actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9" &&
				step.If == feedbackPrerequisiteCondition("go") &&
				!step.Continue && reflect.DeepEqual(step.With, map[string]string{
				"path":         ".ci-cache/go-feedback-compact",
				"key":          feedbackReuseABIPrefix + feedbackReaderFamily + "${{ hashFiles('feedback-tools/go.mod', 'feedback-tools/go.sum', 'feedback-tools/scripts/ci/go-tool-modules.txt') }}-${{ env.FAST_FEEDBACK_BASE }}",
				"restore-keys": feedbackReuseABIPrefix + feedbackReaderFamily,
			})
		}

	}
	if !pinnedBase || !buildReader || !cliReader || !cliBudget || !runnerABI || buildReaders != 1 || cliReaders != 1 {
		return fmt.Errorf("feedback needs a verified integration base and bounded compatible read-only Go build cache")
	}
	shellcheckInstallers, shellcheckRestores, releasePythonInstallers := 0, 0, 0
	setupCounts := map[string]int{}
	for index, step := range job.Steps {
		if step.Continue {
			return fmt.Errorf("selected setup and checks must propagate failures")
		}
		if strings.Contains(step.Run, "fast-feedback_test.sh") || strings.Contains(step.Run, "fast-feedback-deadline_test.sh") {
			return fmt.Errorf("refusal and deadline self-tests belong to mandatory full lint, not the per-commit budget")
		}
		if step.With["path"] == "~/go/pkg/mod" || (strings.Contains(step.Uses, "setup-go@") && step.With["cache"] != "false") {
			return fmt.Errorf("feedback must not restore bulk module archives or implicit setup-go caches")
		}
		if step.Uses != "" {
			if step.Timeout != 1 {
				return fmt.Errorf("external Actions require a one-minute bound")
			}
			cliRestore := step.Name == "Restore bounded feedback CLI Go cache"
			if index > 1 && !strings.Contains(job.Steps[index-1].Run, "feedback-budget.sh\" --reserve 60") && (!cliRestore || job.Steps[index-1].Run != feedbackCLIBudgetRun) {
				return fmt.Errorf("external setup must reserve cumulative headroom first")
			}
			if index > 3 && job.Steps[index-1].If != step.If && (!cliRestore || step.If != feedbackCLIReaderGate || job.Steps[index-1].If != feedbackCLIReaderCondition) {
				return fmt.Errorf("setup reserve and action must consume the same planned prerequisite")
			}
		}
		if strings.Contains(step.Uses, "setup-go@") {
			setupCounts["go"]++
			if step.If != feedbackPrerequisiteCondition("go") || step.Uses != "actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e" || step.With["go-version-file"] != "feedback-tools/go.mod" {
				return fmt.Errorf("planned Go prerequisites must retain the pinned immutable runtime")
			}
		}
		if strings.Contains(step.Uses, "setup-node@") {
			setupCounts["node"]++
			if step.If != feedbackPrerequisiteCondition("node") || step.Uses != "actions/setup-node@949feb2413d6458794dcd2491c4babbbce0c15c1" || step.With["node-version-file"] != "source/.nvmrc" {
				return fmt.Errorf("planned frontend and docs prerequisites must retain the pinned Node runtime")
			}
		}
		if step.Name == "Install verified pinned ShellCheck" {
			shellcheckInstallers++
			if step.If != feedbackPrerequisiteCondition("shellcheck") || step.Continue || len(step.Env) != 0 ||
				!strings.HasPrefix(step.Run, `bash "$FAST_FEEDBACK_TOOLS_DIR/feedback-budget.sh" bash -euo pipefail <<'INSTALL_SHELLCHECK'`+"\n") ||
				strings.Count(step.Run, `bash "$FAST_FEEDBACK_TOOLS_DIR/fetch-pinned-tool.sh" shellcheck-linux-x86_64 "$archive"`) != 1 ||
				strings.Count(step.Run, `tar -xJf "$archive" -C "$RUNNER_TEMP/shellcheck" --strip-components=1`) != 1 ||
				strings.Count(step.Run, `echo "$RUNNER_TEMP/shellcheck" >> "$GITHUB_PATH"`) != 1 ||
				strings.Contains(step.Run, "source/") || strings.Contains(step.Run, "curl") {
				return fmt.Errorf("shell and workflow-only checks require verified pinned ShellCheck in the Go/tooling lane")
			}
			if err := requireFeedbackShellcheckPin(); err != nil {
				return err
			}
		}
		if step.Name == "Prepare trusted release contract dependencies" {
			releasePythonInstallers++
			if step.If != feedbackPrerequisiteCondition("releaseDependencies") || step.Continue ||
				!strings.Contains(step.Run, `bash "$FAST_FEEDBACK_TOOLS_DIR/feedback-budget.sh" --reserve 60`) ||
				!strings.Contains(step.Run, `bash "$FAST_FEEDBACK_TOOLS_DIR/feedback-budget.sh" python3 -m venv "$RUNNER_TEMP/release-admission-checks"`) ||
				!strings.Contains(step.Run, `bash "$FAST_FEEDBACK_TOOLS_DIR/feedback-budget.sh" "$RUNNER_TEMP/release-admission-checks/bin/python" -m pip install -r scripts/ci/release-admission/requirements.txt`) ||
				!strings.Contains(step.Run, `echo "$RUNNER_TEMP/release-admission-checks/bin" >> "$GITHUB_PATH"`) {
				return fmt.Errorf("release contracts require pinned dependencies in their tooling lane within the original setup budget")
			}
		}
		if strings.Contains(step.Uses, "cache/restore@") {
			switch step.Name {
			case "Restore bounded feedback Go cache", "Restore bounded feedback CLI Go cache", "Restore frontend dependencies":
			case "Restore pinned ShellCheck":
				shellcheckRestores++
				if step.If != feedbackPrerequisiteCondition("shellcheck") || step.Continue || !reflect.DeepEqual(step.With, map[string]string{
					"path": "~/.cache/hikyo-pinned-tools/shellcheck-linux-x86_64",
					"key":  "pinned-tool-v1-${{ runner.os }}-shellcheck-linux-x86_64-${{ hashFiles('feedback-tools/scripts/ci/pinned-tools/shellcheck-linux-x86_64.pin') }}",
				}) {
					return fmt.Errorf("the pinned ShellCheck restore must match the seeded path and key, with no fallback")
				}
			default:
				return fmt.Errorf("every cache restore must use an approved planned prerequisite: %q", step.Name)
			}
		}
		prerequisite := ""
		switch step.Name {
		case "Install pinned Corepack", "Select explicit pnpm cache path and ABI", "Restore frontend dependencies":
			prerequisite = "pnpm"
		case "Install locked client dependencies":
			prerequisite = "clientDependencies"
		case "Install locked web dependencies":
			prerequisite = "webDependencies"
		}
		if prerequisite != "" {
			setupCounts[step.Name]++
			if step.If != feedbackPrerequisiteCondition(prerequisite) {
				return fmt.Errorf("%s must consume the planner's %s prerequisite", step.Name, prerequisite)
			}
		}
		if strings.Contains(step.Run, "pnpm install") && (prerequisite != "clientDependencies" && prerequisite != "webDependencies") || strings.Contains(step.Run, "install-corepack.sh") && prerequisite != "pnpm" {
			return fmt.Errorf("dependency installation must consume an explicit planned prerequisite")
		}
		if strings.Contains(step.Uses, "cache/save") || strings.Contains(step.Uses, "/.github/workflows/ci.yml") || strings.Contains(step.Run, "bash scripts/ci/fast-feedback.sh") {
			return fmt.Errorf("feedback cannot write shared caches, run the full graph, or depend on a helper in an old head")
		}
		if strings.Contains(step.Uses, "checkout@") && step.With["persist-credentials"] != "false" {
			return fmt.Errorf("source and tooling must not persist credentials")
		}
	}
	if shellcheckRestores != 1 {
		return fmt.Errorf("feedback requires exactly one pinned ShellCheck restore")
	}
	if shellcheckInstallers != 1 {
		return fmt.Errorf("feedback requires exactly one pinned ShellCheck installer")
	}
	if releasePythonInstallers != 1 {
		return fmt.Errorf("feedback requires exactly one selected release-contract dependency setup")
	}
	for _, setup := range []string{"go", "node", "Install pinned Corepack", "Select explicit pnpm cache path and ABI", "Restore frontend dependencies", "Install locked client dependencies", "Install locked web dependencies"} {
		if setupCounts[setup] != 1 {
			return fmt.Errorf("feedback requires exactly one planned %s setup", setup)
		}
	}
	return nil
}

// The helper reads the pin beside itself, in the immutable tooling checkout.
func requireFeedbackShellcheckPin() error {
	return requirePinnedToolContent("shellcheck-linux-x86_64")
}

func feedbackPrerequisiteCondition(name string) string {
	return "fromJSON(steps.plan.outputs.plan).lanes[matrix.lane].prerequisites." + name
}

func TestFeedbackWorkflowRejectsSkippedOrFailOpenLanes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/ci-feedback.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for name, mutation := range map[string]func(map[string]any){
		"candidate planner": func(j map[string]any) {
			mutateFeedbackNamedStep(j, "Select fast feedback domains", "run", `plan=$(bash scripts/ci/fast-feedback.sh --plan)`)
		},
		"missing plan": func(j map[string]any) {
			mutateFeedbackNamedStep(j, "Select fast feedback domains", "if", "false")
		},
		"unscoped adapter mapping": func(j map[string]any) {
			mutateFeedbackNamedStep(j, "Run fast feedback", "env", map[string]any{"FEEDBACK_LANE": "go", "FEEDBACK_GO_SCOPE": "all"})
		},
		"node prerequisite omitted": func(j map[string]any) {
			for _, value := range j["steps"].([]any) {
				step := value.(map[string]any)
				if strings.Contains(fmt.Sprint(step["uses"]), "setup-node@") {
					step["if"] = "false"
				}
			}
		},
		"client prerequisite omitted": func(j map[string]any) {
			mutateFeedbackNamedStep(j, "Install locked client dependencies", "if", "false")
		},
		"web prerequisite reinterpreted": func(j map[string]any) {
			mutateFeedbackNamedStep(j, "Install locked web dependencies", "if", feedbackPrerequisiteCondition("clientDependencies"))
		},
		"reserve prerequisite mismatched": func(j map[string]any) {
			mutateFeedbackNamedStep(j, "Check budget before Go build cache restore", "if", "false")
		},
		"unrecognized frontend restore in go lane": func(j map[string]any) {
			steps := j["steps"].([]any)
			for _, value := range steps {
				step := value.(map[string]any)
				if step["name"] != "Restore frontend dependencies" {
					continue
				}
				restore := make(map[string]any, len(step))
				for key, value := range step {
					restore[key] = value
				}
				restore["name"] = "Restore extra frontend dependencies"
				restore["if"] = feedbackPrerequisiteCondition("go")
				reserve := map[string]any{
					"name": "Check budget before extra restore",
					"if":   feedbackPrerequisiteCondition("go"),
					"run":  `bash "$FAST_FEEDBACK_TOOLS_DIR/feedback-budget.sh" --reserve 60`,
				}
				// Keep final execution last and satisfy its independent reserve
				// checks, isolating the unrecognized cache-reader escape.
				last := len(steps) - 2
				j["steps"] = append(append(append([]any{}, steps[:last]...), reserve, restore), steps[last:]...)
				return
			}
		},
		"release dependencies wrong lane": func(j map[string]any) {
			mutateReleasePython(j, "if", "matrix.lane == 'frontend'")
		},
		"release dependencies fail open": func(j map[string]any) {
			mutateReleasePython(j, "continue-on-error", true)
		},
		"release dependencies omit budget and PATH": func(j map[string]any) {
			mutateReleasePython(j, "run", "python3 -m pip install -r scripts/ci/release-admission/requirements.txt")
		},
		"release dependencies missing": func(j map[string]any) {
			steps := j["steps"].([]any)
			for i, value := range steps {
				if value.(map[string]any)["name"] == "Prepare trusted release contract dependencies" {
					j["steps"] = append(steps[:i], steps[i+1:]...)
					return
				}
			}
		},
		"missing compact compiler ABI": func(j map[string]any) { delete(j["env"].(map[string]any), "GOFLAGS") },
		"workflow-only loses shellcheck": func(j map[string]any) {
			mutateFeedbackShellcheck(j, "if", "matrix.lane == 'go' && fromJSON(steps.plan.outputs.plan).shell")
		},
		"shellcheck fail open": func(j map[string]any) { mutateFeedbackShellcheck(j, "continue-on-error", true) },
		"unpinned shellcheck": func(j map[string]any) {
			mutateFeedbackShellcheck(j, "run", strings.Replace(feedbackShellcheckRun(j), "shellcheck-linux-x86_64", "shellcheck-linux-aarch64", 1))
		},
		"shellcheck unverified download": func(j map[string]any) {
			mutateFeedbackShellcheck(j, "run", strings.Replace(feedbackShellcheckRun(j), `bash "$FAST_FEEDBACK_TOOLS_DIR/fetch-pinned-tool.sh" shellcheck-linux-x86_64 "$archive"`, `curl --output "$archive" https://example.invalid/shellcheck.tar.xz`, 1))
		},
		"helper loaded from source": func(j map[string]any) {
			mutateFeedbackShellcheck(j, "run", strings.Replace(feedbackShellcheckRun(j), `"$FAST_FEEDBACK_TOOLS_DIR/fetch-pinned-tool.sh"`, `source/scripts/ci/fetch-pinned-tool.sh`, 1))
		},
		"shellcheck archive not extracted": func(j map[string]any) {
			mutateFeedbackShellcheck(j, "run", strings.Replace(feedbackShellcheckRun(j), `tar -xJf "$archive" -C "$RUNNER_TEMP/shellcheck" --strip-components=1`+"\n", "", 1))
		},
		"shellcheck not added to PATH": func(j map[string]any) {
			mutateFeedbackShellcheck(j, "run", strings.Replace(feedbackShellcheckRun(j), `echo "$RUNNER_TEMP/shellcheck" >> "$GITHUB_PATH"`+"\n", "", 1))
		},
		"shellcheck outside the feedback budget": func(j map[string]any) {
			mutateFeedbackShellcheck(j, "run", strings.Replace(feedbackShellcheckRun(j), `bash "$FAST_FEEDBACK_TOOLS_DIR/feedback-budget.sh" bash -euo pipefail`, `bash -euo pipefail`, 1))
		},
		"shellcheck env reintroduced": func(j map[string]any) {
			mutateFeedbackShellcheck(j, "env", map[string]any{"SHELLCHECK_VERSION": "v0.10.0"})
		},
		"restore key drift": func(j map[string]any) {
			mutateFeedbackNamedStepWith(j, "Restore pinned ShellCheck", "key", "pinned-tool-v1-${{ runner.os }}-shellcheck-linux-x86_64-${{ hashFiles('source/scripts/ci/pinned-tools/shellcheck-linux-x86_64.pin') }}")
		},
		"restore path drift": func(j map[string]any) {
			mutateFeedbackNamedStepWith(j, "Restore pinned ShellCheck", "path", "~/.cache/hikyo-pinned-tools")
		},
		"restore fallback added": func(j map[string]any) {
			mutateFeedbackNamedStepWith(j, "Restore pinned ShellCheck", "restore-keys", "pinned-tool-v1-")
		},
		"restore loses prerequisite": func(j map[string]any) {
			mutateFeedbackNamedStep(j, "Restore pinned ShellCheck", "if", "false")
		},
		"CLI restore ignores its budget": func(j map[string]any) {
			mutateFeedbackNamedStep(j, "Restore bounded feedback CLI Go cache", "if", feedbackCLIReaderCondition)
		},
		"CLI budget fails the lane": func(j map[string]any) {
			mutateFeedbackNamedStep(j, feedbackCLIBudgetName, "run", `bash "$FAST_FEEDBACK_TOOLS_DIR/feedback-budget.sh" --reserve 60`)
		},
		"CLI budget error is swallowed": func(j map[string]any) {
			mutateFeedbackNamedStep(j, feedbackCLIBudgetName, "continue-on-error", true)
		},
		"CLI budget overrides the deadline": func(j map[string]any) {
			mutateFeedbackNamedStep(j, feedbackCLIBudgetName, "env", map[string]any{"FAST_FEEDBACK_DEADLINE": "1"})
		},
		"restore without reserve": func(j map[string]any) {
			mutateFeedbackNamedStep(j, "Check budget before ShellCheck restore", "run", "true")
		},
		"bulk test fallback": func(j map[string]any) {
			mutateFeedbackReuseWith(j, "restore-keys", "go-test-v2-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-")
		},
		"duplicate incompatible reader": func(j map[string]any) { duplicateFeedbackReuse(j, "go-feedback-v2-") },
		"duplicate compatible reader":   func(j map[string]any) { duplicateFeedbackReuse(j, "") },
		"module archive reintroduced":   func(j map[string]any) { mutateFeedbackReuseWith(j, "path", "~/go/pkg/mod") },
		"wrong runner image fallback": func(j map[string]any) {
			mutateFeedbackReuseWith(j, "restore-keys", "go-feedback-v2-${{ runner.os }}-${{ runner.arch }}-ubuntu22-")
		},
		"cache write": func(j map[string]any) {
			mutateFeedbackReuse(j, "uses", "actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9")
		},
		"frontend build restore":      func(j map[string]any) { mutateFeedbackReuse(j, "if", "matrix.lane == 'frontend'") },
		"incompatible cache fallback": func(j map[string]any) { mutateFeedbackReuseWith(j, "restore-keys", "go-feedback-v2-") },
		"missing dependency key": func(j map[string]any) {
			mutateFeedbackReuseWith(j, "key", "go-feedback-v2-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}")
		},
		"cache source override": func(j map[string]any) { mutateFeedbackReuseWith(j, "path", "source") },
		"skip compile on cache hit": func(j map[string]any) {
			steps := j["steps"].([]any)
			steps[len(steps)-2].(map[string]any)["if"] = "steps.go-cache.outputs.cache-hit != 'true'"
		},
		"missing explicit fail-fast": func(j map[string]any) { delete(j["strategy"].(map[string]any), "fail-fast") },
		"cancel sibling lane":        func(j map[string]any) { j["strategy"].(map[string]any)["fail-fast"] = true },
		"exclude frontend": func(j map[string]any) {
			j["strategy"].(map[string]any)["matrix"].(map[string]any)["exclude"] = []any{map[string]any{"lane": "frontend"}}
		},
		"include unrecognized lane": func(j map[string]any) {
			j["strategy"].(map[string]any)["matrix"].(map[string]any)["include"] = []any{map[string]any{"lane": "unknown"}}
		},
		"remove go lane": func(j map[string]any) {
			j["strategy"].(map[string]any)["matrix"].(map[string]any)["lane"] = []any{"frontend"}
		},
		"remove tooling lane": func(j map[string]any) {
			j["strategy"].(map[string]any)["matrix"].(map[string]any)["lane"] = []any{"go", "frontend"}
		},
		"drop scope partition": func(j map[string]any) {
			steps := j["steps"].([]any)
			steps[len(steps)-2].(map[string]any)["run"] = `bash "$FAST_FEEDBACK_TOOLS_DIR/fast-feedback.sh" --lane=${{ matrix.lane }}`
		},
		"serialize runners": func(j map[string]any) { j["strategy"].(map[string]any)["max-parallel"] = 1 },
		"job fail open":     func(j map[string]any) { j["continue-on-error"] = true },
		"skip final check": func(j map[string]any) {
			steps := j["steps"].([]any)
			steps[len(steps)-2].(map[string]any)["if"] = "false"
		},
		"deferred vet step removed": func(j map[string]any) {
			steps := j["steps"].([]any)
			j["steps"] = steps[:len(steps)-1]
		},
		"deferred vet step skipped": func(j map[string]any) {
			steps := j["steps"].([]any)
			steps[len(steps)-1].(map[string]any)["if"] = "false"
		},
		"deferred vet step fail open": func(j map[string]any) {
			steps := j["steps"].([]any)
			steps[len(steps)-1].(map[string]any)["continue-on-error"] = true
		},
		"step fail open": func(j map[string]any) {
			steps := j["steps"].([]any)
			steps[len(steps)-2].(map[string]any)["continue-on-error"] = true
		},
	} {
		t.Run(name, func(t *testing.T) {
			var workflow map[string]any
			if err := yaml.Unmarshal(raw, &workflow); err != nil {
				t.Fatal(err)
			}
			mutation(workflow["jobs"].(map[string]any)["feedback"].(map[string]any))
			changed, err := yaml.Marshal(workflow)
			if err != nil {
				t.Fatal(err)
			}
			if requireFeedbackWorkflow(changed) == nil {
				t.Fatal("unsafe feedback configuration escaped actual workflow contract")
			}
		})
	}
}

func mutateFeedbackNamedStep(j map[string]any, name, key string, value any) {
	for _, valueStep := range j["steps"].([]any) {
		step := valueStep.(map[string]any)
		if step["name"] == name {
			step[key] = value
			return
		}
	}
}

func feedbackShellcheckRun(j map[string]any) string {
	for _, valueStep := range j["steps"].([]any) {
		step := valueStep.(map[string]any)
		if step["name"] == "Install verified pinned ShellCheck" {
			return step["run"].(string)
		}
	}
	return ""
}

func mutateFeedbackNamedStepWith(j map[string]any, name, key string, value any) {
	for _, valueStep := range j["steps"].([]any) {
		step := valueStep.(map[string]any)
		if step["name"] == name {
			step["with"].(map[string]any)[key] = value
			return
		}
	}
}

func mutateReleasePython(j map[string]any, key string, value any) {
	for _, valueStep := range j["steps"].([]any) {
		step := valueStep.(map[string]any)
		if step["name"] == "Prepare trusted release contract dependencies" {
			step[key] = value
			return
		}
	}
}

func mutateFeedbackShellcheck(j map[string]any, key string, value any) {
	for _, valueStep := range j["steps"].([]any) {
		step := valueStep.(map[string]any)
		if step["name"] == "Install verified pinned ShellCheck" {
			step[key] = value
			return
		}
	}
}

func duplicateFeedbackReuse(j map[string]any, fallback string) {
	steps := j["steps"].([]any)
	for i, value := range steps {
		step := value.(map[string]any)
		if step["name"] != "Restore bounded feedback Go cache" {
			continue
		}
		duplicate := make(map[string]any)
		for key, value := range step {
			duplicate[key] = value
		}
		with := make(map[string]any)
		for key, value := range step["with"].(map[string]any) {
			with[key] = value
		}
		if fallback != "" {
			with["restore-keys"] = fallback
		}
		duplicate["with"] = with
		// Each reader has its own real reserve guard. The refusal must prove
		// duplicate identity/configuration, not just a missing budget step.
		changed := append([]any{}, steps[:i]...)
		changed = append(changed, duplicate, steps[i-1])
		j["steps"] = append(changed, steps[i:]...)
		return
	}
}

func mutateFeedbackReuse(j map[string]any, key string, value any) {
	for _, valueStep := range j["steps"].([]any) {
		step := valueStep.(map[string]any)
		if step["name"] == "Restore bounded feedback Go cache" {
			step[key] = value
			return
		}
	}
}
func mutateFeedbackReuseWith(j map[string]any, key string, value any) {
	for _, valueStep := range j["steps"].([]any) {
		step := valueStep.(map[string]any)
		if step["name"] == "Restore bounded feedback Go cache" {
			step["with"].(map[string]any)[key] = value
			return
		}
	}
}

func TestFeedbackConcurrencyMetadataCannotCancelOrEvictCommitVerdict(t *testing.T) {
	// GitHub allows one running and one pending run per group. A new run in
	// that group replaces the pending run even with cancel-in-progress=false.
	// Model both states: the validated workflow expression above must give
	// skipped edits a unique group before the job guard can skip their jobs.
	type event struct {
		action, head, base string
		baseChanged        bool
		runID              int
	}
	group := func(e event) string {
		suffix := "admitted"
		if e.action == "edited" && !e.baseChanged {
			suffix = fmt.Sprint(e.runID)
		}
		return fmt.Sprintf("ci-feedback-887-%s", suffix)
	}
	checkName := func(e event) string {
		if e.action == "edited" && !e.baseChanged {
			return "metadata (ignored)"
		}
		return "feedback"
	}
	commit := event{action: "synchronize", head: "head-a", base: "main-a", runID: 1}
	// GitHub treats a missing property and an explicit null identically. Decode
	// realistic edited payloads instead of assuming changes.base always exists.
	metadata := func(payload string, runID int) event {
		var decoded struct {
			Changes struct {
				Base struct {
					Ref struct {
						From *string `json:"from"`
					} `json:"ref"`
				} `json:"base"`
			} `json:"changes"`
		}
		if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
			t.Fatal(err)
		}
		return event{action: "edited", head: "head-a", base: "main-a", baseChanged: decoded.Changes.Base.Ref.From != nil && *decoded.Changes.Base.Ref.From != "", runID: runID}
	}
	cases := []struct {
		name       string
		incoming   event
		supersedes bool
	}{
		{"body edit", event{action: "edited", head: "head-a", base: "main-a", runID: 2}, false},
		{"title edit", event{action: "edited", head: "head-a", base: "main-a", runID: 3}, false},
		{"missing changes", metadata(`{}`, 8), false},
		{"null changes", metadata(`{"changes":null}`, 9), false},
		{"null base ref origin", metadata(`{"changes":{"base":{"ref":{"from":null}}}}`, 10), false},
		{"later push", event{action: "synchronize", head: "head-b", base: "main-a", runID: 4}, true},
		{"real base retarget", event{action: "edited", head: "head-a", base: "main-b", baseChanged: true, runID: 5}, true},
		{"duplicate useful push", event{action: "synchronize", head: "head-a", base: "main-a", runID: 6}, true},
		{"useful base edit duplicate", event{action: "edited", head: "head-a", base: "main-a", baseChanged: true, runID: 7}, true},
		{"opened duplicate", event{action: "opened", head: "head-a", base: "main-a", runID: 11}, true},
		{"reopened duplicate", event{action: "reopened", head: "head-a", base: "main-a", runID: 12}, true},
		{"decoded real base edit duplicate", metadata(`{"changes":{"base":{"ref":{"from":"previous-main"}}}}`, 13), true},
		{"empty previous ref", metadata(`{"changes":{"base":{"ref":{"from":""}}}}`, 14), false},
		{"numeric previous ref 0", metadata(`{"changes":{"base":{"ref":{"from":"0"}}}}`, 15), true},
		{"numeric previous ref 0.0", metadata(`{"changes":{"base":{"ref":{"from":"0.0"}}}}`, 16), true},
		{"numeric previous ref 0e1", metadata(`{"changes":{"base":{"ref":{"from":"0e1"}}}}`, 17), true},
	}
	for _, state := range []string{"running", "pending"} {
		for _, tc := range cases {
			t.Run(state+"/"+tc.name, func(t *testing.T) {
				if supersedes := group(commit) == group(tc.incoming); supersedes != tc.supersedes {
					t.Fatalf("incoming event supersedes %s commit verdict = %v, want %v", state, supersedes, tc.supersedes)
				}
				if tc.incoming.action == "edited" && !tc.incoming.baseChanged && checkName(commit) == checkName(tc.incoming) {
					t.Fatal("an ignored metadata skip must not replace the visible feedback check")
				}
			})
		}
	}
	if group(cases[0].incoming) == group(cases[1].incoming) {
		t.Fatal("ignored edits require per-run groups, not a shared metadata queue")
	}
}

func TestFeedbackSeedWorkflowTrustAndBounds(t *testing.T) {
	for _, name := range []string{"ci-feedback-cache.yml"} {
		t.Run(name, func(t *testing.T) {
			requireFeedbackSeed := func(w map[string]any) error { return requireFeedbackSeedProfile(w, false) }

			workflow, raw := decodeWorkflow[map[string]any](t, name)
			if err := requireFeedbackSeed(workflow); err != nil {
				t.Fatal(err)
			}
			for name, mutation := range map[string]func(map[string]any){
				"wrong compiler ABI": func(w map[string]any) {
					w["jobs"].(map[string]any)["seed"].(map[string]any)["env"].(map[string]any)["GOFLAGS"] = "-gcflags=all=-dwarf=true"
				},
				"drop required seed root": func(w map[string]any) {
					steps := w["jobs"].(map[string]any)["seed"].(map[string]any)["steps"].([]any)
					steps[4].(map[string]any)["run"] = strings.Replace(steps[4].(map[string]any)["run"].(string), " ./scripts/ci", "", 1)
				},
				"masked seed job": func(w map[string]any) {
					w["jobs"].(map[string]any)["seed"].(map[string]any)["continue-on-error"] = true
				},
				"job write permission": func(w map[string]any) {
					w["jobs"].(map[string]any)["seed"].(map[string]any)["permissions"] = map[string]any{"contents": "write"}
				},
				"untrusted container": func(w map[string]any) {
					w["jobs"].(map[string]any)["seed"].(map[string]any)["container"] = "untrusted/image:latest"
				},
				"PR trigger":    func(w map[string]any) { w["on"].(map[string]any)["pull_request"] = nil },
				"write token":   func(w map[string]any) { w["permissions"] = map[string]any{"contents": "write"} },
				"untrusted ref": func(w map[string]any) { w["jobs"].(map[string]any)["seed"].(map[string]any)["if"] = "true" },
				"unbounded publisher": func(w map[string]any) {
					steps := w["jobs"].(map[string]any)["seed"].(map[string]any)["steps"].([]any)
					steps[4].(map[string]any)["run"] = "go test ./..."
				},
				"fail open bounds": func(w map[string]any) {
					steps := w["jobs"].(map[string]any)["seed"].(map[string]any)["steps"].([]any)
					steps[4].(map[string]any)["continue-on-error"] = true
				},
				"bootstrap touches seed cache": func(w map[string]any) {
					steps := w["jobs"].(map[string]any)["seed"].(map[string]any)["steps"].([]any)
					steps[1].(map[string]any)["env"] = map[string]any{"GOCACHE": "${{ github.workspace }}/.ci-cache/go-feedback"}
				},
				"bootstrap inherits seed cache": func(w map[string]any) {
					steps := w["jobs"].(map[string]any)["seed"].(map[string]any)["steps"].([]any)
					delete(steps[1].(map[string]any), "env")
				},
				"compiler reuses bootstrap cache": func(w map[string]any) {
					steps := w["jobs"].(map[string]any)["seed"].(map[string]any)["steps"].([]any)
					steps[4].(map[string]any)["env"] = map[string]any{"GOCACHE": "${{ runner.temp }}/feedback-bootstrap"}
				},
				"ABI step skipped": func(w map[string]any) {
					seedStepByName(w["jobs"].(map[string]any)["seed"].(map[string]any)["steps"].([]any), "Select runner cache ABI")["if"] = false
				},
				"reuse oversized archive": func(w map[string]any) {
					steps := w["jobs"].(map[string]any)["seed"].(map[string]any)["steps"].([]any)
					delete(steps[3].(map[string]any)["with"].(map[string]any), "lookup-only")
				},
			} {
				t.Run(name, func(t *testing.T) {
					var changed map[string]any
					if err := yaml.Unmarshal(raw, &changed); err != nil {
						t.Fatal(err)
					}
					mutation(changed)
					if requireFeedbackSeed(changed) == nil {
						t.Fatal("accepted unsafe seed publisher")
					}
				})
			}

		})
	}
}

func seedStepByName(steps []any, name string) map[string]any {
	for _, step := range steps {
		if m := step.(map[string]any); m["name"] == name {
			return m
		}
	}
	return map[string]any{}
}

func requireFeedbackSeedProfile(workflow map[string]any, compact bool) error {
	if compact {
		return requireBackendSeed(workflow)
	}
	cachePath, cachePrefix := ".ci-cache/go-feedback", "go-feedback-v1-"
	expectedEnv := map[string]any{"GOCACHE": "${{ github.workspace }}/" + cachePath}
	packages := "go list -deps -test -export ./internal/cli ./scripts/ci"
	triggers := workflow["on"].(map[string]any)
	if len(triggers) != 2 {
		return fmt.Errorf("seed must run only daily or manually")
	}
	if _, ok := triggers["workflow_dispatch"]; !ok {
		return fmt.Errorf("missing manual seed")
	}
	if _, ok := triggers["schedule"]; !ok {
		return fmt.Errorf("missing daily seed")
	}
	if !reflect.DeepEqual(workflow["permissions"], map[string]any{"contents": "read"}) {
		return fmt.Errorf("seed must be read-only")
	}
	jobs := workflow["jobs"].(map[string]any)
	job := jobs["seed"].(map[string]any)
	if job["runs-on"] != "ubuntu-latest" || job["timeout-minutes"] != 15 || job["continue-on-error"] != nil || job["permissions"] != nil || job["container"] != nil || job["services"] != nil || job["strategy"] != nil || !reflect.DeepEqual(job["defaults"], map[string]any{"run": map[string]any{"working-directory": "source"}}) {
		return fmt.Errorf("seed must retain bounded native execution without masked or privileged overrides")
	}
	if len(jobs) != 1 || job["if"] != "(github.event_name == 'workflow_dispatch' || github.event_name == 'schedule') && github.ref == 'refs/heads/main'" {
		return fmt.Errorf("only trusted main may populate the seed")
	}
	if !reflect.DeepEqual(job["env"], expectedEnv) {
		return fmt.Errorf("seed must use the consumer directory")
	}
	steps := job["steps"].([]any)
	if len(steps) != 6 {
		return fmt.Errorf("unexpected seed preparation or publication")
	}
	checkout := steps[0].(map[string]any)["with"].(map[string]any)
	if checkout["ref"] != "${{ github.sha }}" || checkout["path"] != "source" || checkout["persist-credentials"] != false {
		return fmt.Errorf("seed must use the immutable main SHA without credentials")
	}
	if !reflect.DeepEqual(steps[1].(map[string]any)["env"], map[string]any{"GOCACHE": "${{ runner.temp }}/feedback-bootstrap"}) {
		return fmt.Errorf("setup diagnostics must use a separate temporary bootstrap cache")
	}
	setup := steps[1].(map[string]any)["with"].(map[string]any)
	if setup["cache"] != false || setup["go-version-file"] != "source/go.mod" {
		return fmt.Errorf("seed must select pinned Go without implicit caches")
	}
	if !reflect.DeepEqual(steps[2], runnerReuseABIStep) {
		return fmt.Errorf("seed must always select the runner cache ABI")
	}
	lookup := steps[3].(map[string]any)
	if lookup["uses"] != "actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9" || !reflect.DeepEqual(lookup["with"], map[string]any{
		"path":        cachePath,
		"key":         cachePrefix + "${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-${{ hashFiles('source/go.mod', 'source/go.sum', 'source/scripts/ci/go-tool-modules.txt') }}-${{ github.sha }}",
		"lookup-only": true,
	}) {
		return fmt.Errorf("seed lookup must never restore historical entries or lose compatibility/source identity")
	}
	compile := steps[4].(map[string]any)
	want := "test ! -e \"$GOCACHE\"\nmkdir -p \"$GOCACHE\"\n" + packages + " >/dev/null\n./scripts/ci/run-go-tool.sh actionlint -version\ngo run ./scripts/ci/feedback-reuse-size \"$GOCACHE\"\n"
	if compile["run"] != want || compile["if"] != "steps.feedback-reuse.outputs.cache-hit != 'true'" || compile["continue-on-error"] != nil || compile["env"] != nil {
		return fmt.Errorf("fresh seed must compile without executing tests and pass size bounds")
	}
	save := steps[5].(map[string]any)
	if save["uses"] != "actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9" || save["if"] != "success() && steps.feedback-reuse.outputs.cache-hit != 'true' && (github.event_name == 'workflow_dispatch' || github.event_name == 'schedule' || github.event_name == 'repository_dispatch') && github.ref == 'refs/heads/main'" || !reflect.DeepEqual(save["with"], map[string]any{"path": cachePath, "key": "${{ steps.feedback-reuse.outputs.cache-primary-key }}"}) {
		return fmt.Errorf("only successful bounded main seed may publish")
	}
	return nil
}

// setup-go's actual diagnostic invocation initializes GOCACHE. Exercise the
// workflow's real environment scopes and unchanged fresh-seed guard with Go.
func TestFeedbackSeedSetupDiagnosticsKeepSeedFresh(t *testing.T) {
	for _, name := range []string{"ci-feedback-cache.yml", "ci-feedback-backend-cache.yml"} {
		t.Run(name, func(t *testing.T) {

			workflow, _ := decodeWorkflow[map[string]any](t, name)
			job := workflow["jobs"].(map[string]any)["seed"].(map[string]any)
			steps := job["steps"].([]any)
			setup := steps[1].(map[string]any)
			compile := seedStepByName(steps, "Compile a fresh feedback seed without running tests")["run"].(string)
			prefix, _, found := strings.Cut(compile, "go list ")
			if !found {
				t.Fatal("actual compile guard missing")
			}
			for _, existing := range []bool{false, true} {
				t.Run(fmt.Sprintf("existing-seed-%v", existing), func(t *testing.T) {
					dir := t.TempDir()
					runnerTemp := filepath.Join(dir, "runner-temp")
					workspace := filepath.Join(dir, "workspace")
					for _, p := range []string{runnerTemp, workspace} {
						if err := os.MkdirAll(p, 0700); err != nil {
							t.Fatal(err)
						}
					}
					resolve := func(value string) string {
						return strings.NewReplacer("${{ runner.temp }}", runnerTemp, "${{ github.workspace }}", workspace).Replace(value)
					}
					seed := resolve(job["env"].(map[string]any)["GOCACHE"].(string))
					bootstrap := seed
					if env, ok := setup["env"].(map[string]any); ok {
						bootstrap = resolve(env["GOCACHE"].(string))
					}
					sentinel := filepath.Join(seed, "existing-owned-entry")
					if existing {
						if err := os.MkdirAll(seed, 0700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(sentinel, []byte("preserve"), 0600); err != nil {
							t.Fatal(err)
						}
					}
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					diagnostics := exec.CommandContext(ctx, "go", "env")
					diagnostics.Dir = workspace
					diagnostics.Env = append(os.Environ(), "GOCACHE="+bootstrap, "GOENV=off", "GOTOOLCHAIN=local")
					if flags, ok := job["env"].(map[string]any)["GOFLAGS"].(string); ok {
						diagnostics.Env = append(diagnostics.Env, "GOFLAGS="+flags)
					}
					if err := diagnostics.Run(); err != nil {
						t.Fatal(err)
					}
					if _, err := os.Stat(bootstrap); err != nil {
						t.Fatalf("real setup diagnostic did not initialize bootstrap cache: %v", err)
					}
					guard := exec.CommandContext(ctx, "bash", "-e", "-c", prefix)
					guard.Env = append(os.Environ(), "GOCACHE="+seed)
					output, err := guard.CombinedOutput()
					if (err != nil) != existing {
						t.Fatalf("fresh guard: existing=%v err=%v output=%s", existing, err, output)
					}
					if existing {
						data, err := os.ReadFile(sentinel)
						if err != nil || string(data) != "preserve" {
							t.Fatalf("existing seed modified: %q %v", data, err)
						}
					}
				})
			}

		})
	}
}
