//go:build unix

package bridgerevocation

import (
	"os"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// A revocation folder of another user is refused before anything is created in it, with the
// check off and with an unreachable endpoint alike.
func TestARevocationFolderOfAnotherUserIsRefusedBeforeAnythingIsCreated(t *testing.T) {
	previous := effectiveUID
	effectiveUID = func() int { return os.Geteuid() + 1 }
	t.Cleanup(func() { effectiveUID = previous })
	snapshot := testfixture.New(t).Snapshot(t)
	for _, checker := range []Checker{{Mode: Off}, {Mode: Online, Fetcher: listFetcher{err: ErrUnreachable}}} {
		checker.Directory = t.TempDir()
		_, err := checker.Check(t.Context(), snapshot)
		entries, readErr := os.ReadDir(checker.Directory)
		if err == nil || !strings.Contains(err.Error(), "belongs to user ID") || readErr != nil || len(entries) != 0 {
			t.Errorf("%s: %v; the folder holds %v %v", checker.Mode, err, entries, readErr)
		}
	}
}
