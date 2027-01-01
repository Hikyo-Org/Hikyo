package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/disclose"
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
			return updatecheck.Release{Version: version, Prerelease: identity.Profile == releaseidentity.NightlyV1, Immutable: true, Assets: []updatecheck.Asset{{Name: "release-manifest.sigstore.json"}}}, nil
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
	for _, release := range append([]selfupdate.PreparedNightly{target}, sources...) {
		if release.Identity.Profile == releaseidentity.NightlyV1 {
			options.Nightlies = append(options.Nightlies, release.Directory)
		} else {
			options.Releases = append(options.Releases, release.Directory)
		}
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
	return &automaticTestInspection{absent: absent, state: upgrade.State{ReleaseRootDigest: releaseidentity.Hash(f.trust.Pinned.Root), Applied: source, Floor: f.trust.Snapshot(f.t).Floor()}, installed: upgrade.InstalledSource{Source: source, MigrationDigest: digest, SchemaDigest: f.source.SchemaSHA256, InstanceID: "actual-installation"}}
}

func TestAutomaticDiscoveryNoopDoesNotFetchHistoricalPredecessors(t *testing.T) {
	f := newAutomaticDiscoveryFixture(t)
	for _, identity := range f.identities[:2] {
		f.forbidden[identity] = true
	}
	result, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[2]], f.trust.Pinned, f.inspection(2), releaseidentity.SQLite, nil)
	if err != nil || len(result.Plan.Steps()) != 0 || len(f.fetched) != 0 || f.assembled != 0 {
		t.Fatalf("same-release restart fetched historical artifacts: %v fetched=%v assemblies=%d", err, f.fetched, f.assembled)
	}
}

func TestAutomaticDiscoveryRecentUpgradeDoesNotFetchAncientHistory(t *testing.T) {
	t.Parallel()
	f := newAutomaticDiscoveryFixture(t)
	f.forbidden[f.identities[0]] = true
	result, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[2]], f.trust.Pinned, f.inspection(1), releaseidentity.SQLite, nil)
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
			result, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), f, f, target, f.trust.Pinned, inspection, releaseidentity.SQLite, previous)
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
	if _, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[2]], f.trust.Pinned, inspection, releaseidentity.SQLite, nil); err == nil || len(f.fetched) != 0 {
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
	result, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[4]], f.trust.Pinned, f.inspection(0), releaseidentity.SQLite, nil)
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
	result, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[4]], f.trust.Pinned, f.inspection(0), releaseidentity.SQLite, nil)
	if err != nil || len(result.Plan.Steps()) != 2 || result.Plan.Steps()[0].Target != f.identities[2] {
		t.Fatalf("partial graph changed deterministic tie break: %v fetched=%v", err, f.fetched)
	}
	// 3 can only tie as a first hop above 2, so the planner can never pick it.
	if !slices.Equal(f.evidenced, []releaseidentity.Identity{f.identities[0], f.identities[2]}) {
		t.Fatalf("fetched evidence that cannot change the route: %v", f.evidenced)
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
			result, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), f, f, target, f.trust.Pinned, inspection, releaseidentity.SQLite, previous)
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
	_, err = discoverReleaseRoute(t.Context(), offConfig(state), f, f, target, f.trust.Pinned, f.inspection(0), releaseidentity.SQLite, previous)
	if err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("a resume through a revoked bridge must be refused as revoked: %v", err)
	}
	// A later discovery step that fails keeps the revocation cause beside its own.
	f.evidenced, f.forbidden = nil, map[releaseidentity.Identity]bool{f.identities[2]: true}
	_, err = discoverReleaseRoute(t.Context(), offConfig(state), f, f, target, f.trust.Pinned, f.inspection(0), releaseidentity.SQLite, previous)
	if len(f.evidenced) == 0 || !f.forbidden[f.evidenced[len(f.evidenced)-1]] {
		t.Fatalf("the failing evidence fetch was never reached: %v", f.evidenced)
	}
	if err == nil || !strings.Contains(err.Error(), "recovery bridge revoked") || !strings.Contains(err.Error(), "unrelated historical evidence unavailable") {
		t.Fatalf("a later evidence failure hid the revocation: %v", err)
	}
}

// fullGraphPlan is the oracle: the planner over a bundle holding every release.
func (f *automaticDiscoveryFixture) fullGraphPlan(target, installed int) upgradecompat.Plan {
	f.t.Helper()
	others := []selfupdate.PreparedNightly{}
	for index, identity := range f.identities {
		if index != target {
			others = append(others, f.prepared[identity])
		}
	}
	directory, err := f.AssembleNightlyRoute(f.t.Context(), f.prepared[f.identities[target]], others)
	if err != nil {
		f.t.Fatal(err)
	}
	bundle, err := upgradebundle.Load(f.t.Context(), directory, f.trust.Pinned, releaseidentity.SnapshotFloor{})
	if err != nil {
		f.t.Fatal(err)
	}
	bundle = bundle.WithBridgeRevocations(noRevokedBridges)
	for _, candidate := range bundle.Sources(releaseidentity.SQLite) {
		if candidate.Identity == (releaseidentity.Source{Release: f.identities[installed]}) {
			plan, err := bundle.Plan(candidate, f.identities[target])
			if err != nil {
				f.t.Fatal(err)
			}
			return plan
		}
	}
	f.t.Fatal("installed release absent from the full graph")
	return upgradecompat.Plan{}
}

// Discovery stops once no unfetched candidate can change the planner's choice,
// and downloads payloads only for that route. The route must equal the
// planner's choice over the complete graph.
func TestAutomaticDiscoveryMatchesTheFullGraphWithFewestFetches(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		graph     [][]int
		installed int
		evidence  []int
	}{
		// The real 117 -> 144 shape: the target's window 2-5 misses the installed
		// 1, which only 2 declares. Fetch the installed 1, then 2; 3-5 cannot win.
		{"past the predecessor window", [][]int{{}, {0}, {1}, {2}, {2}, {2}, {5, 4, 3, 2}}, 1, []int{1, 2}},
		// The fixture's legacy bridge targets 0, so the installed 0 is known first.
		{"shorter branch beats lower branch", [][]int{{}, {0}, {0}, {2}, {3, 1}}, 0, []int{0, 1}},
		{"three-hop tie goes to the lowest first hop", [][]int{{}, {0}, {0}, {1}, {2}, {4, 3}}, 0, []int{0, 3, 4, 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newAutomaticDiscoveryGraph(t, test.graph)
			target := len(test.graph) - 1
			want := f.fullGraphPlan(target, test.installed)
			f.assembled = 0
			result, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[target]], f.trust.Pinned, f.inspection(test.installed), releaseidentity.SQLite, nil)
			if err != nil {
				t.Fatal(err)
			}
			if result.Plan.Digest() != want.Digest() {
				t.Fatalf("discovery chose %v, the full graph plans %v", result.Plan.Steps(), want.Steps())
			}
			evidenced := []releaseidentity.Identity{}
			for _, index := range test.evidence {
				evidenced = append(evidenced, f.identities[index])
			}
			if !slices.Equal(f.evidenced, evidenced) {
				t.Fatalf("evidence fetched %v, want %v", f.evidenced, evidenced)
			}
			payloads := []releaseidentity.Identity{f.identities[test.installed]}
			for _, step := range want.Steps()[:len(want.Steps())-1] {
				payloads = append(payloads, step.Target)
			}
			if !slices.Equal(f.fetched, payloads) || f.assembled != 1 {
				t.Fatalf("payloads %v assemblies=%d, want %v once", f.fetched, f.assembled, payloads)
			}
			for _, step := range want.Steps() {
				if result.Executables[step.Target].Identity != step.Target {
					t.Fatalf("route executable %s missing", step.Target.Version)
				}
				if _, err := result.Bundle.Admission(step.Target); err != nil {
					t.Fatalf("route bundle is not complete: %v", err)
				}
			}
		})
	}
}

func TestRouteSettledOnlyWhenNoCandidateCanWin(t *testing.T) {
	t.Parallel()
	f := newAutomaticDiscoveryGraph(t, [][]int{{}, {0}, {1}, {1}})
	plan := f.fullGraphPlan(3, 0) // 0 -> 1 -> 3: two steps, first hop sequence 3
	first := plan.Steps()[0].Target
	at := func(sequence uint64) releaseidentity.Identity {
		return releaseidentity.Identity{Version: fmt.Sprint(sequence), Sequence: sequence}
	}
	for _, test := range []struct {
		name    string
		depth   int
		seq     uint64
		settled bool
	}{
		{"shallower could be shorter", 0, first.Sequence + 5, false},
		{"lower first hop could win the tie", 1, first.Sequence - 1, false},
		{"equal sequence is equivocation, not a loss", 1, first.Sequence, false},
		{"higher first hop loses the tie", 1, first.Sequence + 1, true},
		{"deeper only yields longer routes", 2, 1, true},
	} {
		reference := at(test.seq)
		if got := routeSettled(plan, []releaseidentity.Identity{reference}, map[releaseidentity.Identity]int{reference: test.depth}); got != test.settled {
			t.Errorf("%s: settled=%t", test.name, got)
		}
	}
	if !routeSettled(plan, nil, nil) {
		t.Error("no references left must settle")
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
	declaration, err := upgradecompat.Parse(material.Compatibility)
	if err != nil {
		t.Fatal(err)
	}
	declaration.Commit = strings.Repeat("b", 40) // another release at sequence 3
	claim := trustfixture.JSON(t, declaration)
	rival := f.trust.SignNightly(claim, declaration.Version, declaration.Sequence)
	rival.Artifacts = nil
	verified, err := releasetrust.VerifyNightlyManifest(f.trust.Snapshot(t), rival)
	if err != nil || verified.Identity().Sequence != f.identities[1].Sequence || verified.Identity() == f.identities[1] {
		t.Fatalf("rival fixture: %v", err)
	}
	if _, err := view.WithNightlyEvidence(map[releaseidentity.Identity]releasetrust.NightlyMaterial{verified.Identity(): rival}); err == nil || !strings.Contains(err.Error(), "equivocates") {
		t.Fatalf("evidence accepted a second release at one sequence: %v", err)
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

// newSpanDiscoveryFixture holds releases that no declaration references. Each
// target on the shared release line signs only the oldest database it upgrades.
// 0 is a nightly under an older signing policy, 1 a nightly, 2 a stable release,
// 3 a nightly target and 4 a stable target.
func newSpanDiscoveryFixture(t *testing.T) *automaticDiscoveryFixture {
	t.Helper()
	f := &automaticDiscoveryFixture{t: t, root: t.TempDir(), prepared: map[releaseidentity.Identity]selfupdate.PreparedNightly{}, forbidden: map[releaseidentity.Identity]bool{}, evidence: map[releaseidentity.Identity]releasetrust.NightlyMaterial{}, noPayload: map[releaseidentity.Identity]bool{}}
	migrations := releaseidentity.MigrationManifest{Engine: releaseidentity.SQLite, Entries: []releaseidentity.Migration{{Version: 1, SHA256: releaseidentity.Hash([]byte("actual SQL"))}}}
	schema := releaseidentity.Hash([]byte("actual catalog"))
	f.source = upgradecompat.InstalledSource{Identity: releaseidentity.Source{Genesis: releaseidentity.LegacyGenesisV1}, Migrations: migrations, SchemaSHA256: schema}
	var older *trustfixture.Fixture
	f.trust, _, _ = trustfixture.Nightly(t, []byte("unused"), false)
	older, _, _ = trustfixture.Nightly(t, []byte("unused"), false)
	f.trust.Catalog.NightlyPolicies = append(f.trust.Catalog.NightlyPolicies, releaseidentity.Hash(older.NightlyPolicy))
	write := func(path string, raw []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for index, release := range []struct {
		version  string
		sequence uint64
		target   bool
	}{{"1.1.0-nightly.1", 1700, false}, {"1.2.0-nightly.1", 1740, false}, {"1.0.0", 1, false}, {"1.3.0-nightly.1", 1751, true}, {"1.2.0", 1752, true}} {
		declaration := upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: release.version, Sequence: release.sequence, Commit: strings.Repeat("a", 40), Engines: []upgradecompat.EngineDeclaration{{Migrations: migrations, SchemaSHA256: schema, Sources: []upgradecompat.SourceEdge{}}}}
		if strings.Contains(release.version, "nightly") {
			declaration.Profile = releaseidentity.NightlyV1
		}
		if release.target {
			declaration.Engines[0].Sources = []upgradecompat.SourceEdge{{Source: f.source.Identity, Migrations: migrations, SchemaSHA256: schema, Mode: upgradecompat.Maintenance}}
		}
		claim := trustfixture.JSON(t, declaration)
		directory := filepath.Join(f.root, fmt.Sprintf("flat-%d", index))
		var identity releaseidentity.Identity
		if declaration.Profile == releaseidentity.StableV1 {
			signed := f.trust.AddStable(t, release.version, int64(release.sequence), declaration.Commit, claim)
			identity = signed.Identity
			write(filepath.Join(directory, "release-manifest.json"), signed.Material.Manifest)
			write(filepath.Join(directory, "release-manifest.sigstore.json"), signed.Material.ManifestSignature)
			write(filepath.Join(directory, "release-candidate.json"), signed.Material.Candidate)
			write(filepath.Join(directory, releasetrust.CompatibilityArtifact), claim)
		} else {
			signer := f.trust
			if index == 0 {
				signer = older
			}
			material := signer.SignNightly(claim, release.version, release.sequence)
			identity = releaseidentity.Identity{Profile: declaration.Profile, Version: release.version, Sequence: release.sequence, Commit: declaration.Commit, CompatibilitySHA256: releaseidentity.Hash(claim), ManifestSHA256: releaseidentity.Hash(material.Manifest)}
			for name, reader := range material.Artifacts {
				raw, err := io.ReadAll(reader)
				if err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(directory, name), raw)
			}
			write(filepath.Join(directory, "release-manifest.json"), material.Manifest)
			write(filepath.Join(directory, "release-manifest.sigstore.json"), material.Bundle)
			f.evidence[identity] = releasetrust.NightlyMaterial{Manifest: material.Manifest, Bundle: material.Bundle, Policy: material.Policy, TrustedRoot: material.TrustedRoot, Compatibility: material.Compatibility}
		}
		f.identities = append(f.identities, identity)
		f.prepared[identity] = selfupdate.PreparedNightly{Identity: identity, Directory: directory}
	}
	snapshot := f.trust.Material(t)
	for name, raw := range map[string][]byte{"metadata.json": snapshot.Metadata, "metadata.sigstore.json": snapshot.MetadataSignature, "catalog.json": snapshot.Catalog, "catalog.sigstore.json": snapshot.CatalogSignature} {
		write(filepath.Join(f.root, "snapshot", name), raw)
	}
	write(filepath.Join(f.root, "keys", "primary.pub"), f.trust.PrimaryPublic)
	f.options = upgradeassembly.Options{Pinned: f.trust.Pinned, SnapshotDirectory: filepath.Join(f.root, "snapshot"), KeysDirectory: filepath.Join(f.root, "keys")}
	for _, identity := range f.identities[3:] {
		prepared := f.prepared[identity]
		directory, err := f.AssembleNightlyRoute(t.Context(), prepared, nil)
		if err != nil {
			t.Fatal(err)
		}
		prepared.BundleDirectory = directory
		f.prepared[identity] = prepared
	}
	f.assembled = 0
	return f
}

// A declaration names none of these installed releases. Discovery still fetches
// the installed one, and the final bundle plans the route on its own.
func TestAutomaticDiscoverySpansFromAnUnreferencedInstalledRelease(t *testing.T) {
	t.Parallel()
	f := newSpanDiscoveryFixture(t)
	for _, test := range []struct {
		name              string
		installed, target int
		routed            bool
	}{
		{"nightly under an older signing policy to a nightly", 0, 3, true},
		{"stable to a nightly", 2, 3, true},
		{"nightly to a higher stable", 0, 4, true},
		{"nightly to the stable with its own version number", 1, 4, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			installed, target := f.identities[test.installed], f.identities[test.target]
			result, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[target], f.trust.Pinned, f.inspection(test.installed), releaseidentity.SQLite, nil)
			if !test.routed {
				if err == nil || !strings.Contains(err.Error(), "no authenticated upgrade route") {
					t.Fatalf("refused route: %v %v", result.Plan.Steps(), err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			steps := result.Plan.Steps()
			if len(steps) != 1 || steps[0].Source.Release != installed || steps[0].Target != target {
				t.Fatalf("route %v", steps)
			}
			bundle, err := upgradebundle.Load(t.Context(), result.Directory, f.trust.Pinned, releaseidentity.SnapshotFloor{})
			if err != nil {
				t.Fatal(err)
			}
			index := slices.IndexFunc(bundle.Sources(releaseidentity.SQLite), func(candidate upgradecompat.InstalledSource) bool {
				return candidate.Identity == releaseidentity.Source{Release: installed}
			})
			if index < 0 {
				t.Fatal("final bundle lacks the installed release")
			}
			again, err := bundle.Plan(bundle.Sources(releaseidentity.SQLite)[index], target)
			if err != nil || again.Digest() != result.Plan.Digest() {
				t.Fatalf("the final bundle alone does not plan the same route: %v", err)
			}
		})
	}
}

func TestAutomaticDiscoveryRefusesWithoutTheInstalledReleaseEvidence(t *testing.T) {
	t.Parallel()
	f := newSpanDiscoveryFixture(t)
	f.forbidden[f.identities[0]] = true
	result, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[3]], f.trust.Pinned, f.inspection(0), releaseidentity.SQLite, nil)
	if err == nil || !strings.Contains(err.Error(), "authenticate the installed release 1.1.0-nightly.1") || result.Plan.Valid() {
		t.Fatalf("route without the installed release evidence: %v", err)
	}
}

// A fetch that fails for another release must not blame the installed one.
func TestAutomaticDiscoveryNamesOnlyTheFailedInstalledRelease(t *testing.T) {
	t.Parallel()
	f := newAutomaticDiscoveryFixture(t)
	f.forbidden[f.identities[1]] = true
	_, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), f, f, f.prepared[f.identities[2]], f.trust.Pinned, f.inspection(0), releaseidentity.SQLite, nil)
	if err == nil || !strings.Contains(err.Error(), "unrelated historical evidence unavailable") || strings.Contains(err.Error(), "authenticate the installed release") {
		t.Fatalf("another release's failure: %v", err)
	}
	// A stable release is fetched in full, on the other failure path.
	span := newSpanDiscoveryFixture(t)
	span.forbidden[span.identities[2]] = true
	_, err = discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), span, span, span.prepared[span.identities[3]], span.trust.Pinned, span.inspection(2), releaseidentity.SQLite, nil)
	if err == nil || !strings.Contains(err.Error(), "authenticate the installed release 1.0.0") {
		t.Fatalf("failed installed stable release: %v", err)
	}
}

