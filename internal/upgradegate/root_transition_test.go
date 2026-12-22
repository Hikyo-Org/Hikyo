package upgradegate_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/app"
	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
	"github.com/jackc/pgx/v5"
)

func (x bridgedFixture) evidence(t *testing.T) backupreceipt.EvidenceMaterial {
	t.Helper()
	return backupreceipt.EvidenceMaterial{Receipt: x.receipt, Attestation: x.drill.Attestation, Signature: trustfixture.Sign(t, x.installedRoot.PrimarySigner, x.drill.Attestation)}
}

// A build that pins another release root takes over an installation only through a live,
// unrevoked v3 statement for that exact root and release, plus the operator's evidence. Every
// refusal but the one without evidence runs with it present, and each leaves the installation
// as it was.
func TestRootTransitionNeedsItsStatementAndThenRewritesTheRoot(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			notAfter := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
			x := newBridgedRouteFixture(t, engine, notAfter, false, true)
			oldRoot, newRoot := releaseidentity.Hash(x.installedRoot.Pinned.Root), releaseidentity.Hash(x.f.Pinned.Root)
			if x.before.ReleaseRootDigest != oldRoot || oldRoot == newRoot {
				t.Fatal("the fixture must start under the old root")
			}
			accepted := x.request
			accepted.Evidence = x.evidence(t)

			var statement releasetrust.BridgeStatement
			if err := json.Unmarshal(x.raw, &statement); err != nil {
				t.Fatal(err)
			}
			catalogued, sequence := x.f.Catalog.Bridges, x.f.Catalog.Sequence
			// offer signs an altered statement with signer, catalogues it under the new root and
			// returns the request over that bundle.
			offer := func(signer *trustfixture.Fixture, change func(*releasetrust.BridgeStatement)) upgradegate.Request {
				t.Helper()
				altered := statement
				change(&altered)
				raw := trustfixture.JSON(t, altered)
				x.f.Catalog.Bridges, x.f.Catalog.Sequence = []releaseidentity.Digest{releaseidentity.Hash(raw)}, sequence+1
				request := accepted
				request.BundleDirectory = upgradegate.WriteBridgeBundleForTest(t, x.f, []trustfixture.SignedRelease{x.a, x.b}, []releasetrust.BridgeMaterial{{Statement: raw, Signature: trustfixture.Sign(t, signer.RecoverySigner, raw)}})
				x.f.Catalog.Bridges, x.f.Catalog.Sequence = catalogued, sequence
				return request
			}
			with := func(change func(*upgradegate.Request)) upgradegate.Request {
				request := accepted
				change(&request)
				return request
			}
			for name, c := range map[string]struct {
				request upgradegate.Request
				want    string
			}{
				"no operator evidence": {with(func(r *upgradegate.Request) { r.Evidence = backupreceipt.EvidenceMaterial{} }), "needs fresh backup evidence"},
				"no statement": {with(func(r *upgradegate.Request) {
					x.f.Catalog.Bridges = []releaseidentity.Digest{}
					r.BundleDirectory = upgradegate.WriteBridgeBundleForTest(t, x.f, []trustfixture.SignedRelease{x.a, x.b}, nil)
					x.f.Catalog.Bridges = catalogued
				}), upgradecompat.ErrRootTransition.Error()},
				"v2 bridge, which names no root": {offer(x.f, func(s *releasetrust.BridgeStatement) {
					s.Schema, s.SourceRootSHA256, s.TargetRootSHA256 = releasetrust.BridgeSchemaV2, "", ""
				}), upgradecompat.ErrRootTransition.Error()},
				"statement from another root": {offer(x.f, func(s *releasetrust.BridgeStatement) {
					s.SourceRootSHA256 = releaseidentity.Hash([]byte("third root"))
				}), upgradecompat.ErrRootTransition.Error()},
				"statement to another root": {offer(x.f, func(s *releasetrust.BridgeStatement) {
					s.TargetRootSHA256 = releaseidentity.Hash([]byte("third root"))
				}), "root transition must lead from another release root to the pinned one"},
				"statement from another release": {offer(x.f, func(s *releasetrust.BridgeStatement) { s.Source.Version = "0.9.9" }), upgradecompat.ErrRootTransition.Error()},
				"signed by the old recovery key": {offer(x.installedRoot, func(*releasetrust.BridgeStatement) {}), "signature verification failed"},
				"expired":                        {with(func(r *upgradegate.Request) { r.Clock = func() time.Time { return notAfter } }), upgradecompat.ErrRootTransition.Error()},
				"revoked": {with(func(r *upgradegate.Request) {
					r.BridgeRevocation = func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error) {
						return []releaseidentity.Digest{releaseidentity.Hash(x.raw)}, nil
					}
				}), "recovery bridge revoked"},
				"no revocation check": {with(func(r *upgradegate.Request) { r.BridgeRevocation = nil }), "no revocation check is configured"},
				"backup preparation":  {with(func(r *upgradegate.Request) { r.Mode = upgradegate.PrepareBackup }), "trust domain or release root differs"},
				"route preparation":   {with(func(r *upgradegate.Request) { r.Mode = upgradegate.PrepareRoute }), "trust domain or release root differs"},
				"release preparation": {with(func(r *upgradegate.Request) { r.Mode = upgradegate.ReleasePreparation }), "trust domain or release root differs"},
				"maintenance transport": {with(func(r *upgradegate.Request) {
					r.Mode = upgradegate.MaintenanceConfiguration
					r.CheckConfiguration = func(context.Context, *upgrade.CandidateConfiguration, map[string]string) error { return nil }
				}), "trust domain or release root differs"},
			} {
				_, err := upgradegate.RunSignedGateProcessFixture(t, c.request, x.b.Material.Compatibility)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("%s: want refusal %q, got %v", name, c.want, err)
				}
				if after, err := upgrade.InspectControl(t.Context(), x.cfg); err != nil || !after.Equal(x.before) {
					t.Fatalf("%s: the refusal changed the installation: %v", name, err)
				}
			}
			// The new root's build of the installed release itself: a restart never changes the root.
			if _, err := upgradegate.RunSignedGateProcessFixture(t, with(func(r *upgradegate.Request) { r.Target = x.a.Identity }), x.a.Material.Compatibility); !errors.Is(err, upgradecompat.ErrRootTransition) {
				t.Fatalf("a restart must not change the root: %v", err)
			}

			// Startup preflight admits the transition; preparing a selection on the installed build does not.
			if err := upgradegate.PreflightSignedGateProcessFixture(t, accepted, x.b.Material.Compatibility, x.ciphertextPath); err != nil {
				t.Fatalf("startup preflight must admit the transition: %v", err)
			}
			if err := upgradegate.PreflightApplySignedGateProcessFixture(t, accepted, x.b.Material.Compatibility, x.ciphertextPath); err == nil || !strings.Contains(err.Error(), "differs from installed production trust") {
				t.Fatalf("preparing a selection must keep the recorded root: %v", err)
			}
			if after, err := upgrade.InspectControl(t.Context(), x.cfg); err != nil || !after.Equal(x.before) {
				t.Fatalf("a preflight changed the installation: %v", err)
			}

			result, err := upgradegate.RunSignedGateProcessFixture(t, accepted, x.b.Material.Compatibility)
			if err != nil || !result.Admission.Valid() || result.State.Maintenance || result.State.Applied.Release != x.b.Identity || result.State.ReleaseRootDigest != newRoot || result.State.Pending.PreviousRootDigest != oldRoot {
				t.Fatalf("the transition must reach the target under the new root: %v %+v", err, result.State)
			}
			restarted, err := upgradegate.RunSignedGateProcessFixture(t, accepted, x.b.Material.Compatibility)
			if err != nil || restarted.State.ReleaseRootDigest != newRoot {
				t.Fatalf("the new root's build must restart: %v", err)
			}
			// The old root cannot take the installation back, and its build no longer starts.
			old := accepted
			old.Pinned, old.BundleDirectory = x.installedRoot.Pinned, upgradegate.WriteBridgeBundleForTest(t, x.installedRoot, x.installedReleases, nil)
			if _, err := upgradegate.RunSignedGateProcessFixture(t, old, x.b.Material.Compatibility); !errors.Is(err, upgradecompat.ErrRootTransition) && (err == nil || !strings.Contains(err.Error(), "rollback")) {
				t.Fatalf("a build under the old root must not take the installation back: %v", err)
			}
			if after, err := upgrade.InspectControl(t.Context(), x.cfg); err != nil || !after.Equal(restarted.State) {
				t.Fatalf("the old root's build changed the installation: %v", err)
			}
		})
	}
}

