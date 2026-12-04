package ci_test

import (
	"os/exec"
	"testing"
)

func TestModuleOriginFixtures(t *testing.T) {
	if output, err := exec.Command("sh", "verify-module-origins_test.sh").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}
