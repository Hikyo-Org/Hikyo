package upgradecompat_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

var commit = strings.Repeat("a", 40)

func manifest(engine releaseidentity.Engine, count int) releaseidentity.MigrationManifest {
	m := releaseidentity.MigrationManifest{Engine: engine, Entries: []releaseidentity.Migration{}}
	for i := range count {
		m.Entries = append(m.Entries, releaseidentity.Migration{Version: uint64(i + 1), SHA256: releaseidentity.Hash([]byte(fmt.Sprint(i)))})
	}
	return m
}

func add(t *testing.T, f *testfixture.Fixture, seq int, m releaseidentity.MigrationManifest, sources ...upgradecompat.SourceEdge) testfixture.SignedRelease {
	t.Helper()
	if sources == nil {
		sources = []upgradecompat.SourceEdge{}
	}
	d := upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: fmt.Sprintf("1.%d.0", seq), Sequence: uint64(seq), Commit: commit, Engines: []upgradecompat.EngineDeclaration{{Migrations: m, SchemaSHA256: catalog(m), Sources: sources}}}
	return f.AddStable(t, d.Version, int64(seq), commit, testfixture.JSON(t, d))
}

func catalog(m releaseidentity.MigrationManifest) releaseidentity.Digest {
	d, _ := m.Digest()
	return d
}

func edge(r testfixture.SignedRelease, m releaseidentity.MigrationManifest) upgradecompat.SourceEdge {
	return upgradecompat.SourceEdge{Source: releaseidentity.Source{Release: r.Identity}, Migrations: m, SchemaSHA256: catalog(m), Mode: upgradecompat.Maintenance}
}

func nodes(t *testing.T, snapshot releasetrust.Snapshot, releases ...testfixture.SignedRelease) []upgradecompat.VerifiedNode {
	t.Helper()
	result := []upgradecompat.VerifiedNode{}
	for _, raw := range releases {
		release, err := releasetrust.VerifyStable(snapshot, raw.Material)
		if err != nil {
			t.Fatal(err)
		}
		node, err := upgradecompat.Bind(release, raw.Material.Compatibility)
		if err != nil {
			t.Fatal(err)
		}
		result = append(result, node)
	}
	return result
}

func TestSignedRoutesAreDeterministicAndImmutable(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			f := testfixture.New(t)
			m := manifest(engine, 1)
			a := add(t, f, 1, m)
			b := add(t, f, 2, m, edge(a, m))
			c := add(t, f, 3, m, edge(a, m))
			d := add(t, f, 4, manifest(engine, 2), edge(b, m), edge(c, m))
			snapshot := f.Snapshot(t)
			ns := nodes(t, snapshot, a, b, c, d)
			source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: catalog(m)}
			plan, err := upgradecompat.PlanRoute(snapshot, source, d.Identity, ns, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Steps()) != 2 || plan.Steps()[0].Target != b.Identity {
				t.Fatal("fewest hops/ascending tie not applied")
			}
			slices.Reverse(ns)
			reordered, err := upgradecompat.PlanRoute(snapshot, source, d.Identity, ns, nil)
			if err != nil || reordered.Digest() != plan.Digest() {
				t.Fatal("input order changes route", err)
			}
			steps := plan.Steps()
			steps[0].SourceMigrations.Entries[0].SHA256 = releaseidentity.Hash([]byte("mutated"))
			steps[0].Artifacts[0].SHA256 = "mutated"
			if plan.Steps()[0].SourceMigrations.Entries[0].SHA256 != m.Entries[0].SHA256 || plan.Steps()[0].Artifacts[0].SHA256 == "mutated" {
				t.Fatal("mutable plan authority exposed")
			}
			restart, err := upgradecompat.PlanRoute(snapshot, source, a.Identity, ns, nil)
			if err != nil || len(restart.Steps()) != 0 {
				t.Fatal("same release restart refused", err)
			}
			if _, err := upgradecompat.PlanRoute(snapshot, source, a.Identity, ns, []releasetrust.VerifiedBridge{{}}); err == nil {
				t.Fatal("same release ignored invalid bridge")
			}
			source.Migrations.Entries[0].SHA256 = releaseidentity.Hash([]byte("changed old migration"))
			if _, err := upgradecompat.PlanRoute(snapshot, source, d.Identity, ns, nil); err == nil {
				t.Fatal("changed installed history accepted")
			}
		})
	}
}

