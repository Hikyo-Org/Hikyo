package ci_test

import (
	"encoding/json/v2"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

// devRun is one earlier ci-dev run as the API lists it. testCore is the conclusion
// of its test_core job: success for a complete run, skipped for a narrowed one, and
// empty when the jobs read fails.
type devRun struct {
	id, attempt          int
	sha                  string
	conclusion, testCore string
}

// Drives the actual planning and gate steps of ci.yml for a dev push. The history is
// base (the last complete green run) -> earlier (a push of its own) -> a docs push.
func TestDevPushNarrowsOnlyADocsDeltaSinceTheLastCompleteGreenRun(t *testing.T) {
	workflow, _ := decodeWorkflow[mainValidationWorkflow](t, "ci.yml")
	step := func(job, name string) string {
		for _, step := range workflow.Jobs[job].Steps {
			if step.Name == name {
				return step.Run
			}
		}
		t.Fatalf("%s lost step %q", job, name)
		return ""
	}
	classify, gate := step("changes", "Classify changed paths"), step("ci-required", "Require every validation job")
	var rules registry
	data, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci/ci-job-registry.json"))
	if err != nil || json.Unmarshal(data, &rules) != nil {
		t.Fatal("read registry")
	}
	encode := func(value any) string {
		t.Helper()
		data, err := json.Marshal(value, jsonwire.Stable)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	green := func(f *docsQueueFixture) devRun { return devRun{100, 1, f.base, "success", "success"} }
	docs := []string{"docs/earlier.md"}

	for _, tc := range []struct {
		name     string
		earlier  []string
		history  func(f *docsQueueFixture) []devRun
		apiError bool
		attempt  string
		narrow   bool
	}{
		{name: "docs-only delta", earlier: docs, narrow: true, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{101, 1, f.candidate, "success", "skipped"}, green(f)}
		}},
		{name: "docs-only delta over a superseded docs push", earlier: docs, narrow: true, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{101, 1, f.candidate, "cancelled", ""}, green(f)}
		}},
		{name: "newer push already pending", earlier: docs, narrow: true, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{300, 1, f.candidate, "", ""}, green(f)}
		}},
		{name: "code in a superseded push", earlier: []string{"internal/example/value.go"}, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{101, 1, f.candidate, "cancelled", ""}, green(f)}
		}},
		{name: "executable doc in a superseded push", earlier: []string{"docs/release/acceptance-1.0.md"}, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{101, 1, f.candidate, "cancelled", ""}, green(f)}
		}},
		{name: "CI guide read by Go tests", earlier: []string{"docs/development/ci.md"}, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{101, 1, f.candidate, "cancelled", ""}, green(f)}
		}},
		{name: "last verdict red", earlier: docs, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{101, 1, f.candidate, "failure", "success"}, green(f)}
		}},
		{name: "red narrowed run", earlier: docs, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{101, 1, f.candidate, "failure", "skipped"}, green(f)}
		}},
		{name: "red run hidden behind a cancelled rerun", earlier: docs, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{101, 2, f.candidate, "cancelled", "cancelled"}, green(f)}
		}},
		{name: "previous run unfinished", earlier: docs, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{101, 1, f.candidate, "", ""}, green(f)}
		}},
		{name: "previous run skipped its validation", earlier: docs, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{101, 1, f.candidate, "skipped", ""}, green(f)}
		}},
		{name: "no earlier run", earlier: docs, history: func(*docsQueueFixture) []devRun { return nil }},
		{name: "only narrowed runs", earlier: docs, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{101, 1, f.candidate, "success", "skipped"}}
		}},
		{name: "green run without test_core", earlier: docs, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{100, 1, f.base, "success", "missing"}}
		}},
		{name: "base outside this history", earlier: docs, history: func(f *docsQueueFixture) []devRun {
			f.git(t, "checkout", "-q", "--orphan", "elsewhere")
			f.git(t, "commit", "-qm", "unrelated")
			unrelated := f.git(t, "rev-parse", "HEAD")
			f.git(t, "checkout", "-q", "--detach", f.candidate)
			return []devRun{{100, 1, unrelated, "success", "success"}}
		}},
		{name: "run listing fails", earlier: docs, apiError: true, history: func(*docsQueueFixture) []devRun { return nil }},
		{name: "jobs listing fails", earlier: docs, history: func(f *docsQueueFixture) []devRun {
			return []devRun{{100, 1, f.base, "success", ""}}
		}},
		{name: "re-run all jobs", earlier: docs, attempt: "2", history: func(f *docsQueueFixture) []devRun {
			return []devRun{green(f)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDocsQueueFixture(t, tc.earlier)
			history := tc.history(f)
			f.write(t, "docs/next.md", "next\n")
			f.git(t, "add", "docs/next.md")
			f.git(t, "commit", "-qm", "docs push")
			head := f.git(t, "rev-parse", "HEAD")
			f.git(t, "update-ref", "refs/remotes/origin/dev", head)

			// A file the stub cannot read is a failed API call.
			f.write(t, "bin/gh", "#!/bin/sh\nset -eu\ntest \"$1 $3\" = 'api --jq'\ncase \"$2\" in\n"+
				"repos/Hikyo-Org/Hikyo/actions/workflows/ci-dev.yml/runs\\?branch=dev\\&event=push\\&per_page=*) file=runs ;;\n"+
				"repos/Hikyo-Org/Hikyo/actions/runs/*/attempts/*/jobs\\?per_page=50) file=${2#*/actions/runs/}; file=jobs-$(printf %s \"${file%%/jobs*}\" | tr / -) ;;\n"+
				"*) exit 9 ;;\nesac\njq -r \"$4\" \"$DEV_FIXTURE/$file.json\"\n")
			runs := []any{map[string]any{"id": 200, "run_attempt": 1, "head_sha": head, "conclusion": nil}}
			for _, r := range history {
				entry := map[string]any{"id": r.id, "run_attempt": r.attempt, "head_sha": r.sha, "conclusion": r.conclusion}
				if r.conclusion == "" {
					entry["conclusion"] = nil
				}
				runs = append(runs, entry)
				if r.testCore != "" {
					jobs := []any{map[string]any{"name": "validation / docs", "conclusion": "success"}}
					if r.testCore != "missing" {
						jobs = append(jobs, map[string]any{"name": "validation / test_core", "conclusion": r.testCore})
					}
					f.write(t, fmt.Sprintf("api/jobs-%d-attempts-%d.json", r.id, r.attempt), encode(map[string]any{"jobs": jobs}))
				}
			}
			if !tc.apiError {
				f.write(t, "api/runs.json", encode(map[string]any{"workflow_runs": runs}))
			}
			attempt := tc.attempt
			if attempt == "" {
				attempt = "1"
			}
			run := func(script string, extra ...string) ([]byte, error) {
				cmd := exec.CommandContext(t.Context(), "bash", "-euo", "pipefail", "-c", script)
				cmd.Dir = f.dir
				cmd.Env = append(append(f.env(t), "BASE_SHA=", "SOURCE_REVISION="+head, "EVENT_NAME=push", "GITHUB_EVENT_NAME=push",
					"GITHUB_REF=refs/heads/dev", "DEVELOPMENT=true", "RACE_ONLY=false", "GITHUB_RUN_ID=200",
					"GITHUB_RUN_ATTEMPT="+attempt, "DEV_FIXTURE="+filepath.Join(f.dir, "api")), extra...)
				return cmd.CombinedOutput()
			}
			if out, err := run(classify); err != nil {
				t.Fatalf("classify: %v\n%s", err, out)
			}
			output, err := os.ReadFile(filepath.Join(f.dir, "output"))
			if err != nil {
				t.Fatal(err)
			}
			var plan map[string]bool
			if err := json.Unmarshal([]byte(strings.TrimPrefix(strings.TrimSpace(string(output)), "plan=")), &plan); err != nil {
				t.Fatalf("plan output %q: %v", output, err)
			}
			docsPlan, fullPlan := map[string]bool{}, map[string]bool{}
			for _, key := range rules.PathClasses["full"] {
				docsPlan[key], fullPlan[key] = key == "docs", key != "race"
			}
			want := fullPlan
			if tc.narrow {
				want = docsPlan
			}
			if encode(plan) != encode(want) {
				t.Fatalf("narrow=%v, planned %s", tc.narrow, encode(plan))
			}

			// The gate accepts exactly the planned results.
			results := func(plan map[string]bool) map[string]map[string]string {
				needs := map[string]map[string]string{}
				for name, rule := range rules.Jobs {
					if directGate(rule.RequiredGate) {
						needs[name] = map[string]string{"result": expectedResult(rule, "push_dev", plan)}
					}
				}
				return needs
			}
			check := func(plan map[string]bool, needs map[string]map[string]string) ([]byte, error) {
				return run(gate, "PLAN_JSON="+encode(plan), "NEEDS_JSON="+encode(needs))
			}
			needs := results(plan)
			if out, err := check(plan, needs); err != nil {
				t.Fatalf("gate refused the planned results: %v\n%s", err, out)
			}
			if tc.name != "docs-only delta" {
				return // check-required-jobs_test.sh covers the other combinations.
			}
			for name, job := range needs {
				before := job["result"]
				job["result"] = map[string]string{"success": "skipped", "skipped": "success"}[before]
				if out, err := check(plan, needs); err == nil {
					t.Fatalf("gate accepted %s as %s: %s", name, job["result"], out)
				}
				job["result"] = before
			}
			lint := maps.Clone(docsPlan)
			lint["lint"] = true
			if out, err := check(fullPlan, needs); err == nil {
				t.Fatalf("gate accepted docs results for the full plan: %s", out)
			}
			if out, err := check(lint, results(lint)); err == nil {
				t.Fatalf("gate accepted another selective dev plan: %s", out)
			}
		})
	}
}
