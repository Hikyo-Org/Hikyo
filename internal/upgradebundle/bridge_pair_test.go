package upgradebundle

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/recoverybridge"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// A bridge the list revoked and its re-signed replacement share a source and
// target pair while both are inside not_after. Planning must use the list to decide,
// not fail every plan with a duplicate-pair error.
func TestRevokedBridgeAndItsReplacementCoexist(t *testing.T) {
	f := testfixture.New(t)
	commit := strings.Repeat("a", 40)
	var releases []testfixture.SignedRelease
	var declarations []upgradecompat.Declaration
	for sequence, count := range []int{2, 4} {
		d := upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: fmt.Sprintf("1.%d.0", sequence+1), Sequence: uint64(sequence + 1), Commit: commit}
		for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
			m := releaseidentity.MigrationManifest{Engine: engine, Entries: []releaseidentity.Migration{}}
			for i := range count {
				m.Entries = append(m.Entries, releaseidentity.Migration{Version: uint64(i + 1), SHA256: releaseidentity.Hash([]byte(fmt.Sprint("x", i)))})
			}
			digest, _ := m.Digest()
			d.Engines = append(d.Engines, upgradecompat.EngineDeclaration{Migrations: m, SchemaSHA256: digest, Sources: []upgradecompat.SourceEdge{}})
		}
		releases = append(releases, f.AddStable(t, d.Version, int64(sequence+1), commit, testfixture.JSON(t, d)))
		declarations = append(declarations, d)
	}
	snapshot := f.Snapshot(t)
	evidence := func(i int) recoverybridge.Evidence {
		verified, err := releasetrust.VerifyStable(snapshot, releases[i].Material)
		if err != nil {
			t.Fatal(err)
		}
		return recoverybridge.Evidence{Release: verified, Compatibility: releases[i].Material.Compatibility}
	}
	now := time.Now().UTC().Truncate(time.Second)
	var statements []recoverybridge.Statement
	for _, expiry := range []time.Duration{24 * time.Hour, 48 * time.Hour} {
		derived, err := recoverybridge.Derive(evidence(0), evidence(1), now, now.Add(expiry))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range derived {
			if s.Engine == releaseidentity.SQLite {
				statements = append(statements, s)
			}
		}
	}
	f.Catalog.Bridges = []releaseidentity.Digest{statements[0].Digest, statements[1].Digest}
	f.Catalog.Sequence++
	snapshot = f.Snapshot(t)
	bundle := Bundle{snapshot: snapshot}
	for _, signed := range releases {
		verified, err := releasetrust.VerifyStable(snapshot, signed.Material)
		if err != nil {
			t.Fatal(err)
		}
		node, err := upgradecompat.Bind(verified, signed.Material.Compatibility)
		if err != nil {
			t.Fatal(err)
		}
		bundle.nodes = append(bundle.nodes, node)
	}
	for _, s := range statements {
		verified, err := releasetrust.VerifyBridge(snapshot, releasetrust.BridgeMaterial{Statement: s.Bytes, Signature: testfixture.Sign(t, f.RecoverySigner, s.Bytes)})
		if err != nil {
			t.Fatal(err)
		}
		bundle.bridges = append(bundle.bridges, verified)
	}
	var sqlite upgradecompat.EngineDeclaration
	for _, e := range declarations[0].Engines {
		if e.Migrations.Engine == releaseidentity.SQLite {
			sqlite = e
		}
	}
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: releases[0].Identity}, Migrations: sqlite.Migrations, SchemaSHA256: sqlite.SchemaSHA256}
	target := releases[1].Identity

	if _, err := bundle.Plan(source, target); err == nil || !strings.Contains(err.Error(), "duplicate recovery bridge pair") {
		t.Fatalf("two live bridges on one pair, nothing revoked, is a catalog error: %v", err)
	}
	revokedOld := bundle.WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return []releaseidentity.Digest{statements[0].Digest}, nil })
	plan, err := revokedOld.Plan(source, target)
	if err != nil || len(plan.BridgeDigests()) != 1 || plan.BridgeDigests()[0] != statements[1].Digest {
		t.Fatalf("with the old statement revoked the replacement must plan: %v %v", plan.BridgeDigests(), err)
	}
	// The admitted route resumes and rolls back although both statements are in the
	// bundle; only a revocation of the bridge it uses refuses the resume.
	journaled := plan.Digest()
	revokedNew := bundle.WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return []releaseidentity.Digest{statements[1].Digest}, nil })
	for _, saved := range []*upgradecompat.SavedRoute{nil, savedRoute(t, plan)} {
		if _, err := revokedOld.PlanAdmitted(source, target, journaled, saved); err != nil {
			t.Fatalf("resume of the admitted route: %v", err)
		}
		if _, err := revokedNew.PlanAdmitted(source, target, journaled, saved); err == nil || !strings.Contains(err.Error(), "recovery bridge revoked") {
			t.Fatalf("resume over a revoked bridge must be refused: %v", err)
		}
		if plan, err := revokedNew.PlanRollback(source, target, journaled, saved); err != nil || plan.Digest() != journaled {
			t.Fatalf("rollback is never blocked by revocation: %v", err)
		}
	}
	failing := bundle.WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return nil, errors.New("status 404") })
	if _, err := failing.Plan(source, target); err == nil || !strings.Contains(err.Error(), "recovery bridge revocation check") {
		t.Fatalf("an unreadable list must refuse: %v", err)
	}
}

