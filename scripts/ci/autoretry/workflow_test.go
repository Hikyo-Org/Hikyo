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
		Needs       string            `yaml:"needs"`
		Outputs     map[string]string `yaml:"outputs"`
		Concurrency map[string]any    `yaml:"concurrency"`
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
			"locate": {"contents": "read", "pull-requests": "read"},
			"rerun":  {"contents": "read", "actions": "write", "pull-requests": "write"},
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
	m := regexp.MustCompile(`run_attempt < ([0-9]+)`).FindStringSubmatch(w.Jobs["locate"].If)
	if m == nil || m[1] != fmt.Sprint(maxAttempt) {
		t.Fatalf("locate job bound %v must equal maxAttempt %d", m, maxAttempt)
	}
}

// Every job that writes the comment holds the group of its PR. The rerun job gets the
// number from the locate job, never from the run payload, which lists no PR for a fork.
func TestCommentWritersShareTheGroupOfThePR(t *testing.T) {
	retry, _ := loadGuarded(t, "ci-auto-retry.yml")
	requeue, _ := loadGuarded(t, "ci-auto-requeue.yml")
	for name, c := range map[string]struct {
		got    map[string]any
		number string
	}{
		"post":    {retry.Jobs["post"].Concurrency, "github.event.pull_request.number || github.event.inputs.pr_number || github.run_id"},
		"toggle":  {retry.Jobs["toggle"].Concurrency, "github.event.issue.number"},
		"rerun":   {retry.Jobs["rerun"].Concurrency, "needs.locate.outputs.number"},
		"requeue": {requeue.Jobs["requeue"].Concurrency, "github.event.pull_request.number"},
	} {
		want := map[string]any{"group": "ci-auto-retry-comment-${{ " + c.number + " }}", "cancel-in-progress": false, "queue": "max"}
		if fmt.Sprint(c.got) != fmt.Sprint(want) {
			t.Errorf("%s concurrency %v, want %v", name, c.got, want)
		}
	}
	locate, rerun := retry.Jobs["locate"], retry.Jobs["rerun"]
	if rerun.Needs != "locate" || rerun.If != "needs.locate.outputs.number != ''" || fmt.Sprint(locate.Outputs) != "map[number:${{ steps.locate.outputs.number }}]" {
		t.Fatalf("rerun must run only for the PR locate named: needs %q if %q outputs %v", rerun.Needs, rerun.If, locate.Outputs)
	}
	if last := rerun.Steps[len(rerun.Steps)-1]; last.Env["PR_NUMBER"] != "${{ needs.locate.outputs.number }}" {
		t.Fatalf("rerun must write to the PR whose group it holds: %v", last.Env)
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
		if _, ok := w.On["pull_request"]; ok {
			found[w.Name] = true
			want[".github/workflows/"+filepath.Base(file)] = true
		}
	}
	for name := range listed {
		if !found[name] {
			t.Errorf("workflow_run lists %q, which no top-level pull_request workflow declares", name)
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
