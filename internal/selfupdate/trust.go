package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Masterminds/semver/v3"
	"github.com/gofrs/flock"
)

var (
	sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

type trustRoot = releasetrust.Root
type trustRootKey = releasetrust.RootKey
type trustRelease = releasetrust.Release
type trustPrimary = releasetrust.Primary
type trustMetadata = releasetrust.Metadata
type releaseManifest = releasetrust.Manifest
type manifestArtifact = releasetrust.Artifact
type releaseCandidate = releasetrust.Candidate

// legacySignatureBundle is the cosign `--new-bundle-format=false` bundle the
// release ceremony emits. Only the signature is read; the certificate and Rekor
// entry it also carries are not consulted.
type legacySignatureBundle struct {
	Base64Signature string `json:"base64Signature"`
}

func (i *Installer) verifyStable(ctx context.Context, status updatecheck.Status, archiveName string, archive []byte) (err error) {
	if !status.Immutable {
		return errors.New("selfupdate: stable release is not immutable")
	}
	if i.config.StateDir == "" {
		return errors.New("selfupdate: stable trust state directory is unavailable")
	}
	if err := os.MkdirAll(i.config.StateDir, 0o700); err != nil {
		return fmt.Errorf("selfupdate: create trust state directory: %w", err)
	}
	lock := flock.New(releasetrust.VerificationLockPath(filepath.Join(i.config.StateDir, "release-trust.json")))
	locked, err := lock.TryLock()
	if err != nil {
		return fmt.Errorf("selfupdate: acquire stable trust lock: %w", err)
	}
	if !locked {
		return errors.New("selfupdate: another Hikyo process is verifying an update")
	}
	defer func() { err = errors.Join(err, lock.Unlock()) }()
	if err := os.Chmod(lock.Path(), 0o600); err != nil {
		return fmt.Errorf("selfupdate: protect stable trust lock: %w", err)
	}
	return i.verifyStableLocked(ctx, status, archiveName, archive)
}

func (i *Installer) verifyStableLocked(ctx context.Context, status updatecheck.Status, archiveName string, archive []byte) error {
	rootRaw, err := decodeStamped("trust root", i.config.TrustRootBase64)
	if err != nil {
		return err
	}
	recoveryKey, err := decodeStamped("recovery public key", i.config.RecoveryKeyBase64)
	if err != nil {
		return err
	}
	var root trustRoot
	if err := json.Unmarshal(rootRaw, &root); err != nil {
		return fmt.Errorf("selfupdate: decode embedded trust root: %w", err)
	}
	if err := validateTrustRoot(root, recoveryKey); err != nil {
		return err
	}

	metadataRaw, err := i.downloadURL(ctx, trustURL("metadata.json"), maxTrustBytes)
	if err != nil {
		return err
	}
	metadataSignature, err := i.downloadURL(ctx, trustURL("metadata.sigstore.json"), maxTrustBytes)
	if err != nil {
		return err
	}
	var metadata trustMetadata
	if err := json.Unmarshal(metadataRaw, &metadata); err != nil {
		return fmt.Errorf("selfupdate: decode trust metadata: %w", err)
	}
	if metadata.Event.SignedBy == releasetrust.StableWorkflowSigner {
		return i.verifyStableWorkflow(ctx, status, archiveName, archive, releasetrust.PinnedTrust{Root: rootRaw, RecoveryPublicKey: recoveryKey})
	}
	if err := validateTrustMetadata(root, metadata); err != nil {
		return err
	}
	if err := verifyBlobSignature(recoveryKey, metadataSignature, metadataRaw); err != nil {
		return fmt.Errorf("selfupdate: trust metadata signature invalid: %w", err)
	}

	primaryKeys := make(map[string][]byte, len(metadata.PrimaryKeys))
	for _, primary := range metadata.PrimaryKeys {
		raw, err := i.downloadURL(ctx, trustURL(primary.PublicKey), maxTrustBytes)
		if err != nil {
			return err
		}
		if digestHex(raw) != primary.SHA256 {
			return fmt.Errorf("selfupdate: primary public-key hash mismatch: %s", primary.PublicKey)
		}
		primaryKeys[primary.ID] = raw
	}

	manifestRaw, err := i.downloadNamedAsset(ctx, status, "release-manifest.json", maxTrustBytes)
	if err != nil {
		return err
	}
	manifestSignature, err := i.downloadNamedAsset(ctx, status, "release-manifest.sigstore.json", maxTrustBytes)
	if err != nil {
		return err
	}
	candidateRaw, err := i.downloadNamedAsset(ctx, status, "release-candidate.json", maxTrustBytes)
	if err != nil {
		return err
	}
	archiveSignature, err := i.downloadNamedAsset(ctx, status, archiveName+".sigstore.json", maxTrustBytes)
	if err != nil {
		return err
	}

	var manifest releaseManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return fmt.Errorf("selfupdate: decode release manifest: %w", err)
	}
	if manifest.SigningKeyID == releasetrust.StableWorkflowSigner {
		return i.verifyStableWorkflow(ctx, status, archiveName, archive, releasetrust.PinnedTrust{Root: rootRaw, RecoveryPublicKey: recoveryKey})
	}
	var candidate releaseCandidate
	if err := json.Unmarshal(candidateRaw, &candidate); err != nil {
		return fmt.Errorf("selfupdate: decode release candidate: %w", err)
	}
	primary, err := validateStableRelease(status, metadata, manifest, candidate, manifestRaw, candidateRaw, archiveName, archive)
	if err != nil {
		return err
	}
	primaryKey := primaryKeys[primary.ID]
	if len(primaryKey) == 0 {
		return fmt.Errorf("selfupdate: authorized primary key %s is unavailable", primary.ID)
	}
	if err := verifyBlobSignature(primaryKey, manifestSignature, manifestRaw); err != nil {
		return fmt.Errorf("selfupdate: release manifest signature invalid: %w", err)
	}
	if err := verifyBlobSignature(primaryKey, archiveSignature, archive); err != nil {
		return fmt.Errorf("selfupdate: release archive signature invalid: %w", err)
	}
	// Historical keyed releases retain primary-key range and revocation rules,
	// but metadata alone cannot advance a remembered catalog floor. Authenticate
	// the catalog that binds these exact current metadata bytes before saving.
	material := releasetrust.SnapshotMaterial{Metadata: metadataRaw, MetadataSignature: metadataSignature, PrimaryKeys: primaryKeys}
	material.Catalog, err = i.downloadURL(ctx, trustURL("catalog.json"), maxTrustBytes)
	if err != nil {
		return err
	}
	material.CatalogSignature, err = i.downloadURL(ctx, trustURL("catalog.sigstore.json"), maxTrustBytes)
	if err != nil {
		return err
	}
	var catalog releasetrust.Catalog
	if err := definitions.DecodeStrict(material.Catalog, &catalog); err != nil {
		return err
	}
	if catalog.StablePolicySHA256 != "" {
		for name, target := range map[string]*[]byte{"stable-policy.json": &material.StablePolicy, "stable-policy.sigstore.json": &material.StablePolicySignature, "stable-trusted-root.json": &material.StableTrustedRoot} {
			*target, err = i.downloadURL(ctx, trustURL(name), maxTrustBytes)
			if err != nil {
				return err
			}
		}
	}
	snapshot, err := releasetrust.VerifySnapshot(releasetrust.PinnedTrust{Root: rootRaw, RecoveryPublicKey: recoveryKey}, material, releasetrust.SnapshotFloor{})
	if err != nil {
		return err
	}
	// A historical keyed release has no PQ signer: strict trust needs its digest.
	if manifest.ReleaseSequence < 1 {
		return errors.New("selfupdate: release manifest has no valid release sequence")
	}
	mark := releasetrust.ReleaseMark{Sequence: uint64(manifest.ReleaseSequence), Manifest: releaseidentity.Hash(manifestRaw)}
	if err := i.admit(releasetrust.ReleaseAdmission{Mark: mark, ManifestRaw: manifestRaw}); err != nil {
		return err
	}
	return updateVerificationState(filepath.Join(i.config.StateDir, "release-trust.json"), snapshot.Floor())
}