// Resume and rollback of an ordinary route ignore an expired bridge whose target release left
// the bundle, at the bundle's own clock. One second earlier the bridge is live and both refuse.
func TestAdmittedRouteSurvivesAnExpiredBridgeWithAnAbsentTarget(t *testing.T) {
	f := testfixture.New(t)
	commit := strings.Repeat("a", 40)
	m := releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{{Version: 1, SHA256: releaseidentity.Hash([]byte("x"))}}}
	schema, _ := m.Digest()
	release := func(sequence int, sources ...upgradecompat.SourceEdge) testfixture.SignedRelease {
		version := fmt.Sprintf("1.%d.0", sequence)
		return f.AddStable(t, version, int64(sequence), commit, testfixture.JSON(t, upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: uint64(sequence), Commit: commit, Engines: []upgradecompat.EngineDeclaration{{Migrations: m, SchemaSHA256: schema, Sources: append([]upgradecompat.SourceEdge{}, sources...)}}}))
	}
	a, gone := release(1), release(2)
	c := release(3, upgradecompat.SourceEdge{Source: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: schema, Mode: upgradecompat.Maintenance})
	notAfter, policy := time.Now().UTC().Truncate(time.Second).Add(24*time.Hour), releaseidentity.Hash(f.Pinned.Root)
	material := f.AddBridge(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: notAfter.Format(time.RFC3339), Source: a.Identity, Target: gone.Identity, SourcePolicySHA256: policy, TargetPolicySHA256: policy, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: schema, TargetSchemaSHA256: schema, Mode: "maintenance"})
	snapshot := f.Snapshot(t)
	bridge, err := releasetrust.VerifyBridge(snapshot, material)
	if err != nil {
		t.Fatal(err)
	}
	bundle := Bundle{snapshot: snapshot, bridges: []releasetrust.VerifiedBridge{bridge}}
	for _, signed := range []testfixture.SignedRelease{a, c} {
		verified, err := releasetrust.VerifyStable(snapshot, signed.Material)
		if err != nil {
			t.Fatal(err)
		}
		node, err := upgradecompat.Bind(verified, signed.Material.Compatibility)
		if err != nil {
			t.Fatal(err)
		}
		bundle.nodes = append(bundle.nodes, node)
	}
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: schema}
	at := func(now time.Time) Bundle { return bundle.WithClock(func() time.Time { return now }) }
	admitted, err := at(notAfter).Plan(source, c.Identity)
	if err != nil {
		t.Fatal(err)
	}
	for _, saved := range []*upgradecompat.SavedRoute{nil, savedRoute(t, admitted)} {
		for name, plan := range map[string]func(Bundle) (upgradecompat.Plan, error){
			"resume": func(b Bundle) (upgradecompat.Plan, error) {
				return b.PlanAdmitted(source, c.Identity, admitted.Digest(), saved)
			},
			"rollback": func(b Bundle) (upgradecompat.Plan, error) {
				return b.PlanRollback(source, c.Identity, admitted.Digest(), saved)
			},
		} {
			if matched, err := plan(at(notAfter)); err != nil || matched.Digest() != admitted.Digest() {
				t.Errorf("%s after the bridge expired: %v", name, err)
			}
			if _, err := plan(at(notAfter.Add(-time.Second))); err == nil {
				t.Errorf("%s while the bridge is live was accepted", name)
			}
		}
	}
	// Revoking the bridge is no reason to ignore it: a rollback, which reads no revocation list,
	// refuses its absent target until the bridge expired, and ignores it after that.
	revoked := func(now time.Time) Bundle {
		return at(now).WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return []releaseidentity.Digest{bridge.Digest()}, nil })
	}
	if _, err := revoked(notAfter.Add(-time.Second)).PlanRollback(source, c.Identity, admitted.Digest(), nil); err == nil || !strings.Contains(err.Error(), "bridge target lacks independent release authentication") {
		t.Errorf("rollback while the bridge is live and revoked: %v", err)
	}
	if matched, err := revoked(notAfter).PlanRollback(source, c.Identity, admitted.Digest(), nil); err != nil || matched.Digest() != admitted.Digest() {
		t.Errorf("rollback after the revoked bridge expired: %v", err)
	}
}

