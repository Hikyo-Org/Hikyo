package upgradecompat_test

import (
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

func saved(t *testing.T, plan upgradecompat.Plan) *upgradecompat.SavedRoute {
	t.Helper()
	raw, err := plan.Saved()
	if err != nil {
		t.Fatal(err)
	}
	route, err := upgradecompat.ParseSavedRoute(raw)
	if err != nil {
		t.Fatal(err)
	}
	return route
}

// layered builds a, then layers of two releases each fully connected to the previous layer, then
// the target. toTarget connects the last layer to the target. direct adds the edge from a, last.
func layered(t *testing.T, f *testfixture.Fixture, layers int, toTarget, direct bool) (a, target testfixture.SignedRelease, all []testfixture.SignedRelease) {
	m := manifest(releaseidentity.SQLite, 1)
	a = add(t, f, 1, m)
	all = []testfixture.SignedRelease{a}
	previous, sequence := all, 2
	for range layers {
		layer := []testfixture.SignedRelease{}
		for range 2 {
			sources := []upgradecompat.SourceEdge{}
			for _, p := range previous {
				sources = append(sources, edge(p, m))
			}
			layer = append(layer, add(t, f, sequence, m, sources...))
			sequence++
		}
		all = append(all, layer...)
		previous = layer
	}
	sources := []upgradecompat.SourceEdge{}
	if toTarget {
		for _, p := range previous {
			sources = append(sources, edge(p, m))
		}
	}
	if direct {
		sources = append(sources, edge(a, m))
	}
	target = add(t, f, sequence, m, sources...)
	return a, target, append(all, target)
}

func installed(a testfixture.SignedRelease) upgradecompat.InstalledSource {
	m := manifest(releaseidentity.SQLite, 1)
	return upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: catalog(m)}
}

// More completed paths than the search examines come before the admitted direct route (item 15),
// so only the saved route finds it. Without one the search keeps its bound.
func TestSavedRouteFindsTheAdmittedRouteBeyondTheSearchBound(t *testing.T) {
	f := testfixture.New(t)
	a, target, all := layered(t, f, 15, true, true)
	snapshot := f.Snapshot(t)
	ns := nodes(t, snapshot, all...)
	admitted, err := upgradecompat.PlanRoute(snapshot, installed(a), target.Identity, ns, nil)
	if err != nil || len(admitted.Steps()) != 1 {
		t.Fatalf("admission: %d %v", len(admitted.Steps()), err)
	}
	match := func(hint *upgradecompat.SavedRoute) (upgradecompat.Plan, error) {
		return upgradecompat.PlanRouteMatching(snapshot, installed(a), target.Identity, ns, nil, time.Now(), nil, admitted.Digest(), hint)
	}
	if plan, err := match(saved(t, admitted)); err != nil || plan.Digest() != admitted.Digest() || len(plan.Steps()) != 1 {
		t.Fatalf("with the saved route: %v", err)
	}
	if _, err := match(nil); err == nil || !strings.Contains(err.Error(), "exceeds its path bound") {
		t.Fatalf("without a saved route the search bound stays: %v", err)
	}
}

