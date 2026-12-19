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
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestEmulatorStartFailsFastWhenEndpointNeverAnswers(t *testing.T) {
	if _, err := exec.LookPath("timeout"); err != nil {
		t.Skip("GNU timeout is not installed on this host; TestDockerBoundedNeedsTimeout covers that path")
	}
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
			cmd.Env = append(cleanEnv(),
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

// answeringEndpoint serves 200 on /ready over TLS and returns its port and CA certificate path.
func answeringEndpoint(t *testing.T) (port, cacert string) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ready" {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	cacert = filepath.Join(t.TempDir(), "cert.pem")
	if err := os.WriteFile(cacert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port, cacert
}

func TestEmulatorReadinessSucceedsWhenEndpointAnswers(t *testing.T) {
	port, cacert := answeringEndpoint(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", filepath.Join(repositoryRoot(t), "scripts", "ci", "wait-emulator-ready.sh"), "unused-container", port, "/ready", cacert)
	cmd.Env = append(cleanEnv(), "HIKYO_EMULATOR_READY_SECONDS=10")
	cmd.WaitDelay = time.Second
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("readiness wait failed against an answering endpoint: %v\n%s", err, output)
	}
}

func TestEmulatorReadinessRejectsSuccessInDeadlineSecond(t *testing.T) {
	port, cacert := answeringEndpoint(t)
	// A fake date reads 100 for the deadline and the probe start, then 102: the probe answered in the deadline second.
	bin := t.TempDir()
	clock := filepath.Join(bin, "clock")
	if err := os.WriteFile(clock, []byte("100\n100\n102\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeDate := "#!/bin/sh\nhead -n 1 \"$HIKYO_TEST_CLOCK\"\n[ \"$(wc -l <\"$HIKYO_TEST_CLOCK\")\" -le 1 ] || { tail -n +2 \"$HIKYO_TEST_CLOCK\" >\"$HIKYO_TEST_CLOCK.next\" && mv \"$HIKYO_TEST_CLOCK.next\" \"$HIKYO_TEST_CLOCK\"; }\n"
	if err := os.WriteFile(filepath.Join(bin, "date"), []byte(fakeDate), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", filepath.Join(repositoryRoot(t), "scripts", "ci", "wait-emulator-ready.sh"), "unused-container", port, "/ready", cacert)
	cmd.Env = append(cleanEnv(), "HIKYO_EMULATOR_READY_SECONDS=2", "HIKYO_TEST_CLOCK="+clock, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.WaitDelay = time.Second
	output, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "last curl exit 0 after the window;") {
		t.Fatalf("a success in the deadline second was accepted or misreported: %v\n%s", err, output)
	}
}

func TestEmulatorReadinessRejectsMalformedWindow(t *testing.T) {
	for _, window := range []string{"60s", "-1", "08", "abc"} {
		cmd := exec.CommandContext(t.Context(), "sh", filepath.Join(repositoryRoot(t), "scripts", "ci", "wait-emulator-ready.sh"), "unused-container", "1", "/ready", "unused-cacert")
		cmd.Env = append(cleanEnv(), "HIKYO_EMULATOR_READY_SECONDS="+window)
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

// A docker CLI that never answers must fail the start script by command name, not hang it.
func TestEmulatorStartFailsFastWhenDockerCLIHangs(t *testing.T) {
	if _, err := exec.LookPath("timeout"); err != nil {
		t.Skip("GNU timeout is not installed on this host; TestDockerBoundedNeedsTimeout covers that path")
	}
	root := repositoryRoot(t)
	for _, script := range []string{"start-floci-emulator.sh", "start-aws-emulator.sh"} {
		for _, hang := range []struct{ name, fake, want string }{
			{"run", "exec sleep 600\n", "docker run --detach"},
			// run succeeds, the endpoint refuses connections, then the diagnostic logs call hangs.
			{"logs", "[ \"$1\" != logs ] && exit 0\nexec sleep 600\n", "docker logs hikyo-"},
		} {
			t.Run(script+"/"+hang.name, func(t *testing.T) {
				bin := t.TempDir()
				if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\n"+hang.fake), 0o755); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, "sh", filepath.Join(root, "scripts", "ci", script), t.TempDir())
				cmd.Env = append(cleanEnv(),
					"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
					"HIKYO_DOCKER_CLI_SECONDS=1",
					"HIKYO_EMULATOR_READY_SECONDS=1",
					"HIKYO_TEST_FLOCI_PORT=1", "HIKYO_TEST_MOTO_PORT=1",
					"GITHUB_ACTIONS=",
				)
				cmd.WaitDelay = time.Second
				output, err := cmd.CombinedOutput()
				if ctx.Err() != nil {
					t.Fatalf("start script hung on a docker CLI that never answers:\n%s", output)
				}
				if err == nil {
					t.Fatalf("start script succeeded with a hung docker CLI:\n%s", output)
				}
				if !strings.Contains(string(output), hang.want) || !strings.Contains(string(output), "did not finish within 1s") {
					t.Fatalf("failure does not name the hung docker command:\n%s", output)
				}
			})
		}
	}
}

// runDockerBounded runs docker-bounded.sh ("600 run x") with the given PATH, which supplies the fake docker, and extra env.
func runDockerBounded(t *testing.T, path string, env ...string) (string, error) {
	t.Helper()
	root := repositoryRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", filepath.Join(root, "scripts", "ci", "docker-bounded.sh"), "600", "run", "x")
	cmd.Env = append(append(cleanEnv(), "PATH="+path), env...)
	cmd.WaitDelay = time.Second
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("docker-bounded.sh hung:\n%s", output)
	}
	return string(output), err
}

func hangingDockerDir(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexec sleep 600\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestDockerBoundedNeedsTimeout(t *testing.T) {
	// A PATH holding only a fake docker has no timeout, as on stock macOS.
	output, err := runDockerBounded(t, hangingDockerDir(t))
	if err == nil || !strings.Contains(output, "needs GNU timeout") || !strings.Contains(output, "coreutils") {
		t.Fatalf("missing timeout must fail by name with the fix, got err=%v:\n%s", err, output)
	}
}

func TestDockerBoundedClampsToJobDeadline(t *testing.T) {
	timeoutPath, err := exec.LookPath("timeout")
	if err != nil {
		t.Skip("GNU timeout is not installed on this host")
	}
	bin := hangingDockerDir(t)
	if err := os.Symlink(timeoutPath, filepath.Join(bin, "timeout")); err != nil {
		t.Fatal(err)
	}
	// sleep and date live in the system PATH; keep it after the fake docker.
	path := bin + string(os.PathListSeparator) + os.Getenv("PATH")
	now := time.Now().Unix()

	// The 600s bound versus a 15s deadline, less 6s to stop docker (so at most 9): the reported bound proves which one won,
	// independent of how slowly the host scheduled the process.
	output, err := runDockerBounded(t, path, "ISOLATION_DEADLINE="+strconv.FormatInt(now+15, 10))
	if got := reportedSeconds(t, output, `did not finish within (\d+)s`); err == nil || got > 9 {
		t.Fatalf("bound must be clamped to the job deadline (reported %ds), got err=%v:\n%s", got, err, output)
	}

	output, err = runDockerBounded(t, path, "ISOLATION_DEADLINE="+strconv.FormatInt(now-1, 10))
	if err == nil || !strings.Contains(output, "job deadline has already passed") {
		t.Fatalf("a spent deadline must fail without starting docker, got err=%v:\n%s", err, output)
	}
}

// A caller piping into docker (login --password-stdin, load) must reach it: a
// backgrounded command otherwise reads /dev/null.
func TestDockerBoundedPassesStdinToDocker(t *testing.T) {
	timeoutPath, err := exec.LookPath("timeout")
	if err != nil {
		t.Skip("GNU timeout is not installed on this host")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\ncat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(timeoutPath, filepath.Join(bin, "timeout")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", filepath.Join(repositoryRoot(t), "scripts", "ci", "docker-bounded.sh"), "30", "login", "--password-stdin")
	cmd.Env = append(cleanEnv(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Stdin = strings.NewReader("piped-secret\n")
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "piped-secret") {
		t.Fatalf("docker must read the caller's stdin, got err=%v:\n%s", err, output)
	}
}

func TestDockerBoundedPassesThroughDockersOwnExitCodes(t *testing.T) {
	timeoutPath, err := exec.LookPath("timeout")
	if err != nil {
		t.Skip("GNU timeout is not installed on this host")
	}
	for _, code := range []string{"124", "137"} {
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\necho own-failure >&2\nexit "+code+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(timeoutPath, filepath.Join(bin, "timeout")); err != nil {
			t.Fatal(err)
		}
		// A 1s bound with an instant exit: whole-second clocks must not turn it into a timeout.
		output, err := runDockerBounded(t, bin+string(os.PathListSeparator)+os.Getenv("PATH"), "HIKYO_DOCKER_CLI_SECONDS=1")
		var exit *exec.ExitError
		if !errors.As(err, &exit) || strconv.Itoa(exit.ExitCode()) != code {
			t.Fatalf("docker's own exit %s must pass through, got err=%v:\n%s", code, err, output)
		}
		if !strings.Contains(output, "own-failure") || strings.Contains(output, "did not finish") {
			t.Fatalf("docker's own exit %s must keep its stderr and not claim a timeout:\n%s", code, output)
		}
	}
}

func TestEmulatorReadinessWindowClampsToJobDeadline(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cert := filepath.Join(t.TempDir(), "cert.pem")
	if err := os.WriteFile(cert, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	root := repositoryRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	run := func(deadline int64) (string, error) {
		cmd := exec.CommandContext(ctx, "/bin/sh", filepath.Join(root, "scripts", "ci", "wait-emulator-ready.sh"), "c", "1", "/", cert)
		cmd.Env = append(cleanEnv(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
			"HIKYO_EMULATOR_READY_SECONDS=600", "ISOLATION_DEADLINE="+strconv.FormatInt(deadline, 10))
		cmd.WaitDelay = time.Second
		output, err := cmd.CombinedOutput()
		return string(output), err
	}
	output, err := run(time.Now().Unix() + 10)
	if got := reportedSeconds(t, output, `never succeeded within (\d+)s`); ctx.Err() != nil || err == nil || got > 10 {
		t.Fatalf("600s window must be clamped to the job deadline (reported %ds), got err=%v:\n%s", got, err, output)
	}
	output, err = run(time.Now().Unix() - 2)
	if err == nil || !strings.Contains(output, "job deadline has already passed") || strings.Contains(output, "within -") {
		t.Fatalf("a spent deadline must fail at once without a negative window, got err=%v:\n%s", err, output)
	}
}

// reportedSeconds returns the number captured by pattern, failing the test when absent.
func reportedSeconds(t *testing.T, output, pattern string) int {
	t.Helper()
	m := regexp.MustCompile(pattern).FindStringSubmatch(output)
	if m == nil {
		t.Fatalf("output does not match %q:\n%s", pattern, output)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDockerBoundedExitsOnSignalWithoutClaimingATimeout(t *testing.T) {
	timeoutPath, err := exec.LookPath("timeout")
	if err != nil {
		t.Skip("GNU timeout is not installed on this host")
	}
	bin := t.TempDir()
	started := filepath.Join(bin, "started")
	pidFile := filepath.Join(bin, "pid")
	// docker ignores TERM, so only a sweep of timeout's process group can stop it.
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\ntrap '' TERM\necho $$ >"+pidFile+"\n: >"+started+"\nexec sleep 600\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(timeoutPath, filepath.Join(bin, "timeout")); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	cmd := exec.CommandContext(t.Context(), "/bin/sh", filepath.Join(repositoryRoot(t), "scripts", "ci", "docker-bounded.sh"), "600", "run", "x")
	cmd.Env = append(cleanEnv(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Stderr, cmd.Stdout = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Signal only once docker is running, so the traps are certainly installed.
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatal("fake docker never started")
		}
	}
	signalled := time.Now()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case err := <-waited:
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 143 || strings.Contains(out.String(), "did not finish") {
			t.Fatalf("TERM must exit 143 without a timeout claim, got err=%v:\n%s", err, out.String())
		}
		// Wait also waits for docker to release our stdout; holding it until
		// timeout's 5s kill-after means the interrupt did not stop docker.
		if held := time.Since(signalled); held >= 4*time.Second {
			t.Fatalf("docker kept our stdout for %s after the wrapper was interrupted:\n%s", held, out.String())
		}
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("wrapper ignored TERM until the bound ran out:\n%s", out.String())
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); processRunning(t, pid); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			if proc, err := os.FindProcess(pid); err == nil {
				_ = proc.Kill()
			}
			t.Fatalf("docker (pid %d) outlived the interrupted wrapper", pid)
		}
	}
}

// cleanEnv is the parent environment without the isolation_shard job deadline, which
// would otherwise clamp or refuse the bounds these tests assert. Tests that need a
// deadline append their own after it.
func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "ISOLATION_DEADLINE=") {
			env = append(env, kv)
		}
	}
	return env
}

func TestEmulatorTestsStripInheritedJobDeadline(t *testing.T) {
	timeoutPath, err := exec.LookPath("timeout")
	if err != nil {
		t.Skip("GNU timeout is not installed on this host")
	}
	t.Setenv("ISOLATION_DEADLINE", "1") // long past, as in a job near its deadline
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(timeoutPath, filepath.Join(bin, "timeout")); err != nil {
		t.Fatal(err)
	}
	output, err := runDockerBounded(t, bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 || strings.Contains(output, "deadline") {
		t.Fatalf("an inherited ISOLATION_DEADLINE leaked into the wrapper, got err=%v:\n%s", err, output)
	}
}

func TestDockerBoundedDoesNotCallASupervisorFailureATimeout(t *testing.T) {
	bin := t.TempDir()
	for name, body := range map[string]string{"docker": "exit 0", "timeout": "echo timeout: cannot run command >&2\nexit 126"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	output, err := runDockerBounded(t, bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 126 || strings.Contains(output, "did not finish") {
		t.Fatalf("timeout's own failure must pass through as 126, got err=%v:\n%s", err, output)
	}
}

// timeout exiting 0 without docker's status recorded (the inner shell saw an
// outside TERM) leaves docker's result unknown, which must not read as success.
func TestDockerBoundedTreatsAnUnrecordedResultAsFailure(t *testing.T) {
	bin := t.TempDir()
	for name, body := range map[string]string{"docker": "exit 0", "timeout": "exit 0"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	output, err := runDockerBounded(t, bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() == 0 || !strings.Contains(output, "could not supervise") {
		t.Fatalf("an unrecorded docker result must fail, got err=%v:\n%s", err, output)
	}
}

// docker that ignores TERM must still be dead when the wrapper returns, so a $(...) capture cannot hang on it.
func TestDockerBoundedLeavesNoDockerBehindWhenItIgnoresTERM(t *testing.T) {
	timeoutPath, err := exec.LookPath("timeout")
	if err != nil {
		t.Skip("GNU timeout is not installed on this host")
	}
	bin := t.TempDir()
	pidFile := filepath.Join(bin, "pid")
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\ntrap '' TERM\necho $$ >"+pidFile+"\nexec sleep 20\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(timeoutPath, filepath.Join(bin, "timeout")); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	output, err := runDockerBounded(t, bin+string(os.PathListSeparator)+os.Getenv("PATH"), "HIKYO_DOCKER_CLI_SECONDS=1")
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(output, "did not finish within 1s") {
		t.Fatalf("a docker ignoring TERM must still be reported by name, got err=%v:\n%s", err, output)
	}
	// Returning at the 1s bound means timeout gave up while docker still held the pipe.
	if elapsed < 4*time.Second {
		t.Fatalf("wrapper returned after %s, before the kill-after grace killed docker:\n%s", elapsed, output)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); processRunning(t, pid); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			if proc, err := os.FindProcess(pid); err == nil {
				_ = proc.Kill()
			}
			t.Fatalf("docker (pid %d) survived the wrapper", pid)
		}
	}
}

// processRunning reports whether pid is still executing. A killed process its new
// parent has not reaped yet is a zombie: it holds no pipes and counts as gone.
func processRunning(t *testing.T, pid int) bool {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return false // ps exits non-zero when no such process exists
	}
	if err != nil {
		t.Fatalf("ps could not inspect pid %d: %v", pid, err)
	}
	state := strings.TrimSpace(string(out))
	return state != "" && !strings.HasPrefix(state, "Z")
}

// The launchers may remove only a stopped container carrying their own label, never a foreign one of the same name.
func TestEmulatorStartRemovesOnlyItsOwnLabelledLeftover(t *testing.T) {
	timeoutPath, err := exec.LookPath("timeout")
	if err != nil {
		t.Skip("GNU timeout is not installed on this host")
	}
	root := repositoryRoot(t)
	for _, tc := range []struct{ script, name string }{
		{"start-floci-emulator.sh", "hikyo-floci-emulator"},
		{"start-aws-emulator.sh", "hikyo-aws-emulator"},
	} {
		for _, found := range []string{"", "abc123"} {
			t.Run(tc.script+"/found="+found, func(t *testing.T) {
				bin := t.TempDir()
				log := filepath.Join(bin, "log")
				fake := "#!/bin/sh\necho \"$*\" >>" + log + "\n[ \"$1\" = ps ] && echo \"$FAKE_PS\"\nexit 0\n"
				if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(timeoutPath, filepath.Join(bin, "timeout")); err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(t.Context(), "sh", filepath.Join(root, "scripts", "ci", tc.script), t.TempDir())
				cmd.Env = append(cleanEnv(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
					"FAKE_PS="+found, "HIKYO_EMULATOR_READY_SECONDS=1", "HIKYO_TEST_FLOCI_PORT=1", "HIKYO_TEST_MOTO_PORT=1", "GITHUB_ACTIONS=")
				cmd.WaitDelay = time.Second
				_ = cmd.Run() // readiness fails on purpose; only the docker calls matter
				raw, err := os.ReadFile(log)
				if err != nil {
					t.Fatal(err)
				}
				calls := string(raw)
				label := "label=org.hikyo.ci-launcher=start-" + strings.TrimSuffix(strings.TrimPrefix(tc.script, "start-"), ".sh") + ".sh"
				for _, want := range []string{"name=^" + tc.name + "$", label, "--label " + strings.TrimPrefix(label, "label=")} {
					if !strings.Contains(calls, want) {
						t.Fatalf("docker calls miss %q:\n%s", want, calls)
					}
				}
				if strings.Contains(calls, "--force") {
					t.Fatalf("cleanup must not force-remove:\n%s", calls)
				}
				removed := strings.Contains(calls, "\nrm abc123\n") || strings.HasPrefix(calls, "rm abc123\n")
				if removed != (found != "") {
					t.Fatalf("rm of the matched id = %v with ps result %q:\n%s", removed, found, calls)
				}
			})
		}
	}
}