// Two live bridges on one pair beyond the requested route are no duplicate for it: an ordinary
// A to B plan neither fails nor consults the revocation list because of an X to Y pair, whether
// X and Y are in the bundle (beyond the target) or not (no such source).
func TestBridgePairsOutsideTheRouteDoNotBlockIt(t *testing.T) {
	f := testfixture.New(t)
	commit := strings.Repeat("a", 40)
	m := releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{{Version: 1, SHA256: releaseidentity.Hash([]byte("x"))}}}
	schema, _ := m.Digest()
	release := func(sequence int, sources ...upgradecompat.SourceEdge) testfixture.SignedRelease {
		version := fmt.Sprintf("1.%d.0", sequence)
		return f.AddStable(t, version, int64(sequence), commit, testfixture.JSON(t, upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: uint64(sequence), Commit: commit, Engines: []upgradecompat.EngineDeclaration{{Migrations: m, SchemaSHA256: schema, Sources: append([]upgradecompat.SourceEdge{}, sources...)}}}))
	}
	a := release(1)
	b := release(2, upgradecompat.SourceEdge{Source: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: schema, Mode: upgradecompat.Maintenance})
	x, y := release(3), release(4)
	policy := releaseidentity.Hash(f.Pinned.Root)
	var materials []releasetrust.BridgeMaterial
	for _, hours := range []time.Duration{24, 48} {
		notAfter := time.Now().UTC().Truncate(time.Second).Add(hours * time.Hour)
		materials = append(materials, f.AddBridge(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: notAfter.Format(time.RFC3339), Source: x.Identity, Target: y.Identity, SourcePolicySHA256: policy, TargetPolicySHA256: policy, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: schema, TargetSchemaSHA256: schema, Mode: "maintenance"}))
	}
	snapshot := f.Snapshot(t)
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: schema}
	for name, releases := range map[string][]testfixture.SignedRelease{"beyond the target": {a, b, x, y}, "no such source": {a, b}} {
		t.Run(name, func(t *testing.T) {
			bundle := Bundle{snapshot: snapshot}
			for _, material := range materials {
				bridge, err := releasetrust.VerifyBridge(snapshot, material)
				if err != nil {
					t.Fatal(err)
				}
				bundle.bridges = append(bundle.bridges, bridge)
			}
			for _, signed := range releases {
				verified, err := releasetrust.VerifyStable(snapshot, signed.Material)
				if err != nil {
					t.Fatal(err)
				}
				node, err := upgradecompat.Bind(verified, signed.Material.Compatibility)
				if err != nil {
					t.Fatal(err)
				}
				bundle.nodes = append(bundle.nodes, node)
			}
			lookups := 0
			bundle = bundle.WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { lookups++; return nil, errors.New("status 404") })
			plan, err := bundle.Plan(source, b.Identity)
			if err != nil || len(plan.Steps()) != 1 || len(plan.BridgeDigests()) != 0 || lookups != 0 {
				t.Fatalf("the ordinary A to B route: %v, %d revocation lookups", err, lookups)
			}
		})
	}
}

// Two live bridges on a pair behind the installed release (A to B, installed B) can be on no
// forward route from B, so an ordinary B to C plan neither fails nor consults the list for them.
// A behind bridge whose target binding is wrong is skipped the same way in every mode, so the
// B to C upgrade it admitted also resumes and rolls back.
func TestBridgePairsBehindTheInstalledReleaseDoNotBlockARoute(t *testing.T) {
	f := testfixture.New(t)
	commit := strings.Repeat("a", 40)
	m := releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{{Version: 1, SHA256: releaseidentity.Hash([]byte("x"))}}}
	schema, _ := m.Digest()
	release := func(sequence int, sources ...upgradecompat.SourceEdge) testfixture.SignedRelease {
		version := fmt.Sprintf("1.%d.0", sequence)
		return f.AddStable(t, version, int64(sequence), commit, testfixture.JSON(t, upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: uint64(sequence), Commit: commit, Engines: []upgradecompat.EngineDeclaration{{Migrations: m, SchemaSHA256: schema, Sources: append([]upgradecompat.SourceEdge{}, sources...)}}}))
	}
	a, b := release(1), release(2)
	c := release(3, upgradecompat.SourceEdge{Source: releaseidentity.Source{Release: b.Identity}, Migrations: m, SchemaSHA256: schema, Mode: upgradecompat.Maintenance})
	policy := releaseidentity.Hash(f.Pinned.Root)
	statement := func(hours time.Duration) releasetrust.BridgeStatement {
		notAfter := time.Now().UTC().Truncate(time.Second).Add(hours * time.Hour)
		return releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: notAfter.Format(time.RFC3339), Source: a.Identity, Target: b.Identity, SourcePolicySHA256: policy, TargetPolicySHA256: policy, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: schema, TargetSchemaSHA256: schema, Mode: "maintenance"}
	}
	// bundle holds exactly these bridges, under a snapshot whose catalog lists exactly them.
	bundle := func(statements ...releasetrust.BridgeStatement) Bundle {
		f.Catalog.Bridges = []releaseidentity.Digest{}
		var materials []releasetrust.BridgeMaterial
		for _, s := range statements {
			materials = append(materials, f.AddBridge(t, s))
		}
		f.Catalog.Sequence++
		snapshot := f.Snapshot(t)
		result := Bundle{snapshot: snapshot}
		for _, material := range materials {
			bridge, err := releasetrust.VerifyBridge(snapshot, material)
			if err != nil {
				t.Fatal(err)
			}
			result.bridges = append(result.bridges, bridge)
		}
		for _, signed := range []testfixture.SignedRelease{a, b, c} {
			verified, err := releasetrust.VerifyStable(snapshot, signed.Material)
			if err != nil {
				t.Fatal(err)
			}
			node, err := upgradecompat.Bind(verified, signed.Material.Compatibility)
			if err != nil {
				t.Fatal(err)
			}
			result.nodes = append(result.nodes, node)
		}
		return result
	}
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: b.Identity}, Migrations: m, SchemaSHA256: schema}
	lookups := 0
	pair := bundle(statement(24), statement(48)).WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { lookups++; return nil, errors.New("status 404") })
	plan, err := pair.Plan(source, c.Identity)
	if err != nil || len(plan.Steps()) != 1 || len(plan.BridgeDigests()) != 0 || lookups != 0 {
		t.Fatalf("the ordinary B to C route: %v, %d revocation lookups", err, lookups)
	}
	// The same pair from A, where it is on the route, is still a duplicate.
	fromA := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: schema}
	if _, err := pair.WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return nil, nil }).Plan(fromA, c.Identity); err == nil || !strings.Contains(err.Error(), "duplicate recovery bridge pair") {
		t.Fatalf("two live bridges on a pair the route can use: %v", err)
	}
	misbound := statement(24)
	misbound.TargetSchemaSHA256 = releaseidentity.Hash([]byte("another catalog"))
	behind := bundle(misbound).WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return nil, nil })
	admitted, err := behind.Plan(source, c.Identity)
	if err != nil {
		t.Fatalf("B to C beside a misbound bridge behind B: %v", err)
	}
	for _, saved := range []*upgradecompat.SavedRoute{nil, savedRoute(t, admitted)} {
		if resumed, err := behind.PlanAdmitted(source, c.Identity, admitted.Digest(), saved); err != nil || resumed.Digest() != admitted.Digest() {
			t.Fatalf("resume beside a misbound bridge behind B: %v", err)
		}
		if rolled, err := behind.PlanRollback(source, c.Identity, admitted.Digest(), saved); err != nil || rolled.Digest() != admitted.Digest() {
			t.Fatalf("rollback beside a misbound bridge behind B: %v", err)
		}
	}
}