func TestWithdrawalNeedsExactCurrentRecoveryBridge(t *testing.T) {
	f := testfixture.New(t)
	m := manifest(releaseidentity.SQLite, 1)
	a := add(t, f, 1, m)
	b := add(t, f, 2, m, edge(a, m))
	oldSnapshot := f.Snapshot(t)
	oldNodes := nodes(t, oldSnapshot, a, b)
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: catalog(m)}
	f.Metadata.Releases = f.Metadata.Releases[1:]
	f.Metadata.Sequence++
	f.Catalog.Sequence++
	snapshot := f.Snapshot(t)
	targetNodes := nodes(t, snapshot, b)
	if _, err := upgradecompat.PlanRoute(snapshot, source, b.Identity, oldNodes, nil); err == nil {
		t.Fatal("cached proof ignored withdrawal")
	}
	if _, err := upgradecompat.PlanRoute(snapshot, source, b.Identity, targetNodes, nil); err == nil {
		t.Fatal("ordinary edge revived withdrawn source")
	}
	policy := releaseidentity.Hash(f.Pinned.Root)
	raw := f.AddBridge(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second).Format(time.RFC3339), Source: a.Identity, Target: b.Identity, SourcePolicySHA256: policy, TargetPolicySHA256: policy, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: catalog(m), TargetSchemaSHA256: catalog(m), Mode: "maintenance"})
	snapshot = f.Snapshot(t)
	targetNodes = nodes(t, snapshot, b)
	bridge, err := releasetrust.VerifyBridge(snapshot, raw)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := upgradecompat.PlanRoute(snapshot, source, b.Identity, targetNodes, []releasetrust.VerifiedBridge{bridge})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.BridgeDigests()) != 1 || plan.Steps()[0].Mode != upgradecompat.Maintenance {
		t.Fatal("bridge receipt binding missing")
	}
	if _, err := upgradecompat.PlanRoute(snapshot, source, b.Identity, nil, []releasetrust.VerifiedBridge{bridge}); err == nil {
		t.Fatal("bridge authorized target without target proof")
	}
	statement := bridge.Statement()
	statement.SourceMigrations.Entries[0].SHA256 = releaseidentity.Hash([]byte("change"))
	if bridge.Statement().SourceMigrations.Entries[0].SHA256 != m.Entries[0].SHA256 {
		t.Fatal("mutable bridge")
	}
}

func TestGenesisAndGraphBounds(t *testing.T) {
	f := testfixture.New(t)
	empty := manifest(releaseidentity.SQLite, 0)
	m := manifest(releaseidentity.SQLite, 1)
	genesis := releaseidentity.Source{Genesis: releaseidentity.FreshGenesisV1}
	schema := releaseidentity.Hash([]byte("inspected empty schema"))
	a := add(t, f, 1, m, upgradecompat.SourceEdge{Source: genesis, Migrations: empty, SchemaSHA256: schema, Mode: upgradecompat.Maintenance})
	snapshot := f.Snapshot(t)
	ns := nodes(t, snapshot, a)
	source := upgradecompat.InstalledSource{Identity: genesis, Migrations: empty, SchemaSHA256: schema}
	if _, err := upgradecompat.PlanRoute(snapshot, source, a.Identity, ns, nil); err != nil {
		t.Fatal(err)
	}
	source.SchemaSHA256 = releaseidentity.Hash([]byte("other schema"))
	if _, err := upgradecompat.PlanRoute(snapshot, source, a.Identity, ns, nil); err == nil {
		t.Fatal("genesis schema substitution accepted")
	}
	if _, err := upgradecompat.PlanRoute(snapshot, source, a.Identity, make([]upgradecompat.VerifiedNode, 257), nil); err == nil {
		t.Fatal("node bound ignored")
	}
	if _, err := upgradecompat.PlanRoute(snapshot, source, a.Identity, ns, make([]releasetrust.VerifiedBridge, 1025)); err == nil {
		t.Fatal("edge bound ignored")
	}
	if _, err := upgradecompat.PlanRoute(snapshot, source, a.Identity, append(ns, ns...), nil); err == nil {
		t.Fatal("duplicate node accepted")
	}
}

