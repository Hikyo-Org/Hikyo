package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/Hikyo-Org/hikyo/internal/diagnostics"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"golang.org/x/sync/errgroup"
)

func nightlyPlatform() string { return runtime.GOOS + "/" + runtime.GOARCH }

func nightlyCacheDirectory(identity releaseidentity.Identity) string {
	return "nightly-" + string(identity.ManifestSHA256) + "-" + runtime.GOOS + "-" + runtime.GOARCH
}

// CachedReleaseDirectory is where the verified cache under stateDir keeps one release.
func CachedReleaseDirectory(stateDir string, identity releaseidentity.Identity) string {
	if identity.Profile == releaseidentity.NightlyV1 {
		return filepath.Join(stateDir, nightlyCacheDirectory(identity))
	}
	return filepath.Join(stateDir, "stable-"+string(identity.ManifestSHA256)+"-"+runtime.GOOS+"-"+runtime.GOARCH)
}

// Authenticate metadata before selecting any executable payload. Discovery
// must match the entire signed inventory, but only native bytes are fetched.
func (i *Installer) downloadNightlyPlatform(ctx context.Context, status updatecheck.Status, stage string, cached bool, snapshot releasetrust.Snapshot) (releasetrust.VerifiedRelease, error) {
	var total int64
	documents, err := i.fetchNightlyDocuments(ctx, status, stage, cached, &total)
	if err != nil {
		return releasetrust.VerifiedRelease{}, err
	}
	release, err := releasetrust.VerifyNightlyManifest(snapshot, documents)
	if err != nil {
		return releasetrust.VerifiedRelease{}, fmt.Errorf("selfupdate: authenticate nightly manifest: %w", err)
	}
	if release.Identity().Version != status.LatestVersion || len(status.Assets) != len(release.Artifacts())+2 {
		return releasetrust.VerifiedRelease{}, errors.New("selfupdate: discovery differs from signed nightly inventory")
	}
	for _, artifact := range release.Artifacts() {
		asset, err := exactAsset(status.LatestVersion, artifact.Name, status.Assets)
		if err != nil {
			return releasetrust.VerifiedRelease{}, err
		}
		if asset.Digest != "sha256:"+artifact.SHA256 {
			return releasetrust.VerifiedRelease{}, errors.New("selfupdate: discovery digest differs from signed nightly inventory")
		}
	}
	selected, err := release.NightlyArtifacts(nightlyPlatform())
	if err != nil {
		return releasetrust.VerifiedRelease{}, err
	}
	diagnostics.Printf(ctx, 1, "  Preparing nightly %s for %s: %d selected assets.", status.LatestVersion, nightlyPlatform(), len(selected)+2)
	payloads := []string{}
	for _, artifact := range selected {
		if !slices.Contains(nightlyDocumentNames, artifact.Name) {
			payloads = append(payloads, artifact.Name)
		}
	}
	// Payload bytes are reverified from disk below; do not retain them here.
	if _, err := i.fetchNightlyAssets(ctx, status, payloads, maxArchiveBytes, stage, cached, false, &total); err != nil {
		return releasetrust.VerifiedRelease{}, err
	}
	return upgradebundle.VerifyNightlyPlatformDirectory(ctx, stage, snapshot, nightlyPlatform())
}

// NightlyEvidence downloads only a nightly's signed evidence documents, never
// its payloads. It grants nothing: the caller verifies the material against an
// authenticated snapshot and may use it only to discover a route.
func (i *Installer) NightlyEvidence(ctx context.Context, status updatecheck.Status) (releasetrust.NightlyMaterial, error) {
	if i == nil || i.client == nil {
		return releasetrust.NightlyMaterial{}, errors.New("selfupdate: installer is not configured")
	}
	if !status.Immutable || !status.Prerelease || status.Channel != updatecheck.ChannelNightly {
		return releasetrust.NightlyMaterial{}, errors.New("selfupdate: nightly evidence requires an immutable nightly")
	}
	var total int64
	return i.fetchNightlyDocuments(ctx, status, "", false, &total)
}