// The search walks every dead end (item 14). With 26 layers that is 2^26 of them, which no test
// timeout survives; the saved route walks one step.
func TestSavedRouteSkipsTheDeadEndLayers(t *testing.T) {
	f := testfixture.New(t)
	a, target, all := layered(t, f, 26, false, true)
	snapshot := f.Snapshot(t)
	ns := nodes(t, snapshot, all...)
	admitted, err := upgradecompat.PlanRoute(snapshot, installed(a), target.Identity, ns, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := upgradecompat.PlanRouteMatching(snapshot, installed(a), target.Identity, ns, nil, time.Now(), nil, admitted.Digest(), saved(t, admitted))
	if err != nil || plan.Digest() != admitted.Digest() {
		t.Fatalf("with the saved route: %v", err)
	}
}

// Two bridges on one pair are two edges, and the saved route says which one. The search cannot
// reach either of them here, so the plan comes from the saved route.
func TestSavedRoutePicksItsOwnBridgeOfAPair(t *testing.T) {
	f := testfixture.New(t)
	m := manifest(releaseidentity.SQLite, 1)
	a, target, all := layered(t, f, 15, true, false)
	now := time.Now().UTC().Truncate(time.Second)
	x := f.AddBridge(t, maintenanceBridge(f, a, target, m, now.Add(24*time.Hour)))
	y := f.AddBridge(t, maintenanceBridge(f, a, target, m, now.Add(48*time.Hour)))
	snapshot := f.Snapshot(t)
	ns, bridges := nodes(t, snapshot, all...), verifyBridges(t, snapshot, x, y)
	admit := func(other int) upgradecompat.Plan {
		plan, err := upgradecompat.PlanRouteAt(snapshot, installed(a), target.Identity, ns, bridges, now, []releaseidentity.Digest{bridges[other].Digest()})
		if err != nil || len(plan.BridgeDigests()) != 1 || plan.BridgeDigests()[0] != bridges[1-other].Digest() {
			t.Fatalf("admission: %v %v", plan.BridgeDigests(), err)
		}
		return plan
	}
	viaX, viaY := admit(1), admit(0)
	match := func(want upgradecompat.Plan, hint *upgradecompat.SavedRoute, revoked ...releaseidentity.Digest) (upgradecompat.Plan, error) {
		return upgradecompat.PlanRouteMatching(snapshot, installed(a), target.Identity, ns, bridges, now, revoked, want.Digest(), hint)
	}
	for name, want := range map[string]upgradecompat.Plan{"x": viaX, "y": viaY} {
		if plan, err := match(want, saved(t, want)); err != nil || plan.Digest() != want.Digest() {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := match(want, saved(t, want), want.BridgeDigests()[0]); err == nil {
			t.Errorf("%s: a revoked bridge was followed", name)
		}
	}
	wrong := saved(t, viaX)
	wrong.Steps[0].Bridge = bridges[1].Digest()
	if _, err := match(viaX, wrong); err == nil {
		t.Error("a saved route naming the other bridge was followed")
	}
}

// A hint that is wrong in any way changes nothing: the search still returns the admitted route,
// and never the route the hint names.
func TestWrongSavedRouteFallsBackToTheSearch(t *testing.T) {
	f := testfixture.New(t)
	sqlite, postgres := manifest(releaseidentity.SQLite, 1), manifest(releaseidentity.Postgres, 1)
	a := bothEngines(t, f, 1, sqlite, postgres)
	b := bothEngines(t, f, 2, sqlite, postgres, edge(a, sqlite))
	c := bothEngines(t, f, 3, sqlite, postgres, edge(a, sqlite), edge(b, sqlite))
	d := bothEngines(t, f, 4, sqlite, postgres, edge(b, sqlite), edge(c, sqlite))
	otherEngine := f.AddBridge(t, maintenanceBridge(f, a, d, postgres, time.Now().Add(24*time.Hour)))
	snapshot := f.Snapshot(t)
	ns, bridges := nodes(t, snapshot, a, b, c, d), verifyBridges(t, snapshot, otherEngine)
	admitted, err := upgradecompat.PlanRoute(snapshot, installed(a), d.Identity, ns, bridges)
	if err != nil || len(admitted.Steps()) != 2 || admitted.Steps()[0].Target != b.Identity {
		t.Fatalf("admission: %v", err)
	}
	// The same graph without b: admission takes the other valid route.
	other, err := upgradecompat.PlanRoute(snapshot, installed(a), d.Identity, nodes(t, snapshot, a, c, d), bridges)
	if err != nil || len(other.Steps()) != 2 || other.Steps()[0].Target != c.Identity || other.Digest() == admitted.Digest() {
		t.Fatalf("other route: %v", err)
	}
	step := func(r testfixture.SignedRelease) upgradecompat.SavedStep {
		return upgradecompat.SavedStep{Target: r.Identity}
	}
	for name, change := range map[string]func(*upgradecompat.SavedRoute){
		"unchanged":                   func(*upgradecompat.SavedRoute) {},
		"another valid route":         func(s *upgradecompat.SavedRoute) { *s = *saved(t, other) },
		"another route, right digest": func(s *upgradecompat.SavedRoute) { s.Steps = saved(t, other).Steps },
		"right steps, another digest": func(s *upgradecompat.SavedRoute) { s.Route = other.Digest() },
		"another source":              func(s *upgradecompat.SavedRoute) { s.Source = releaseidentity.Source{Release: b.Identity} },
		"another target":              func(s *upgradecompat.SavedRoute) { s.Target = c.Identity },
		"steps swapped":               func(s *upgradecompat.SavedRoute) { s.Steps = []upgradecompat.SavedStep{step(d), step(b)} },
		"first step removed":          func(s *upgradecompat.SavedRoute) { s.Steps = s.Steps[1:] },
		"last step removed":           func(s *upgradecompat.SavedRoute) { s.Steps = s.Steps[:1] },
		"no steps":                    func(s *upgradecompat.SavedRoute) { s.Steps = nil },
		"a step too many":             func(s *upgradecompat.SavedRoute) { s.Steps = append(s.Steps, step(d)) },
		"a detour":                    func(s *upgradecompat.SavedRoute) { s.Steps = []upgradecompat.SavedStep{step(b), step(c), step(d)} },
		"a loop": func(s *upgradecompat.SavedRoute) {
			s.Steps = []upgradecompat.SavedStep{step(b), step(a), step(b), step(d)}
		},
		"a missing edge":               func(s *upgradecompat.SavedRoute) { s.Steps = []upgradecompat.SavedStep{step(d)} },
		"a bridge on an ordinary edge": func(s *upgradecompat.SavedRoute) { s.Steps[0].Bridge = releaseidentity.Hash([]byte("none")) },
		"the other engine's edge": func(s *upgradecompat.SavedRoute) {
			s.Steps = []upgradecompat.SavedStep{{Target: d.Identity, Bridge: bridges[0].Digest()}}
		},
	} {
		hint := saved(t, admitted)
		change(hint)
		plan, err := upgradecompat.PlanRouteMatching(snapshot, installed(a), d.Identity, ns, bridges, time.Now(), nil, admitted.Digest(), hint)
		if err != nil || plan.Digest() != admitted.Digest() {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := upgradecompat.PlanRouteMatching(snapshot, installed(a), d.Identity, ns, bridges, time.Now(), nil, releaseidentity.Hash([]byte("never admitted")), hint); !errors.Is(err, upgradecompat.ErrJournaledRoute) {
			t.Errorf("%s: a digest nothing admitted: %v", name, err)
		}
	}
	// The checks on the graph itself come first, with a good hint too.
	if _, err := upgradecompat.PlanRouteMatching(snapshot, installed(a), d.Identity, ns, []releasetrust.VerifiedBridge{{}}, time.Now(), nil, admitted.Digest(), saved(t, admitted)); err == nil {
		t.Error("an unverified bridge was accepted")
	}
}

func TestSavedRouteIsStrict(t *testing.T) {
	f := testfixture.New(t)
	m := manifest(releaseidentity.SQLite, 1)
	a := add(t, f, 1, m)
	b := add(t, f, 2, m, edge(a, m))
	snapshot := f.Snapshot(t)
	plan, err := upgradecompat.PlanRoute(snapshot, installed(a), b.Identity, nodes(t, snapshot, a, b), nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := plan.Saved()
	if err != nil {
		t.Fatal(err)
	}
	good := *saved(t, plan)
	if good.Route != plan.Digest() || good.Source != plan.Source() || good.Target != b.Identity || len(good.Steps) != 1 || good.Steps[0] != (upgradecompat.SavedStep{Target: b.Identity}) {
		t.Fatalf("saved: %+v", good)
	}
	restart, err := upgradecompat.PlanRoute(snapshot, installed(a), a.Identity, nodes(t, snapshot, a, b), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restart.Saved(); err == nil {
		t.Error("a route without steps was saved")
	}
	encode := func(change func(*upgradecompat.SavedRoute)) string {
		s := good
		s.Steps = append([]upgradecompat.SavedStep{}, good.Steps...)
		change(&s)
		out, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	for name, bad := range map[string]string{
		"empty":         "",
		"cut off":       string(raw[:len(raw)-2]),
		"unknown field": strings.Replace(string(raw), "{", `{"phase":"healthy",`, 1),
		"trailing":      string(raw) + "{}",
		"too large":     string(raw) + strings.Repeat(" ", upgradecompat.MaxSavedRouteBytes),
		"format":        encode(func(s *upgradecompat.SavedRoute) { s.Format += "2" }),
		"route":         encode(func(s *upgradecompat.SavedRoute) { s.Route = "x" }),
		"source":        encode(func(s *upgradecompat.SavedRoute) { s.Source = releaseidentity.Source{} }),
		"target":        encode(func(s *upgradecompat.SavedRoute) { s.Target = releaseidentity.Identity{} }),
		"no steps":      encode(func(s *upgradecompat.SavedRoute) { s.Steps = nil }),
		"33 steps": encode(func(s *upgradecompat.SavedRoute) {
			for len(s.Steps) <= upgradecompat.MaxHops {
				s.Steps = append(s.Steps, s.Steps[0])
			}
		}),
		"step target": encode(func(s *upgradecompat.SavedRoute) { s.Steps[0].Target.Version = "" }),
		"step bridge": encode(func(s *upgradecompat.SavedRoute) { s.Steps[0].Bridge = "x" }),
	} {
		if _, err := upgradecompat.ParseSavedRoute([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// 32 steps are still valid, so the bound above is what refuses 33.
	if _, err := upgradecompat.ParseSavedRoute([]byte(encode(func(s *upgradecompat.SavedRoute) {
		for len(s.Steps) < upgradecompat.MaxHops {
			s.Steps = append(s.Steps, s.Steps[0])
		}
	}))); err != nil {
		t.Errorf("32 steps: %v", err)
	}
}
