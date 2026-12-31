package selfupdate

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
)

// installedUnderPinnedRoot is a release that strict trust installed, with what a test needs
// to publish later trust lists. The service starts from its own copy of the bundle, outside
// the download cache.
type installedUnderPinnedRoot struct {
	installer *Installer
	status    updatecheck.Status
	fx        *testfixture.PQFixture
	installed PreparedNightly
	responses map[string][]byte
	// publish serves the current list without its PQ evidence, evidence stores that.
	publish, evidence func()
}

func newInstalledUnderPinnedRoot(t *testing.T) installedUnderPinnedRoot {
	t.Helper()
	installer, status, _, fx, identity, responses := signedStableFixture(t)
	testfixture.AttachPQ(t, fx)
	pin, evidence := t.TempDir(), t.TempDir()
	f := installedUnderPinnedRoot{installer: installer, status: status, fx: fx, responses: responses}
	f.evidence = func() {
		installer.config.ReleaseTrust = fx.TrustSettings(t, pin, evidence, identity.ManifestSHA256)
	}
	f.publish = func() {
		installer.trustFetched = nil // every coordinator run fetches the list again
		m := fx.Material
		for name, raw := range map[string][]byte{"metadata.json": m.Metadata, "metadata.sigstore.json": m.MetadataSignature, "catalog.json": m.Catalog, "catalog.sigstore.json": m.CatalogSignature, "stable-policy.json": m.StablePolicy, "stable-policy.sigstore.json": m.StablePolicySignature} {
			responses[trustURL(name)] = raw
		}
	}
	f.evidence()
	f.publish()
	var err error
	if f.installed, err = installer.PrepareRelease(t.Context(), status); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(t.TempDir(), "bundle")
	if err := os.CopyFS(own, os.DirFS(f.installed.BundleDirectory)); err != nil {
		t.Fatal(err)
	}
	f.installed.BundleDirectory = own
	return f
}

// prepareTarget publishes the current list and records it, as preparing the target does. The
// fixture builds no archive for the second release, so any release admitted under it serves.
func (f installedUnderPinnedRoot) prepareTarget(t *testing.T) {
	t.Helper()
	f.evidence()
	f.publish()
	snapshot, err := releasetrust.VerifySnapshot(f.fx.Pinned, f.fx.Material, releasetrust.SnapshotFloor{})
	if err != nil {
		t.Fatal(err)
	}
	release, err := releasetrust.VerifyStable(snapshot, f.fx.Stable)
	if err != nil {
		t.Fatal(err)
	}
	target := releasetrust.NewReleaseAdmission(snapshot, f.fx.Material, release, f.fx.Stable.Manifest)
	target.Preparation = true
	if err := f.installer.admit(target); err != nil {
		t.Fatal(err)
	}
}

// The classical signatures alone must not move anything that a later, honest list is
// measured against: the floor in the cache, or the bundles.
func TestAListWithoutPQEvidenceMovesNoClassicalFloor(t *testing.T) {
	f := newInstalledUnderPinnedRoot(t)
	f.fx.SecondRelease(t)
	f.prepareTarget(t)
	state := func() string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(f.installer.config.StateDir, "stable-prepared-trust.json"))
		bundles, globErr := filepath.Glob(filepath.Join(f.installer.config.StateDir, "bundle-*"))
		if err := errors.Join(err, globErr); err != nil {
			t.Fatal(err)
		}
		return string(raw) + strings.Join(bundles, "\n")
	}
	before, honest := state(), f.fx.Metadata.Sequence+1

	f.fx.Reissue(t, honest+1000)
	f.publish()
	if proven, err := f.installer.VerifyInstalledRelease(t.Context(), f.installed, releaseidentity.SnapshotFloor{}); !errors.Is(err, releasetrust.ErrPQMissing) {
		t.Fatalf("a list without PQ evidence: %+v %v", proven, err)
	}
	if after := state(); after != before {
		t.Fatalf("the refused list changed the cache from\n%s\nto\n%s", before, after)
	}

	f.fx.Reissue(t, honest)
	f.evidence()
	f.publish()
	if _, err := f.installer.VerifyInstalledRelease(t.Context(), f.installed, releaseidentity.SnapshotFloor{}); err != nil {
		t.Fatalf("proof under the honest list: %v", err)
	}
	if _, err := f.installer.PrepareRelease(t.Context(), f.status); err != nil {
		t.Fatalf("preparation under the honest list: %v", err)
	}
}

