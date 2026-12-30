//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A step's timeout-minutes must stop it, as it does under Actions.
func TestExecuteEnforcesStepTimeout(t *testing.T) {
	old := stepTimeoutUnit
	stepTimeoutUnit = time.Second
	defer func() { stepTimeoutUnit = old }()
	pidFile := filepath.Join(t.TempDir(), "child")
	start := time.Now()
	err := execute([]step{{Name: "slow", Run: `sleep 30 & echo $! >"$PID_FILE"; wait`, Env: map[string]string{"PID_FILE": pidFile}, Timeout: 1}})
	if err == nil || !strings.Contains(err.Error(), "timeout") || time.Since(start) > 10*time.Second {
		t.Fatalf("got %v after %v, want a timeout error", err, time.Since(start))
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	// The killed child is reaped by init, so give it a moment to disappear.
	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the step's child %d outlived its timeout", pid)
		}
	}
	stepTimeoutUnit = time.Minute
	if err := execute([]step{{Name: "quick", Run: "true", Timeout: 3}}); err != nil {
		t.Fatal(err)
	}
}
