package ci_test

import (
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

type docsQueueFixture struct {
	dir, base, head, candidate string
	metadata                   map[string]any
}

func (f *docsQueueFixture) git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = f.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *docsQueueFixture) write(t *testing.T, path, content string) {
	t.Helper()
	path = filepath.Join(f.dir, path)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeExecutable(path, []byte(content)); err != nil {
		t.Fatal(err)
	}
}

func (f *docsQueueFixture) remove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.dir, path)); err != nil {
		t.Fatal(err)
	}
}

// newQueueRepository holds the queue base's real CI tools, not yet committed.
func newQueueRepository(t *testing.T) *docsQueueFixture {
	t.Helper()
	f := &docsQueueFixture{dir: t.TempDir()}
	f.git(t, "init", "-q")
	f.git(t, "config", "user.name", "Fixture")
	f.git(t, "config", "user.email", "fixture@example.test")
	f.git(t, "config", "commit.gpgsign", "false")
	for _, path := range []string{"classify-changed-paths.sh", "ci-job-registry.json", "check-required-jobs.sh", "plan-merge-group.sh", "go-affected-packages.sh"} {
		data, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci", path))
		if err != nil {
			t.Fatal(err)
		}
		f.write(t, "scripts/ci/"+path, string(data))
	}
	return f
}

func newDocsQueueFixture(t *testing.T, paths []string) *docsQueueFixture {
	t.Helper()
	f := newQueueRepository(t)
	f.write(t, "docs/old.md", "base\n")
	f.write(t, "internal/example/value.go", "package example\n")
	f.git(t, "add", ".")
	f.git(t, "commit", "-qm", "base")
	f.base = f.git(t, "rev-parse", "HEAD")
	f.git(t, "checkout", "-qb", "feature")
	for _, path := range paths {
		if strings.HasPrefix(path, "delete:") {
			if err := os.Remove(filepath.Join(f.dir, strings.TrimPrefix(path, "delete:"))); err != nil {
				t.Fatal(err)
			}
		} else {
			f.write(t, path, "changed\n")
		}
	}
	f.git(t, "add", ".")
	f.git(t, "commit", "--allow-empty", "-qm", "change")
	f.head = f.git(t, "rev-parse", "HEAD")
	f.git(t, "checkout", "-q", "--detach", f.base)
	f.git(t, "merge", "--no-ff", "-qm", "queue candidate", f.head)
	f.candidate = f.git(t, "rev-parse", "HEAD")
	f.metadata = map[string]any{
		"number": 7, "state": "open", "labels": []any{},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "Hikyo-Org/Hikyo"}},
		"head": map[string]any{"sha": f.head, "ref": "feature/docs", "repo": map[string]any{"id": 8}},
		"user": map[string]any{"id": 10, "login": "contributor", "type": "User"},
	}
	f.write(t, "bin/gh", "#!/bin/sh\nset -eu\ntest \"$1\" = api\ntest \"$2\" = repos/Hikyo-Org/Hikyo/pulls/7\ncat \"$QUEUE_FIXTURE_METADATA\"\n")
	return f
}

func (f *docsQueueFixture) env(t *testing.T) []string {
	t.Helper()
	data, err := json.Marshal(f.metadata, jsonwire.Stable)
	if err != nil {
		t.Fatal(err)
	}
	f.write(t, "metadata.json", string(data))
	if err := os.MkdirAll(filepath.Join(f.dir, "runner"), 0700); err != nil {
		t.Fatal(err)
	}
	return append(os.Environ(),
		"PATH="+filepath.Join(f.dir, "bin")+":"+os.Getenv("PATH"),
		"QUEUE_FIXTURE_METADATA="+filepath.Join(f.dir, "metadata.json"),
		"BASE_SHA="+f.base, "SOURCE_REVISION="+f.candidate,
		"GITHUB_REPOSITORY=Hikyo-Org/Hikyo", "GITHUB_REF=refs/heads/gh-readonly-queue/main/pr-7-"+f.base,
		"EVENT_NAME=merge_group", "GITHUB_EVENT_NAME=merge_group", "DEVELOPMENT=false", "HEAD_SHA="+f.head,
		"RUNNER_TEMP="+filepath.Join(f.dir, "runner"), "GITHUB_OUTPUT="+filepath.Join(f.dir, "output"),
		"GITHUB_STEP_SUMMARY="+filepath.Join(f.dir, "summary"), "DEFAULT_BRANCH=main",
	)
}