// The behind-source skip measures from the journaled original source in matching mode, never
// from the release the halted route has reached. A route A to B (bridge) to C halted at B or at
// C resumes and rolls back from A, so the A to B bridge stays an edge there and keeps
// controlling its pair when live, lapsed or revoked: a journaled digest through the ordinary
// A to B edge it overrides is refused. The halt position is no planner input; every caller
// passes the journaled source (the gate's RouteSource, the app's previous.Source, the rollback
// journal's Source).
func TestAHaltedRouteStillSeesTheBridgeBehindItsPosition(t *testing.T) {
	f := testfixture.New(t)
	commit := strings.Repeat("a", 40)
	m := releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{{Version: 1, SHA256: releaseidentity.Hash([]byte("x"))}}}
	schema, _ := m.Digest()
	release := func(sequence int, sources ...upgradecompat.SourceEdge) testfixture.SignedRelease {
		version := fmt.Sprintf("1.%d.0", sequence)
		return f.AddStable(t, version, int64(sequence), commit, testfixture.JSON(t, upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: uint64(sequence), Commit: commit, Engines: []upgradecompat.EngineDeclaration{{Migrations: m, SchemaSHA256: schema, Sources: append([]upgradecompat.SourceEdge{}, sources...)}}}))
	}
	edge := func(from testfixture.SignedRelease) upgradecompat.SourceEdge {
		return upgradecompat.SourceEdge{Source: releaseidentity.Source{Release: from.Identity}, Migrations: m, SchemaSHA256: schema, Mode: upgradecompat.Maintenance}
	}
	a := release(1)
	b := release(2, edge(a))
	c := release(3, edge(b))
	notAfter, policy := time.Now().UTC().Truncate(time.Second).Add(24*time.Hour), releaseidentity.Hash(f.Pinned.Root)
	// bundle holds exactly these bridges, under a snapshot whose catalog lists exactly them.
	bundle := func(statements ...releasetrust.BridgeStatement) Bundle {
		f.Catalog.Bridges = []releaseidentity.Digest{}
		var materials []releasetrust.BridgeMaterial
		for _, s := range statements {
			materials = append(materials, f.AddBridge(t, s))
		}
		f.Catalog.Sequence++
		snapshot := f.Snapshot(t)
		result := Bundle{snapshot: snapshot}
		for _, material := range materials {
			bridge, err := releasetrust.VerifyBridge(snapshot, material)
			if err != nil {
				t.Fatal(err)
			}
			result.bridges = append(result.bridges, bridge)
		}
		for _, signed := range []testfixture.SignedRelease{a, b, c} {
			verified, err := releasetrust.VerifyStable(snapshot, signed.Material)
			if err != nil {
				t.Fatal(err)
			}
			node, err := upgradecompat.Bind(verified, signed.Material.Compatibility)
			if err != nil {
				t.Fatal(err)
			}
			result.nodes = append(result.nodes, node)
		}
		return result
	}
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: schema}
	none := func() ([]releaseidentity.Digest, error) { return nil, nil }
	ordinary, err := bundle().WithBridgeRevocations(none).Plan(source, c.Identity)
	if err != nil || len(ordinary.Steps()) != 2 || len(ordinary.BridgeDigests()) != 0 {
		t.Fatalf("without the bridge A to B to C is ordinary, or this test does not reproduce the bypass: %v", err)
	}
	bridged := bundle(releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: notAfter.Format(time.RFC3339), Source: a.Identity, Target: b.Identity, SourcePolicySHA256: policy, TargetPolicySHA256: policy, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: schema, TargetSchemaSHA256: schema, Mode: "maintenance"})
	at := func(now time.Time) Bundle { return bridged.WithClock(func() time.Time { return now }) }
	admitted, err := at(notAfter.Add(-time.Hour)).WithBridgeRevocations(none).Plan(source, c.Identity)
	if err != nil || len(admitted.Steps()) != 2 || len(admitted.BridgeDigests()) != 1 {
		t.Fatalf("admission takes the A to B bridge, then B to C: %v %v", admitted.BridgeDigests(), err)
	}
	revokedList := func() ([]releaseidentity.Digest, error) { return admitted.BridgeDigests(), nil }
	for name, variant := range map[string]Bundle{
		"live":    at(notAfter.Add(-time.Hour)).WithBridgeRevocations(none),
		"lapsed":  at(notAfter.Add(time.Hour)).WithBridgeRevocations(none),
		"revoked": at(notAfter.Add(-time.Hour)).WithBridgeRevocations(revokedList),
	} {
		for _, saved := range []*upgradecompat.SavedRoute{nil, savedRoute(t, admitted)} {
			resumed, err := variant.PlanAdmitted(source, c.Identity, admitted.Digest(), saved)
			if name == "revoked" {
				if err == nil || !strings.Contains(err.Error(), "recovery bridge revoked") {
					t.Errorf("%s: resume over the revoked bridge must be refused as revoked: %v", name, err)
				}
			} else if err != nil || resumed.Digest() != admitted.Digest() {
				t.Errorf("%s: resume must still see the A to B bridge: %v", name, err)
			}
			if rolled, err := variant.PlanRollback(source, c.Identity, admitted.Digest(), saved); err != nil || rolled.Digest() != admitted.Digest() {
				t.Errorf("%s: rollback must still see the A to B bridge: %v", name, err)
			}
		}
		if _, err := variant.PlanAdmitted(source, c.Identity, ordinary.Digest(), nil); !errors.Is(err, upgradecompat.ErrJournaledRoute) {
			t.Errorf("%s: resume through the overridden ordinary A to B edge must be refused: %v", name, err)
		}
		if _, err := variant.PlanRollback(source, c.Identity, ordinary.Digest(), nil); !errors.Is(err, upgradecompat.ErrJournaledRoute) {
			t.Errorf("%s: rollback through the overridden ordinary A to B edge must be refused: %v", name, err)
		}
	}
}

