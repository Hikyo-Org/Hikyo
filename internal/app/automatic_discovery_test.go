package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/upgradeassembly"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

type automaticDiscoveryFixture struct {
	t          *testing.T
	root       string
	trust      *trustfixture.Fixture
	options    upgradeassembly.Options
	prepared   map[releaseidentity.Identity]selfupdate.PreparedNightly
	identities []releaseidentity.Identity
	source     upgradecompat.InstalledSource
	fetched    []releaseidentity.Identity
	assembled  int
	forbidden  map[releaseidentity.Identity]bool
	// evidence holds each release's signed documents without payloads.
	evidence  map[releaseidentity.Identity]releasetrust.NightlyMaterial
	evidenced []releaseidentity.Identity
	noPayload map[releaseidentity.Identity]bool
}

// automaticFullDiscovery hides NightlyEvidence, so discovery prepares every
// candidate in full like installers without an evidence-only download.
type automaticFullDiscovery struct{ f *automaticDiscoveryFixture }

func (d automaticFullDiscovery) PrepareNightlySource(ctx context.Context, status updatecheck.Status, expected releaseidentity.Identity) (selfupdate.PreparedNightly, error) {
	return d.f.PrepareNightlySource(ctx, status, expected)
}
func (d automaticFullDiscovery) AssembleNightlyRoute(ctx context.Context, target selfupdate.PreparedNightly, sources []selfupdate.PreparedNightly) (string, error) {
	return d.f.AssembleNightlyRoute(ctx, target, sources)
}

func (f *automaticDiscoveryFixture) NightlyEvidence(_ context.Context, status updatecheck.Status) (releasetrust.NightlyMaterial, error) {
	for identity, material := range f.evidence {
		if identity.Version == status.LatestVersion {
			f.evidenced = append(f.evidenced, identity)
			if f.forbidden[identity] {
				return releasetrust.NightlyMaterial{}, errors.New("unrelated historical evidence unavailable")
			}
			return material, nil
		}
	}
	return releasetrust.NightlyMaterial{}, errors.New("unknown source")
}

func (f *automaticDiscoveryFixture) Releases(context.Context) ([]updatecheck.Release, error) {
	return nil, errors.New("unexpected broad release discovery")
}
func (f *automaticDiscoveryFixture) ReleaseByVersion(_ context.Context, version string) (updatecheck.Release, error) {
	for _, identity := range f.identities {
		if identity.Version == version {
			return updatecheck.Release{Version: version, Prerelease: true, Immutable: true, Assets: []updatecheck.Asset{{Name: "release-manifest.sigstore.json"}}}, nil
		}
	}
	return updatecheck.Release{}, errors.New("unavailable historical release")
}
func (f *automaticDiscoveryFixture) PrepareNightlySource(_ context.Context, status updatecheck.Status, expected releaseidentity.Identity) (selfupdate.PreparedNightly, error) {
	f.fetched = append(f.fetched, expected)
	if f.forbidden[expected] || f.noPayload[expected] {
		return selfupdate.PreparedNightly{}, errors.New("unrelated historical payload unavailable")
	}
	if status.LatestVersion != expected.Version {
		return selfupdate.PreparedNightly{}, errors.New("wrong exact release requested")
	}
	prepared, ok := f.prepared[expected]
	if !ok {
		return prepared, errors.New("unknown source")
	}
	return prepared, nil
}
func (f *automaticDiscoveryFixture) AssembleNightlyRoute(ctx context.Context, target selfupdate.PreparedNightly, sources []selfupdate.PreparedNightly) (string, error) {
	f.assembled++
	options := f.options
	options.OutputDirectory = filepath.Join(f.t.TempDir(), "bundle")
	options.Nightlies = []string{target.Directory}
	for _, source := range sources {
		options.Nightlies = append(options.Nightlies, source.Directory)
	}
	return options.OutputDirectory, upgradeassembly.Assemble(ctx, options)
}

func newAutomaticDiscoveryFixture(t *testing.T) *automaticDiscoveryFixture {
	t.Helper()
	return newAutomaticDiscoveryGraph(t, [][]int{{}, {0}, {1}})
}

