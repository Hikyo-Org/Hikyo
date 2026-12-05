package ci_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The origin checks recognize a `mod` go-import tag only by the proxy requests
// go logs under -x, so pin that behaviour against the real toolchain.
func TestGoLogsModuleProxyRequests(t *testing.T) {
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
	dir := t.TempDir()
	command := exec.CommandContext(t.Context(), "go", "mod", "download", "-x", "-json", "mod.example.test/m@v1.0.0")
	command.Dir = dir
	command.Env = append(os.Environ(),
		"GOENV=off", "GOWORK=off", "GOFLAGS=", "GOPROXY=direct", "GOSUMDB=off", "GOPRIVATE=", "GONOPROXY=",
		"GOINSECURE=mod.example.test", "GOMODCACHE="+filepath.Join(dir, "modcache"),
		"HTTP_PROXY="+server.URL, "HTTPS_PROXY="+server.URL, "NO_PROXY=", "no_proxy=")
	var stderr strings.Builder
	command.Stderr = &stderr
	if err := command.Run(); err == nil {
		t.Fatal("download from an empty module proxy succeeded")
	}
	want := "# get http://proxy.example.test/mod.example.test/m/@v/v1.0.0.info"
	if !strings.Contains(stderr.String(), want) {
		t.Fatalf("go did not log %q:\n%s", want, stderr.String())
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