func TestDocsQueuePlanFallsBackForEveryUncertainBoundary(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, mode string
		paths      []string
		mutate     func(*docsQueueFixture)
	}{
		{name: "root document", mode: "docs", paths: []string{"SUPPORT.md"}},
		{name: "docs release promotion", mode: "full", paths: []string{"SUPPORT.md"}, mutate: func(f *docsQueueFixture) { f.metadata["head"].(map[string]any)["ref"] = "release/1.2.3" }},
		{name: "missing head branch", mode: "full", paths: []string{"SUPPORT.md"}, mutate: func(f *docsQueueFixture) { delete(f.metadata["head"].(map[string]any), "ref") }},
		{name: "image", mode: "docs", paths: []string{"docs/assets/sponsors/logo.png"}},
		{name: "landing", mode: "docs", paths: []string{"docs/site/src/pages/index.astro"}},
		{name: "deleted docs", mode: "full", paths: []string{"delete:docs/old.md"}},
		{name: "backend", mode: "full", paths: []string{"internal/example/value.go"}},
		{name: "code moved to docs", mode: "full", paths: []string{"delete:internal/example/value.go", "docs/old-code.md"}},
		{name: "mixed", mode: "full", paths: []string{"SUPPORT.md", "web/src/page.tsx"}},
		{name: "site dependency", mode: "full", paths: []string{"docs/site/package.json"}},
		{name: "site config", mode: "full", paths: []string{"docs/site/astro.config.mjs"}},
		{name: "shared app CSP checker", mode: "full", paths: []string{"docs/site/scripts/test-csp.mjs"}},
		{name: "unknown site executable helper", mode: "full", paths: []string{"docs/site/scripts/new-build-helper.mjs"}},
		{name: "floor policy", mode: "full", paths: []string{"docs/release/measurements/derate.json"}},
		{name: "acceptance ledger", mode: "full", paths: []string{"docs/release/acceptance-1.0.md"}},
		{name: "MVP acceptance inputs", mode: "full", paths: []string{"docs/adr/mvp-boundary.md"}},
		{name: "SAML acceptance inputs", mode: "full", paths: []string{"docs/adr/saml-sp.md"}},
		{name: "SCIM acceptance inputs", mode: "full", paths: []string{"docs/adr/scim-provisioning.md"}},
		{name: "scanning acceptance inputs", mode: "full", paths: []string{"docs/adr/secret-scanning.md"}},
		{name: "runtime image", mode: "full", paths: []string{"web/public/logo.png"}},
		{name: "newline path", mode: "full", paths: []string{"docs/site/file\nREADME.md"}},
		{name: "empty", mode: "full"},
		{name: "dependabot human rerun", mode: "full", paths: []string{"SUPPORT.md"}, mutate: func(f *docsQueueFixture) {
			f.metadata["user"] = map[string]any{"id": 42, "login": "dependabot[bot]", "type": "Bot"}
		}},
		{name: "unknown author", mode: "full", paths: []string{"SUPPORT.md"}, mutate: func(f *docsQueueFixture) { delete(f.metadata, "user") }},
		{name: "force full", mode: "full", paths: []string{"SUPPORT.md"}, mutate: func(f *docsQueueFixture) {
			f.metadata["labels"] = []any{map[string]any{"name": "ci:full"}}
		}},
		{name: "changed head", mode: "full", paths: []string{"SUPPORT.md"}, mutate: func(f *docsQueueFixture) {
			f.metadata["head"] = map[string]any{"sha": strings.Repeat("f", 40), "repo": map[string]any{"id": 8}}
		}},
		{name: "other PR", mode: "full", paths: []string{"SUPPORT.md"}, mutate: func(f *docsQueueFixture) { f.metadata["number"] = 8 }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newDocsQueueFixture(t, tt.paths)
			if tt.mutate != nil {
				tt.mutate(f)
			}
			cmd := exec.Command("bash", filepath.Join(repositoryRoot(t), "scripts/ci/plan-merge-group.sh"))
			cmd.Dir, cmd.Env = f.dir, f.env(t)
			// Like the workflow, read the decision from stdout; refusal reasons go to stderr.
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("plan: %v %s", err, out)
			}
			var result struct {
				Mode string `json:"mode"`
			}
			if err := json.Unmarshal(out, &result); err != nil || result.Mode != tt.mode {
				t.Fatalf("want %s, got %s (%v)", tt.mode, out, err)
			}
		})
	}
}

