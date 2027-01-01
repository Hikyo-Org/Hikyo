package main

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
	version, sequence := "1.0.0", int64(1751)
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
	changedManifest := func(before, after string) map[string][]byte {
		if bytes.Count(manifest, []byte(before)) != 1 {
			t.Fatalf("manifest holds %q %d times", before, bytes.Count(manifest, []byte(before)))
		}
		return resign("release-manifest.json", "release-manifest.sigstore.json", bytes.Replace(manifest, []byte(before), []byte(after), 1))
	}
	policy, err := os.ReadFile(filepath.Join(directory, "stable-policy.json"))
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
		"other release sequence":    changedManifest(`"release_sequence": 1751`, `"release_sequence": 1752`),
		"other tag":                 changedManifest(`"tag": "v1.0.0"`, `"tag": "v1.0.1"`),
		"other commit":              changedManifest(`"source_commit": "a`, `"source_commit": "b`),
		"other signer":              changedManifest(`"signing_key_id": "`+keylessID, `"signing_key_id": "primary-1`),
		"unsafe artifact name":      changedManifest(`"name": "`+archive, `"name": "../`+archive),
		"trust metadata as payload": changedManifest(`"name": "checksums.txt"`, `"name": "metadata.json"`),
		"unknown artifact kind":     changedManifest(`"kind": "sbom"`, `"kind": "unknown"`),
		"other stable policy":       {"stable-policy.json": append(bytes.Clone(policy), ' ')},
		"changed provenance":        resign("build-provenance.json", "build-provenance.json.sigstore.json", []byte("{}")),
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