func newAutomaticDiscoveryGraph(t *testing.T, predecessors [][]int) *automaticDiscoveryFixture {
	t.Helper()
	f := &automaticDiscoveryFixture{t: t, root: t.TempDir(), prepared: map[releaseidentity.Identity]selfupdate.PreparedNightly{}, forbidden: map[releaseidentity.Identity]bool{}, evidence: map[releaseidentity.Identity]releasetrust.NightlyMaterial{}, noPayload: map[releaseidentity.Identity]bool{}}
	migrations := releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{{Version: 1, SHA256: releaseidentity.Hash([]byte("actual SQL"))}}}
	schema := releaseidentity.Hash([]byte("actual catalog"))
	f.source = upgradecompat.InstalledSource{Identity: releaseidentity.Source{Genesis: releaseidentity.LegacyGenesisV1}, Migrations: migrations, SchemaSHA256: schema}
	materials := []releasetrust.NightlyMaterial{}
	for index := range len(predecessors) {
		declaration := upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.NightlyV1, Version: fmt.Sprintf("1.1.0-nightly.%d", index+1), Sequence: uint64(index + 2), Commit: strings.Repeat("a", 40), Engines: []upgradecompat.EngineDeclaration{{Migrations: migrations, SchemaSHA256: schema, Sources: []upgradecompat.SourceEdge{}}}}
		for _, predecessor := range predecessors[index] {
			declaration.Engines[0].Sources = append(declaration.Engines[0].Sources, upgradecompat.SourceEdge{Source: releaseidentity.Source{Release: f.identities[predecessor]}, Migrations: migrations, SchemaSHA256: schema, Mode: upgradecompat.Maintenance})
		}
		claim := trustfixture.JSON(t, declaration)
		var material releasetrust.NightlyMaterial
		if index == 0 {
			f.trust, material, _ = trustfixture.Nightly(t, claim, false)
		} else {
			material = f.trust.SignNightly(claim, declaration.Version, declaration.Sequence)
		}
		materials = append(materials, material)
		f.identities = append(f.identities, releaseidentity.Identity{Profile: declaration.Profile, Version: declaration.Version, Sequence: declaration.Sequence, Commit: declaration.Commit, CompatibilitySHA256: releaseidentity.Hash(claim), ManifestSHA256: releaseidentity.Hash(material.Manifest)})
	}
	bridge := f.trust.AddBridge(t, releasetrust.BridgeStatement{Schema: releasetrust.LegacyNightlyBridgeSchemaV2, NotAfter: time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second).Format(time.RFC3339), SourceGenesis: releaseidentity.LegacyGenesisV1, Target: f.identities[0], TargetPolicySHA256: releaseidentity.Hash(materials[0].Policy), SourceMigrations: migrations, TargetMigrations: migrations, SourceSchemaSHA256: schema, TargetSchemaSHA256: schema, Mode: "maintenance"})
	write := func(path string, raw []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := f.trust.Material(t)
	for name, raw := range map[string][]byte{"metadata.json": snapshot.Metadata, "metadata.sigstore.json": snapshot.MetadataSignature, "catalog.json": snapshot.Catalog, "catalog.sigstore.json": snapshot.CatalogSignature} {
		write(filepath.Join(f.root, "snapshot", name), raw)
	}
	write(filepath.Join(f.root, "keys", "primary.pub"), f.trust.PrimaryPublic)
	write(filepath.Join(f.root, "bridge", "statement.json"), bridge.Statement)
	write(filepath.Join(f.root, "bridge", "statement.sigstore.json"), bridge.Signature)
	f.options = upgradeassembly.Options{Pinned: f.trust.Pinned, SnapshotDirectory: filepath.Join(f.root, "snapshot"), KeysDirectory: filepath.Join(f.root, "keys"), Bridges: []string{filepath.Join(f.root, "bridge")}}
	for index, material := range materials {
		directory := filepath.Join(f.root, fmt.Sprintf("flat-%d", index))
		for name, reader := range material.Artifacts {
			raw, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(directory, name), raw)
		}
		write(filepath.Join(directory, "release-manifest.json"), material.Manifest)
		write(filepath.Join(directory, "release-manifest.sigstore.json"), material.Bundle)
		options := f.options
		options.Nightlies = []string{directory}
		options.OutputDirectory = filepath.Join(f.root, fmt.Sprintf("bundle-%d", index))
		if err := upgradeassembly.Assemble(t.Context(), options); err != nil {
			t.Fatal(err)
		}
		identity := f.identities[index]
		f.evidence[identity] = releasetrust.NightlyMaterial{Manifest: material.Manifest, Bundle: material.Bundle, Policy: material.Policy, TrustedRoot: material.TrustedRoot, Compatibility: material.Compatibility}
		f.prepared[identity] = selfupdate.PreparedNightly{Identity: identity, Directory: directory, BundleDirectory: options.OutputDirectory}
	}
	return f
}

