// Package selfupdate installs a selected Hikyo release over the current binary.
package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/diagnostics"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Masterminds/semver/v3"
)

const (
	maxArchiveBytes  = 256 << 20
	maxChecksumBytes = 1 << 20
	maxBinaryBytes   = 256 << 20
	maxTrustBytes    = 4 << 20
)

// Config carries the trust material stamped into published artifacts. Direct
// source builds leave it empty because their default update channel is off.
type Config struct {
	StateDir          string
	TrustRootBase64   string
	RecoveryKeyBase64 string
	// TransientBundles lets the host coordinator discard superseded private
	// bundles while resolving a route. Manual staging keeps published locators.
	TransientBundles bool
	// ReleaseTrust is the operator's local posture (DEC-14). The zero value
	// keeps classical verification only.
	ReleaseTrust releasetrust.ReleaseTrustSettings
}

func mebibytes(n int64) string {
	return fmt.Sprintf("%.0f MiB", float64(n)/(1<<20))
}

// Installer downloads, validates, and atomically replaces one Hikyo binary.
type Installer struct {
	client         *http.Client
	executablePath func() (string, error)
	config         Config
	stageNightlies bool
	// retainedBundles are bundles that a start may still need. See RetainBundle.
	retainedBundles []string
	// Each upgrade run builds its own Installer. Within that run, trust
	// metadata is fetched once from the rate-limited raw host and reverified
	// on every use.
	trustMu      sync.Mutex
	trustFetched map[string][]byte
}

// NewInstaller constructs the production updater with Hikyo's restricted
// release-download client.
func NewInstaller(config Config) (*Installer, error) {
	client, err := updatecheck.NewDownloadHTTPClient(60 * time.Second)
	if err != nil {
		return nil, err
	}
	client.Transport = diagnostics.Transport{Base: client.Transport}
	installer := newInstaller(client, os.Executable)
	installer.config = config
	return installer, nil
}

func newInstaller(client *http.Client, executablePath func() (string, error)) *Installer {
	return &Installer{client: client, executablePath: executablePath, stageNightlies: StagesNightlies()}
}

// RetainBundle keeps a bundle while bundles for another release are assembled or
// the cache is cleaned: the one of the release that still runs the installation,
// which starts from it again when the other one refuses to upgrade, the one that an
// unfinished upgrade resumes from, and the one that just proved the installed release
// to the security coordinator. RetainProof finds that one for the host command.
func (i *Installer) RetainBundle(directory string) {
	i.retainedBundles = append(i.retainedBundles, filepath.Base(directory))
}

