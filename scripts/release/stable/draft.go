package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
)

// trustDocuments authorize a release. The workflow stages a draft without them.
var trustDocuments = []string{"metadata.json", "metadata.sigstore.json", "catalog.json", "catalog.sigstore.json"}

// verifyDraft authenticates a complete draft that no trust metadata authorizes
// yet, and returns its manifest bytes. It checks the workflow's signature on the
// manifest and on every artifact, every digest, and the closed file set. The
// signed trust metadata, the release layout and the provenance claims are the
// business of verify, which runs before publication.
func verifyDraft(t publicTrust, directory, version, commit string) ([]byte, error) {
	if directory == "" || version == "" || commit == "" {
		return nil, errors.New("directory, expected version and expected commit are required")
	}
	raw, err := readDocument(directory, "release-manifest.json")
	if err != nil {
		return nil, err
	}
	signature, err := readDocument(directory, "release-manifest.sigstore.json")
	if err != nil {
		return nil, err
	}
	if err := t.snapshot.VerifyStableWorkflowBlob(version, commit, signature, raw); err != nil {
		return nil, fmt.Errorf("manifest signature: %w", err)
	}
	var manifest releasetrust.Manifest
	if err := definitions.DecodeStrict(raw, &manifest); err != nil {
		return nil, err
	}
	expected, err := nextCandidate(t, version, commit)
	if err != nil {
		return nil, err
	}
	candidateRaw, err := readDocument(directory, "release-candidate.json")
	if err != nil {
		return nil, err
	}
	var candidate releasetrust.Candidate
	if err := definitions.DecodeStrict(candidateRaw, &candidate); err != nil {
		return nil, err
	}
	if candidate != expected || manifest.Schema != "hikyo.dev/release-manifest/v1" || manifest.Version != version || manifest.Tag != "v"+version || manifest.SourceCommit != commit || manifest.ReleaseSequence != candidate.Sequence || manifest.SigningKeyID != keylessID {
		return nil, errors.New("manifest does not match the next authorized candidate")
	}
	if policy, _ := t.snapshot.StablePolicy(); slices.Contains(policy.RevokedManifests, releaseidentity.Hash(raw)) {
		return nil, errors.New("manifest is revoked")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }() // read-only: a close error loses nothing
	allowed := map[string]bool{"release-manifest.json": true, "release-manifest.sigstore.json": true}
	for _, artifact := range manifest.Artifacts {
		if !releaseidentity.SafeName(artifact.Name) || allowed[artifact.Name] || slices.Contains(trustDocuments, artifact.Name) {
			return nil, fmt.Errorf("invalid or duplicate artifact %q", artifact.Name)
		}
		allowed[artifact.Name] = true
		if err := verifyDraftArtifact(t, root, directory, version, commit, artifact); err != nil {
			return nil, fmt.Errorf("%s: %w", artifact.Name, err)
		}
		if !policyArtifact(artifact.Name) {
			allowed[artifact.Name+".sigstore.json"] = true
		}
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !allowed[entry.Name()] || !entry.Type().IsRegular() {
			return nil, fmt.Errorf("unexpected or nonregular release asset %s", entry.Name())
		}
	}
	if len(entries) != len(allowed) {
		return nil, errors.New("release draft has missing files")
	}
	return raw, nil
}

// policyArtifact names the delegation itself, which the recovery key signed.
func policyArtifact(name string) bool {
	return name == "stable-policy.json" || name == "stable-policy.sigstore.json"
}

func verifyDraftArtifact(t publicTrust, root *os.Root, directory, version, commit string, artifact releasetrust.Artifact) error {
	file, err := root.Open(artifact.Name)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }() // read-only: a close error loses nothing
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > releasetrust.MaxArtifactBytes {
		return errors.New("release artifact is not a bounded regular file")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != artifact.SHA256 {
		return errors.New("artifact differs from the signed manifest")
	}
	if policyArtifact(artifact.Name) {
		return nil
	}
	signature, err := readDocument(directory, artifact.Name+".sigstore.json")
	if err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return t.snapshot.VerifyStableWorkflowReader(version, commit, signature, file)
}
