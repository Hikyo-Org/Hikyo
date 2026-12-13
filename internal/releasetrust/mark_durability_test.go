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

// An unreadable parent may hold the new directory entry and cannot be synced by
// itself, so everything is flushed. Any other failure fails the record.
func TestRecordInstallFlushesFilesystemsForAnUnreadableAncestor(t *testing.T) {
	previous, previousAll := syncDirectory, syncFilesystems
	t.Cleanup(func() { syncDirectory, syncFilesystems = previous, previousAll })
	policy, err := LoadReleasePolicy(ReleaseTrustSettings{Mode: ReleaseTrustStrict})
	if err != nil {
		t.Fatal(err)
	}
	failed := errors.New("I/O error")
	for name, test := range map[string]struct {
		directory, all, want error
		flushed              bool
	}{
		"unreadable":         {directory: fs.ErrPermission, flushed: true},
		"flush fails":        {directory: fs.ErrPermission, all: failed, want: failed, flushed: true},
		"other sync failure": {directory: failed, want: failed},
	} {
		t.Run(name, func(t *testing.T) {
			flushed := false
			syncDirectory = func(string) error { return test.directory }
			syncFilesystems = func() error { flushed = true; return test.all }
			state := filepath.Join(t.TempDir(), "release-trust.json")
			err := policy.RecordInstall(ReleaseMark{Sequence: 1, Manifest: releaseidentity.Hash(nil)}, state)
			if !errors.Is(err, test.want) || flushed != test.flushed {
				t.Fatalf("error = %v, flushed = %t", err, flushed)
			}
		})
	}
}