// A fresh plan judges expiry after the revocation lookup, which can be slow: a bridge that
// expires while the list is fetched is not routed, on the plain path and on the duplicate-pair
// retry alike. An admitted route is not held to that rule and still resumes.
func TestABridgeThatExpiresDuringTheRevocationLookupIsNotRouted(t *testing.T) {
	f := testfixture.New(t)
	commit := strings.Repeat("a", 40)
	m := releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{{Version: 1, SHA256: releaseidentity.Hash([]byte("x"))}}}
	schema, _ := m.Digest()
	release := func(sequence int) testfixture.SignedRelease {
		version := fmt.Sprintf("1.%d.0", sequence)
		return f.AddStable(t, version, int64(sequence), commit, testfixture.JSON(t, upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: uint64(sequence), Commit: commit, Engines: []upgradecompat.EngineDeclaration{{Migrations: m, SchemaSHA256: schema, Sources: []upgradecompat.SourceEdge{}}}}))
	}
	a, c := release(1), release(2)
	notAfter, policy := time.Now().UTC().Truncate(time.Second).Add(24*time.Hour), releaseidentity.Hash(f.Pinned.Root)
	statement := func(expiry time.Time) releasetrust.BridgeStatement {
		return releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: expiry.Format(time.RFC3339), Source: a.Identity, Target: c.Identity, SourcePolicySHA256: policy, TargetPolicySHA256: policy, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: schema, TargetSchemaSHA256: schema, Mode: "maintenance"}
	}
	expiring, later := f.AddBridge(t, statement(notAfter)), f.AddBridge(t, statement(notAfter.Add(time.Hour)))
	// bundle holds exactly these bridges, under a snapshot whose catalog lists exactly them.
	bundle := func(materials ...releasetrust.BridgeMaterial) Bundle {
		f.Catalog.Bridges = nil
		for _, material := range materials {
			f.Catalog.Bridges = append(f.Catalog.Bridges, releaseidentity.Hash(material.Statement))
		}
		f.Catalog.Sequence++
		snapshot := f.Snapshot(t)
		result := Bundle{snapshot: snapshot}
		for _, signed := range []testfixture.SignedRelease{a, c} {
			verified, err := releasetrust.VerifyStable(snapshot, signed.Material)
			if err != nil {
				t.Fatal(err)
			}
			node, err := upgradecompat.Bind(verified, signed.Material.Compatibility)
			if err != nil {
				t.Fatal(err)
			}
			result.nodes = append(result.nodes, node)
		}
		for _, material := range materials {
			bridge, err := releasetrust.VerifyBridge(snapshot, material)
			if err != nil {
				t.Fatal(err)
			}
			result.bridges = append(result.bridges, bridge)
		}
		return result
	}
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: schema}
	// The clock reads one second before not_after until the lookup runs, and not_after after it.
	slowLookup := func(b Bundle, revoked ...releaseidentity.Digest) Bundle {
		now := notAfter.Add(-time.Second)
		return b.WithClock(func() time.Time { return now }).WithBridgeRevocations(func() ([]releaseidentity.Digest, error) {
			now = notAfter
			return revoked, nil
		})
	}
	one := bundle(expiring)
	if admitted, err := one.WithClock(func() time.Time { return notAfter.Add(-time.Second) }).WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return nil, nil }).Plan(source, c.Identity); err != nil {
		t.Fatalf("a quick lookup before not_after routes the bridge: %v", err)
	} else if _, err := slowLookup(one).PlanAdmitted(source, c.Identity, admitted.Digest(), nil); err != nil {
		t.Fatalf("an admitted route resumes after its bridge expired: %v", err)
	}
	if plan, err := slowLookup(one).Plan(source, c.Identity); err == nil || !strings.Contains(err.Error(), "expired during the revocation check") {
		t.Fatalf("a bridge that expired during the lookup was routed: %v %v", plan.BridgeDigests(), err)
	}
	// Duplicate pair: the list revokes the later statement, and the other one expires meanwhile.
	// The retry judges expiry after the lookup, so with a quick lookup the same list routes the
	// expiring bridge and with a slow one nothing is left.
	both := bundle(expiring, later)
	quick := both.WithClock(func() time.Time { return notAfter.Add(-time.Second) }).WithBridgeRevocations(func() ([]releaseidentity.Digest, error) {
		return []releaseidentity.Digest{releaseidentity.Hash(later.Statement)}, nil
	})
	if plan, err := quick.Plan(source, c.Identity); err != nil || len(plan.BridgeDigests()) != 1 || plan.BridgeDigests()[0] != releaseidentity.Hash(expiring.Statement) {
		t.Fatalf("a quick lookup routes the bridge the list left: %v %v", plan.BridgeDigests(), err)
	}
	if plan, err := slowLookup(both, releaseidentity.Hash(later.Statement)).Plan(source, c.Identity); err == nil || err.Error() != "no authenticated upgrade route" {
		t.Fatalf("the duplicate-pair retry must judge at the post-lookup clock and find no route: %v %v", plan.BridgeDigests(), err)
	}
	// Nothing revoked: the retry's own clock re-read, not the later main-path recheck, is what
	// lets the bridge that lapsed during the lookup leave the pair to the other one.
	if plan, err := slowLookup(both).Plan(source, c.Identity); err != nil || len(plan.BridgeDigests()) != 1 || plan.BridgeDigests()[0] != releaseidentity.Hash(later.Statement) {
		t.Fatalf("the duplicate-pair retry must route the bridge that outlived the lookup: %v %v", plan.BridgeDigests(), err)
	}
	// A statement signed past the window is no bridge until its not_after comes within it. When
	// that happens during the lookup, the pair is ambiguous at the final clock and is refused,
	// though the first search saw one live bridge.
	start := notAfter.Add(-12 * time.Hour)
	far := f.AddBridge(t, statement(start.Add(releasetrust.MaxBridgeWindow+releasetrust.BridgeWindowSkew+time.Second)))
	now := start
	ambiguous := bundle(expiring, far).WithClock(func() time.Time { return now }).WithBridgeRevocations(func() ([]releaseidentity.Digest, error) {
		now = start.Add(2 * time.Second)
		return nil, nil
	})
	if plan, err := ambiguous.Plan(source, c.Identity); !errors.Is(err, upgradecompat.ErrDuplicateBridgePair) {
		t.Fatalf("a pair that became ambiguous during the lookup must be refused: %v %v", plan.BridgeDigests(), err)
	}
}

