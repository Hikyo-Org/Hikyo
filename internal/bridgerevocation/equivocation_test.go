package bridgerevocation_test

import (
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// Two runs that both read an empty store and fetch different lists for the same sequence
// race to store them: the first wins and the second must refuse, not return its own list
// as if it were the stored one.
func TestConcurrentChecksFetchingDifferentListsAtOneSequenceRefuseTheSecond(t *testing.T) {
	f := testfixture.New(t)
	snapshot := f.Snapshot(t)
	bridge := releaseidentity.Hash([]byte("bridge"))
	for round := range 10 {
		lists := [][2][]byte{}
		for _, revoked := range [][]releaseidentity.Digest{nil, {bridge}} {
			list, signature := signedList(t, f, 5, revoked...)
			lists = append(lists, [2][]byte{list, signature})
		}
		var refused int
		for _, err := range raceChecks(t, snapshot, t.TempDir(), lists...) {
			if err != nil {
				if !strings.Contains(err.Error(), "equivocation") {
					t.Fatalf("round %d: unexpected error %v", round, err)
				}
				refused++
			}
		}
		if refused != 1 {
			t.Fatalf("round %d: exactly one of two conflicting lists at one sequence must be refused, got %d", round, refused)
		}
	}
}