func TestHopBoundAndMissingIntermediateFailClosed(t *testing.T) {
	f := testfixture.New(t)
	m := manifest(releaseidentity.Postgres, 1)
	releases := []testfixture.SignedRelease{add(t, f, 1, m)}
	for seq := 2; seq <= 34; seq++ {
		releases = append(releases, add(t, f, seq, m, edge(releases[len(releases)-1], m)))
	}
	snapshot := f.Snapshot(t)
	ns := nodes(t, snapshot, releases...)
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: releases[0].Identity}, Migrations: m, SchemaSHA256: catalog(m)}
	if p, err := upgradecompat.PlanRoute(snapshot, source, releases[32].Identity, ns, nil); err != nil || len(p.Steps()) != 32 {
		t.Fatal("32-hop supported route failed", err)
	}
	if _, err := upgradecompat.PlanRoute(snapshot, source, releases[33].Identity, ns, nil); err == nil {
		t.Fatal("33-hop route accepted")
	}
	ns = append(ns[:5], ns[6:]...)
	if _, err := upgradecompat.PlanRoute(snapshot, source, releases[32].Identity, ns, nil); err == nil {
		t.Fatal("missing intermediate accepted")
	}
}

func TestBridgeCannotBeOmittedToBypassMaintenancePrecedence(t *testing.T) {
	f := testfixture.New(t)
	m := manifest(releaseidentity.SQLite, 1)
	a := add(t, f, 1, m)
	ordinary := edge(a, m)
	ordinary.Mode = upgradecompat.Restart
	b := add(t, f, 2, m, ordinary)
	policy := releaseidentity.Hash(f.Pinned.Root)
	raw := f.AddBridge(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second).Format(time.RFC3339), Source: a.Identity, Target: b.Identity, SourcePolicySHA256: policy, TargetPolicySHA256: policy, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: catalog(m), TargetSchemaSHA256: catalog(m), Mode: "maintenance"})
	snapshot := f.Snapshot(t)
	ns := nodes(t, snapshot, a, b)
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: catalog(m)}
	if _, err := upgradecompat.PlanRoute(snapshot, source, b.Identity, ns, nil); err == nil {
		t.Fatal("omitting bridge bypassed maintenance precedence")
	}
	bridge, err := releasetrust.VerifyBridge(snapshot, raw)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := upgradecompat.PlanRoute(snapshot, source, b.Identity, ns, []releasetrust.VerifiedBridge{bridge})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Steps()) != 1 || plan.Steps()[0].Mode != upgradecompat.Maintenance || !plan.RequiresOperatorAttestation() || plan.BridgeDigests()[0] != bridge.Digest() {
		t.Fatal("ordinary edge took precedence over root bridge")
	}
	listed := snapshot.BridgeDigests()
	listed[0] = releaseidentity.Hash([]byte("mutated"))
	if snapshot.BridgeDigests()[0] != bridge.Digest() {
		t.Fatal("mutable catalog inventory")
	}
	f.Catalog.Bridges = []releaseidentity.Digest{}
	f.Catalog.Sequence++
	withdrawn := f.Snapshot(t)
	if _, err := releasetrust.VerifyBridge(withdrawn, raw); err == nil {
		t.Fatal("withdrawn bridge still authenticated")
	}
}