func TestDocsQueueWorkflowUsesTrustedPlanAndRecomputesGate(t *testing.T) {
	workflow, _ := decodeWorkflow[mainValidationWorkflow](t, "ci.yml")
	var classify, gate string
	for _, step := range workflow.Jobs["changes"].Steps {
		if step.Name == "Classify changed paths" {
			classify = step.Run
		}
	}
	for _, step := range workflow.Jobs["ci-required"].Steps {
		if step.Name == "Require every validation job" {
			gate = step.Run
		}
	}
	if classify == "" || gate == "" {
		t.Fatal("missing workflow steps")
	}
	f := newDocsQueueFixture(t, []string{"SUPPORT.md"})
	// Poison the checkout copies: both actual YAML steps must extract base tools.
	for _, name := range []string{"plan-merge-group.sh", "classify-changed-paths.sh", "check-required-jobs.sh"} {
		f.write(t, "scripts/ci/"+name, "#!/bin/sh\necho candidate-tool-executed >&2\nexit 91\n")
	}
	run := func(script string, extra ...string) ([]byte, error) {
		cmd := exec.Command("bash", "-euo", "pipefail", "-c", script)
		cmd.Dir, cmd.Env = f.dir, append(f.env(t), extra...)
		return cmd.CombinedOutput()
	}
	if out, err := run(classify); err != nil {
		t.Fatalf("trusted classify: %v %s", err, out)
	}
	output, err := os.ReadFile(filepath.Join(f.dir, "output"))
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.TrimSpace(strings.TrimPrefix(string(output), "plan="))
	results := map[string]map[string]string{}
	var registry registry
	data, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci/ci-job-registry.json"))
	if err != nil || json.Unmarshal(data, &registry) != nil {
		t.Fatal("read registry")
	}
	for name, rule := range registry.Jobs {
		if !directGate(rule.RequiredGate) {
			continue
		}
		result := "skipped"
		if rule.RequiredGate == "always" || name == "docs" {
			result = "success"
		}
		results[name] = map[string]string{"result": result}
	}
	needs, err := json.Marshal(results, jsonwire.Stable)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := run(gate, "PLAN_JSON="+plan, "NEEDS_JSON="+string(needs)); err != nil {
		t.Fatalf("trusted docs gate: %v %s", err, out)
	}
	// Adding ci:full between planning and aggregation invalidates docs skips.
	f.metadata["labels"] = []any{map[string]any{"name": "ci:full"}}
	if out, err := run(gate, "PLAN_JSON="+plan, "NEEDS_JSON="+string(needs)); err == nil || strings.Contains(string(out), "candidate-tool-executed") {
		t.Fatalf("changed policy must block without candidate tools: %v %s", err, out)
	}
}