// Apply replaces the resolved current executable with the selected release.
func (i *Installer) Apply(ctx context.Context, status updatecheck.Status) (err error) {
	if i == nil || i.client == nil || i.executablePath == nil {
		return errors.New("selfupdate: installer is not configured")
	}
	if !status.Available || status.LatestVersion == "" {
		return errors.New("selfupdate: no selected update is available")
	}
	if status.Channel != updatecheck.ChannelStable && status.Channel != updatecheck.ChannelNightly {
		return fmt.Errorf("selfupdate: channel %q cannot install updates", status.Channel)
	}
	selectedVersion, err := semver.StrictNewVersion(status.LatestVersion)
	if err != nil {
		return fmt.Errorf("selfupdate: selected version is not SemVer: %w", err)
	}
	isPrerelease := selectedVersion.Prerelease() != ""
	if status.Prerelease != isPrerelease {
		return errors.New("selfupdate: selected release prerelease metadata is inconsistent")
	}
	if status.Channel == updatecheck.ChannelStable && isPrerelease {
		return errors.New("selfupdate: stable channel cannot install a prerelease")
	}
	installed, err := semver.StrictNewVersion(status.CurrentVersion)
	if err != nil {
		return fmt.Errorf("selfupdate: installed version is not SemVer: %w", err)
	}
	if releaseidentity.CompareUpdateVersions(selectedVersion, installed) <= 0 {
		return fmt.Errorf("selfupdate: selected release %s is not newer than the installed version %s; from a nightly, wait for a stable release with a higher number or stay on nightly", status.LatestVersion, status.CurrentVersion)
	}
	// Refuse an unreplaceable executable before any download writes state.
	target, mode, err := resolveExecutable(i.executablePath)
	if err != nil {
		return err
	}

	// Held until the executable is replaced: both channels record the release
	// while verifying it.
	unlock, err := i.lockInstall()
	if err != nil {
		return err
	}
	defer func() { err = releaseInstallLock(err, unlock) }()

	var binary []byte
	if isPrerelease {
		if i.stageNightlies {
			return i.stageNightly(ctx, status)
		}
		var prepared PreparedNightly
		if err := i.prepareNightly(ctx, status, nil, true, &prepared); err != nil {
			return err
		}
		if binary, err = readNightlyFile(prepared.BinaryPath, maxBinaryBytes); err != nil {
			return err
		}
		if releaseidentity.Hash(binary) != prepared.BinarySHA256 {
			return errors.New("selfupdate: prepared nightly executable changed after verification")
		}
		if err := i.recordInstall(prepared.Identity); err != nil {
			return err
		}
		// A client keeps only the release it is about to install. Pruning first
		// means a cleanup failure can never follow a completed replacement.
		if err := i.PruneNightlyCache(ctx, prepared.Identity); err != nil {
			return err
		}
	} else {
		archiveFile, err := archiveName(status.LatestVersion, runtime.GOOS, runtime.GOARCH)
		if err != nil {
			return err
		}
		archiveAsset, err := exactAsset(status.LatestVersion, archiveFile, status.Assets)
		if err != nil {
			return err
		}
		checksumAsset, err := exactAsset(status.LatestVersion, "checksums.txt", status.Assets)
		if err != nil {
			return err
		}
		checksumFile, err := i.download(ctx, checksumAsset, maxChecksumBytes)
		if err != nil {
			return err
		}
		wantArchiveDigest, err := checksumFor(archiveFile, checksumFile)
		if err != nil {
			return err
		}
		archive, err := i.download(ctx, archiveAsset, maxArchiveBytes)
		if err != nil {
			return err
		}
		gotArchiveDigest := sha256.Sum256(archive)
		if !bytes.Equal(wantArchiveDigest, gotArchiveDigest[:]) {
			return fmt.Errorf("selfupdate: archive checksum mismatch for %s", archiveFile)
		}
		if err := i.verifyStable(ctx, status, archiveFile, archive); err != nil {
			return err
		}
		if binary, err = extractBinary(archiveFile, archive); err != nil {
			return err
		}
	}
	if err := replaceBinary(ctx, target, binary, mode); err != nil {
		return fmt.Errorf("selfupdate: replace %s: %w", target, err)
	}
	return nil
}

// StagesNightlies reports whether nightly updates only stage verified evidence.
// On Linux the CLI binary may be a systemd server's executable, which only
// `sudo hikyo upgrade` may replace after its backup and restore proof. Other
// platforms have no supported server host, so their CLI replaces itself.
func StagesNightlies() bool { return runtime.GOOS == "linux" }

// CheckReplaceable reports whether this process can replace the running
// executable, before any update state or download is written.
func (i *Installer) CheckReplaceable() error {
	if i == nil || i.executablePath == nil {
		return errors.New("selfupdate: installer is not configured")
	}
	_, _, err := resolveExecutable(i.executablePath)
	return err
}

