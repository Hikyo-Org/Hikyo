package selfupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/gofrs/flock"
)

// VerifyCachedRelease reauthenticates an offline prepared release without
// discovery or network requests. The descriptor's executable path and digest
// are untrusted hints: both are replaced by extraction of the signed archive.
// The caller still binds the returned identity and payload to its running build
// and enforces the installation's durable migration/admission gate.
func (i *Installer) VerifyCachedRelease(ctx context.Context, prepared PreparedNightly, floor releaseidentity.SnapshotFloor) (PreparedNightly, error) {
	return i.verifyCachedRelease(ctx, prepared, floor, false)
}

func (i *Installer) verifyCachedRelease(ctx context.Context, prepared PreparedNightly, floor releaseidentity.SnapshotFloor, readOnly bool) (_ PreparedNightly, err error) {
	if i == nil || i.config.StateDir == "" || prepared.Identity.Validate() != nil || floor.Validate() != nil {
		return PreparedNightly{}, errors.New("selfupdate: configured cache and exact release identity required")
	}
	if err := realNightlyDirectory(i.config.StateDir); err != nil {
		return PreparedNightly{}, err
	}
	pinned, err := i.preparedPinnedTrust()
	if err != nil {
		return PreparedNightly{}, err
	}
	bundle, err := upgradebundle.Load(ctx, prepared.BundleDirectory, pinned, floor)
	if err != nil {
		return PreparedNightly{}, err
	}
	admission, err := bundle.Admission(prepared.Identity)
	if err != nil {
		return PreparedNightly{}, err
	}
	var release releasetrust.VerifiedRelease
	switch prepared.Identity.Profile {
	case releaseidentity.StableV1:
		release, err = verifyPreparedStableDirectory(prepared.Directory, bundle.Snapshot())
	case releaseidentity.NightlyV1:
		release, err = upgradebundle.VerifyNightlyPlatformDirectory(ctx, prepared.Directory, bundle.Snapshot(), nightlyPlatform())
	default:
		return PreparedNightly{}, errors.New("selfupdate: unsupported cached release profile")
	}
	if err != nil {
		return PreparedNightly{}, err
	}
	if release.Identity() != prepared.Identity {
		return PreparedNightly{}, errors.New("selfupdate: cached archive differs from exact release identity")
	}
	admission.Preparation, admission.ReadOnly = true, readOnly
	if err := i.admit(admission); err != nil {
		return PreparedNightly{}, err
	}
	if _, statErr := os.Lstat(i.cachedExecutable(release.Identity())); errors.Is(statErr, os.ErrNotExist) {
		lock := flock.New(filepath.Join(i.config.StateDir, "nightly-trust.lock"))
		if locked, lockErr := lock.TryLockContext(ctx, 100*time.Millisecond); lockErr != nil || !locked {
			return PreparedNightly{}, errors.Join(lockErr, errors.New("selfupdate: another release verification is running"))
		}
		defer func() { err = errors.Join(err, lock.Unlock()) }()
		i.pruneInterruptedScratch(ctx)
	}
	prepared.BinaryPath, prepared.BinarySHA256, err = i.extractPreparedBinary(ctx, prepared.Directory, release)
	if err != nil {
		return PreparedNightly{}, err
	}
	return prepared, nil
}

// provenByCache is VerifyCachedRelease with the first bundle in the cache that proves the release.
func (i *Installer) provenByCache(ctx context.Context, prepared PreparedNightly, floor releaseidentity.SnapshotFloor, readOnly bool) (PreparedNightly, bool) {
	kept, _ := filepath.Glob(filepath.Join(i.config.StateDir, "bundle-*"))
	for _, bundle := range kept {
		prepared.BundleDirectory = bundle
		if proven, err := i.verifyCachedRelease(ctx, prepared, floor, readOnly); err == nil {
			return proven, true
		}
	}
	return PreparedNightly{}, false
}

// RetainProof makes the bundle in the cache that proves the installed release now the only
// retained one, so that VerifyInstalledRelease still needs no network after a cleanup. It
// replaces what was retained before: an older bundle proves nothing under a newer trust
// list. Without a pinned root no older list is refused, and then, as for the zero
// identity, no bundle is retained. The search records no trust state, which a full disk
// would refuse just before the cleanup.
func (i *Installer) RetainProof(ctx context.Context, installed releaseidentity.Identity) {
	i.retainedBundles = nil
	if !i.config.ReleaseTrust.Pinned() {
		return
	}
	prepared := PreparedNightly{Identity: installed, Directory: CachedReleaseDirectory(i.config.StateDir, installed)}
	if proven, ok := i.provenByCache(ctx, prepared, releaseidentity.SnapshotFloor{}, true); ok {
		i.RetainBundle(proven.BundleDirectory)
	}
}

// VerifyInstalledRelease is VerifyCachedRelease for a release that is, or may again be,
// installed. Preparing another release in the same cache records a newer trust list, and
// strict trust then refuses the older one in the bundle kept for this release. A bundle in
// the cache that holds this release under the newer list proves it without a network, such
// as the route of the update. Otherwise the bundle is assembled again from the cached
// archive under the current list. That fetches the list with its keys and policies, the two
// files of every bridge in it and, for a nightly, nightly/policy.json. They are the same
// for every installation: no request names this release.
func (i *Installer) VerifyInstalledRelease(ctx context.Context, prepared PreparedNightly, floor releaseidentity.SnapshotFloor) (PreparedNightly, error) {
	verified, err := i.VerifyCachedRelease(ctx, prepared, floor)
	if !errors.Is(err, releasetrust.ErrPQRollback) {
		return verified, err
	}
	if proven, ok := i.provenByCache(ctx, prepared, floor, false); ok {
		return proven, nil
	}
	bundle, assembleErr := i.AssembleReleaseRoute(ctx, prepared, nil)
	if assembleErr != nil {
		return PreparedNightly{}, errors.Join(err, assembleErr)
	}
	prepared.BundleDirectory = bundle
	return i.VerifyCachedRelease(ctx, prepared, floor)
}
