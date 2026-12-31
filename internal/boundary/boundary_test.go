// Package boundary enforces the import direction fixed in the
// system-architecture ADR: internal/store is importable only by
// internal/service (and store's own subpackages plus the wiring layer);
// handlers never import store; store never imports upward.
package boundary

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/lint"
)

const module = "github.com/Hikyo-Org/hikyo"

// ImportConfinement declares the packages that may import one or more external
// dependency module paths. DependencyPrefixes match either the module path
// itself or a subpackage path, never a merely similar string.
type ImportConfinement struct {
	Name               string
	DependencyPrefixes []string
	AllowedImporters   []string
}

// storeImporters is the exact allowlist of packages permitted to import
// internal/store or its subpackages. Additions here are architecture
// decisions, not conveniences.
var storeImporters = map[string]bool{
	module + "/scripts/acceptance/mcp-fixture":       true, // disposable #651 provisioning/lifecycle wiring only; never linked into the product
	module + "/scripts/ci/unattendedfixture/inspect": true, // disposable deployment acceptance reads the closed control ledger; never linked into the server
	module + "/scripts/ci/chartfixture":              true, // test-only signed deployment fixture verifies source-owned embedded migration bytes
	module + "/internal/upgradegate":                 true, // closed control capability only; stricter production rule below
	module + "/internal/upgradegate/testfixture":     true, // real signed development admission fixture
	module + "/internal/store/upgrade":               true, // closed candidate-health reader; no runtime repository handle
	module + "/internal/service":                     true,
	module + "/internal/app":                         true, // construction wiring only
	module + "/internal/authz":                       true, // the resolution surface (store/authn) only — see authnImporters
	module + "/internal/store":                       true,
	module + "/internal/store/authn":                 true,
	module + "/internal/store/tx":                    true,
	module + "/internal/store/migrate":               true,
	module + "/internal/store/keyring":               true, // crypto.KeyStore implementation
	module + "/internal/store/auditrow":              true, // shared audit Row→params mapping
	module + "/internal/store/sqlitegen":             true,
	module + "/internal/store/pggen":                 true,
	module + "/internal/conformance":                 true, // cross-engine test harness
	module + "/internal/isolation":                   true, // probe harness (#44)
}

// authnImporters is the stricter allowlist for the authorization package's
// resolution surface (tenant-isolation ADR § bootstrap carve-out): the reads
// authorize() needs in order to mint a proof. Only the authorization package
// consumes it and only the transaction package constructs it (per
// transaction attempt); the isolation probe harness instruments it in tests.
var authnImporters = map[string]bool{
	module + "/internal/store/upgrade": true, // canonical epoch invalidation inside the exclusively owned operator-rotation transaction
	module + "/internal/authz":         true,
	module + "/internal/store/authn":   true,
	module + "/internal/store/tx":      true,
	module + "/internal/isolation":     true, // query-count instrumentation (tests only)
}

// protocolImportConfinements checks the actual third-party libraries, not the
// Hikyo wrappers that consume them. The human-auth ADR owns OIDC, OAuth2, and
// WebAuthn confinement; the machine-identities ADR owns oidcfed's direct OIDC
// verifier; the saml-sp ADR owns SAML/XML-DSIG; and the import-paths ADR owns
// SOPS; the SSH-certificates handoff (#155) owns OpenSSH. Exceptions are exact
// package paths: oidcfed verifies workload OIDC tokens directly, samltest is
// the signed IdP fixture harness, and isolation checks issued certificates
// with the library's own verifier. Generated
// files receive no exception; go list includes their production imports, and
// allImports adds both internal and external test imports to the same check.
var protocolImportConfinements = []ImportConfinement{
	{
		Name:               "OIDC",
		DependencyPrefixes: []string{"github.com/coreos/go-oidc/v3"},
		AllowedImporters: []string{
			module + "/internal/oidcrp",
			module + "/internal/oidcfed", // workload-identity verifier (#45)
		},
	},
	{
		Name:               "OAuth2",
		DependencyPrefixes: []string{"golang.org/x/oauth2"},
		AllowedImporters:   []string{module + "/internal/oidcrp", module + "/internal/oauth2rp"},
	},
	{
		Name:               "WebAuthn",
		DependencyPrefixes: []string{"github.com/go-webauthn/webauthn"},
		AllowedImporters:   []string{module + "/internal/webauthnrp"},
	},
	{
		Name: "SAML/XML-DSIG",
		DependencyPrefixes: []string{
			"github.com/russellhaering/gosaml2",
			"github.com/russellhaering/goxmldsig",
			"github.com/mattermost/xml-roundtrip-validator",
		},
		AllowedImporters: []string{
			module + "/internal/samlsp",
			module + "/internal/samltest", // signed-IdP fixture harness (tests only)
		},
	},
	{
		Name:               "SOPS",
		DependencyPrefixes: []string{"github.com/getsops/sops/v3"},
		AllowedImporters:   []string{module + "/internal/importer"},
	},
	{
		Name:               "OpenSSH",
		DependencyPrefixes: []string{sshLibrary},
		AllowedImporters: []string{
			module + "/internal/sshca",
			module + "/internal/isolation", // independent certificate oracle (tests only)
		},
	},
}

