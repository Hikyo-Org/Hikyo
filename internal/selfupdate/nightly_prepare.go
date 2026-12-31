package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/Hikyo-Org/hikyo/internal/filedurability"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/upgradeassembly"
	"github.com/Masterminds/semver/v3"
)

// PreparedNightly is authenticated public evidence and a separately extracted
// executable. Preparation never replaces the installed executable or admits a
// database upgrade; the host controller and runtime gate perform those steps.
type PreparedNightly struct {
	Identity        releaseidentity.Identity
	Directory       string
	BundleDirectory string
	BinaryPath      string
	BinarySHA256    releaseidentity.Digest
}

// PrepareNightly authenticates a selected immutable nightly, assembles its
// runtime evidence and extracts this platform's binary without installing it.
// A target older than the highest observed nightly is refused.
func (i *Installer) PrepareNightly(ctx context.Context, status updatecheck.Status) (PreparedNightly, error) {
	return i.prepareSelectedNightly(ctx, status, nil)
}

// PrepareNightlySource fetches an exact source or route-hop identity selected
// from authenticated compatibility evidence. Older evidence is allowed, but
// the durable highest observed nightly and snapshot floor never decrease.
// The caller must still prove a route before executing any prepared binary.
func (i *Installer) PrepareNightlySource(ctx context.Context, status updatecheck.Status, expected releaseidentity.Identity) (PreparedNightly, error) {
	if expected.Validate() != nil || expected.Profile != releaseidentity.NightlyV1 {
		return PreparedNightly{}, errors.New("selfupdate: exact nightly source identity is required")
	}
	return i.prepareSelectedNightly(ctx, status, &expected)
}

func (i *Installer) prepareSelectedNightly(ctx context.Context, status updatecheck.Status, expected *releaseidentity.Identity) (PreparedNightly, error) {
	if i == nil || i.client == nil {
		return PreparedNightly{}, errors.New("selfupdate: installer is not configured")
	}
	version, err := semver.StrictNewVersion(status.LatestVersion)
	if err != nil || version.Prerelease() == "" || !status.Prerelease || status.Channel != updatecheck.ChannelNightly || (expected == nil && !status.Available) {
		return PreparedNightly{}, errors.New("selfupdate: select an available nightly release")
	}
	var prepared PreparedNightly
	if err := i.prepareNightly(ctx, status, expected, true, &prepared); err != nil {
		return PreparedNightly{}, err
	}
	return prepared, nil
}

func (i *Installer) cachedExecutable(identity releaseidentity.Identity) string {
	return filepath.Join(i.config.StateDir, "executable-"+string(identity.ManifestSHA256)+"-"+runtime.GOOS+"-"+runtime.GOARCH)
}

// extractPreparedBinary writes only when the executable is not cached yet. The
// caller then holds the trust lock, so cleanup never meets an active extraction.
func (i *Installer) extractPreparedBinary(ctx context.Context, directory string, release releasetrust.VerifiedRelease) (string, releaseidentity.Digest, error) {
	name, err := archiveName(release.Identity().Version, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", "", err
	}
	var signed releaseidentity.Digest
	for _, artifact := range release.Artifacts() {
		if artifact.Name == name && artifact.Kind == "binary" && (artifact.Platform == runtime.GOOS+"/"+runtime.GOARCH || release.Identity().Profile == releaseidentity.StableV1 && artifact.Platform == "") {
			signed = releaseidentity.Digest(artifact.SHA256)
		}
	}
	if signed == "" {
		return "", "", errors.New("selfupdate: no authenticated binary for this platform")
	}
	archive, err := openNightlyFile(filepath.Join(directory, name), maxArchiveBytes)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = archive.Close() }()
	if err := release.VerifyArtifact(name, archive); err != nil {
		return "", "", err
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return "", "", err
	}
	// The archive is read twice instead of being held in memory. Hash the second
	// pass too, so the extracted bytes are proven to come from the signed archive.
	archiveHash, binaryHash := sha256.New(), sha256.New()
	input := io.TeeReader(io.LimitReader(archive, maxArchiveBytes+1), archiveHash)
	extract := func(out io.Writer) error {
		if err := extractNightlyBinary(name, input, io.MultiWriter(out, binaryHash)); err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, input); err != nil {
			return err
		}
		if releaseidentity.Digest(hex.EncodeToString(archiveHash.Sum(nil))) != signed {
			return errors.New("selfupdate: archive changed after verification")
		}
		return ctx.Err()
	}
	destination := i.cachedExecutable(release.Identity())
	if _, err := os.Lstat(destination); err == nil {
		if err := extract(io.Discard); err != nil {
			return "", "", err
		}
		digest := releaseidentity.Digest(hex.EncodeToString(binaryHash.Sum(nil)))
		if _, cached, err := hashNightlyFile(destination, maxBinaryBytes); err != nil || cached != digest {
			return "", "", errors.New("selfupdate: cached executable differs from authenticated archive")
		}
		return destination, digest, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	file, err := os.CreateTemp(i.config.StateDir, ".nightly-executable-")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(file.Name())
	err = extract(file)
	if err = errors.Join(err, file.Chmod(0700), file.Sync(), file.Close()); err != nil {
		return "", "", err
	}
	digest := releaseidentity.Digest(hex.EncodeToString(binaryHash.Sum(nil)))
	if err := os.Link(file.Name(), destination); err != nil {
		return "", "", err
	}
	if err := filedurability.SyncDirectory(i.config.StateDir); err != nil {
		return "", "", err
	}
	return destination, digest, nil
}

func readNightlyFile(path string, limit int64) ([]byte, error) {
	file, err := openNightlyFile(path, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || int64(len(raw)) > limit {
		return nil, fmt.Errorf("selfupdate: nightly file exceeds %d byte bound", limit)
	}
	return raw, nil
}

func openNightlyFile(path string, limit int64) (*os.File, error) {
	directory := filepath.Dir(path)
	info, err := os.Lstat(directory)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("selfupdate: expected real nightly directory")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("selfupdate: nightly directory changed while opening")
	}
	file, err := upgradeassembly.OpenDocument(root, filepath.Base(path))
	if err != nil {
		return nil, err
	}
	info, err = file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		_ = file.Close()
		return nil, errors.New("selfupdate: expected bounded regular nightly file")
	}
	return file, nil
}

// hashNightlyFile digests a cached file without holding it in memory.
func hashNightlyFile(path string, limit int64) (int64, releaseidentity.Digest, error) {
	file, err := openNightlyFile(path, limit)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	count, err := io.Copy(hash, io.LimitReader(file, limit+1))
	if err != nil {
		return 0, "", err
	}
	if count > limit {
		return 0, "", fmt.Errorf("selfupdate: nightly file exceeds %d byte bound", limit)
	}
	return count, releaseidentity.Digest(hex.EncodeToString(hash.Sum(nil))), nil
}

func realNightlyDirectory(path string) error {
	info, err := os.Lstat(filepath.Clean(path))
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("selfupdate: expected real nightly directory")
	}
	return nil
}
