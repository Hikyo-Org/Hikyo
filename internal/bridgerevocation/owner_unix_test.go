//go:build unix

package bridgerevocation

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"golang.org/x/sys/unix"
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

// The read after inspect does not follow a link either where the folder itself was swapped for
// one, even to a folder of the service user, and reads nothing outside the folder.
func TestPeerReadRefusesAFolderSwappedForALink(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, storeFile), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "service")
	if err := os.Symlink(directory, link); err != nil {
		t.Fatal(err)
	}
	if _, err := (Peer{Directory: link, UID: os.Geteuid(), Owner: "hikyo:hikyo"}).read(filepath.Join(link, storeFile)); err == nil || !strings.Contains(err.Error(), "is not a folder owned by hikyo:hikyo") {
		t.Errorf("read through a link in place of the folder: %v", err)
	}
	peer := Peer{Directory: directory, UID: os.Geteuid(), Owner: "hikyo:hikyo"}
	if _, err := peer.read(filepath.Join(directory, storeFile)); err != nil {
		t.Errorf("the folder itself: %v", err)
	}
	if _, err := peer.read(filepath.Join(t.TempDir(), storeFile)); err == nil {
		t.Error("a file outside the folder was read")
	}
	if _, err := peer.read(filepath.Join(directory, floorFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing file is not os.ErrNotExist: %v", err)
	}
}

// read refuses on its own what inspect refuses, for a file swapped in between the two.
func TestPeerReadAloneRefusesALinkAPipeAForeignOrOversizedFile(t *testing.T) {
	directory := t.TempDir()
	path := func(name string) string { return filepath.Join(directory, name) }
	if err := os.WriteFile(path("good"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path("oversized"), make([]byte, maxStateFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path("good"), path("link")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path("pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	peer := Peer{Directory: directory, UID: os.Geteuid(), Owner: "hikyo:hikyo"}
	if raw, err := peer.read(path("good")); err != nil || string(raw) != "{}" {
		t.Fatalf("a good file: %q %v", raw, err)
	}
	for _, name := range []string{"oversized", "link", "pipe"} {
		if _, err := peer.read(path(name)); err == nil {
			t.Errorf("%s was read", name)
		}
	}
	peer.UID++
	if _, err := peer.read(path("good")); err == nil {
		t.Error("a file of another user was read")
	}
}

// lock refuses on its own what inspect refuses, for a file swapped in between the two, and
// never waits on a pipe.
func TestPeerLockAloneRefusesALinkAPipeAndAForeignFile(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, path string) error{
		"link": func(_ *testing.T, path string) error {
			if err := os.WriteFile(path+".target", nil, 0o600); err != nil {
				return err
			}
			return os.Symlink(path+".target", path)
		},
		"pipe": func(_ *testing.T, path string) error { return unix.Mkfifo(path, 0o600) },
		"foreign file, as root": func(t *testing.T, path string) error {
			if os.Geteuid() != 0 {
				t.Skip("needs root, to own a file in a folder of another user")
			}
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				return err
			}
			return os.Chown(path, 4242, 4242)
		},
	} {
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			if err := plant(t, filepath.Join(directory, lockFile)); err != nil {
				t.Fatal(err)
			}
			peer := Peer{Directory: directory, UID: os.Geteuid(), Owner: "hikyo:hikyo"}
			if release, err := peer.lock(); err == nil {
				release()
				t.Fatal("it was locked")
			}
		})
	}
}

// As root: a lock file of another user in the service folder is named with the command that
// hands it back. inspect refuses it before the lock is taken.
func TestPeerNamesAForeignLockFile(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root, to own a file in a folder of another user")
	}
	const service = 4242
	directory := t.TempDir()
	if err := os.Chown(directory, service, service); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(directory, lockFile)
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := Peer{Directory: directory, UID: service, Owner: "hikyo:hikyo"}.inspect()
	if err == nil || !strings.Contains(err.Error(), "chown -h hikyo:hikyo '"+lock+"'") {
		t.Fatalf("a lock file of root: %v", err)
	}
}

// As root: in a folder the service user owns, read alone refuses a file of another user. The
// folder check passes here, so only the file's own owner check can refuse it.
func TestPeerReadRefusesAForeignFileInTheServicesOwnFolder(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root, to own a file in a folder of another user")
	}
	const service = 4242
	directory := t.TempDir()
	if err := os.Chown(directory, service, service); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(directory, storeFile)
	if err := os.WriteFile(store, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	peer := Peer{Directory: directory, UID: service, Owner: "hikyo:hikyo"}
	if _, err := peer.read(store); err == nil || err.Error() != store+" must be a regular file of hikyo:hikyo" {
		t.Fatalf("a store of root in the service's folder: %v", err)
	}
	if err := os.Chown(store, service, service); err != nil {
		t.Fatal(err)
	}
	if raw, err := peer.read(store); err != nil || string(raw) != "{}" {
		t.Fatalf("the same store of the service user: %q %v", raw, err)
	}
}

