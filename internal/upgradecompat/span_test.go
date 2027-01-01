package upgradecompat_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// spanGraph publishes stable releases and nightlies under one recovery root, with a second
// nightly signing policy for older nightlies.
type spanGraph struct {
	t         *testing.T
	f, older  *testfixture.Fixture
	stables   []testfixture.SignedRelease
	nightlies []releasetrust.NightlyMaterial
}

func newSpanGraph(t *testing.T) *spanGraph {
	t.Helper()
	f, _, _ := testfixture.Nightly(t, []byte("unused"), false)
	older, _, _ := testfixture.Nightly(t, []byte("unused"), false)
	f.Catalog.NightlyPolicies = append(f.Catalog.NightlyPolicies, releaseidentity.Hash(older.NightlyPolicy))
	return &spanGraph{t: t, f: f, older: older}
}

func (g *spanGraph) publish(signer *testfixture.Fixture, version string, sequence uint64, m releaseidentity.MigrationManifest, sources ...upgradecompat.SourceEdge) releaseidentity.Identity {
	g.t.Helper()
	if sources == nil {
		sources = []upgradecompat.SourceEdge{}
	}
	d := upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: sequence, Commit: commit, Engines: []upgradecompat.EngineDeclaration{{Migrations: m, SchemaSHA256: catalog(m), Sources: sources}}}
	if !strings.Contains(version, "nightly") {
		release := g.f.AddStable(g.t, version, int64(sequence), commit, testfixture.JSON(g.t, d))
		g.stables = append(g.stables, release)
		return release.Identity
	}
	d.Profile = releaseidentity.NightlyV1
	claim := testfixture.JSON(g.t, d)
	material := signer.SignNightly(claim, version, sequence)
	g.nightlies = append(g.nightlies, material)
	return releaseidentity.Identity{Profile: d.Profile, Version: version, Sequence: sequence, Commit: commit, CompatibilitySHA256: releaseidentity.Hash(claim), ManifestSHA256: releaseidentity.Hash(material.Manifest)}
}

// verify authenticates every published release under the current trust list.
func (g *spanGraph) verify() (releasetrust.Snapshot, []upgradecompat.VerifiedNode) {
	g.t.Helper()
	snapshot := g.f.Snapshot(g.t)
	result := nodes(g.t, snapshot, g.stables...)
	for _, material := range g.nightlies {
		release, err := releasetrust.VerifyNightlyManifest(snapshot, material)
		if err != nil {
			g.t.Fatal(err)
		}
		node, err := upgradecompat.Bind(release, material.Compatibility)
		if err != nil {
			g.t.Fatal(err)
		}
		result = append(result, node)
	}
	return snapshot, result
}

// floor declares m as the oldest database that a target upgrades directly.
func floor(m releaseidentity.MigrationManifest) upgradecompat.SourceEdge {
	return upgradecompat.SourceEdge{Source: releaseidentity.Source{Genesis: releaseidentity.LegacyGenesisV1}, Migrations: m, SchemaSHA256: catalog(m), Mode: upgradecompat.Maintenance}
}

func at(identity releaseidentity.Identity, m releaseidentity.MigrationManifest) upgradecompat.InstalledSource {
	return upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: identity}, Migrations: m, SchemaSHA256: catalog(m)}
}

