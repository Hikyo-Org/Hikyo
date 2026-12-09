package isolation

// The tenant-isolation ADR's 13 CI invariants. Static invariants live here
// as TestInvariantNN; the db-backed ones (2's probes themselves, 3, 4, 5,
// 8's provenance, 10) run inside the per-engine suites in probes_test.go /
// querycount_test.go — the handoff doc carries the full invariant → test
// map. All are build-failing.

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/cli"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/lint"
	"github.com/Hikyo-Org/hikyo/internal/multicall"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/testutil/reflectx"
)

var facts = authz.RegistryFacts{}

// TestInvariant01ClassificationTotality: every HTTP route, CLI verb and
// system entry point carries exactly one probe class; unclassified fails.
// System-class operations assert network unreachability: no system entry has
// an HTTP route.
func TestInvariant01ClassificationTotality(t *testing.T) {
	wire := facts.Wire()
	seen := map[string]bool{}

	// HTTP routes, from both actual routers. The public and operational
	// listeners are separate trust surfaces, but classification totality owns
	// their union.
	routers := []http.Handler{
		server.NewPublic(&server.API{}, nil, server.PublicOptions{}),
		server.NewOperational(nil, nil, nil),
	}
	for _, handler := range routers {
		router, ok := handler.(chi.Routes)
		if !ok {
			t.Fatal("server router no longer implements chi.Routes; the route walk must be updated")
		}
		err := chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			key := "http:" + method + " " + strings.TrimSuffix(route, "/")
			if route == "/" {
				key = "http:" + method + " /"
			}
			seen[key] = true
			if _, classified := wire[key]; !classified {
				t.Errorf("route %q has no probe classification", key)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// CLI verbs: server and migrate are system entry points, version (#46)
	// is a local unauthenticated print.
	// `backup` and `restore` join the local-host-authority group (#76): same
	// binary, server host only, no network route — which is exactly what the
	// system-class probe contract asserts by finding none below.
	var verbs []string
	for _, mode := range multicall.Modes() {
		verbs = append(verbs, mode.Name)
	}
	verbs = append(verbs, cli.Verbs...)
	for _, verb := range verbs {
		key := "cli:" + verb
		seen[key] = true
		if _, classified := wire[key]; !classified {
			t.Errorf("CLI verb %q has no probe classification", key)
		}
	}

	for _, kind := range adapter.JobKinds() {
		key := "job:" + string(kind)
		seen[key] = true
		if _, classified := wire[key]; !classified {
			t.Errorf("outbox job %q has no probe classification", key)
		}
	}

	// No stale wire entries: everything classified must exist.
	for key, class := range wire {
		if strings.HasPrefix(key, "http:") || strings.HasPrefix(key, "cli:") || strings.HasPrefix(key, "job:") {
			if !seen[key] {
				t.Errorf("wire registry entry %q matches no live route or verb", key)
			}
		}
		// Network unreachability for system operations: nothing classified
		// system may be an HTTP route.
		if class == authz.ClassSystem && strings.HasPrefix(key, "http:") {
			t.Errorf("%q: a system operation reachable over the network is the probe failure", key)
		}
	}

	// A stub verb must not have operations registered — the class flips
	// before the implementation can ride in.
	ops := facts.Operations()
	for key, class := range wire {
		if class != authz.ClassStub {
			continue
		}
		verb := strings.TrimPrefix(key, "cli:")
		for op := range ops {
			if strings.HasPrefix(string(op), verb+".") {
				t.Errorf("stub verb %q already has operation %q registered — reclassify the verb", verb, op)
			}
		}
	}
}

// TestInvariant02ProbeFixtureAxes: the harness's own self-check. The fixture
// set must include cross-org human probes AND cross-project machine probes;
// removing either axis fails here before any probe runs.
func TestInvariant02ProbeFixtureAxes(t *testing.T) {
	axes := map[string]int{}
	for _, p := range tenantProbes {
		axes[p.axis]++
	}
	if axes[axisCrossOrgHuman] == 0 {
		t.Error("no cross-org human probes in the fixture set")
	}
	if axes[axisCrossProjectMachine] == 0 {
		t.Error("no cross-project machine probes in the fixture set — org-level probes alone never exercise the workload-credential boundary")
	}
	mutations := 0
	for _, p := range tenantProbes {
		if p.mutation {
			mutations++
		}
	}
	if mutations == 0 {
		t.Error("no mutation probes: the no-side-effect contract (invariant 4) would be vacuous")
	}
}

// TestInvariant06OperationRegistryCompleteness: every store method is
// registered to operation(s), every operation to a non-empty formula, and
// the registry names no store method that does not exist.
func TestInvariant06OperationRegistryCompleteness(t *testing.T) {
	expected := reflectx.AggregateMethods[store.Repos]()
	maps.Copy(expected, reflectx.AggregateMethods[store.ReadRepos]())

	registered := facts.StoreOps()
	// A store method is reachable either through an ordinary operation
	// (grant-evaluated) or through a system mint site's closed set — the
	// no-principal paths the ADR enumerates, e.g. boot's keyring checks.
	// Both are registrations; an unregistered method is unreachable and
	// unauthorized by construction.
	systemRegistered := map[authz.StoreOp][]authz.SystemSite{}
	for site, ops := range facts.SystemSites() {
		for _, op := range ops {
			systemRegistered[op] = append(systemRegistered[op], site)
		}
	}
	// Scheduler audit writes and its health read are intentionally dual-use:
	// authenticated operations reach the same store doors through ordinary
	// proofs, while the no-principal sweep reaches only this exact reviewed set.
	sharedSchedulerOps := map[authz.StoreOp]bool{
		authz.StoreAuditTenantInsert:    true,
		authz.StoreAuditInstanceInsert:  true,
		authz.StoreRetentionLastSuccess: true,
		authz.StoreOpsDiagnosticsRead:   true,
		// The storage high-water instance sums are dual-use like the health read:
		// the audited operator read reaches them via retention.health-read, the
		// unauthenticated /metrics scrape via the scheduler mint site (#185).
		authz.StoreValuesInstancePayloadByProject:    true,
		authz.StoreSnapshotsInstancePayloadByProject: true,
		// The DR health row (#145) is dual-use the same way: the audited
		// operator read reaches it via retention.health-read, the scheduler
		// jobs and the /metrics scrape via the mint site.
		authz.StoreBackupStateGet: true,
		// The deployment-adapter health counts are dual-use the same way (#157):
		// the audited operator read reaches them via retention.health-read, the
		// unauthenticated /metrics scrape via the scheduler mint site.
		authz.StoreAdaptersHealthCounts: true,
		// Transit (#156, tenant-isolation amendment 2026-09-26): scheduled
		// rotation appends a version through the same guarded compare-and-swap
		// an operator rotation uses, behind the same DEK writer fence.
		authz.StoreTransitVersionsAppend:      true,
		authz.StoreKeysAssertActiveDEKVersion: true,
		// Personal values (#1235): the retention sweep leaves the owner a
		// retention notice through the same names-only door an operator
		// deletion or a cascade uses.
		authz.StorePersonalValueNoticesRecord: true,
	}
	seenShared := map[authz.StoreOp]bool{}
	for method := range expected {
		op := authz.StoreOp(method)
		_, viaOperation := registered[op]
		_, viaSite := systemRegistered[op]
		if !viaOperation && !viaSite {
			t.Errorf("store method %q has no registered operation and no system mint site — it is unreachable and unauthorized by construction, register or remove it", method)
		}
		if viaOperation && viaSite {
			for _, site := range systemRegistered[op] {
				allowed := (site == authz.SiteScheduler && sharedSchedulerOps[op]) ||
					((site == authz.SiteEscrow || site == authz.SiteBoot) && op == authz.StoreAuditInstanceInsert) ||
					((site == authz.SiteSelfConfigRuntime || site == authz.SiteSelfConfigRecovery) && selfConfigSharedDoors[op]) ||
					(site == authz.SiteSelfConfigSeed && op == authz.StoreSelfConfigSeedInputs)
				if !allowed {
					t.Errorf("store method %q is registered both to an operation and to system site %q without a reviewed shared-door pin", method, site)
				} else {
					seenShared[op] = true
				}
			}
		}
	}
	for op := range sharedSchedulerOps {
		if !seenShared[op] {
			t.Errorf("reviewed scheduler shared-door pin %q is stale", op)
		}
	}
	for op := range registered {
		if !expected[string(op)] {
			t.Errorf("registry names store operation %q but no such store method exists", op)
		}
	}
	for op, site := range systemRegistered {
		if !expected[string(op)] {
			t.Errorf("system site %q names store operation %q but no such store method exists", site, op)
		}
	}
	tenantLevels := facts.TenantOperations()
	for op, formula := range facts.Formulas() {
		if len(formula) == 0 {
			t.Errorf("operation %q has an empty formula — deny-by-default means no formula, no operation", op)
		}
		for _, atom := range formula {
			if atom.Cap == "" {
				t.Errorf("operation %q has an atom with no capability", op)
			}
			// An atom cannot sit deeper than the chain the operation
			// addresses — truncate() would have nothing to cut to.
			if level, tenant := tenantLevels[op]; tenant && atom.At > level {
				t.Errorf("operation %q (depth %d) has an atom at deeper level %d", op, level, atom.At)
			}
		}
	}
}

// Invariants 07 (proof signatures), 08 (predicate confinement), 09a (driver
// handle confinement), 09 (forgery guard) and 09b (detached transaction
// results) are the proofsig, sqlpredicate, handles, forgeguard and txresult
// analyzers. They run in the vet driver over the whole module under every
// build context (internal/lint TestVetDriverRepo), which fails on any finding
// and on an analyzer whose target package was not analyzed. The binding-
// provenance half of 08 (every chain parameter maps from proof fields and
// nothing else) is asserted empirically by the positive controls in the
// engine suites: rows written through the store carry exactly the proof's
// resolved chain.

// TestInvariant11SystemProofEnumeration: the mint-site set is exactly
// {boot, migration, recovery-mode reconciliation, break-glass, scheduler}.
// Boot and scheduler carry exactly their reviewed store surfaces; growth of
// either fails this test. Boundary rejection of a SystemProof outside its
// site's set is asserted in internal/authz's unit tests.
func TestInvariant11SystemProofEnumeration(t *testing.T) {
	sites := facts.SystemSites()
	want := map[authz.SystemSite]bool{
		authz.SiteSelfConfigRuntime:  true,
		authz.SiteSelfConfigSeed:     true,
		authz.SiteSelfConfigRecovery: true,
		authz.SiteEscrow:             true,
		authz.SiteBoot:               true,
		authz.SiteMigration:          true,
		authz.SiteRecoveryReconcile:  true,
		authz.SiteBreakGlass:         true,
		authz.SiteScheduler:          true,
	}
	if len(sites) != len(want) {
		t.Errorf("system mint sites = %d entries, want exactly %d — amending the set reopens the tenant-isolation ADR", len(sites), len(want))
	}
	// Boot's set is the keyring surface the ADR names verbatim ("boot to its
	// pragma/keyring checks") plus the one compat audit door (DEC-05); the other three sites stay empty until
	// recovery mode and break-glass land (#54/#55). Both directions are
	// pinned, so widening any set fails the build.
	wantBoot := map[authz.StoreOp]bool{
		authz.StoreKeysActiveMasterWrappers:       true,
		authz.StoreKeysActiveTier3:                true,
		authz.StoreKeysTier3Versions:              true,
		authz.StoreKeysAllOpenableTier3:           true,
		authz.StoreKeysAcquireHierarchyGeneration: true,
		authz.StoreKeysInsertMaster:               true,
		authz.StoreKeysInsertTier3:                true,
		authz.StoreKeysInsertScopeGeneration:      true,
		authz.StoreAuditInstanceInsert:            true, // config_rollout.authority_compat only
	}
	wantScheduler := map[authz.StoreOp]bool{
		authz.StoreOpsDiagnosticsRead:      true,
		authz.StoreRetentionEligible:       true,
		authz.StoreRetentionMarkCollected:  true,
		authz.StoreRetentionDeleteEntries:  true,
		authz.StoreRetentionLastSuccess:    true,
		authz.StoreRetentionSetLastSuccess: true,
		authz.StoreAuditTenantInsert:       true,
		authz.StoreAuditInstanceInsert:     true,
		// The ops spec's hourly/startup GC mandate explicitly includes expired
		// definitions plans. This deliberate system-proof widening is therefore
		// pinned here for ADR review rather than hidden behind a side effect.
		authz.StoreDefinitionsPlanPrune: true,
		// The /metrics storage high-water gauge reads the instance's per-project
		// byte sums under scheduler authority (#185): a reviewed widening, pinned.
		authz.StoreValuesInstancePayloadByProject:    true,
		authz.StoreSnapshotsInstancePayloadByProject: true,
		// The hourly change-approval expiry sweep (#151): the installation-wide
		// read of due requests and the fail-closed per-request mark. A reviewed
		// widening, pinned here rather than hidden behind a side effect.
		authz.StoreApprovalRequestSelectExpiry: true,
		authz.StoreApprovalRequestMarkExpired:  true,
		authz.StoreApprovalRequestCounts:       true,
		// Temporary access (#152): the hourly sweep and the /metrics counts.
		authz.StoreAccessRequestSelectDue:   true,
		authz.StoreAccessRequestMarkExpired: true,
		authz.StoreAccessRequestCounts:      true,
		// The delivery-target 30-day purge (#788): the installation-wide read
		// of expired rows and the guarded per-row delete. A reviewed widening.
		authz.StoreDeliveryTargetsSelectExpired: true,
		authz.StoreDeliveryTargetsPurge:         true,
		// Disaster-recovery program (#145): the export and prune jobs write
		// the DR health row, /metrics reads it through the scheduler door,
		// and the host-local restore drill rides the same authority for its
		// verdict write and its one ciphertext sample rather than minting a
		// new system site. A reviewed widening, pinned.
		authz.StoreBackupStateGet:              true,
		authz.StoreBackupStateSetExportSuccess: true,
		authz.StoreBackupStateSetExportFailure: true,
		authz.StoreBackupStateSetPruneResult:   true,
		authz.StoreBackupStateSetDrill:         true,
		authz.StoreValuesSampleSecretEntry:     true,
		// The /metrics deployment-adapter gauges and `hikyo doctor` read the
		// instance-wide adapter health counts under scheduler authority (#157):
		// a reviewed widening, pinned beside the storage high-water.
		authz.StoreAdaptersHealthCounts: true,
		// The personal-value retention sweep (#1235): the installation-wide
		// metadata page, the per-row suspend mark and the 14-day delete with
		// its owner notice. A reviewed widening, pinned for ADR review.
		authz.StorePersonalValuesRetentionList:   true,
		authz.StorePersonalValuesRetentionMark:   true,
		authz.StorePersonalValuesRetentionDelete: true,
		authz.StorePersonalValueNoticesRecord:    true,
		// Bounded audit expiry: the reviewed scheduler extension can adopt
		// host policy and prune with a transactional audit receipt. No tenant
		// or boot authority receives these operations.
		authz.StoreRetentionAuditPolicy:    true,
		authz.StoreRetentionSetAuditPolicy: true,
		authz.StoreRetentionPruneAudit:     true,
		// Transit maintenance (#156, tenant-isolation amendment 2026-09-26):
		// the installation-wide due reads, the guarded automatic-rotation
		// append behind the DEK writer fence, and the guarded purge that
		// erases material and tombstones the key. A reviewed widening.
		authz.StoreTransitSelectDeletionDue:   true,
		authz.StoreTransitSelectRotationDue:   true,
		authz.StoreTransitVersionsAppend:      true,
		authz.StoreKeysAssertActiveDEKVersion: true,
		authz.StoreTransitDestroyVersions:     true,
		authz.StoreTransitDestroy:             true,
	}
	wantEscrow := map[authz.StoreOp]bool{
		authz.StoreKeysActiveMasterWrappers: true, authz.StoreKeysAllOpenableTier3: true,
		authz.StoreKeysAcquireHierarchyGeneration: true, authz.StoreEscrowVerificationWrite: true, authz.StoreAuditInstanceInsert: true,
	}
	for site, ops := range sites {
		if !want[site] {
			t.Errorf("unregistered system mint site %q", site)
		}

		if site == authz.SiteSelfConfigRuntime || site == authz.SiteSelfConfigRecovery || site == authz.SiteSelfConfigSeed {
			expected := selfConfigRuntimeDoors
			if site == authz.SiteSelfConfigRecovery {
				expected = selfConfigRecoveryDoors
			} else if site == authz.SiteSelfConfigSeed {
				expected = selfConfigSeedDoors
			}
			if len(ops) != len(expected) {
				t.Errorf("%s site has unexpected operations: %v", site, ops)
			}
			for _, op := range ops {
				if !expected[op] {
					t.Errorf("%s site gained %q", site, op)
				}
			}
			continue
		}
		if site == authz.SiteEscrow {
			if len(ops) != len(wantEscrow) {
				t.Errorf("escrow site has unexpected operations: %v", ops)
			}
			for _, op := range ops {
				if !wantEscrow[op] {
					t.Errorf("escrow site gained %q", op)
				}
			}
			continue
		}
		if site == authz.SiteBoot {
			if len(ops) != len(wantBoot) {
				t.Errorf("boot's operation set = %v, want exactly the keyring surface plus the compat audit insert", ops)
			}
			for _, op := range ops {
				if !wantBoot[op] {
					t.Errorf("boot's set gained %q — widening a site's set reopens the tenant-isolation ADR", op)
				}
			}
			continue
		}
		if site == authz.SiteScheduler {
			if len(ops) != len(wantScheduler) {
				t.Errorf("scheduler's operation set = %v, want exactly the retention GC surface", ops)
			}
			for _, op := range ops {
				if !wantScheduler[op] {
					t.Errorf("scheduler's set gained %q — widening a site's set reopens the tenant-isolation ADR", op)
				}
			}
			continue
		}
		if len(ops) != 0 {
			t.Errorf("site %q has store operations %v — widening a site's set reopens the tenant-isolation ADR", site, ops)
		}
	}
}

// TestInvariant12CacheDiscipline: every cache holding derived tenant
// material is registered, with its single key constructor and the layer
// that supplies its proof named. The module is swept for cache-shaped
// declarations so a new cache cannot appear unregistered — the ADR's
// keying rule and access rule both have to be answered for it in writing.
//
// The DEK LRU (#43) is keyed by internal/crypto.dekScope, a length-prefixed
// injective encoding of (org_id, project_id) — the ADR's keying rule
// exactly. Its access rule sits one layer up: internal/crypto is a locked
// leaf package (boundary-tested) and cannot import the authorization
// package, so proof-gating is the calling seam's obligation, recorded in
// the registry entry and inherited by #50.
func TestInvariant12CacheDiscipline(t *testing.T) {
	registered := facts.Caches()
	if len(registered) == 0 {
		t.Fatal("cache registry is empty; the DEK LRU (#43) must be registered")
	}
	for name, c := range registered {
		if c.KeyConstructor == "" {
			t.Errorf("cache %q registers no key constructor — ad-hoc key construction is banned", name)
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
		t.Error("the DEK LRU is no longer keyed by a length-prefixed full chain — bare concatenation collides across scope boundaries")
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

// TestInvariant13AllowlistPinning: the instance-scoped and authn-resolution
// annotations are content-pinned as (engine, query, annotation, SQL hash).
// Broadening an annotated query changes its hash; moving an annotation is an
// add-plus-remove — both are reviewed fixture diffs, never invisible swaps.
func TestInvariant13AllowlistPinning(t *testing.T) {
	type pin struct {
		Engine     string `json:"engine"`
		Name       string `json:"name"`
		Annotation string `json:"annotation"`
		Hash       string `json:"hash"`
		Reason     string `json:"reason,omitempty"`
	}
	var current []pin
	for _, engine := range []string{"sqlite", "postgres"} {
		dir := filepath.Join("..", "store", "queries", engine)
		queries, err := lint.ParseQueries(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range queries {
			if q.Annotation == "" {
				continue
			}
			current = append(current, pin{Engine: engine, Name: q.Name, Annotation: q.Annotation, Hash: q.Hash(), Reason: q.Reason})
		}
	}
	sort.Slice(current, func(i, j int) bool {
		if current[i].Engine != current[j].Engine {
			return current[i].Engine < current[j].Engine
		}
		return current[i].Name < current[j].Name
	})

	fixturePath := filepath.Join("testdata", "annotated_queries.json")
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		got, _ := json.Marshal(current, jsonwire.Stable, jsontext.WithIndent("  "))
		t.Fatalf("pin fixture missing (%v); review the annotated set and commit it as %s:\n%s", err, fixturePath, got)
	}
	var pinned []pin
	if err := json.Unmarshal(raw, &pinned); err != nil {
		t.Fatalf("pin fixture unreadable: %v", err)
	}
	got, _ := json.Marshal(current, jsonwire.Stable, jsontext.WithIndent("  "))
	want, _ := json.Marshal(pinned, jsonwire.Stable, jsontext.WithIndent("  "))
	if string(got) != string(want) {
		t.Fatalf("annotated-query allowlist drifted from its pin; re-review and update %s.\ncurrent:\n%s\npinned:\n%s", fixturePath, got, want)
	}
}

// TestInvariant06aFormulaPinning is the anti-widening half of registry
// completeness. Probes prove that the CURRENT formulas deny the principals
// they should, but a formula silently widened to a capability the fixtures
// already hold (environment.update-note from edit to read, say) can slip
// past a probe suite. The pin makes every formula change a reviewed diff.
func TestInvariant06aFormulaPinning(t *testing.T) {
	current := facts.FormulaPins()
	fixturePath := filepath.Join("testdata", "operation_formulas.json")
	got, err := json.Marshal(current, jsonwire.Stable, jsontext.WithIndent("  "))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("formula pin missing (%v); review the registry and commit it as %s:\n%s", err, fixturePath, got)
	}
	var pinned []authz.FormulaPin
	if err := json.Unmarshal(raw, &pinned); err != nil {
		t.Fatalf("formula pin unreadable: %v", err)
	}
	want, err := json.Marshal(pinned, jsonwire.Stable, jsontext.WithIndent("  "))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("the operation→formula map drifted from its pin; re-review authority changes and update %s.\ncurrent:\n%s\npinned:\n%s", fixturePath, got, want)
	}
}

// Reviewed 2026-09-06 self-configuration amendment. These pins are intentionally
// independent of the production registry and fail on either widening or drift.
var selfConfigSharedDoors = map[authz.StoreOp]bool{
	authz.StoreSelfConfigRollout: true, authz.StoreSelfConfigPutRollout: true, authz.StoreSelfConfigNextRolloutSequence: true,
	authz.StoreSelfConfigBinding: true, authz.StoreSelfConfigJobs: true, authz.StoreSelfConfigJob: true, authz.StoreSelfConfigNodes: true, authz.StoreSelfConfigRetained: true, authz.StoreSelfConfigFinishJob: true,
	authz.StoreSnapshotsAtRevision: true, authz.StoreSnapshotsEntries: true, authz.StoreSnapshotsParameterContract: true, authz.StoreCatalogueList: true, authz.StoreCatalogueRevisionGet: true, authz.StoreAuditTenantInsert: true,
}
var selfConfigRuntimeDoors = map[authz.StoreOp]bool{
	authz.StoreSelfConfigPreviousRevision: true, authz.StoreSelfConfigRollout: true, authz.StoreSelfConfigPutRollout: true, authz.StoreSelfConfigNextRolloutSequence: true,
	authz.StoreSelfConfigBinding: true, authz.StoreSelfConfigJobs: true, authz.StoreSelfConfigJob: true, authz.StoreSelfConfigNodes: true, authz.StoreSelfConfigRetained: true, authz.StoreSelfConfigPutNode: true, authz.StoreSelfConfigFinishJob: true, authz.StoreSelfConfigFenceRestored: true,
	authz.StoreSnapshotsAtRevision: true, authz.StoreSnapshotsEntries: true, authz.StoreSnapshotsParameterContract: true, authz.StoreCatalogueList: true, authz.StoreCatalogueRevisionGet: true, authz.StoreAuditTenantInsert: true,
}
var selfConfigRecoveryDoors = map[authz.StoreOp]bool{
	authz.StoreSelfConfigBinding: true, authz.StoreSelfConfigJobs: true, authz.StoreSelfConfigNodes: true, authz.StoreSelfConfigRetained: true, authz.StoreSelfConfigRecoverTarget: true,
	authz.StoreSnapshotsAtRevision: true, authz.StoreSnapshotsEntries: true, authz.StoreSnapshotsParameterContract: true, authz.StoreCatalogueList: true, authz.StoreCatalogueRevisionGet: true, authz.StoreAuditTenantInsert: true,
}

var selfConfigSeedDoors = map[authz.StoreOp]bool{
	authz.StoreSelfConfigSeedInputs: true, authz.StoreSelfConfigHostSeedInputs: true, authz.StoreSelfConfigPutSeedInput: true,
}

// A declared system site does not grant callers the generic minting path. The
// seed resolver has no tenant address; runtime and recovery resolve their own.
func TestInvariant11SelfConfigGenericMintingDenied(t *testing.T) {
	for _, site := range []authz.SystemSite{authz.SiteSelfConfigSeed, authz.SiteSelfConfigRuntime, authz.SiteSelfConfigRecovery} {
		t.Run(string(site), func(t *testing.T) {
			if _, err := authz.SystemAuthority(site, authz.NewTxToken()); err == nil {
				t.Fatal("generic system authority bypassed the closed self-configuration resolver")
			}
		})
	}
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
