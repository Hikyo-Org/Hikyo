package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The closure job merges the flow logs of exactly the web matrix's legs; the list
// below and the workflow's merge step must both equal that matrix.
var flowLogLegs = []string{"desktop-1", "desktop-2", "desktop-3", "desktop-4", "mobile-1", "mobile-2", "mobile-3", "mobile-4"}

func TestFlowLogLegsMatchTheWebMatrix(t *testing.T) {
	workflow, _ := decodeWorkflow[struct {
		Jobs map[string]struct {
			Strategy struct {
				Matrix struct {
					Project []string `yaml:"project"`
					Group   []int    `yaml:"group"`
				} `yaml:"matrix"`
			} `yaml:"strategy"`
			Steps []mainValidationStep `yaml:"steps"`
		} `yaml:"jobs"`
	}](t, "ci.yml")
	web, closure := workflow.Jobs["web"], workflow.Jobs["web-closure"]
	var legs []string
	for _, project := range web.Strategy.Matrix.Project {
		for _, group := range web.Strategy.Matrix.Group {
			legs = append(legs, project+"-"+strconv.Itoa(group))
		}
	}
	if !slices.Equal(legs, flowLogLegs) {
		t.Fatalf("web matrix legs %v differ from the expected flow-log legs %v", legs, flowLogLegs)
	}
	merges := 0
	for _, step := range closure.Steps {
		if step.Name == "Merge run logs" {
			merges++
			if want := flowLogMergeRun(); step.Run != want {
				t.Fatalf("web-closure merge step runs %q, want %q", step.Run, want)
			}
		}
	}
	if merges != 1 {
		t.Fatalf("web-closure needs exactly one merge step, got %d", merges)
	}
}

func flowLogMergeRun() string {
	return `./scripts/ci/merge-flow-logs.sh flow-logs "$GITHUB_WORKSPACE/merged-pinned.log" ` + strings.Join(flowLogLegs, " ")
}

// A leg's log must come from its own expected artifact: nothing stands in for a
// missing one, and nothing unexpected is merged.
func TestMergeFlowLogsRequiresExactlyTheExpectedLegs(t *testing.T) {
	run := func(t *testing.T, dirs map[string]string, legs ...string) (string, string, error) {
		t.Helper()
		root := t.TempDir()
		for name, body := range dirs {
			if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
				t.Fatal(err)
			}
			if body != "" {
				if err := os.WriteFile(filepath.Join(root, name, "pinned.log"), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		out := filepath.Join(t.TempDir(), "merged.log")
		b, err := exec.CommandContext(t.Context(), "bash", append([]string{"merge-flow-logs.sh", root, out}, legs...)...).CombinedOutput()
		merged, _ := os.ReadFile(out)
		return string(merged), string(b), err
	}

	merged, out, err := run(t, map[string]string{"flow-log-desktop-1": "d1\n", "flow-log-mobile-wide-2": "m2\n"}, "desktop-1", "mobile-wide-2")
	if err != nil || merged != "d1\nm2\n" {
		t.Fatalf("expected legs: merged %q, err %v, output %q", merged, err, out)
	}

	for name, tc := range map[string]struct {
		dirs map[string]string
		legs []string
		msg  string
	}{
		"expected leg missing": {map[string]string{"flow-log-desktop-1": "d1\n"}, []string{"desktop-1", "desktop-2"}, "leg desktop-2 has no flow-log-desktop-2/pinned.log"},
		// The retained older attempt's artifact must not stand in for the current one.
		"only a stale attempt present": {map[string]string{"flow-log-desktop-1": "d1\n", "flow-log-desktop-2-1": "old\n"}, []string{"desktop-1", "desktop-2"}, "unexpected artifact flow-log-desktop-2-1"},
		"missing pinned.log":           {map[string]string{"flow-log-desktop-1": ""}, []string{"desktop-1"}, "leg desktop-1 has no flow-log-desktop-1/pinned.log"},
		"no artifacts":                 {map[string]string{}, []string{"desktop-1"}, "leg desktop-1 has no flow-log-desktop-1/pinned.log"},
		"unexpected leg":               {map[string]string{"flow-log-desktop-1": "d1\n", "flow-log-desktop-9": "x\n"}, []string{"desktop-1"}, "unexpected artifact flow-log-desktop-9"},
	} {
		if _, out, err := run(t, tc.dirs, tc.legs...); err == nil || !strings.Contains(out, tc.msg) {
			t.Errorf("%s: want failure containing %q, got err=%v output %q", name, tc.msg, err, out)
		}
	}
}