// sshLibrary is the OpenSSH wire-format and signing library (#155). It is not
// an envelope primitive: it signs with the unrestricted stdlib asymmetric
// packages. It is confined to internal/sshca by the OpenSSH protocol
// confinement above instead of the crypto chokepoint below.
const sshLibrary = "golang.org/x/crypto/ssh"

// leafSafe is the one internal package the config and crypto leaf rules allow:
// internal/jsonwire holds only encoding/json/v2 options and imports nothing
// from this module (its own rule below), so it adds no upward or persistence
// edge.
const leafSafe = module + "/internal/jsonwire"

// Forbidden direct edges match a package and its slash-separated children.
var forbidden = []struct{ importer, imports, why string }{
	{module + "/internal/server", module + "/internal/store", "handlers cannot reach the datastore directly"},
	{module + "/internal/server", module + "/internal/authz", "handlers extract artifacts only; authorization happens in the service transaction"},
	{module + "/internal/authz", module + "/internal/service", "the chokepoint never imports upward"},
	{module + "/internal/authz", module + "/internal/server", "the chokepoint never imports the HTTP layer"},
	{module + "/internal/service", module + "/internal/store/pggen", "generated queries take chain values as plain arguments: go through the store's proof-bound binding layer"},
	{module + "/internal/service", module + "/internal/store/sqlitegen", "generated queries take chain values as plain arguments: go through the store's proof-bound binding layer"},
	{module + "/internal/store", module + "/internal/service", "dependency direction is service→store"},
	{module + "/internal/store", module + "/internal/server", "store never imports the HTTP layer"},
	{module + "/cmd/", module + "/internal/store", "main wires through internal/app, not store"},
	{module + "/internal/config", module + "/internal/", "config is a leaf package"},
	{module + "/internal/crypto", module + "/internal/", "crypto is a leaf package: persistence arrives through its KeyStore interface"},
	{leafSafe, module, "jsonwire is imported by leaf packages, so it imports nothing from this module"},
}

// Crypto chokepoint (encryption-model ADR CI invariant 12, placed by the
// system-architecture ADR § Encryption boundary): no import of a
// cryptographic primitive package outside the envelope package, and age
// nowhere outside the backup and encrypted-webhook crypto packages. crypto/sha256
// and crypto/subtle stay unrestricted — hashing verifiers is not envelope
// encryption. The golang.org/x/crypto/ssh subtree is skipped here and confined
// to internal/sshca by the OpenSSH protocol confinement instead.
var cryptoPrimitiveImporters = map[string]bool{
	module + "/internal/crypto": true,
	// internal/crypto/backup imports no primitive of its own: the age
	// container is the whole of its cryptography (#76), so it stays off this
	// list and appears only on the age allowlist below.
	// The encrypted-webhook version 3 pre-shared key layer (#1128, DEC-25):
	// HKDF-SHA256, XChaCha20-Poly1305 and HMAC-SHA256 over a webhook message.
	// It holds no envelope keys, and a receiver links this package without the
	// rest of internal/crypto.
	module + "/internal/crypto/webhookenvelope": true,
}

