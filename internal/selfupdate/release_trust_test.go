package selfupdate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// Another image recorded a newer release and trust list in the shared cache, as a
// container does that starts during an unfinished upgrade (#2412). The bundle kept
// for the older release holds the older list, and the older list stays refused. Only
// the exact release may be prepared again, under the newer one.
func TestStrictTrustRefreshesTheListOfAnExactEarlierRelease(t *testing.T) {
	installer, status, _, fx, identity, responses := signedStableFixture(t)
	testfixture.AttachPQ(t, fx)
	pin, evidence := t.TempDir(), t.TempDir()
	publish := func() {
		t.Helper()
		installer.config.ReleaseTrust = fx.TrustSettings(t, pin, evidence, identity.ManifestSHA256)
		m := fx.Material
		for name, raw := range map[string][]byte{"metadata.json": m.Metadata, "metadata.sigstore.json": m.MetadataSignature, "catalog.json": m.Catalog, "catalog.sigstore.json": m.CatalogSignature} {
			responses[trustURL(name)] = raw
		}
	}
	publish()
	kept, err := installer.PrepareRelease(t.Context(), status)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := installer.VerifyCachedRelease(t.Context(), kept, releaseidentity.SnapshotFloor{}); err != nil {
		t.Fatalf("the kept release under its own list: %v", err)
	}

	// The other image: its list, and its release as the newest one.
	fx.SecondRelease(t)
	publish()
	installer.trustFetched = nil // every container start fetches the list again
	snapshot, err := releasetrust.VerifySnapshot(fx.Pinned, fx.Material, releasetrust.SnapshotFloor{})
	if err != nil {
		t.Fatal(err)
	}
	release, err := releasetrust.VerifyStable(snapshot, fx.Stable)
	if err != nil {
		t.Fatal(err)
	}
	admission := releasetrust.NewReleaseAdmission(snapshot, fx.Material, release, fx.Stable.Manifest)
	admission.Preparation = true
	if err := installer.admit(admission); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(installer.config.StateDir, "stable-prepared-trust.json")
	state, err := readPreparedStableState(path)
	if err != nil {
		t.Fatal(err)
	}
	newest := identity
	newest.Version, newest.Sequence, newest.ManifestSHA256 = "1.0.1", 2, releaseidentity.Hash([]byte("second manifest"))
	state.Release, state.Floor = newest, snapshot.Floor()
	if err := saveNightlyState(path, state); err != nil {
		t.Fatal(err)
	}
	floorPath := releasetrust.PQFloorPath(filepath.Join(installer.config.StateDir, "release-trust.json"))
	raw, err := os.ReadFile(floorPath)
	if err != nil {
		t.Fatal(err)
	}
	floor, err := releasetrust.DecodePQFloor(raw)
	if err != nil {
		t.Fatal(err)
	}
	floor.ReleaseSequence = int64(newest.Sequence)
	if raw, err = releasetrust.EncodePQFloor(floor); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(floorPath, raw, 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := installer.VerifyCachedRelease(t.Context(), kept, releaseidentity.SnapshotFloor{}); !errors.Is(err, releasetrust.ErrPQRollback) {
		t.Fatalf("the older list was accepted: %v", err)
	}
	if _, err := installer.PrepareRelease(t.Context(), status); err == nil || !strings.Contains(err.Error(), "stable rollback or equivocation refused") || !strings.Contains(err.Error(), "--release-identity") {
		t.Fatalf("a lower release without an exact identity: %v", err)
	}
	refreshed, err := installer.PrepareReleaseSource(t.Context(), status, identity)
	if err != nil {
		t.Fatalf("the exact release under the newer list: %v", err)
	}
	if _, err := installer.VerifyCachedRelease(t.Context(), refreshed, releaseidentity.SnapshotFloor{}); err != nil || refreshed.BundleDirectory == kept.BundleDirectory {
		t.Fatalf("the refreshed bundle %s (kept %s): %v", refreshed.BundleDirectory, kept.BundleDirectory, err)
	}
	if after, err := readPreparedStableState(path); err != nil || after.Release != newest {
		t.Fatalf("the newest recorded release was lowered: %+v %v", after.Release, err)
	}
	if raw, err = os.ReadFile(floorPath); err != nil {
		t.Fatal(err)
	}
	if after, err := releasetrust.DecodePQFloor(raw); err != nil || after.ReleaseSequence != floor.ReleaseSequence {
		t.Fatalf("the PQ-verified release was lowered: %+v %v", after, err)
	}
	if _, err := installer.VerifyCachedRelease(t.Context(), kept, releaseidentity.SnapshotFloor{}); !errors.Is(err, releasetrust.ErrPQRollback) {
		t.Fatalf("the older list was accepted after the refresh: %v", err)
	}
}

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
	// Another installer holding the lock stops both replacing paths.
	policy, statePath, err := installer.releaseTrust()
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := policy.LockInstall(statePath)
	if err != nil {
		t.Fatal(err)
	}
	older := status
	older.CurrentVersion = "0.9.0" // Apply only installs a newer release.
	for name, replace := range map[string]func() error{
		"update": func() error { return installer.Apply(t.Context(), older) },
		"prepared replacement": func() error {
			return installer.ReplaceWithPrepared(t.Context(), prepared, func(string) error { return nil })
		},
	} {
		if err := replace(); err == nil || !strings.Contains(err.Error(), "another Hikyo process is installing a release") {
			t.Fatalf("%s ran beside another installer: %v", name, err)
		}
		unchanged()
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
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

// Under sudo with a kept HOME, update's state directory is not the one
// `sudo hikyo upgrade` records in.
func TestUpdateAsRootExcludesUpgradeInRootStateDirectory(t *testing.T) {
	directory, asRoot := releasetrust.RootStateDirectory, releasetrust.InstallsAsRoot
	t.Cleanup(func() { releasetrust.RootStateDirectory, releasetrust.InstallsAsRoot = directory, asRoot })
	releasetrust.RootStateDirectory = t.TempDir()
	releasetrust.InstallsAsRoot = func() bool { return true }
	settings := releasetrust.ReleaseTrustSettings{Mode: releasetrust.ReleaseTrustStrict}
	upgrade, err := releasetrust.LoadReleasePolicy(settings)
	if err != nil {
		t.Fatal(err)
	}
	rootState := filepath.Join(releasetrust.RootStateDirectory, "release-trust.json")
	update := &Installer{config: Config{StateDir: t.TempDir(), ReleaseTrust: settings}}

	unlock, err := upgrade.LockInstall(rootState)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := update.lockInstall(); err == nil {
		t.Fatal("update ran beside upgrade")
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	unlock, err = update.lockInstall()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := upgrade.LockInstall(rootState); err == nil {
		t.Fatal("upgrade ran beside update")
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
}

// The CLI reports a staging notice as success.
func TestInstallLockFailureIsNotHiddenInAStagingNotice(t *testing.T) {
	failed := errors.New("unlock failed")
	unlock := func() error { return failed }
	var staged *StagedNightly
	if err := releaseInstallLock(&StagedNightly{}, unlock); !errors.Is(err, failed) || errors.As(err, &staged) {
		t.Fatalf("error = %v", err)
	}
	refused := errors.New("refused")
	if err := releaseInstallLock(refused, unlock); !errors.Is(err, failed) || !errors.Is(err, refused) {
		t.Fatalf("error = %v", err)
	}
	if err := releaseInstallLock(&StagedNightly{}, func() error { return nil }); !errors.As(err, &staged) {
		t.Fatalf("notice lost: %v", err)
	}
}