func resolveExecutable(executablePath func() (string, error)) (string, os.FileMode, error) {
	target, err := executablePath()
	if err != nil {
		return "", 0, fmt.Errorf("selfupdate: locate current executable: %w", err)
	}
	target, err = filepath.EvalSymlinks(target)
	if err != nil {
		return "", 0, fmt.Errorf("selfupdate: resolve current executable: %w", err)
	}
	info, err := os.Stat(target)
	if err != nil {
		return "", 0, fmt.Errorf("selfupdate: inspect current executable: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", 0, fmt.Errorf("selfupdate: current executable is not a regular file: %s", target)
	}
	if err := checkReplacementOwner(target, info, os.Geteuid()); err != nil {
		return "", 0, err
	}
	return target, info.Mode().Perm(), nil
}

// ArchiveName is the signed binary archive name for one release platform.
func ArchiveName(version, goos, goarch string) (string, error) {
	return archiveName(version, goos, goarch)
}

func archiveName(version, goos, goarch string) (string, error) {
	var osName, extension string
	switch goos {
	case "darwin":
		osName, extension = "Darwin", ".tar.gz"
	case "linux":
		osName, extension = "Linux", ".tar.gz"
	case "windows":
		osName, extension = "Windows", ".zip"
	default:
		return "", fmt.Errorf("selfupdate: unsupported operating system %q", goos)
	}
	archName := goarch
	if goarch == "amd64" {
		archName = "x86_64"
	}
	if archName != "x86_64" && archName != "arm64" {
		return "", fmt.Errorf("selfupdate: unsupported architecture %q", goarch)
	}
	if strings.ContainsAny(version, `/\\`) || version == "" {
		return "", fmt.Errorf("selfupdate: unsafe release version %q", version)
	}
	return fmt.Sprintf("hikyo_%s_%s_%s%s", version, osName, archName, extension), nil
}

func exactAsset(version, name string, assets []updatecheck.Asset) (updatecheck.Asset, error) {
	wantURL := "https://github.com/Hikyo-Org/Hikyo/releases/download/v" + version + "/" + name
	var selected updatecheck.Asset
	found := 0
	for _, asset := range assets {
		if asset.Name == name {
			selected = asset
			found++
		}
	}
	if found != 1 {
		return updatecheck.Asset{}, fmt.Errorf("selfupdate: release %s has %d assets named %s", version, found, name)
	}
	if selected.URL != wantURL {
		return updatecheck.Asset{}, fmt.Errorf("selfupdate: asset %s has unexpected download URL", name)
	}
	if selected.Size <= 0 {
		return updatecheck.Asset{}, fmt.Errorf("selfupdate: asset %s has invalid size", name)
	}
	if _, err := assetDigest(selected); err != nil {
		return updatecheck.Asset{}, err
	}
	return selected, nil
}

func assetDigest(asset updatecheck.Asset) ([]byte, error) {
	algorithm, encoded, ok := strings.Cut(asset.Digest, ":")
	if !ok || algorithm != "sha256" || len(encoded) != sha256.Size*2 {
		return nil, fmt.Errorf("selfupdate: asset %s has no valid GitHub SHA-256 digest", asset.Name)
	}
	digest, err := hex.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("selfupdate: asset %s has invalid GitHub SHA-256 digest: %w", asset.Name, err)
	}
	return digest, nil
}

func (i *Installer) download(ctx context.Context, asset updatecheck.Asset, limit int64) ([]byte, error) {
	var raw bytes.Buffer
	if err := i.downloadTo(ctx, asset, limit, &raw); err != nil {
		return nil, err
	}
	return raw.Bytes(), nil
}

