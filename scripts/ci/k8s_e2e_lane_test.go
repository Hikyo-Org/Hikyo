package ci_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The lane argument selects a suite before any cluster work: an unknown lane
// exits 2 untouched, and each known lane (and the default) gets past the check.
func TestK8sE2ELaneArgument(t *testing.T) {
	root := repositoryRoot(t)
	script, err := os.ReadFile(filepath.Join(root, "scripts/ci/k8s-e2e.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		args     []string
		wantExit int
		wantMsg  string
	}{
		"unknown lane":         {[]string{"bogus"}, 2, "unknown k8s lane: bogus"},
		"default is all":       {nil, 1, "kind not found"},
		"all":                  {[]string{"all"}, 1, "kind not found"},
		"operator":             {[]string{"operator"}, 1, "kind not found"},
		"chart":                {[]string{"chart"}, 1, "kind not found"},
		"replacements":         {[]string{"replacements"}, 1, "kind not found"},
		"lane names are exact": {[]string{"Operator"}, 2, "unknown k8s lane: Operator"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			mirror := filepath.Join(dir, "mirror-ran")
			if err := os.WriteFile(filepath.Join(dir, "k8s-e2e.sh"), script, 0o755); err != nil {
				t.Fatal(err)
			}
			stub := "#!/bin/sh\n: >" + mirror + "\n"
			if err := os.WriteFile(filepath.Join(dir, "configure-docker-mirror.sh"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			// A PATH without kind: a known lane stops at the missing binary, so no cluster is touched.
			bin := filepath.Join(dir, "bin")
			if err := os.Mkdir(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, tool := range []string{"git", "dirname"} {
				path, err := exec.LookPath(tool)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
					t.Fatal(err)
				}
			}
			bash, err := exec.LookPath("bash")
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), bash, append([]string{filepath.Join(dir, "k8s-e2e.sh")}, tc.args...)...)
			cmd.Dir = root
			cmd.Env = []string{"PATH=" + bin}
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != tc.wantExit || !strings.Contains(string(out), tc.wantMsg) {
				t.Fatalf("%v: want exit %d with %q, got %v\n%s", tc.args, tc.wantExit, tc.wantMsg, err, out)
			}
			_, ranErr := os.Stat(mirror)
			if (tc.wantExit == 2) == (ranErr == nil) {
				t.Fatalf("%v: docker mirror configured = %v, want it only after a valid lane", tc.args, ranErr == nil)
			}
		})
	}
}
