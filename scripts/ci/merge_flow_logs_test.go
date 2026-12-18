package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Each leg merges only its highest attempt, so a superseded log cannot supply a
// claim the re-run missed; project and group names may contain dashes.
func TestMergeFlowLogsKeepsOnlyEachLegsHighestAttempt(t *testing.T) {
	run := func(t *testing.T, dirs map[string]string) (string, error) {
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
		cmd := exec.CommandContext(t.Context(), "bash", "merge-flow-logs.sh", root, out)
		if b, err := cmd.CombinedOutput(); err != nil {
			return string(b), err
		}
		got, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return string(got), nil
	}
	lines := func(s string) []string {
		l := strings.Fields(s)
		sort.Strings(l)
		return l
	}

	got, err := run(t, map[string]string{
		"flow-log-desktop-1-1":       "d1-old\n",
		"flow-log-desktop-1-2":       "d1-new\n",
		"flow-log-desktop-1-10":      "d1-newest\n",
		"flow-log-mobile-wide-2-1":   "m2-kept\n",
		"flow-log-mobile-wide-2-x-1": "other-leg\n",
	})
	if err != nil {
		t.Fatalf("valid logs: %v\n%s", err, got)
	}
	if want := []string{"d1-newest", "m2-kept", "other-leg"}; strings.Join(lines(got), ",") != strings.Join(want, ",") {
		t.Fatalf("merged %v, want %v", lines(got), want)
	}

	for name, tc := range map[string]struct {
		dirs map[string]string
		msg  string
	}{
		"missing attempt suffix": {map[string]string{"flow-log-desktop-1-x": "x\n"}, "does not end in -<run attempt>"},
		"missing pinned.log":     {map[string]string{"flow-log-desktop-1-1": ""}, "has no pinned.log"},
		"no artifacts":           {map[string]string{}, "no flow-log-* artifacts"},
	} {
		if out, err := run(t, tc.dirs); err == nil || !strings.Contains(out, tc.msg) {
			t.Errorf("%s: want failure containing %q, got err=%v output %q", name, tc.msg, err, out)
		}
	}
}