// nightlyDocumentNames lists the signed evidence documents in the order
// fetchNightlyDocuments maps them onto NightlyMaterial.
var nightlyDocumentNames = []string{"release-manifest.json", "release-manifest.sigstore.json", "nightly-policy.json", "sigstore-trusted-root.json", "upgrade-compatibility.json"}

func (i *Installer) fetchNightlyDocuments(ctx context.Context, status updatecheck.Status, stage string, cached bool, total *int64) (releasetrust.NightlyMaterial, error) {
	raws, err := i.fetchNightlyAssets(ctx, status, nightlyDocumentNames, releasetrust.MaxDocumentBytes, stage, cached, true, total)
	if err != nil {
		return releasetrust.NightlyMaterial{}, err
	}
	return releasetrust.NightlyMaterial{Manifest: raws[0], Bundle: raws[1], Policy: raws[2], TrustedRoot: raws[3], Compatibility: raws[4]}, nil
}

// fetchNightlyAssets reads one phase concurrently: each GitHub release redirect
// costs seconds, so sequential assets dominated multi-release route discovery.
// Bounds are checked for the whole phase before any request starts. Without
// retain, assets are streamed to the stage and never held in memory.
func (i *Installer) fetchNightlyAssets(ctx context.Context, status updatecheck.Status, names []string, limit int64, stage string, cached, retain bool, total *int64) ([][]byte, error) {
	assets := make([]updatecheck.Asset, len(names))
	for index, name := range names {
		asset, err := exactAsset(status.LatestVersion, name, status.Assets)
		if err != nil {
			return nil, err
		}
		*total += asset.Size
		if asset.Size > limit || *total > 8<<30 {
			return nil, errors.New("selfupdate: nightly payload inventory exceeds byte bound")
		}
		assets[index] = asset
	}
	raws := make([][]byte, len(assets))
	group, groupCtx := errgroup.WithContext(ctx)
	for index, asset := range assets {
		group.Go(func() error {
			if !retain {
				return i.stageNightlyPayload(groupCtx, stage, cached, asset, limit)
			}
			var err error
			raws[index], err = i.stageNightlyAsset(groupCtx, stage, cached, asset, limit)
			return err
		})
	}
	return raws, group.Wait()
}

func (i *Installer) stageNightlyAsset(ctx context.Context, stage string, cached bool, asset updatecheck.Asset, limit int64) ([]byte, error) {
	if cached {
		raw, err := readNightlyFile(filepath.Join(stage, asset.Name), limit)
		if err == nil && (int64(len(raw)) != asset.Size || "sha256:"+string(releaseidentity.Hash(raw)) != asset.Digest) {
			err = errors.New("selfupdate: cached nightly differs from immutable release asset inventory")
		}
		return raw, err
	}
	diagnostics.Printf(ctx, 2, "    %s (%s)", asset.Name, mebibytes(asset.Size))
	raw, err := i.download(ctx, asset, limit)
	if err != nil || stage == "" {
		return raw, err
	}
	file, err := os.OpenFile(filepath.Join(stage, asset.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	_, err = file.Write(raw)
	return raw, errors.Join(err, file.Sync(), file.Close())
}

func (i *Installer) stageNightlyPayload(ctx context.Context, stage string, cached bool, asset updatecheck.Asset, limit int64) error {
	if cached {
		size, digest, err := hashNightlyFile(filepath.Join(stage, asset.Name), limit)
		if err == nil && (size != asset.Size || "sha256:"+string(digest) != asset.Digest) {
			err = errors.New("selfupdate: cached nightly differs from immutable release asset inventory")
		}
		return err
	}
	diagnostics.Printf(ctx, 2, "    %s (%s)", asset.Name, mebibytes(asset.Size))
	return i.downloadStaged(ctx, stage, asset, limit)
}

// downloadStaged streams one asset into a new file of a private stage. The
// caller removes the stage on any error, which discards unverified bytes.
func (i *Installer) downloadStaged(ctx context.Context, stage string, asset updatecheck.Asset, limit int64) error {
	file, err := os.OpenFile(filepath.Join(stage, asset.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = i.downloadTo(ctx, asset, limit, file)
	return errors.Join(err, file.Sync(), file.Close())
}