// A transition interrupted right after it was recorded is already under the new root: only
// the new root's build finishes it, also after the statement expired, and later steps keep it.
func TestInterruptedRootTransitionFinishesOnlyUnderTheNewRoot(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			notAfter := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
			x := newBridgedRouteFixture(t, engine, notAfter, true, true)
			oldRoot, newRoot := releaseidentity.Hash(x.installedRoot.Pinned.Root), releaseidentity.Hash(x.f.Pinned.Root)
			request := x.request
			request.Evidence = x.evidence(t)
			if err := upgradegate.InterruptSignedGateFixtureAfterPrepare(t, request, x.b.Material.Compatibility); !errors.Is(err, upgradegate.ErrFixtureInterrupted) {
				t.Fatalf("the transition must be recorded and then interrupted: %v", err)
			}
			halted, err := upgrade.InspectControl(t.Context(), x.cfg)
			if err != nil || halted.ReleaseRootDigest != newRoot || halted.Pending.PreviousRootDigest != oldRoot || halted.Pending.Phase != upgrade.Prepared || halted.Applied.Release != x.a.Identity {
				t.Fatalf("the root must change with the prepared operation: %+v %v", halted, err)
			}
			old := request
			old.Pinned, old.Target = x.installedRoot.Pinned, x.a.Identity
			old.BundleDirectory = upgradegate.WriteBridgeBundleForTest(t, x.installedRoot, x.installedReleases, nil)
			if _, err := upgradegate.RunSignedGateProcessFixture(t, old, x.a.Material.Compatibility); err == nil || !strings.Contains(err.Error(), "release root differs") {
				t.Fatalf("the old root's build must not touch the interrupted transition: %v", err)
			}
			if after, err := upgrade.InspectControl(t.Context(), x.cfg); err != nil || !after.Equal(halted) {
				t.Fatalf("the refusal changed the installation: %v", err)
			}

			// The row's route is the statement's, so the root it says it left must be the statement's too.
			for name, root := range map[string]releaseidentity.Digest{"no root": "", "another root": releaseidentity.Hash([]byte("third root"))} {
				upgradegate.RewritePending(t, x.cfg, func(op *upgrade.Operation) { op.PreviousRootDigest = root })
				rewritten, err := upgrade.InspectControl(t.Context(), x.cfg)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := upgradegate.RunSignedGateProcessFixture(t, request, x.b.Material.Compatibility); !errors.Is(err, upgrade.ErrConflict) {
					t.Fatalf("%s: a row that differs from its statement must not resume: %v", name, err)
				}
				if after, err := upgrade.InspectControl(t.Context(), x.cfg); err != nil || !after.Equal(rewritten) || after.Pending.Phase != upgrade.Prepared || after.Pending.PreviousRootDigest != root {
					t.Fatalf("%s: the refusal changed the installation: %v", name, err)
				}
			}
			upgradegate.RewritePending(t, x.cfg, func(op *upgrade.Operation) { op.PreviousRootDigest = oldRoot })

			request.Clock = func() time.Time { return notAfter.Add(time.Second) }
			if _, err := upgradegate.RunSignedGateProcessFixture(t, request, x.b.Material.Compatibility); !errors.Is(err, upgradegate.ErrNextBinary) {
				t.Fatalf("the interrupted transition must reach B and wait for the next binary: %v", err)
			}
			result, err := upgradegate.RunSignedGateProcessFixture(t, request, x.c.Material.Compatibility)
			if err != nil || result.State.Applied.Release != x.c.Identity || result.State.ReleaseRootDigest != newRoot || result.State.Pending.Hop != 1 || result.State.Pending.PreviousRootDigest != "" {
				t.Fatalf("the later step must finish under the new root: %v %+v", err, result.State)
			}
		})
	}
}