func (f *automaticDiscoveryFixture) inspection(index int) *automaticTestInspection {
	source := f.source.Identity
	absent := index < 0
	if !absent {
		source = releaseidentity.Source{Release: f.identities[index]}
	}
	digest, _ := f.source.Migrations.Digest()
	return &automaticTestInspection{absent: absent, state: upgrade.State{Applied: source, Floor: f.trust.Snapshot(f.t).Floor()}, installed: upgrade.InstalledSource{Source: source, MigrationDigest: digest, SchemaDigest: f.source.SchemaSHA256, InstanceID: "actual-installation"}}
}

func TestAutomaticDiscoveryNoopDoesNotFetchHistoricalPredecessors(t *testing.T) {
	f := newAutomaticDiscoveryFixture(t)
	for _, identity := range f.identities[:2] {
		f.forbidden[identity] = true
	}
	result, err := discoverAutomaticRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[2]], f.trust.Pinned, f.inspection(2), releaseidentity.SQLite, nil)
	if err != nil || len(result.Plan.Steps()) != 0 || len(f.fetched) != 0 || f.assembled != 0 {
		t.Fatalf("same-release restart fetched historical artifacts: %v fetched=%v assemblies=%d", err, f.fetched, f.assembled)
	}
}

func TestAutomaticDiscoveryRecentUpgradeDoesNotFetchAncientHistory(t *testing.T) {
	t.Parallel()
	f := newAutomaticDiscoveryFixture(t)
	f.forbidden[f.identities[0]] = true
	result, err := discoverAutomaticRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[2]], f.trust.Pinned, f.inspection(1), releaseidentity.SQLite, nil)
	if err != nil || len(result.Plan.Steps()) != 1 || !slices.Equal(f.fetched, []releaseidentity.Identity{f.identities[1]}) || f.assembled != 1 {
		t.Fatalf("direct upgrade fetched unrelated predecessor: %v fetched=%v assemblies=%d", err, f.fetched, f.assembled)
	}
}

func TestAutomaticDiscoveryLegacyAndInterruptedRouteKeepExactBridge(t *testing.T) {
	t.Parallel()
	for _, resume := range []bool{false, true} {
		t.Run(fmt.Sprintf("resume=%t", resume), func(t *testing.T) {
			f := newAutomaticDiscoveryFixture(t)
			target := f.prepared[f.identities[1]]
			inspection := f.inspection(-1)
			var previous *automaticJournal
			if resume {
				full, err := f.AssembleNightlyRoute(t.Context(), target, []selfupdate.PreparedNightly{f.prepared[f.identities[0]]})
				if err != nil {
					t.Fatal(err)
				}
				bundle, err := upgradebundle.Load(t.Context(), full, f.trust.Pinned, releaseidentity.SnapshotFloor{})
				if err != nil {
					t.Fatal(err)
				}
				bundle = bundle.WithBridgeRevocations(noRevokedBridges)
				plan, err := bundle.Plan(f.source, target.Identity)
				if err != nil {
					t.Fatal(err)
				}
				previous = &automaticJournal{Phase: "schema-applied", Target: target.Identity, Source: f.source, Instance: "actual-installation", Route: plan.Digest(), Hop: 1}
				inspection = f.inspection(0)
				// Original-route recovery must not mistake the intermediate database for
				// a new independent upgrade and invalidate the accepted backup route.
				inspection.installed.InstanceID = "must-not-inspect-new-source"
				f.assembled = 0
			}
			result, err := discoverAutomaticRoute(t.Context(), offConfig(t.TempDir()), f, f, target, f.trust.Pinned, inspection, releaseidentity.SQLite, previous)
			if err != nil || len(result.Plan.Steps()) != 2 || len(result.Plan.BridgeDigests()) != 1 || !slices.Equal(f.fetched, []releaseidentity.Identity{f.identities[0]}) {
				t.Fatalf("legacy bridge route unavailable: %v fetched=%v", err, f.fetched)
			}
			// The bridge route and its resume are discovered through evidence first.
			if !slices.Equal(f.evidenced, []releaseidentity.Identity{f.identities[0]}) {
				t.Fatalf("bridge route skipped evidence discovery: %v", f.evidenced)
			}
			if resume && (result.Plan.Digest() != previous.Route || result.Instance != previous.Instance || inspection.installedCalls != 0) {
				t.Fatal("resume replanned from intermediate source")
			}
		})
	}
}