func TestDocsQueueFullValidationDoesNotRequireMetadataReauthorization(t *testing.T) {
	t.Parallel()
	workflow, _ := decodeWorkflow[mainValidationWorkflow](t, "ci.yml")
	var classify, gate string
	for _, step := range workflow.Jobs["changes"].Steps {
		if step.Name == "Classify changed paths" {
			classify = step.Run
		}
	}
	for _, step := range workflow.Jobs["ci-required"].Steps {
		if step.Name == "Require every validation job" {
			gate = step.Run
		}
	}
	if classify == "" || gate == "" {
		t.Fatal("missing workflow steps")
	}
	var rules registry
	data, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci/ci-job-registry.json"))
	if err != nil || json.Unmarshal(data, &rules) != nil {
		t.Fatal("read registry")
	}
	full := map[string]bool{}
	for _, key := range rules.PathClasses["full"] {
		full[key] = true
	}
	results := map[string]map[string]string{}
	for name, rule := range rules.Jobs {
		if directGate(rule.RequiredGate) {
			results[name] = map[string]string{"result": expectedResult(rule, "merge_group", full)}
		}
	}
	encode := func(value any) string {
		t.Helper()
		data, err := json.Marshal(value, jsonwire.Stable)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, scenario := range []string{"full with docs metadata", "metadata API recovers", "ci:full label removed"} {
		t.Run(scenario, func(t *testing.T) {
			f := newDocsQueueFixture(t, []string{"SUPPORT.md"})
			gh, err := os.ReadFile(filepath.Join(f.dir, "bin/gh"))
			if err != nil {
				t.Fatal(err)
			}
			run := func(script string, extra ...string) ([]byte, error) {
				cmd := exec.Command("bash", "-euo", "pipefail", "-c", script)
				cmd.Dir, cmd.Env = f.dir, append(f.env(t), extra...)
				return cmd.CombinedOutput()
			}
			plan := encode(full)
			if scenario != "full with docs metadata" {
				if scenario == "metadata API recovers" {
					f.write(t, "bin/gh", "#!/bin/sh\nexit 1\n")
				} else {
					f.metadata["labels"] = []any{map[string]any{"name": "ci:full"}}
				}
				if out, err := run(classify); err != nil {
					t.Fatalf("initial full planning: %v %s", err, out)
				}
				output, err := os.ReadFile(filepath.Join(f.dir, "output"))
				if err != nil {
					t.Fatal(err)
				}
				plan = strings.TrimSpace(strings.TrimPrefix(string(output), "plan="))
				var actual map[string]bool
				if err := json.Unmarshal([]byte(plan), &actual); err != nil || encode(actual) != encode(full) {
					t.Fatalf("expected actual workflow to retain full plan, got %s: %v", plan, err)
				}
			}
			// Metadata now permits a docs-only plan, but every job already ran.
			f.metadata["labels"] = []any{}
			f.write(t, "bin/gh", strings.Replace(string(gh), "set -eu\n", "set -eu\ntouch \"$QUEUE_FIXTURE_METADATA.queried\"\n", 1))
			if out, err := run(gate, "PLAN_JSON="+plan, "NEEDS_JSON="+encode(results)); err != nil {
				t.Fatalf("successful full validation must survive metadata changes: %v %s", err, out)
			}
			if _, err := os.Stat(filepath.Join(f.dir, "metadata.json.queried")); !os.IsNotExist(err) {
				t.Fatal("full validation unnecessarily queried PR metadata")
			}
			// Skipping metadata authorization must not skip trusted plan/result validation.
			for _, invalid := range []string{"not-json", "{}", `{"docs":true}`, strings.Replace(plan, `"docs":true`, `"docs":null`, 1), strings.ReplaceAll(plan, "true", "false")} {
				if out, err := run(gate, "PLAN_JSON="+invalid, "NEEDS_JSON="+encode(results)); err == nil {
					t.Fatalf("invalid plan accepted: %s %s", invalid, out)
				}
			}
			results["docs"]["result"] = "failure"
			if out, err := run(gate, "PLAN_JSON="+plan, "NEEDS_JSON="+encode(results)); err == nil {
				t.Fatalf("failed full-suite job accepted: %s", out)
			}
			results["docs"]["result"] = "success"
		})
	}
}

// The gate accepts a narrowed promotion only when the base's planner, run again,
// still returns that plan (docs/adr/ci-coverage-cuts.md, cut 7). The planner's
// own rules are tested with the real verifier in scripts/ci/source-proof.
func TestPromotionQueueGateRecomputesTheBasePlan(t *testing.T) {
	workflow, _ := decodeWorkflow[mainValidationWorkflow](t, "ci.yml")
	var gate string
	for _, name := range []string{"changes", "ci-required"} {
		for i, step := range workflow.Jobs[name].Steps {
			if step.Name != "Classify changed paths" && step.Name != "Require every validation job" {
				continue
			}
			gate = step.Run
			setup := workflow.Jobs[name].Steps[i-1]
			if !strings.HasPrefix(setup.Uses, "actions/setup-go@") || setup.If != "github.event_name == 'merge_group'" || setup.With["cache"] != "false" {
				t.Fatalf("%s must install Go right before it runs the queue planner", name)
			}
		}
	}
	data, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci/ci-job-registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rules registry
	if err := json.Unmarshal(data, &rules); err != nil {
		t.Fatal(err)
	}
	plan := func(domains ...string) map[string]bool {
		result := map[string]bool{}
		for _, key := range rules.PathClasses["full"] {
			result[key] = slices.Contains(domains, key)
		}
		return result
	}
	encode := func(value any) string {
		t.Helper()
		data, err := json.Marshal(value, jsonwire.Stable)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	promotion := plan(promotionDomains...)
	for _, tt := range []struct {
		name, mode string
		decision   map[string]bool
		override   map[string]string
		accept     bool
	}{
		{name: "same plan again", mode: "promotion", decision: promotion, accept: true},
		{name: "proof lost since planning", mode: "full", decision: plan(rules.PathClasses["full"]...)},
		{name: "unknown mode", mode: "other", decision: promotion},
		{name: "another plan", mode: "promotion", decision: plan("race")},
		{name: "failed race shard", mode: "promotion", decision: promotion, override: map[string]string{"race_shard": "failure"}},
		{name: "skipped supply-chain checks", mode: "promotion", decision: promotion, override: map[string]string{"supply-chain-checks": "skipped"}},
		{name: "failed vulnerability scan", mode: "promotion", decision: promotion, override: map[string]string{"web-go": "failure"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newDocsQueueFixture(t, []string{"README.md"})
			f.git(t, "checkout", "-q", "--detach", f.base)
			f.write(t, "scripts/ci/plan-merge-group.sh", "#!/bin/sh\nprintf '%s\\n' '"+encode(map[string]any{"mode": tt.mode, "plan": tt.decision})+"'\n")
			f.git(t, "commit", "-qam", "base planner")
			f.base = f.git(t, "rev-parse", "HEAD")
			results := map[string]map[string]string{}
			for name, rule := range rules.Jobs {
				if directGate(rule.RequiredGate) {
					results[name] = map[string]string{"result": expectedResult(rule, "merge_group_promotion", promotion)}
				}
			}
			for name, result := range tt.override {
				results[name]["result"] = result
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-euo", "pipefail", "-c", gate)
			cmd.Dir, cmd.Env = f.dir, append(f.env(t), "PLAN_JSON="+encode(promotion), "NEEDS_JSON="+encode(results))
			out, err := cmd.CombinedOutput()
			if (err == nil) != tt.accept {
				t.Fatalf("accept=%v, got %v: %s", tt.accept, err, out)
			}
		})
	}
}

// newAffectedFixture is a merge group on a Go module: a product package, a script
// package with an importer, and a script package a product test imports. The base's
// history ends in one product change followed by the given number of CI-only ones.
func newAffectedFixture(t *testing.T, ciOnly int, changes map[string]string) *docsQueueFixture {
	t.Helper()
	f := newQueueRepository(t)
	source := func(name, imports string) string {
		if imports != "" {
			imports = "import _ \"example.test/hikyo/" + imports + "\"\n"
		}
		return "package " + name + "\n" + imports
	}
	test := func(name string) string {
		return "package " + name + "\nimport \"testing\"\nfunc TestOne(t *testing.T) {}\n"
	}
	commit := func(message string, files map[string]string) {
		for path, content := range files {
			f.write(t, path, content)
		}
		f.git(t, "add", ".")
		f.git(t, "commit", "-qm", message)
	}
	commit("root", map[string]string{
		"go.mod":                        "module example.test/hikyo\ngo 1.27\n",
		"internal/product/product.go":   source("product", ""),
		"internal/guard/guard.go":       source("guard", "scripts/ci/guarded"),
		"internal/guard/guard_test.go":  test("guard"),
		"scripts/ci/guarded/guarded.go": source("guarded", ""),
		"scripts/ci/tool/tool.go":       source("tool", ""),
		"scripts/ci/tool/tool_test.go":  test("tool"),
		"scripts/ci/user/user.go":       source("user", "scripts/ci/tool"),
		"scripts/ci/user/user_test.go":  test("user"),
		"scripts/ci/other/other.go":     source("other", ""),
		"scripts/ci/other/x_test.go":    test("other"),
	})
	commit("product change", map[string]string{"internal/product/more.go": source("product", "")})
	for index := range ciOnly {
		commit("ci change", map[string]string{".github/workflows/nightly.yml": strings.Repeat("#\n", index+1)})
	}
	f.base = f.git(t, "rev-parse", "HEAD")
	f.metadata = map[string]any{
		"number": 7, "state": "open", "labels": []any{},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "Hikyo-Org/Hikyo"}},
		"head": map[string]any{"ref": "hotfix/ci", "repo": map[string]any{"id": 8}},
		"user": map[string]any{"id": 10, "login": "contributor", "type": "User"},
	}
	// The stub answers from files, so a missing one is an API error.
	f.write(t, "bin/gh", `#!/bin/sh
set -eu
test "$1" = api
echo "$2" >>calls
case "$2" in
repos/Hikyo-Org/Hikyo/pulls/7) file=$QUEUE_FIXTURE_METADATA ;;
"repos/Hikyo-Org/Hikyo/actions/workflows/ci-merge-group.yml/runs?head_sha=$BASE_SHA&event=merge_group&per_page=1") file=runs.json ;;
"repos/Hikyo-Org/Hikyo/actions/runs/41/jobs?per_page=50") file=jobs.json ;;
"repos/Hikyo-Org/Hikyo/actions/workflows/ci-main.yml/runs?head_sha=$BASE_SHA&status=completed&per_page=1") file=ci-main.json ;;
*) echo "unexpected read $2" >&2; exit 1 ;;
esac
# A file flaky makes the first read of the base's runs fail, after GitHub's error body.
if [ "$file" = runs.json ] && rm flaky 2>/dev/null; then echo '{"message":"Bad Gateway"}'; exit 1; fi
filter=.
while [ "$#" -gt 0 ]; do [ "$1" != --jq ] || filter=$2; shift; done
jq -r "$filter" "$file"
`)
	f.write(t, "runs.json", `{"workflow_runs":[{"id":41,"conclusion":"success"}]}`)
	f.write(t, "ci-main.json", `{"workflow_runs":[]}`)
	f.write(t, "jobs.json", `{"jobs":[{"name":"validation / changes","conclusion":"success"},{"name":"validation / test_core","conclusion":"success"}]}`)
	f.propose(t, changes)
	return f
}

// propose replaces the merge group's one pull request with these file changes.
func (f *docsQueueFixture) propose(t *testing.T, changes map[string]string) {
	t.Helper()
	f.git(t, "checkout", "-q", "--detach", f.base)
	for path, content := range changes {
		f.write(t, path, content)
		f.git(t, "add", "--", path)
	}
	f.git(t, "commit", "-qm", "change")
	f.head = f.git(t, "rev-parse", "HEAD")
	f.git(t, "checkout", "-q", "--detach", f.base)
	f.git(t, "merge", "-q", "--no-ff", "-m", "candidate", f.head)
	f.candidate = f.git(t, "rev-parse", "HEAD")
	f.metadata["head"].(map[string]any)["sha"] = f.head
}

// narrowedPlanReads is what one plan of a narrowed merge group reads from the API, before
// retries: one read for each call to gh, and one more because a queue run has over 50 jobs.
const narrowedPlanReads = 6

type queueDecision struct {
	Mode         string          `json:"mode"`
	Plan         map[string]bool `json:"plan"`
	RacePackages []string        `json:"race_packages"`
}

func (f *docsQueueFixture) plan(t *testing.T) queueDecision {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "bash", filepath.Join(repositoryRoot(t), "scripts/ci/plan-merge-group.sh"))
	cmd.Dir, cmd.Env = f.dir, f.env(t)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("plan: %v %s", err, stderr.String())
	}
	var decision queueDecision
	if err := json.Unmarshal(out, &decision); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return decision
}

