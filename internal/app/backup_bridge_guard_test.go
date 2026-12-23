package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/selfupdate"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/updatecheck"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// bridgedBundle writes an offline bundle whose only route to the target is a
// recovery bridge after one ordinary hop from the installed legacy source.
func bridgedBundle(t *testing.T, source upgradecompat.InstalledSource, notAfter time.Time) (directory string, pinned releasetrust.PinnedTrust, target releaseidentity.Identity, bridge releaseidentity.Digest, from releaseidentity.Identity) {
	t.Helper()
	declare := func(version string, sequence uint64, commit string, sources []upgradecompat.SourceEdge) []byte {
		return trustfixture.JSON(t, upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: sequence, Commit: commit,
			Engines: []upgradecompat.EngineDeclaration{{Migrations: source.Migrations.Clone(), SchemaSHA256: source.SchemaSHA256, Sources: sources}}})
	}
	f := trustfixture.New(t)
	a := f.AddStable(t, "1.0.0", 1, strings.Repeat("a", 40), declare("1.0.0", 1, strings.Repeat("a", 40), []upgradecompat.SourceEdge{{Source: source.Identity, Migrations: source.Migrations.Clone(), SchemaSHA256: source.SchemaSHA256, Mode: upgradecompat.Maintenance}}))
	b := f.AddStable(t, "1.1.0", 2, strings.Repeat("b", 40), declare("1.1.0", 2, strings.Repeat("b", 40), []upgradecompat.SourceEdge{}))
	snapshot := f.Snapshot(t)
	verifiedA, err := releasetrust.VerifyStable(snapshot, a.Material)
	if err != nil {
		t.Fatal(err)
	}
	verifiedB, err := releasetrust.VerifyStable(snapshot, b.Material)
	if err != nil {
		t.Fatal(err)
	}
	raw := trustfixture.JSON(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: notAfter.UTC().Truncate(time.Second).Format(time.RFC3339),
		Source: a.Identity, Target: b.Identity, SourcePolicySHA256: verifiedA.PolicyDigest(), TargetPolicySHA256: verifiedB.PolicyDigest(),
		SourceMigrations: source.Migrations.Clone(), TargetMigrations: source.Migrations.Clone(), SourceSchemaSHA256: source.SchemaSHA256, TargetSchemaSHA256: source.SchemaSHA256, Mode: "maintenance"})
	bridge = releaseidentity.Hash(raw)
	f.Catalog.Bridges, f.Catalog.Sequence = append(f.Catalog.Bridges, bridge), f.Catalog.Sequence+1
	directory, write := writeSignedBundle(t, f, []trustfixture.SignedRelease{a, b}, []releaseidentity.Digest{bridge})
	write("bridges/"+string(bridge)+"/statement.json", raw)
	write("bridges/"+string(bridge)+"/statement.sigstore.json", trustfixture.Sign(t, f.RecoverySigner, raw))
	// The recovery-signed list that revokes the bridge, stored where an installation keeps its last verified list.
	list := trustfixture.JSON(t, releasetrust.RevocationList{Schema: releasetrust.RevocationSchema, Sequence: 1, IssuedAt: time.Now().UTC().Truncate(time.Second).Format(time.RFC3339), TrustRootSHA256: releaseidentity.Hash(f.Pinned.Root), Revoked: []releaseidentity.Digest{bridge}})
	write("revocations/bridge-revocations-store.json", trustfixture.JSON(t, struct {
		List      []byte `json:"list"`
		Signature []byte `json:"signature"`
	}{list, trustfixture.Sign(t, f.RecoverySigner, list)}))
	return directory, f.Pinned, b.Identity, bridge, a.Identity
}

