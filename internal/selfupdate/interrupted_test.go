package selfupdate

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
)

func TestPreparationRemovesOnlyItsOwnInterruptedStaging(t *testing.T) {
	stable, stableStatus, _, _, _, _ := preparedStableFixture(t)
	nightly, nightlyStatus, _, _, _, _ := preparedNightlyFixture(t, nil)
	for _, tc := range []struct {
		name      string
		installer *Installer
		status    updatecheck.Status
	}{{"stable", stable, stableStatus}, {"nightly", nightly, nightlyStatus}} {
		t.Run(tc.name, func(t *testing.T) {
			state := tc.installer.config.StateDir
			own := []string{".stable-download-1697125375", ".nightly-download-7", ".nightly-bundle-inputs-7", ".hikyo-upgrade-assembly-7"}
			// Not the generated form or not the generated kind of file.
			foreign := []string{".stable-download-notes", ".stable-download-7.bak", "stable-download-7", ".nightly-executable-7", "operator"}
			for _, name := range append(own, foreign...) {
				if err := os.MkdirAll(filepath.Join(state, name), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(state, name, "payload"), []byte("partial"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			outside := t.TempDir()
			for name, create := range map[string]func(string) error{
				".stable-download-8": func(path string) error { return os.Symlink(outside, path) },
				".stable-download-9": func(path string) error { return os.WriteFile(path, []byte("file"), 0600) },
			} {
				if err := create(filepath.Join(state, name)); err != nil {
					t.Fatal(err)
				}
				foreign = append(foreign, name)
			}
			unfinished := ".nightly-executable-8"
			if err := os.WriteFile(filepath.Join(state, unfinished), []byte("partial"), 0600); err != nil {
				t.Fatal(err)
			}
			own = append(own, unfinished)
			if _, err := tc.installer.PrepareRelease(t.Context(), tc.status); err != nil {
				t.Fatal(err)
			}
			for _, name := range own {
				if _, err := os.Lstat(filepath.Join(state, name)); !os.IsNotExist(err) {
					t.Errorf("kept interrupted staging %s: %v", name, err)
				}
			}
			for _, name := range foreign {
				if _, err := os.Lstat(filepath.Join(state, name)); err != nil {
					t.Errorf("removed foreign entry %s: %v", name, err)
				}
			}
		})
	}
}

// A first boot under a 256 MiB container limit was killed because the archive
// and the executable were each held in memory.
func TestReleasePayloadsAreStreamed(t *testing.T) {
	const size = 64 << 20
	path := filepath.Join(t.TempDir(), "release.tar.gz")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewWriterLevel(file, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	archive := tar.NewWriter(gz)
	if err := archive.WriteHeader(&tar.Header{Name: "hikyo", Typeflag: tar.TypeReg, Mode: 0700, Size: size}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(archive, zeroReader{}, size); err != nil {
		t.Fatal(err)
	}
	for _, close := range []func() error{archive.Close, gz.Close, file.Close} {
		if err := close(); err != nil {
			t.Fatal(err)
		}
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	count, digest, err := hashNightlyFile(path, maxArchiveBytes)
	if err != nil || count <= size || digest.Validate() != nil {
		t.Fatal("cannot digest archive", count, digest, err)
	}
	input, err := openNightlyFile(path, maxArchiveBytes)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	if err := extractNightlyBinary("release.tar.gz", input, io.Discard); err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	installer := newInstaller(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		body, err := os.Open(path)
		return &http.Response{StatusCode: http.StatusOK, Body: body}, err
	})}, nil)
	asset := updatecheck.Asset{Name: "release.tar.gz", URL: "https://example.invalid/release.tar.gz", Size: count, Digest: "sha256:" + string(digest)}
	if err := installer.downloadStaged(t.Context(), stage, asset, maxArchiveBytes); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > size/4 {
		t.Fatalf("allocated %d MiB for a %d MiB payload", allocated>>20, size>>20)
	}
	if _, staged, err := hashNightlyFile(filepath.Join(stage, asset.Name), maxArchiveBytes); err != nil || staged != digest {
		t.Fatal("staged bytes differ", err)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }
