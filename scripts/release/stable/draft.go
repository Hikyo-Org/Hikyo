package main

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
)

// trustDocuments authorize a release. The workflow stages a draft without them.
var trustDocuments = []string{"metadata.json", "metadata.sigstore.json", "catalog.json", "catalog.sigstore.json"}

// verifyDraft runs every check of verify on a complete draft that no trust
// metadata authorizes yet, and returns its manifest digest and candidate. The recovery key signs
// after it, so a check that only verify has would come too late.
func verifyDraft(t publicTrust, directory, version, commit string, published bool) (releaseidentity.Digest, releasetrust.Candidate, error) {
	var candidate releasetrust.Candidate
	if directory == "" || version == "" || commit == "" {
		return "", candidate, errors.New("directory, expected version and expected commit are required")
	}
	var stable releasetrust.StableMaterial
	var policy, policySignature, trustedRoot []byte
	for name, dst := range map[string]*[]byte{
		"release-manifest.json": &stable.Manifest, "release-manifest.sigstore.json": &stable.ManifestSignature,
		"release-candidate.json": &stable.Candidate, "upgrade-compatibility.json": &stable.Compatibility,
		"build-provenance.json": &stable.Provenance, "build-provenance.json.sigstore.json": &stable.ProvenanceSignature,
		"stable-policy.json": &policy, "stable-policy.sigstore.json": &policySignature, "stable-trusted-root.json": &trustedRoot,
	} {
		var err error
		*dst, err = readDocument(directory, name)
		if err != nil {
			return "", candidate, err
		}
	}
	if !bytes.Equal(policy, t.material.StablePolicy) || !bytes.Equal(policySignature, t.material.StablePolicySignature) || !bytes.Equal(trustedRoot, t.material.StableTrustedRoot) {
		return "", candidate, errors.New("draft carries another stable policy or Sigstore root than the trust directory")
	}
	release, err := releasetrust.VerifyStableDraft(t.snapshot, stable)
	if err != nil {
		return "", candidate, err
	}
	// VerifyStableDraft binds the candidate to the manifest, and this binds it to
	// the next release that the trust directory allows.
	if err := definitions.DecodeStrict(stable.Candidate, &candidate); err != nil {
		return "", candidate, err
	}
	expected, err := nextCandidate(t, version, commit, candidate.Sequence)
	if err != nil {
		return "", candidate, err
	}
	if candidate != expected {
		return "", candidate, errors.New("draft is not the next authorized candidate")
	}
	if err := verifyInventory(t.snapshot, release, directory, true, ""); err != nil {
		return "", candidate, err
	}
	if published {
		if err := verifyPublishedOCI(t.snapshot, release, t.material.StableTrustedRoot); err != nil {
			return "", candidate, fmt.Errorf("published OCI subjects: %w", err)
		}
	}
	return release.Identity().ManifestSHA256, candidate, nil
}

// policyArtifact names the delegation itself, which the recovery key signed.
func policyArtifact(name string) bool {
	return name == "stable-policy.json" || name == "stable-policy.sigstore.json"
}