// As root, which can read any mode: a store or floor its owner cannot read and write, and a
// folder its owner cannot read, write and search, are refused with read-only steps, and a repair
// changes nothing in such a folder. The usual 0600 files in a 0700 folder pass.
func TestPeerRefusesModesTheServiceUserCannotUse(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root, to see what a mode hides from the service user but not from root")
	}
	const service = 4242
	directory := t.TempDir()
	if err := os.Chown(directory, service, service); err != nil {
		t.Fatal(err)
	}
	peer := Peer{Directory: directory, UID: service, Owner: "hikyo:hikyo"}
	for _, name := range []string{storeFile, floorFile} {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(path, service, service); err != nil {
			t.Fatal(err)
		}
	}
	if err := peer.inspect(); err != nil {
		t.Fatalf("the usual files: %v", err)
	}
	store := filepath.Join(directory, storeFile)
	for _, mode := range []os.FileMode{0, 0o200, 0o400} {
		if err := os.Chmod(store, mode); err != nil {
			t.Fatal(err)
		}
		err := peer.inspect()
		if err == nil || !strings.Contains(err.Error(), "without owner read and write permission, so not as the service saves it (mode 0600, through a new file renamed in its folder): "+store) || !strings.Contains(err.Error(), "ls -lnd -- '"+store+"'") || strings.Contains(err.Error(), "chmod") {
			t.Fatalf("a store of mode %o: %v", mode, err)
		}
	}
	if err := os.Chmod(store, 0o600); err != nil {
		t.Fatal(err)
	}
	// The service opens its lock for reading: a lock without owner read is refused, 0640 and 0440 pass.
	serviceLock := filepath.Join(directory, lockFile)
	if err := os.WriteFile(serviceLock, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(serviceLock, service, service); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0, 0o200, 0o640, 0o440} {
		if err := os.Chmod(serviceLock, mode); err != nil {
			t.Fatal(err)
		}
		err := peer.inspect()
		if mode&0o400 != 0 {
			if err != nil {
				t.Fatalf("a lock of mode %o: %v", mode, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "a lock without owner read permission, so the service could not open it: "+serviceLock) || !strings.Contains(err.Error(), "ls -lnd -- '"+serviceLock+"'") || strings.Contains(err.Error(), "chmod") {
			t.Fatalf("a lock of mode %o: %v", mode, err)
		}
	}
	if err := os.Remove(serviceLock); err != nil {
		t.Fatal(err)
	}
	// Root's own lock, which a repair would hand over, stays as it is in a folder the service cannot write.
	lock := filepath.Join(directory, lockFile)
	if err := os.WriteFile(lock, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lock, 0o640); err != nil { // the umask can narrow the mode WriteFile gives
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0o500); err != nil {
		t.Fatal(err)
	}
	peer.Repair = func(_ []string, handOver func() ([]string, error)) error { _, err := handOver(); return err }
	changed, err := peer.repair()
	if err != nil || len(changed) != 0 {
		t.Fatalf("a repair in a folder the service cannot write: %v %v", changed, err)
	}
	// The service opens its folder to read when it syncs a save, so 0300 is refused too.
	for _, mode := range []os.FileMode{0o300, 0o500, 0o100, 0o200, 0o600} {
		if err := os.Chmod(directory, mode); err != nil {
			t.Fatal(err)
		}
		if err := peer.inspect(); err == nil || !strings.Contains(err.Error(), directory+" has no owner read, write and search permission") || strings.Contains(err.Error(), "chmod") {
			t.Fatalf("a folder of mode %o: %v", mode, err)
		}
	}
	var stat unix.Stat_t
	if err := unix.Lstat(lock, &stat); err != nil || stat.Uid != 0 || stat.Mode&0o777 != 0o640 {
		t.Fatalf("the lock changed: %+v %v", stat, err)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if changed, err := peer.repair(); err != nil || len(changed) != 1 || peer.inspect() != nil {
		t.Fatalf("a repair in the usual folder: %v %v", changed, err)
	}
}

// Every file in the peer folder is opened relative to the descriptor folder() checked, never by
// path: a swap between that check and a path open (mutant r05) has no seam a test can act at.
func TestPeerOpensFilesOnlyThroughItsCheckedFolder(t *testing.T) {
	src, err := os.ReadFile("owner_unix.go")
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("no source tree: a compiled test binary run as root (test-host-upgrade.sh); go test in the package checks it")
	}
	if err != nil {
		t.Fatal(err)
	}
	code := string(src)
	for _, call := range []string{"os.Open(", "os.OpenFile(", "os.ReadFile(", "os.Lstat(", "os.Stat("} {
		if strings.Contains(code, call) {
			t.Errorf("owner_unix.go calls %s, which resolves the path again", call)
		}
	}
	if n := strings.Count(code, "unix.Open("); n != 1 {
		t.Fatalf("owner_unix.go has %d unix.Open calls; only folder() may open by path", n)
	}
	start := strings.Index(code, "func (p Peer) folder() (int, error) {")
	if start < 0 {
		t.Fatal("folder() not found")
	}
	end := strings.Index(code[start+1:], "\nfunc ")
	if end < 0 || !strings.Contains(code[start:start+1+end], "unix.Open(") {
		t.Fatal("the one unix.Open call is not in folder()")
	}
}