// One nightly in a route brings the nightly policy into the list. A stable release beside it
// must not then need PQ evidence for that policy, which nothing else asks of it.
func TestAStableReleaseBesideANightlyNeedsNoEvidenceForTheNightlyPolicy(t *testing.T) {
	f := newInstalledUnderPinnedRoot(t)
	var policy releasetrust.StablePolicy
	if err := definitions.DecodeStrict(f.fx.Material.StablePolicy, &policy); err != nil {
		t.Fatal(err)
	}
	nightly := policy.NightlyPolicy
	nightly.Schema, nightly.ProtectedRef = "hikyo.dev/nightly-policy/v1", "refs/heads/main"
	raw := testfixture.JSON(t, nightly)
	policy.NightlyPolicies = []releaseidentity.Digest{releaseidentity.Hash(raw)}
	f.fx.Material.StablePolicy = testfixture.JSON(t, policy)
	f.fx.Material.StablePolicySignature = testfixture.Sign(t, f.fx.RecoverySigner, f.fx.Material.StablePolicy)
	f.fx.Catalog.NightlyPolicies, f.fx.Catalog.StablePolicySHA256 = policy.NightlyPolicies, releaseidentity.Hash(f.fx.Material.StablePolicy)
	f.fx.Reissue(t, f.fx.Metadata.Sequence+1)
	f.evidence()
	f.publish()
	f.responses[trustURL("nightly/policy.json")] = raw

	pinned, err := f.installer.preparedPinnedTrust()
	if err != nil {
		t.Fatal(err)
	}
	material, snapshot, err := f.installer.downloadSnapshot(t.Context(), pinned, releaseidentity.SnapshotFloor{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.installer.assembleReleaseEvidence(t.Context(), []PreparedNightly{f.installed}, material, snapshot, pinned); err != nil {
		t.Fatal(err)
	}
}

// The native security coordinator proves the installed release, prepares a target in the
// same cache, and proves the installed release again. Every release publishes a newer
// trust list, which strict trust then requires.
func TestInstalledReleaseIsProvenAfterATargetBroughtANewerTrustList(t *testing.T) {
	f := newInstalledUnderPinnedRoot(t)
	installer, fx, installed, identity, responses := f.installer, f.fx, f.installed, f.installed.Identity, f.responses
	if _, err := installer.VerifyInstalledRelease(t.Context(), installed, releaseidentity.SnapshotFloor{}); err != nil {
		t.Fatalf("before the target: %v", err)
	}

	fx.SecondRelease(t)
	f.prepareTarget(t)

	// The proof must not tell anybody which release is installed.
	for url := range responses {
		if strings.Contains(url, "/releases/") {
			delete(responses, url)
		}
	}
	proven, err := installer.VerifyInstalledRelease(t.Context(), installed, releaseidentity.SnapshotFloor{})
	if err != nil {
		t.Fatalf("after the target: %v", err)
	}
	if proven.Identity != identity || proven.BinarySHA256 != installed.BinarySHA256 || proven.BundleDirectory == installed.BundleDirectory {
		t.Fatalf("proof %+v of %+v", proven, installed)
	}
	if _, err := installer.VerifyCachedRelease(t.Context(), installed, releaseidentity.SnapshotFloor{}); !errors.Is(err, releasetrust.ErrPQRollback) {
		t.Fatalf("the older list was accepted: %v", err)
	}

	// Without a network, the bundle that is now in the cache proves it again, also after
	// the cleanup that follows a failed update.
	installer.RetainBundle(proven.BundleDirectory)
	if err := errors.Join(installer.PruneNightlyScratch(t.Context()), installer.PruneNightlyCache(t.Context(), identity)); err != nil {
		t.Fatal(err)
	}
	installer.trustFetched = nil
	online := maps.Clone(responses)
	clear(responses)
	offline, err := installer.VerifyInstalledRelease(t.Context(), installed, releaseidentity.SnapshotFloor{})
	if err != nil || offline != proven {
		t.Fatalf("without a network: %+v %v", offline, err)
	}
	maps.Copy(responses, online)

	// The next target makes that bundle too old as well. The list then no longer authorizes
	// the installed release: that decides, not a kept bundle.
	fx.Reissue(t, fx.Metadata.Sequence+1)
	f.prepareTarget(t)
	fx.Metadata.Releases = fx.Metadata.Releases[1:]
	fx.Reissue(t, fx.Metadata.Sequence+1)
	f.evidence()
	f.publish()
	if proven, err := installer.VerifyInstalledRelease(t.Context(), installed, releaseidentity.SnapshotFloor{}); err == nil || !strings.Contains(err.Error(), "stable manifest absent from current release authorization") {
		t.Fatalf("a withdrawn release was proven: %+v %v", proven, err)
	}
}