func TestSpanEdgeDirections(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		from         string
		fromSequence uint64
		older        bool
		to           string
		toSequence   uint64
		routed       bool
	}{
		{"stable to a higher nightly", "1.0.0", 1, false, "1.2.0-nightly.1", 1751, true},
		{"stable to a nightly with its own number", "1.1.0", 2, false, "1.1.0-nightly.1", 1751, true},
		{"stable to a higher numbered nightly", "1.1.0", 2, false, "1.2.0-nightly.1", 1751, true},
		{"nightly before the shared line to a higher stable", "1.0.0-nightly.1", 100, false, "1.2.0", 1760, true},
		{"nightly to a higher stable", "1.1.0-nightly.1", 1751, false, "1.2.0", 1760, true},
		{"nightly to a higher numbered nightly", "1.1.0-nightly.1", 1751, false, "1.2.0-nightly.1", 1760, true},
		{"nightly to a newer nightly of one version", "1.1.0-nightly.1", 1751, false, "1.1.0-nightly.2", 1752, true},
		{"nightly across signing policies", "1.1.0-nightly.1", 100, true, "1.1.0-nightly.2", 1751, true},
		{"nightly to the stable with its number", "1.1.0-nightly.1", 1751, false, "1.1.0", 1760, false},
		{"nightly to its stable, higher minor", "1.2.0-nightly.1", 1751, false, "1.2.0", 1760, false},
		{"nightly to a lower stable", "1.2.0-nightly.1", 1751, false, "1.1.0", 1760, false},
		{"nightly to a higher stable with a lower sequence", "1.1.0-nightly.1", 1900, false, "1.2.0", 1760, false},
		{"nightly to a stable before the shared line", "1.0.0-nightly.1", 100, false, "1.2.0", 1750, false},
		{"undeclared stable to stable", "1.1.0", 2, false, "1.2.0", 1760, false},
		{"stable to a nightly before the shared line", "1.0.0", 1, false, "1.2.0-nightly.1", 1750, false},
		{"nightly to a nightly before the shared line", "1.0.0-nightly.1", 100, false, "1.2.0-nightly.1", 1750, false},
		{"target sequence below the installed one", "1.0.0", 1900, false, "1.2.0-nightly.1", 1800, false},
		{"nightly downgrade by sequence", "1.1.0-nightly.2", 1800, false, "1.1.0-nightly.1", 1751, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			g := newSpanGraph(t)
			m := manifest(releaseidentity.SQLite, 2)
			signer := g.f
			if test.older {
				signer = g.older
			}
			from := g.publish(signer, test.from, test.fromSequence, m)
			next := manifest(releaseidentity.SQLite, 3)
			to := g.publish(g.f, test.to, test.toSequence, next, floor(m))
			snapshot, ns := g.verify()
			plan, err := upgradecompat.PlanRoute(snapshot, at(from, m), to, ns, nil)
			if !test.routed {
				if err == nil {
					t.Fatalf("refused direction routed: %v", plan.Steps())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			steps := plan.Steps()
			if len(steps) != 1 || steps[0].Target != to || steps[0].Mode != upgradecompat.Maintenance || steps[0].BridgeSHA256 != "" {
				t.Fatalf("span route %v", steps)
			}
			if steps[0].SourceSchemaSHA256 != catalog(m) || steps[0].TargetSchemaSHA256 != catalog(next) || !reflect.DeepEqual(steps[0].SourceMigrations, m) || !reflect.DeepEqual(steps[0].TargetMigrations, next) || len(steps[0].Artifacts) == 0 {
				t.Fatalf("span step content %+v", steps[0])
			}
			if _, err := upgradecompat.PlanRouteFromRoot(snapshot, releaseidentity.Hash([]byte("another root")), at(from, m), to, ns, nil, time.Now(), nil); !errors.Is(err, upgradecompat.ErrRootTransition) {
				t.Fatalf("span edge crossed a release root: %v", err)
			}
			if test.older && steps[0].SourcePolicySHA256 == steps[0].TargetPolicySHA256 {
				t.Fatal("fixture did not cross signing policies")
			}
			matched, err := upgradecompat.PlanRouteMatching(snapshot, at(from, m), to, ns, nil, time.Now(), nil, plan.Digest(), nil)
			if err != nil || matched.Digest() != plan.Digest() {
				t.Fatalf("journaled span route not found again: %v", err)
			}
		})
	}
}