// Cut 8 of docs/adr/ci-coverage-cuts.md: only a change that reaches nothing but
// scripts/ packages narrows race, and only race. Every doubt keeps the full plan.
func TestAffectedQueuePlanNarrowsOnlyChangesToScripts(t *testing.T) {
	const module = "example.test/hikyo/"
	tool := map[string]string{"scripts/ci/tool/tool.go": "package tool\n\nconst Changed = 1\n"}
	type scenario struct {
		changes map[string]string
		ciOnly  int
		mutate  func(*testing.T, *docsQueueFixture)
		race    []string // nil: the full plan
	}
	cases := map[string]scenario{
		"script package and its importer": {changes: tool, race: []string{module + "scripts/ci/tool", module + "scripts/ci/user"}},
		"workflow only":                   {changes: map[string]string{".github/workflows/nightly.yml": "x\n"}, race: []string{}},
		"script, workflow and docs": {changes: map[string]string{"scripts/ci/other/other.go": "package other\n\n", ".github/VOUCHED.td": "x\n", "docs/adr/a.md": "x\n", "README.md": "x\n"},
			race: []string{module + "scripts/ci/other"}},
		"four narrowed runs before it": {changes: tool, ciOnly: 4, race: []string{module + "scripts/ci/tool", module + "scripts/ci/user"}},
		"five narrowed runs before it": {changes: tool, ciOnly: 5},
		"product package":              {changes: map[string]string{"internal/product/product.go": "package product\n\n"}},
		"script a product test needs":  {changes: map[string]string{"scripts/ci/guarded/guarded.go": "package guarded\n\n"}},
		"package that does not load":   {changes: map[string]string{"scripts/ci/tool/tool.go": "package tool\nimport _ \"example.test/hikyo/internal/none\"\n"}, race: []string{module + "scripts/ci/tool", module + "scripts/ci/user"}},
		"release head": {changes: tool, mutate: func(t *testing.T, f *docsQueueFixture) {
			f.metadata["head"].(map[string]any)["ref"] = "release/nightly-1"
		}},
		"force full": {changes: tool, mutate: func(t *testing.T, f *docsQueueFixture) {
			f.metadata["labels"] = []any{map[string]any{"name": "ci:full"}}
		}},
		"bot":                      {changes: tool, mutate: func(t *testing.T, f *docsQueueFixture) { f.metadata["user"].(map[string]any)["type"] = "Bot" }},
		"selector error":           {changes: tool, mutate: func(t *testing.T, f *docsQueueFixture) { f.shadow(t, "go", `"list -test "*) exit 1 ;;`) }},
		"base without a green run": {changes: tool, mutate: func(t *testing.T, f *docsQueueFixture) { f.write(t, "runs.json", `{"workflow_runs":[]}`) }},
		"base whose newest run is red": {changes: tool, mutate: func(t *testing.T, f *docsQueueFixture) {
			f.write(t, "runs.json", `{"workflow_runs":[{"id":41,"conclusion":"failure"},{"id":41,"conclusion":"success"}]}`)
		}},
		"base whose newest run is unfinished": {changes: tool, mutate: func(t *testing.T, f *docsQueueFixture) {
			f.write(t, "runs.json", `{"workflow_runs":[{"id":41,"conclusion":null}]}`)
		}},
		"base that ran only docs": {changes: tool, mutate: func(t *testing.T, f *docsQueueFixture) {
			f.write(t, "jobs.json", `{"jobs":[{"name":"validation / docs","conclusion":"success"},{"name":"validation / test_core","conclusion":"skipped"}]}`)
		}},
		"base that is a narrowed promotion": {changes: tool, race: []string{module + "scripts/ci/tool", module + "scripts/ci/user"}, mutate: func(t *testing.T, f *docsQueueFixture) {
			f.write(t, "jobs.json", `{"jobs":[{"name":"validation / race shard (0)","conclusion":"success"},{"name":"validation / test_core","conclusion":"skipped"}]}`)
		}},
		// The planner reads this change once for the docs rule and once for this one.
		"change unreadable": {changes: map[string]string{"web/src/page.tsx": "x\n"}, mutate: func(t *testing.T, f *docsQueueFixture) {
			f.shadow(t, "git", `*" -z $BASE_SHA $SOURCE_REVISION") if [ -e read ]; then exit 128; fi; : >read ;;`)
		}},
		"history unreadable": {changes: tool, mutate: func(t *testing.T, f *docsQueueFixture) { f.shadow(t, "git", `*" -z "*"^1 "*) exit 128 ;;`) }},
		"base with a red ci-main run": {changes: tool, mutate: func(t *testing.T, f *docsQueueFixture) {
			f.write(t, "ci-main.json", `{"workflow_runs":[{"conclusion":"failure"}]}`)
		}},
		"base with a green ci-main run": {changes: tool, race: []string{module + "scripts/ci/tool", module + "scripts/ci/user"}, mutate: func(t *testing.T, f *docsQueueFixture) {
			f.write(t, "ci-main.json", `{"workflow_runs":[{"conclusion":"success"}]}`)
		}},
		"one failed read":         {changes: tool, race: []string{module + "scripts/ci/tool", module + "scripts/ci/user"}, mutate: func(t *testing.T, f *docsQueueFixture) { f.write(t, "flaky", "") }},
		"base runs unreadable":    {changes: tool, mutate: func(t *testing.T, f *docsQueueFixture) { f.remove(t, "runs.json") }},
		"base ci-main unreadable": {changes: tool, mutate: func(t *testing.T, f *docsQueueFixture) { f.remove(t, "ci-main.json") }},
		"base jobs unreadable":    {changes: tool, mutate: func(t *testing.T, f *docsQueueFixture) { f.remove(t, "jobs.json") }},
	}
	// Anything that decides what runs or how it is proved, and any build input.
	resolver, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci/source-proof/resolve.go"))
	if err != nil {
		t.Fatal(err)
	}
	policy := regexp.MustCompile(`(?s)var policyPaths = \[\]string\{(.*?)\n\}`).FindSubmatch(resolver)
	if policy == nil {
		t.Fatal("source proof lost its policy paths")
	}
	forced := []string{".github/workflows/ci-merge-group.yml", ".github/workflows/ci-main.yml", "scripts/ci/go-affected-packages.sh", "scripts/ci/source-proof/inventory.go",
		"scripts/ci/analysis-shards-go/main_test.go", "scripts/ci/go-tool-modules.txt", "scripts/mcp/package.json", "docs/site/pnpm-lock.yaml", "docs/site/pnpm-workspace.yaml", "go.sum", "go.work", "vendor/modules.txt", "chart/hikyo/values.yaml", "web/src/page.tsx", "Dockerfile"}
	for _, path := range regexp.MustCompile(`"([^"]+)"`).FindAllSubmatch(policy[1], -1) {
		forced = append(forced, string(path[1]))
	}
	forced = append(append(forced, raceShardScripts(t)...), "go.mod")
	t.Run("paths", func(t *testing.T) {
		t.Parallel()
		f := newAffectedFixture(t, 0, tool)
		if got := f.plan(t); got.Mode != "affected" {
			t.Fatalf("the shared fixture must narrow, got %+v", got)
		}
		for _, path := range forced {
			f.propose(t, map[string]string{path: "\n// changed\n", "scripts/ci/tool/tool.go": tool["scripts/ci/tool/tool.go"]})
			if got := f.plan(t); got.Mode != "full" || len(got.RacePackages) != 0 || !got.Plan["race"] {
				t.Errorf("changed %s: got %+v, want the full plan", path, got)
			}
		}
	})
	for name, tt := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAffectedFixture(t, tt.ciOnly, tt.changes)
			if tt.mutate != nil {
				tt.mutate(t, f)
			}
			got := f.plan(t)
			want := queueDecision{Mode: "full", Plan: map[string]bool{}, RacePackages: []string{}}
			for domain := range got.Plan {
				want.Plan[domain] = true
			}
			if tt.race != nil {
				want.Mode, want.RacePackages, want.Plan["race"] = "affected", tt.race, false
			}
			if len(got.Plan) != 16 || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v\nwant %+v", got, want)
			}
			if name == "script package and its importer" {
				calls, err := os.ReadFile(filepath.Join(f.dir, "calls"))
				if err != nil || strings.Count(string(calls), "\n") != narrowedPlanReads-1 {
					t.Fatalf("a narrowed plan calls the API other than %d times: update narrowedPlanReads and docs/development/ci.md: %v\n%s", narrowedPlanReads-1, err, calls)
				}
			}
		})
	}
}

