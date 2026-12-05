package releasetrust_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

func put(t *testing.T, directory, name string, raw []byte) {
	t.Helper()
	path := filepath.Join(directory, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// pinFiles lays out an operator's pinned root and evidence directory.
func pinFiles(t *testing.T, fx *testfixture.PQFixture, release releasetrust.VerifiedRelease) releasetrust.ReleaseTrustSettings {
	t.Helper()
	root, evidence := t.TempDir(), t.TempDir()
	put(t, root, "root.json", fx.RootV2)
	for name, raw := range fx.KeyFiles {
		put(t, root, name, raw)
		put(t, evidence, "keys/"+name, raw)
	}
	snapshot := "snapshots/" + string(releaseidentity.Hash(fx.Material.Metadata)) + "/"
	put(t, evidence, "keyset.json", fx.Sets.Keyset)
	put(t, evidence, "keyset.sigset.json", fx.Sets.KeysetSet)
	put(t, evidence, snapshot+"metadata.sigset.json", fx.Sets.MetadataSet)
	put(t, evidence, snapshot+"catalog.sigset.json", fx.Sets.CatalogSet)
	put(t, evidence, snapshot+"stable-policy.sigset.json", fx.Sets.StablePolicySet)
	put(t, evidence, "releases/"+string(release.Identity().ManifestSHA256)+".sigset.json", fx.ManifestSet)
	return releasetrust.ReleaseTrustSettings{PQRootFile: filepath.Join(root, "root.json"), PQRootSHA256: string(releaseidentity.Hash(fx.RootV2)), PQEvidenceDir: evidence}
}

func admission(t *testing.T, fx *testfixture.PQFixture, statePath string) releasetrust.ReleaseAdmission {
	t.Helper()
	snapshot, err := releasetrust.VerifySnapshot(fx.Pinned, fx.Material, releasetrust.SnapshotFloor{})
	if err != nil {
		t.Fatal(err)
	}
	release, err := releasetrust.VerifyStable(snapshot, fx.Stable)
	if err != nil {
		t.Fatal(err)
	}
	identity := release.Identity()
	return releasetrust.ReleaseAdmission{Mark: releasetrust.ReleaseMark{Sequence: identity.Sequence, Manifest: identity.ManifestSHA256}, ManifestRaw: fx.Stable.Manifest, Snapshot: snapshot, Material: fx.Material, Release: release, StatePath: statePath}
}

func load(t *testing.T, settings releasetrust.ReleaseTrustSettings) releasetrust.ReleasePolicy {
	t.Helper()
	policy, err := releasetrust.LoadReleasePolicy(settings)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestReleaseTrustSettingsFailClosed(t *testing.T) {
	digest := strings.Repeat("a", 64)
	for _, settings := range []releasetrust.ReleaseTrustSettings{
		{Mode: "off"},
		{PQRootFile: "/root.json"},
		{PQRootSHA256: digest},
		{Mode: "compat", PQRootFile: "/root.json", PQRootSHA256: digest},
		{PQRootFile: "/root.json", PQRootSHA256: "abc"},
		{Mode: "strict", PQEvidenceDir: "/evidence"},
		{ApprovedSHA256: digest},
		{Mode: "strict", ApprovedSHA256: digest + ",nope"},
	} {
		if settings.Validate() == nil {
			t.Errorf("accepted %+v", settings)
		}
	}
}

func TestPQPinRequiresWholeRootFingerprintAndCanonicalBytes(t *testing.T) {
	fx := testfixture.NewPQStableWorkflow(t)
	settings := pinFiles(t, fx, admission(t, fx, "").Release)
	load(t, settings)
	wrong := settings
	wrong.PQRootSHA256 = string(releaseidentity.Hash(fx.KeyFiles["recovery-slhdsa-1.pub"]))
	_, err := releasetrust.LoadReleasePolicy(wrong)
	class(t, err, releasetrust.ErrPQScope)
	respaced := append([]byte(" "), fx.RootV2...)
	_, err = releasetrust.NewPQPin(respaced, fx.KeyFiles)
	class(t, err, releasetrust.ErrPQMalformed)
}

func TestStrictAdmissionRequiresPQEvidenceWhenAvailable(t *testing.T) {
	fx := testfixture.NewPQStableWorkflow(t)
	state := filepath.Join(t.TempDir(), "release-trust.json")
	a := admission(t, fx, state)
	settings := pinFiles(t, fx, a.Release)
	if err := load(t, settings).Admit(a); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(releasetrust.PQFloorPath(state)); err != nil {
		t.Fatal(err)
	} else if floor, err := releasetrust.DecodePQFloor(raw); err != nil || floor.ReleaseSequence != 1 {
		t.Fatalf("floor %+v %v", floor, err)
	}
	// A present but stripped release set is refused, and no digest overrides it.
	settings.ApprovedSHA256 = string(a.Mark.Manifest)
	put(t, settings.PQEvidenceDir, "releases/"+string(a.Mark.Manifest)+".sigset.json", fx.Sets.MetadataSet)
	if err := load(t, settings).Admit(a); err == nil {
		t.Fatal("a digest overrode a failed PQ verification")
	}
	// Without evidence, a digest cannot put another release at the PQ-verified
	// sequence; the release already running may still restart.
	raw := []byte(`{"release_sequence":1,"name":"twin"}`)
	twin := releasetrust.ReleaseAdmission{Mark: releasetrust.ReleaseMark{Sequence: 1, Manifest: releaseidentity.Hash(raw)}, ManifestRaw: raw, StatePath: state}
	settings.PQEvidenceDir = ""
	settings.ApprovedSHA256 += "," + string(twin.Mark.Manifest)
	class(t, load(t, settings).Admit(twin), releasetrust.ErrPQRollback)
	// Nor may it be staged, since recording an install cannot tell it apart.
	twin.Preparation = true
	class(t, load(t, settings).Admit(twin), releasetrust.ErrPQRollback)
	a.Installed = a.Mark
	if err := load(t, settings).Admit(a); err != nil {
		t.Fatalf("restart of the running release refused: %v", err)
	}
}

// A classically signed update that ships its own PQ root and a complete,
// self-consistent PQ signature chain gains nothing: only the pinned file is an
// anchor.
func TestStrictAdmissionRefusesInBandPQAnchor(t *testing.T) {
	fx := testfixture.NewPQStableWorkflow(t)
	a := admission(t, fx, "")
	operator := testfixture.NewPQOtherSigner(t)
	settings := pinFiles(t, operator, a.Release)
	attacker := pinFiles(t, fx, a.Release)
	settings.PQEvidenceDir = attacker.PQEvidenceDir
	rootRaw, err := os.ReadFile(attacker.PQRootFile)
	if err != nil {
		t.Fatal(err)
	}
	put(t, settings.PQEvidenceDir, "root.json", rootRaw)
	if err := load(t, settings).Admit(a); err == nil {
		t.Fatal("accepted a PQ chain under an anchor the operator did not pin")
	}
}

func TestStrictDigestGateIsSequenceOnly(t *testing.T) {
	fx := testfixture.NewPQStableWorkflow(t)
	state := filepath.Join(t.TempDir(), "release-trust.json")
	a := admission(t, fx, state)
	if err := (releasetrust.ReleasePolicy{}).Admit(a); err != nil {
		t.Fatalf("compat changed behaviour: %v", err)
	}
	class(t, load(t, releasetrust.ReleaseTrustSettings{Mode: "strict"}).Admit(a), releasetrust.ErrPQMissing)
	at := func(sequence uint64, name string) releasetrust.ReleaseAdmission {
		raw := []byte(fmt.Sprintf(`{"release_sequence":%d,"name":%q}`, sequence, name))
		return releasetrust.ReleaseAdmission{Mark: releasetrust.ReleaseMark{Sequence: sequence, Manifest: releaseidentity.Hash(raw)}, ManifestRaw: raw, StatePath: state}
	}
	five, six, older, twin := at(5, "five"), at(6, "six"), at(4, "four"), at(5, "other five")
	var digests []string
	for _, release := range []releasetrust.ReleaseAdmission{five, six, older, twin} {
		digests = append(digests, string(release.Mark.Manifest))
	}
	policy := load(t, releasetrust.ReleaseTrustSettings{Mode: "strict", ApprovedSHA256: strings.Join(digests, ",")})
	running := func(release releasetrust.ReleaseAdmission) releasetrust.ReleaseAdmission {
		release.Installed = five.Mark
		return release
	}
	for _, release := range []releasetrust.ReleaseAdmission{five, six} {
		if err := policy.Admit(running(release)); err != nil {
			t.Fatal(err)
		}
	}
	for _, release := range []releasetrust.ReleaseAdmission{older, twin} {
		class(t, policy.Admit(running(release)), releasetrust.ErrPQRollback)
	}
	for _, release := range []releasetrust.ReleaseAdmission{five, six, six} {
		if err := policy.RecordInstall(release.Mark, state); err != nil {
			t.Fatal(err)
		}
	}
	for _, release := range []releasetrust.ReleaseAdmission{older, five} {
		class(t, policy.RecordInstall(release.Mark, state), releasetrust.ErrPQRollback)
	}
	relabelled := running(older)
	relabelled.Mark.Sequence = 7
	class(t, policy.Admit(relabelled), releasetrust.ErrPQScope)
	class(t, load(t, releasetrust.ReleaseTrustSettings{Mode: "strict", ApprovedSHA256: digests[0]}).Admit(six), releasetrust.ErrPQMissing)
}

// A valid PQ signature authorises a release, not a move backwards.
func TestStrictPQAdmissionNeverGoesBelowTheInstalledRelease(t *testing.T) {
	fx := testfixture.NewPQStableWorkflow(t)
	a := admission(t, fx, "")
	policy := load(t, pinFiles(t, fx, a.Release))
	for _, installed := range []releasetrust.ReleaseMark{
		{Sequence: a.Mark.Sequence + 1, Manifest: a.Mark.Manifest},
		{Sequence: a.Mark.Sequence, Manifest: releaseidentity.Hash([]byte("another release"))},
	} {
		a.Installed, a.Preparation = installed, false
		class(t, policy.Admit(a), releasetrust.ErrPQRollback)
		a.Preparation = true
		if err := policy.Admit(a); err != nil {
			t.Fatalf("preparation refused: %v", err)
		}
	}
	a.Installed, a.Preparation = a.Mark, false
	if err := policy.Admit(a); err != nil {
		t.Fatalf("restart refused: %v", err)
	}
}

func TestStrictPolicyRefusesAMissingEvidenceDirectory(t *testing.T) {
	fx := testfixture.NewPQStableWorkflow(t)
	settings := pinFiles(t, fx, admission(t, fx, "").Release)
	for _, path := range []string{filepath.Join(settings.PQEvidenceDir, "typo"), settings.PQRootFile} {
		settings.PQEvidenceDir = path
		_, err := releasetrust.LoadReleasePolicy(settings)
		class(t, err, releasetrust.ErrPQScope)
	}
}