func validateTrustRoot(root trustRoot, recoveryKey []byte) error {
	return releasetrust.ValidateRoot(root, recoveryKey)
}
func validateTrustMetadata(root trustRoot, metadata trustMetadata) error {
	return releasetrust.ValidateMetadata(root, metadata)
}

func validateStableRelease(status updatecheck.Status, metadata trustMetadata, manifest releaseManifest, candidate releaseCandidate, manifestRaw, candidateRaw []byte, archiveName string, archive []byte) (trustPrimary, error) {
	if manifest.Schema != "hikyo.dev/release-manifest/v1" || manifest.Version != status.LatestVersion ||
		manifest.Tag != "v"+manifest.Version || manifest.ReleaseSequence < 1 || !commitPattern.MatchString(manifest.SourceCommit) ||
		manifest.SigningKeyID == "" || len(manifest.Artifacts) == 0 {
		return trustPrimary{}, errors.New("selfupdate: release manifest is invalid")
	}
	if _, err := semver.StrictNewVersion(manifest.Version); err != nil {
		return trustPrimary{}, errors.New("selfupdate: release manifest version is invalid")
	}
	if metadata.HighestRelease == nil || metadata.HighestReleaseSequence == nil ||
		*metadata.HighestRelease != manifest.Version || *metadata.HighestReleaseSequence != manifest.ReleaseSequence {
		return trustPrimary{}, errors.New("selfupdate: selected stable release is not the signed latest release")
	}
	releaseMatches := 0
	for _, release := range metadata.Releases {
		if release.Version == manifest.Version && release.Sequence == manifest.ReleaseSequence && release.ManifestSHA256 == digestHex(manifestRaw) {
			releaseMatches++
		}
	}
	if releaseMatches != 1 {
		return trustPrimary{}, errors.New("selfupdate: release manifest is not authorized by trust metadata")
	}
	if candidate.Version != manifest.Version || candidate.Sequence != manifest.ReleaseSequence || candidate.Commit != manifest.SourceCommit ||
		candidate.KeyID != manifest.SigningKeyID || !commitPattern.MatchString(candidate.Commit) || !releaseidentity.SafeName(candidate.PublicKey) {
		return trustPrimary{}, errors.New("selfupdate: release candidate does not match manifest identity")
	}
	seenArtifacts := map[string]bool{}
	archiveMatches, candidateMatches := 0, 0
	for _, artifact := range manifest.Artifacts {
		if !releaseidentity.SafeName(artifact.Name) || artifact.Kind == "" || !sha256Pattern.MatchString(artifact.SHA256) || seenArtifacts[artifact.Name] {
			return trustPrimary{}, errors.New("selfupdate: release manifest artifact list is invalid")
		}
		seenArtifacts[artifact.Name] = true
		if artifact.Name == archiveName && artifact.Kind == "binary" && artifact.SHA256 == digestHex(archive) {
			archiveMatches++
		}
		if artifact.Name == "release-candidate.json" && artifact.Kind == "release-candidate" && artifact.SHA256 == digestHex(candidateRaw) {
			candidateMatches++
		}
	}
	if archiveMatches != 1 || candidateMatches != 1 {
		return trustPrimary{}, errors.New("selfupdate: signed manifest does not bind the selected archive and candidate")
	}
	covering := make([]trustPrimary, 0, 1)
	for _, primary := range metadata.PrimaryKeys {
		if primary.ValidFromReleaseSequence <= manifest.ReleaseSequence &&
			(primary.ValidThroughReleaseSequence == nil || *primary.ValidThroughReleaseSequence >= manifest.ReleaseSequence) {
			covering = append(covering, primary)
		}
	}
	if len(covering) != 1 || covering[0].Revoked || (covering[0].Pending != nil && *covering[0].Pending) ||
		covering[0].ID != candidate.KeyID || covering[0].PublicKey != candidate.PublicKey {
		return trustPrimary{}, errors.New("selfupdate: release candidate is not authorized by an active primary key")
	}
	return covering[0], nil
}

