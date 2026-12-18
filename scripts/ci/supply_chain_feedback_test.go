package ci_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The names are the gate's contract: scripts/ci/pr-gate requires exactly one
// job of each name, and refuses a skipped fixtures job unless the selection job
// succeeded.
const (
	supplyChainSelectKey      = "select-supply-chain"
	supplyChainSelectName     = "select supply-chain fixtures"
	supplyChainFixturesKey    = "replay"
	eligibleFeedbackGuard     = prefilterGuard + " && (" + supplyChainMetadataGuard + ")"
	supplyChainFixturesName   = "supply-chain fixtures"
	supplyChainMetadataGuard  = "github.event.action != 'edited' || github.event.changes.base.ref.from != ''"
	supplyChainFixturesGuard  = "(github.event.action != 'edited' || github.event.changes.base.ref.from != '') && needs.select-supply-chain.outputs.run == 'true'"
	supplyChainReplayCommand  = `"$RUNNER_TEMP/run-job-steps" .github/workflows/ci.yml supply-chain-checks "$LANE"`
	supplyChainBuildCommand   = `go build -o "$RUNNER_TEMP/run-job-steps" ./scripts/ci/run-job-steps`
	supplyChainDropTooling    = "rm -rf feedback-tools"
	supplyChainFixturesBudget = 20
)

// prefilterGuard is the runner-free, API-free event-payload prefilter that
// replaced the eligibility job: same-repo head, the `vouched` label, or an author
// association with landed work. It saves runner minutes only. The gates recheck
// the vouch live from main, and treat a prefilter-skipped run as no evidence.
const prefilterGuard = "(github.event.pull_request.head.repo.full_name == github.repository || contains(github.event.pull_request.labels.*.name, 'vouched') || contains(fromJSON('[\"OWNER\",\"MEMBER\",\"COLLABORATOR\",\"CONTRIBUTOR\"]'), github.event.pull_request.author_association))"

