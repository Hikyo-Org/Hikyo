package isolation

// Invariant 12's static sweep. Keep this file self-contained: fast feedback runs
// it alone (`go test <this file>`) so PRs need not compile the isolation suite.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/lint"
)

// TestInvariant12CacheDiscipline: every cache holding derived tenant
// material is registered, with its single key constructor and the layer
// that supplies its proof named. The module is swept for cache-shaped
// declarations so a new cache cannot appear unregistered; the ADR's
// keying rule and access rule both have to be answered for it in writing.
//
// The DEK LRU (#43) is keyed by internal/crypto.dekScope, a length-prefixed
// injective encoding of (org_id, project_id); the ADR's keying rule
// exactly. Its access rule sits one layer up: internal/crypto is a locked
// leaf package (boundary-tested) and cannot import the authorization
// package, so proof-gating is the calling seam's obligation, recorded in
// the registry entry and inherited by #50.
func TestInvariant12CacheDiscipline(t *testing.T) {
	registered := authz.RegistryFacts{}.Caches()
	if len(registered) == 0 {
		t.Fatal("cache registry is empty; the DEK LRU (#43) must be registered")
	}
	for name, c := range registered {
		if c.KeyConstructor == "" {
			t.Errorf("cache %q registers no key constructor; ad-hoc key construction is banned", name)
		}
		if c.ProofGatedAt == "" {
			t.Errorf("cache %q does not say which layer supplies its proof", name)
		}
	}

	// The DEK LRU's key constructor must exist and compose the full chain
	// length-prefixed, not by bare concatenation.
	src, err := os.ReadFile(filepath.Join("..", "crypto", "keyring.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "func dekScope(orgID, projectID string) string {") {
		t.Error("internal/crypto.dekScope moved or changed shape; re-verify the DEK LRU's keying against invariant 12")
	}
	if !strings.Contains(string(src), "appendLP(appendLP(nil, []byte(orgID)), []byte(projectID))") {
		t.Error("the DEK LRU is no longer keyed by a length-prefixed full chain; bare concatenation collides across scope boundaries")
	}

	// Sweep: any cache-shaped declaration must belong to a registered cache.
	declared, err := packageScopeNames(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	knownPkgs := map[string]bool{
		lint.Module + "/internal/crypto": true, // the DEK LRU, registered below
		lint.Module + "/internal/authz":  true, // holds the registry itself
		// The JWKS cache (#62), registered as `oidcfed.jwks`. The sweep matches
		// on the TYPE NAME, so a package whose cache is registered still trips it;
		// the registry entry is what states the keying and the proof-gating.
		lint.Module + "/internal/oidcfed": true,
		// Public release metadata cache, registered as updatecheck.releases.
		lint.Module + "/internal/updatecheck": true,
		// Bounded pure RE2 program cache, registered as parameters.patterns.
		lint.Module + "/internal/parameters": true,
		// Verified nightly download directories, registered as
		// selfupdate.nightly-downloads.
		lint.Module + "/internal/selfupdate": true,
	}
	// Register this declaration precisely; future app caches still need their
	// own key and access review instead of inheriting a package exemption.
	registeredDeclarations := map[string]string{
		lint.Module + "/internal/securityfeed.validateCache":   "securityfeed.metadata",
		lint.Module + "/internal/app.cachedSecurityStage":      "app.security-stage",
		lint.Module + "/internal/app.cachedSecurityStageImage": "app.security-stage",
		lint.Module + "/internal/app.securityStageCache":       "app.security-stage",
		lint.Module + "/internal/store.auditActorCache":        "store.audit-actor-kind",
		lint.Module + "/internal/store.cachedSQLiteDriver":     "store.sqlite-statements",
		lint.Module + "/internal/app.cachedUnattendedImage":    "app.unattended-image",
		lint.Module + "/internal/operator.capabilityCacheTTL":  "operator.delivery-capabilities",
		// The path of the selfupdate installer cache.
		lint.Module + "/internal/app.downloadCache": "selfupdate.nightly-downloads",
		// The Linux-only test of hostupgrade.PrepareCacheDirectory: that directory is a selfupdate installer cache.
		lint.Module + "/internal/hostupgrade.TestLinuxSecurityCacheRequiresPrivateRootOwnedStorage": "selfupdate.nightly-downloads",
	}
	for _, finding := range cacheDeclarationFindings(declared, knownPkgs, registeredDeclarations, registered) {
		t.Error(finding)
	}
}

// cacheDeclarationFindings reports each cache-shaped declaration that neither a
// known package nor a registered declaration accounts for. An external test
// package keeps its "_test" path, so it is checked, not exempt.
func cacheDeclarationFindings(declared map[string][]string, knownPkgs map[string]bool, registeredDeclarations map[string]string, registered map[string]authz.Cache) []string {
	var findings []string
	for pkgPath, names := range declared {
		if pkgPath == lint.Module+"/internal/isolation" || knownPkgs[pkgPath] {
			continue // the harness names the invariant; crypto's cache is registered
		}
		for _, name := range names {
			if key := registeredDeclarations[pkgPath+"."+name]; key != "" {
				if _, ok := registered[key]; !ok {
					findings = append(findings, fmt.Sprintf("%s.%s references missing cache registry entry %q", pkgPath, name, key))
				}
				continue
			}
			if strings.Contains(strings.ToLower(name), "cache") {
				findings = append(findings, fmt.Sprintf("%s.%s: cache-shaped declaration with no entry in the cache registry; state its key constructor and proof-gating layer (invariant 12)", pkgPath, name))
			}
		}
	}
	return findings
}

func TestCacheDeclarationFindingsChecksExternalTestPackages(t *testing.T) {
	known := map[string]bool{lint.Module + "/internal/crypto": true}
	got := cacheDeclarationFindings(map[string][]string{
		lint.Module + "/internal/crypto":      {"dekCache"},
		lint.Module + "/internal/crypto_test": {"probeCache"},
	}, known, nil, nil)
	if len(got) != 1 || !strings.HasPrefix(got[0], lint.Module+"/internal/crypto_test.probeCache:") {
		t.Fatalf("findings = %q, want only the external test package's probeCache", got)
	}
}

// packageScopeNames lists the package-scope declaration names (functions, types,
// variables and constants; not methods or blank names) of every Go package of
// the module under root, keyed by import path, an external test package under
// its path plus "_test". It reads every file whatever its build constraints,
// test files included, so a cache hidden behind a tag or in a test still trips
// the sweep. Like `go list ./...`, it skips fixture, vendored and dependency
// trees, directories named with a leading "." or "_" (nested checkouts such as
// .claude/worktrees), and nested modules.
func packageScopeNames(root string) (map[string][]string, error) {
	out := map[string][]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipSweepDir(root, path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkgPath := lint.Module
		if rel != "." {
			pkgPath += "/" + filepath.ToSlash(rel)
		}
		if strings.HasSuffix(file.Name.Name, "_test") {
			pkgPath += "_test"
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name.Name != "_" && d.Name.Name != "init" {
					out[pkgPath] = append(out[pkgPath], d.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch sp := spec.(type) {
					case *ast.TypeSpec:
						out[pkgPath] = append(out[pkgPath], sp.Name.Name)
					case *ast.ValueSpec:
						for _, n := range sp.Names {
							if n.Name != "_" {
								out[pkgPath] = append(out[pkgPath], n.Name)
							}
						}
					}
				}
			}
		}
		return nil
	})
	return out, err
}

func skipSweepDir(root, path, name string) bool {
	switch name {
	case "testdata", "vendor", "node_modules":
		return true
	}
	if path == root {
		return false
	}
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return true
	}
	_, err := os.Stat(filepath.Join(path, "go.mod"))
	return err == nil
}

// The sweep behaves like `go list ./...` about nested checkouts and modules,
// yet still reads build-ignored files of a normal package.
func TestPackageScopeNamesSkipsNestedTreesButSweepsIgnoredFiles(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".claude/worktrees/probe/internal/crypto/keyring.go", "package crypto\ntype dekCache struct{}\n")
	write("_scratch/x.go", "package x\ntype scratchCache struct{}\n")
	write("nested/go.mod", "module example.test/nested\n")
	write("nested/x.go", "package nested\ntype nestedCache struct{}\n")
	write("internal/normal/ignored.go", "//go:build ignore\n\npackage normal\n\ntype hiddenCache struct{}\n")
	write("internal/normal/ext_test.go", "package normal_test\n\ntype extCache struct{}\n")

	got, err := packageScopeNames(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("sweep saw %v, want only internal/normal and internal/normal_test", got)
	}
	if names := got[lint.Module+"/internal/normal"]; len(names) != 1 || names[0] != "hiddenCache" {
		t.Errorf("build-ignored file not swept: %v", got)
	}
	if names := got[lint.Module+"/internal/normal_test"]; len(names) != 1 || names[0] != "extCache" {
		t.Errorf("external test package not swept under its _test path: %v", got)
	}
}
