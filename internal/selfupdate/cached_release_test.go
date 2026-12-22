package selfupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/gofrs/flock"
)

func TestVerifyCachedReleaseDerivesPayloadAuthorityOffline(t *testing.T) {
	for _, stable := range []bool{false, true} {
		t.Run(map[bool]string{false: "nightly", true: "stable"}[stable], func(t *testing.T) {
			installer, status, _, _, _, responses := preparedNightlyFixture(t, nil)
			if stable {
				installer, status, _, _, _, responses = preparedStableFixture(t)
			}
			prepared, err := installer.PrepareRelease(t.Context(), status)
			if err != nil {
				t.Fatal(err)
			}
			// Removing every HTTP response proves this is an offline path.
			clear(responses)
			altered := prepared
			altered.BinaryPath = filepath.Join(t.TempDir(), "unsigned-executable")
			altered.BinarySHA256 = releaseidentity.Hash([]byte("unsigned executable"))
			verified, err := installer.VerifyCachedRelease(t.Context(), altered, releaseidentity.SnapshotFloor{})
			if err != nil {
				t.Fatal(err)
			}
			if verified.BinaryPath != prepared.BinaryPath || verified.BinarySHA256 != prepared.BinarySHA256 || verified.Identity != prepared.Identity {
				t.Fatal("unsigned cached descriptor became executable authority")
			}
			archive := filepath.Join(prepared.Directory, mustArchiveName(t, prepared.Identity.Version))
			if err := os.WriteFile(archive, []byte("tampered cached archive"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := installer.VerifyCachedRelease(t.Context(), altered, releaseidentity.SnapshotFloor{}); err == nil {
				t.Fatal("accepted corrupted signed archive")
			}
		})
	}
}

func TestVerifyCachedReleaseRefusesChangedExtractedExecutable(t *testing.T) {
	installer, status, _, _, _, _ := preparedStableFixture(t)
	prepared, err := installer.PrepareRelease(t.Context(), status)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prepared.BinaryPath, []byte("changed executable"), 0700); err != nil {
		t.Fatal(err)
	}
	prepared.BinarySHA256 = releaseidentity.Hash([]byte("changed executable"))
	if _, err := installer.VerifyCachedRelease(t.Context(), prepared, releaseidentity.SnapshotFloor{}); err == nil {
		t.Fatal("accepted matching unsigned digest for changed executable")
	}
}

// Cleanup removes unfinished executables under the trust lock, so every writer
// of one has to hold it.
func TestVerifyCachedReleaseExtractsUnderTheTrustLock(t *testing.T) {
	installer, status, _, _, _, _ := preparedStableFixture(t)
	prepared, err := installer.PrepareRelease(t.Context(), status)
	if err != nil {
		t.Fatal(err)
	}
	lock := flock.New(filepath.Join(installer.config.StateDir, "nightly-trust.lock"))
	if err := lock.Lock(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Unlock() })
	if _, err := installer.VerifyCachedRelease(t.Context(), prepared, releaseidentity.SnapshotFloor{}); err != nil {
		t.Fatalf("reading a cached executable waited for the lock: %v", err)
	}
	if err := os.Remove(prepared.BinaryPath); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, err := installer.VerifyCachedRelease(short, prepared, releaseidentity.SnapshotFloor{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("extracted without the lock: %v", err)
	}
	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	unfinished := filepath.Join(installer.config.StateDir, ".nightly-executable-8")
	if err := os.WriteFile(unfinished, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := installer.VerifyCachedRelease(t.Context(), prepared, releaseidentity.SnapshotFloor{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(unfinished); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("offline extraction kept an unfinished executable: %v", err)
	}
}