// A verified bridge keeps controlling its pair after it lapses or is revoked: the ordinary
// Restart edge it overrode must not become the route, or maintenance mode and the operator
// attestation could be bypassed by waiting out or revoking the bridge.
func TestLapsedOrRevokedBridgeKeepsMaintenancePrecedence(t *testing.T) {
	f := testfixture.New(t)
	m := manifest(releaseidentity.SQLite, 1)
	a := add(t, f, 1, m)
	ordinary := edge(a, m)
	ordinary.Mode = upgradecompat.Restart
	b := add(t, f, 2, m, ordinary)
	policy := releaseidentity.Hash(f.Pinned.Root)
	now := time.Now().UTC().Truncate(time.Second)
	raw := f.AddBridge(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: now.Add(24 * time.Hour).Format(time.RFC3339), Source: a.Identity, Target: b.Identity, SourcePolicySHA256: policy, TargetPolicySHA256: policy, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: catalog(m), TargetSchemaSHA256: catalog(m), Mode: "maintenance"})
	snapshot := f.Snapshot(t)
	ns := nodes(t, snapshot, a, b)
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: catalog(m)}
	bridge, err := releasetrust.VerifyBridge(snapshot, raw)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		at      time.Time
		revoked []releaseidentity.Digest
	}{"lapsed": {now.Add(48 * time.Hour), nil}, "revoked": {now, []releaseidentity.Digest{bridge.Digest()}}} {
		if plan, err := upgradecompat.PlanRouteAt(snapshot, source, b.Identity, ns, []releasetrust.VerifiedBridge{bridge}, c.at, c.revoked); err == nil {
			t.Errorf("%s bridge: the overridden ordinary edge became the route (mode %s, attestation %v)", name, plan.Steps()[0].Mode, plan.RequiresOperatorAttestation())
		}
	}
}

// Only a bridge for the installed engine can explain why that engine has no route: a retired
// PostgreSQL bridge must not send a SQLite operator to the recovery-2 rotation. Either way the
// plan is refused, and an ordinary route still plans.
func TestRetiredBridgeExplainsNoRouteOnlyForItsOwnEngine(t *testing.T) {
	for name, tc := range map[string]struct {
		bridge   releaseidentity.Engine
		ordinary bool
		refused  bool
		retired  bool
	}{
		"same engine":                  {releaseidentity.SQLite, false, true, true},
		"other engine":                 {releaseidentity.Postgres, false, true, false},
		"other engine, beside an edge": {releaseidentity.Postgres, true, false, false},
		"same engine, over an edge":    {releaseidentity.SQLite, true, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := testfixture.New(t)
			installed, other := manifest(releaseidentity.SQLite, 1), manifest(releaseidentity.Postgres, 1)
			release := func(sequence int, sources ...upgradecompat.SourceEdge) testfixture.SignedRelease {
				d := upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: fmt.Sprintf("1.%d.0", sequence), Sequence: uint64(sequence), Commit: commit, Engines: []upgradecompat.EngineDeclaration{
					{Migrations: installed, SchemaSHA256: catalog(installed), Sources: append([]upgradecompat.SourceEdge{}, sources...)},
					{Migrations: other, SchemaSHA256: catalog(other), Sources: []upgradecompat.SourceEdge{}},
				}}
				return f.AddStable(t, d.Version, int64(sequence), commit, testfixture.JSON(t, d))
			}
			a := release(1)
			var sources []upgradecompat.SourceEdge
			if tc.ordinary {
				sources = append(sources, edge(a, installed))
			}
			b := release(2, sources...)
			m, policy := manifest(tc.bridge, 1), releaseidentity.Hash(f.Pinned.Root)
			now := time.Now().UTC().Truncate(time.Second)
			raw := f.AddBridge(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: now.Add(24 * time.Hour).Format(time.RFC3339), Source: a.Identity, Target: b.Identity, SourcePolicySHA256: policy, TargetPolicySHA256: policy, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: catalog(m), TargetSchemaSHA256: catalog(m), Mode: "maintenance"})
			snapshot := f.Snapshot(t)
			sum := sha256.Sum256(f.Pinned.RecoveryPublicKey)
			undo := releasetrust.DenyBridgeSignerForTest(hex.EncodeToString(sum[:]))
			bridge, err := releasetrust.VerifyBridge(snapshot, raw)
			undo()
			if err != nil || !bridge.RetiredSigner() {
				t.Fatalf("the bridge must verify as signed by a retired key: %v", err)
			}
			source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: installed, SchemaSHA256: catalog(installed)}
			_, err = upgradecompat.PlanRouteAt(snapshot, source, b.Identity, nodes(t, snapshot, a, b), []releasetrust.VerifiedBridge{bridge}, now, nil)
			if (err != nil) != tc.refused || errors.Is(err, releasetrust.ErrRetiredBridgeSigner) != tc.retired || (err != nil && !strings.Contains(err.Error(), "no authenticated upgrade route")) {
				t.Fatalf("refused must be %v, naming the rotation %v: %v", tc.refused, tc.retired, err)
			}
		})
	}
}