// hostInstaller is the installer as a host upgrade holds it: it prepares both
// profiles, and does not embed the fixture, so the nightly-only methods stay hidden.
type hostInstaller struct {
	f        *automaticDiscoveryFixture
	prepared []string
}

func (i *hostInstaller) PrepareRelease(_ context.Context, status updatecheck.Status) (selfupdate.PreparedNightly, error) {
	i.prepared = append(i.prepared, "release "+status.LatestVersion)
	return selfupdate.PreparedNightly{}, nil
}
func (i *hostInstaller) PrepareReleaseSource(ctx context.Context, status updatecheck.Status, expected releaseidentity.Identity) (selfupdate.PreparedNightly, error) {
	i.prepared = append(i.prepared, "source "+expected.Version)
	if i.f == nil {
		return selfupdate.PreparedNightly{Identity: expected}, nil
	}
	return i.f.PrepareNightlySource(ctx, status, expected)
}
func (i *hostInstaller) AssembleReleaseRoute(ctx context.Context, target selfupdate.PreparedNightly, sources []selfupdate.PreparedNightly) (string, error) {
	return i.f.AssembleNightlyRoute(ctx, target, sources)
}

func TestPrepareAutomaticTargetAcceptsEitherProfile(t *testing.T) {
	t.Parallel()
	releases := publishedReleases{{Version: "1.2.0", Immutable: true}}
	target := releaseidentity.Identity{Profile: releaseidentity.StableV1, Version: "1.2.0", Sequence: 1751, Commit: strings.Repeat("a", 40), CompatibilitySHA256: releaseidentity.Hash([]byte("claim")), ManifestSHA256: releaseidentity.Hash([]byte("manifest"))}
	for _, test := range []struct {
		name     string
		expected *releaseidentity.Identity
		previous *automaticJournal
		want     string
	}{
		{"selected version", nil, nil, "release 1.2.0"},
		{"after a completed upgrade", nil, &automaticJournal{Phase: "complete", Target: target}, "release 1.2.0"},
		{"unfinished upgrade", nil, &automaticJournal{Phase: "proved", Target: target}, "source 1.2.0"},
		{"exact identity", &target, nil, "source 1.2.0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			installer := &hostInstaller{}
			if _, err := prepareAutomaticTarget(t.Context(), releases, installer, io.Discard, "1.2.0", test.expected, test.previous); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(installer.prepared, []string{test.want}) {
				t.Fatalf("prepared %v, want %s", installer.prepared, test.want)
			}
		})
	}
}

