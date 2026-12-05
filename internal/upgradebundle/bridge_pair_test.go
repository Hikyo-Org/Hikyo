package upgradebundle

import (
	"errors"
	"fmt"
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
		return recoverybridge.Evidence{Release: verified, Declaration: declarations[i]}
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