func TestSpanEdgeNeedsTheExactInstalledDatabase(t *testing.T) {
	t.Parallel()
	m := manifest(releaseidentity.SQLite, 2)
	diverged := m.Clone()
	diverged.Entries[1].SHA256 = releaseidentity.Hash([]byte("another migration"))
	for _, test := range []struct {
		name      string
		installed releaseidentity.MigrationManifest
		inspect   func(*upgradecompat.InstalledSource)
		omit      bool
	}{
		{"schema drift", m, func(s *upgradecompat.InstalledSource) { s.SchemaSHA256 = releaseidentity.Hash([]byte("drift")) }, false},
		{"database differs from the installed release", m, func(s *upgradecompat.InstalledSource) { s.Migrations = manifest(releaseidentity.SQLite, 3) }, false},
		{"history the target does not extend", diverged, func(*upgradecompat.InstalledSource) {}, false},
		{"more migrations than the target", manifest(releaseidentity.SQLite, 4), func(*upgradecompat.InstalledSource) {}, false},
		{"installed release is no node", m, func(*upgradecompat.InstalledSource) {}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			g := newSpanGraph(t)
			from := g.publish(g.f, "1.0.0", 1, test.installed)
			to := g.publish(g.f, "1.1.0-nightly.1", 1751, manifest(releaseidentity.SQLite, 3), floor(manifest(releaseidentity.SQLite, 1)))
			snapshot, ns := g.verify()
			if test.omit {
				ns = slices.DeleteFunc(ns, func(node upgradecompat.VerifiedNode) bool { return node.Identity() == from })
			}
			source := at(from, test.installed)
			test.inspect(&source)
			if plan, err := upgradecompat.PlanRoute(snapshot, source, to, ns, nil); err == nil {
				t.Fatalf("routed: %v", plan.Steps())
			}
		})
	}
}

func TestSpanFloorIsTheOldestDeclaredSource(t *testing.T) {
	t.Parallel()
	fresh := floor(manifest(releaseidentity.SQLite, 0))
	fresh.Source.Genesis = releaseidentity.FreshGenesisV1
	for _, test := range []struct {
		name   string
		legacy int // migrations of the legacy source; 0 declares no source at all
		routed bool
	}{
		{"floor below the installed release, predecessor declared first", 1, true},
		{"floor raised past the installed release beside a fresh source", 3, false},
		{"target without sources", 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			g := newSpanGraph(t)
			m := manifest(releaseidentity.SQLite, 2)
			from := g.publish(g.f, "1.0.0", 1, m)
			var sources []upgradecompat.SourceEdge
			if test.legacy > 0 {
				newer := manifest(releaseidentity.SQLite, 3)
				predecessor := g.publish(g.f, "1.1.0-nightly.1", 1751, newer)
				sources = []upgradecompat.SourceEdge{{Source: releaseidentity.Source{Release: predecessor}, Migrations: newer, SchemaSHA256: catalog(newer), Mode: upgradecompat.Maintenance}, fresh, floor(manifest(releaseidentity.SQLite, test.legacy))}
			}
			to := g.publish(g.f, "1.2.0-nightly.1", 1760, manifest(releaseidentity.SQLite, 4), sources...)
			snapshot, ns := g.verify()
			plan, err := upgradecompat.PlanRoute(snapshot, at(from, m), to, ns, nil)
			if test.routed != (err == nil) {
				t.Fatalf("routed=%t: %v %v", !test.routed, plan.Steps(), err)
			}
		})
	}
}

func TestDeclaredEdgeWinsOverTheSpanEdge(t *testing.T) {
	t.Parallel()
	g := newSpanGraph(t)
	m := manifest(releaseidentity.SQLite, 2)
	from := g.publish(g.f, "1.1.0-nightly.1", 1751, m)
	restart := upgradecompat.SourceEdge{Source: releaseidentity.Source{Release: from}, Migrations: m, SchemaSHA256: catalog(m), Mode: upgradecompat.Restart}
	to := g.publish(g.f, "1.1.0-nightly.2", 1752, m, restart, floor(m))
	snapshot, ns := g.verify()
	plan, err := upgradecompat.PlanRoute(snapshot, at(from, m), to, ns, nil)
	if err != nil {
		t.Fatal(err)
	}
	if steps := plan.Steps(); len(steps) != 1 || steps[0].Mode != upgradecompat.Restart {
		t.Fatalf("declared restart edge replaced: %v", steps)
	}
}