func TestDiscoverConfirmedRouteAsksOnlyForANewSelection(t *testing.T) {
	t.Parallel()
	f := newSpanDiscoveryFixture(t)
	target := f.prepared[f.identities[3]]
	asked := 0
	discover := func(previous *automaticJournal, expected *releaseidentity.Identity) (automaticRoute, error) {
		return discoverConfirmedRoute(t.Context(), offConfig(t.TempDir()), &hostInstaller{f: f}, f, target, f.trust.Pinned, f.inspection(2), releaseidentity.SQLite, previous, expected, "", func(string) (bool, error) {
			asked++
			return false, nil
		})
	}
	route, err := discover(nil, nil)
	if err == nil || !strings.Contains(err.Error(), "declined: nothing changed") || asked != 1 {
		t.Fatalf("new selection: asked %d times, %v", asked, err)
	}
	unfinished := &automaticJournal{Phase: "preparing", Target: target.Identity, Route: route.Plan.Digest()}
	if _, err := discover(unfinished, nil); err != nil || asked != 1 {
		t.Fatalf("unfinished upgrade: asked %d times, %v", asked, err)
	}
	if _, err := discover(nil, &target.Identity); err != nil || asked != 1 {
		t.Fatalf("exact identity: asked %d times, %v", asked, err)
	}
}