// The release verifiers refuse a draft that the tool accepts, whatever it holds.
func TestDraftNeverCountsAsVerifiedRelease(t *testing.T) {
	trust, directory, _, _ := fullDraftFixture(t)
	if err := run(draftArgs("prepare", trust, directory, "--out", filepath.Join(t.TempDir(), "proposal")), &bytes.Buffer{}); err == nil {
		t.Error("prepared metadata for a draft that already holds some")
	}
	unauthorizeDraft(t, directory)
	loaded, err := loadTrust(trust)
	if err != nil {
		t.Fatal(err)
	}
	var material releasetrust.StableMaterial
	for name, dst := range map[string]*[]byte{
		"release-manifest.json": &material.Manifest, "release-manifest.sigstore.json": &material.ManifestSignature,
		"release-candidate.json": &material.Candidate, "upgrade-compatibility.json": &material.Compatibility,
		"build-provenance.json": &material.Provenance, "build-provenance.json.sigstore.json": &material.ProvenanceSignature,
	} {
		if *dst, err = os.ReadFile(filepath.Join(directory, name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := releasetrust.VerifyStable(loaded.snapshot, material); err == nil {
		t.Error("VerifyStable accepted a release that no metadata lists")
	}
	draft, err := releasetrust.VerifyStableDraft(loaded.snapshot, material)
	if err != nil || draft.Valid() || !draft.Draft() {
		t.Errorf("draft: valid=%v draft=%v err=%v", draft.Valid(), draft.Draft(), err)
	}
	if err := releasetrust.RequireLatestStable(loaded.snapshot, draft); err == nil {
		t.Error("a draft counts as the latest release")
	}
}

func TestDraftRefusesSymlinkedAsset(t *testing.T) {
	trust, directory, _, _ := fullDraftFixture(t)
	unauthorizeDraft(t, directory)
	asset, moved := filepath.Join(directory, "install.sh"), filepath.Join(t.TempDir(), "install.sh")
	if err := os.Rename(asset, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, asset); err != nil {
		t.Fatal(err)
	}
	if err := run(draftArgs("verify-draft", trust, directory), &bytes.Buffer{}); err == nil {
		t.Error("draft check followed a symlink")
	}
}

func TestPrepareDropsPendingReleaseAndNeedsNewOutput(t *testing.T) {
	trust, directory, f, _ := fullDraftFixture(t)
	unauthorizeDraft(t, directory)
	var metadata releasetrust.Metadata
	readJSON(t, filepath.Join(trust, "metadata.json"), &metadata)
	metadata.PendingRelease = &releasetrust.Release{Version: "9.9.9", Sequence: 9, ManifestSHA256: strings.Repeat("d", 64)}
	var catalog releasetrust.Catalog
	readJSON(t, filepath.Join(trust, "catalog.json"), &catalog)
	raw := testfixture.JSON(t, metadata)
	catalog.StableMetadataSHA256 = releaseidentity.Hash(raw)
	for name, content := range map[string][]byte{"metadata": raw, "catalog": testfixture.JSON(t, catalog)} {
		for file, bytes := range map[string][]byte{name + ".json": content, name + ".sigstore.json": testfixture.Sign(t, f.RecoverySigner, content)} {
			if err := os.WriteFile(filepath.Join(trust, file), bytes, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	out := filepath.Join(t.TempDir(), "proposal")
	if err := run(draftArgs("prepare", trust, directory, "--out", out), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var after releasetrust.Metadata
	readJSON(t, filepath.Join(out, "metadata.json"), &after)
	if after.PendingRelease != nil {
		t.Errorf("pending release carried into the metadata to sign: %+v", after.PendingRelease)
	}
	for _, name := range []string{"metadata.json", "catalog.json"} {
		if err := os.Remove(filepath.Join(out, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(draftArgs("prepare", trust, directory, "--out", out), &bytes.Buffer{}); err == nil {
		t.Error("prepare wrote into an existing directory")
	}
}

// A draft can agree with itself and still not be the next release that main allows.
func TestDraftMustBeTheNextRelease(t *testing.T) {
	trust, directory, _, sign := fullDraftFixture(t)
	unauthorizeDraft(t, directory)
	var candidate releasetrust.Candidate
	readJSON(t, filepath.Join(directory, "release-candidate.json"), &candidate)
	candidate.Sequence++
	var manifest releasetrust.Manifest
	readJSON(t, filepath.Join(directory, "release-manifest.json"), &manifest)
	manifest.ReleaseSequence++
	var policy releasetrust.StablePolicy
	readJSON(t, filepath.Join(directory, "stable-policy.json"), &policy)
	write := func(name, signature string, raw []byte) {
		t.Helper()
		for file, content := range map[string][]byte{name: raw, signature: sign(raw, strings.Repeat("a", 40), "v1.0.0")} {
			if err := os.WriteFile(filepath.Join(directory, file), content, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	bind := func(name string, raw []byte) {
		t.Helper()
		write(name, name+".sigstore.json", raw)
		i := slices.IndexFunc(manifest.Artifacts, func(a releasetrust.Artifact) bool { return a.Name == name })
		manifest.Artifacts[i].SHA256 = string(releaseidentity.Hash(raw))
	}
	bind("release-candidate.json", testfixture.JSON(t, candidate))
	described := manifest
	described.Artifacts = slices.DeleteFunc(slices.Clone(manifest.Artifacts), func(a releasetrust.Artifact) bool { return a.Name == "build-provenance.json" })
	bind("build-provenance.json", testfixture.StableProvenance(t, policy, described))
	write("release-manifest.json", "release-manifest.sigstore.json", testfixture.JSON(t, manifest))
	err := run(draftArgs("verify-draft", trust, directory), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "release sequence 1752") {
		t.Errorf("draft with another sequence: %v", err)
	}
}

// An allowed sequence is not enough: every other field has to be the next one too.
func TestDraftForAnotherVersionIsNotTheNextRelease(t *testing.T) {
	trust, directory := fullDraft(t)
	unauthorizeDraft(t, directory)
	args := draftArgs("verify-draft", trust, directory)
	args[slices.Index(args, "--version")+1] = "1.0.1"
	if err := run(args, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "not the next authorized candidate") {
		t.Fatal(err)
	}
}
