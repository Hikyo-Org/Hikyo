package selfupdate

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
)

// releaseTrust loads the operator's posture for one decision, so a replaced or
// removed pin file takes effect immediately and fails closed.
func (i *Installer) releaseTrust() (releasetrust.ReleasePolicy, string, error) {
	policy, err := releasetrust.LoadReleasePolicy(i.config.ReleaseTrust)
	if err != nil {
		return policy, "", fmt.Errorf("selfupdate: release trust settings: %w", err)
	}
	return policy, filepath.Join(i.config.StateDir, "release-trust.json"), nil
}

// lockInstall holds the installed-release lock across a replacement of the
// running executable. See releasetrust.ReleasePolicy.LockInstall.
func (i *Installer) lockInstall() (func() error, error) {
	policy, statePath, err := i.releaseTrust()
	if err != nil {
		return nil, err
	}
	unlock, err := policy.LockInstall(statePath)
	if err != nil {
		return nil, fmt.Errorf("selfupdate: release trust: %w", err)
	}
	return unlock, nil
}

// releaseInstallLock unlocks and returns what Apply should report after err.
func releaseInstallLock(err error, unlock func() error) error {
	unlockErr := unlock()
	var staged *StagedNightly
	// The CLI treats a staging notice as success: a lock failure replaces it.
	if unlockErr != nil && errors.As(err, &staged) {
		return fmt.Errorf("selfupdate: release install lock: %w", unlockErr)
	}
	return errors.Join(err, unlockErr)
}

// admit applies strict release trust to a classically verified release, before
// any classical floor is advanced or staging is published. Unless it is only a
// preparation, the caller replaces the running executable next.
func (i *Installer) admit(admission releasetrust.ReleaseAdmission) error {
	policy, statePath, err := i.releaseTrust()
	if err != nil {
		return err
	}
	admission.StatePath = statePath
	if err := policy.Admit(admission); err != nil {
		return fmt.Errorf("selfupdate: release trust: %w", err)
	}
	if admission.Preparation {
		return nil
	}
	if err := policy.RecordInstall(admission.Mark, statePath); err != nil {
		return fmt.Errorf("selfupdate: release trust: %w", err)
	}
	return nil
}

// recordInstall gates replacing the running executable with an already
// admitted, prepared release.
func (i *Installer) recordInstall(identity releaseidentity.Identity) error {
	policy, statePath, err := i.releaseTrust()
	if err != nil {
		return err
	}
	if err := policy.RecordInstall(releasetrust.ReleaseMark{Sequence: identity.Sequence, Manifest: identity.ManifestSHA256}, statePath); err != nil {
		return fmt.Errorf("selfupdate: release trust: %w", err)
	}
	return nil
}

// admitStaged admits a release whose manifest sits in a staging directory.
func (i *Installer) admitStaged(directory string, snapshot releasetrust.Snapshot, material releasetrust.SnapshotMaterial, release releasetrust.VerifiedRelease) error {
	manifest, err := readNightlyFile(filepath.Join(directory, "release-manifest.json"), releasetrust.MaxDocumentBytes)
	if err != nil {
		return err
	}
	admission := releasetrust.NewReleaseAdmission(snapshot, material, release, manifest)
	admission.Preparation = true
	return i.admit(admission)
}