var cryptoPrimitivePrefixes = []string{
	"golang.org/x/crypto/",
	"crypto/cipher",
	"crypto/aes",
	"crypto/hkdf",
	"crypto/hmac",
}

var ageImporters = map[string]bool{
	module + "/internal/crypto/backup":          true, // backup containers (#76)
	module + "/internal/crypto/webhookenvelope": true, // encrypted webhook payloads (#163)
}

type pkg struct {
	ImportPath   string
	Dir          string
	GoFiles      []string
	TestGoFiles  []string
	XTestGoFiles []string
	Imports      []string
	TestImports  []string
	XTestImports []string
}

var (
	loadMu     sync.Mutex
	loadedPkgs = map[string][]pkg{}
)

// loadPackagesIn lists the module under one analysis context with an explicit
// environment (ambient GOFLAGS cleared, GOOS pinned when the context names
// one), cached per context for the test process.
func loadPackagesIn(t *testing.T, ctx lint.BuildContext) []pkg {
	t.Helper()
	loadMu.Lock()
	defer loadMu.Unlock()
	if pkgs, ok := loadedPkgs[ctx.Name]; ok {
		return pkgs
	}
	args := []string{"list", "-json"}
	args = append(args, ctx.BuildFlags...)
	overlay, err := ctx.WriteOverlay(t.TempDir())
	if err != nil {
		t.Fatalf("overlay for %s: %v", ctx.Name, err)
	}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	cmd := exec.Command("go", append(args, module+"/...")...)
	cmd.Env = ctx.Env()
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			t.Fatalf("go list under %s: %v\n%s", ctx.Name, err, exitErr.Stderr)
		}
		t.Fatalf("go list under %s: %v", ctx.Name, err)
	}
	var pkgs []pkg
	dec := jsontext.NewDecoder(strings.NewReader(string(out)))
	for {
		var p pkg
		if err := json.UnmarshalDecode(dec, &p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("decode go list output: %v", err)
		}
		pkgs = append(pkgs, p)
	}
	if len(pkgs) == 0 {
		t.Fatalf("go list under %s returned no packages", ctx.Name)
	}
	loadedPkgs[ctx.Name] = pkgs
	return pkgs
}

// eachContext runs fn over the module's packages under every supported
// analysis context, so an import that only exists on a tagged or platform
// source set is checked rather than left to the host's ambient build context.
func eachContext(t *testing.T, fn func(t *testing.T, pkgs []pkg)) {
	t.Helper()
	for _, ctx := range lint.Contexts {
		t.Run(ctx.Name, func(t *testing.T) {
			fn(t, loadPackagesIn(t, ctx))
		})
	}
}

// allImports covers production and test imports alike — a test file in
// internal/server reaching into store is the same boundary breach.
func allImports(p pkg) []string {
	out := make([]string, 0, len(p.Imports)+len(p.TestImports)+len(p.XTestImports))
	out = append(out, p.Imports...)
	out = append(out, p.TestImports...)
	out = append(out, p.XTestImports...)
	return out
}

type confinementViolation struct {
	Importer   string
	Dependency string
}

func matchesDependencyPrefix(importPath, dependencyPrefix string) bool {
	return importPath == dependencyPrefix || strings.HasPrefix(importPath, dependencyPrefix+"/")
}

func importerAllowed(importPath string, allowedImporters []string) bool {
	for _, allowedImporter := range allowedImporters {
		if importPath == allowedImporter {
			return true
		}
	}
	return false
}

func confinementViolations(confinement ImportConfinement, packages []pkg) []confinementViolation {
	var violations []confinementViolation
	for _, p := range packages {
		for _, imp := range allImports(p) {
			for _, dependencyPrefix := range confinement.DependencyPrefixes {
				if matchesDependencyPrefix(imp, dependencyPrefix) && !importerAllowed(p.ImportPath, confinement.AllowedImporters) {
					violations = append(violations, confinementViolation{Importer: p.ImportPath, Dependency: imp})
				}
			}
		}
	}
	return violations
}