// shadow puts a program before the real one that first runs this case branch.
func (f *docsQueueFixture) shadow(t *testing.T, program, branch string) {
	t.Helper()
	path, err := exec.LookPath(program)
	if err != nil {
		t.Fatal(err)
	}
	f.write(t, "bin/"+program, "#!/bin/sh\ncase \"$*\" in\n"+branch+"\nesac\nexec "+path+" \"$@\"\n")
}

// raceShardScripts are the scripts/ files race_shard's steps name, and the scripts
// that those name, beside them or by their path from the repository root. They set up the race of product code, so changing one
// is not CI-only.
func raceShardScripts(t *testing.T) []string {
	t.Helper()
	workflow, _ := decodeWorkflow[mainValidationWorkflow](t, "ci.yml")
	var pending, scripts []string
	for _, step := range workflow.Jobs["race_shard"].Steps {
		if strings.HasPrefix(step.Uses, "./") {
			t.Fatalf("race_shard uses %s; follow that action's scripts here too", step.Uses)
		}
		for _, path := range regexp.MustCompile(`\bscripts/[\w./-]*\w`).FindAllString(step.Run, -1) {
			info, err := os.Stat(filepath.Join(repositoryRoot(t), path))
			if err != nil {
				t.Fatal(err)
			}
			if info.IsDir() {
				scripts = append(scripts, path+"/added.txt") // a Go program
				continue
			}
			pending = append(pending, path)
		}
	}
	for len(pending) > 0 {
		path := pending[0]
		pending = pending[1:]
		source, err := os.ReadFile(filepath.Join(repositoryRoot(t), path))
		if err != nil || slices.Contains(scripts, path) {
			continue // only mentioned, or known
		}
		scripts = append(scripts, path)
		for _, name := range regexp.MustCompile(`[\w./-]*\w\.(sh|py)\b`).FindAllString(string(source), -1) {
			pending = append(pending, filepath.Join(filepath.Dir(path), filepath.Base(name)))
			if _, below, found := strings.Cut(name, "scripts/"); found {
				pending = append(pending, "scripts/"+below)
			}
		}
	}
	for _, want := range []string{"scripts/ci/start-ci-postgres.sh", "scripts/ci/docker-bounded.sh", "scripts/ci/export-runner-cache-abi.sh"} {
		if !slices.Contains(scripts, want) {
			t.Fatalf("race_shard no longer runs %s; found %q", want, scripts)
		}
	}
	return scripts
}

