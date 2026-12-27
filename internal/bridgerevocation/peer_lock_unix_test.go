//go:build unix

package bridgerevocation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// peerLists returns the store and floor the service saves for lists 1 and 2.
func peerLists(t *testing.T) (releasetrust.Snapshot, map[int64]map[string][]byte) {
	t.Helper()
	f := testfixture.New(t)
	snapshot := f.Snapshot(t)
	files := map[int64]map[string][]byte{}
	for _, sequence := range []int64{1, 2} {
		raw := testfixture.JSON(t, releasetrust.RevocationList{Schema: releasetrust.RevocationSchema, Sequence: sequence, IssuedAt: tornNow.Add(-time.Hour).Format(time.RFC3339), TrustRootSHA256: releaseidentity.Hash(f.Pinned.Root)})
		directory := t.TempDir()
		accept := Checker{Mode: Online, Directory: directory, Now: func() time.Time { return tornNow }, Fetcher: listFetcher{list: raw, signature: testfixture.Sign(t, f.RecoverySigner, raw)}}
		if _, err := accept.Check(t.Context(), snapshot); err != nil {
			t.Fatal(err)
		}
		files[sequence] = map[string][]byte{}
		for _, name := range []string{storeFile, floorFile} {
			saved, err := os.ReadFile(filepath.Join(directory, name))
			if err != nil {
				t.Fatal(err)
			}
			files[sequence][name] = saved
		}
	}
	return snapshot, files
}

// tornPeer is a service folder in the middle of the save of list 2: floor raised, store not yet.
func tornPeer(t *testing.T, files map[int64]map[string][]byte) Peer {
	t.Helper()
	directory := t.TempDir()
	place(t, filepath.Join(directory, storeFile), files[1][storeFile])
	place(t, filepath.Join(directory, floorFile), files[2][floorFile])
	place(t, filepath.Join(directory, lockFile), nil)
	return Peer{Directory: directory, UID: os.Geteuid(), Owner: "hikyo:hikyo"}
}

func checkPeer(t *testing.T, peer Peer, snapshot releasetrust.Snapshot) error {
	t.Helper()
	_, err := peer.check(snapshot, releasetrust.VerifiedRevocations{}, Result{Outcome: Unreachable})
	return err
}

// A writer that only finishes after two reads would both have happened does not make root
// refuse: root waits for the writer's lock. The lock file keeps its owner and mode.
func TestPeerWaitsForTheServiceSaveBeforeItReads(t *testing.T) {
	snapshot, files := peerLists(t)
	peer := tornPeer(t, files)
	lockPath := filepath.Join(peer.Directory, lockFile)
	if err := os.Chmod(lockPath, 0o400); err != nil {
		t.Fatal(err)
	}
	release, err := (Checker{Directory: peer.Directory}).lock()
	if err != nil {
		t.Fatal(err)
	}
	floorReads := 0
	bothRead := make(chan struct{})
	peer.readFile = func(p Peer, path string) ([]byte, error) {
		raw, err := p.read(path)
		if filepath.Base(path) == floorFile {
			if floorReads++; floorReads == 2 {
				close(bothRead)
			}
		}
		return raw, err
	}
	finished := make(chan error, 1)
	go func() {
		// Without the lock both reads happen at once; with it, none until the release.
		select {
		case <-bothRead:
		case <-time.After(500 * time.Millisecond):
		}
		err := os.WriteFile(filepath.Join(peer.Directory, storeFile), files[2][storeFile], 0o600)
		select {
		case <-bothRead:
			// The reader did not wait, so this save came too late for it.
		default:
			release()
		}
		finished <- err
	}()
	checkErr := checkPeer(t, peer, snapshot)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if checkErr != nil {
		t.Fatalf("a read during the service's save refused: %v", checkErr)
	}
	info, err := os.Stat(lockPath)
	if err != nil || info.Mode().Perm() != 0o400 {
		t.Fatalf("lock mode changed: %v %v", info, err)
	}
}

func TestPeerRefusalsAroundTheLock(t *testing.T) {
	snapshot, files := peerLists(t)
	const torn, unread = "would refuse after the service stops", "cannot be read consistently"
	refused := func(t *testing.T, peer Peer, lead, want string) {
		t.Helper()
		err := checkPeer(t, peer, snapshot)
		if err == nil || !strings.Contains(err.Error(), lead) || !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %v, want %q", err, want)
		}
	}
	// An interrupted write leaves the pair torn with no writer: still refused.
	t.Run("torn with a free lock", func(t *testing.T) {
		refused(t, tornPeer(t, files), torn, "floor")
	})
	t.Run("lock held past the wait", func(t *testing.T) {
		peer := tornPeer(t, files)
		peer.lockWait = 50 * time.Millisecond
		release, err := (Checker{Directory: peer.Directory}).lock()
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		refused(t, peer, unread, "stayed locked")
	})
	t.Run("lock that cannot be opened", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root opens any file")
		}
		peer := tornPeer(t, files)
		if err := os.Chmod(filepath.Join(peer.Directory, lockFile), 0); err != nil {
			t.Fatal(err)
		}
		if _, err := peer.lock(); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("lock = %v", err)
		}
	})
	t.Run("lock held after a repair", func(t *testing.T) {
		err := (Peer{Directory: "/peer"}).refuse([]string{"/peer/floor"}, errPeerLock)
		for _, want := range []string{unread, "changes nothing else", "handed /peer/floor"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%v lacks %q", err, want)
			}
		}
	})
	t.Run("no lock file is made", func(t *testing.T) {
		peer := tornPeer(t, files)
		path := filepath.Join(peer.Directory, lockFile)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		refused(t, peer, torn, "floor")
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("root made a lock file in the service's folder: %v", err)
		}
	})
}