// A genesis-sourced bridge for another legacy schema is no edge from this installation, in
// fresh planning and in matching alike, as an ordinary genesis edge for another schema is not.
// It must not refuse the graph: a journaled route through the matching bridge resumes and
// rolls back beside it, and without a matching bridge the plan simply has no route.
func TestAGenesisBridgeForAnotherSchemaIsNoEdge(t *testing.T) {
	m := releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{{Version: 1, SHA256: releaseidentity.Hash([]byte("actual SQL"))}}}
	schema, other := releaseidentity.Hash([]byte("actual catalog")), releaseidentity.Hash([]byte("another legacy catalog"))
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Genesis: releaseidentity.LegacyGenesisV1}, Migrations: m, SchemaSHA256: schema}
	declaration := upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.NightlyV1, Version: "1.1.0-nightly.1", Sequence: 2, Commit: strings.Repeat("a", 40), Engines: []upgradecompat.EngineDeclaration{{Migrations: m, SchemaSHA256: schema, Sources: []upgradecompat.SourceEdge{}}}}
	f, nightly, _ := testfixture.Nightly(t, testfixture.JSON(t, declaration), false)
	payloads := map[string][]byte{}
	for name, reader := range nightly.Artifacts {
		raw, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		payloads[name] = raw
	}
	node := func(snapshot releasetrust.Snapshot) upgradecompat.VerifiedNode {
		for name, raw := range payloads {
			nightly.Artifacts[name] = bytes.NewReader(raw)
		}
		release, err := releasetrust.VerifyNightly(snapshot, nightly)
		if err != nil {
			t.Fatal(err)
		}
		bound, err := upgradecompat.Bind(release, nightly.Compatibility)
		if err != nil {
			t.Fatal(err)
		}
		return bound
	}
	target := node(f.Snapshot(t)).Identity()
	statement := func(schemaName string, sourceSchema releaseidentity.Digest, notAfter string) releasetrust.BridgeStatement {
		return releasetrust.BridgeStatement{Schema: schemaName, NotAfter: notAfter, SourceGenesis: releaseidentity.LegacyGenesisV1, Target: target, TargetPolicySHA256: releaseidentity.Hash(nightly.Policy), SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: sourceSchema, TargetSchemaSHA256: schema, Mode: "maintenance"}
	}
	live := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second).Format(time.RFC3339)
	bundle := func(statements ...releasetrust.BridgeStatement) Bundle {
		f.Catalog.Bridges = []releaseidentity.Digest{}
		var materials []releasetrust.BridgeMaterial
		for _, s := range statements {
			materials = append(materials, f.AddBridge(t, s))
		}
		f.Catalog.Sequence++
		snapshot := f.Snapshot(t)
		result := Bundle{snapshot: snapshot, nodes: []upgradecompat.VerifiedNode{node(snapshot)}}
		for _, material := range materials {
			bridge, err := releasetrust.VerifyBridge(snapshot, material)
			if err != nil {
				t.Fatal(err)
			}
			result.bridges = append(result.bridges, bridge)
		}
		return result.WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return nil, nil })
	}
	// Matching: the production shape, a live v2 bridge for this schema and an expiry-free v1
	// statement on the same pair for another schema.
	matching := bundle(statement(releasetrust.LegacyNightlyBridgeSchemaV2, schema, live), statement("hikyo.dev/legacy-nightly-bridge/v1", other, ""))
	plan, err := matching.Plan(source, target)
	if err != nil || len(plan.BridgeDigests()) != 1 {
		t.Fatalf("a fresh plan through the bridge for this schema: %v", err)
	}
	for _, saved := range []*upgradecompat.SavedRoute{nil, savedRoute(t, plan)} {
		if resumed, err := matching.PlanAdmitted(source, target, plan.Digest(), saved); err != nil || resumed.Digest() != plan.Digest() {
			t.Fatalf("resume beside a bridge for another schema: %v", err)
		}
		if rolled, err := matching.PlanRollback(source, target, plan.Digest(), saved); err != nil || rolled.Digest() != plan.Digest() {
			t.Fatalf("rollback beside a bridge for another schema: %v", err)
		}
	}
	// Fresh: two live bridges on the genesis pair, one per legacy schema, are no duplicate, and
	// one for another schema is skipped before its target binding is judged.
	misbound := statement(releasetrust.LegacyNightlyBridgeSchemaV2, other, live)
	misbound.TargetSchemaSHA256 = other
	for name, foreign := range map[string]releasetrust.BridgeStatement{"another schema": statement(releasetrust.LegacyNightlyBridgeSchemaV2, other, live), "another schema, misbound target": misbound} {
		beside := bundle(statement(releasetrust.LegacyNightlyBridgeSchemaV2, schema, live), foreign)
		plan, err := beside.Plan(source, target)
		if err != nil || len(plan.BridgeDigests()) != 1 {
			t.Fatalf("a live bridge for this schema beside one for %s: %v", name, err)
		}
		for _, saved := range []*upgradecompat.SavedRoute{nil, savedRoute(t, plan)} {
			if resumed, err := beside.PlanAdmitted(source, target, plan.Digest(), saved); err != nil || resumed.Digest() != plan.Digest() {
				t.Fatalf("resume beside a bridge for %s: %v", name, err)
			}
			if rolled, err := beside.PlanRollback(source, target, plan.Digest(), saved); err != nil || rolled.Digest() != plan.Digest() {
				t.Fatalf("rollback beside a bridge for %s: %v", name, err)
			}
		}
	}
	if _, err := bundle(misbound).Plan(source, target); err == nil || err.Error() != "no authenticated upgrade route" {
		t.Fatalf("a lone misbound bridge for another schema is no edge, not a binding refusal: %v", err)
	}
	// Fresh: a live bridge for another schema only, so no route, not a refused graph.
	if _, err := bundle(statement(releasetrust.LegacyNightlyBridgeSchemaV2, other, live)).Plan(source, target); err == nil || strings.Contains(err.Error(), "bridge differs from inspected source migrations") {
		t.Fatalf("a live bridge for another legacy schema refused the graph instead of being no edge: %v", err)
	}
}

