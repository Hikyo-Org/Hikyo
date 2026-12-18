package ci_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
			stub := "#!/bin/sh\n: >\"$MIRROR_MARKER\"\n"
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
			cmd.Env = []string{"PATH=" + bin, "MIRROR_MARKER=" + mirror}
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

// Each lane runs its own suites and skips the others. Every external command is
// a logging stub inside a throwaway repository, so no cluster, Docker daemon or
// download is touched and the log shows exactly which suites the script routed to.
func TestK8sE2ELaneRouting(t *testing.T) {
	root := repositoryRoot(t)
	script, err := os.ReadFile(filepath.Join(root, "scripts/ci/k8s-e2e.sh"))
	if err != nil {
		t.Fatal(err)
	}
	const (
		operator     = "go test -count=1 -tags k8se2e"
		chart        = "chart-kind.sh"
		replacements = "unattended-kind.sh"
	)
	for name, tc := range map[string]struct {
		args []string
		want []string
	}{
		"default is all": {nil, []string{operator, chart, replacements}},
		"all":            {[]string{"all"}, []string{operator, chart, replacements}},
		"operator":       {[]string{"operator"}, []string{operator}},
		"chart":          {[]string{"chart"}, []string{chart}},
		"replacements":   {[]string{"replacements"}, []string{replacements}},
	} {
		t.Run(name, func(t *testing.T) {
			// A directory with a space proves the stubs never rely on unquoted paths.
			repo := filepath.Join(t.TempDir(), "fake repo")
			ci := filepath.Join(repo, "scripts/ci")
			bin := filepath.Join(repo, "bin")
			logFile := filepath.Join(repo, "calls.log")
			for _, dir := range []string{ci, bin} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path, body string) {
				if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(ci, "k8s-e2e.sh"), string(script))
			logging := "#!/bin/sh\necho \"$(basename \"$0\") $*\" >>\"$CALL_LOG\"\n"
			for _, name := range []string{"configure-docker-mirror.sh", "fetch-pinned-tool.sh", "install-corepack.sh", "build-spa.sh", "chart-kind.sh", "unattended-docker.sh", "unattended-operator.sh", "unattended-kind.sh"} {
				write(filepath.Join(ci, name), logging)
			}
			write(filepath.Join(ci, "k8s-native-registry.sh"), "native_registry_cleanup() { :; }\nnative_registry_setup() { echo \"native_registry_setup $*\" >>\"$CALL_LOG\"; }\n")
			for _, name := range []string{"kind", "docker", "node", "helm"} {
				write(filepath.Join(bin, name), logging)
			}
			// kind lists no clusters; go records the call and fakes the chart fixture output.
			write(filepath.Join(bin, "kind"), "#!/bin/sh\necho \"kind $*\" >>\"$CALL_LOG\"\n")
			write(filepath.Join(bin, "go"), "#!/bin/sh\necho \"go $*\" >>\"$CALL_LOG\"\nif [ -n \"${HIKYO_CHART_FIXTURE_OUTPUT:-}\" ]; then mkdir -p \"$HIKYO_CHART_FIXTURE_OUTPUT\" && echo flags >\"$HIKYO_CHART_FIXTURE_OUTPUT/ldflags\"; fi\n")
			write(filepath.Join(bin, "git"), "#!/bin/sh\ncase \"$*\" in\n\"rev-parse --show-toplevel\") echo \"$FAKE_REPO\" ;;\n\"rev-parse HEAD\") echo 0123456789abcdef0123456789abcdef01234567 ;;\n*) exit 1 ;;\nesac\n")
			write(filepath.Join(bin, "uname"), "#!/bin/sh\necho Darwin\n") // skips the Linux-only toolchain install
			for _, tool := range []string{"dirname", "mktemp", "cat", "rm", "grep", "mkdir", "basename"} {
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
			cmd := exec.CommandContext(t.Context(), bash, append([]string{filepath.Join(ci, "k8s-e2e.sh")}, tc.args...)...)
			cmd.Dir = repo
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "CALL_LOG=" + logFile, "FAKE_REPO=" + repo, "TMPDIR=" + t.TempDir()}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %v\n%s", tc.args, err, out)
			}
			raw, err := os.ReadFile(logFile)
			if err != nil {
				t.Fatal(err)
			}
			log := string(raw)
			for _, suite := range []string{operator, chart, replacements} {
				if ran := strings.Contains(log, suite); ran != slices.Contains(tc.want, suite) {
					t.Errorf("%v: suite %q ran = %v, want %v\n%s", tc.args, suite, ran, !ran, log)
				}
			}
		})
	}
}