func verifyBlobSignature(publicKeyPEM, bundleRaw, payload []byte) error {
	return releasetrust.VerifyKeySignature(publicKeyPEM, bundleRaw, payload)
}

// updateVerificationState accepts only floors from an authenticated snapshot.
// DecodeVerificationFloor preserves legacy and canonical rollback/equivocation
// evidence; remembered catalog bytes never stand in for fresh authentication.
func updateVerificationState(path string, next releasetrust.SnapshotFloor) error {
	if err := next.Validate(); err != nil {
		return err
	}
	if raw, err := os.ReadFile(path); err == nil {
		current, err := releasetrust.DecodeVerificationFloor(raw, next)
		if err != nil {
			return err
		}
		if err := current.Advance(next); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	raw, err := json.Marshal(next, jsonwire.Stable, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	return writeVerificationState(path, raw)
}

func writeVerificationState(path string, raw []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".release-trust-*")
	if err != nil {
		return fmt.Errorf("selfupdate: create stable trust state: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(append(raw, '\n')); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("selfupdate: persist stable trust state: %w", err)
	}
	return nil
}

func (i *Installer) downloadNamedAsset(ctx context.Context, status updatecheck.Status, name string, limit int64) ([]byte, error) {
	asset, err := exactAsset(status.LatestVersion, name, status.Assets)
	if err != nil {
		return nil, err
	}
	return i.download(ctx, asset, limit)
}

func decodeStamped(name, encoded string) ([]byte, error) {
	if encoded == "" {
		return nil, fmt.Errorf("selfupdate: %s is not embedded; use the signed installer", name)
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw) == 0 {
		return nil, fmt.Errorf("selfupdate: embedded %s is invalid", name)
	}
	return raw, nil
}

func trustURL(name string) string {
	return "https://raw.githubusercontent.com/Hikyo-Org/Hikyo/refs/heads/main/release/trust/" + name
}

func digestHex(raw []byte) string {
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}