// savedRoute is what an admission of plan leaves beside its record.
func savedRoute(t *testing.T, plan upgradecompat.Plan) *upgradecompat.SavedRoute {
	t.Helper()
	raw, err := plan.Saved()
	if err != nil {
		t.Fatal(err)
	}
	saved, err := upgradecompat.ParseSavedRoute(raw)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

// An installation under another release root starts no journaled route and rolls none back
// under this one, and an offline drill learns that root only when the bundle names one (#2006).
func TestAnotherInstalledRootMatchesNoJournaledRoute(t *testing.T) {
	f := testfixture.New(t)
	m := releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{{Version: 1, SHA256: releaseidentity.Hash([]byte("x"))}}}
	schema, _ := m.Digest()
	commit, pinned := strings.Repeat("a", 40), releaseidentity.Hash(f.Pinned.Root)
	oldRoot, thirdRoot := releaseidentity.Hash([]byte("old root")), releaseidentity.Hash([]byte("third root"))
	var releases []testfixture.SignedRelease
	for sequence := 1; sequence <= 3; sequence++ {
		version := fmt.Sprintf("1.%d.0", sequence)
		releases = append(releases, f.AddStable(t, version, int64(sequence), commit, testfixture.JSON(t, upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: uint64(sequence), Commit: commit, Engines: []upgradecompat.EngineDeclaration{{Migrations: m, SchemaSHA256: schema, Sources: []upgradecompat.SourceEdge{}}}})))
	}
	a, b, c := releases[0], releases[1], releases[2]
	transition := func(target testfixture.SignedRelease, root releaseidentity.Digest) releasetrust.BridgeMaterial {
		return f.AddBridge(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV3, NotAfter: time.Now().UTC().Truncate(time.Second).Add(time.Hour).Format(time.RFC3339), Source: a.Identity, Target: target.Identity, SourcePolicySHA256: pinned, TargetPolicySHA256: pinned, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: schema, TargetSchemaSHA256: schema, SourceRootSHA256: root, TargetRootSHA256: pinned, Mode: "maintenance"})
	}
	build := func(materials ...releasetrust.BridgeMaterial) Bundle {
		snapshot := f.Snapshot(t)
		bundle := Bundle{snapshot: snapshot}
		for _, signed := range releases {
			verified, err := releasetrust.VerifyStable(snapshot, signed.Material)
			if err != nil {
				t.Fatal(err)
			}
			node, err := upgradecompat.Bind(verified, signed.Material.Compatibility)
			if err != nil {
				t.Fatal(err)
			}
			bundle.nodes = append(bundle.nodes, node)
		}
		for _, material := range materials {
			bridge, err := releasetrust.VerifyBridge(snapshot, material)
			if err != nil {
				t.Fatal(err)
			}
			bundle.bridges = append(bundle.bridges, bridge)
		}
		return bundle.WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return nil, nil })
	}
	first := transition(b, oldRoot)
	bundle := build(first)
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: schema}
	if root, err := bundle.TransitionRoot(source.Identity); err != nil || root != oldRoot {
		t.Fatalf("the drill must plan from the root the statement leaves: %q %v", root, err)
	}
	if root, err := bundle.TransitionRoot(releaseidentity.Source{Release: b.Identity}); err != nil || root != "" {
		t.Fatalf("no transition starts at another release: %q %v", root, err)
	}
	crossing := bundle.WithInstalledRoot(oldRoot)
	plan, err := crossing.Plan(source, b.Identity)
	if err != nil || plan.SourceRoot() != oldRoot {
		t.Fatalf("the transition must plan: %v", err)
	}
	if _, err := crossing.PlanAdmitted(source, b.Identity, plan.Digest(), nil); !errors.Is(err, ErrRootTransitionJournal) {
		t.Fatalf("resume under the old root: %v", err)
	}
	if _, err := crossing.PlanRollback(source, b.Identity, plan.Digest(), nil); !errors.Is(err, ErrRootTransitionJournal) {
		t.Fatalf("rollback under the old root: %v", err)
	}
	// Once the root is recorded the same journaled route resumes, and it stays bound to its statement.
	if resumed, err := bundle.WithInstalledRoot(pinned).PlanAdmitted(source, b.Identity, plan.Digest(), nil); err != nil || resumed.Digest() != plan.Digest() || resumed.SourceRoot() != oldRoot {
		t.Fatalf("the recorded transition must resume: %v", err)
	}
	if _, err := bundle.Plan(source, b.Identity); err == nil {
		t.Fatal("a transition routed an installation that already records this root")
	}
	if _, err := build(first, transition(c, thirdRoot)).TransitionRoot(source.Identity); err == nil {
		t.Fatal("an offline drill guessed between two roots")
	}
}
