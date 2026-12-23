//go:build darwin || linux

package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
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
	"github.com/Hikyo-Org/hikyo/internal/upgradecustody"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

// routeInstaller serves prepared executables for exact releases; it never fetches.
type routeInstaller struct{ prepared []selfupdate.PreparedNightly }

func (i routeInstaller) Releases(context.Context) ([]updatecheck.Release, error) {
	return nil, errors.New("fixture cannot select latest")
}
func (i routeInstaller) ReleaseByVersion(_ context.Context, version string) (updatecheck.Release, error) {
	return updatecheck.Release{Version: version, Immutable: true}, nil
}
func (i routeInstaller) PrepareRelease(context.Context, updatecheck.Status) (selfupdate.PreparedNightly, error) {
	return selfupdate.PreparedNightly{}, errors.New("fixture cannot select target")
}
func (i routeInstaller) PrepareReleaseSource(_ context.Context, _ updatecheck.Status, identity releaseidentity.Identity) (selfupdate.PreparedNightly, error) {
	for _, prepared := range i.prepared {
		if prepared.Identity == identity {
			return prepared, nil
		}
	}
	return selfupdate.PreparedNightly{}, errors.New("exact prepared fixture missing")
}
func (i routeInstaller) AssembleReleaseRoute(_ context.Context, target selfupdate.PreparedNightly, _ []selfupdate.PreparedNightly) (string, error) {
	return target.BundleDirectory, nil
}