func TestAutomaticDiscoveryRejectsSnapshotBelowInstalledFloorBeforeFetching(t *testing.T) {
	f := newAutomaticDiscoveryFixture(t)
	inspection := f.inspection(1)
	inspection.state.Floor.CatalogSequence++
	if _, err := discoverAutomaticRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[2]], f.trust.Pinned, inspection, releaseidentity.SQLite, nil); err == nil || len(f.fetched) != 0 {
		t.Fatal("stale trust evidence caused historical downloads")
	}
}

func TestAutomaticDiscoveryResolvesShallowAlternativesBeforeLongerHistory(t *testing.T) {
	t.Parallel()
	// The newer predecessor offers a three-hop route, while the older branch
	// offers two. Stop after authenticating the shorter branch and never fetch
	// the unnecessary interior node of the longer branch.
	f := newAutomaticDiscoveryGraph(t, [][]int{{}, {0}, {0}, {2}, {3, 1}})
	f.forbidden[f.identities[2]] = true
	result, err := discoverAutomaticRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[4]], f.trust.Pinned, f.inspection(0), releaseidentity.SQLite, nil)
	if err != nil || len(result.Plan.Steps()) != 2 || result.Plan.Steps()[0].Target != f.identities[1] {
		t.Fatalf("shortest authenticated branch was not selected: %v fetched=%v", err, f.fetched)
	}
	if slices.Contains(f.fetched, f.identities[2]) {
		t.Fatal("downloaded unnecessary longer-route history")
	}
}

func TestAutomaticDiscoveryPreservesDeterministicRouteTieBreak(t *testing.T) {
	t.Parallel()
	f := newAutomaticDiscoveryGraph(t, [][]int{{}, {}, {0}, {0}, {3, 2}})
	f.forbidden[f.identities[1]] = true
	result, err := discoverAutomaticRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[4]], f.trust.Pinned, f.inspection(0), releaseidentity.SQLite, nil)
	if err != nil || len(result.Plan.Steps()) != 2 || result.Plan.Steps()[0].Target != f.identities[2] {
		t.Fatalf("partial graph changed deterministic tie break: %v fetched=%v", err, f.fetched)
	}
	if !slices.Contains(f.evidenced, f.identities[2]) || !slices.Contains(f.evidenced, f.identities[3]) {
		t.Fatal("did not authenticate both relevant shallow branches")
	}
	if !slices.Equal(f.fetched, []releaseidentity.Identity{f.identities[0], f.identities[2]}) || f.assembled != 1 {
		t.Fatalf("downloaded payloads beyond the selected route: fetched=%v assemblies=%d", f.fetched, f.assembled)
	}
}

