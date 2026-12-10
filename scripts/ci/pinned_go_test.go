package ci_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func pinnedGo(t *testing.T) (version, sha string) {
	t.Helper()
	mod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(mod), "\n") {
		fields := strings.Fields(line)
		switch {
		case len(fields) == 2 && fields[0] == "toolchain":
			version = fields[1]
		case len(fields) == 2 && fields[0] == "go" && version == "":
			version = "go" + fields[1]
		}
	}
	pin, err := os.ReadFile("pinned-tools/go-linux-amd64.pin")
	if err != nil {
		t.Fatal(err)
	}
	url, sha, _ := strings.Cut(strings.TrimSpace(string(pin)), "\nsha256=")
	if want := "url=https://go.dev/dl/" + version + ".linux-amd64.tar.gz"; url != want {
		t.Fatalf("Go toolchain pin drifted from go.mod: %s, want %s", url, want)
	}
	return version, sha
}

// DEC-26: the rebuild's toolchain pin follows go.mod, and either source
// disagreeing with it stops the install before anything reaches PATH.
func TestPinnedGoToolchain(t *testing.T) {
	version, sha := pinnedGo(t)
	script, err := filepath.Abs("install-pinned-go.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, published, refusal string }{
		{"published checksum differs", strings.Repeat("0", 64), "go.dev publishes"},
		{"downloaded archive differs", sha, "does not match its pinned sha256"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			// Stands in for both go.dev and the download.
			stub := fmt.Sprintf(`#!/bin/sh
out=
while [ "$#" -gt 0 ]; do
	[ "$1" != --output ] || out=$2
	shift
done
if [ -n "$out" ]; then
	echo forged >"$out"
else
	echo '[{"files":[{"filename":"%s.linux-amd64.tar.gz","sha256":"%s"}]}]'
fi
`, version, tc.published)
			if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(stub), 0o700); err != nil {
				t.Fatal(err)
			}
			command := exec.CommandContext(t.Context(), "bash", script, filepath.Join(dir, "dest"))
			command.Env = append(os.Environ(),
				"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"PINNED_TOOL_CACHE="+filepath.Join(dir, "cache"),
				"RUNNER_TEMP="+dir,
				"GITHUB_PATH="+filepath.Join(dir, "path"),
				"GITHUB_ENV="+filepath.Join(dir, "env"))
			output, err := command.CombinedOutput()
			if err == nil || !strings.Contains(string(output), tc.refusal) {
				t.Fatalf("want refusal %q, got %v:\n%s", tc.refusal, err, output)
			}
			if _, err := os.Stat(filepath.Join(dir, "path")); !os.IsNotExist(err) {
				t.Fatalf("refused toolchain reached PATH: %v", err)
			}
		})
	}
}
