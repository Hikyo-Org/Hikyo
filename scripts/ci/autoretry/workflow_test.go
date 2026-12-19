package autoretry

import (
	"fmt"
	"os"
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