func TestProtocolImportConfinementMatchers(t *testing.T) {
	const forbiddenImporter = module + "/internal/boundaryfixture"

	for _, confinement := range protocolImportConfinements {
		t.Run(confinement.Name, func(t *testing.T) {
			for _, dependencyPrefix := range confinement.DependencyPrefixes {
				t.Run(dependencyPrefix, func(t *testing.T) {
					allowedImporter := confinement.AllowedImporters[0]
					forbiddenSubpackageImporter := forbiddenImporter + "/subpackage"
					forbiddenSubpackage := dependencyPrefix + "/subpkg"
					packages := []pkg{
						{ImportPath: forbiddenImporter, Imports: []string{dependencyPrefix}},
						{ImportPath: forbiddenSubpackageImporter, TestImports: []string{forbiddenSubpackage}},
						{ImportPath: allowedImporter, XTestImports: []string{forbiddenSubpackage}},
						{ImportPath: forbiddenImporter, XTestImports: []string{dependencyPrefix + "-unrelated/subpkg"}},
					}

					violations := confinementViolations(confinement, packages)
					if len(violations) != 2 {
						t.Fatalf("got %d violations, want 2: %v", len(violations), violations)
					}
					if violations[0].Importer != forbiddenImporter || violations[0].Dependency != dependencyPrefix {
						t.Fatalf("got violation %+v, want importer %s and dependency %s", violations[0], forbiddenImporter, dependencyPrefix)
					}
					if violations[1].Importer != forbiddenSubpackageImporter || violations[1].Dependency != forbiddenSubpackage {
						t.Fatalf("got violation %+v, want importer %s and dependency %s", violations[1], forbiddenSubpackageImporter, forbiddenSubpackage)
					}
				})
			}
		})
	}
}

func TestStoreImportAllowlist(t *testing.T) {
	eachContext(t, func(t *testing.T, pkgs []pkg) {
		for _, p := range pkgs {
			for _, imp := range allImports(p) {
				if matchesDependencyPrefix(imp, module+"/internal/store") {
					if !storeImporters[p.ImportPath] {
						t.Errorf("%s imports %s: not on the store-importer allowlist", p.ImportPath, imp)
					}
				}
			}
		}
	})
}

// The gate must precede runtime construction. Its only production datastore
// dependency is the leaf control package; root store is a schema fixture in tests.
func TestUpgradeGateCannotOpenRuntimeStore(t *testing.T) {
	eachContext(t, func(t *testing.T, pkgs []pkg) {
		for _, p := range pkgs {
			if p.ImportPath != module+"/internal/upgradegate" && p.ImportPath != module+"/internal/upgradegate/testfixture" {
				continue
			}
			for _, imp := range p.Imports {
				if matchesDependencyPrefix(imp, module+"/internal/store") && imp != module+"/internal/store/upgrade" {
					t.Errorf("%s imports %s: upgrade admission must not depend on runtime store or legacy migration entry points", p.ImportPath, imp)
				}
			}
		}
	})
}

func TestCryptoChokepoint(t *testing.T) {
	eachContext(t, func(t *testing.T, pkgs []pkg) {
		for _, p := range pkgs {
			for _, imp := range allImports(p) {
				if matchesDependencyPrefix(imp, sshLibrary) {
					continue // OpenSSH protocol confinement owns this subtree
				}
				for _, prefix := range cryptoPrimitivePrefixes {
					if strings.HasPrefix(imp, prefix) && !cryptoPrimitiveImporters[p.ImportPath] {
						t.Errorf("%s imports %s: cryptographic primitives are confined to internal/crypto", p.ImportPath, imp)
					}
				}
				if matchesDependencyPrefix(imp, "filippo.io/age") && !ageImporters[p.ImportPath] {
					t.Errorf("%s imports %s: age is confined to internal/crypto/backup and internal/crypto/webhookenvelope", p.ImportPath, imp)
				}
			}
		}
	})
}

// TestProtocolLibraryImportConfinement executes every declarative protocol
// dependency rule through the same go-list import graph walker.
func TestProtocolLibraryImportConfinement(t *testing.T) {
	eachContext(t, func(t *testing.T, pkgs []pkg) {
		packages := pkgs
		for _, confinement := range protocolImportConfinements {
			t.Run(confinement.Name, func(t *testing.T) {
				for _, violation := range confinementViolations(confinement, packages) {
					t.Errorf("%s imports %s: %s dependencies are confined to %s", violation.Importer, violation.Dependency, confinement.Name, strings.Join(confinement.AllowedImporters, ", "))
				}
			})
		}
	})
}

