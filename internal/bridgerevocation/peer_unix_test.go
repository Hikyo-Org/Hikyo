//go:build unix

package bridgerevocation_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// peerPair is the service's checker and root's, which reads the service's folder too.
func peerPair(t *testing.T, fetcher bridgerevocation.Fetcher) (service, root bridgerevocation.Checker) {
	t.Helper()
	clock := func() time.Time { return testNow }
	service = bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: fetcher, Directory: t.TempDir(), Now: clock}
	root = bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: fetcher, Directory: t.TempDir(), Now: clock,
		Peer: &bridgerevocation.Peer{Directory: service.Directory, UID: os.Geteuid(), Owner: "hikyo:hikyo"}}
	return service, root
}

// contents is every file of a folder and its bytes.
func contents(t *testing.T, directory string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	all := map[string][]byte{}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		all[entry.Name()] = raw
	}
	return all
}

func sameContents(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for name, raw := range a {
		if !bytes.Equal(raw, b[name]) {
			return false
		}
	}
	return true
}

// Root refuses where the service's own check would refuse, and only there. It reads the service's
// folder and never writes it.
func TestRootReadsTheServicesFolderAndRefusesOnlyWhereTheServiceWould(t *testing.T) {
	f := testfixture.New(t)
	snapshot := f.Snapshot(t)
	bridge := releaseidentity.Hash([]byte("bridge"))
	fetcher := &scripted{}
	service, root := peerPair(t, fetcher)
	fetcher.list, fetcher.signature = signedList(t, f, 3, bridge)
	if _, err := service.Check(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	before := contents(t, service.Directory)
	if result, err := root.Check(t.Context(), snapshot); err != nil || !slices.Contains(result.Revoked, bridge) {
		t.Fatalf("the service's own list: %+v %v", result, err)
	}
	fetcher.list, fetcher.signature = signedList(t, f, 4)
	if _, err := root.Check(t.Context(), snapshot); err != nil {
		t.Fatalf("a newer list: %v", err)
	}
	for name, list := range map[string][2][]byte{
		"rollback":     pair(signedList(t, f, 2)),
		"equivocation": pair(signedListAt(t, f, testNow.Add(-2*time.Hour), 3, bridge)),
	} {
		fetcher.list, fetcher.signature = list[0], list[1]
		fresh := bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: fetcher, Directory: t.TempDir(), Now: root.Now, Peer: root.Peer}
		if _, err := fresh.Check(t.Context(), snapshot); err == nil || !strings.Contains(err.Error(), "would refuse after the service stops") || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Offline, the service applies its own stored list, so root applies it too.
	fetcher.err = bridgerevocation.ErrUnreachable
	if result, err := root.Check(t.Context(), snapshot); err != nil || result.Sequence != 4 || !slices.Contains(result.Revoked, bridge) {
		t.Fatalf("offline: %+v %v", result, err)
	}
	if after := contents(t, service.Directory); !sameContents(before, after) {
		t.Fatalf("root changed the service's folder: %q", after)
	}
}

func pair(list, signature []byte) [2][]byte { return [2][]byte{list, signature} }

// Unusable stored state that the service's own check would replace with the served list does not
// refuse. State it could not replace does.
func TestRootAcceptsWhatTheServiceWouldRepair(t *testing.T) {
	f := testfixture.New(t)
	snapshot := f.Snapshot(t)
	fetcher := &scripted{}
	service, root := peerPair(t, fetcher)
	fetcher.list, fetcher.signature = signedList(t, f, 3)
	if _, err := service.Check(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(service.Directory, "bridge-revocations-store.json"), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	for sequence, accepted := range map[int64]bool{2: false, 3: true, 4: true} {
		fetcher.list, fetcher.signature = signedList(t, f, sequence)
		fresh := bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: fetcher, Directory: t.TempDir(), Now: root.Now, Peer: root.Peer}
		if _, err := fresh.Check(t.Context(), snapshot); (err == nil) != accepted {
			t.Errorf("list %d over the service's floor 3: %v", sequence, err)
		}
	}
	fetcher.list, fetcher.signature = signedListAt(t, f, testNow.Add(-2*time.Hour), 3)
	fresh := bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: fetcher, Directory: t.TempDir(), Now: root.Now, Peer: root.Peer}
	if _, err := fresh.Check(t.Context(), snapshot); err == nil || !strings.Contains(err.Error(), "equivocation") {
		t.Errorf("another list at the service's floor: %v", err)
	}
	if err := os.WriteFile(filepath.Join(service.Directory, "bridge-revocations-floor.json"), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	fetcher.list, fetcher.signature = signedList(t, f, 5)
	fresh.Directory = t.TempDir()
	if _, err := fresh.Check(t.Context(), snapshot); err == nil || !strings.Contains(err.Error(), "would refuse after the service stops") {
		t.Errorf("a floor the service cannot read: %v", err)
	}
	fetcher.err = bridgerevocation.ErrUnreachable
	if _, err := root.Check(t.Context(), snapshot); err == nil || !strings.Contains(err.Error(), "would refuse after the service stops") {
		t.Fatalf("offline, nothing replaces the service's unusable state: %v", err)
	}
}

// What the service user may plant in its folder never makes root follow a link, wait on a pipe,
// read without bound or create a file.
func TestRootReadsNoLinkNoPipeAndNoOversizedFileInTheServicesFolder(t *testing.T) {
	f := testfixture.New(t)
	snapshot := f.Snapshot(t)
	elsewhere := t.TempDir()
	good := filepath.Join(elsewhere, "store")
	for name, plant := range map[string]func(directory string) error{
		"store link": func(directory string) error {
			return os.Symlink(good, filepath.Join(directory, "bridge-revocations-store.json"))
		},
		"floor link": func(directory string) error {
			return os.Symlink(good, filepath.Join(directory, "bridge-revocations-floor.json"))
		},
		"lock link": func(directory string) error {
			if err := os.Remove(filepath.Join(directory, ".bridge-revocations.lock")); err != nil {
				return err
			}
			return os.Symlink(filepath.Join(elsewhere, "made-by-root"), filepath.Join(directory, ".bridge-revocations.lock"))
		},
		"store pipe": func(directory string) error {
			return syscall.Mkfifo(filepath.Join(directory, "bridge-revocations-store.json"), 0o600)
		},
		"floor directory": func(directory string) error {
			return os.Mkdir(filepath.Join(directory, "bridge-revocations-floor.json"), 0o700)
		},
		"oversized store": func(directory string) error {
			return os.WriteFile(filepath.Join(directory, "bridge-revocations-store.json"), bytes.Repeat([]byte(" "), 1<<20+1), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			fetcher := &scripted{}
			fetcher.list, fetcher.signature = signedList(t, f, 1)
			service, root := peerPair(t, fetcher)
			if _, err := service.Check(t.Context(), snapshot); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(service.Directory, "bridge-revocations-store.json"), good); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(service.Directory, "bridge-revocations-floor.json")); err != nil {
				t.Fatal(err)
			}
			if err := plant(service.Directory); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := root.Check(t.Context(), snapshot)
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "would refuse after the service stops") {
					t.Errorf("accepted: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("root waits on the service's folder")
			}
			if _, err := os.Lstat(filepath.Join(elsewhere, "made-by-root")); err == nil {
				t.Error("root created a file through the planted link")
			}
		})
	}
}

// A service folder that its user does not own is refused.
func TestRootRefusesAServiceFolderOfAnotherUser(t *testing.T) {
	f := testfixture.New(t)
	fetcher := &scripted{}
	fetcher.list, fetcher.signature = signedList(t, f, 1)
	_, root := peerPair(t, fetcher)
	root.Peer.UID = os.Geteuid() + 1
	if _, err := root.Check(t.Context(), f.Snapshot(t)); err == nil || !strings.Contains(err.Error(), "is not a folder owned by hikyo:hikyo") {
		t.Fatalf("%v", err)
	}
	// A link in place of the folder is not the folder, even to one the service user owns.
	root.Peer.UID = os.Geteuid()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root.Peer.Directory, link); err != nil {
		t.Fatal(err)
	}
	root.Peer.Directory = link
	if _, err := root.Check(t.Context(), f.Snapshot(t)); err == nil || !strings.Contains(err.Error(), "is not a folder owned by hikyo:hikyo") {
		t.Fatalf("a link to the folder: %v", err)
	}
}
