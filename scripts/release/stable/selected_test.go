package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const selectedArchive = "hikyo_1.0.0_Linux_x86_64.tar.gz"

// selectedDownload is what install.sh fetches: one archive, the documents that
// authorize the release and the envelopes.
func selectedDownload(t *testing.T) (string, []string) {
	t.Helper()
	trust, directory := fullDraft(t)
	keep := append(slices.Clone(trustDocuments), "release-manifest.json", "release-manifest.sigstore.json")
	for _, name := range []string{selectedArchive, "release-candidate.json", "upgrade-compatibility.json", "build-provenance.json"} {
		keep = append(keep, name, name+".sigstore.json")
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !slices.Contains(keep, entry.Name()) {
			if err := os.Remove(filepath.Join(directory, entry.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	return directory, []string{"verify", "--trust", trust, "--directory", directory, "--version", "1.0.0",
		"--commit", strings.Repeat("a", 40), "--state", filepath.Join(t.TempDir(), "state.json"), "--latest"}
}

func TestSelectedArchiveVerifiesAloneAndInFull(t *testing.T) {
	directory, args := selectedDownload(t)
	only := append(slices.Clone(args), "--artifact", selectedArchive)
	if err := run(only, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if err := run(args, &bytes.Buffer{}); err == nil {
		t.Fatal("complete verification accepted a partial download")
	}
	for _, name := range []string{"install.sh", "absent.tar.gz", "release-candidate.json"} {
		if err := run(append(slices.Clone(args), "--artifact", name), &bytes.Buffer{}); err == nil {
			t.Fatalf("selected %s, which is not a binary archive", name)
		}
	}
	for _, name := range []string{
		selectedArchive, selectedArchive + ".sigstore.json", "release-manifest.json", "release-manifest.sigstore.json",
		"release-candidate.json.sigstore.json", "upgrade-compatibility.json.sigstore.json", "build-provenance.json.sigstore.json",
		"unreviewed.txt",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(directory, name)
			original, readErr := os.ReadFile(path)
			if err := os.WriteFile(path, []byte("substituted"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := run(only, &bytes.Buffer{}); err == nil {
				t.Fatal("accepted a substituted or extra file")
			}
			if readErr != nil {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestArtifactSelectionNeedsACurrentRelease(t *testing.T) {
	_, args := selectedDownload(t)
	args = append(args, "--artifact", selectedArchive)
	for _, extra := range [][]string{{"--trust-only"}, {"--historical", "--latest=false"}} {
		err := run(append(slices.Clone(args), extra...), &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "artifact selection applies only") {
			t.Fatalf("%v: %v", extra, err)
		}
	}
}
