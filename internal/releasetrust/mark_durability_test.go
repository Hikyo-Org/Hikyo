package releasetrust

import (
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
)

func TestRecordInstallSyncsTheStateDirectoryAncestors(t *testing.T) {
	previous := syncDirectory
	t.Cleanup(func() { syncDirectory = previous })
	var synced []string
	syncDirectory = func(path string) error {
		synced = append(synced, path)
		return nil
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	policy, err := LoadReleasePolicy(ReleaseTrustSettings{Mode: ReleaseTrustStrict})
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "new", "hikyo", "release-trust.json")
	unlock, err := policy.LockInstall(state)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unlock() }()
	if err := policy.RecordInstall(ReleaseMark{Sequence: 1, Manifest: releaseidentity.Hash(nil)}, state); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{filepath.Join(root, "new"), root} {
		if !slices.Contains(synced, want) {
			t.Fatalf("%s was not synced: %v", want, synced)
		}
	}
}

// An unreadable parent may hold the new directory entry.
func TestRecordInstallFailsWhenAnAncestorCannotBeSynced(t *testing.T) {
	previous := syncDirectory
	t.Cleanup(func() { syncDirectory = previous })
	syncDirectory = func(string) error { return fs.ErrPermission }
	policy, err := LoadReleasePolicy(ReleaseTrustSettings{Mode: ReleaseTrustStrict})
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "release-trust.json")
	if err := policy.RecordInstall(ReleaseMark{Sequence: 1, Manifest: releaseidentity.Hash(nil)}, state); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("record reported success: %v", err)
	}
}
