package upgradegate

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// sameIdentityGate is a fresh installation and a bundle in which a release catalogued first
// declares the same genesis source as the target, with another schema.
func sameIdentityGate(t *testing.T, engine releaseidentity.Engine) (Request, func(Request) (Result, error)) {
	t.Helper()
	cfg := gateConfig(t, engine)
	empty := releaseidentity.MigrationManifest{Engine: engine, Entries: []releaseidentity.Migration{}}
	inspected, err := upgrade.Inspect(t.Context(), cfg, empty)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := releaseidentity.BuildMigrationManifest(store.MigrationsFS, "migrations/"+string(engine), engine)
	if err != nil {
		t.Fatal(err)
	}
	schema := GateCurrentSchemaForTest(t, engine)
	fresh := releaseidentity.Source{Genesis: releaseidentity.FreshGenesisV1}
	f := trustfixture.New(t)
	release := func(version string, sequence uint64, commit string, sourceSchema releaseidentity.Digest) trustfixture.SignedRelease {
		declaration := upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: version, Sequence: sequence, Commit: commit, Engines: []upgradecompat.EngineDeclaration{{Migrations: manifest, SchemaSHA256: schema, Sources: []upgradecompat.SourceEdge{{Source: fresh, Migrations: empty, SchemaSHA256: sourceSchema, Mode: upgradecompat.Maintenance}}}}}
		return f.AddStable(t, version, int64(sequence), commit, trustfixture.JSON(t, declaration))
	}
	decoy := release("1.0.9", 9, strings.Repeat("d", 40), releaseidentity.Hash([]byte("another fresh catalog")))
	target := release("1.0.1", 1, strings.Repeat("a", 40), inspected.CatalogDigest)
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	request := Request{Store: cfg, BundleDirectory: writeBridgeBundle(t, f, []trustfixture.SignedRelease{decoy, target}, nil), Pinned: f.Pinned, Migrations: store.MigrationsFS, MigrationDirectory: "migrations/" + string(engine), Mode: Migrate, AllowMigrations: true,
		RootKey: bytes.Repeat([]byte{37}, crypto.KeySize), StateDirectory: directory, InitialOperatorPublicKey: f.PrimaryPublic}
	return request, func(request Request) (Result, error) {
		return run(t.Context(), request, target.Material.Compatibility, upgrade.Production, func(node upgradecompat.VerifiedNode) error {
			if !node.Valid() || node.Identity() != target.Identity {
				return errors.New("different test build")
			}
			return nil
		})
	}
}

// Authenticated sources can share an identity and differ in schema, such as two genesis
// sources of one engine. A resume binds the journaled route to the candidate that reproduces
// it, not to the first one with the journaled identity.
func TestResumeFindsTheJournaledSourceAmongSameIdentityCandidates(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			request, invoke := sameIdentityGate(t, engine)
			// Migrate stops after the schema write: the upgrade is journaled and unfinished.
			if _, err := invoke(request); err != nil {
				t.Fatal(err)
			}
			stored, err := upgrade.InspectControl(t.Context(), request.Store)
			if err != nil || stored.Pending == nil || stored.Pending.Phase != upgrade.SchemaApplied || stored.Pending.RouteSource != (releaseidentity.Source{Genesis: releaseidentity.FreshGenesisV1}) {
				t.Fatalf("the migrate run must leave the fresh-genesis upgrade unfinished: %+v %v", stored.Pending, err)
			}
			// As before the route was saved: the resume searches the bundle, decoy first.
			if err := os.Remove(filepath.Join(request.StateDirectory, "upgrade-route.json")); err != nil {
				t.Fatal(err)
			}
			request.Mode = Boot
			result, err := invoke(request)
			if err != nil || !result.Admission.Valid() {
				t.Fatalf("the unfinished upgrade must resume from its own genesis source: %v", err)
			}
		})
	}
}

// The maintenance configuration check binds the journaled route the same way: the decoy
// catalogued first must not make it refuse the upgrade it is checking.
func TestMaintenanceConfigurationFindsTheJournaledSourceAmongSameIdentityCandidates(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			request, invoke := sameIdentityGate(t, engine)
			// Stopped at the first durable boundary, the admitted upgrade is in maintenance.
			interrupted := errors.New("interrupted")
			func() {
				defer func() {
					if err, ok := recover().(error); !ok || !errors.Is(err, interrupted) {
						t.Fatalf("not interrupted: %v", err)
					}
				}()
				request := request
				request.afterBoundary = func(durableBoundary) { panic(interrupted) }
				_, err := invoke(request)
				t.Fatalf("not interrupted: %v", err)
			}()
			prepared, err := upgrade.InspectControl(t.Context(), request.Store)
			if err != nil || !prepared.Maintenance || prepared.Pending == nil || prepared.Pending.Phase != upgrade.Prepared {
				t.Fatalf("admission: %+v %v", prepared.Pending, err)
			}
			// Without the saved route the gate searches the bundle, where the decoy comes first.
			if err := os.Remove(filepath.Join(request.StateDirectory, "upgrade-route.json")); err != nil {
				t.Fatal(err)
			}
			called := false
			request.Mode, request.CheckConfiguration = MaintenanceConfiguration, func(context.Context, *upgrade.CandidateConfiguration, map[string]string) error {
				called = true
				return nil
			}
			// A fresh installation has no saved configuration: the check is reached and refuses that.
			if _, err := invoke(request); err == nil || !strings.Contains(err.Error(), "maintenance transport requires saved managed configuration") || called {
				t.Fatalf("the maintenance check must reach the configuration: %v", err)
			}
			if after, err := upgrade.InspectControl(t.Context(), request.Store); err != nil || !after.Equal(prepared) {
				t.Fatalf("the maintenance check changed the installation: %v", err)
			}
		})
	}
}
