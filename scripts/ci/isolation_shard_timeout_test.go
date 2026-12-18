package ci_test

import (
	"regexp"
	"testing"
)

// A hung isolation shard must end in the test binary's own goroutine dump, not
// in the job-limit cancellation that printed nothing (#1955). The binary alarm
// starts after setup and the compile step, so the job budget must cover the
// setup allowance, the compile step's limit and the alarm.
func TestIsolationShardTimeoutFitsJobBudget(t *testing.T) {
	const setupAllowanceMinutes = 2 // every pre-compile step took 1.5 minutes in run 50232985257
	workflow, _ := decodeWorkflow[struct {
		Jobs map[string]struct {
			Timeout int `yaml:"timeout-minutes"`
			Steps   []struct {
				Name    string `yaml:"name"`
				Timeout int    `yaml:"timeout-minutes"`
				Run     string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}](t, "ci.yml")
	job := workflow.Jobs["isolation_shard"]
	compile, alarm := 0, 0
	for _, step := range job.Steps {
		switch step.Name {
		case "Compile the isolation test binary":
			compile = step.Timeout
		case isolationTestStep:
			m := regexp.MustCompile(`-test\.v -test\.timeout=(\d+)m `).FindStringSubmatch(step.Run)
			if m == nil {
				t.Fatalf("test step must run the binary with -test.v and a minute -test.timeout:\n%s", step.Run)
			}
			for _, c := range m[1] {
				alarm = alarm*10 + int(c-'0')
			}
		}
	}
	if compile == 0 || alarm == 0 || job.Timeout == 0 {
		t.Fatalf("missing budget: compile=%d alarm=%d job=%d", compile, alarm, job.Timeout)
	}
	if got := setupAllowanceMinutes + compile + alarm; got > job.Timeout {
		t.Fatalf("setup %d + compile %d + alarm %d = %d minutes exceeds the %d-minute job limit", setupAllowanceMinutes, compile, alarm, got, job.Timeout)
	}
}
