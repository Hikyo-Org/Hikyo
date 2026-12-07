package upgradecompat

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
)

func searchRelease(sequence uint64) releaseidentity.Identity {
	return releaseidentity.Identity{Sequence: sequence}
}

func searchSource(sequence uint64) releaseidentity.Source {
	return releaseidentity.Source{Release: searchRelease(sequence)}
}

// searchStep is an edge whose every optional field is set or left out by its sequences, so the
// digest test meets omitempty and null fields both ways.
func searchStep(from, to uint64) Step {
	manifest := releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{}}
	for i := range to % 4 {
		manifest.Entries = append(manifest.Entries, releaseidentity.Migration{Version: i + 1, SHA256: releaseidentity.Digest(strings.Repeat(fmt.Sprint(i), 64))})
	}
	step := Step{Source: searchSource(from), Target: searchRelease(to), Mode: Maintenance, SourceMigrations: manifest, TargetMigrations: manifest}
	if (from+to)%2 == 0 {
		step.BridgeSHA256 = releaseidentity.Digest(strings.Repeat(fmt.Sprint(to%10), 64))
		step.SourcePolicySHA256 = releaseidentity.Digest(strings.Repeat("e", 64))
	}
	if to%3 == 0 {
		step.Artifacts = []releasetrust.Artifact{}
	}
	return step
}

// layered links from to every release of the next layer, width wide, depth times, and the last
// layer to target. It returns the next free sequence.
func layered(adjacency map[string][]Step, from []uint64, sequence uint64, width, depth int, target uint64) uint64 {
	for range depth {
		layer := []uint64{}
		for range width {
			for _, f := range from {
				adjacency[nodeKey(searchSource(f))] = append(adjacency[nodeKey(searchSource(f))], searchStep(f, sequence))
			}
			layer = append(layer, sequence)
			sequence++
		}
		from = layer
	}
	if target != 0 {
		for _, f := range from {
			adjacency[nodeKey(searchSource(f))] = append(adjacency[nodeKey(searchSource(f))], searchStep(f, target))
		}
	}
	return sequence
}

// paths lists every simple path from at to target.
func paths(adjacency map[string][]Step, at releaseidentity.Source, target releaseidentity.Identity, steps []Step) [][]Step {
	all := [][]Step{}
	for _, step := range adjacency[nodeKey(at)] {
		path := append(slices.Clone(steps), step)
		if step.Target == target {
			all = append(all, path)
			continue
		}
		all = append(all, paths(adjacency, releaseidentity.Source{Release: step.Target}, target, path)...)
	}
	return all
}

// The search hashes each candidate without makePlan, so its digest must be makePlan's, byte for
// byte, for every route: first or later step, bridge or ordinary edge, parallel edges included.
func TestTheJournaledSearchHashesEveryRouteAsMakePlanDoes(t *testing.T) {
	source := InstalledSource{Identity: searchSource(1), Migrations: releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{}}}
	target := searchRelease(1000)
	adjacency := map[string][]Step{}
	layered(adjacency, []uint64{1}, 2, 3, 3, target.Sequence)
	// A parallel edge: a second bridge on one pair.
	twin := searchStep(1, 2)
	twin.BridgeSHA256 = releaseidentity.Digest(strings.Repeat("f", 64))
	adjacency[nodeKey(source.Identity)] = append(adjacency[nodeKey(source.Identity)], twin, searchStep(1, target.Sequence))
	all := paths(adjacency, source.Identity, target, []Step{})
	if len(all) != 3*3*3+3*3+1 {
		t.Fatalf("the fixture has %d routes", len(all))
	}
	for _, route := range all {
		plan, err := makePlan(releasetrust.Snapshot{}, source, target, route)
		if err != nil {
			t.Fatal(err)
		}
		found, _, err := searchJournaled(releasetrust.Snapshot{}, source, target, adjacency, plan.Digest())
		if err != nil || found.Digest() != plan.Digest() || len(found.Steps()) != len(route) {
			t.Fatalf("route of %d steps: %v", len(route), err)
		}
	}
}

// The layered graph of the gate's saved-route test: 2^15 routes, so the search stops at its
// bound. Each edge is encoded once however many routes share it; makePlan per route encoded
// every step of every route, about 20000 x 16 encodings.
func TestTheJournaledSearchEncodesEachEdgeOnce(t *testing.T) {
	source := InstalledSource{Identity: searchSource(1), Migrations: releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{}}}
	target := searchRelease(1000)
	adjacency := map[string][]Step{}
	layered(adjacency, []uint64{1}, 2, 2, 15, target.Sequence)
	edges := 0
	for _, steps := range adjacency {
		edges += len(steps)
	}
	_, work, err := searchJournaled(releasetrust.Snapshot{}, source, target, adjacency, releaseidentity.Digest(strings.Repeat("0", 64)))
	if err == nil || !strings.Contains(err.Error(), "exceeds its path bound") {
		t.Fatalf("the search must stop at its bound: %v", err)
	}
	if work.encodings > edges {
		t.Errorf("%d encodings for %d edges", work.encodings, edges)
	}
}

// Releases that cannot reach the target, such as ones newer than it, hold no route, so the search
// never enters them. Without that, their 2^14 paths would all be walked before the route.
func TestTheJournaledSearchSkipsReleasesThatCannotReachTheTarget(t *testing.T) {
	source := InstalledSource{Identity: searchSource(1), Migrations: releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{}}}
	target := searchRelease(2)
	adjacency := map[string][]Step{}
	layered(adjacency, []uint64{1}, 100, 2, 14, 0)
	adjacency[nodeKey(source.Identity)] = append(adjacency[nodeKey(source.Identity)], searchStep(1, target.Sequence))
	plan, err := makePlan(releasetrust.Snapshot{}, source, target, []Step{searchStep(1, target.Sequence)})
	if err != nil {
		t.Fatal(err)
	}
	found, work, err := searchJournaled(releasetrust.Snapshot{}, source, target, adjacency, plan.Digest())
	if err != nil || found.Digest() != plan.Digest() {
		t.Fatalf("the direct route: %v", err)
	}
	if work.expanded != 0 {
		t.Errorf("the search entered %d releases that cannot reach the target", work.expanded)
	}
}
