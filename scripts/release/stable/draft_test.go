package main

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

func draftArgs(command, trust, directory string, more ...string) []string {
	return append([]string{command, "--trust", trust, "--directory", directory, "--version", "1.0.0", "--commit", strings.Repeat("a", 40)}, more...)
}

func readJSON(t *testing.T, path string, out any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatal(err)
	}
}

// The recovery signature may change any trust field, so prepare must add exactly
// the reviewed release and carry everything else over from the committed trust.
func TestPrepareAddsOnlyTheReviewedRelease(t *testing.T) {
	bridge := releaseidentity.Hash([]byte("recovery-only bridge"))
	trust, directory, _, _ := fullDraftFixture(t, bridge)
	var before, after releasetrust.Metadata
	readJSON(t, filepath.Join(trust, "metadata.json"), &before)
	readJSON(t, filepath.Join(directory, "metadata.json"), &after)
	manifest, err := os.ReadFile(filepath.Join(directory, "release-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	version, sequence := "1.0.0", int64(1)
	want := before
	want.Sequence++
	want.Event.Type = "release"
	want.HighestRelease, want.HighestReleaseSequence = &version, &sequence
	want.Releases = append(want.Releases, releasetrust.Release{Version: version, Sequence: sequence, ManifestSHA256: string(releaseidentity.Hash(manifest))})
	if !reflect.DeepEqual(after, want) || after.Event.SignedBy != after.Recovery.ID || after.SourceCommit != "" || after.ReleaseTag != "" {
		t.Errorf("metadata = %+v, want %+v", after, want)
	}
	var catalogBefore, catalogAfter releasetrust.Catalog
	readJSON(t, filepath.Join(trust, "catalog.json"), &catalogBefore)
	readJSON(t, filepath.Join(directory, "catalog.json"), &catalogAfter)
	raw, err := os.ReadFile(filepath.Join(directory, "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	policy, err := os.ReadFile(filepath.Join(trust, "stable-policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	catalogBefore.Sequence++
	catalogBefore.StableMetadataSHA256, catalogBefore.StablePolicySHA256 = releaseidentity.Hash(raw), releaseidentity.Hash(policy)
	if !reflect.DeepEqual(catalogAfter, catalogBefore) || len(catalogAfter.Bridges) != 1 {
		t.Errorf("catalog = %+v, want %+v", catalogAfter, catalogBefore)
	}
	if err := run(draftArgs("verify", trust, directory, "--state", filepath.Join(t.TempDir(), "state.json"), "--latest"), &bytes.Buffer{}); err != nil {
		t.Errorf("authorized draft: %v", err)
	}
}

func TestDraftIsVerifiedBeforeItsMetadataIsPrepared(t *testing.T) {
	trust, directory, _, sign := fullDraftFixture(t)
	if err := run(draftArgs("verify-draft", trust, directory), &bytes.Buffer{}); err == nil {
		t.Error("draft check accepted staged trust metadata")
	}
	unauthorizeDraft(t, directory)
	if err := run(draftArgs("verify-draft", trust, directory), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	archive := "hikyo_1.0.0_Linux_x86_64.tar.gz"
	resign := func(name, signature string, raw []byte) map[string][]byte {
		return map[string][]byte{name: raw, signature: sign(raw, strings.Repeat("a", 40), "v1.0.0")}
	}
	var candidate releasetrust.Candidate
	readJSON(t, filepath.Join(directory, "release-candidate.json"), &candidate)
	manifest, err := os.ReadFile(filepath.Join(directory, "release-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	for name, changed := range map[string]map[string][]byte{
		"changed artifact":          {archive: []byte("substituted")},
		"changed and signed again":  resign(archive, archive+".sigstore.json", []byte("substituted")),
		"broken artifact signature": {archive + ".sigstore.json": []byte("{}")},
		"missing signature":         {archive + ".sigstore.json": nil},
		"missing artifact":          {"install.sh": nil},
		"extra file":                {"unreviewed.txt": []byte("x")},
		"unsigned manifest change":  {"release-manifest.json": append(bytes.Clone(manifest), ' ')},
		"other release sequence":    resign("release-manifest.json", "release-manifest.sigstore.json", bytes.Replace(manifest, []byte(`"release_sequence": 1`), []byte(`"release_sequence": 2`), 1)),
	} {
		t.Run(name, func(t *testing.T) {
			for file, raw := range changed {
				path := filepath.Join(directory, file)
				original, readErr := os.ReadFile(path)
				t.Cleanup(func() {
					if readErr != nil {
						_ = os.Remove(path)
					} else if err := os.WriteFile(path, original, 0o600); err != nil {
						t.Error(err)
					}
				})
				if raw == nil {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out := filepath.Join(t.TempDir(), "proposal")
			if err := run(draftArgs("prepare", trust, directory, "--out", out), &bytes.Buffer{}); err == nil {
				t.Error("prepared metadata for a changed draft")
			}
			if _, err := os.Lstat(out); err == nil {
				t.Error("refused draft left something to sign")
			}
		})
	}
	if err := run(draftArgs("verify-draft", trust, directory), &bytes.Buffer{}); err != nil {
		t.Fatalf("restored draft: %v", err)
	}
}

// Verifiers newer than v1.1.0 accept metadata that the release workflow signed.
// Publication must not, or a compromised workflow could authorize itself.
func TestWorkflowSignedMetadataCannotBePublished(t *testing.T) {
	trust, directory, _, sign := fullDraftFixture(t)
	commit := strings.Repeat("a", 40)
	var metadata releasetrust.Metadata
	readJSON(t, filepath.Join(directory, "metadata.json"), &metadata)
	metadata.Event.SignedBy, metadata.SourceCommit, metadata.ReleaseTag = releasetrust.StableWorkflowSigner, commit, "v1.0.0"
	var catalog releasetrust.Catalog
	readJSON(t, filepath.Join(directory, "catalog.json"), &catalog)
	raw := testfixture.JSON(t, metadata)
	catalog.StableMetadataSHA256 = releaseidentity.Hash(raw)
	for name, content := range map[string][]byte{"metadata": raw, "catalog": testfixture.JSON(t, catalog)} {
		for file, bytes := range map[string][]byte{name + ".json": content, name + ".sigstore.json": sign(content, commit, "v1.0.0")} {
			if err := os.WriteFile(filepath.Join(directory, file), bytes, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	state := filepath.Join(t.TempDir(), "state.json")
	err := run(draftArgs("verify", trust, directory, "--state", state, "--latest"), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "must be signed by the recovery key") {
		t.Errorf("workflow-signed metadata: %v", err)
	}
	if _, err := os.Lstat(state); err == nil {
		t.Error("refused metadata advanced the trust state")
	}
}