// downloadTo streams one asset, so a release archive never sits in memory.
// Bytes reach out before the digest is known: on error the caller discards them.
func (i *Installer) downloadTo(ctx context.Context, asset updatecheck.Asset, limit int64, out io.Writer) error {
	started := time.Now()
	defer func() {
		diagnostics.Printf(ctx, 3, "Download %s finished in %s", asset.Name, time.Since(started).Round(time.Millisecond))
	}()
	if asset.Size > limit {
		return fmt.Errorf("selfupdate: asset %s exceeds size limit", asset.Name)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/octet-stream")
	request.Header.Set("User-Agent", "hikyo-self-update")
	response, err := i.client.Do(request)
	if err != nil {
		return fmt.Errorf("selfupdate: download %s: %w", asset.Name, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("selfupdate: download %s returned HTTP %d", asset.Name, response.StatusCode)
	}
	want, err := assetDigest(asset)
	if err != nil {
		return err
	}
	hash := sha256.New()
	count, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(response.Body, limit+1))
	if err != nil {
		return fmt.Errorf("selfupdate: read %s: %w", asset.Name, err)
	}
	if count > limit {
		return fmt.Errorf("selfupdate: asset %s exceeds size limit", asset.Name)
	}
	if count != asset.Size {
		return fmt.Errorf("selfupdate: asset %s size is %d, expected %d", asset.Name, count, asset.Size)
	}
	if !bytes.Equal(want, hash.Sum(nil)) {
		return fmt.Errorf("selfupdate: GitHub digest mismatch for %s", asset.Name)
	}
	return nil
}

func (i *Installer) downloadURL(ctx context.Context, source string, limit int64) ([]byte, error) {
	if !strings.HasPrefix(source, "https://raw.githubusercontent.com/Hikyo-Org/Hikyo/") {
		return nil, errors.New("selfupdate: untrusted stable metadata URL")
	}
	i.trustMu.Lock()
	cached, ok := i.trustFetched[source]
	i.trustMu.Unlock()
	if ok && int64(len(cached)) <= limit {
		return bytes.Clone(cached), nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/octet-stream")
	request.Header.Set("User-Agent", "hikyo-self-update")
	response, err := i.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("selfupdate: download stable trust metadata: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("selfupdate: stable trust metadata returned HTTP %d", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("selfupdate: read stable trust metadata: %w", err)
	}
	if int64(len(raw)) > limit {
		return nil, errors.New("selfupdate: stable trust metadata exceeds size limit")
	}
	i.trustMu.Lock()
	if i.trustFetched == nil {
		i.trustFetched = map[string][]byte{}
	}
	i.trustFetched[source] = bytes.Clone(raw)
	i.trustMu.Unlock()
	return raw, nil
}

func checksumFor(name string, raw []byte) ([]byte, error) {
	var selected []byte
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[1] != name {
			continue
		}
		if selected != nil {
			return nil, fmt.Errorf("selfupdate: checksums.txt names %s more than once", name)
		}
		digest, err := hex.DecodeString(fields[0])
		if err != nil || len(digest) != sha256.Size {
			return nil, fmt.Errorf("selfupdate: invalid checksum for %s", name)
		}
		selected = digest
	}
	if selected == nil {
		return nil, fmt.Errorf("selfupdate: checksums.txt does not name %s", name)
	}
	return selected, nil
}

func extractBinary(archiveName string, raw []byte) ([]byte, error) {
	if strings.HasSuffix(archiveName, ".zip") {
		return extractZipBinary(raw)
	}
	if strings.HasSuffix(archiveName, ".tar.gz") {
		return extractTarBinary(raw)
	}
	return nil, fmt.Errorf("selfupdate: unsupported archive %s", archiveName)
}

func extractTarBinary(raw []byte) ([]byte, error) {
	gzipReader, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("selfupdate: open release archive: %w", err)
	}
	defer gzipReader.Close()
	reader := tar.NewReader(gzipReader)
	var binary []byte
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("selfupdate: read release archive: %w", err)
		}
		if header.Name != "hikyo" {
			continue
		}
		if binary != nil || !header.FileInfo().Mode().IsRegular() || header.Size <= 0 || header.Size > maxBinaryBytes {
			return nil, errors.New("selfupdate: release archive has an invalid hikyo payload")
		}
		binary, err = io.ReadAll(io.LimitReader(reader, maxBinaryBytes+1))
		if err != nil || int64(len(binary)) != header.Size {
			return nil, errors.New("selfupdate: release archive has an unreadable hikyo payload")
		}
	}
	if binary == nil {
		return nil, errors.New("selfupdate: release archive has no hikyo payload")
	}
	return binary, nil
}

func extractZipBinary(raw []byte) ([]byte, error) {
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("selfupdate: open release archive: %w", err)
	}
	var binary []byte
	for _, file := range reader.File {
		if file.Name != "hikyo.exe" {
			continue
		}
		if binary != nil || file.FileInfo().IsDir() || file.UncompressedSize64 == 0 || file.UncompressedSize64 > maxBinaryBytes {
			return nil, errors.New("selfupdate: release archive has an invalid hikyo.exe payload")
		}
		input, err := file.Open()
		if err != nil {
			return nil, fmt.Errorf("selfupdate: open hikyo.exe payload: %w", err)
		}
		binary, err = io.ReadAll(io.LimitReader(input, maxBinaryBytes+1))
		closeErr := input.Close()
		if err != nil || closeErr != nil || uint64(len(binary)) != file.UncompressedSize64 {
			return nil, errors.New("selfupdate: release archive has an unreadable hikyo.exe payload")
		}
	}
	if binary == nil {
		return nil, errors.New("selfupdate: release archive has no hikyo.exe payload")
	}
	return binary, nil
}