// The gate repeats the decision with the base's tools, and compares the raced
// packages as well as the domains.
func TestAffectedQueueGateRepeatsTheRacedPackages(t *testing.T) {
	workflow, _ := decodeWorkflow[mainValidationWorkflow](t, "ci.yml")
	classify, gate := validationStep(t, workflow, "changes", "Classify changed paths"), validationStep(t, workflow, "ci-required", "Require every validation job")
	f := newAffectedFixture(t, 0, map[string]string{"scripts/ci/tool/tool.go": "package tool\n\nconst Changed = 1\n"})
	for _, name := range []string{"plan-merge-group.sh", "classify-changed-paths.sh", "check-required-jobs.sh", "go-affected-packages.sh"} {
		f.write(t, "scripts/ci/"+name, "#!/bin/sh\necho candidate-tool-executed >&2\nexit 91\n")
	}
	run := func(script string, extra ...string) ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), "bash", "-euo", "pipefail", "-c", script)
		cmd.Dir, cmd.Env = f.dir, append(f.env(t), extra...)
		return cmd.CombinedOutput()
	}
	if out, err := run(classify); err != nil {
		t.Fatalf("classify: %v %s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(f.dir, "output"))
	if err != nil {
		t.Fatal(err)
	}
	outputs := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		key, value, _ := strings.Cut(line, "=")
		outputs[key] = value
	}
	const raced = `["example.test/hikyo/scripts/ci/tool","example.test/hikyo/scripts/ci/user"]`
	if outputs["race_packages"] != raced {
		t.Fatalf("workflow published race_packages %q", outputs["race_packages"])
	}
	plan := map[string]bool{}
	if err := json.Unmarshal([]byte(outputs["plan"]), &plan); err != nil {
		t.Fatal(err)
	}
	encode := func(value any) string {
		t.Helper()
		data, err := json.Marshal(value, jsonwire.Stable)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	needs := func(event string, plan map[string]bool) string {
		data, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci/ci-job-registry.json"))
		var rules registry
		if err != nil || json.Unmarshal(data, &rules) != nil {
			t.Fatal("read registry")
		}
		results := map[string]map[string]string{}
		for name, rule := range rules.Jobs {
			if directGate(rule.RequiredGate) {
				results[name] = map[string]string{"result": expectedResult(rule, event, plan)}
			}
		}
		return encode(results)
	}
	full := map[string]bool{}
	for domain := range plan {
		full[domain] = true
	}
	// Results of a run in which every job ran, or every job but the race shards.
	all, unraced := needs("merge_group_affected", full), needs("merge_group_affected", plan)
	for _, tt := range []struct {
		name, race, needs string
		plan              map[string]bool
		label, ok         bool
	}{
		{name: "same decision", race: raced, plan: plan, needs: all, ok: true},
		{name: "race shards skipped", race: raced, plan: plan, needs: unraced},
		{name: "full run", plan: full, needs: all, ok: true},
		{name: "a package fell out", race: `["example.test/hikyo/scripts/ci/tool"]`, plan: plan, needs: all},
		{name: "list lost", plan: plan, needs: unraced},
		{name: "full plan that raced a part", race: raced, plan: full, needs: all},
		{name: "ci:full added", race: raced, plan: plan, needs: all, label: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f.metadata["labels"] = []any{}
			if tt.label {
				f.metadata["labels"] = []any{map[string]any{"name": "ci:full"}}
			}
			out, err := run(gate, "PLAN_JSON="+encode(tt.plan), "RACE_PACKAGES="+tt.race, "NEEDS_JSON="+tt.needs)
			if (err == nil) != tt.ok || strings.Contains(string(out), "candidate-tool-executed") {
				t.Fatalf("accepted=%v, want %v: %s", err == nil, tt.ok, out)
			}
		})
	}
	for _, step := range workflow.Jobs["ci-required"].Steps {
		if step.Name == "Require every validation job" && step.Env["RACE_PACKAGES"] != "${{ needs.changes.outputs.race_packages }}" {
			t.Fatal("the gate does not get the raced packages")
		}
	}
	f.metadata["labels"] = []any{}
	f.propose(t, map[string]string{".github/workflows/nightly.yml": "x\n"})
	if out, err := run(gate, "PLAN_JSON="+encode(plan), "RACE_PACKAGES=", "NEEDS_JSON="+unraced); err != nil {
		t.Fatalf("refused a change that reaches no package: %v %s", err, out)
	}
}
