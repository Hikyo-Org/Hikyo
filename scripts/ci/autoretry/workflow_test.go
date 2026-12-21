package autoretry

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type guardedWorkflow struct {
	Jobs map[string]struct {
		If          string            `yaml:"if"`
		Permissions map[string]string `yaml:"permissions"`
		Steps       []struct {
			Uses string            `yaml:"uses"`
			With map[string]any    `yaml:"with"`
			Run  string            `yaml:"run"`
			Env  map[string]string `yaml:"env"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func loadGuarded(t *testing.T, file string) (guardedWorkflow, string) {
	t.Helper()
	raw, err := os.ReadFile("../../../.github/workflows/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var w guardedWorkflow
	if err := yaml.Unmarshal(raw, &w); err != nil {
		t.Fatal(err)
	}
	return w, string(raw)
}

func TestWorkflowsRunOnlyTrustedMainTooling(t *testing.T) {
	want := map[string]map[string]map[string]string{
		"ci-auto-retry.yml": {
			"post":   {"contents": "read", "pull-requests": "write"},
			"toggle": {"contents": "read", "pull-requests": "write"},
			"rerun":  {"contents": "read", "actions": "write", "pull-requests": "write"},
			"admit":  {"contents": "read", "actions": "write", "pull-requests": "write"},
		},
		"ci-auto-requeue.yml": {
			"requeue": {"contents": "read", "pull-requests": "write"},
		},
	}
	for file, jobs := range want {
		w, raw := loadGuarded(t, file)
		if strings.Contains(raw, "pull_request.head") || strings.Contains(raw, "head_sha") && strings.Contains(raw, "ref: ${{") {
			t.Errorf("%s must never reference a PR head", file)
		}
		if len(w.Jobs) != len(jobs) {
			t.Errorf("%s: unexpected job set %d, want %d", file, len(w.Jobs), len(jobs))
		}
		for name, perms := range jobs {
			job, ok := w.Jobs[name]
			if !ok {
				t.Errorf("%s: missing job %s", file, name)
				continue
			}
			if fmt.Sprint(job.Permissions) != fmt.Sprint(perms) {
				t.Errorf("%s/%s permissions %v, want %v", file, name, job.Permissions, perms)
			}
			checkouts := 0
			for _, step := range job.Steps {
				if !strings.HasPrefix(step.Uses, "actions/checkout@") {
					continue
				}
				checkouts++
				if step.With["ref"] != "refs/heads/main" || step.With["persist-credentials"] != false {
					t.Errorf("%s/%s checkout must be refs/heads/main without credentials: %v", file, name, step.With)
				}
			}
			if checkouts != 1 {
				t.Errorf("%s/%s must check out exactly once, got %d", file, name, checkouts)
			}
		}
	}
}

func TestRerunAttemptBoundMatchesGo(t *testing.T) {
	w, _ := loadGuarded(t, "ci-auto-retry.yml")
	m := regexp.MustCompile(`run_attempt < ([0-9]+)`).FindStringSubmatch(w.Jobs["rerun"].If)
	if m == nil || m[1] != fmt.Sprint(maxAttempt) {
		t.Fatalf("rerun job bound %v must equal maxAttempt %d", m, maxAttempt)
	}
}

// A reusable (workflow_call-only) workflow never produces a run of its own, so
// workflow_run must name the top-level pull_request workflow that calls it.
func TestRerunTriggerNamesTopLevelPullRequestWorkflows(t *testing.T) {
	var trigger struct {
		On struct {
			WorkflowRun struct {
				Workflows []string `yaml:"workflows"`
			} `yaml:"workflow_run"`
		} `yaml:"on"`
	}
	raw, err := os.ReadFile("../../../.github/workflows/ci-auto-retry.yml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, &trigger); err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, name := range trigger.On.WorkflowRun.Workflows {
		listed[name] = true
	}
	files, err := filepath.Glob("../../../.github/workflows/*.yml")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{} // listed names that resolve to a top-level pull_request workflow
	found := map[string]bool{}
	for _, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var w struct {
			Name string         `yaml:"name"`
			On   map[string]any `yaml:"on"`
		}
		if err := yaml.Unmarshal(body, &w); err != nil || !listed[w.Name] {
			continue
		}
		found[w.Name] = true
		if _, ok := w.On["pull_request"]; ok {
			want[".github/workflows/"+filepath.Base(file)] = true
		}
	}
	// A rerun of the retarget feedback would add unpriced gate callbacks: it needs a human rerun.
	delete(want, ".github/workflows/ci-feedback-retarget.yml")
	for name := range listed {
		if !found[name] {
			t.Errorf("workflow_run lists %q, which no workflow file declares", name)
		}
	}
	list := regexp.MustCompile(`contains\(fromJSON\('(\[[^']*\])'\)`).FindStringSubmatch(string(raw))
	if list == nil {
		t.Fatal("rerun path allowlist not found")
	}
	var paths []string
	if err := json.Unmarshal([]byte(list[1]), &paths); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, p := range paths {
		got[p] = true
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("rerun path allowlist %v must equal the pull_request workflow files of the listed names %v", got, want)
	}
}

// A successful rerun dispatches a gate: only the admit job runs on it, behind one
// repository-wide queue, and the failure-rerun job never sees a success.
func TestAdmitJobIsSeparateAndSerialized(t *testing.T) {
	w, raw := loadGuarded(t, "ci-auto-retry.yml")
	admit := strings.Join(strings.Fields(w.Jobs["admit"].If), " ")
	if !strings.Contains(admit, "github.event.workflow_run.conclusion == 'success' && github.event.workflow_run.run_attempt > 1 && github.event.workflow_run.path == '.github/workflows/ci-feedback.yml'") {
		t.Fatalf("admit job must run on a successful attempt above 1 of ci-feedback only: %s", admit)
	}
	if rerun := w.Jobs["rerun"].If; strings.Contains(rerun, "'success'") || strings.Contains(rerun, "retarget") {
		t.Fatalf("rerun job must see failures of the allowlisted paths only: %s", rerun)
	}
	if !regexp.MustCompile(`(?s)  admit:.*?concurrency:\s+group: ci-auto-retry-admit\s+cancel-in-progress: false\s+queue: max`).MatchString(raw) {
		t.Fatal("admit job must queue on the repository-wide group ci-auto-retry-admit")
	}
}