type publishedReleases []updatecheck.Release

func (p publishedReleases) Releases(context.Context) ([]updatecheck.Release, error) { return p, nil }
func (p publishedReleases) ReleaseByVersion(_ context.Context, version string) (updatecheck.Release, error) {
	for _, release := range p {
		if release.Version == version {
			return release, nil
		}
	}
	return updatecheck.Release{}, errors.New("unknown release")
}

func TestSelectAutomaticReleaseByExactVersion(t *testing.T) {
	t.Parallel()
	signed := []updatecheck.Asset{{Name: "release-manifest.sigstore.json"}}
	releases := publishedReleases{
		{Version: "1.2.0", Immutable: true, Assets: signed, URL: "https://example.invalid/v1.2.0"},
		{Version: "1.2.1"},
		{Version: "1.3.0-nightly.1", Prerelease: true, Immutable: true, Assets: signed},
	}
	stable, err := selectAutomaticRelease(t.Context(), releases, "1.2.0")
	if err != nil || stable.Channel != updatecheck.ChannelStable || stable.LatestVersion != "1.2.0" || stable.Prerelease || !reflect.DeepEqual(stable.Assets, signed) || stable.URL != releases[0].URL {
		t.Fatalf("stable selection: %+v %v", stable, err)
	}
	nightly, err := selectAutomaticRelease(t.Context(), releases, "1.3.0-nightly.1")
	if err != nil || nightly.Channel != updatecheck.ChannelNightly {
		t.Fatalf("nightly selection: %+v %v", nightly, err)
	}
	if _, err := selectAutomaticRelease(t.Context(), releases, "1.2.1"); err == nil {
		t.Fatal("mutable stable release selected")
	}
}

