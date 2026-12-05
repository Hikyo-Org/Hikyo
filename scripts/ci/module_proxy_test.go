package ci_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The origin checks recognize a `mod` go-import tag only by the proxy requests
// go logs under -x, so pin that behaviour against the real toolchain.
func TestGoLogsModuleProxyRequests(t *testing.T) {
	// The pattern both scripts grep for, narrowed to the fixture proxy.
	logged := regexp.MustCompile(`(?m)^# get http://proxy\.example\.test/.*/@(v/|latest)`)
	// Serves as the HTTP proxy for both the discovery page and the module proxy.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host == "mod.example.test" && r.URL.Query().Get("go-get") == "1" {
			if _, err := io.WriteString(w, `<meta name="go-import" content="mod.example.test/m mod http://proxy.example.test">`); err != nil {
				t.Error(err)
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	// The pin check downloads; the rebuild prefetch lists packages.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"mod download", []string{"mod", "download", "-x", "-json", "mod.example.test/m@v1.0.0"}},
		{"list deps", []string{"list", "-e", "-x", "-deps", "."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range map[string]string{
				"go.mod":  "module example.test/main\n\ngo 1.24\n\nrequire mod.example.test/m v1.0.0\n",
				"go.sum":  "mod.example.test/m v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\nmod.example.test/m v1.0.0/go.mod h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n",
				"main.go": "package main\n\nimport _ \"mod.example.test/m\"\n\nfunc main() {}\n",
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			command := exec.CommandContext(t.Context(), "go", tc.args...)
			command.Dir = dir
			command.Env = append(os.Environ(),
				"GOENV=off", "GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS=-modcacherw", "GOPROXY=direct", "GOSUMDB=off", "GOPRIVATE=", "GONOPROXY=",
				"GOINSECURE=mod.example.test", "GOMODCACHE="+filepath.Join(dir, "modcache"),
				"HTTP_PROXY="+server.URL, "HTTPS_PROXY="+server.URL, "NO_PROXY=", "no_proxy=")
			var stderr strings.Builder
			command.Stderr = &stderr
			// The proxy serves nothing, so only the logged request matters.
			_ = command.Run()
			if !logged.MatchString(stderr.String()) {
				t.Fatalf("go logged no module proxy request:\n%s", stderr.String())
			}
		})
	}
}

// DEC-26: the rebuild refuses a module proxy behind a direct-mode origin.
func TestPrefetchReleaseModules(t *testing.T) {
	script, err := filepath.Abs("prefetch-release-modules.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, request, refusal string }{
		{"discovery only", "https://example.com/m?go-get=1", ""},
		{"module proxy", "https://proxy.invalid/example.com/m/@v/v1.0.0.zip", "sends go to a module proxy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stub := fmt.Sprintf("#!/bin/sh\n[ \"$3\" = -x ] || exit 9\necho '# get %s' >&2\n", tc.request)
			if err := os.WriteFile(filepath.Join(dir, "go"), []byte(stub), 0o700); err != nil {
				t.Fatal(err)
			}
			command := exec.CommandContext(t.Context(), "bash", script)
			command.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			output, err := command.CombinedOutput()
			if (err == nil) != (tc.refusal == "") || !strings.Contains(string(output), tc.refusal) {
				t.Fatalf("want refusal %q, got %v:\n%s", tc.refusal, err, output)
			}
		})
	}
}
