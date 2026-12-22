package upgradecompat_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// Under another recorded root only a root transition from exactly that root starts a route.
// Under the snapshot's own root it is no edge at all (#2006).
func TestOnlyARootTransitionFromTheRecordedRootStartsARoute(t *testing.T) {
	f := testfixture.New(t)
	m := manifest(releaseidentity.SQLite, 1)
	a := add(t, f, 1, m)
	b := add(t, f, 2, m, edge(a, m))
	c := add(t, f, 3, m, edge(b, m))
	installed, other := releaseidentity.Hash([]byte("installed root")), releaseidentity.Hash([]byte("third root"))
	now := time.Now().UTC().Truncate(time.Second)
	transition := func(from, to testfixture.SignedRelease, source releaseidentity.Digest) releasetrust.BridgeStatement {
		s := maintenanceBridge(f, from, to, m, now.Add(time.Hour))
		s.Schema, s.SourceRootSHA256, s.TargetRootSHA256 = releasetrust.BridgeSchemaV3, source, releaseidentity.Hash(f.Pinned.Root)
		return s
	}
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: catalog(m)}
	sourceB := source
	sourceB.Identity.Release = b.Identity
	for name, x := range map[string]struct {
		statements []releasetrust.BridgeStatement
		root       releaseidentity.Digest // empty: the snapshot's own
		source     upgradecompat.InstalledSource
		target     releaseidentity.Identity
		now        time.Time
		wantSteps  int // 0: refused as a missing root transition
		wantRoot   releaseidentity.Digest
	}{
		"transition, then an ordinary step":           {[]releasetrust.BridgeStatement{transition(a, b, installed)}, installed, source, c.Identity, now, 2, installed},
		"no statement: the ordinary edge is not used": {nil, installed, source, b.Identity, now, 0, ""},
		"v2 bridge names no root":                     {[]releasetrust.BridgeStatement{maintenanceBridge(f, a, b, m, now.Add(time.Hour))}, installed, source, b.Identity, now, 0, ""},
		"two source releases: the first has its own":  {[]releasetrust.BridgeStatement{transition(a, c, installed), transition(b, c, installed)}, installed, source, c.Identity, now, 1, installed},
		"two source releases: the second has its own": {[]releasetrust.BridgeStatement{transition(a, c, installed), transition(b, c, installed)}, installed, sourceB, c.Identity, now, 1, installed},
		"transition from another root":                {[]releasetrust.BridgeStatement{transition(a, b, other)}, installed, source, b.Identity, now, 0, ""},
		"transition from another release":             {[]releasetrust.BridgeStatement{transition(b, c, installed)}, installed, source, c.Identity, now, 0, ""},
		"expired transition":                          {[]releasetrust.BridgeStatement{transition(a, b, installed)}, installed, source, b.Identity, now.Add(time.Hour), 0, ""},
		"restart of the installed release":            {[]releasetrust.BridgeStatement{transition(a, b, installed)}, installed, source, a.Identity, now, 0, ""},
		"own root: the ordinary edge wins":            {[]releasetrust.BridgeStatement{transition(a, b, installed)}, "", source, b.Identity, now, 1, ""},
		"own root: a transition ahead is no edge":     {[]releasetrust.BridgeStatement{transition(b, c, installed)}, "", source, c.Identity, now, 2, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f.Catalog.Bridges = []releaseidentity.Digest{}
			materials := []releasetrust.BridgeMaterial{}
			for _, s := range x.statements {
				materials = append(materials, f.AddBridge(t, s))
			}
			snapshot := f.Snapshot(t)
			root := x.root
			if root == "" {
				root = snapshot.RootDigest()
			}
			plan, err := upgradecompat.PlanRouteFromRoot(snapshot, root, x.source, x.target, nodes(t, snapshot, a, b, c), verifyBridges(t, snapshot, materials...), x.now, nil)
			if x.wantSteps == 0 {
				if !errors.Is(err, upgradecompat.ErrRootTransition) || plan.Valid() {
					t.Fatalf("want a root transition refusal, got %v", err)
				}
				return
			}
			if err != nil || len(plan.Steps()) != x.wantSteps || plan.SourceRoot() != x.wantRoot || plan.RequiresOperatorAttestation() != (x.wantRoot != "") {
				t.Fatalf("want %d steps from root %q, got %d from %q: %v", x.wantSteps, x.wantRoot, len(plan.Steps()), plan.SourceRoot(), err)
			}
		})
	}

	// Without an ordinary edge an installation under the snapshot's own root has no route: a
	// transition is not a second kind of bridge for it.
	f.Catalog.Bridges = []releaseidentity.Digest{}
	d := add(t, f, 4, m)
	material := f.AddBridge(t, transition(c, d, installed))
	snapshot := f.Snapshot(t)
	fromC := source
	fromC.Identity.Release = c.Identity
	if plan, err := upgradecompat.PlanRouteFromRoot(snapshot, snapshot.RootDigest(), fromC, d.Identity, nodes(t, snapshot, c, d), verifyBridges(t, snapshot, material), now, nil); err == nil || errors.Is(err, upgradecompat.ErrRootTransition) || plan.Valid() {
		t.Fatalf("a root transition routed an installation that already has the root: %v", err)
	}
	if _, err := upgradecompat.PlanRouteFromRoot(snapshot, "", fromC, d.Identity, nil, nil, now, nil); err == nil {
		t.Fatal("an unknown installed root must be refused")
	}
}