// A target that raised its floor past the installed release is reached over a release that
// still admits it.
func TestRaisedFloorRoutesOverAnIntermediateRelease(t *testing.T) {
	t.Parallel()
	g := newSpanGraph(t)
	installed, middle, latest := manifest(releaseidentity.SQLite, 2), manifest(releaseidentity.SQLite, 3), manifest(releaseidentity.SQLite, 4)
	from := g.publish(g.f, "1.0.0", 1, installed)
	first := g.publish(g.f, "1.1.0-nightly.1", 1751, middle, floor(installed))
	raised := upgradecompat.SourceEdge{Source: releaseidentity.Source{Release: first}, Migrations: middle, SchemaSHA256: catalog(middle), Mode: upgradecompat.Maintenance}
	second := g.publish(g.f, "1.2.0-nightly.1", 1752, latest, raised)
	snapshot, ns := g.verify()
	plan, err := upgradecompat.PlanRoute(snapshot, at(from, installed), second, ns, nil)
	if err != nil {
		t.Fatal(err)
	}
	steps := plan.Steps()
	if len(steps) != 2 || steps[0].Target != first || steps[1].Target != second {
		t.Fatalf("two-step route %v", steps)
	}
	matched, err := upgradecompat.PlanRouteMatching(snapshot, at(from, installed), second, ns, nil, time.Now(), nil, plan.Digest(), nil)
	if err != nil || matched.Digest() != plan.Digest() {
		t.Fatalf("journaled route not found again: %v", err)
	}
	without := slices.DeleteFunc(ns, func(node upgradecompat.VerifiedNode) bool { return node.Identity() == first })
	if plan, err := upgradecompat.PlanRoute(snapshot, at(from, installed), second, without, nil); err == nil {
		t.Fatalf("raised floor ignored: %v", plan.Steps())
	}
}

func TestBridgeControlsItsPairOverASpanEdge(t *testing.T) {
	t.Parallel()
	g := newSpanGraph(t)
	m := manifest(releaseidentity.SQLite, 2)
	from := g.publish(g.f, "1.0.0", 1, m)
	to := g.publish(g.f, "1.1.0-nightly.1", 1751, m, floor(m))
	snapshot, ns := g.verify()
	span, err := upgradecompat.PlanRoute(snapshot, at(from, m), to, ns, nil)
	if err != nil {
		t.Fatal(err)
	}
	step := span.Steps()[0]
	raw := g.f.AddBridge(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second).Format(time.RFC3339), Source: from, Target: to, SourcePolicySHA256: step.SourcePolicySHA256, TargetPolicySHA256: step.TargetPolicySHA256, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: catalog(m), TargetSchemaSHA256: catalog(m), Mode: "maintenance"})
	snapshot, ns = g.verify()
	bridge, err := releasetrust.VerifyBridge(snapshot, raw)
	if err != nil {
		t.Fatal(err)
	}
	bridges := []releasetrust.VerifiedBridge{bridge}
	plan, err := upgradecompat.PlanRoute(snapshot, at(from, m), to, ns, bridges)
	if err != nil || len(plan.Steps()) != 1 || plan.Steps()[0].BridgeSHA256 != bridge.Digest() {
		t.Fatalf("span edge took precedence over the bridge: %v", err)
	}
	if _, err := upgradecompat.PlanRouteAt(snapshot, at(from, m), to, ns, bridges, time.Now(), []releaseidentity.Digest{bridge.Digest()}); err == nil {
		t.Fatal("revoked bridge fell back to the span edge")
	}
	if _, err := upgradecompat.PlanRouteMatching(snapshot, at(from, m), to, ns, bridges, time.Now(), nil, span.Digest(), nil); err == nil {
		t.Fatal("span route matched past the bridge that controls its pair")
	}
}