func TestAutomaticDiscoveryCompleteResumeBundleStillPreparesSelectedExecutables(t *testing.T) {
	t.Parallel()
	for _, unavailable := range []bool{false, true} {
		t.Run(fmt.Sprintf("unavailable=%t", unavailable), func(t *testing.T) {
			f := newAutomaticDiscoveryFixture(t)
			target := f.prepared[f.identities[2]]
			full, err := f.AssembleNightlyRoute(t.Context(), target, []selfupdate.PreparedNightly{f.prepared[f.identities[0]], f.prepared[f.identities[1]]})
			if err != nil {
				t.Fatal(err)
			}
			bundle, err := upgradebundle.Load(t.Context(), full, f.trust.Pinned, releaseidentity.SnapshotFloor{})
			if err != nil {
				t.Fatal(err)
			}
			bundle = bundle.WithBridgeRevocations(noRevokedBridges)
			plan, err := bundle.Plan(f.source, target.Identity)
			if err != nil {
				t.Fatal(err)
			}
			target.BundleDirectory = full
			previous := &automaticJournal{Phase: "schema-applied", Target: target.Identity, Source: f.source, Instance: "actual-installation", Route: plan.Digest(), Hop: 1}
			f.forbidden[f.identities[1]] = unavailable
			inspection := f.inspection(0)
			result, err := discoverAutomaticRoute(t.Context(), offConfig(t.TempDir()), f, f, target, f.trust.Pinned, inspection, releaseidentity.SQLite, previous)
			if unavailable {
				if err == nil {
					t.Fatal("resume accepted missing intermediate executable")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if result.Plan.Digest() != previous.Route || result.Instance != previous.Instance || inspection.installedCalls != 0 {
				t.Fatal("resume changed original route authority")
			}
			for _, step := range result.Plan.Steps() {
				if result.Executables[step.Target].Identity != step.Target {
					t.Fatal("resume omitted authenticated route executable")
				}
			}
			if !slices.Equal(f.fetched, f.identities[:2]) {
				t.Fatalf("unexpected exact payload requests: %v", f.fetched)
			}
			if len(f.evidenced) != 0 {
				t.Fatalf("refetched evidence for releases the bundle already holds: %v", f.evidenced)
			}
		})
	}
}

// An automatic resume is a resume, not a rollback: a journaled route through a bridge the
// stored revocation list withdraws is refused, and the cause says revoked.
func TestAutomaticResumeRefusesARevokedBridge(t *testing.T) {
	t.Parallel()
	// The bundle holds the whole journaled route; 2 is an alternative predecessor
	// outside it, so discovery still has one release left to fetch.
	f := newAutomaticDiscoveryGraph(t, [][]int{{}, {0}, {0}, {1, 2}})
	target := f.prepared[f.identities[3]]
	full, err := f.AssembleNightlyRoute(t.Context(), target, []selfupdate.PreparedNightly{f.prepared[f.identities[0]], f.prepared[f.identities[1]]})
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := upgradebundle.Load(t.Context(), full, f.trust.Pinned, releaseidentity.SnapshotFloor{})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := bundle.WithBridgeRevocations(noRevokedBridges).Plan(f.source, target.Identity)
	if err != nil || len(plan.BridgeDigests()) != 1 {
		t.Fatalf("the fixture route uses one bridge: %v", err)
	}
	target.BundleDirectory = full
	previous := &automaticJournal{Phase: "schema-applied", Target: target.Identity, Source: f.source, Instance: "actual-installation", Route: plan.Digest(), Hop: 1}
	list := trustfixture.JSON(t, releasetrust.RevocationList{Schema: releasetrust.RevocationSchema, Sequence: 1, IssuedAt: time.Now().UTC().Truncate(time.Second).Format(time.RFC3339), TrustRootSHA256: releaseidentity.Hash(f.trust.Pinned.Root), Revoked: plan.BridgeDigests()})
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, "bridge-revocations-store.json"), trustfixture.JSON(t, struct {
		List      []byte `json:"list"`
		Signature []byte `json:"signature"`
	}{list, trustfixture.Sign(t, f.trust.RecoverySigner, list)}), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = discoverAutomaticRoute(t.Context(), offConfig(state), f, f, target, f.trust.Pinned, f.inspection(0), releaseidentity.SQLite, previous)
	if err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("a resume through a revoked bridge must be refused as revoked: %v", err)
	}
	// A later discovery step that fails keeps the revocation cause beside its own.
	f.evidenced, f.forbidden = nil, map[releaseidentity.Identity]bool{f.identities[2]: true}
	_, err = discoverAutomaticRoute(t.Context(), offConfig(state), f, f, target, f.trust.Pinned, f.inspection(0), releaseidentity.SQLite, previous)
	if len(f.evidenced) == 0 || !f.forbidden[f.evidenced[len(f.evidenced)-1]] {
		t.Fatalf("the failing evidence fetch was never reached: %v", f.evidenced)
	}
	if err == nil || !strings.Contains(err.Error(), "recovery bridge revoked") || !strings.Contains(err.Error(), "unrelated historical evidence unavailable") {
		t.Fatalf("a later evidence failure hid the revocation: %v", err)
	}
}