// writeSignedBundle writes the releases as an offline bundle. write adds a file to it.
func writeSignedBundle(t *testing.T, f *trustfixture.Fixture, releases []trustfixture.SignedRelease, bridges []releaseidentity.Digest) (directory string, write func(name string, content []byte)) {
	t.Helper()
	material := f.Material(t)
	index := upgradebundle.Index{Format: upgradebundle.IndexFormat, PrimaryKeyIDs: []string{"test-primary"}, Releases: []upgradebundle.ReleaseEntry{}, Bridges: bridges}
	directory = t.TempDir()
	write = func(name string, content []byte) {
		path := filepath.Join(directory, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, release := range releases {
		index.Releases = append(index.Releases, upgradebundle.ReleaseEntry{Profile: releaseidentity.StableV1, ManifestSHA256: release.Identity.ManifestSHA256})
		root := "releases/" + string(release.Identity.ManifestSHA256) + "/"
		for name, content := range map[string][]byte{"manifest.json": release.Material.Manifest, "manifest.sigstore.json": release.Material.ManifestSignature, "release-candidate.json": release.Material.Candidate, "upgrade-compatibility.json": release.Material.Compatibility} {
			write(root+name, content)
		}
		for name, content := range release.Payloads {
			write(root+name, content)
		}
	}
	for name, content := range map[string][]byte{"index.json": trustfixture.JSON(t, index), "keys/test-primary.pub": f.PrimaryPublic, "metadata.json": material.Metadata, "metadata.sigstore.json": material.MetadataSignature, "catalog.json": material.Catalog, "catalog.sigstore.json": material.CatalogSignature} {
		write(name, content)
	}
	return directory, write
}

// A revoked bridge must stop the export and the drill before anything is
// written, so no operator attestation can be minted for it. Mutating the
// loadGuardedBundle call in either command makes this test fail.
func TestUpgradeExportAndDrillRefuseARevokedBridge(t *testing.T) {
	t.Parallel()
	f := newUpgradeDrillFixture(t, store.EngineSQLite, true, true)
	migrations, err := upgrade.PinnedLegacyManifest(releaseidentity.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	directory, pinned, target, _, _ := bridgedBundle(t, upgradecompat.InstalledSource{Identity: f.source.Source, Migrations: migrations, SchemaSHA256: f.source.SchemaDigest}, time.Now().Add(24*time.Hour))
	_, recipient, err := backup.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	trust := TrustContext{BundleDirectory: directory, Pinned: pinned, Target: target, OperatorPin: f.request.Operator}
	configure := func(state string) *config.Config {
		cfg := &config.Config{Store: config.Datastore{Engine: config.EngineSQLite, Path: f.cfg.Path}, BackupRecipients: []string{recipient}}
		cfg.Upgrade.RevocationCheck, cfg.Upgrade.StateDirectory = "off", state
		return cfg
	}
	revoked := t.TempDir()
	for _, name := range []string{"bridge-revocations-store.json"} {
		raw, err := os.ReadFile(filepath.Join(directory, "revocations", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(revoked, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	clean := t.TempDir()

	custody := t.TempDir()
	write := func(name string, raw []byte) string {
		path := filepath.Join(custody, name)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	receipt := write("receipt.json", f.request.Receipt)
	identity := write("identity.txt", []byte(f.request.Unlock.Identity))
	root := write("root.txt", []byte(crypto.EncodeRootKey(f.root)))
	commands := map[string]func(out string) []string{
		"upgrade-export": func(out string) []string { return []string{"upgrade-export", "--out", out} },
		"upgrade-drill": func(out string) []string {
			return []string{"upgrade-drill", "--from", f.archive, "--receipt", receipt, "--identity-file", identity, "--root-key-file", root,
				"--target-sqlite", filepath.Join(t.TempDir(), "scratch.db"), "--principal", "usr_drill", "--project", "org_drill/prj_drill", "--out", out, "--signing-key", filepath.Join(custody, "absent.key")}
		},
	}
	for name, args := range commands {
		t.Run(name, func(t *testing.T) {
			out := t.TempDir()
			err := RunUpgradeBackup(t.Context(), configure(revoked), append(args(out), "--bundle", directory), new(strings.Builder), trust)
			if err == nil || !strings.Contains(err.Error(), "recovery bridge revoked") {
				t.Fatalf("a revoked bridge must be refused at the guard: %v", err)
			}
			if entries, err := os.ReadDir(out); err != nil || len(entries) != 0 {
				t.Fatalf("a refused command wrote %d files: %v", len(entries), err)
			}
			// Control: with nothing revoked the same command gets past the guard.
			err = RunUpgradeBackup(t.Context(), configure(clean), append(args(t.TempDir()), "--bundle", directory), new(strings.Builder), trust)
			if err != nil && strings.Contains(err.Error(), "recovery bridge") {
				t.Fatalf("an unrevoked bridge must pass the guard: %v", err)
			}
		})
	}
}

// The three route derivations differ only in what they refuse. A new admission
// refuses an expired or revoked bridge; resuming an admitted upgrade ignores
// expiry but not revocation; a security rollback ignores both. The resume and
// rollback call sites (the gate, automatic_release.go, security_rollback.go and
// maintenance_configuration.go) use PlanAdmitted and PlanRollback accordingly.
func TestRouteDerivationsForAdmissionResumeAndRollback(t *testing.T) {
	t.Parallel()
	f := newUpgradeDrillFixture(t, store.EngineSQLite, true, true)
	migrations, err := upgrade.PinnedLegacyManifest(releaseidentity.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	source := upgradecompat.InstalledSource{Identity: f.source.Source, Migrations: migrations, SchemaSHA256: f.source.SchemaDigest}
	for _, c := range []struct {
		name                    string
		notAfter                time.Time
		revoked                 bool
		admission, resume, back string // "" accepts, otherwise the refusal
	}{
		{"live", time.Now().Add(24 * time.Hour), false, "", "", ""},
		{"expired", time.Now().Add(-24 * time.Hour), false, "no authenticated upgrade route", "", ""},
		{"revoked", time.Now().Add(24 * time.Hour), true, "recovery bridge revoked", "recovery bridge revoked", ""},
		{"expired and revoked", time.Now().Add(-24 * time.Hour), true, "no authenticated upgrade route", "recovery bridge revoked", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			directory, pinned, target, bridge, _ := bridgedBundle(t, source, c.notAfter)
			bundle, err := upgradebundle.Load(t.Context(), directory, pinned, releaseidentity.SnapshotFloor{})
			if err != nil {
				t.Fatal(err)
			}
			// The route an admission one hour before not_after journaled.
			journaledPlan, err := bundle.WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return nil, nil }).WithClock(func() time.Time { return c.notAfter.Add(-time.Hour) }).Plan(source, target)
			if err != nil {
				t.Fatal(err)
			}
			journaled := journaledPlan.Digest()
			bundle = bundle.WithBridgeRevocations(func() ([]releaseidentity.Digest, error) {
				if c.revoked {
					return []releaseidentity.Digest{bridge}, nil
				}
				return nil, nil
			})
			check := func(name string, plan upgradecompat.Plan, err error, want string) releaseidentity.Digest {
				t.Helper()
				if want != "" {
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Fatalf("%s: want refusal %q, got %v", name, want, err)
					}
					return ""
				}
				if err != nil || len(plan.BridgeDigests()) != 1 || plan.BridgeDigests()[0] != bridge {
					t.Fatalf("%s: want the bridge route, got %v", name, err)
				}
				return plan.Digest()
			}
			plan, err := bundle.Plan(source, target)
			admission := check("admission", plan, err, c.admission)
			plan, err = bundle.PlanAdmitted(source, target, journaled, nil)
			resume := check("resume", plan, err, c.resume)
			plan, err = bundle.PlanRollback(source, target, journaled, nil)
			back := check("rollback", plan, err, c.back)
			if back == "" || (admission != "" && admission != back) || (resume != "" && resume != back) {
				t.Fatalf("every accepted derivation must name the same route: %s %s %s", admission, resume, back)
			}
		})
	}
}

// installedFrom is a database that already runs the bridge's source release, so
// the route is the single bridge step.
func installedFrom(from releaseidentity.Identity, source upgradecompat.InstalledSource) upgradecompat.InstalledSource {
	source.Identity = releaseidentity.Source{Release: from}
	return source
}

// The security rollback re-derives the journaled route with a throwaway trust
// root through the run's own trust. An expired bridge must not stop it before it
// reads its evidence. (The loaded bundle carries no revocation lookup there, so
// revocation cannot block it either; PlanRollback guarantees that regardless.)
func TestSecurityRollbackRouteCheckIgnoresExpiryAndRevocation(t *testing.T) {
	t.Parallel()
	f := newUpgradeDrillFixture(t, store.EngineSQLite, true, true)
	migrations, err := upgrade.PinnedLegacyManifest(releaseidentity.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ expired, revoked bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		expired, revoked := c.expired, c.revoked
		t.Run(fmt.Sprintf("expired=%t/revoked=%t", expired, revoked), func(t *testing.T) {
			notAfter := time.Now().Add(24 * time.Hour)
			if expired {
				notAfter = time.Now().Add(-24 * time.Hour)
			}
			source := upgradecompat.InstalledSource{Identity: f.source.Source, Migrations: migrations, SchemaSHA256: f.source.SchemaDigest}
			directory, pinned, target, bridge, _ := bridgedBundle(t, source, notAfter)
			bundle, err := upgradebundle.Load(t.Context(), directory, pinned, releaseidentity.SnapshotFloor{})
			if err != nil {
				t.Fatal(err)
			}
			plan, err := bundle.WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return nil, nil }).WithClock(func() time.Time { return notAfter.Add(-time.Hour) }).Plan(source, target)
			if err != nil {
				t.Fatal(err)
			}
			journal := &automaticJournal{Format: hostJournalFormat, Phase: "rolling-back", Target: target, Source: source, Route: plan.Digest(),
				Runtime: hostupgrade.RuntimeEvidence{BundleDirectory: directory, EvidenceDirectory: t.TempDir(), CiphertextPath: filepath.Join(t.TempDir(), "absent.age")}}
			run := securityRollbackRun{database: upgrade.Config{Engine: releaseidentity.SQLite, Path: f.cfg.Path}, scratch: t.TempDir(), journal: journal, trust: pinned}
			if revoked {
				run.revocations = func() ([]releaseidentity.Digest, error) { return []releaseidentity.Digest{bridge}, nil }
			}
			_, err = rollbackFencedSnapshot(t.Context(), &config.Config{}, run)
			if err == nil {
				t.Fatal("the journal names no evidence, so the rollback must stop after the route check")
			}
			if strings.Contains(err.Error(), "journaled route differs") {
				t.Fatalf("an expired or revoked bridge must not stop a security rollback at its route check: %v", err)
			}
			// The journaled route is still checked: a different one is refused.
			journal.Route = releaseidentity.Hash([]byte("another route"))
			if _, err = rollbackFencedSnapshot(t.Context(), &config.Config{}, run); err == nil || !strings.Contains(err.Error(), "journaled route differs") {
				t.Fatalf("a rollback whose journaled route differs must be refused at its route check: %v", err)
			}
		})
	}
}

type noReleases struct{}

func (noReleases) Releases(context.Context) ([]updatecheck.Release, error) {
	return nil, errors.New("unexpected")
}
func (noReleases) ReleaseByVersion(context.Context, string) (updatecheck.Release, error) {
	return updatecheck.Release{}, errors.New("unexpected")
}
func (noReleases) PrepareNightlySource(context.Context, updatecheck.Status, releaseidentity.Identity) (selfupdate.PreparedNightly, error) {
	return selfupdate.PreparedNightly{}, errors.New("unexpected")
}
func (noReleases) AssembleNightlyRoute(context.Context, selfupdate.PreparedNightly, []selfupdate.PreparedNightly) (string, error) {
	return "", errors.New("unexpected")
}

// With the revocation list not published yet (404), the signed not_after is the only
// limit: an unexpired bridge plans with a warning, an expired one has no route. A
// reachable but unusable answer (403) still refuses.
func TestAbsentRevocationListFallsBackToExpiryWithAWarning(t *testing.T) {
	f := newUpgradeDrillFixture(t, store.EngineSQLite, true, true)
	migrations, err := upgrade.PinnedLegacyManifest(releaseidentity.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	source := upgradecompat.InstalledSource{Identity: f.source.Source, Migrations: migrations, SchemaSHA256: f.source.SchemaDigest}
	serve := func(status int) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte("{"))
		}))
		t.Cleanup(server.Close)
		previous := newRevocationFetcher
		newRevocationFetcher = func(string, func(*http.Request) (*url.URL, error)) (bridgerevocation.Fetcher, error) {
			return bridgerevocation.HTTPFetcher{BaseURL: server.URL + "/recovery-revocations", Client: server.Client()}, nil
		}
		t.Cleanup(func() { newRevocationFetcher = previous })
	}
	plan := func(notAfter time.Time) (string, error) {
		var logs bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(previous)
		directory, pinned, target, _, _ := bridgedBundle(t, source, notAfter)
		cfg := &config.Config{}
		cfg.Upgrade.StateDirectory = t.TempDir()
		bundle, err := loadGuardedBundle(t.Context(), cfg, directory, pinned, releaseidentity.SnapshotFloor{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = bundle.Plan(source, target)
		return logs.String(), err
	}
	serve(http.StatusNotFound)
	logs, err := plan(time.Now().Add(24 * time.Hour))
	if err != nil || !strings.Contains(logs, "revocation list is not fresh") || !strings.Contains(logs, "unreachable") {
		t.Fatalf("an unexpired bridge must plan on a 404 with a warning: %v\n%s", err, logs)
	}
	if _, err := plan(time.Now().Add(-24 * time.Hour)); err == nil || !strings.Contains(err.Error(), "no authenticated upgrade route") {
		t.Fatalf("an expired bridge must be refused on a 404: %v", err)
	}
	serve(http.StatusForbidden)
	if _, err := plan(time.Now().Add(24 * time.Hour)); err == nil || !strings.Contains(err.Error(), "recovery bridge revocation check") {
		t.Fatalf("a reachable but unusable answer must refuse: %v", err)
	}
}

func offConfig(state string) *config.Config {
	cfg := &config.Config{}
	cfg.Upgrade.RevocationCheck, cfg.Upgrade.StateDirectory = "off", state
	return cfg
}

// New-admission discovery journals its route, so it plans over a guarded bundle: a
// bridge the stored list revokes is not a route.
func TestNewAdmissionDiscoveryRefusesARevokedBridge(t *testing.T) {
	t.Parallel()
	f := newUpgradeDrillFixture(t, store.EngineSQLite, true, true)
	migrations, err := upgrade.PinnedLegacyManifest(releaseidentity.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	legacy := upgradecompat.InstalledSource{Identity: f.source.Source, Migrations: migrations, SchemaSHA256: f.source.SchemaDigest}
	directory, pinned, target, _, from := bridgedBundle(t, legacy, time.Now().Add(24*time.Hour))
	installed := installedFrom(from, legacy)
	digest, _ := installed.Migrations.Digest()
	inspection := &automaticTestInspection{state: upgrade.State{ReleaseRootDigest: releaseidentity.Hash(pinned.Root), Applied: installed.Identity}, installed: upgrade.InstalledSource{Source: installed.Identity, MigrationDigest: digest, SchemaDigest: installed.SchemaSHA256, InstanceID: "actual-installation"}}
	prepared := selfupdate.PreparedNightly{Identity: target, BundleDirectory: directory}
	state := t.TempDir()
	if result, err := discoverReleaseRoute(t.Context(), offConfig(state), noReleases{}, noReleases{}, prepared, pinned, inspection, releaseidentity.SQLite, nil, true); err != nil || len(result.Plan.BridgeDigests()) != 1 {
		t.Fatalf("with nothing revoked the bridge route is admitted: %v", err)
	}
	// Another recorded root is a manual transition: the unattended path refuses it up front.
	inspection.state.ReleaseRootDigest = releaseidentity.Hash([]byte("another root"))
	if result, err := discoverReleaseRoute(t.Context(), offConfig(state), noReleases{}, noReleases{}, prepared, pinned, inspection, releaseidentity.SQLite, nil, true); !errors.Is(err, errManualRootTransition) || result.Plan.Valid() {
		t.Fatalf("an unattended upgrade must not change the release root: %v", err)
	}
	inspection.state.ReleaseRootDigest = releaseidentity.Hash(pinned.Root)
	for _, name := range []string{"bridge-revocations-store.json"} {
		raw, err := os.ReadFile(filepath.Join(directory, "revocations", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(state, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// With the bridge revoked there is no route; discovery then looks for older
	// releases, which this fixture does not have.
	if result, err := discoverReleaseRoute(t.Context(), offConfig(state), noReleases{}, noReleases{}, prepared, pinned, inspection, releaseidentity.SQLite, nil, true); err == nil || result.Plan.Valid() {
		t.Fatalf("a revoked bridge must not be admitted by discovery: %v", err)
	}
}

// An automatic upgrade interrupted before the bridge's not_after resumes its
// journaled route after it; the journaled digest pins that route.
func TestAutomaticResumeKeepsTheJournaledRouteAfterNotAfter(t *testing.T) {
	t.Parallel()
	f := newUpgradeDrillFixture(t, store.EngineSQLite, true, true)
	migrations, err := upgrade.PinnedLegacyManifest(releaseidentity.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	legacy := upgradecompat.InstalledSource{Identity: f.source.Source, Migrations: migrations, SchemaSHA256: f.source.SchemaDigest}
	directory, pinned, target, _, from := bridgedBundle(t, legacy, time.Now().Add(-24*time.Hour))
	installed := installedFrom(from, legacy)
	bundle, err := upgradebundle.Load(t.Context(), directory, pinned, releaseidentity.SnapshotFloor{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bundle.Plan(installed, target); err == nil {
		t.Fatal("the bridge is expired, so a new admission must have no route")
	}
	plan, err := bundle.WithBridgeRevocations(func() ([]releaseidentity.Digest, error) { return nil, nil }).WithClock(func() time.Time { return time.Now().Add(-48 * time.Hour) }).Plan(installed, target)
	if err != nil || len(plan.BridgeDigests()) != 1 {
		t.Fatalf("the journaled route goes through the bridge: %v", err)
	}
	previous := &automaticJournal{Phase: "schema-applied", Target: target, Source: installed, Instance: "actual-installation", Route: plan.Digest()}
	digest, _ := installed.Migrations.Digest()
	inspection := &automaticTestInspection{state: upgrade.State{ReleaseRootDigest: releaseidentity.Hash(pinned.Root), Applied: installed.Identity}, installed: upgrade.InstalledSource{Source: installed.Identity, MigrationDigest: digest, SchemaDigest: installed.SchemaSHA256, InstanceID: "actual-installation"}}
	prepared := selfupdate.PreparedNightly{Identity: target, BundleDirectory: directory}
	result, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), noReleases{}, noReleases{}, prepared, pinned, inspection, releaseidentity.SQLite, previous, true)
	if err != nil || result.Plan.Digest() != previous.Route {
		t.Fatalf("an upgrade admitted before not_after must resume after it: %v", err)
	}
	// A "preparing" journal is written before any gate admitted its route, so discovery is a
	// new admission: after not_after the bridge is no route, and it refuses while the service
	// still runs.
	preparing := *previous
	preparing.Phase = "preparing"
	if result, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), noReleases{}, noReleases{}, prepared, pinned, inspection, releaseidentity.SQLite, &preparing, true); err == nil || result.Plan.Valid() {
		t.Fatalf("a preparing journal must not carry an expired bridge into the upgrade: %v", err)
	}
	preparing.Target.Version = "9.9.9"
	if _, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), noReleases{}, noReleases{}, prepared, pinned, inspection, releaseidentity.SQLite, &preparing, true); err == nil || !strings.Contains(err.Error(), "pins a different exact target") {
		t.Fatalf("a preparing journal still pins its target: %v", err)
	}
	previous.Route = releaseidentity.Hash([]byte("another route"))
	if _, err := discoverReleaseRoute(t.Context(), offConfig(t.TempDir()), noReleases{}, noReleases{}, prepared, pinned, inspection, releaseidentity.SQLite, previous, true); err == nil {
		t.Fatalf("a resume whose recomputed route differs from the journaled one must be refused: %v", err)
	}
}

// The guard is attached by loadGuardedBundle, and the backup commands and the
// backup admission reach a bundle only through it.
func TestGuardedBundleRefusesARevokedBridgeAndBackupCodeUsesNothingElse(t *testing.T) {
	t.Parallel()
	f := newUpgradeDrillFixture(t, store.EngineSQLite, true, true)
	migrations, err := upgrade.PinnedLegacyManifest(releaseidentity.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	source := upgradecompat.InstalledSource{Identity: f.source.Source, Migrations: migrations, SchemaSHA256: f.source.SchemaDigest}
	directory, pinned, target, _, _ := bridgedBundle(t, source, time.Now().Add(24*time.Hour))
	state := t.TempDir()
	for _, name := range []string{"bridge-revocations-store.json"} {
		raw, err := os.ReadFile(filepath.Join(directory, "revocations", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(state, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{}
	cfg.Upgrade.RevocationCheck, cfg.Upgrade.StateDirectory = "off", state
	bundle, err := loadGuardedBundle(t.Context(), cfg, directory, pinned, releaseidentity.SnapshotFloor{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bundle.Plan(source, target); err == nil || !strings.Contains(err.Error(), "recovery bridge revoked") {
		t.Fatalf("a guarded bundle must refuse a revoked bridge: %v", err)
	}
	// The two backup files never load a bundle themselves. Every other non-test file of this
	// package may load one directly only where it does not also plan a route in the same
	// function: a function that loads and plans must use loadGuardedBundle. (A bundle loaded
	// here and planned elsewhere is still refused at runtime for a bridge route: a bundle with
	// no revocation lookup has none.)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == "bridge_revocation.go" {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			loads, plans := false, false
			ast.Inspect(function.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
						if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "upgradebundle" && selector.Sel.Name == "Load" {
							loads = true
						}
						if selector.Sel.Name == "Plan" || selector.Sel.Name == "PlanAdmitted" {
							plans = true
						}
					}
				}
				return true
			})
			if loads && (plans || file == "backup_admission.go" || file == "backup_upgrade.go") {
				t.Errorf("%s: %s loads a bundle without the revocation guard; use loadGuardedBundle", file, function.Name.Name)
			}
		}
	}
}

// noRevokedBridges is a revocation lookup reporting nothing revoked, for fixtures that plan bridge routes.
func noRevokedBridges() ([]releaseidentity.Digest, error) { return nil, nil }
