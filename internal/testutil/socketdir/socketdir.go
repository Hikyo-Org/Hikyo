// Package socketdir gives tests a directory short enough to hold a Unix socket.
package socketdir

import (
	"os"
	"path/filepath"
	"testing"
)

// New returns an owner-only directory under /tmp, symlinks resolved, removed
// with the test. It ignores TMPDIR (and so t.TempDir) on purpose: a long one
// pushes a socket path past sun_path's 104 bytes on macOS and bind fails.
func New(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "hks-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