// scanningHashPrimitivePrefixes are the hash/HMAC primitives the runtime
// secret-scanning code must never import (secret-scanning ADR §4, SS4): the
// value fingerprint is a keyed digest computed inside internal/crypto under the
// dedicated tier-3 scanning key, and the scanning package "never touches a hash
// or HMAC primitive itself". crypto/hmac and golang.org/x/crypto are already
// banned everywhere but internal/crypto by the crypto chokepoint above; what
// SS4 adds is the SHA family (crypto/sha256 is deliberately unrestricted
// globally — see the chokepoint comment), so this is a separate path-scoped ban.
var scanningHashPrimitivePrefixes = []string{
	"crypto/sha256",
	"crypto/sha512",
	"crypto/sha1",
	"crypto/hmac",
	"golang.org/x/crypto/",
}

// TestScanningNoHashPrimitives enforces SS4 on the RUNTIME scanning code. Two
// deliberate scopes:
//   - PRODUCTION imports only (p.Imports): a test that verifies a vendored-file
//     hash or independently recomputes crypto's fingerprint for a known-answer
//     assertion is not runtime scanning code computing its own digest, and the
//     global hmac/x-crypto ban already covers tests.
//   - the build-time rule generator (internal/scanning/gen) is excluded: the
//     seam computes the per-rule semantic digest with SHA-256 AT GENERATION TIME
//     and emits it as string constants precisely so the runtime package imports
//     no hash primitive. Banning the generator would forbid the very mechanism
//     that keeps the runtime clean.
//
// The check applies only when internal/scanning exists (a parallel stream
// authors it and it may be absent at first) and does not fail on its absence.
func TestScanningNoHashPrimitives(t *testing.T) {
	eachContext(t, func(t *testing.T, pkgs []pkg) {
		scanning := module + "/internal/scanning"
		generator := scanning + "/gen"
		saw := false
		for _, p := range pkgs {
			if p.ImportPath != scanning && !strings.HasPrefix(p.ImportPath, scanning+"/") {
				continue
			}
			if p.ImportPath == generator || strings.HasPrefix(p.ImportPath, generator+"/") {
				continue
			}
			saw = true
			for _, imp := range p.Imports {
				for _, prefix := range scanningHashPrimitivePrefixes {
					if imp == strings.TrimSuffix(prefix, "/") || strings.HasPrefix(imp, prefix) {
						t.Errorf("%s imports %s: runtime scanning code must not touch a hash/HMAC primitive — the fingerprint is computed inside internal/crypto and rule digests are generation-time constants (SS4)", p.ImportPath, imp)
					}
				}
			}
		}
		if !saw {
			t.Log("internal/scanning not present yet; the hash-primitive ban applies once it exists")
		}
	})
}

// TestMCPTelemetryBoundary keeps the secret-bearing MCP adapter away from log,
// trace, and metric sinks. The seeded-canary E2E test covers wire, audit, log,
// and metric outputs; this import boundary proves there is no hidden tracing
// path beside those observed surfaces.
func TestMCPTelemetryBoundary(t *testing.T) {
	eachContext(t, func(t *testing.T, pkgs []pkg) {
		const mcpPackage = module + "/internal/mcpserver"
		for _, p := range pkgs {
			if p.ImportPath != mcpPackage {
				continue
			}
			for _, imp := range allImports(p) {
				for _, forbiddenPrefix := range []string{"log/slog", "go.opentelemetry.io/", "github.com/prometheus/"} {
					if imp == strings.TrimSuffix(forbiddenPrefix, "/") || strings.HasPrefix(imp, forbiddenPrefix) {
						t.Errorf("%s imports telemetry sink %s: MCP secret boundary must stay sink-free", p.ImportPath, imp)
					}
				}
			}
			return
		}
		t.Fatal("internal/mcpserver package missing")
	})
}