// The operator's own commands cross the root the same way: the export reads the recorded root,
// and an offline drill, which has no database to read, takes it from the statement and then
// requires the archive's own row to record it.
func TestRootTransitionExportAndOfflineDrill(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			x := newBridgedRouteFixture(t, engine, time.Now().Add(24*time.Hour), false, true)
			identity, recipient, err := backup.GenerateIdentity()
			if err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{Store: config.Datastore{Engine: config.Engine(engine), Path: x.cfg.Path, DSN: x.cfg.DSN}, BackupRecipients: []string{recipient}}
			cfg.Upgrade.RevocationCheck, cfg.Upgrade.StateDirectory = "off", t.TempDir()
			custody := t.TempDir()
			write := func(name, content string) string {
				path := filepath.Join(custody, name)
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			identityFile, rootFile, signingKey := write("identity.txt", identity), write("root.txt", crypto.EncodeRootKey(x.request.RootKey)), write("operator.key", "not a key")
			// roundTrip exports under root and drills the archive offline. The signer cannot run, so
			// reaching it is the drill's success.
			roundTrip := func(directory string, root releaseidentity.Digest) (exported, drilled error) {
				t.Helper()
				trust := app.TrustContext{BundleDirectory: directory, Pinned: x.f.Pinned, Target: x.b.Identity, OperatorPin: x.operator, InstalledRoot: root}
				var output bytes.Buffer
				if err := app.RunUpgradeBackup(t.Context(), cfg, []string{"upgrade-export", "--out", t.TempDir(), "--json"}, &output, trust); err != nil {
					return err, nil
				}
				var paths struct {
					Ciphertext string `json:"ciphertext"`
					Receipt    string `json:"receipt"`
				}
				if err := json.Unmarshal(output.Bytes(), &paths); err != nil {
					t.Fatal(err)
				}
				scratch := upgradegate.GateStoreForProcessTest(t, engine)
				args := []string{"upgrade-drill", "--from", paths.Ciphertext, "--receipt", paths.Receipt, "--identity-file", identityFile, "--root-key-file", rootFile, "--principal", "usr_process", "--project", "org_process/prj_process", "--out", t.TempDir(), "--signing-key", signingKey, "--cosign", filepath.Join(custody, "absent-cosign")}
				if engine == releaseidentity.SQLite {
					args = append(args, "--target-sqlite", scratch.Path)
				} else {
					args = append(args, "--target-postgres-dsn-file", write("scratch.dsn", scratch.DSN))
				}
				trust.InstalledRoot = ""
				return nil, app.RunUpgradeBackup(t.Context(), cfg, args, new(bytes.Buffer), trust)
			}
			if exported, drilled := roundTrip(x.request.BundleDirectory, x.before.ReleaseRootDigest); exported != nil || drilled == nil || !strings.Contains(drilled.Error(), "local operator signing failed") {
				t.Fatalf("export and offline drill must reach the operator's signature: %v / %v", exported, drilled)
			}
			if exported, _ := roundTrip(x.request.BundleDirectory, ""); exported == nil {
				t.Fatal("an export under the new root's own graph has no route here")
			}

			// A statement from a third root: the archive records another root, so its drill proves nothing.
			third := releaseidentity.Hash([]byte("third root"))
			var statement releasetrust.BridgeStatement
			if err := json.Unmarshal(x.raw, &statement); err != nil {
				t.Fatal(err)
			}
			statement.SourceRootSHA256 = third
			raw := trustfixture.JSON(t, statement)
			x.f.Catalog.Bridges, x.f.Catalog.Sequence = []releaseidentity.Digest{releaseidentity.Hash(raw)}, x.f.Catalog.Sequence+1
			directory := upgradegate.WriteBridgeBundleForTest(t, x.f, []trustfixture.SignedRelease{x.a, x.b}, []releasetrust.BridgeMaterial{{Statement: raw, Signature: trustfixture.Sign(t, x.f.RecoverySigner, raw)}})
			if exported, _ := roundTrip(directory, x.before.ReleaseRootDigest); !errors.Is(exported, upgradecompat.ErrRootTransition) {
				t.Fatalf("the export must refuse a statement from another root: %v", exported)
			}
			if exported, drilled := roundTrip(directory, third); exported != nil || !errors.Is(drilled, upgrade.ErrConflict) {
				t.Fatalf("the drill must refuse an archive that records another root: %v / %v", exported, drilled)
			}
		})
	}
}