func requireSupplyChainFeedbackJobs(raw []byte) error {
	var got struct {
		Jobs map[string]struct {
			Name     string            `yaml:"name"`
			If       string            `yaml:"if"`
			Needs    any               `yaml:"needs"`
			Timeout  int               `yaml:"timeout-minutes"`
			Continue bool              `yaml:"continue-on-error"`
			Strategy map[string]any    `yaml:"strategy"`
			Outputs  map[string]string `yaml:"outputs"`
			Env      map[string]string `yaml:"env"`
			Steps    []struct {
				Name      string            `yaml:"name"`
				ID        string            `yaml:"id"`
				Directory string            `yaml:"working-directory"`
				Env       map[string]string `yaml:"env"`
				Run       string            `yaml:"run"`
				Uses      string            `yaml:"uses"`
				If        string            `yaml:"if"`
				With      map[string]string `yaml:"with"`
				Continue  bool              `yaml:"continue-on-error"`
				Timeout   int               `yaml:"timeout-minutes"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &got); err != nil {
		return err
	}
	selection, ok := got.Jobs[supplyChainSelectKey]
	if !ok || selection.Name != supplyChainSelectName {
		return fmt.Errorf("the gate requires the selection job named %q", supplyChainSelectName)
	}
	fixtures, ok := got.Jobs[supplyChainFixturesKey]
	if !ok || fixtures.Name != "replay (${{ matrix.lane }})" {
		return fmt.Errorf("the gate requires the fixtures job named %q", supplyChainFixturesName)
	}
	if selection.Needs != nil || selection.If != eligibleFeedbackGuard || !strings.HasPrefix(fixtures.If, "("+supplyChainMetadataGuard+")") {
		return fmt.Errorf("metadata-only edits must skip the supply-chain jobs like the feedback job")
	}
	if fixtures.If != supplyChainFixturesGuard || !reflect.DeepEqual(fixtures.Needs, supplyChainSelectKey) {
		return fmt.Errorf("the fixtures run only when the selection job selects them")
	}
	verdict := got.Jobs["supply-chain-fixtures"]
	if verdict.Name != supplyChainFixturesName || verdict.Continue || verdict.Strategy != nil ||
		verdict.If != "${{ !cancelled() && needs.select-supply-chain.outputs.run == 'true' }}" ||
		!reflect.DeepEqual(verdict.Needs, []interface{}{"select-supply-chain", "replay"}) ||
		len(verdict.Steps) != 1 || verdict.Steps[0].If != "" || verdict.Steps[0].Continue ||
		verdict.Steps[0].Env["RESULT"] != "${{ needs.replay.result }}" ||
		verdict.Steps[0].Run != `test "$RESULT" = success` {
		return fmt.Errorf("missing required replay aggregate")
	}
	want := map[string]interface{}{"fail-fast": false, "matrix": map[string]interface{}{"lane": []interface{}{"chart", "trust", "policy", "release"}}}
	if selection.Continue || fixtures.Continue || selection.Strategy != nil || !reflect.DeepEqual(fixtures.Strategy, want) {
		return fmt.Errorf("all four fixture lanes must be independently required")
	}
	if selection.Timeout != 3 || fixtures.Timeout != supplyChainFixturesBudget {
		return fmt.Errorf("the supply-chain jobs keep their own bounded timeouts")
	}
	if selection.Outputs["run"] != "${{ steps.select.outputs.run }}" {
		return fmt.Errorf("selection must publish run for the fixtures job")
	}
	if len(selection.Steps) != 2 || selection.Steps[0].With["ref"] != "${{ github.sha }}" || selection.Steps[0].With["fetch-depth"] != "2" || selection.Steps[0].With["persist-credentials"] != "false" {
		return fmt.Errorf("selection must read the merge commit and both parents without credentials")
	}
	pick := selection.Steps[1]
	if pick.ID != "select" || pick.If != "" || pick.Continue || !strings.Contains(pick.Run, `test "$(git rev-parse HEAD^2)" = "$PR_HEAD"`) || !strings.Contains(pick.Run, "HEAD^1:scripts/ci/select-supply-chain-fixtures.sh") || strings.Contains(pick.Run, "./scripts/ci/select-supply-chain-fixtures.sh") || selection.Env["PR_HEAD"] != "${{ github.event.pull_request.head.sha }}" {
		return fmt.Errorf("selection must bind the merge commit to the PR head and run the base commit selector, not the PR copy")
	}
	if len(fixtures.Steps) < 3 || fixtures.Steps[0].With["ref"] != "${{ github.event.pull_request.head.sha }}" || fixtures.Steps[0].With["persist-credentials"] != "false" {
		return fmt.Errorf("the fixtures must test the exact PR head without credentials")
	}
	last := fixtures.Steps[len(fixtures.Steps)-1]
	if last.If != "" || last.Continue || last.Run != supplyChainReplayCommand || last.Env["LANE"] != "${{ matrix.lane }}" {
		return fmt.Errorf("the fixtures job must replay the ci.yml job's steps")
	}
	// The ci.yml job starts from a clean tree, and fixtures such as floor_test.sh refuse a dirty one under CI.
	if drop := fixtures.Steps[len(fixtures.Steps)-2]; drop.If != "" || drop.Run != supplyChainDropTooling {
		return fmt.Errorf("the fixtures job must remove the feedback-tools checkout before the replay")
	}
	// The replayer is built from the trusted tooling checkout before it is removed, so a
	// PR head that predates the lane argument still replays: the built binary, not the
	// head's runner, reads the head's ci.yml.
	if build := fixtures.Steps[len(fixtures.Steps)-3]; build.If != "" || build.Continue || build.Run != supplyChainBuildCommand || build.Directory != "feedback-tools" {
		return fmt.Errorf("the fixtures job must build run-job-steps from the immutable feedback-tools before removing it")
	}
	for _, step := range fixtures.Steps {
		if strings.Contains(step.Run, "go run ./scripts/ci/run-job-steps") {
			return fmt.Errorf("the PR head's own run-job-steps must never replay the PR head")
		}
		if step.Name == "Restore shared test Go cache" && step.Timeout != 2 {
			return fmt.Errorf("the shared test Go cache restore must be bounded at two minutes")
		}
	}
	// The replayed job fetches Cosign and Helm, so the fixtures job restores both read-only, bounded, before the replay.
	pinnedRestores := []string{"Restore pinned Cosign", "Restore pinned Helm archive"}
	for _, name := range pinnedRestores {
		found := false
		for i, step := range fixtures.Steps[:len(fixtures.Steps)-2] {
			if step.Name == name {
				found = true
				if !strings.HasPrefix(step.Uses, "actions/cache/restore@") || step.Timeout != 1 || i == 0 {
					return fmt.Errorf("%q must be a read-only cache restore with timeout-minutes: 1 after the checkout", name)
				}
			}
		}
		if !found {
			return fmt.Errorf("the fixtures job must run %q before the replay", name)
		}
	}
	// Only the pinned-tool restores may fail open: a restore timeout then falls back to the download
	// fetch-pinned-tool.sh verifies. Every other step, cleanup and replay included, fails the job.
	for _, step := range fixtures.Steps {
		if step.Continue != slices.Contains(pinnedRestores, step.Name) || strings.Contains(step.Uses, "cache/save") {
			return fmt.Errorf("step %q: only the pinned-tool restores set continue-on-error, and no step writes a cache", step.Name)
		}
	}
	return nil
}

func TestFeedbackSupplyChainJobsAndMutations(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/ci-feedback.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := requireSupplyChainFeedbackJobs(raw); err != nil {
		t.Fatal(err)
	}
	job := func(w map[string]any, key string) map[string]any {
		return w["jobs"].(map[string]any)[key].(map[string]any)
	}
	fixtureStep := func(w map[string]any, name string) map[string]any {
		for _, s := range job(w, supplyChainFixturesKey)["steps"].([]any) {
			if step := s.(map[string]any); step["name"] == name {
				return step
			}
		}
		t.Fatalf("the fixtures job has no step %q", name)
		return nil
	}
	for name, mutation := range map[string]func(map[string]any){
		"aggregate bypasses replay":          func(w map[string]interface{}) { delete(job(w, "supply-chain-fixtures"), "needs") },
		"selection loses the metadata guard": func(w map[string]any) { delete(job(w, supplyChainSelectKey), "if") },
		"fixtures lose the metadata guard": func(w map[string]any) {
			job(w, supplyChainFixturesKey)["if"] = "needs.select-supply-chain.outputs.run == 'true'"
		},
		"fixtures ignore the selection":         func(w map[string]any) { job(w, supplyChainFixturesKey)["if"] = "(" + supplyChainMetadataGuard + ")" },
		"fixtures lose the guard entirely":      func(w map[string]any) { delete(job(w, supplyChainFixturesKey), "if") },
		"selection renamed":                     func(w map[string]any) { job(w, supplyChainSelectKey)["name"] = "select fixtures" },
		"fixtures renamed":                      func(w map[string]any) { job(w, supplyChainFixturesKey)["name"] = "fixtures" },
		"selection removed":                     func(w map[string]any) { delete(w["jobs"].(map[string]any), supplyChainSelectKey) },
		"fixtures removed":                      func(w map[string]any) { delete(w["jobs"].(map[string]any), supplyChainFixturesKey) },
		"fixtures no longer need the selection": func(w map[string]any) { delete(job(w, supplyChainFixturesKey), "needs") },
		"fixtures timeout raised": func(w map[string]any) {
			job(w, supplyChainFixturesKey)["timeout-minutes"] = supplyChainFixturesBudget + 10
		},
		"fixtures fail open": func(w map[string]any) { job(w, supplyChainFixturesKey)["continue-on-error"] = true },
		"fixtures turned into a matrix lane": func(w map[string]any) {
			job(w, supplyChainFixturesKey)["strategy"] = map[string]any{"matrix": map[string]any{"lane": []any{"a"}}}
		},
		"selection runs the PR's own selector": func(w map[string]any) {
			steps := job(w, supplyChainSelectKey)["steps"].([]any)
			steps[1].(map[string]any)["run"] = "set -eu\ntest \"$(git rev-parse HEAD^2)\" = \"$PR_HEAD\"\n./scripts/ci/select-supply-chain-fixtures.sh | tee -a \"$GITHUB_OUTPUT\""
		},
		"selection not bound to the PR head": func(w map[string]any) { job(w, supplyChainSelectKey)["env"] = map[string]any{"PR_HEAD": "x"} },
		"fixtures lose the Cosign restore": func(w map[string]any) {
			steps := job(w, supplyChainFixturesKey)["steps"].([]any)
			for _, s := range steps {
				if s.(map[string]any)["name"] == "Restore pinned Cosign" {
					s.(map[string]any)["name"] = "Something else"
				}
			}
		},
		"Cosign restore fails the job again": func(w map[string]any) {
			delete(fixtureStep(w, "Restore pinned Cosign"), "continue-on-error")
		},
		"Helm restore fails the job again": func(w map[string]any) {
			delete(fixtureStep(w, "Restore pinned Helm archive"), "continue-on-error")
		},
		"module cache restore fails open": func(w map[string]any) {
			fixtureStep(w, "Restore shared Go module cache")["continue-on-error"] = true
		},
		"tooling cleanup fails open": func(w map[string]any) {
			fixtureStep(w, "Remove the tooling checkout before the replay")["continue-on-error"] = true
		},
		"replay fails open": func(w map[string]any) {
			fixtureStep(w, "Replay the supply-chain-checks job steps")["continue-on-error"] = true
		},
		"Helm restore unbounded": func(w map[string]any) {
			for _, s := range job(w, supplyChainFixturesKey)["steps"].([]any) {
				if s.(map[string]any)["name"] == "Restore pinned Helm archive" {
					s.(map[string]any)["timeout-minutes"] = 10
				}
			}
		},
		"replay replaced": func(w map[string]any) {
			steps := job(w, supplyChainFixturesKey)["steps"].([]any)
			steps[len(steps)-1].(map[string]any)["run"] = "true"
		},
	} {
		t.Run(name, func(t *testing.T) {
			var workflow map[string]any
			if err := yaml.Unmarshal(raw, &workflow); err != nil {
				t.Fatal(err)
			}
			mutation(workflow)
			changed, err := yaml.Marshal(workflow)
			if err != nil {
				t.Fatal(err)
			}
			if requireSupplyChainFeedbackJobs(changed) == nil {
				t.Fatal("unsafe supply-chain job configuration escaped the contract")
			}
			if requireFeedbackWorkflow(changed) == nil {
				t.Fatal("the feedback workflow contract accepted it")
			}
		})
	}
}

func TestFeedbackSupplyChainReplayStartsFromACleanTree(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/ci-feedback.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow map[string]any
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	fixtures := workflow["jobs"].(map[string]any)[supplyChainFixturesKey].(map[string]any)
	steps := fixtures["steps"].([]any)
	fixtures["steps"] = append(append([]any{}, steps[:len(steps)-2]...), steps[len(steps)-1])
	changed, err := yaml.Marshal(workflow)
	if err != nil {
		t.Fatal(err)
	}
	if requireSupplyChainFeedbackJobs(changed) == nil {
		t.Fatal("a replay that keeps the feedback-tools checkout in the tree escaped the contract")
	}
}

// The selection step runs the base commit's selector. Only a base whose
// ci-feedback.yml predates the selection job may fall back, and then the
// fixtures run; a base with the job but no selector fails closed.
func TestSelectSupplyChainRunsTheBaseSelectorOrBootstraps(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/ci-feedback.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var w struct {
		Jobs map[string]struct {
			Steps []struct {
				ID  string `yaml:"id"`
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &w); err != nil {
		t.Fatal(err)
	}
	var step string
	for _, s := range w.Jobs[supplyChainSelectKey].Steps {
		if s.ID == "select" {
			step = s.Run
		}
	}
	if step == "" {
		t.Fatal("no select step")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"} {
		t.Setenv(name, "") // a hook's git environment would point git at the outer repository
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	const withJob = "jobs:\n  select-supply-chain:\n    name: x\n"
	for name, tc := range map[string]struct {
		base map[string]string
		want string // "" means the step must fail
	}{
		"base selector decides":            {map[string]string{"scripts/ci/select-supply-chain-fixtures.sh": "echo run=false\n", ".github/workflows/ci-feedback.yml": withJob}, "run=false\n"},
		"bootstrap base runs the fixtures": {map[string]string{".github/workflows/ci-feedback.yml": "jobs:\n  feedback:\n    name: x\n"}, "run=true\n"},
		"base job without its selector":    {map[string]string{".github/workflows/ci-feedback.yml": withJob}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			repo, tmp := t.TempDir(), t.TempDir()
			git := func(args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "init.defaultBranch=base"}, args...)...)
				cmd.Dir = repo
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			write := func(path, body string) {
				t.Helper()
				full := filepath.Join(repo, path)
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			git("init", "-q")
			for path, body := range tc.base {
				write(path, body)
			}
			git("add", "-A")
			git("commit", "-q", "-m", "base")
			git("checkout", "-q", "-b", "pr")
			// The PR carries the selector, which must never be the copy that runs.
			write("scripts/ci/select-supply-chain-fixtures.sh", "echo run=pr-copy\n")
			git("add", "-A")
			git("commit", "-q", "-m", "pr")
			head := git("rev-parse", "HEAD")
			git("checkout", "-q", "base")
			git("merge", "-q", "--no-ff", "-m", "merge", "pr")
			output := filepath.Join(tmp, "output")
			cmd := exec.CommandContext(t.Context(), "bash", "-c", step)
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "PR_HEAD="+head, "RUNNER_TEMP="+tmp, "GITHUB_OUTPUT="+output, "GITHUB_STEP_SUMMARY="+filepath.Join(tmp, "summary"))
			out, err := cmd.CombinedOutput()
			if tc.want == "" {
				if err == nil {
					t.Fatalf("the step passed without a base selector:\n%s", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("step failed: %v\n%s", err, out)
			}
			got, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("GITHUB_OUTPUT = %q, want %q", got, tc.want)
			}
		})
	}
}
