package ci_test

import (
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

// isolationDeadlineStep is the only step allowed between validation and
// checkout, and only in isolation_shard: it records a deadline from the clock
// and a constant, reads no source, and must match exactly (#1955).
var isolationDeadlineStep = mainValidationStep{
	Name: "Record the job deadline",
	Env:  map[string]string{"JOB_TIMEOUT_MINUTES": "20", "DUMP_MARGIN_SECONDS": "90"},
	Run:  isolationDeadlineRun,
}

// checkoutIndex is 1, or 2 when exactly the isolation deadline step sits
// between validation and checkout; any other step there leaves the index 1 so
// the checkout assertions fail.
func checkoutIndex(job string, steps []mainValidationStep) int {
	if job == "isolation_shard" && len(steps) > 2 && reflect.DeepEqual(steps[1], isolationDeadlineStep) {
		return 2
	}
	return 1
}

func TestCheckoutIndexAllowsOnlyTheExactDeadlineStep(t *testing.T) {
	validate, checkout := mainValidationStep{Name: "validate"}, mainValidationStep{Name: "checkout"}
	other := mainValidationStep{Name: "Record the job deadline", Run: "echo hi"}
	for name, tc := range map[string]struct {
		job   string
		steps []mainValidationStep
		want  int
	}{
		"exact deadline step in isolation_shard": {"isolation_shard", []mainValidationStep{validate, isolationDeadlineStep, checkout}, 2},
		"exact deadline step in another job":     {"race_shard", []mainValidationStep{validate, isolationDeadlineStep, checkout}, 1},
		"altered deadline step":                  {"isolation_shard", []mainValidationStep{validate, other, checkout}, 1},
		"arbitrary step before checkout":         {"isolation_shard", []mainValidationStep{validate, {Name: "x", Run: "curl evil"}, checkout}, 1},
	} {
		if got := checkoutIndex(tc.job, tc.steps); got != tc.want {
			t.Errorf("%s: checkoutIndex = %d, want %d", name, got, tc.want)
		}
	}
}

// Each job independently binds its source before checkout, including the
// always-running aggregate when planning or another dependency has failed.
func TestValidationCheckoutWorkflowPolicy(t *testing.T) {
	ci, _ := decodeWorkflow[mainValidationWorkflow](t, "ci.yml")
	guard := ci.Jobs["changes"].Steps[0]
	expectedEnv := map[string]string{
		"SOURCE_REVISION":     "${{ inputs.revision }}",
		"DEVELOPMENT":         "${{ inputs.development }}",
		"RACE_ONLY":           "${{ inputs.race_only }}",
		"EVENT_REPOSITORY":    "${{ github.event.repository.full_name }}",
		"EVENT_REPOSITORY_ID": "${{ github.event.repository.id }}",
		"DEFAULT_BRANCH":      "${{ github.event.repository.default_branch }}",
		"MERGE_GROUP_SHA":     "${{ github.event.merge_group.head_sha }}",
		"TAG_DELETED":         "${{ github.event.deleted }}",
	}
	if guard.Name != "Validate the immutable caller revision" || guard.Run == "" || guard.If != "" || !reflect.DeepEqual(guard.Env, expectedEnv) {
		t.Fatal("pre-checkout authority must come only from the required input and authenticated GitHub metadata")
	}
	fullHistory := map[string]bool{"changes": true, "preflight": true, "client": true, "analysis_shards": true, "race_shard": true, "ci-required": true}
	for name, job := range ci.Jobs {
		if job.Uses != "" {
			continue
		}
		if len(job.Steps) < 2 || !reflect.DeepEqual(job.Steps[0], guard) {
			t.Fatalf("%s must independently validate source before all other steps", name)
		}
		at := checkoutIndex(name, job.Steps)
		checkout := job.Steps[at]
		if checkout.Name != "Check out the validated immutable revision" || checkout.Uses != "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1" || checkout.If != "" || checkout.With["ref"] != "${{ inputs.revision }}" || checkout.With["persist-credentials"] != "false" {
			t.Fatalf("%s must check out only its validated immutable input without credentials", name)
		}
		if fullHistory[name] && checkout.With["fetch-depth"] != "0" {
			t.Fatalf("%s must preserve full history", name)
		}
		for _, later := range job.Steps[at+1:] {
			if strings.HasPrefix(later.Uses, "actions/checkout@") {
				t.Fatalf("%s changes source after its validated checkout", name)
			}
		}
	}
	for _, event := range []string{"pull_request", "merge_group", "workflow_dispatch", "schedule", "repository_dispatch", "pull_request_target", "push", "workflow_run"} {
		for _, ref := range []string{"refs/heads/main", "refs/heads/feature"} {
			for _, mutation := range []string{"valid", "wrong-revision", "missing-revision", "mutable-ref", "uppercase-sha", "wrong-repository", "missing-repository-id", "wrong-merge-sha"} {
				t.Run(event+"/"+ref+"/"+mutation, func(t *testing.T) {
					head, merge := strings.Repeat("a", 40), strings.Repeat("b", 40)
					source := merge
					env := map[string]string{"GITHUB_EVENT_NAME": event, "GITHUB_REF": ref, "GITHUB_SHA": merge, "GITHUB_REPOSITORY": "Hikyo-Org/Hikyo", "SOURCE_REVISION": source, "EVENT_REPOSITORY": "Hikyo-Org/Hikyo", "EVENT_REPOSITORY_ID": "10", "PR_BASE_SHA": strings.Repeat("d", 40), "MERGE_GROUP_SHA": merge}
					want := event == "merge_group" || (ref == "refs/heads/main" && (event == "workflow_dispatch" || event == "schedule" || event == "repository_dispatch"))
					switch mutation {
					case "wrong-revision":
						env["SOURCE_REVISION"] = strings.Repeat("c", 40)
						want = false
					case "missing-revision":
						env["SOURCE_REVISION"] = ""
						want = false
					case "mutable-ref":
						env["SOURCE_REVISION"] = "main"
						want = false
					case "uppercase-sha":
						env["SOURCE_REVISION"] = strings.Repeat("A", 40)
						want = false
					case "wrong-repository":
						env["EVENT_REPOSITORY"] = "other/Hikyo"
						want = false
					case "missing-repository-id":
						env["EVENT_REPOSITORY_ID"] = ""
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
					output, err := cmd.CombinedOutput()
					if (err == nil) != want {
						t.Fatalf("source guard allowed=%v, want %v: %v %s", err == nil, want, err, output)
					}
				})
			}
		}
	}
}