// A restored store cannot change its release root in the same start: it first has to run
// under its own root again, on fresh evidence.
func TestRestoredStoreKeepsItsRootUntilItRanAgain(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			x := newBridgedRouteFixture(t, engine, time.Now().Add(24*time.Hour), false, true)
			db := openGateStore(t, x.cfg)
			restored, err := reconcileRestoredStore(t, x.cfg, db)
			if err != nil || !restored.Maintenance || restored.RecoveryIncarnation == x.before.RecoveryIncarnation {
				t.Fatalf("restore: %v %+v", err, restored)
			}
			for _, mode := range []upgradegate.Mode{upgradegate.Boot, upgradegate.Migrate} {
				request := x.request
				request.Mode, request.Evidence = mode, x.evidence(t)
				if _, err := upgradegate.RunSignedGateProcessFixture(t, request, x.b.Material.Compatibility); err == nil || !strings.Contains(err.Error(), "trust domain or release root differs") {
					t.Fatalf("mode %v: a restored store took a new root: %v", mode, err)
				}
				if after, err := upgrade.InspectControl(t.Context(), x.cfg); err != nil || !after.Equal(restored) {
					t.Fatalf("mode %v: the refusal changed the restored store: %v", mode, err)
				}
			}
		})
	}
}

// The gate can finish a restored store and the process can stop before the server fences the
// restored configuration. A root transition from there needs both the evidence and the
// statement, and leaves the fence to the server.
func TestRootTransitionWithRestoredConfigurationNeedsBothProofsAndKeepsTheFence(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			x := newBridgedRouteFixture(t, engine, time.Now().Add(24*time.Hour), false, true)
			installed := x.request
			installed.Pinned, installed.Target = x.installedRoot.Pinned, x.a.Identity
			installed.BundleDirectory = upgradegate.WriteBridgeBundleForTest(t, x.installedRoot, x.installedReleases[:1], nil)
			booted, err := upgradegate.RunSignedGateProcessFixture(t, installed, x.a.Material.Compatibility)
			if err != nil {
				t.Fatal(err)
			}
			upgradegate.SeedRestoredConfigurationForTest(t, x.cfg, booted, x.request.RootKey)
			db := openGateStore(t, x.cfg)
			fence := func() string {
				t.Helper()
				var incarnation string
				if err := db.QueryRowContext(t.Context(), "SELECT incarnation FROM self_config_binding WHERE id=1").Scan(&incarnation); err != nil {
					t.Fatal(err)
				}
				return incarnation
			}
			stale := fence()
			if current, err := booted.State.RecoveryIncarnation.MarshalText(); err != nil || stale == string(current) {
				t.Fatalf("the seeded configuration must name another incarnation: %v", err)
			}

			accepted, checked := x.request, 0
			accepted.Evidence = x.evidence(t)
			accepted.CheckConfiguration = func(context.Context, *upgrade.CandidateConfiguration, map[string]string) error {
				checked++
				return nil
			}
			noEvidence, noStatement := accepted, accepted
			noEvidence.Evidence = backupreceipt.EvidenceMaterial{}
			catalogued := x.f.Catalog.Bridges
			x.f.Catalog.Bridges = []releaseidentity.Digest{}
			noStatement.BundleDirectory = upgradegate.WriteBridgeBundleForTest(t, x.f, []trustfixture.SignedRelease{x.a, x.b}, nil)
			x.f.Catalog.Bridges = catalogued
			for want, request := range map[string]upgradegate.Request{"needs fresh backup evidence": noEvidence, upgradecompat.ErrRootTransition.Error(): noStatement} {
				if _, err := upgradegate.RunSignedGateProcessFixture(t, request, x.b.Material.Compatibility); err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("want refusal %q, got %v", want, err)
				}
				if after, err := upgrade.InspectControl(t.Context(), x.cfg); err != nil || !after.Equal(booted.State) || fence() != stale {
					t.Fatalf("%s: the refusal changed the installation: %v", want, err)
				}
			}
			if checked != 0 {
				t.Fatal("a refused transition read the managed configuration")
			}

			result, err := upgradegate.RunSignedGateProcessFixture(t, accepted, x.b.Material.Compatibility)
			if err != nil || result.State.ReleaseRootDigest != releaseidentity.Hash(x.f.Pinned.Root) || checked == 0 {
				t.Fatalf("the transition must pass with both proofs and check the configuration: %v, %d checks", err, checked)
			}
			if fence() != stale {
				t.Fatal("the transition lifted the fence of the restored configuration")
			}
		})
	}
}

func openGateStore(t *testing.T, cfg upgrade.Config) *sql.DB {
	t.Helper()
	driver, dsn := "pgx", cfg.DSN
	if cfg.Engine == releaseidentity.SQLite {
		driver, dsn = "sqlite", cfg.Path
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// reconcileRestoredStore does to the control state what a restore does.
func reconcileRestoredStore(t *testing.T, cfg upgrade.Config, db *sql.DB) (upgrade.State, error) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), "UPDATE auth_instance_state SET credential_epoch=credential_epoch+1,restore_epoch=credential_epoch+1 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if cfg.Engine == releaseidentity.SQLite {
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		state, err := upgrade.ReconcileSQLiteRestore(t.Context(), tx)
		return state, errors.Join(err, tx.Commit())
	}
	conn, err := pgx.Connect(t.Context(), cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	state, err := upgrade.ReconcilePostgresRestore(t.Context(), tx)
	return state, errors.Join(err, tx.Commit(t.Context()))
}
