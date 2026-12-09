package selfupdate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
)

func TestStrictReleaseTrustGatesPreparationAndReplacement(t *testing.T) {
	installer, status, installed, _, identity, _ := preparedStableFixture(t)
	unchanged := func() {
		t.Helper()
		if got, err := os.ReadFile(installed); err != nil || string(got) != "old hikyo binary\n" {
			t.Fatalf("refused release changed the executable: %q, %v", got, err)
		}
	}
	installer.config.ReleaseTrust = releasetrust.ReleaseTrustSettings{Mode: releasetrust.ReleaseTrustStrict}
	if _, err := installer.PrepareRelease(t.Context(), status); !errors.Is(err, releasetrust.ErrPQMissing) {
		t.Fatalf("prepared an unapproved release: %v", err)
	}
	if _, err := os.Stat(CachedReleaseDirectory(installer.config.StateDir, identity)); !os.IsNotExist(err) {
		t.Fatalf("refused release was published: %v", err)
	}
	installer.config.ReleaseTrust.ApprovedSHA256 = string(identity.ManifestSHA256)
	prepared, err := installer.PrepareRelease(t.Context(), status)
	if err != nil {
		t.Fatal(err)
	}
	// A descriptor prepared under an approval does not outlive it.
	installer.config.ReleaseTrust.ApprovedSHA256 = ""
	floor, err := readPreparedStableState(filepath.Join(installer.config.StateDir, "stable-prepared-trust.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := installer.VerifyCachedRelease(t.Context(), prepared, floor.Floor); !errors.Is(err, releasetrust.ErrPQMissing) {
		t.Fatalf("cached release admitted without approval: %v", err)
	}
	unchanged()
	installer.config.ReleaseTrust.ApprovedSHA256 = string(identity.ManifestSHA256)
	newer := prepared
	newer.Identity.Sequence++
	if err := installer.recordInstall(newer.Identity); err != nil {
		t.Fatal(err)
	}
	if err := installer.ReplaceWithPrepared(t.Context(), prepared, func(string) error { return nil }); !errors.Is(err, releasetrust.ErrPQRollback) {
		t.Fatalf("approved digest replaced a newer installation: %v", err)
	}
	unchanged()
}