// bothEngines declares one release for SQLite and PostgreSQL, with ordinary SQLite sources only.
func bothEngines(t *testing.T, f *testfixture.Fixture, sequence int, sqlite, postgres releaseidentity.MigrationManifest, sources ...upgradecompat.SourceEdge) testfixture.SignedRelease {
	t.Helper()
	d := upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: fmt.Sprintf("1.%d.0", sequence), Sequence: uint64(sequence), Commit: commit, Engines: []upgradecompat.EngineDeclaration{
		{Migrations: sqlite, SchemaSHA256: catalog(sqlite), Sources: append([]upgradecompat.SourceEdge{}, sources...)},
		{Migrations: postgres, SchemaSHA256: catalog(postgres), Sources: []upgradecompat.SourceEdge{}},
	}}
	return f.AddStable(t, d.Version, int64(sequence), commit, testfixture.JSON(t, d))
}

func maintenanceBridge(f *testfixture.Fixture, a, b testfixture.SignedRelease, m releaseidentity.MigrationManifest, notAfter time.Time) releasetrust.BridgeStatement {
	policy := releaseidentity.Hash(f.Pinned.Root)
	return releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: notAfter.UTC().Truncate(time.Second).Format(time.RFC3339), Source: a.Identity, Target: b.Identity, SourcePolicySHA256: policy, TargetPolicySHA256: policy, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: catalog(m), TargetSchemaSHA256: catalog(m), Mode: "maintenance"}
}

func verifyBridges(t *testing.T, snapshot releasetrust.Snapshot, materials ...releasetrust.BridgeMaterial) []releasetrust.VerifiedBridge {
	t.Helper()
	verified := []releasetrust.VerifiedBridge{}
	for _, material := range materials {
		bridge, err := releasetrust.VerifyBridge(snapshot, material)
		if err != nil {
			t.Fatal(err)
		}
		verified = append(verified, bridge)
	}
	return verified
}

