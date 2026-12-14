package upgradecompat

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
)

// Signed releases cannot form a loop (an edge always raises the sequence), so this graph is made
// by hand: every release the route visits counts once, even when the digest is the wanted one.
func TestSavedRouteNeverVisitsAReleaseTwiceOrGuessesBetweenEdges(t *testing.T) {
	id := func(sequence uint64) releaseidentity.Identity { return releaseidentity.Identity{Sequence: sequence} }
	from := func(sequence uint64) releaseidentity.Source { return releaseidentity.Source{Release: id(sequence)} }
	source := InstalledSource{Identity: from(1)}
	adjacency := map[string][]Step{}
	for _, pair := range [][2]uint64{{1, 2}, {2, 1}, {2, 3}, {2, 4}, {3, 2}, {1, 5}, {1, 5}, {5, 4}, {4, 2}, {1, 6}, {6, 4}} {
		key := nodeKey(from(pair[0]))
		adjacency[key] = append(adjacency[key], Step{Source: from(pair[0]), Target: id(pair[1])})
	}
	for name, test := range map[string]struct {
		path []uint64
		want bool
	}{
		"direct":            {[]uint64{2, 4}, true},
		"longer":            {[]uint64{2, 3, 4}, false}, // no edge from 3 to 4
		"back to a release": {[]uint64{2, 3, 2, 4}, false},
		"back to source":    {[]uint64{2, 1, 6, 4}, false},
		"through target":    {[]uint64{2, 4, 2, 4}, false},
		"not at the target": {[]uint64{2, 3}, false},
		"two equal edges":   {[]uint64{5, 4}, false},
	} {
		steps, saved := []Step{}, SavedRoute{Source: source.Identity, Target: id(4)}
		at := source.Identity
		for _, next := range test.path {
			steps = append(steps, Step{Source: at, Target: id(next)})
			saved.Steps = append(saved.Steps, SavedStep{Target: id(next)})
			at = from(next)
		}
		plan, err := makePlan(releasetrust.Snapshot{}, source, id(4), steps)
		if err != nil {
			t.Fatal(err)
		}
		saved.Route = plan.Digest()
		followed, ok := saved.follow(releasetrust.Snapshot{}, source, id(4), adjacency, plan.Digest())
		if ok != test.want || (ok && followed.Digest() != plan.Digest()) {
			t.Errorf("%s: followed=%v", name, ok)
		}
	}
}
