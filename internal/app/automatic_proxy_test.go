//go:build darwin || linux

package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// `hikyo upgrade` and a native security upgrade take the proxy of the route check from the host file,
// or use none. The caller's environment has no effect on it.
func TestAutomaticUpgradeRevocationProxyIsTheHostFiles(t *testing.T) {
	const process, hostFile = "http://process-proxy.invalid:3128", "http://host-proxy.invalid:3128"
	// net/http reads the proxy variables once per process, so this runs in its own.
	if os.Getenv("HIKYO_TEST_PROXY_CHILD") == "" {
		command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		command.Env = append(os.Environ(), "HIKYO_TEST_PROXY_CHILD=1", "HTTPS_PROXY="+process, "https_proxy="+process, "NO_PROXY=", "no_proxy=")
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		return
	}
	for _, tc := range []struct {
		host map[string]string
		want string
	}{
		{nil, ""},
		{map[string]string{"HTTP_PROXY": hostFile}, ""},
		{map[string]string{"HTTPS_PROXY": hostFile}, hostFile},
		{map[string]string{"https_proxy": hostFile}, hostFile},
		{map[string]string{"HTTPS_PROXY": hostFile, "NO_PROXY": "github.com"}, ""},
	} {
		environment := map[string]string{"HIKYO_DB": "sqlite:/var/lib/hikyo/hikyo.db", "HIKYO_UPGRADE_STATE_DIR": t.TempDir()}
		maps.Copy(environment, tc.host)
		cfg, err := loadAutomaticConfiguration(environment)
		if err != nil {
			t.Fatal(err)
		}
		if got := contactOf(t, cfg).proxy; got != tc.want {
			t.Errorf("host file %v: proxy %q, want %q", tc.host, got, tc.want)
		}
	}
}

// RunAutomaticUpgrade needs Linux, root and systemd, so this reads its source: the configuration of
// the route check comes from the loader above, given the host's own environment, and nothing in the
// function replaces it.
func TestRunAutomaticUpgradeLoadsTheHostFilesConfiguration(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "automatic_upgrade.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var loads []string
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Name.Name != "RunAutomaticUpgrade" {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			assign, ok := node.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for _, left := range assign.Lhs {
				name := types.ExprString(left)
				if name == "environment" || name == "cfg" || strings.HasPrefix(name, "cfg.Upgrade") {
					loads = append(loads, name+" = "+types.ExprString(assign.Rhs[0]))
				}
			}
			return true
		})
	}
	want := []string{"environment = host.Environment()", "cfg = loadAutomaticConfiguration(environment)"}
	if !slices.Equal(loads, want) {
		t.Fatalf("RunAutomaticUpgrade loads its configuration by %q, want %q", loads, want)
	}
}