// Two live PostgreSQL bridges on one pair are ambiguous for PostgreSQL only. A SQLite plan
// ignores them, and no bridge becomes usable for the other engine because of it.
func TestDuplicateBridgePairRefusesOnlyItsOwnEngine(t *testing.T) {
	f := testfixture.New(t)
	sqlite, postgres := manifest(releaseidentity.SQLite, 1), manifest(releaseidentity.Postgres, 1)
	a := bothEngines(t, f, 1, sqlite, postgres)
	b := bothEngines(t, f, 2, sqlite, postgres, edge(a, sqlite))
	c := bothEngines(t, f, 3, sqlite, postgres)
	now := time.Now().UTC().Truncate(time.Second)
	materials := []releasetrust.BridgeMaterial{}
	for _, days := range []int{1, 2} {
		for _, target := range []testfixture.SignedRelease{b, c} {
			materials = append(materials, f.AddBridge(t, maintenanceBridge(f, a, target, postgres, now.AddDate(0, 0, days))))
		}
	}
	snapshot := f.Snapshot(t)
	bridges := verifyBridges(t, snapshot, materials...)
	ns := nodes(t, snapshot, a, b, c)
	installed := func(m releaseidentity.MigrationManifest) upgradecompat.InstalledSource {
		return upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: catalog(m)}
	}
	plan, err := upgradecompat.PlanRouteAt(snapshot, installed(sqlite), b.Identity, ns, bridges, now, nil)
	if err != nil || len(plan.Steps()) != 1 || len(plan.BridgeDigests()) != 0 {
		t.Fatalf("SQLite plan beside duplicate PostgreSQL bridges: %v, %d steps, bridges %v", err, len(plan.Steps()), plan.BridgeDigests())
	}
	if _, err := upgradecompat.PlanRouteAt(snapshot, installed(sqlite), c.Identity, ns, bridges, now, nil); err == nil || errors.Is(err, upgradecompat.ErrDuplicateBridgePair) {
		t.Fatalf("a PostgreSQL bridge must never be a SQLite route: %v", err)
	}
	if _, err := upgradecompat.PlanRouteAt(snapshot, installed(postgres), b.Identity, ns, bridges, now, nil); !errors.Is(err, upgradecompat.ErrDuplicateBridgePair) {
		t.Fatalf("PostgreSQL must still refuse its own duplicate pair: %v", err)
	}
	all := []releaseidentity.Digest{}
	for _, bridge := range bridges {
		all = append(all, bridge.Digest())
	}
	if _, err := upgradecompat.PlanRouteAt(snapshot, installed(postgres), b.Identity, ns, bridges, now, all); err == nil {
		t.Fatal("PostgreSQL must still refuse when every bridge is revoked")
	}
	// The other engine's bridges are skipped only after their proof: an unproven, repeated or
	// missing one refuses the SQLite plan exactly as before.
	for name, list := range map[string][]releasetrust.VerifiedBridge{
		"no proof":          append(slices.Clone(bridges[:len(bridges)-1]), releasetrust.VerifiedBridge{}),
		"one proof twice":   append(slices.Clone(bridges[:len(bridges)-1]), bridges[0]),
		"missing from list": bridges[:len(bridges)-1],
	} {
		if _, err := upgradecompat.PlanRouteAt(snapshot, installed(sqlite), b.Identity, ns, list, now, nil); err == nil {
			t.Errorf("%s: the SQLite plan was accepted", name)
		}
	}
	unsigned := materials[0]
	unsigned.Signature = testfixture.Sign(t, f.PrimarySigner, unsigned.Statement)
	if _, err := releasetrust.VerifyBridge(snapshot, unsigned); err == nil {
		t.Error("a bridge without the recovery signature was verified")
	}
}

