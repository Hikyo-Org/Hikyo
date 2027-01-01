package selfupdate

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/diagnostics"
	"github.com/Hikyo-Org/hikyo/internal/filedurability"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/upgradeassembly"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/gofrs/flock"
)

// StagedNightly reports a verified manual-upgrade download on Linux, never
// replacement of the running executable: it may be a server's, and installing
// a server also requires its local gate, backup/drill evidence and complete
// runtime bundle. Other platforms replace the CLI instead (see StagesNightlies).
type StagedNightly struct {
	Directory       string
	BundleDirectory string
}

func (s *StagedNightly) Error() string {
	return fmt.Sprintf("Signed nightly verified at %s. Runtime bundle assembled at %s. Follow https://hikyo.app/docs/upgrades/ to complete the server upgrade; current binary preserved.", s.Directory, s.BundleDirectory)
}

type nightlyVerificationState struct {
	Floor   releaseidentity.SnapshotFloor `json:"floor"`
	Release releaseidentity.Identity      `json:"release"`
}

func (i *Installer) stageNightly(ctx context.Context, status updatecheck.Status) error {
	var prepared PreparedNightly
	if err := i.prepareNightly(ctx, status, nil, false, &prepared); err != nil {
		return err
	}
	return &StagedNightly{Directory: prepared.Directory, BundleDirectory: prepared.BundleDirectory}
}

func (i *Installer) prepareNightly(ctx context.Context, status updatecheck.Status, expected *releaseidentity.Identity, extract bool, prepared *PreparedNightly) (err error) {
	defer diagnostics.Time(ctx, "prepare nightly")()
	if !status.Immutable {
		return errors.New("selfupdate: nightly release is not immutable")
	}
	rootRaw, err := decodeStamped("trust root", i.config.TrustRootBase64)
	if err != nil {
		return err
	}
	recovery, err := decodeStamped("recovery public key", i.config.RecoveryKeyBase64)
	if err != nil {
		return err
	}
	if i.config.StateDir == "" {
		return errors.New("selfupdate: nightly trust state directory is unavailable")
	}
	if len(status.Assets) < 3 || len(status.Assets) > releasetrust.MaxArtifacts+2 {
		return errors.New("selfupdate: nightly asset inventory exceeds bound")
	}
	if err := os.MkdirAll(i.config.StateDir, 0700); err != nil {
		return err
	}
	if err := realNightlyDirectory(i.config.StateDir); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(i.config.StateDir, "nightly-trust.lock"))
	locked, err := lock.TryLock()
	if err != nil {
		return err
	}
	if !locked {
		return errors.New("selfupdate: another nightly verification is running")
	}
	defer func() {
		if unlockErr := lock.Unlock(); unlockErr != nil {
			// A staging notice is treated as success by the CLI. Do not hide a
			// lock failure inside that notice's error chain.
			err = fmt.Errorf("selfupdate: release nightly lock: %w", unlockErr)
		}
	}()
	i.pruneInterruptedScratch(ctx)
	statePath := filepath.Join(i.config.StateDir, "nightly-trust.json")
	known, err := readNightlyState(statePath)
	if err != nil {
		return err
	}
	known.Floor, err = i.preparedSnapshotFloor(known.Floor)
	if err != nil {
		return err
	}
	pinned := releasetrust.PinnedTrust{Root: rootRaw, RecoveryPublicKey: recovery}
	material, snapshot, err := i.nightlySnapshot(ctx, pinned, known.Floor)
	if err != nil {
		return err
	}
	// A target handoff and exact historical route reads reuse immutable cached
	// bytes. They still match every discovery digest and re-run full signature
	// verification against the fresh snapshot below before granting authority.
	cacheIdentity := known.Release
	if expected != nil {
		cacheIdentity = *expected
	}
	cachedDirectory := ""
	if cacheIdentity.Validate() == nil && cacheIdentity.Version == status.LatestVersion {
		candidate := filepath.Join(i.config.StateDir, nightlyCacheDirectory(cacheIdentity))
		if err := realNightlyDirectory(candidate); err == nil {
			cachedDirectory = candidate
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	// Reverify cache bytes in place. A handoff must not allocate another
	// complete release merely to authenticate the same immutable inventory.
	stage := cachedDirectory
	if stage == "" {
		stage, err = os.MkdirTemp(i.config.StateDir, ".nightly-download-")
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, os.RemoveAll(stage)) }()
	}
	release, err := i.downloadNightlyPlatform(ctx, status, stage, cachedDirectory != "", snapshot)
	if err != nil {
		return err
	}
	identity := release.Identity()
	if identity.Version != status.LatestVersion {
		return errors.New("selfupdate: nightly manifest differs from selected release")
	}
	if expected != nil && identity != *expected {
		return errors.New("selfupdate: nightly manifest differs from exact requested evidence")
	}
	if expected == nil && known.Release.Sequence > identity.Sequence {
		return fmt.Errorf("selfupdate: nightly rollback or equivocation refused: %[1]s is older than %[2]s, which was already recorded here; on an upgrade host, sudo hikyo upgrade --release-identity JSON installs %[1]s", identity.Version, known.Release.Version)
	}
	if known.Release.Sequence == identity.Sequence && known.Release != identity {
		return errors.New("selfupdate: nightly rollback or equivocation refused")
	}
	if err := i.admitStaged(stage, snapshot, material, release); err != nil {
		return err
	}
	if err := filedurability.SyncDirectory(stage); err != nil {
		return err
	}
	destination := filepath.Join(i.config.StateDir, nightlyCacheDirectory(identity))
	if _, statErr := os.Lstat(destination); statErr == nil {
		if err := realNightlyDirectory(destination); err != nil {
			return err
		}
		verified, err := upgradebundle.VerifyNightlyPlatformDirectory(ctx, destination, snapshot, nightlyPlatform())
		if err != nil || verified.Identity() != identity {
			return errors.New("selfupdate: existing nightly staging differs from verified release")
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	} else if err := upgradeassembly.PublishDirectory(stage, destination); err != nil {
		return err
	}
	if err := filedurability.SyncDirectory(i.config.StateDir); err != nil {
		return err
	}
	diagnostics.Printf(ctx, 1, "  Assembling runtime bundle for %s.", identity.Version)
	bundleDirectory, err := i.assembleNightlyBundle(ctx, destination, material, snapshot, releasetrust.PinnedTrust{Root: rootRaw, RecoveryPublicKey: recovery}, identity)
	if err != nil {
		return fmt.Errorf("selfupdate: assemble runtime bundle: %w", err)
	}
	prepared.Identity, prepared.Directory, prepared.BundleDirectory = identity, destination, bundleDirectory
	if extract {
		prepared.BinaryPath, prepared.BinarySHA256, err = i.extractPreparedBinary(ctx, destination, release)
		if err != nil {
			return err
		}
	}
	highest := identity
	if known.Release.Sequence > highest.Sequence {
		highest = known.Release
	}
	return saveNightlyState(statePath, nightlyVerificationState{Floor: snapshot.Floor(), Release: highest})
}

