package app

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
)

func TestRecordUpgradeInstall(t *testing.T) {
	previous := rootCLIStateDirectory
	t.Cleanup(func() { rootCLIStateDirectory = previous })
	rootCLIStateDirectory = filepath.Join(t.TempDir(), "root", "hikyo")
	mark := filepath.Join(rootCLIStateDirectory, "release-trust-installed.json")
	release := func(sequence uint64, manifest string) releaseidentity.Identity {
		return releaseidentity.Identity{Sequence: sequence, ManifestSHA256: releaseidentity.Digest(strings.Repeat(manifest, 64))}
	}

	if err := recordUpgradeInstall(releasetrust.ReleaseTrustSettings{}, release(7, "a")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mark); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("compat trust wrote a mark: %v", err)
	}

	strict := releasetrust.ReleaseTrustSettings{Mode: releasetrust.ReleaseTrustStrict}
	unlock, err := lockUpgradeInstall(strict)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockUpgradeInstall(strict); err == nil {
		t.Fatal("two installers held the lock")
	}
	defer func() {
		if err := unlock(); err != nil {
			t.Error(err)
		}
	}()
	if err := recordUpgradeInstall(strict, release(7, "a")); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(mark)
	if want := `{"sequence":7,"manifest_sha256":"` + strings.Repeat("a", 64) + `"}` + "\n"; err != nil || string(raw) != want {
		t.Fatalf("mark = %q, %v", raw, err)
	}
	for _, refused := range []releaseidentity.Identity{release(6, "b"), release(7, "b")} {
		if err := recordUpgradeInstall(strict, refused); !errors.Is(err, releasetrust.ErrPQRollback) {
			t.Fatalf("sequence %d: %v", refused.Sequence, err)
		}
	}
}

// The mark only protects the host if the nightly bridge reads the same file.
func TestRecordUpgradeInstallPathIsReadByNightlyBridge(t *testing.T) {
	bridge, err := os.ReadFile("../../install/upgrade-nightly.sh")
	if err != nil {
		t.Fatal(err)
	}
	if want := `installed_marks="` + rootCLIStateDirectory + "/release-trust-installed.json\n"; !strings.Contains(string(bridge), want) {
		t.Fatalf("upgrade-nightly.sh does not read %q", want)
	}
}
