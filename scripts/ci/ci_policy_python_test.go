package ci_test

import (
	"os/exec"
	"testing"
)

// The Python policy scripts (advisory routing, timing measurement) have no
// workflow step of their own; ci-invariants runs this package, so run their
// unittest here with the exact command a contributor would use.
func TestCIPolicyScriptsPassTheirPythonTests(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "python3", "-I", "-B", "-m", "unittest", "discover", "-s", "scripts/ci", "-p", "test_ci_policy.py")
	cmd.Dir = repositoryRoot(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("python3 -m unittest discover -s scripts/ci -p test_ci_policy.py: %v\n%s", err, out)
	}
}