func TestConfirmStableToNightly(t *testing.T) {
	t.Parallel()
	identity := func(profile releaseidentity.Profile, version string) releaseidentity.Identity {
		digest := releaseidentity.Hash([]byte(version))
		return releaseidentity.Identity{Profile: profile, Version: version, Sequence: 1751, Commit: strings.Repeat("a", 40), CompatibilitySHA256: digest, ManifestSHA256: digest}
	}
	stable := identity(releaseidentity.StableV1, "1.2.0")
	nightly := identity(releaseidentity.NightlyV1, "1.3.0-nightly.1")
	from := func(identity releaseidentity.Identity) releaseidentity.Source {
		return releaseidentity.Source{Release: identity}
	}
	answer := func(yes bool, err error) func(string) (bool, error) {
		return func(prompt string) (bool, error) {
			if !strings.Contains(prompt, "1.2.0") || !strings.Contains(prompt, "1.3.0-nightly.1") {
				t.Errorf("prompt names no releases: %s", prompt)
			}
			return yes, err
		}
	}
	unasked := func(string) (bool, error) {
		t.Error("asked for a move that needs no answer")
		return false, nil
	}
	for _, test := range []struct {
		name    string
		source  releaseidentity.Source
		target  releaseidentity.Identity
		confirm func(string) (bool, error)
		refusal string
	}{
		{"yes", from(stable), nightly, answer(true, nil), ""},
		{"no", from(stable), nightly, answer(false, nil), "declined: nothing changed"},
		{"no terminal", from(stable), nightly, nil, "from a terminal"},
		{"closed terminal", from(stable), nightly, answer(false, disclose.ErrNoDestination), "from a terminal"},
		{"nightly to nightly", from(nightly), nightly, unasked, ""},
		{"nightly to stable", from(nightly), stable, unasked, ""},
		{"stable to stable", from(stable), stable, unasked, ""},
		{"unsigned installation", releaseidentity.Source{Genesis: releaseidentity.LegacyGenesisV1}, nightly, unasked, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := confirmStableToNightly(test.source, test.target, test.confirm)
			if test.refusal == "" && err != nil || test.refusal != "" && (err == nil || !strings.Contains(err.Error(), test.refusal)) {
				t.Fatalf("got %v, want %q", err, test.refusal)
			}
		})
	}
}