func readNightlyState(statePath string) (nightlyVerificationState, error) {
	var known nightlyVerificationState
	raw, err := readNightlyFile(statePath, maxTrustBytes)
	if errors.Is(err, os.ErrNotExist) {
		return known, nil
	}
	if err != nil {
		return known, err
	}
	if definitions.DecodeStrict(raw, &known) != nil || known.Floor.Validate() != nil || known.Release.Validate() != nil || known.Release.Profile != releaseidentity.NightlyV1 {
		return known, errors.New("selfupdate: invalid nightly trust state")
	}
	return known, nil
}

func saveNightlyState(statePath string, state nightlyVerificationState) error {
	raw, err := json.Marshal(state, jsonwire.Stable)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(statePath), ".nightly-trust-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(raw)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), statePath); err != nil {
		return err
	}
	if err := filedurability.SyncDirectory(filepath.Dir(statePath)); err != nil {
		return err
	}
	return nil
}

func (i *Installer) nightlySnapshot(ctx context.Context, pinned releasetrust.PinnedTrust, floor releaseidentity.SnapshotFloor) (releasetrust.SnapshotMaterial, releasetrust.Snapshot, error) {
	return i.downloadSnapshot(ctx, pinned, floor, true)
}

func (i *Installer) downloadSnapshot(ctx context.Context, pinned releasetrust.PinnedTrust, floor releaseidentity.SnapshotFloor, nightly bool) (releasetrust.SnapshotMaterial, releasetrust.Snapshot, error) {
	var err error
	material := releasetrust.SnapshotMaterial{PrimaryKeys: map[string][]byte{}}
	files := map[string]*[]byte{"metadata.json": &material.Metadata, "metadata.sigstore.json": &material.MetadataSignature, "catalog.json": &material.Catalog, "catalog.sigstore.json": &material.CatalogSignature}
	if nightly {
		files["nightly/policy.json"] = &material.NightlyPolicy
	}
	for name, target := range files {
		*target, err = i.downloadURL(ctx, trustURL(name), maxTrustBytes)
		if err != nil {
			return releasetrust.SnapshotMaterial{}, releasetrust.Snapshot{}, err
		}
	}
	var metadata releasetrust.Metadata
	if err := definitions.DecodeStrict(material.Metadata, &metadata); err != nil {
		return releasetrust.SnapshotMaterial{}, releasetrust.Snapshot{}, err
	}
	var catalog releasetrust.Catalog
	if err := definitions.DecodeStrict(material.Catalog, &catalog); err != nil {
		return releasetrust.SnapshotMaterial{}, releasetrust.Snapshot{}, err
	}
	if metadata.Event.SignedBy == releasetrust.StableWorkflowSigner || catalog.StablePolicySHA256 != "" || !nightly {
		for name, target := range map[string]*[]byte{"stable-policy.json": &material.StablePolicy, "stable-policy.sigstore.json": &material.StablePolicySignature, "stable-trusted-root.json": &material.StableTrustedRoot} {
			*target, err = i.downloadURL(ctx, trustURL(name), maxTrustBytes)
			if err != nil {
				return releasetrust.SnapshotMaterial{}, releasetrust.Snapshot{}, err
			}
		}
	}
	if len(metadata.PrimaryKeys) > 256 {
		return releasetrust.SnapshotMaterial{}, releasetrust.Snapshot{}, errors.New("selfupdate: primary inventory exceeds bound")
	}
	for _, key := range metadata.PrimaryKeys {
		if !releaseidentity.SafeName(key.PublicKey) {
			return releasetrust.SnapshotMaterial{}, releasetrust.Snapshot{}, errors.New("selfupdate: unsafe public key locator")
		}
		material.PrimaryKeys[key.ID], err = i.downloadURL(ctx, trustURL(key.PublicKey), maxTrustBytes)
		if err != nil {
			return releasetrust.SnapshotMaterial{}, releasetrust.Snapshot{}, err
		}
	}
	snapshot, err := releasetrust.VerifySnapshot(pinned, material, floor)
	if err != nil {
		return releasetrust.SnapshotMaterial{}, releasetrust.Snapshot{}, err
	}
	return material, snapshot, nil
}