// Shaped like a real gap past the predecessor window: the target declares 1-4,
// and only 1 declares the installed 0. Discovery authenticates every candidate
// by signed evidence alone and downloads payloads only for the selected route,
// which must equal the route found by preparing every candidate in full.
func TestAutomaticDiscoveryFetchesPayloadsOnlyForTheSelectedRoute(t *testing.T) {
	graph := [][]int{{}, {0}, {1}, {1}, {1}, {4, 3, 2, 1}}
	full := newAutomaticDiscoveryGraph(t, graph)
	expected, err := discoverAutomaticRoute(t.Context(), offConfig(t.TempDir()), automaticFullDiscovery{full}, full, full.prepared[full.identities[5]], full.trust.Pinned, full.inspection(0), releaseidentity.SQLite, nil)
	if err != nil || len(full.fetched) != 5 {
		t.Fatalf("full discovery: %v fetched=%v", err, full.fetched)
	}
	f := newAutomaticDiscoveryGraph(t, graph)
	for _, index := range []int{2, 3, 4} {
		f.noPayload[f.identities[index]] = true
	}
	result, err := discoverAutomaticRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[5]], f.trust.Pinned, f.inspection(0), releaseidentity.SQLite, nil)
	if err != nil {
		t.Fatal(err)
	}
	steps := result.Plan.Steps()
	if len(steps) != 2 || steps[0].Target != f.identities[1] || steps[0].Target.Sequence != expected.Plan.Steps()[0].Target.Sequence || steps[1].Target.Sequence != expected.Plan.Steps()[1].Target.Sequence {
		t.Fatalf("evidence discovery chose another route: %v", steps)
	}
	if !slices.Equal(f.fetched, []releaseidentity.Identity{f.identities[0], f.identities[1]}) || f.assembled != 1 || len(f.evidenced) != 5 {
		t.Fatalf("payloads beyond the route: fetched=%v evidenced=%v assemblies=%d", f.fetched, f.evidenced, f.assembled)
	}
	for _, step := range steps {
		if result.Executables[step.Target].Identity != step.Target {
			t.Fatal("route executable missing")
		}
	}
	// The returned bundle is the complete one: it grants admission.
	if _, err := result.Bundle.Admission(f.identities[1]); err != nil {
		t.Fatalf("route bundle is not complete: %v", err)
	}
}

func TestNightlyEvidenceViewPlansButNeverAdmits(t *testing.T) {
	f := newAutomaticDiscoveryFixture(t)
	bundle, err := upgradebundle.Load(t.Context(), f.prepared[f.identities[2]].BundleDirectory, f.trust.Pinned, releaseidentity.SnapshotFloor{})
	if err != nil {
		t.Fatal(err)
	}
	material := f.evidence[f.identities[1]]
	view, err := bundle.WithNightlyEvidence(map[releaseidentity.Identity]releasetrust.NightlyMaterial{f.identities[1]: material})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := view.Admission(f.identities[2]); err == nil {
		t.Fatal("planning-only view granted admission")
	}
	if _, err := view.Release(f.identities[1]); err == nil || view.MaterialDigest() != "" {
		t.Fatal("planning-only view exposed an unverified-payload release")
	}
	if _, err := bundle.WithNightlyEvidence(map[releaseidentity.Identity]releasetrust.NightlyMaterial{f.identities[0]: material}); err == nil {
		t.Fatal("evidence accepted under another identity")
	}
	tampered := material
	tampered.Compatibility = append(slices.Clone(material.Compatibility), ' ')
	if _, err := bundle.WithNightlyEvidence(map[releaseidentity.Identity]releasetrust.NightlyMaterial{f.identities[1]: tampered}); err == nil {
		t.Fatal("evidence accepted altered compatibility bytes")
	}
	if _, err := bundle.Admission(f.identities[2]); err != nil {
		t.Fatalf("the complete bundle stays admissible: %v", err)
	}
}

func TestRouteEvidenceSourceReachesTheWrappedInstaller(t *testing.T) {
	if _, ok := routeEvidenceSource(unattendedRouteInstaller{&selfupdate.Installer{}}); !ok {
		t.Fatal("unattended routes lost evidence-only discovery")
	}
	if _, ok := routeEvidenceSource(stagedSecurityInstaller{}); ok {
		t.Fatal("cached security routes must keep full preparation")
	}
}