func packageWithin(path, prefix string) bool {
	root := strings.TrimRight(prefix, "/")
	return path == root || strings.HasPrefix(path, root+"/")
}

func TestForbiddenEdges(t *testing.T) {
	eachContext(t, func(t *testing.T, pkgs []pkg) {
		for _, p := range pkgs {
			for _, rule := range forbidden {
				if !packageWithin(p.ImportPath, rule.importer) {
					continue
				}
				for _, imp := range allImports(p) {
					// An external test package (`package foo_test`) importing the
					// package under test is not a dependency edge — it is the
					// same package seen from outside, and counting it would make
					// every leaf package unable to have a black-box test.
					if imp == p.ImportPath {
						continue
					}
					if imp == leafSafe && (rule.importer == module+"/internal/config" || rule.importer == module+"/internal/crypto") {
						continue
					}
					if packageWithin(imp, rule.imports) {
						t.Errorf("%s imports %s: %s", p.ImportPath, imp, rule.why)
					}
				}
			}
		}
	})
}

// TestAuthnImportAllowlist enforces the resolution surface's boundary in
// both directions: only the packages on authnImporters may import it, and it
// itself builds on generated queries and leaf domain vocabularies only — never
// the repository layer (which would create a cycle through authz) and never
// anything upward.
func TestAuthnImportAllowlist(t *testing.T) {
	eachContext(t, func(t *testing.T, pkgs []pkg) {
		authn := module + "/internal/store/authn"
		allowedImports := map[string]bool{
			module + "/internal/domain": true,
			// Shared encoding/json/v2 options; see leafSafe.
			leafSafe: true,
			// Closed federation-key-source vocabulary shared with oidcfed. This leaf
			// performs no fetch, service, authorization, or persistence work.
			module + "/internal/jwkssource":      true,
			module + "/internal/store/sqlitegen": true,
			module + "/internal/store/pggen":     true,
			// The audit vocabulary (leaf) and the shared Row→params mapping, for
			// the denial writer — one of the surface's pinned write paths (audit-model
			// ADR amendment part 4).
			module + "/internal/audit":          true,
			module + "/internal/store/auditrow": true,
			// Runs the denial writer's one-row :batchexec insert; standard library only.
			module + "/internal/store/pgbatch": true,
			// Names the org whose rows a statement may see under row-level security;
			// standard library only.
			module + "/internal/store/rowsec": true,
		}
		for _, p := range pkgs {
			for _, imp := range allImports(p) {
				if imp == authn && !authnImporters[p.ImportPath] {
					t.Errorf("%s imports %s: not on the authn-importer allowlist", p.ImportPath, imp)
				}
				if p.ImportPath == authn && strings.HasPrefix(imp, module+"/") && !allowedImports[imp] {
					t.Errorf("%s imports %s: the resolution surface builds on generated queries and leaf domain vocabularies only", p.ImportPath, imp)
				}
			}
		}
	})
}

// The contexts select the source sets they exist for: the ui context lists
// the embedded web asset file, the windows context lists a windows-only file,
// and the default context lists neither.
func TestContextsListTaggedAndPlatformFiles(t *testing.T) {
	files := func(t *testing.T, name, importPath string) []string {
		t.Helper()
		for _, ctx := range lint.Contexts {
			if ctx.Name != name {
				continue
			}
			for _, p := range loadPackagesIn(t, ctx) {
				if p.ImportPath == importPath {
					return p.GoFiles
				}
			}
			t.Fatalf("%s not listed under %s", importPath, name)
		}
		t.Fatalf("no context named %s", name)
		return nil
	}
	webui, durability := module+"/internal/webui", module+"/internal/filedurability"
	if got := files(t, "default", webui); slices.Contains(got, "embedded.go") || !slices.Contains(got, "absent.go") {
		t.Fatalf("default context webui files = %v", got)
	}
	if got := files(t, "ui", webui); !slices.Contains(got, "embedded.go") || slices.Contains(got, "absent.go") {
		t.Fatalf("ui context webui files = %v, want embedded.go listed", got)
	}
	if got := files(t, "default", durability); slices.Contains(got, "directory_windows.go") {
		t.Fatalf("default context filedurability files = %v", got)
	}
	if got := files(t, "windows", durability); !slices.Contains(got, "directory_windows.go") || slices.Contains(got, "directory_unix.go") {
		t.Fatalf("windows context filedurability files = %v, want the windows leg listed", got)
	}
}

