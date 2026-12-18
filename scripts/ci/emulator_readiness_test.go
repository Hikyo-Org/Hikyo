package ci_test

import (
	"context"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEmulatorStartFailsFastWhenEndpointNeverAnswers(t *testing.T) {
	root := repositoryRoot(t)
	for _, tc := range []struct{ script, portEnv string }{
		{"start-floci-emulator.sh", "HIKYO_TEST_FLOCI_PORT"},
		{"start-aws-emulator.sh", "HIKYO_TEST_MOTO_PORT"},
	} {
		t.Run(tc.script, func(t *testing.T) {
			listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			go func() {
				var held []net.Conn
				defer func() {
					for _, conn := range held {
						_ = conn.Close()
					}
				}()
				for {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					held = append(held, conn)
				}
			}()
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", filepath.Join(root, "scripts", "ci", tc.script), t.TempDir())
			cmd.Env = append(os.Environ(),
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				tc.portEnv+"="+portOf(t, listener),
				"HIKYO_EMULATOR_READY_SECONDS=2",
				// Skip the CI-only Docker mirror setup, which would reconfigure and restart the runner's real daemon.
				"GITHUB_ACTIONS=",
			)
			// The killed sh can leave curl holding the output pipe; stop waiting for it.
			cmd.WaitDelay = time.Second
			output, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatalf("start script hung on an emulator that accepts but never answers:\n%s", output)
			}
			if err == nil {
				t.Fatalf("start script succeeded against an emulator that never answers:\n%s", output)
			}
			if !strings.Contains(string(output), "readiness probe") || !strings.Contains(string(output), "never succeeded") {
				t.Fatalf("failure does not name the stuck readiness stage:\n%s", output)
			}
			// Exit 28 is curl's timeout: proves the accept-but-never-answer path failed, not a cert or connect error.
			if !strings.Contains(string(output), "last curl exit 28;") {
				t.Fatalf("readiness probe did not fail on its own timeout:\n%s", output)
			}
		})
	}
}

func TestEmulatorReadinessSucceedsWhenEndpointAnswers(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ready" {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	cacert := filepath.Join(t.TempDir(), "cert.pem")
	if err := os.WriteFile(cacert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", filepath.Join(repositoryRoot(t), "scripts", "ci", "wait-emulator-ready.sh"), "unused-container", port, "/ready", cacert)
	cmd.Env = append(os.Environ(), "HIKYO_EMULATOR_READY_SECONDS=10")
	cmd.WaitDelay = time.Second
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("readiness wait failed against an answering endpoint: %v\n%s", err, output)
	}
}

func TestEmulatorReadinessRejectsMalformedWindow(t *testing.T) {
	for _, window := range []string{"60s", "-1", "08", "abc"} {
		cmd := exec.CommandContext(t.Context(), "sh", filepath.Join(repositoryRoot(t), "scripts", "ci", "wait-emulator-ready.sh"), "unused-container", "1", "/ready", "unused-cacert")
		cmd.Env = append(os.Environ(), "HIKYO_EMULATOR_READY_SECONDS="+window)
		output, err := cmd.CombinedOutput()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 || !strings.Contains(string(output), "must be a whole number of seconds") {
			t.Errorf("window %q: want exit 2 naming the bad value, got %v\n%s", window, err, output)
		}
	}
}

func portOf(t *testing.T, listener net.Listener) string {
	t.Helper()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}