// An unattended coordinator stopped after it journaled a "preparing" upgrade on route R1, and
// before the gate fenced the source. While it was down R1's bridge passed not_after and the
// owner published a re-signed replacement on the same pair, so discovery now finds R2. The
// restart must refuse before any gate call or write, as the host path does: a journal that
// names R1 cannot carry R2 through Prepare, which is never undone.
func TestUnattendedPreparingJournalRefusesAnotherRouteBeforeTheGate(t *testing.T) {
	t.Parallel()
	database := upgrade.Config{Engine: releaseidentity.SQLite, Path: filepath.Join(t.TempDir(), "hikyo.db")}
	root, err := crypto.GenerateRootKey()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { crypto.Zero(root) })
	_, _ = gatefixture.PrepareTemplate(t, database, store.MigrationsFS, "migrations/sqlite", slices.Clone(root))
	manifest, err := releaseidentity.BuildMigrationManifest(store.MigrationsFS, "migrations/sqlite", releaseidentity.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := upgrade.InspectInstalled(t.Context(), database, manifest)
	if err != nil {
		t.Fatal(err)
	}
	installed := upgradecompat.InstalledSource{Identity: actual.Source, Migrations: manifest, SchemaSHA256: actual.SchemaDigest}

	// Release b, bridged from the installed release first by R1's statement and then by its
	// re-signed replacement. A bridge from the exact installed source needs no catalogued source.
	f := trustfixture.New(t)
	// The database records the development root; this installation is one under the fixture's
	// root, so only the route can differ.
	control, err := upgrade.InspectControl(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`UPDATE upgrade_control SET release_root_digest=replace(release_root_digest,$1,$2)`,
		`UPDATE upgrade_pending SET operation_json=replace(operation_json,$1,$2)`,
	} {
		if _, err := execSQL(t, database, statement, string(control.ReleaseRootDigest), string(releaseidentity.Hash(f.Pinned.Root))); err != nil {
			t.Fatal(err)
		}
	}
	// Past the development trust sequence the gate already recorded on this database.
	f.Metadata.Sequence = 2
	b := f.AddStable(t, "1.1.0", 2, strings.Repeat("b", 40), trustfixture.JSON(t, upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: "1.1.0", Sequence: 2, Commit: strings.Repeat("b", 40),
		Engines: []upgradecompat.EngineDeclaration{{Migrations: manifest.Clone(), SchemaSHA256: installed.SchemaSHA256, Sources: []upgradecompat.SourceEdge{}}}}))
	verifiedB, err := releasetrust.VerifyStable(f.Snapshot(t), b.Material)
	if err != nil {
		t.Fatal(err)
	}
	statement := func(notAfter time.Time) []byte {
		return trustfixture.JSON(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: notAfter.UTC().Truncate(time.Second).Format(time.RFC3339),
			Source: installed.Identity.Release, Target: b.Identity, SourcePolicySHA256: verifiedB.PolicyDigest(), TargetPolicySHA256: verifiedB.PolicyDigest(),
			SourceMigrations: manifest.Clone(), TargetMigrations: manifest.Clone(), SourceSchemaSHA256: installed.SchemaSHA256, TargetSchemaSHA256: installed.SchemaSHA256, Mode: "maintenance"})
	}
	bundle := func(statements ...[]byte) string {
		var digests []releaseidentity.Digest
		for _, raw := range statements {
			digests = append(digests, releaseidentity.Hash(raw))
		}
		f.Catalog.Bridges, f.Catalog.Sequence = digests, f.Catalog.Sequence+1
		directory, write := writeSignedBundle(t, f, []trustfixture.SignedRelease{b}, digests)
		for _, raw := range statements {
			write("bridges/"+string(releaseidentity.Hash(raw))+"/statement.json", raw)
			write("bridges/"+string(releaseidentity.Hash(raw))+"/statement.sigstore.json", trustfixture.Sign(t, f.RecoverySigner, raw))
		}
		return directory
	}
	expired, replacement := statement(time.Now().Add(-24*time.Hour)), statement(time.Now().Add(24*time.Hour))
	onlyExpired := bundle(expired)
	replaced := bundle(expired, replacement)
	// R1 is the route as admitted before not_after; R2 is what discovery finds now.
	r1Bundle, err := upgradebundle.Load(t.Context(), onlyExpired, f.Pinned, releaseidentity.SnapshotFloor{})
	if err != nil {
		t.Fatal(err)
	}
	r1, err := r1Bundle.WithBridgeRevocations(noRevokedBridges).WithClock(func() time.Time { return time.Now().Add(-48 * time.Hour) }).Plan(installed, b.Identity)
	if err != nil || len(r1.BridgeDigests()) != 1 || r1.BridgeDigests()[0] != releaseidentity.Hash(expired) {
		t.Fatalf("R1 goes through the expired bridge: %v", err)
	}
	r2Bundle, err := upgradebundle.Load(t.Context(), replaced, f.Pinned, releaseidentity.SnapshotFloor{})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := r2Bundle.WithBridgeRevocations(noRevokedBridges).Plan(installed, b.Identity)
	if err != nil || len(r2.BridgeDigests()) != 1 || r2.BridgeDigests()[0] != releaseidentity.Hash(replacement) || r2.Digest() == r1.Digest() {
		t.Fatalf("R2 goes through the replacement and differs from R1: %v", err)
	}

	// Route executables that answer the bundle format probe, so preflight does not stop the run.
	executable := func(identity releaseidentity.Identity, directory string) selfupdate.PreparedNightly {
		script := []byte("#!/bin/sh\necho " + upgradebundle.PlatformIndexFormat + "\n")
		path := filepath.Join(t.TempDir(), "hikyo")
		if err := os.WriteFile(path, script, 0o700); err != nil {
			t.Fatal(err)
		}
		return selfupdate.PreparedNightly{Identity: identity, BundleDirectory: directory, BinaryPath: path, BinarySHA256: releaseidentity.Hash(script)}
	}

	run := func(t *testing.T, directory string, route upgradecompat.Plan) (func(t *testing.T), error) {
		t.Helper()
		// Custody refuses a symlinked ancestor, and macOS temp dirs sit under /var -> /private/var.
		state, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		unattended := filepath.Join(state, "unattended")
		if err := os.Mkdir(unattended, 0o700); err != nil {
			t.Fatal(err)
		}
		control, err := upgrade.InspectControl(t.Context(), database)
		if err != nil {
			t.Fatal(err)
		}
		custody := filepath.Join(unattended, "custody")
		public, err := upgradecustody.PrepareLocalEnrollment(custody, slices.Clone(root))
		if err != nil {
			t.Fatal(err)
		}
		vault, err := upgradecustody.BindLocalEnrollment(custody, slices.Clone(root), control.InstanceID, public)
		if err != nil {
			t.Fatal(err)
		}
		vault.Close()
		publicPath := filepath.Join(unattended, "operator.pub")
		if err := writeAutomaticFile(publicPath, public, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := writeUnattendedEnrollment(filepath.Join(unattended, "enrollment.json"), unattendedEnrollment{Format: "hikyo.unattended-enrollment/v1", Target: b.Identity, Instance: control.InstanceID, Operator: releaseidentity.Hash(public)}); err != nil {
			t.Fatal(err)
		}
		// The state a coordinator leaves when it stops after the journal and before the fence.
		journalPath := filepath.Join(unattended, "operation.json")
		if err := saveOperationRoute(journalPath, route); err != nil {
			t.Fatal(err)
		}
		journal := &automaticJournal{Format: containerJournalFormat, Phase: "preparing", Target: b.Identity, Source: installed, Instance: control.InstanceID, Route: route.Digest(), Runtime: hostupgrade.RuntimeEvidence{BundleDirectory: directory, OperatorPublicKey: publicPath, TargetManifest: string(b.Identity.ManifestSHA256)}}
		if err := writeAutomaticJournal(journalPath, journal); err != nil {
			t.Fatal(err)
		}
		snapshot := func() map[string][]byte {
			files := map[string][]byte{}
			if err := filepath.WalkDir(unattended, func(path string, entry os.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				raw, err := os.ReadFile(path)
				files[path] = raw
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return files
		}
		before := snapshot()
		cfg := &config.Config{AutoMigrate: true, Store: config.Datastore{Engine: config.EngineSQLite, Path: database.Path}}
		cfg.Upgrade.RevocationCheck, cfg.Upgrade.StateDirectory, cfg.Upgrade.Unattended = "off", state, true
		target := executable(b.Identity, directory)
		installer := routeInstaller{[]selfupdate.PreparedNightly{target}}
		runErr := runPreparedUnattended(t.Context(), cfg, UnattendedUpgradeOptions{}, unattended, slices.Clone(root), f.Pinned, installer, installer, target)
		unchanged := func(t *testing.T) {
			t.Helper()
			after := snapshot()
			for path, raw := range before {
				if !bytes.Equal(after[path], raw) {
					t.Errorf("%s changed", filepath.Base(path))
				}
			}
			for path := range after {
				if _, ok := before[path]; !ok {
					t.Errorf("%s was written", strings.TrimPrefix(path, unattended))
				}
			}
			now, err := upgrade.InspectControl(t.Context(), database)
			if err != nil || !now.Equal(control) {
				t.Errorf("the database control state moved: %+v -> %+v %v", control, now, err)
			}
		}
		return unchanged, runErr
	}

	t.Run("replacement bridge", func(t *testing.T) {
		unchanged, err := run(t, replaced, r1)
		if err == nil || err.Error() != "unfinished upgrade route differs from current authenticated evidence" {
			t.Errorf("a preparing journal on R1 must refuse R2 before the gate: %v", err)
		}
		unchanged(t)
	})
	t.Run("no replacement", func(t *testing.T) {
		unchanged, err := run(t, onlyExpired, r1)
		if err == nil || !strings.Contains(err.Error(), "no authenticated route") && !strings.Contains(err.Error(), "expired") {
			t.Errorf("an expired R1 with no replacement must refuse in discovery: %v", err)
		}
		unchanged(t)
	})
	// Control: the journal already names R2, so the run passes the check and goes on
	// toward the gate (this fixture's dev-domain database stops it there).
	t.Run("journal names the discovered route", func(t *testing.T) {
		_, err := run(t, replaced, r2)
		if err != nil && err.Error() == "unfinished upgrade route differs from current authenticated evidence" {
			t.Fatalf("a journal that names the discovered route must pass the check: %v", err)
		}
		t.Logf("past the check: %v", err)
	})
}