// An expired bridge whose target release is gone cannot be a step of any route, so it must not
// stop an admitted ordinary route from resuming or rolling back. A live one still refuses.
func TestExpiredBridgeWithAbsentTargetDoesNotBlockTheAdmittedRoute(t *testing.T) {
	f := testfixture.New(t)
	m := manifest(releaseidentity.SQLite, 1)
	a := add(t, f, 1, m)
	b := add(t, f, 2, m)
	c := add(t, f, 3, m, edge(a, m))
	d := add(t, f, 4, m, edge(b, m))
	now := time.Now().UTC().Truncate(time.Second)
	notAfter := now.Add(24 * time.Hour)
	material := f.AddBridge(t, maintenanceBridge(f, a, b, m, notAfter))
	snapshot := f.Snapshot(t)
	bridges := verifyBridges(t, snapshot, material)
	without := nodes(t, snapshot, a, c, d) // b is not in the bundle
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: catalog(m)}
	admitted, err := upgradecompat.PlanRouteAt(snapshot, source, c.Identity, without, bridges, notAfter, nil)
	if err != nil {
		t.Fatal(err)
	}
	match := func(at time.Time, target releaseidentity.Identity, ns []upgradecompat.VerifiedNode, list []releasetrust.VerifiedBridge, revoked []releaseidentity.Digest, want releaseidentity.Digest) (upgradecompat.Plan, error) {
		return upgradecompat.PlanRouteMatching(snapshot, source, target, ns, list, at, revoked, want, nil)
	}
	if plan, err := match(notAfter, c.Identity, without, bridges, nil, admitted.Digest()); err != nil || plan.Digest() != admitted.Digest() || len(plan.BridgeDigests()) != 0 {
		t.Fatalf("the admitted ordinary route: %v", err)
	}
	if _, err := match(notAfter.Add(-time.Second), c.Identity, without, bridges, nil, admitted.Digest()); err == nil || !strings.Contains(err.Error(), "bridge target lacks independent release authentication") {
		t.Fatalf("a live bridge with an absent target must still refuse: %v", err)
	}
	// The route through the bridge, admitted while its target was present, is not matched
	// without it, and stays matched after expiry with it.
	bridged, err := upgradecompat.PlanRouteAt(snapshot, source, d.Identity, nodes(t, snapshot, a, b, c, d), bridges, now, nil)
	if err != nil || len(bridged.BridgeDigests()) != 1 {
		t.Fatalf("bridged route: %v %v", err, bridged.BridgeDigests())
	}
	if _, err := match(notAfter, d.Identity, without, bridges, nil, bridged.Digest()); err == nil {
		t.Fatal("a route through a bridge whose target is absent was matched")
	}
	present := nodes(t, snapshot, a, b, c, d)
	if plan, err := match(notAfter.Add(time.Hour), d.Identity, present, bridges, nil, bridged.Digest()); err != nil || plan.Digest() != bridged.Digest() {
		t.Fatalf("an admitted bridge route must still match after its bridge expired: %v", err)
	}
	if _, err := match(notAfter.Add(time.Hour), d.Identity, present, bridges, []releaseidentity.Digest{bridges[0].Digest()}, bridged.Digest()); err == nil {
		t.Fatal("a revoked bridge was matched")
	}
	for name, list := range map[string][]releasetrust.VerifiedBridge{"no proof": {{}}, "missing from list": {}} {
		if _, err := match(notAfter, c.Identity, without, list, nil, admitted.Digest()); err == nil {
			t.Errorf("%s: the admitted route was matched", name)
		}
	}
}

// Only an absent target makes an expired bridge ignorable. One whose target is in the bundle and
// differs from the signed statement still refuses.
func TestExpiredBridgeWhoseTargetDiffersStillRefuses(t *testing.T) {
	for name, change := range map[string]func(*releasetrust.BridgeStatement){
		"migrations": func(s *releasetrust.BridgeStatement) { s.TargetMigrations = manifest(releaseidentity.SQLite, 2) },
		"policy":     func(s *releasetrust.BridgeStatement) { s.TargetPolicySHA256 = releaseidentity.Hash([]byte("other")) },
		"schema":     func(s *releasetrust.BridgeStatement) { s.TargetSchemaSHA256 = releaseidentity.Hash([]byte("other")) },
	} {
		t.Run(name, func(t *testing.T) {
			f := testfixture.New(t)
			m := manifest(releaseidentity.SQLite, 1)
			a := add(t, f, 1, m)
			b := add(t, f, 2, m)
			c := add(t, f, 3, m, edge(a, m))
			notAfter := time.Now().UTC().Truncate(time.Second).Add(24 * time.Hour)
			statement := maintenanceBridge(f, a, b, m, notAfter)
			change(&statement)
			material := f.AddBridge(t, statement)
			snapshot := f.Snapshot(t)
			bridges := verifyBridges(t, snapshot, material)
			source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: catalog(m)}
			admitted, err := upgradecompat.PlanRouteAt(snapshot, source, c.Identity, nodes(t, snapshot, a, b, c), bridges, notAfter, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := upgradecompat.PlanRouteMatching(snapshot, source, c.Identity, nodes(t, snapshot, a, b, c), bridges, notAfter, nil, admitted.Digest(), nil); err == nil || !strings.Contains(err.Error(), "bridge target policy or migration binding mismatch") {
				t.Fatalf("an expired bridge with a different target: %v", err)
			}
		})
	}
}
