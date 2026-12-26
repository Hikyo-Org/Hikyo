package upgradegate_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/app"
	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/keyring"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	bundlefixture "github.com/Hikyo-Org/hikyo/internal/upgradebundle/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
	"github.com/jackc/pgx/v5"
)

func processStoreConfig(cfg upgrade.Config) store.Config {
	return store.Config{Engine: store.Engine(cfg.Engine), Path: cfg.Path, DSN: cfg.DSN}
}
func populateProcessSource(t *testing.T, db *store.DB, kr *crypto.Keyring) {
	t.Helper()
	queries := []string{
		`INSERT INTO orgs(id,name,active,metadata,created_at) VALUES ('org_process','Process',TRUE,'{}','2026-09-05T00:00:00Z')`,
		`INSERT INTO projects(id,org_id,name,created_at) VALUES ('prj_process','org_process','Process','2026-09-05T00:00:00Z')`,
		`INSERT INTO environments(id,org_id,project_id,name,note,created_at,display_order) VALUES ('env_process','org_process','prj_process','process','','2026-09-05T00:00:00Z',0)`,
		`INSERT INTO keys(id,org_id,project_id,name,folder_path,classification,description,deprecated,deprecation_note,declaration,required_mode,forbidden_mode,created_at) VALUES ('key_process','org_process','prj_process','PROCESS_SECRET','','secret','',FALSE,'','{}','none','none','2026-09-05T00:00:00Z')`,
		`INSERT INTO principals(id,kind,created_at) VALUES ('usr_process','human','2026-09-05T00:00:00Z')`,
		`INSERT INTO grants(id,principal_id,capability,org_id,project_id,env_id,created_at) VALUES ('gr_process','usr_process','manage-identities','org_process','prj_process',NULL,'2026-09-05T00:00:00Z')`,
		`INSERT INTO grant_origins(id,grant_id,kind,subject,created_at) VALUES ('gor_process','gr_process','manual','usr_process','2026-09-05T00:00:00Z')`,
	}
	execute := func(query string, args ...any) {
		t.Helper()
		if db.Engine() == store.EnginePostgres {
			tx, err := db.BeginPostgres(t.Context(), pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if _, err := tx.Exec(t.Context(), query, args...); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
		} else {
			tx, err := db.BeginSQLite(t.Context(), false)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(t.Context(), query, args...); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, q := range queries {
		execute(q)
	}
	sealer, err := kr.ForProject(t.Context(), "org_process", "prj_process")
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := sealer.SealValue(crypto.ValueAAD{OrgID: "org_process", ProjectID: "prj_process", EnvID: "env_process", KeyID: "key_process", RowID: "val_process", FieldTag: "value"}, []byte("synthetic-process-recovery-proof"))
	if err != nil {
		t.Fatal(err)
	}
	execute(`INSERT INTO value_entries(id,org_id,project_id,environment_id,key_id,ciphertext,updated_at,updated_by) VALUES ('val_process','org_process','prj_process','env_process','key_process',$1,'2026-09-05T00:00:00Z','usr_process')`, sealed)
}

func TestGatePopulatedProcessCrashRoutes(t *testing.T) {
	t.Parallel()
	// The same gate, restore drill and evidence run for X25519 and for hybrid
	// custody: a v2 receipt goes through the gate's legacy and ledger verifiers.
	for algorithm, generate := range map[string]func() (string, string, error){"x25519": backup.GenerateIdentity, "hybrid": backup.GenerateHybridIdentity} {
		for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
			for _, scenario := range []string{"direct-sql-complete", "multihop-first-healthy", "multihop-final-schema-applied", "multihop-backup-preparing"} {
				t.Run(algorithm+"/"+string(engine)+"/"+scenario, func(t *testing.T) {
					cfg := upgradegate.GateStoreForProcessTest(t, engine)
					manifest, err := releaseidentity.BuildMigrationManifest(store.MigrationsFS, "migrations/"+string(engine), engine)
					if err != nil {
						t.Fatal(err)
					}
					empty := releaseidentity.MigrationManifest{Engine: engine, Entries: []releaseidentity.Migration{}}
					inspected, err := upgrade.Inspect(t.Context(), cfg, empty)
					if err != nil {
						t.Fatal(err)
					}
					schema := upgradegate.GateCurrentSchemaForTest(t, engine)
					source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Genesis: releaseidentity.FreshGenesisV1}, Migrations: empty, SchemaSHA256: inspected.CatalogDigest}
					fixture := bundlefixture.Write(t, source, []bundlefixture.Target{
						{Version: "1.0.1", Sequence: 1, Commit: strings.Repeat("a", 40), Migrations: manifest, SchemaSHA256: schema},
						{Version: "1.0.2", Sequence: 2, Commit: strings.Repeat("b", 40), Migrations: manifest, SchemaSHA256: schema},
						{Version: "1.0.3", Sequence: 3, Commit: strings.Repeat("c", 40), Migrations: manifest, SchemaSHA256: schema},
					})
					claim := func(index int) []byte {
						raw, err := os.ReadFile(filepath.Join(fixture.Directory, "releases", string(fixture.Identities[index].ManifestSHA256), "upgrade-compatibility.json"))
						if err != nil {
							t.Fatal(err)
						}
						return raw
					}
					root := bytes.Repeat([]byte{37}, crypto.KeySize)
					stateDirectory := t.TempDir()
					if err := os.Chmod(stateDirectory, 0o700); err != nil {
						t.Fatal(err)
					}
					routeFile := filepath.Join(stateDirectory, "upgrade-route.json")
					request := upgradegate.Request{StateDirectory: stateDirectory, Store: cfg, BundleDirectory: fixture.Directory, Pinned: fixture.Pinned, Migrations: store.MigrationsFS, MigrationDirectory: "migrations/" + string(engine), Mode: upgradegate.Boot, AllowMigrations: true, RootKey: root, Target: fixture.Identities[0], InitialOperatorPublicKey: fixture.Signer.PrimaryPublic}
					booted, err := upgradegate.RunSignedGateProcessFixture(t, request, claim(0))
					if err != nil {
						t.Fatal(err)
					}
					db, err := store.Open(t.Context(), processStoreConfig(cfg), booted.Admission)
					if err != nil {
						t.Fatal(err)
					}
					defer db.Close()
					kr, err := crypto.LoadKeyring(t.Context(), &keyring.Store{DB: db}, bytes.Clone(root))
					if err != nil {
						t.Fatal(err)
					}
					populateProcessSource(t, db, kr)
					target := 1
					if scenario != "direct-sql-complete" {
						target = 2
					}
					applied := upgradecompat.InstalledSource{Identity: booted.State.Applied, Migrations: manifest, SchemaSHA256: schema}
					plan, err := fixture.Bundle.Plan(applied, fixture.Identities[target])
					if err != nil {
						t.Fatal(err)
					}
					identity, recipient, err := generate()
					if err != nil {
						t.Fatal(err)
					}
					operator, err := backupreceipt.PinOperator(booted.State.InstanceID, fixture.Signer.PrimaryPublic)
					if err != nil {
						t.Fatal(err)
					}
					var exported service.ExportResult
					if scenario == "multihop-backup-preparing" {
						request.Target, request.Operator, request.Mode = fixture.Identities[target], operator, upgradegate.PrepareBackup
						frozen, err := upgradegate.RunSignedGateProcessFixture(t, request, claim(target))
						if err != nil {
							t.Fatal(err)
						}
						if frozen.State.Pending.Phase != upgrade.BackupPreparing || frozen.State.Applied != booted.State.Applied {
							t.Fatal("pre-backup fence changed installed source")
						}
						// A configuration refusal on an already frozen source (what a hybrid
						// policy over X25519 custody raises) fails the run and changes nothing:
						// the same fence, intent and maintenance remain, and the next run
						// without the refusal resumes it. The operator reverts the policy or
						// takes the manual route; the host is not left half-changed.
						refused := request
						refused.CheckConfiguration = func(context.Context, *upgrade.CandidateConfiguration, map[string]string) error {
							return app.ErrHybridPolicyClassicalCustody
						}
						if _, err := upgradegate.RunSignedGateProcessFixture(t, refused, claim(target)); !errors.Is(err, app.ErrHybridPolicyClassicalCustody) {
							t.Fatalf("frozen source did not surface the policy refusal: %v", err)
						}
						still, err := upgrade.InspectControl(t.Context(), cfg)
						if err != nil || still.Pending.Phase != upgrade.BackupPreparing || !still.Maintenance || still.Pending.Preparation == nil || *still.Pending.Preparation != *frozen.State.Pending.Preparation || still.Generation != frozen.State.Generation {
							t.Fatalf("policy refusal changed the frozen source: %v", err)
						}
						err = upgrade.WithLock(t.Context(), cfg, func(session *upgrade.Session) error {
							authority, err := session.PrepareExport(t.Context(), plan)
							if err != nil {
								return err
							}
							prepared, err := store.OpenPreparation(t.Context(), processStoreConfig(cfg), authority)
							if err != nil {
								return err
							}
							defer prepared.Close()
							exported, err = service.ExportPreparedUpgrade(t.Context(), prepared, backup.Options{Recipients: []string{recipient}}, t.TempDir(), plan, nil)
							return err
						})
						if err != nil {
							t.Fatal(err)
						}
					} else {
						exported, err = (&service.Backup{DB: db, Options: backup.Options{Recipients: []string{recipient}}}).ExportUpgrade(t.Context(), t.TempDir(), plan, nil)
					}
					if err != nil {
						t.Fatal(err)
					}
					receipt, err := os.ReadFile(exported.ReceiptPath)
					if err != nil {
						t.Fatal(err)
					}
					if parsed, err := backupreceipt.ParseReceipt(receipt); err != nil || (algorithm == "hybrid") != (parsed.Format == backupreceipt.HybridReceiptFormat) {
						t.Fatalf("%s export wrote receipt format %q: %v", algorithm, parsed.Format, err)
					}
					pinned, err := backupreceipt.PinCiphertext(t.Context(), exported.Path, t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					defer pinned.Close()
					drill, err := app.DrillUpgrade(t.Context(), app.UpgradeDrillRequest{Scratch: processStoreConfig(upgradegate.GateStoreForProcessTest(t, engine)), Ciphertext: pinned, Receipt: receipt, Plan: plan, Operator: operator, Unlock: backup.Unlock{Identity: identity}, RootKey: bytes.Clone(root), Principal: domain.PrincipalID("usr_process"), Scope: domain.Scope{Org: "org_process", Project: "prj_process"}, Now: time.Now().UTC(), Lifetime: time.Hour})
					if err != nil {
						t.Fatal(err)
					}
					if !drill.HierarchyReadable || drill.SecretProof != "existing-secret-readable" || drill.CredentialProof != "reconciled-minted-revoked" {
						t.Fatal("populated route lacks actual recovery proof")
					}
					request.Target, request.Operator, request.Ciphertext = fixture.Identities[target], operator, pinned
					request.Evidence = backupreceipt.EvidenceMaterial{Receipt: receipt, Attestation: drill.Attestation, Signature: trustfixture.Sign(t, fixture.Signer.PrimarySigner, drill.Attestation)}
					if scenario == "multihop-backup-preparing" {
						request.Mode = upgradegate.PrepareRoute
						if err := os.Remove(routeFile); err != nil {
							t.Fatal(err)
						}
						prepared, err := upgradegate.RunSignedGateProcessFixture(t, request, claim(target))
						if err != nil {
							t.Fatal(err)
						}
						if prepared.State.Pending.Phase != upgrade.Prepared || prepared.State.Pending.Preparation != nil || prepared.State.Pending.Target != fixture.Identities[1] || prepared.Admission.Valid() {
							t.Fatal("latest coordinator did not prepare historical first hop without admission")
						}
						request.Mode = upgradegate.Boot
					}
					if err := db.Close(); err != nil {
						t.Fatal(err)
					}
					current, boundary := 1, "sql-complete"
					if scenario == "multihop-first-healthy" || scenario == "multihop-backup-preparing" {
						boundary = "healthy"
					}
					if scenario == "multihop-final-schema-applied" {
						if _, err := upgradegate.RunSignedGateProcessFixture(t, request, claim(1)); !errors.Is(err, upgradegate.ErrNextBinary) {
							t.Fatalf("first route hop did not retain maintenance: %v", err)
						}
						current, boundary = 2, "schema-applied"
					}
					upgradegate.KillSignedGateProcessFixture(t, request, claim(current), boundary)
					crashed, err := upgrade.InspectControl(t.Context(), cfg)
					if err != nil {
						t.Fatal(err)
					}
					if !crashed.Maintenance || crashed.Generation != booted.State.Generation+1 || crashed.Pending.RouteDigest != plan.Digest() {
						t.Fatal("crash lost route/maintenance/generation")
					}
					if saved := upgradegate.ReadSavedRoute(t.Context(), routeFile); saved == nil || saved.Route != plan.Digest() || len(saved.Steps) != target {
						t.Fatalf("saved route: %+v", saved)
					}
					if stale, err := store.Open(t.Context(), processStoreConfig(cfg), booted.Admission); err == nil {
						stale.Close()
						t.Fatal("source runtime admission survived crash maintenance")
					}
					if _, err := upgradegate.RunSignedGateProcessFixture(t, request, claim(0)); err == nil {
						t.Fatal("old exact build resumed newer route")
					}
					unchanged, err := upgrade.InspectControl(t.Context(), cfg)
					if err != nil || !reflect.DeepEqual(crashed, unchanged) {
						t.Fatal("refused old binary changed durable route", err)
					}
					resumed, err := upgradegate.RunSignedGateProcessFixture(t, request, claim(current))
					if scenario == "multihop-first-healthy" || scenario == "multihop-backup-preparing" {
						if !errors.Is(err, upgradegate.ErrNextBinary) {
							t.Fatalf("completed intermediate binary became serving: %v", err)
						}
						resumed, err = upgradegate.RunSignedGateProcessFixture(t, request, claim(2))
					}
					if err != nil || !resumed.Admission.Valid() || resumed.State.Maintenance || resumed.State.Applied.Release != fixture.Identities[target] || resumed.State.Generation != crashed.Generation {
						t.Fatalf("route crash resume: %v", err)
					}
					final, err := store.Open(t.Context(), processStoreConfig(cfg), resumed.Admission)
					if err != nil {
						t.Fatal(err)
					}
					defer final.Close()
					keys, err := crypto.LoadKeyring(t.Context(), &keyring.Store{DB: final}, bytes.Clone(root))
					if err != nil {
						t.Fatal(err)
					}
					readable, err := (&service.Backup{DB: final}).ProveValuesReadable(t.Context(), keys)
					if err != nil || !readable {
						t.Fatal("upgrade lost original protected value", err)
					}
					restart, err := upgradegate.RunSignedGateProcessFixture(t, request, claim(target))
					if err != nil || restart.State.Generation != resumed.State.Generation {
						t.Fatal("completed route restart consumed evidence twice", err)
					}
				})
			}
		}
	}
}

// An operator rotation invalidates the finished operation, and the next upgrade is admitted as after
// a restore. The gate saves that route too.
func TestGateSavesTheRouteItAdmitsAfterARestore(t *testing.T) {
	t.Parallel()
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			cfg := upgradegate.GateStoreForProcessTest(t, engine)
			empty := releaseidentity.MigrationManifest{Engine: engine, Entries: []releaseidentity.Migration{}}
			inspected, err := upgrade.Inspect(t.Context(), cfg, empty)
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := releaseidentity.BuildMigrationManifest(store.MigrationsFS, "migrations/"+string(engine), engine)
			if err != nil {
				t.Fatal(err)
			}
			schema := upgradegate.GateCurrentSchemaForTest(t, engine)
			fixture := bundlefixture.Write(t, upgradecompat.InstalledSource{Identity: releaseidentity.Source{Genesis: releaseidentity.FreshGenesisV1}, Migrations: empty, SchemaSHA256: inspected.CatalogDigest}, []bundlefixture.Target{
				{Version: "1.0.1", Sequence: 1, Commit: strings.Repeat("a", 40), Migrations: manifest, SchemaSHA256: schema},
				{Version: "1.0.2", Sequence: 2, Commit: strings.Repeat("b", 40), Migrations: manifest, SchemaSHA256: schema},
			})
			claim := func(index int) []byte {
				raw, err := os.ReadFile(filepath.Join(fixture.Directory, "releases", string(fixture.Identities[index].ManifestSHA256), "upgrade-compatibility.json"))
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			stateDirectory := t.TempDir()
			if err := os.Chmod(stateDirectory, 0o700); err != nil {
				t.Fatal(err)
			}
			root, next := bytes.Repeat([]byte{37}, crypto.KeySize), trustfixture.New(t)
			request := upgradegate.Request{StateDirectory: stateDirectory, Store: cfg, BundleDirectory: fixture.Directory, Pinned: fixture.Pinned, Migrations: store.MigrationsFS, MigrationDirectory: "migrations/" + string(engine), Mode: upgradegate.Boot, AllowMigrations: true, RootKey: root, Target: fixture.Identities[0], InitialOperatorPublicKey: fixture.Signer.PrimaryPublic}
			booted, err := upgradegate.RunSignedGateProcessFixture(t, request, claim(0))
			if err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(t.Context(), processStoreConfig(cfg), booted.Admission)
			if err != nil {
				t.Fatal(err)
			}
			kr, err := crypto.LoadKeyring(t.Context(), &keyring.Store{DB: db}, bytes.Clone(root))
			if err != nil {
				t.Fatal(err)
			}
			populateProcessSource(t, db, kr)
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			rotated, err := upgradegate.RotateSignedGateFixtureOperator(t, request, booted.State, fixture.Signer, next)
			if err != nil || !rotated.Pending.Invalidated {
				t.Fatalf("rotation: %v", err)
			}
			plan, err := fixture.Bundle.Plan(upgradecompat.InstalledSource{Identity: rotated.Applied, Migrations: manifest, SchemaSHA256: schema}, fixture.Identities[1])
			if err != nil {
				t.Fatal(err)
			}
			identity, recipient, err := backup.GenerateIdentity()
			if err != nil {
				t.Fatal(err)
			}
			var exported service.ExportResult
			if err := upgrade.WithLock(t.Context(), cfg, func(session *upgrade.Session) error {
				authority, err := session.PrepareExport(t.Context(), plan)
				if err != nil {
					return err
				}
				prepared, err := store.OpenPreparation(t.Context(), processStoreConfig(cfg), authority)
				if err != nil {
					return err
				}
				defer func() { _ = prepared.Close() }()
				exported, err = service.ExportPreparedUpgrade(t.Context(), prepared, backup.Options{Recipients: []string{recipient}}, t.TempDir(), plan, nil)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			receipt, err := os.ReadFile(exported.ReceiptPath)
			if err != nil {
				t.Fatal(err)
			}
			pinned, err := backupreceipt.PinCiphertext(t.Context(), exported.Path, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = pinned.Close() }()
			operator, err := backupreceipt.PinOperator(rotated.InstanceID, next.PrimaryPublic)
			if err != nil {
				t.Fatal(err)
			}
			drill, err := app.DrillUpgrade(t.Context(), app.UpgradeDrillRequest{Scratch: processStoreConfig(upgradegate.GateStoreForProcessTest(t, engine)), Ciphertext: pinned, Receipt: receipt, Plan: plan, Operator: operator, Unlock: backup.Unlock{Identity: identity}, RootKey: bytes.Clone(root), Principal: domain.PrincipalID("usr_process"), Scope: domain.Scope{Org: "org_process", Project: "prj_process"}, Now: time.Now().UTC(), Lifetime: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			request.Target, request.Ciphertext, request.InitialOperatorPublicKey = fixture.Identities[1], pinned, next.PrimaryPublic
			request.Evidence = backupreceipt.EvidenceMaterial{Receipt: receipt, Attestation: drill.Attestation, Signature: trustfixture.Sign(t, next.PrimarySigner, drill.Attestation)}
			result, err := upgradegate.RunSignedGateProcessFixture(t, request, claim(1))
			if err != nil || !result.Admission.Valid() || result.State.Applied.Release != fixture.Identities[1] {
				t.Fatalf("upgrade after the restore: %v", err)
			}
			if saved := upgradegate.ReadSavedRoute(t.Context(), filepath.Join(stateDirectory, "upgrade-route.json")); saved == nil || saved.Route != plan.Digest() {
				t.Fatalf("saved route: %+v", saved)
			}
		})
	}
}
