package ci_test

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// A hung isolation shard must end in the test binary's own goroutine dump, not
// in the job-limit cancellation that printed nothing (#1955). The binary alarm
// starts after setup and the compile, so both spend the time left before a
// deadline recorded right after validation: job limit minus a dump margin.
func TestIsolationShardTimeoutDerivesFromJobDeadline(t *testing.T) {
	workflow, _ := decodeWorkflow[struct {
		Jobs map[string]struct {
			Timeout int `yaml:"timeout-minutes"`
			Steps   []struct {
				Name    string            `yaml:"name"`
				Timeout int               `yaml:"timeout-minutes"`
				Env     map[string]string `yaml:"env"`
				Run     string            `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}](t, "ci.yml")
	job := workflow.Jobs["isolation_shard"]
	index := map[string]int{}
	for i, step := range job.Steps {
		index[step.Name] = i
	}
	deadline, compile, test := index["Record the job deadline"], index["Compile the isolation test binary"], index[isolationTestStep]
	if _, ok := index["Record the job deadline"]; !ok {
		t.Fatal("isolation shard must record a job deadline")
	}
	// Right after validate-revision (which must stay first): checkout and the
	// PostgreSQL docker pull spend the job limit before the alarm, so the
	// deadline must not start after them.
	checkout, postgres := index["Check out the validated immutable revision"], index["Start healthy PostgreSQL with Docker Hub cache fallback"]
	if deadline != 1 || deadline >= checkout || deadline >= postgres || deadline >= compile || compile >= test {
		t.Fatalf("deadline (%d) must be the step right after validation, before checkout (%d), postgres (%d), compile (%d) and test (%d)", deadline, checkout, postgres, compile, test)
	}
	env := job.Steps[deadline].Env
	minutes, err1 := strconv.Atoi(env["JOB_TIMEOUT_MINUTES"])
	margin, err2 := strconv.Atoi(env["DUMP_MARGIN_SECONDS"])
	if err1 != nil || err2 != nil || minutes != job.Timeout {
		t.Fatalf("JOB_TIMEOUT_MINUTES %q must equal the job timeout-minutes %d", env["JOB_TIMEOUT_MINUTES"], job.Timeout)
	}
	if margin < 60 || margin >= minutes*60 {
		t.Fatalf("dump margin %ds must be at least 60s and below the %d-minute job limit", margin, minutes)
	}
	if job.Steps[compile].Timeout != 0 {
		t.Fatal("the compile step must be bounded by the job deadline, not a fixed slice")
	}
	for _, i := range []int{compile, test} {
		run := job.Steps[i].Run
		if !strings.Contains(run, "ISOLATION_DEADLINE - $(date +%s)") || !strings.Contains(run, `test "$remaining" -gt 0`) {
			t.Fatalf("step %q must spend the time left before ISOLATION_DEADLINE and fail when none is left", job.Steps[i].Name)
		}
	}
	if !strings.Contains(job.Steps[test].Run, `-test.v -test.paniconexit0 -test.timeout="${remaining}s"`) {
		t.Fatal("the test binary must run with -test.v and the remaining time as its alarm")
	}
}

const (
	isolationDeadlineRun = `echo "ISOLATION_DEADLINE=$(($(date +%s) + JOB_TIMEOUT_MINUTES * 60 - DUMP_MARGIN_SECONDS))" >> "$GITHUB_ENV"`
	isolationCompileRun  = `remaining=$((ISOLATION_DEADLINE - $(date +%s)))
test "$remaining" -gt 0
start=$(date +%s)
timeout "${remaining}s" go test -c -o "$RUNNER_TEMP/isolation.test" ./internal/isolation/
echo "isolation: compiled in $(($(date +%s) - start))s"
`
	isolationDeadlineTail = `# The binary's alarm is the time left before the job deadline, so a hang
# ends in a goroutine dump naming the stuck test instead of a silent
# cancellation (#1955); -test.v streams each test as it starts so a
# cancelled step still shows where it stopped.
remaining=$((ISOLATION_DEADLINE - $(date +%s)))
test "$remaining" -gt 0
cd internal/isolation
"$RUNNER_TEMP/isolation.test" -test.count=1 -test.v -test.paniconexit0 -test.timeout="${remaining}s" -test.run "^(${tests})$"
`
	isolationLegacyTail = `# Explicit package timeout inside the 20-minute job budget. The default
# 10 minutes gave a 5-minute shard only 2x headroom and a loaded runner
# hit it mid-test without any hang (#694). Race shards already run 20m.
go test -count=1 -timeout=18m ./internal/isolation/ -run "^(${tests})$"
`
)

// normalizeIsolationDeadline requires the exact deadline and compile steps and
// the deadline-derived test alarm (#1955), then restores the frozen baseline's
// single `go test -timeout=18m` step so the inventory hash stays unchanged.
func normalizeIsolationDeadline(job map[string]any) error {
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("isolation shard has no steps")
	}
	deadline := map[string]any{
		"name": "Record the job deadline",
		"env":  map[string]any{"JOB_TIMEOUT_MINUTES": "20", "DUMP_MARGIN_SECONDS": "90"},
		"run":  isolationDeadlineRun,
	}
	compile := map[string]any{"name": "Compile the isolation test binary", "run": isolationCompileRun}
	kept := make([]any, 0, len(steps))
	var seenDeadline, seenCompile, seenTest bool
	for _, v := range steps {
		step, _ := v.(map[string]any)
		switch step["name"] {
		case deadline["name"]:
			if seenDeadline || seenCompile || !reflect.DeepEqual(step, deadline) {
				return fmt.Errorf("isolation deadline step changed")
			}
			seenDeadline = true
		case compile["name"]:
			if !seenDeadline || seenCompile || seenTest || !reflect.DeepEqual(step, compile) {
				return fmt.Errorf("isolation compile step changed")
			}
			seenCompile = true
		case isolationTestStep:
			run, _ := step["run"].(string)
			if !seenCompile || strings.Count(run, isolationDeadlineTail) != 1 {
				return fmt.Errorf("isolation test alarm no longer derives from the job deadline")
			}
			step["run"] = strings.Replace(run, isolationDeadlineTail, isolationLegacyTail, 1)
			seenTest = true
			kept = append(kept, step)
		default:
			kept = append(kept, v)
		}
	}
	if !seenDeadline || !seenCompile || !seenTest {
		return fmt.Errorf("isolation shard lost its deadline, compile or test step")
	}
	job["steps"] = kept
	return nil
}
