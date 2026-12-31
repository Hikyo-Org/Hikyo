//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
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
	err := execute([]step{{Name: "slow", Run: `sleep 30 & echo $! >"$PID_FILE"; wait`, Env: map[string]string{"PID_FILE": pidFile}, Timeout: 3}})
	if err == nil || !strings.Contains(err.Error(), "timeout") || time.Since(start) > 10*time.Second {
		t.Fatalf("got %v after %v, want a timeout error", err, time.Since(start))
	}
	expectStopped(t, pidFile)
	stepTimeoutUnit = time.Minute
	if err := execute([]step{{Name: "quick", Run: "true", Timeout: 3}}); err != nil {
		t.Fatal(err)
	}
}

// An interrupt of the runner stops the running step and its children.
func TestExecuteStopsTheStepOnInterrupt(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child")
	go func() {
		for {
			if raw, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(raw), "\n") {
				_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	err := execute([]step{{Name: "slow", Run: `sleep 30 & echo $! >"$PID_FILE"; wait`, Env: map[string]string{"PID_FILE": pidFile}}})
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("got %v, want an interrupted step", err)
	}
	expectStopped(t, pidFile)
}

// expectStopped waits for the process named in pidFile to end. A zombie has
// ended: PID 1 of a container may never reap it.
func expectStopped(t *testing.T, pidFile string) {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid := strings.TrimSpace(string(raw))
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		state, _ := exec.CommandContext(t.Context(), "ps", "-o", "stat=", "-p", pid).Output()
		if s := strings.TrimSpace(string(state)); s == "" || strings.HasPrefix(s, "Z") {
			return
		}
		if time.Now().After(deadline) {
			_ = exec.CommandContext(t.Context(), "kill", "-KILL", pid).Run()
			t.Fatalf("the step's child %s is still running", pid)
		}
	}
}