// The transit mock external custody provider (transit ADR D3) exists only to
// prove software and external custody share semantics. A production package
// importing it would let a binary serve "external" keys from process memory,
// which is software custody under another name.
func TestTransitMockCustodyIsTestOnly(t *testing.T) {
	const mock = module + "/internal/transit/transittest"
	eachContext(t, func(t *testing.T, pkgs []pkg) {
		for _, p := range pkgs {
			for _, imp := range p.Imports {
				if imp == mock {
					t.Errorf("%s imports %s outside a test file: the mock custody provider is test-only", p.ImportPath, imp)
				}
			}
		}
	})
}

// internal/testutil holds helpers for tests. A package importing it from a
// non-test file would link test scaffolding into a product binary.
func TestTestutilIsTestOnly(t *testing.T) {
	const testutil = module + "/internal/testutil"
	eachContext(t, func(t *testing.T, pkgs []pkg) {
		for _, p := range pkgs {
			for _, imp := range p.Imports {
				if matchesDependencyPrefix(imp, testutil) {
					t.Errorf("%s imports %s outside a test file: internal/testutil is test-only", p.ImportPath, imp)
				}
			}
		}
	})
}

// reflectx wraps reflect for tests so that no package handling authz.Proof
// imports reflect. Without unsafe, reflect can still write unexported fields
// through reflect.NewAt(t, v.Addr().UnsafePointer()), so reflectx may use
// neither unsafe nor those entry points. The check is syntactic: it rejects
// reflect.NewAt, reflect.SliceHeader/StringHeader and the UnsafePointer,
// UnsafeAddr and Pointer() accessors, so a legitimate use must be spelled
// differently or the rule widened deliberately.
func TestReflectxCannotForgeUnexportedFields(t *testing.T) {
	const reflectx = module + "/internal/testutil/reflectx"
	eachContext(t, func(t *testing.T, pkgs []pkg) {
		found := false
		for _, p := range pkgs {
			if p.ImportPath != reflectx {
				continue
			}
			found = true
			if slices.Contains(allImports(p), "unsafe") {
				t.Errorf("%s imports unsafe", p.ImportPath)
			}
			var files []string
			files = append(files, p.GoFiles...)
			files = append(files, p.TestGoFiles...)
			files = append(files, p.XTestGoFiles...)
			for _, f := range files {
				src, err := os.ReadFile(filepath.Join(p.Dir, f))
				if err != nil {
					t.Fatalf("read %s: %v", f, err)
				}
				for _, use := range forgingReflectUses(t, f, string(src)) {
					t.Errorf("%s: %s", f, use)
				}
			}
		}
		if !found {
			t.Fatalf("%s was not listed: the rule would be vacuous", reflectx)
		}
	})
}

func TestForgingReflectUsesFires(t *testing.T) {
	src := `package x
import "reflect"
func f(v reflect.Value) {
	reflect.NewAt(v.Type(), v.Addr().UnsafePointer()).Elem().Set(v)
	_ = v.UnsafeAddr()
	_ = v.Pointer()
	var _ reflect.SliceHeader
	_ = reflect.Pointer
}`
	got := forgingReflectUses(t, "x.go", src)
	if len(got) != 5 {
		t.Fatalf("want 5 findings (NewAt, UnsafePointer, UnsafeAddr, Pointer(), SliceHeader), got %d: %v", len(got), got)
	}
}

// forgingReflectUses lists the reflect entry points that write unexported
// state without importing unsafe.
func forgingReflectUses(t *testing.T, name, src string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && id.Name == "reflect" {
				switch n.Sel.Name {
				case "NewAt", "SliceHeader", "StringHeader":
					out = append(out, "reflect."+n.Sel.Name)
				}
			}
			if n.Sel.Name == "UnsafePointer" || n.Sel.Name == "UnsafeAddr" {
				out = append(out, n.Sel.Name)
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Pointer" {
				out = append(out, "Pointer()")
			}
		}
		return true
	})
	return out
}
