package upgradegate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradebundle/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

func TestAuthenticatedBackupPreparationPinsFinalTargetAndRefusesMissingProof(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		for _, managed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/managed=%t", engine, managed), func(t *testing.T) {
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
				source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Genesis: releaseidentity.FreshGenesisV1}, Migrations: empty, SchemaSHA256: inspected.CatalogDigest}
				fixture := testfixture.Write(t, source, []testfixture.Target{
					{Version: "1.0.1", Sequence: 1, Commit: strings.Repeat("a", 40), Migrations: manifest, SchemaSHA256: schema},
					{Version: "1.0.2", Sequence: 2, Commit: strings.Repeat("b", 40), Migrations: manifest, SchemaSHA256: schema},
					{Version: "1.0.3", Sequence: 3, Commit: strings.Repeat("c", 40), Migrations: manifest, SchemaSHA256: schema},
				})
				stateDirectory, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(stateDirectory, 0700); err != nil {
					t.Fatal(err)
				}
				request := Request{Store: cfg, BundleDirectory: fixture.Directory, Pinned: fixture.Pinned, Migrations: store.MigrationsFS, MigrationDirectory: "migrations/" + string(engine), Mode: Boot, AllowMigrations: true, RootKey: bytes.Repeat([]byte{37}, crypto.KeySize), StateDirectory: stateDirectory, InitialOperatorPublicKey: fixture.Signer.PrimaryPublic}
				invoke := func(request Request, index int) (Result, error) {
					identity := fixture.Identities[index]
					claim, err := os.ReadFile(filepath.Join(fixture.Directory, "releases", string(identity.ManifestSHA256), "upgrade-compatibility.json"))
					if err != nil {
						return Result{}, err
					}
					return run(t.Context(), request, claim, upgrade.Production, func(node upgradecompat.VerifiedNode) error {
						if !node.Valid() || node.Identity() != identity {
							return errors.New("wrong signed build")
						}
						return nil
					})
				}
				booted, err := invoke(request, 0)
				if err != nil {
					t.Fatal(err)
				}
				if !booted.Admission.Valid() {
					t.Fatal("fresh source not admitted")
				}
				var unchanged func()
				if managed {
					unchanged = seedOldManagedPreview(t, cfg, booted, request.RootKey)
					request.CheckConfiguration = assertManagedPreview(t)
				}
				// The stored configuration of a healthy and of a frozen source is read
				// through CheckSourceConfiguration, read-only. A reader that always
				// reports "nothing stored" (the shape of an earlier bug) fails here.
				readSource := func(when string) {
					t.Helper()
					probed := false
					check := func(ctx context.Context, projection *upgrade.CandidateConfiguration, values map[string]string) error {
						probed = true
						if managed {
							return assertManagedPreview(t)(ctx, projection, values)
						}
						if projection != nil {
							return errors.New("unexpected stored configuration")
						}
						return nil
					}
					checked, err := CheckSourceConfiguration(t.Context(), cfg, bytes.Clone(request.RootKey), check)
					if err != nil || !checked || !probed {
						t.Fatalf("%s: stored configuration was not read: checked=%t probed=%t err=%v", when, checked, probed, err)
					}
					if managed {
						unchanged()
					}
				}
				readSource("healthy source")
				request.Mode = PrepareBackup
				wrong := request
				wrong.Target = fixture.Identities[1]
				if _, err := invoke(wrong, 2); err == nil {
					t.Fatal("coordinator targeted a different image")
				}
				frozen, err := invoke(request, 2)
				if err != nil {
					t.Fatal(err)
				}
				if frozen.Admission.Valid() || !frozen.SchemaOnly || frozen.State.Applied != booted.State.Applied || frozen.State.Pending.Phase != upgrade.BackupPreparing || frozen.State.Pending.Preparation.Target != fixture.Target {
					t.Fatal("fence lost exact source/target binding")
				}
				if saved := ReadSavedRoute(t.Context(), filepath.Join(stateDirectory, "upgrade-route.json")); saved == nil || saved.Route != frozen.State.Pending.Preparation.RouteDigest || len(saved.Steps) != 2 {
					t.Fatalf("the fence saved another route: %+v", saved)
				}
				again, err := invoke(request, 2)
				if err != nil || !sameOperatorState(again.State, frozen.State) {
					t.Fatalf("exact retry changed fence: %v", err)
				}
				if _, err := invoke(request, 1); err == nil {
					t.Fatal("another signed target replaced pinned route")
				}
				if saved := ReadSavedRoute(t.Context(), filepath.Join(stateDirectory, "upgrade-route.json")); saved == nil || saved.Route != frozen.State.Pending.Preparation.RouteDigest {
					t.Fatalf("a refused preparation for another target replaced the frozen route's saved hint: %+v", saved)
				}
				readSource("frozen source")
				if managed {
					unchanged()
				}
				request.Mode = Boot
				if _, err := invoke(request, 0); !errors.Is(err, ErrNextBinary) {
					t.Fatalf("old image restarted frozen source: %v", err)
				}
				request.Mode = MaintenanceConfiguration
				called := false
				request.CheckConfiguration = func(ctx context.Context, projection *upgrade.CandidateConfiguration, values map[string]string) error {
					called = true
					if managed {
						return assertManagedPreview(t)(ctx, projection, values)
					}
					return nil
				}
				if _, err := invoke(request, 1); err == nil || called {
					t.Fatal("another image read the maintenance transport")
				}
				if _, err := invoke(request, 2); managed {
					if err != nil || !called {
						t.Fatalf("managed maintenance preview: called=%t err=%v", called, err)
					}
					unchanged()
				} else if err == nil || called {
					t.Fatal("missing saved configuration fell back to bootstrap transport")
				}
				request.Mode = PrepareRoute
				if _, err := invoke(request, 2); err == nil {
					t.Fatal("missing restore proof authorized migration")
				}
				after, err := upgrade.InspectControl(t.Context(), cfg)
				if err != nil || !sameOperatorState(after, frozen.State) {
					t.Fatalf("failed proof changed source: %v", err)
				}
				request.Mode = ReleasePreparation
				for index, name := range map[int]string{1: "another signed image", 2: "the target the source was frozen for"} {
					if _, err := invoke(request, index); err == nil {
						t.Fatalf("%s lifted the source's fence", name)
					}
				}
				if after, err := upgrade.InspectControl(t.Context(), cfg); err != nil || !sameOperatorState(after, frozen.State) {
					t.Fatalf("a refused release changed the fence: %v", err)
				}
				released, err := invoke(request, 0)
				if err != nil || released.State.Maintenance || released.State.Pending.Phase != upgrade.Healthy || released.State.Pending.Preparation != nil || released.State.Generation != booted.State.Generation {
					t.Fatalf("the frozen source could not lift its own fence: %v", err)
				}
				if again, err := invoke(request, 0); err != nil || !sameOperatorState(again.State, released.State) {
					t.Fatalf("releasing a released source failed: %v", err)
				}
				request.Mode, request.CheckConfiguration = Boot, nil
				if resumed, err := invoke(request, 0); err != nil || !resumed.Admission.Valid() {
					t.Fatalf("the released source did not resume serving: %v", err)
				}
			})
		}
	}
}
