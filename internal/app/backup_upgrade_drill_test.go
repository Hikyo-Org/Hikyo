package app

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/crypto/backup"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/keyring"
	"github.com/Hikyo-Org/hikyo/internal/store/rowsec"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	bundlefixture "github.com/Hikyo-Org/hikyo/internal/upgradebundle/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
	"github.com/jackc/pgx/v5"
)

// upgradeDrillServer is the SQLite file a drill database will occupy, or the
// PostgreSQL server only: PrepareTemplate makes and drops its own database
// there, so a fixture it fills creates none.
func upgradeDrillServer(t *testing.T, engine store.Engine) store.Config {
	t.Helper()
	cfg := store.Config{Engine: engine, Path: filepath.Join(t.TempDir(), "drill.db")}
	if engine == store.EngineSQLite {
		return cfg
	}
	dsn := os.Getenv("HIKYO_TEST_POSTGRES_DSN")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI requires HIKYO_TEST_POSTGRES_DSN")
		}
		t.Skip("HIKYO_TEST_POSTGRES_DSN not set")
	}
	cfg.Path = ""
	cfg.DSN = dsn
	return cfg
}

// upgradeDrillDatabase creates a database the test owns, for a fixture the
// template fixture does not fill: a distinct installation, a restore scratch or
// a historical source built by hand.
func upgradeDrillDatabase(t *testing.T, engine store.Engine) store.Config {
	t.Helper()
	cfg := upgradeDrillServer(t, engine)
	if engine == store.EngineSQLite {
		return cfg
	}
	dsn := cfg.DSN
	admin, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := scratchName("hikyo_f4_drill")
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+ident); err != nil {
		admin.Close(t.Context())
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// DROP DATABASE forces an immediate checkpoint; under a loaded CI
		// runner its fsync alone took about 5 s (#694). Bound the drop far
		// above that so cleanup fails only when the server is truly stuck.
		cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP DATABASE "+ident+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		admin.Close(cleanup)
	})
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scheme != "postgres" && parsed.Scheme != "postgresql" {
		t.Fatal("scratch fixture needs a PostgreSQL URL DSN")
	}
	parsed.Path = "/" + name
	cfg.Path = ""
	cfg.DSN = parsed.String()
	owned, err := pgx.Connect(t.Context(), cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	var actual string
	checkErr := owned.QueryRow(t.Context(), "SELECT current_database()").Scan(&actual)
	closeErr := owned.Close(t.Context())
	if checkErr != nil || closeErr != nil || actual != name {
		t.Fatal("scratch DSN did not select the exclusively allocated database")
	}

	return cfg
}
func drillExec(t *testing.T, db *store.DB, query string, args ...any) {
	t.Helper()
	var err error
	if db.Engine() == store.EngineSQLite {
		_, err = db.SQLiteWrite().ExecContext(t.Context(), query, args...)
	} else {
		_, err = db.PG().Exec(t.Context(), query, args...)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func drillCount(t *testing.T, db *store.DB, query string) int {
	t.Helper()
	var count int
	var err error
	if db.Engine() == store.EngineSQLite {
		err = db.SQLiteRead().QueryRowContext(t.Context(), query).Scan(&count)
	} else {
		err = db.PG().QueryRow(t.Context(), query).Scan(&count)
	}
	if err != nil {
		t.Fatal(err)
	}
	return count
}

type upgradeDrillFixture struct {
	cfg      store.Config
	bundle   bundlefixture.Fixture
	request  UpgradeDrillRequest
	source   upgrade.InstalledSource
	proposal backupreceipt.LegacyProposal
	signer   *trustfixture.Fixture
	archive  string
	root     []byte
}

var distinctInstallations sync.Map

// requireDistinctInstallations gives every drill fixture of t its own
// installation identity, for a test that builds two instances.
func requireDistinctInstallations(t *testing.T) {
	distinctInstallations.Store(t, struct{}{})
	t.Cleanup(func() { distinctInstallations.Delete(t) })
}

func newUpgradeDrillFixture(t *testing.T, engine store.Engine, secret, hierarchy bool, prepare ...func(*store.DB)) upgradeDrillFixture {
	return newUpgradeDrillFixtureWith(t, engine, secret, hierarchy, backup.GenerateIdentity, prepare...)
}

// newUpgradeDrillFixtureWith mints the operator backup identity with generate,
// so every drill consumer can run for X25519 and for hybrid custody.
func newUpgradeDrillFixtureWith(t *testing.T, engine store.Engine, secret, hierarchy bool, generate func() (string, string, error), prepare ...func(*store.DB)) upgradeDrillFixture {
	t.Helper()
	root, err := crypto.GenerateRootKey()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { crypto.Zero(root) })
	var cfg store.Config
	var authority upgrade.Admission
	if _, distinct := distinctInstallations.Load(t); distinct {
		cfg = upgradeDrillDatabase(t, engine)
		authority = gatefixture.Prepare(t, upgrade.Config{Engine: releaseidentity.Engine(engine), Path: cfg.Path, DSN: cfg.DSN}, store.MigrationsFS, "migrations/"+string(engine), slices.Clone(root))
	} else {
		var gated upgrade.Config
		cfg = upgradeDrillServer(t, engine)
		authority, gated = gatefixture.PrepareTemplate(t, upgrade.Config{Engine: releaseidentity.Engine(engine), Path: cfg.Path, DSN: cfg.DSN}, store.MigrationsFS, "migrations/"+string(engine), slices.Clone(root))
		cfg.DSN = gated.DSN
	}
	db, err := store.Open(t.Context(), cfg, authority)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	var kr *crypto.Keyring
	if hierarchy {
		kr, err = crypto.LoadKeyring(t.Context(), &keyring.Store{DB: db}, slices.Clone(root))
		if err != nil {
			t.Fatal(err)
		}
	}
	if secret {
		for _, query := range []string{
			`INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ('org_drill','Drill',TRUE,'{}','2026-09-05T00:00:00Z')`,
			`INSERT INTO projects (id,org_id,name,created_at) VALUES ('prj_drill','org_drill','Drill','2026-09-05T00:00:00Z')`,
			`INSERT INTO environments (id,org_id,project_id,name,note,created_at,display_order) VALUES ('env_drill','org_drill','prj_drill','drill','','2026-09-05T00:00:00Z',0)`,
			`INSERT INTO keys (id,org_id,project_id,name,folder_path,classification,description,deprecated,deprecation_note,declaration,required_mode,forbidden_mode,created_at) VALUES ('key_drill','org_drill','prj_drill','DRILL_SECRET','','secret','',FALSE,'','{}','none','none','2026-09-05T00:00:00Z')`,
			`INSERT INTO principals (id,kind,created_at) VALUES ('usr_drill','human','2026-09-05T00:00:00Z')`,
			`INSERT INTO grants (id,principal_id,capability,org_id,project_id,env_id,created_at) VALUES ('gr_drill','usr_drill','manage-identities','org_drill','prj_drill',NULL,'2026-09-05T00:00:00Z')`,
			`INSERT INTO grant_origins (id,grant_id,kind,subject,created_at) VALUES ('gor_drill','gr_drill','manual','usr_drill','2026-09-05T00:00:00Z')`,
		} {
			drillExec(t, db, query)
		}
		sealer, err := kr.ForProject(t.Context(), "org_drill", "prj_drill")
		if err != nil {
			t.Fatal(err)
		}
		sealed, err := sealer.SealValue(crypto.ValueAAD{OrgID: "org_drill", ProjectID: "prj_drill", EnvID: "env_drill", KeyID: "key_drill", RowID: "val_drill", FieldTag: "value"}, []byte("synthetic-never-output-secret"))
		if err != nil {
			t.Fatal(err)
		}
		drillExec(t, db, `INSERT INTO value_entries (id,org_id,project_id,environment_id,key_id,ciphertext,updated_at,updated_by) VALUES ('val_drill','org_drill','prj_drill','env_drill','key_drill',$1,'2026-09-05T00:00:00Z','usr_drill')`, sealed)
		// The drill checks the keys in use only.
		drillExec(t, db, `INSERT INTO tier3_keys (id,purpose,org_id,project_id,version,master_key_version,state,blob,created_at) SELECT 'stray','project','org_gone','prj_gone',1,master_key_version,'active',blob,created_at FROM tier3_keys WHERE purpose='token' AND state='active'`)
	}
	for _, fn := range prepare {
		fn(db)
	}
	// Construct a historical pre-ledger fixture only after real runtime admission
	// and key writes. Removing the new control storage models the archive produced
	// by the old release; no runtime operation runs after this test-only surgery.
	if !hierarchy {
		drillExec(t, db, "DELETE FROM tier3_keys")
		drillExec(t, db, "DELETE FROM master_keys")
	}
	for _, table := range []string{"upgrade_pending", "upgrade_nonces", "upgrade_control"} {
		drillExec(t, db, "DROP TABLE "+table)
	}
	removePostLegacyAdditionsFixture(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	migrations, err := upgrade.PinnedLegacyManifest(releaseidentity.Engine(engine))
	if err != nil {
		t.Fatal(err)
	}
	inspected, err := upgrade.InspectInstalled(t.Context(), upgrade.Config{Engine: releaseidentity.Engine(engine), Path: cfg.Path, DSN: cfg.DSN}, migrations)
	if err != nil {
		t.Fatal(err)
	}
	source := upgradecompat.InstalledSource{Identity: inspected.Source, Migrations: migrations, SchemaSHA256: inspected.SchemaDigest}
	bundle := bundlefixture.Write(t, source, []bundlefixture.Target{
		{Version: "1.0.0", Sequence: 1, Commit: strings.Repeat("a", 40), Migrations: migrations, SchemaSHA256: inspected.SchemaDigest},
		{Version: "1.1.0", Sequence: 2, Commit: strings.Repeat("b", 40), Migrations: migrations, SchemaSHA256: inspected.SchemaDigest},
	})
	bundle.Target = bundle.Identities[0]
	bundle.Plan, err = bundle.Bundle.Plan(source, bundle.Target)
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := backupreceipt.NewLegacyProposal()
	if err != nil {
		t.Fatal(err)
	}
	identity, recipient, err := generate()
	if err != nil {
		t.Fatal(err)
	}
	exported := exportDrillPreparation(t, cfg, backup.Options{Recipients: []string{recipient}}, bundle.Plan, &proposal)
	if err != nil {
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
	t.Cleanup(func() {
		if err := pinned.Close(); err != nil {
			t.Error(err)
		}
	})
	pin, err := backupreceipt.PinOperator(inspected.InstanceID, bundle.Signer.PrimaryPublic)
	if err != nil {
		t.Fatal(err)
	}
	request := UpgradeDrillRequest{Scratch: upgradeDrillDatabase(t, engine), Ciphertext: pinned, Receipt: receipt, Plan: bundle.Plan, Operator: pin, Unlock: backup.Unlock{Identity: identity}, RootKey: slices.Clone(root), Now: time.Now().UTC(), Lifetime: time.Hour}
	if secret {
		request.Principal = domain.PrincipalID("usr_drill")
		request.Scope = domain.Scope{Org: "org_drill", Project: "prj_drill"}
	}
	return upgradeDrillFixture{cfg: cfg, bundle: bundle, request: request, source: inspected, proposal: proposal, signer: bundle.Signer, archive: exported.Path, root: root}
}

func TestLegacyDrillFixtureRefusesCLILoginEvidence(t *testing.T) {
	t.Parallel()
	const childVariable = "HIKYO_TEST_LEGACY_CLI_EVIDENCE"
	if child := os.Getenv(childVariable); child != "" {
		engine, evidence, ok := strings.Cut(child, "/")
		if !ok {
			t.Fatal("invalid legacy fixture child selection")
		}
		newUpgradeDrillFixture(t, store.Engine(engine), true, true, func(db *store.DB) {
			if evidence == "handoff" {
				drillExec(t, db, `INSERT INTO cli_login_handoffs (id,state_verifier,transport,pkce_challenge,redirect_uri,created_at,expires_at,last_poll_at) VALUES ('cli_evidence',$1,'loopback','challenge','http://127.0.0.1:41234/callback','2026-09-05T00:00:00Z','2026-09-05T00:01:00Z','2026-09-05T00:00:00Z')`, []byte("synthetic-state"))
			} else if evidence == "session" {
				drillExec(t, db, `INSERT INTO sessions (id,principal_id,verifier,artifact,session_generation,credential_epoch,auth_method,factors,authenticated_at,created_at,last_seen_at,idle_expires_at,absolute_expires_at,source_ip,user_agent,cli_handoff_id) VALUES ('ses_cli_evidence','usr_drill',$1,'cli',1,1,'local-password','["password"]','2026-09-05T00:00:00Z','2026-09-05T00:00:00Z','2026-09-05T00:00:00Z','2026-09-05T00:01:00Z','2026-09-05T01:00:00Z','','','cli_evidence')`, []byte("synthetic-session"))
			} else {
				t.Fatal("invalid CLI evidence selection")
			}
		})
		t.Fatal("legacy fixture discarded CLI login evidence")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		if engine == store.EnginePostgres && os.Getenv("HIKYO_TEST_POSTGRES_DSN") == "" {
			if os.Getenv("CI") != "" {
				t.Fatal("CI requires HIKYO_TEST_POSTGRES_DSN")
			}
			continue
		}
		for evidence, query := range map[string]string{"handoff": "SELECT COUNT(*) FROM cli_login_handoffs", "session": "SELECT COUNT(*) FROM sessions WHERE cli_handoff_id IS NOT NULL"} {
			t.Run(string(engine)+"/"+evidence, func(t *testing.T) {
				// The child builds a SQLite fixture; leave both to the plain pass.
				if engine == store.EngineSQLite {
					gatefixture.SkipSQLiteUnderRace(t)
				}
				command := exec.CommandContext(t.Context(), executable, "-test.run=^TestLegacyDrillFixtureRefusesCLILoginEvidence$")
				command.Env = append(os.Environ(), childVariable+"="+string(engine)+"/"+evidence)
				output, err := command.CombinedOutput()
				if err == nil || !bytes.Contains(output, []byte("legacy drill fixture cannot discard")) || !bytes.Contains(output, []byte(query)) {
					t.Fatalf("legacy fixture did not refuse %s evidence: %v\n%s", evidence, err, output)
				}
			})
		}
	}
}

func TestLegacyDrillFixtureRefusesProjectCapacityEvidence(t *testing.T) {
	t.Parallel()
	const childVariable = "HIKYO_TEST_LEGACY_CAPACITY_EVIDENCE"
	if child := os.Getenv(childVariable); child != "" {
		engine, evidence, ok := strings.Cut(child, "/")
		if !ok {
			t.Fatal("invalid capacity evidence selection")
		}
		newUpgradeDrillFixture(t, store.Engine(engine), true, true, func(db *store.DB) {
			switch evidence {
			case "override":
				drillExec(t, db, "UPDATE projects SET key_limit_override=5000 WHERE id='prj_drill'")
			case "revision":
				drillExec(t, db, "UPDATE projects SET key_limit_revision=1 WHERE id='prj_drill'")
			default:
				t.Fatal("invalid capacity evidence selection")
			}
		})
		t.Fatal("legacy fixture discarded project capacity evidence")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		if engine == store.EnginePostgres && os.Getenv("HIKYO_TEST_POSTGRES_DSN") == "" {
			if os.Getenv("CI") != "" {
				t.Fatal("CI requires HIKYO_TEST_POSTGRES_DSN")
			}
			continue
		}
		for _, evidence := range []string{"override", "revision"} {
			t.Run(string(engine)+"/"+evidence, func(t *testing.T) {
				// The child builds a SQLite fixture; leave both to the plain pass.
				if engine == store.EngineSQLite {
					gatefixture.SkipSQLiteUnderRace(t)
				}
				command := exec.CommandContext(t.Context(), executable, "-test.run=^TestLegacyDrillFixtureRefusesProjectCapacityEvidence$")
				command.Env = append(os.Environ(), childVariable+"="+string(engine)+"/"+evidence)
				output, err := command.CombinedOutput()
				if err == nil || !bytes.Contains(output, []byte("legacy drill fixture cannot discard")) || !bytes.Contains(output, []byte("SELECT COUNT(*) FROM projects WHERE key_limit_override IS NOT NULL OR key_limit_revision <> 0")) {
					t.Fatalf("legacy fixture did not refuse %s evidence: %v\n%s", evidence, err, output)
				}
			})
		}
	}
}

// The runtime-created fixture includes migrations 45 through 87 (88 on
// PostgreSQL), then 89 through 112 (113 on PostgreSQL), 114, 115, 116 (PostgreSQL), 117, 118, 119, 120 and 121, while the sole admitted legacy genesis
// ends at 44. Model that historical archive by removing only the enumerated,
// pristine additions. Any recorded diagnostics, audit policy, privacy
// restriction, configuration, ceremony, adapter finding, contact email, issuer
// CA trust, parameter contract, project capacity policy, chrome identity,
// personal value, webhook protocol floor or manual-pairing consent and
// authentication state refuses removal. The subsequent pinned catalog inspection proves the exact
// legacy schema and migration digest; this test-only surgery adds no runtime
// downgrade capability.
func removePostLegacyAdditionsFixture(t *testing.T, db *store.DB) {
	t.Helper()
	engine := releaseidentity.Engine(db.Engine())
	legacy, err := upgrade.PinnedLegacyManifest(engine)
	if err != nil {
		t.Fatal(err)
	}
	current, err := releaseidentity.BuildMigrationManifest(store.MigrationsFS, "migrations/"+string(engine), engine)
	if err != nil {
		t.Fatal(err)
	}
	// 00088 (audit commit-order lookup) is PostgreSQL-only.
	versions := []uint64{45, 46, 47, 48, 49, 50, 51, 52, 53, 54, 55, 56, 57, 58, 59, 60, 61, 62, 63, 64, 65, 66, 67, 68, 69, 70, 71, 72, 73, 74, 75, 76, 77, 78, 79, 80, 81, 82, 83, 84, 85, 86, 87}
	if engine == releaseidentity.Postgres {
		versions = append(versions, 88)
	}
	// 00089 (principal containment), 00090 (incident ledger), 00091 (credential
	// rotation), 00092 (rotation revoke deadline), 00093 (rotation manual run),
	// 00094 (rotation restore hold), 00095 (OIDC lifecycle), 00096 (owed-run index
	// on rotation_runs, which goes with that table), 00097 (mint reauth handoff
	// checks on the empty cli_reauth_handoffs), 00098 (access reauth handoff
	// checks on the same table), 00099 (the all-projects rule mode, on the
	// rules and rule_items tables the 00070 reversal drops whole), 00100 and
	// 00101 (the install profile and TLS install default columns on
	// instance_identity, dropped below), 00102 (pairing protocol v2: the
	// used-code table, plus columns on a table the 00079 reversal drops whole),
	// 00103 (the instance-admin step-up posture), 00104 (environment selectors
	// by name, on the rules and rule_items tables the 00070 reversal drops whole)
	// 00105 (authority index on rotations, which goes with that table) and 00106
	// (authority establishment stamp) 00107 (grant read indexes), 00108 (protection generation) and
	// 00109 (project storage accounting), 00110 (write path indexes), 00111 (audit
	// rights), 00112 (allowed networks), 00114 (principal delete indexes),
	// 00115 (remote connection kind), 00120 (incident item, developer
	// credential and certificate indexes) and 00121 (encrypted webhook protocol
	// floors) are on both engines.
	versions = append(versions, 89, 90, 91, 92, 93, 94, 95, 96, 97, 98, 99, 100, 101, 102, 103, 104, 105, 106, 107, 108, 109, 110, 111, 112)
	// 00113 (row-level security policies) and 00116 (audit pruning by unit, which
	// replaces two functions of 00111 that its reversal drops by name) are
	// PostgreSQL-only.
	if engine == releaseidentity.Postgres {
		versions = append(versions, 113)
	}
	// 00117 (project-scoped bindings) is on both engines.
	// 00118 (SAML reauth windows, on the empty reauth_windows) is on both engines.
	// 00119 (one pending sign-up per address and scope) is on both engines.
	versions = append(versions, 114, 115)
	if engine == releaseidentity.Postgres {
		versions = append(versions, 116)
	}
	versions = append(versions, 117)
	versions = append(versions, 118)
	versions = append(versions, 119, 120, 121)
	if len(current.Entries) != len(legacy.Entries)+len(versions) || !slices.Equal(current.Entries[:len(legacy.Entries)], legacy.Entries) {
		t.Fatal("legacy drill fixture requires the immutable migration prefix plus migrations 45 through 87 (88 on PostgreSQL), then 89 through 112 (113 on PostgreSQL), 114, 115, 116 (PostgreSQL), 117, 118, 119, 120 and 121 only")
	}
	for i, version := range versions {
		if current.Entries[len(legacy.Entries)+i].Version != version {
			t.Fatal("legacy drill fixture has an unreviewed post-legacy migration")
		}
	}
	const pristine = `SELECT COUNT(*) FROM ops_diagnostics WHERE singleton=1 AND escrow_verified_at IS NULL AND escrow_instance_id='' AND escrow_incarnation='' AND escrow_root_epoch=0 AND last_reencrypt_success IS NULL`
	var untouched int
	if db.Engine() == store.EngineSQLite {
		err = db.SQLiteRead().QueryRowContext(t.Context(), pristine).Scan(&untouched)
	} else {
		err = db.PG().QueryRow(t.Context(), pristine).Scan(&untouched)
	}
	if err != nil || untouched != 1 {
		t.Fatal("legacy drill fixture cannot discard diagnostic evidence", err)
	}
	for _, query := range []string{
		"SELECT COUNT(*) FROM backup_state WHERE last_prune_attempt_at IS NOT NULL OR last_prune_attempt_id <> '' OR prune_failure_reason <> '' OR retained_expired_archives <> 0 OR last_artifact_sha256 <> ''",
		// 00080: only the untouched refusal seed is disposable.
		`SELECT COUNT(*) FROM auth_refusal_window WHERE window_start <> 0 OR state <> '{"counts":[0,0,0,0,0],"samples":[]}'`,
		"SELECT COUNT(*) FROM audit_retention_policy",
		"SELECT COUNT(*) FROM principals WHERE privacy_state <> 'active'",
		"SELECT COUNT(*) FROM remotes WHERE connection_kind <> 'unknown'",
		"SELECT COUNT(*) FROM self_config_binding",
		"SELECT COUNT(*) FROM self_config_jobs",
		"SELECT COUNT(*) FROM self_config_nodes",
		"SELECT COUNT(*) FROM self_config_retention",
		"SELECT COUNT(*) FROM self_config_seed_attestations",
		"SELECT COUNT(*) FROM self_config_seed_inputs",
		"SELECT COUNT(*) FROM self_config_rollouts",
		"SELECT COUNT(*) FROM self_config_rollout_sequences",
		"SELECT COUNT(*) FROM cli_reauth_handoffs",
		"SELECT COUNT(*) FROM cli_login_handoffs",
		"SELECT COUNT(*) FROM sessions WHERE cli_handoff_id IS NOT NULL",
		// 00079: even expired or consumed pairing records are evidence and
		// must not be silently removed to synthesize a legacy archive.
		"SELECT COUNT(*) FROM remote_pairing_invites",
		"SELECT COUNT(*) FROM remote_paired_connections",
		"SELECT COUNT(*) FROM remote_pairing_replays",
		// 00102: a remembered code is single-use evidence.
		"SELECT COUNT(*) FROM remote_pairing_codes",
		"SELECT COUNT(*) FROM developer_credentials",
		"SELECT COUNT(*) FROM developer_credential_policy WHERE max_lifetime_seconds <> 28800",
		"SELECT COUNT(*) FROM adapters",
		"SELECT COUNT(*) FROM adapter_conflicts WHERE observed_provider_version IS NOT NULL",
		"SELECT COUNT(*) FROM adapter_conflicts WHERE observed_provider_witness <> ''",
		"SELECT COUNT(*) FROM adapter_effects WHERE finding <> ''",
		"SELECT COUNT(*) FROM accounts WHERE email <> ''",
		"SELECT COUNT(*) FROM federation_issuers WHERE ca_bundle_pem <> ''",
		"SELECT COUNT(*) FROM environments WHERE parameters_json <> '{}'",
		"SELECT COUNT(*) FROM snapshots WHERE parameter_contract <> '{}'",
		"SELECT COUNT(*) FROM projects WHERE key_limit_override IS NOT NULL OR key_limit_revision <> 0",
		// 00086: a personal value or notice is a developer's own data, a
		// personal requirement is schema evidence, and a consented developer
		// credential is covered by the check above.
		"SELECT COUNT(*) FROM personal_values",
		"SELECT COUNT(*) FROM personal_value_notices",
		"SELECT COUNT(*) FROM key_personal_required_environments",
		// 00085: a customised hue, mark or uploaded image is operator evidence.
		"SELECT COUNT(*) FROM orgs WHERE identity_hue <> 195 OR identity_mark IS NOT NULL OR identity_image IS NOT NULL OR identity_image_type IS NOT NULL OR identity_image_version IS NOT NULL",
		"SELECT COUNT(*) FROM projects WHERE identity_hue <> 195 OR identity_mark IS NOT NULL OR identity_image IS NOT NULL OR identity_image_type IS NOT NULL OR identity_image_version IS NOT NULL",
		// 00091 (credential rotation): a configured rotation or recorded run is
		// operator evidence.
		"SELECT COUNT(*) FROM rotations",
		"SELECT COUNT(*) FROM rotation_runs",
		"SELECT COUNT(*) FROM rotation_effects",
		// 00090 (incident ledger): a recorded incident is incident evidence.
		"SELECT COUNT(*) FROM incidents",
		"SELECT COUNT(*) FROM incident_items",
		// 00089 (principal containment): a held principal is incident evidence.
		"SELECT COUNT(*) FROM principals WHERE containment_state <> 'none' OR contained_at IS NOT NULL OR contained_incident_id IS NOT NULL",
		// 00087 (email invitations): a pending invitation is operator evidence.
		"SELECT COUNT(*) FROM org_email_invitations",
		// 00057 (social sign-in): nothing registration-shaped may be discarded,
		// and the sqlite sessions restore below cascades into reauth windows.
		"SELECT COUNT(*) FROM registration_policies",
		"SELECT COUNT(*) FROM registration_signups",
		"SELECT COUNT(*) FROM oauth2_providers",
		"SELECT COUNT(*) FROM oauth2_transactions",
		"SELECT COUNT(*) FROM credential_establish_evidence",
		"SELECT COUNT(*) FROM orgs WHERE origin <> 'manual' OR registration_policy_id IS NOT NULL",
		"SELECT COUNT(*) FROM external_identities WHERE kind = 'oauth2'",
		"SELECT COUNT(*) FROM credential_authorities WHERE established_credential_kind <> 'password'",
		"SELECT COUNT(*) FROM grant_origins WHERE kind = 'registration'",
		"SELECT COUNT(*) FROM accounts WHERE email_verified_at IS NOT NULL",
		"SELECT COUNT(*) FROM oidc_transactions",
		"SELECT COUNT(*) FROM reauth_windows",
		// 00059 (delivery-target condition reporting): no report or quota
		// notice may be discarded by the reversal below.
		"SELECT COUNT(*) FROM delivery_target_reports",
		"SELECT COUNT(*) FROM delivery_target_quota_notices",
		// 00061 (SSH user certificates): no CA, key, profile, requester or
		// certificate record may be discarded by the reversal below.
		"SELECT COUNT(*) FROM ssh_cas",
		"SELECT COUNT(*) FROM ssh_ca_keys",
		"SELECT COUNT(*) FROM ssh_profiles",
		"SELECT COUNT(*) FROM ssh_profile_requesters",
		"SELECT COUNT(*) FROM ssh_certificates",
		"SELECT COUNT(*) FROM rules",
		"SELECT COUNT(*) FROM rule_items",
		"SELECT COUNT(*) FROM file_targets",
		"SELECT COUNT(*) FROM file_target_keys",
		"SELECT COUNT(*) FROM access_policies",
		"SELECT COUNT(*) FROM access_policy_approvers",
		"SELECT COUNT(*) FROM access_policy_bypassers",
		"SELECT COUNT(*) FROM access_requests",
		"SELECT COUNT(*) FROM access_votes",
		"SELECT COUNT(*) FROM access_grants",
		"SELECT COUNT(*) FROM transit_keys",
		"SELECT COUNT(*) FROM transit_key_versions",
		"SELECT COUNT(*) FROM transit_key_callers",
		// 00064 (private PKI): no issuer, profile, binding or certificate
		// may be discarded by the reversal below.
		"SELECT COUNT(*) FROM pki_issuers",
		"SELECT COUNT(*) FROM pki_profiles",
		"SELECT COUNT(*) FROM pki_profile_bindings",
		"SELECT COUNT(*) FROM pki_certificates",
		// 00103 (instance step-up): enforcement is a recorded security choice.
		"SELECT COUNT(*) FROM auth_instance_state WHERE instance_step_up <> 'compat'",
		// 00095 (OIDC lifecycle): no profile or sealed signing secret may be
		// discarded by the reversal below.
		"SELECT COUNT(*) FROM oidc_providers WHERE lifecycle_profile IS NOT NULL OR lifecycle_secret IS NOT NULL",
		// 00106 (authority establishment stamp): no
		// recorded establishment may be discarded by the reversal below.
		"SELECT COUNT(*) FROM credential_authorities WHERE established_in_incident IS NOT NULL",
		// 00108 (protection generation): no recorded flip may be discarded by
		// the reversal below.
		"SELECT COUNT(*) FROM environments WHERE protection_generation <> 0",
		// 00111: only a server with its own database role writes this.
		"SELECT COUNT(*) FROM audit_prune_floor",
		// 00112 (allowed networks): no list and no recorded caller address or
		// refusal may be discarded by the reversal below.
		"SELECT COUNT(*) FROM service_accounts WHERE allowed_networks <> ''",
		"SELECT COUNT(*) FROM machine_credentials WHERE last_used_ip <> ''",
		"SELECT COUNT(*) FROM network_refusals",
		// 00121: a floor closes the way back to an older protocol.
		"SELECT COUNT(*) FROM encrypted_webhook_protocol_floors",
	} {
		var evidence int
		if db.Engine() == store.EngineSQLite {
			err = db.SQLiteRead().QueryRowContext(t.Context(), query).Scan(&evidence)
		} else {
			err = db.PG().QueryRow(t.Context(), query).Scan(&evidence)
		}
		if err != nil || evidence != 0 {
			t.Fatal("legacy drill fixture cannot discard policy, privacy, configuration, ceremony, adapter finding, contact email, issuer trust, parameter, registration, delivery-target, SSH certificate, PKI, temporary-access, file-target, member-access-rule, webhook protocol floor or manual-pairing evidence", query, err)
		}
	}
	// Reverse 00118 on the empty reauth_windows.
	reverseSAMLReauthWindow(t, db)
	// Reverse 00117: both columns only repeat the service account's project.
	reverseBindingProjectScope(t, db)
	// Reverse 00113: PostgreSQL only.
	if db.Engine() == store.EnginePostgres {
		for _, table := range rowsec.Tables {
			drillExec(t, db, "DROP POLICY hikyo_org ON "+table)
			drillExec(t, db, "ALTER TABLE "+table+" DISABLE ROW LEVEL SECURITY")
		}
	}
	// Reverse 00112 after proving nothing is recorded.
	drillExec(t, db, "DROP TABLE network_refusals")
	drillExec(t, db, "ALTER TABLE service_accounts DROP COLUMN allowed_networks")
	drillExec(t, db, "ALTER TABLE machine_credentials DROP COLUMN last_used_ip")
	// Reverse 00111: the table on both engines, the functions on PostgreSQL.
	drillExec(t, db, "DROP TABLE audit_prune_floor")
	if db.Engine() == store.EnginePostgres {
		drillExec(t, db, "DROP FUNCTION prune_tenant_audit, prune_instance_audit, audit_prune_limits")
		for _, name := range []string{"assign_audit_tenant_commit_seq", "assign_audit_instance_commit_seq"} {
			drillExec(t, db, "ALTER FUNCTION "+name+"() SECURITY INVOKER RESET search_path")
		}
	}
	// Reverse 00121.
	drillExec(t, db, "DROP TABLE encrypted_webhook_protocol_floors")
	// Reverse 00120: indexes only.
	drillExec(t, db, "DROP INDEX incident_items_prefix")
	drillExec(t, db, "DROP INDEX developer_credentials_project")
	drillExec(t, db, "DROP INDEX pki_certificates_unended")
	// Reverse 00115.
	drillExec(t, db, "ALTER TABLE remotes DROP COLUMN connection_kind")
	// Reverse 00114: indexes only.
	drillExec(t, db, "DROP INDEX adapter_outbox_authority")
	drillExec(t, db, "DROP INDEX dynamic_leases_principal")
	// Reverse 00110: indexes only. Those on rotation_runs and pki_certificates go
	// with their tables.
	drillExec(t, db, "DROP INDEX adapter_effects_open")
	drillExec(t, db, "DROP INDEX adapter_effects_job")
	drillExec(t, db, "DROP INDEX adapter_conflicts_open")
	// Reverse 00109: it only counts what the payload tables hold.
	if db.Engine() == store.EnginePostgres {
		drillExec(t, db, "DROP FUNCTION open_project_storage, account_value_storage, account_snapshot_storage, add_project_storage CASCADE")
	} else {
		for _, trigger := range []string{
			"projects_open_storage", "value_entries_storage_insert", "value_entries_storage_delete", "value_entries_storage_update",
			"snapshots_storage_insert", "snapshots_storage_delete", "snapshots_storage_update",
		} {
			drillExec(t, db, "DROP TRIGGER "+trigger)
		}
	}
	drillExec(t, db, "DROP TABLE project_storage")
	drillExec(t, db, "ALTER TABLE snapshots DROP COLUMN payload_bytes")
	// Reverse 00108 (it only adds this column) only after proving no flip is recorded.
	drillExec(t, db, "ALTER TABLE environments DROP COLUMN protection_generation")
	// Reverse 00107: indexes only.
	drillExec(t, db, "DROP INDEX grants_principal_org")
	drillExec(t, db, "DROP INDEX grants_org")
	drillExec(t, db, "DROP INDEX grants_principal_capability")
	// Reverse 00106 (it only adds this column) only after
	// proving no establishment is recorded.
	drillExec(t, db, "ALTER TABLE credential_authorities DROP COLUMN established_in_incident")
	// Reverse 00101: the legacy schema predates the TLS install default.
	drillExec(t, db, "ALTER TABLE instance_identity DROP COLUMN tls_default_profile")
	// Reverse 00103 only after proving enforcement was never recorded.
	drillExec(t, db, "ALTER TABLE sessions DROP COLUMN stepped_up_at")
	drillExec(t, db, "ALTER TABLE auth_instance_state DROP COLUMN instance_step_up")
	// Reverse 00095 only after proving no lifecycle profile is configured. The
	// secret's CHECK names the profile column, so it goes first.
	drillExec(t, db, "ALTER TABLE oidc_providers DROP COLUMN lifecycle_secret")
	drillExec(t, db, "ALTER TABLE oidc_providers DROP COLUMN lifecycle_profile")
	// Reverse 00091 (and with it 00092 to 00094 and 00096, whose columns live on these tables) only
	// after proving no rotation is configured. Effects, runs and key claims
	// reference rotations, so they go first.
	drillExec(t, db, "DROP TABLE rotation_key_claims")
	drillExec(t, db, "DROP TABLE rotation_effects")
	drillExec(t, db, "DROP TABLE rotation_runs")
	drillExec(t, db, "DROP TABLE rotations")
	// Reverse 00090 only after proving no incident is recorded.
	drillExec(t, db, "DROP TABLE incident_items")
	drillExec(t, db, "DROP TABLE incidents")
	// Reverse 00089 only after proving no principal is contained.
	for _, column := range []string{"contained_incident_id", "contained_at", "containment_state"} {
		drillExec(t, db, "ALTER TABLE principals DROP COLUMN "+column)
	}
	// Reverse 00087 only after proving no pending email invitation is discarded.
	drillExec(t, db, "DROP TABLE org_email_invitations")
	// Reverse 00086 only after proving no personal value or notice is
	// discarded. Its developer_credentials column goes with that table below.
	drillExec(t, db, "DROP TABLE key_personal_required_environments")
	drillExec(t, db, "DROP TABLE personal_value_notices")
	drillExec(t, db, "DROP TABLE personal_values")
	// Reverse 00085 only after proving no customised chrome identity is discarded.
	for _, table := range []string{"orgs", "projects"} {
		for _, column := range []string{"identity_hue", "identity_mark", "identity_image", "identity_image_type", "identity_image_version"} {
			drillExec(t, db, "ALTER TABLE "+table+" DROP COLUMN "+column)
		}
	}
	// Reverse 00083: index only.
	drillExec(t, db, "DROP INDEX scim_users_account_only")
	// Reverse 00082: lookup indexes carry no independent data or uniqueness.
	drillExec(t, db, "DROP INDEX adapter_effects_adoption_lookup")
	drillExec(t, db, "DROP INDEX adapter_conflicts_adoption_lookup")
	// Reverse 00081 only after proving no reviewed AWS resource witness is discarded.
	drillExec(t, db, "ALTER TABLE adapter_conflicts DROP COLUMN observed_provider_witness")
	// Reverse 00102 only after the evidence check above.
	drillExec(t, db, "DROP TABLE remote_pairing_codes")
	// Reverse 00079 only after the evidence checks above; children first.
	for _, table := range []string{"remote_pairing_invites", "remote_paired_connections", "remote_pairing_replays"} {
		drillExec(t, db, "DROP TABLE "+table)
	}
	// Reverse 00078 only after proving no override or policy revision is lost.
	drillExec(t, db, "ALTER TABLE projects DROP COLUMN key_limit_override")
	drillExec(t, db, "ALTER TABLE projects DROP COLUMN key_limit_revision")
	// Reverse 00077: indexes carry no independent data or uniqueness.
	drillExec(t, db, "DROP INDEX grants_principal")
	drillExec(t, db, "DROP INDEX pending_changes_owner_key")
	// Reverse 00076 only after proving its retention and identity evidence is pristine.
	for _, column := range []string{"last_prune_attempt_at", "last_prune_attempt_id", "prune_failure_reason", "retained_expired_archives", "last_artifact_sha256"} {
		drillExec(t, db, "ALTER TABLE backup_state DROP COLUMN "+column)
	}
	// Reverse 00075 only after proving no login transaction or session
	// provenance is being discarded, before lower migrations rebuild sessions.
	drillExec(t, db, "DROP TABLE cli_login_handoffs")
	drillExec(t, db, "ALTER TABLE sessions DROP COLUMN cli_handoff_id")
	drillExec(t, db, "DROP TABLE developer_credentials")
	drillExec(t, db, "DROP TABLE developer_credential_policy")
	drillExec(t, db, "DROP TABLE credential_establish_evidence")
	// 00072 only repairs adapter custody data. The empty adapter evidence above
	// excludes every affected row. Reverse 00071's value-blind version witness
	// only after proving no witness is being discarded.
	drillExec(t, db, "ALTER TABLE adapter_conflicts DROP COLUMN observed_provider_version")
	// Reverse 00070 (member access rules): newest migration first,
	// children before parents.
	for _, table := range []string{"rule_items", "rules"} {
		drillExec(t, db, "DROP TABLE "+table)
	}
	// Reverse 00069 (generic file targets), children before parents.
	for _, table := range []string{"file_target_keys", "file_targets"} {
		drillExec(t, db, "DROP TABLE "+table)
	}
	// Reverse 00068 (GitLab adapter). The empty
	// adapters evidence above guarantees no target or ledger row carries a
	// GitLab scope or flag. SQLite's adapters rebuild is undone below with
	// 00054's reversal, which recreates the table from its 00025 declaration.
	legacyLedgerIndex, err := store.MigrationsFS.ReadFile("migrations/" + string(engine) + "/00025_github_actions_adapter.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, ledgerIndex, ok := strings.Cut(string(legacyLedgerIndex), "CREATE UNIQUE INDEX adapter_ledger_active_provider_name")
	if !ok {
		t.Fatal("missing legacy adapter ledger index declaration")
	}
	ledgerIndex, _, ok = strings.Cut(ledgerIndex, ";")
	if !ok {
		t.Fatal("unterminated legacy adapter ledger index declaration")
	}
	if db.Engine() != store.EngineSQLite {
		for _, query := range []string{
			"ALTER TABLE adapter_route_move_claims DROP CONSTRAINT adapter_route_move_claims_provider_destination_name_unique",
			"ALTER TABLE adapter_route_move_claims DROP COLUMN destination_scope",
			"ALTER TABLE adapter_route_move_targets DROP COLUMN destination_scope",
			"ALTER TABLE adapter_route_move_claims ADD CONSTRAINT adapter_route_move_claims_provider_destination_name_unique UNIQUE (provider_origin, destination_kind, destination_owner, destination_name, destination_environment, surface, normalized_name)",
			"ALTER TABLE adapters DROP CONSTRAINT adapters_provider_options_check",
			"ALTER TABLE adapters DROP COLUMN spki_pin",
			"ALTER TABLE adapters DROP COLUMN ca_bundle_pem",
			"ALTER TABLE adapters DROP COLUMN allow_personal_token",
			"ALTER TABLE adapters DROP CONSTRAINT adapters_provider_check",
			"ALTER TABLE adapters ADD CONSTRAINT adapters_provider_check CHECK (provider IN ('forgejo', 'github-actions'))",
		} {
			drillExec(t, db, query)
		}
	}
	for _, query := range []string{
		"ALTER TABLE adapter_targets DROP COLUMN destination_scope",
		"ALTER TABLE adapter_targets DROP COLUMN variable_protected",
		"ALTER TABLE adapter_targets DROP COLUMN variable_hidden",
		"ALTER TABLE adapter_targets DROP COLUMN variable_expand",
		"DROP INDEX adapter_ledger_active_provider_name",
		"ALTER TABLE adapter_ledger DROP COLUMN destination_scope",
		"CREATE UNIQUE INDEX adapter_ledger_active_provider_name" + ledgerIndex,
	} {
		drillExec(t, db, query)
	}
	// Reverse 00067; it also reverses prior destination-kind widenings on empty tables.
	reverseAWSAdapter(t, db)
	// Reverse 00066 (temporary access), children before parents.
	for _, table := range []string{"access_grants", "access_votes", "access_requests", "access_policy_bypassers", "access_policy_approvers", "access_policies"} {
		drillExec(t, db, "DROP TABLE "+table)
	}
	// Reverse 00065 (transit) before the lower stack.
	for _, table := range []string{"transit_key_callers", "transit_key_versions", "transit_keys"} {
		drillExec(t, db, "DROP TABLE "+table)
	}
	// Reverse 00064 (private PKI), 00063 (Vault KV) and 00062 (Cloudflare),
	// then 00061 (SSH user certificates).
	// children before parents: newest migration first.
	for _, table := range []string{"pki_certificates", "pki_profile_bindings", "pki_profiles", "pki_issuers", "ssh_certificates", "ssh_profile_requesters", "ssh_profiles", "ssh_ca_keys", "ssh_cas"} {
		drillExec(t, db, "DROP TABLE "+table)
	}
	// Reverse 00059 (delivery-target condition reporting) next, before
	// 00057's reversal rebuilds tables its rows reference.
	for _, query := range []string{
		"DROP INDEX audit_tenant_events_env_actor_type_seq",
		"DROP TABLE delivery_target_quota_notices",
		"DROP TABLE delivery_target_reports",
	} {
		drillExec(t, db, query)
	}
	if db.Engine() == store.EngineSQLite {
		// Recreate the empty table from its immutable legacy declaration so
		// compatibility inspection still compares the actual legacy schema.
		migration, err := store.MigrationsFS.ReadFile("migrations/sqlite/00032_cli_reauth_disclosure.sql")
		if err != nil {
			t.Fatal(err)
		}
		_, declaration, ok := strings.Cut(string(migration), "CREATE TABLE cli_reauth_handoffs_new")
		if !ok {
			t.Fatal("missing legacy handoff declaration")
		}
		declaration, _, ok = strings.Cut(declaration, ";")
		if !ok {
			t.Fatal("unterminated legacy handoff declaration")
		}
		drillExec(t, db, "DROP TABLE cli_reauth_handoffs")
		drillExec(t, db, "CREATE TABLE cli_reauth_handoffs_new"+declaration)
		drillExec(t, db, "ALTER TABLE cli_reauth_handoffs_new RENAME TO cli_reauth_handoffs")
		// 00054 (and the 00060/00062/00063 provider widenings, which rebuilt it)
		// replaced the unconditional UNIQUE (org_id, project_id, origin)
		// with a partial index. SQLite cannot drop an inline UNIQUE, so restore
		// the legacy declaration from 00025 (created by name, so its stored text
		// matches the legacy genesis byte-for-byte) and let the partial index
		// vanish with the old table. The empty-adapters evidence check above
		// guarantees no child rows, so the implicit DELETE never violates a key.
		adapterMigration, err := store.MigrationsFS.ReadFile("migrations/sqlite/00025_github_actions_adapter.sql")
		if err != nil {
			t.Fatal(err)
		}
		_, adapterDecl, ok := strings.Cut(string(adapterMigration), "CREATE TABLE adapters")
		if !ok {
			t.Fatal("missing legacy adapters declaration")
		}
		adapterDecl, _, ok = strings.Cut(adapterDecl, ";")
		if !ok {
			t.Fatal("unterminated legacy adapters declaration")
		}
		drillExec(t, db, "DROP TABLE adapters")
		drillExec(t, db, "CREATE TABLE adapters"+adapterDecl)
		// Reverse 00056's webauthn_ceremonies rebuild: SQLite cannot drop the
		// widened purpose CHECK, so restore the table from its immutable 00008
		// declaration (created by name, so the stored text matches the legacy
		// genesis byte-for-byte). The ceremonies table is pristine in this
		// fixture, so the implicit DELETE discards nothing.
		ceremonyMigration, err := store.MigrationsFS.ReadFile("migrations/sqlite/00008_webauthn.sql")
		if err != nil {
			t.Fatal(err)
		}
		_, ceremonyDecl, ok := strings.Cut(string(ceremonyMigration), "CREATE TABLE webauthn_ceremonies")
		if !ok {
			t.Fatal("missing legacy webauthn_ceremonies declaration")
		}
		// Cut on the table's own closing "\n);" rather than the first ";": a
		// comment inside the body ("(B21); reauth binds …") carries a semicolon
		// that would truncate the declaration.
		ceremonyDecl, _, ok = strings.Cut(ceremonyDecl, "\n);")
		if !ok {
			t.Fatal("unterminated legacy webauthn_ceremonies declaration")
		}
		drillExec(t, db, "DROP TABLE webauthn_ceremonies")
		drillExec(t, db, "CREATE TABLE webauthn_ceremonies"+ceremonyDecl+"\n)")
		reverseSocialSigninSQLite(t, db)
	} else {
		drillExec(t, db, "ALTER TABLE cli_reauth_handoffs DROP CONSTRAINT cli_reauth_handoffs_operation_check")
		drillExec(t, db, "ALTER TABLE cli_reauth_handoffs ADD CONSTRAINT cli_reauth_handoffs_operation_check CHECK (operation IN ('adapter.configure','adapter.credential-set','adapter.adopt','adapter.sync','value.reveal','value.copy-source'))")
		drillExec(t, db, "ALTER TABLE cli_reauth_handoffs DROP CONSTRAINT cli_reauth_handoffs_purpose_check")
		drillExec(t, db, "ALTER TABLE cli_reauth_handoffs ADD CONSTRAINT cli_reauth_handoffs_purpose_check CHECK (purpose IN ('adapter','reveal','copy'))")
		// Reverse 00097's and 00098's key_set widening to the legacy 00032 declaration.
		drillExec(t, db, "ALTER TABLE cli_reauth_handoffs DROP CONSTRAINT cli_reauth_handoffs_key_set_check")
		drillExec(t, db, "ALTER TABLE cli_reauth_handoffs ADD CONSTRAINT cli_reauth_handoffs_key_set_check CHECK ((purpose = 'adapter' AND key_set = '') OR (purpose <> 'adapter' AND key_set <> ''))")
		// Reverse 00054: drop the partial index and restore the unconditional
		// UNIQUE constraint under its original name so the backing index matches
		// the legacy genesis declaration.
		// Reverse 00060, 00062 and 00063: narrow the provider set back to the legacy pair.
		drillExec(t, db, "ALTER TABLE adapters DROP CONSTRAINT adapters_provider_check")
		drillExec(t, db, "ALTER TABLE adapters ADD CONSTRAINT adapters_provider_check CHECK (provider IN ('forgejo', 'github-actions'))")
		drillExec(t, db, "DROP INDEX adapters_active_origin")
		drillExec(t, db, "ALTER TABLE adapters ADD CONSTRAINT adapters_org_id_project_id_origin_key UNIQUE (org_id, project_id, origin)")
		// Reverse 00056's webauthn_ceremonies purpose CHECK widening.
		drillExec(t, db, "ALTER TABLE webauthn_ceremonies DROP CONSTRAINT webauthn_ceremonies_purpose_check")
		drillExec(t, db, "ALTER TABLE webauthn_ceremonies ADD CONSTRAINT webauthn_ceremonies_purpose_check CHECK (purpose IN ('enrol', 'login', 'reauth', 'step-up', 'account-security'))")
		reverseSocialSigninPostgres(t, db)
	}
	for _, query := range []string{
		"DROP INDEX audit_tenant_events_env_seq",
		"DROP INDEX audit_tenant_events_project_seq",
		"ALTER TABLE snapshots DROP COLUMN parameter_contract",
		"ALTER TABLE environments DROP COLUMN parameters_json",
		"ALTER TABLE federation_issuers DROP COLUMN ca_bundle_pem",
		"DROP TABLE self_config_rollouts",
		"DROP TABLE self_config_rollout_sequences",
		"DROP TABLE self_config_seed_inputs",
		"DROP TABLE self_config_retention",
		"DROP TABLE self_config_nodes",
		"DROP TABLE self_config_jobs",
		"DROP TABLE self_config_binding",
		"DROP TABLE self_config_seed_attestations",
		"ALTER TABLE accounts DROP COLUMN email",
		"ALTER TABLE adapter_effects DROP COLUMN finding",
		"ALTER TABLE principals DROP COLUMN privacy_state",
		"DROP INDEX audit_tenant_retention_time",
		"DROP INDEX audit_tenant_retention_unit",
		"DROP INDEX audit_instance_retention_time",
		"DROP INDEX audit_instance_retention_unit",
		"DROP TABLE audit_retention_policy",
		"DROP TABLE ops_diagnostics",
		"DROP TABLE auth_refusal_window",
		// Reverse 00056 (second factor at sign-in): the login challenge table and
		// the enrolment gate column.
		"DROP TABLE login_challenges",
		"ALTER TABLE sessions DROP COLUMN enrolment_required",
	} {
		drillExec(t, db, query)
	}
	if engine == releaseidentity.Postgres {
		// Reverse 00088: restore the two commit-order functions exactly as 00011
		// defines them, read from the embedded migration, never retyped.
		raw, err := store.MigrationsFS.ReadFile("migrations/postgres/00011_audit_export_order.sql")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"assign_audit_tenant_commit_seq", "assign_audit_instance_commit_seq"} {
			_, rest, ok := strings.Cut(string(raw), "CREATE OR REPLACE FUNCTION "+name+"()")
			if !ok {
				t.Fatalf("missing legacy %s declaration", name)
			}
			body, _, ok := strings.Cut(rest, "$$;")
			if !ok {
				t.Fatalf("unterminated legacy %s declaration", name)
			}
			drillExec(t, db, "CREATE OR REPLACE FUNCTION "+name+"()"+body+"$$;")
		}
		drillExec(t, db, "DELETE FROM goose_db_version WHERE version_id = 88")
	}
	// Reverse 00100.
	drillExec(t, db, "ALTER TABLE instance_identity DROP COLUMN install_profile_at")
	drillExec(t, db, "ALTER TABLE instance_identity DROP COLUMN fresh_install")
	drillExec(t, db, "DELETE FROM goose_db_version WHERE version_id IN (45,46,47,48,49,50,51,52,53,54,55,56,57,58,59,60,61,62,63,64,65,66,67,68,69,70,71,72,73,74,75,76,77,78,79,80,81,82,83,84,85,86,87,89,90,91,92,93,94,95,96,97,98,99,100,101,102,103,104,105,106,107,108,109,110,111,112,113,114,115,116,117,118,119,120,121)")
}

// reverseBindingProjectScope undoes 00117. SQLite cannot drop a column its
// foreign key names, so the table is rebuilt from the immutable 00017
// declaration, under the same names, and keeps its rows. 00112's column is put
// back for that migration's own reversal, which has proven it empty.
func reverseBindingProjectScope(t *testing.T, db *store.DB) {
	t.Helper()
	const index = "CREATE UNIQUE INDEX machine_credentials_binding\n    ON machine_credentials (issuer_id, subject)\n    WHERE revoked_at IS NULL"
	if db.Engine() != store.EngineSQLite {
		for _, query := range []string{
			"ALTER TABLE machine_credentials DROP CONSTRAINT machine_credentials_account_scope",
			"DROP INDEX machine_credentials_binding",
			"ALTER TABLE machine_credentials DROP COLUMN org_id",
			"ALTER TABLE machine_credentials DROP COLUMN project_id",
			"DROP INDEX service_accounts_scope",
			index,
		} {
			drillExec(t, db, query)
		}
		return
	}
	raw, err := store.MigrationsFS.ReadFile("migrations/sqlite/00017_oidc_federation.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, body, found := strings.Cut(string(raw), "CREATE TABLE machine_credentials_new (")
	body, _, closed := strings.Cut(body, "\n);")
	if !found || !closed {
		t.Fatal("missing legacy machine_credentials declaration")
	}
	const columns = "id, service_account_id, kind, verifier, prefix_hint, lifetime, expires_at, credential_epoch, created_at, created_by, revoked_at, last_used_at, issuer_id, subject, audience, required_claims, reactivated_at"
	for _, query := range []string{
		"CREATE TABLE machine_credentials_new (" + body + "\n)",
		"INSERT INTO machine_credentials_new (" + columns + ") SELECT " + columns + " FROM machine_credentials",
		"DROP TABLE machine_credentials",
		"ALTER TABLE machine_credentials_new RENAME TO machine_credentials",
		"CREATE INDEX machine_credentials_account ON machine_credentials (service_account_id)",
		index,
		"DROP INDEX service_accounts_scope",
		"ALTER TABLE machine_credentials ADD COLUMN last_used_ip TEXT NOT NULL DEFAULT ''",
	} {
		drillExec(t, db, query)
	}
}

// reverseSAMLReauthWindow undoes 00118. On SQLite the table is recreated from
// its immutable legacy declaration and ALTER statements, so the stored schema
// text matches the legacy genesis byte for byte.
func reverseSAMLReauthWindow(t *testing.T, db *store.DB) {
	t.Helper()
	if db.Engine() != store.EngineSQLite {
		drillExec(t, db, "ALTER TABLE reauth_windows DROP CONSTRAINT reauth_windows_factor_class_check")
		drillExec(t, db, "ALTER TABLE reauth_windows ADD CONSTRAINT reauth_windows_factor_class_check CHECK (factor_class IN ('webauthn', 'totp', 'oidc'))")
		return
	}
	drillExec(t, db, "DROP TABLE reauth_windows")
	for _, name := range []string{"00006_factors.sql", "00021_workspace_assurance.sql", "00024_adapter_outbox.sql"} {
		raw, err := store.MigrationsFS.ReadFile("migrations/sqlite/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if name == "00006_factors.sql" {
			_, rest, ok := strings.Cut(string(raw), "CREATE TABLE reauth_windows (")
			body, _, end := strings.Cut(rest, "\n);")
			if !ok || !end {
				t.Fatal("missing legacy reauth_windows declaration")
			}
			drillExec(t, db, "CREATE TABLE reauth_windows ("+body+"\n)")
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "ALTER TABLE reauth_windows ") {
				drillExec(t, db, strings.TrimSuffix(line, ";"))
			}
		}
	}
}

// reverseAWSAdapter undoes 00067 on a pristine fixture. On PostgreSQL only
// the widened CHECK sets narrow back. On SQLite the four rebuilt adapter
// tables are recreated from their immutable legacy declarations, by the same
// names, and the legacy ALTER statements that shaped them are replayed
// verbatim, so the stored schema text matches the legacy genesis byte for
// byte; the adapters table itself returns to legacy text in the 00054
// reversal that follows.
func reverseAWSAdapter(t *testing.T, db *store.DB) {
	t.Helper()
	if db.Engine() != store.EngineSQLite {
		for _, query := range []string{
			"ALTER TABLE adapters DROP CONSTRAINT adapters_provider_check",
			"ALTER TABLE adapters ADD CONSTRAINT adapters_provider_check CHECK (provider IN ('forgejo', 'github-actions'))",
			"ALTER TABLE adapter_targets DROP CONSTRAINT adapter_targets_destination_kind_check",
			"ALTER TABLE adapter_targets ADD CONSTRAINT adapter_targets_destination_kind_check CHECK (destination_kind IN ('repository', 'organization', 'environment'))",
			"ALTER TABLE adapter_route_move_targets DROP CONSTRAINT adapter_route_move_targets_destination_kind_check",
			"ALTER TABLE adapter_route_move_targets ADD CONSTRAINT adapter_route_move_targets_destination_kind_check CHECK (destination_kind IN ('repository', 'organization', 'environment'))",
			"ALTER TABLE adapter_route_move_claims DROP CONSTRAINT adapter_route_move_claims_destination_kind_check",
			"ALTER TABLE adapter_route_move_claims ADD CONSTRAINT adapter_route_move_claims_destination_kind_check CHECK (destination_kind IN ('repository', 'organization', 'environment'))",
			"ALTER TABLE adapter_ledger DROP CONSTRAINT adapter_ledger_destination_kind_check",
			"ALTER TABLE adapter_ledger ADD CONSTRAINT adapter_ledger_destination_kind_check CHECK (destination_kind IN ('repository', 'organization', 'environment'))",
		} {
			drillExec(t, db, query)
		}
		return
	}
	read := func(name string) string {
		t.Helper()
		raw, err := store.MigrationsFS.ReadFile("migrations/sqlite/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	declaration := func(migration, table string) string {
		t.Helper()
		_, body, ok := strings.Cut(migration, "CREATE TABLE "+table+" (")
		if !ok {
			t.Fatalf("missing legacy %s declaration", table)
		}
		body, _, ok = strings.Cut(body, ");")
		if !ok {
			t.Fatalf("unterminated legacy %s declaration", table)
		}
		return "CREATE TABLE " + table + " (" + body + ")"
	}
	statements := func(migration, prefix string) []string {
		// Comment lines are dropped first: their prose may carry a semicolon.
		var code []string
		for _, line := range strings.Split(migration, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "--") {
				code = append(code, line)
			}
		}
		var out []string
		for _, statement := range strings.Split(strings.Join(code, "\n"), ";") {
			if statement = strings.TrimSpace(statement); strings.HasPrefix(statement, prefix) {
				out = append(out, statement)
			}
		}
		return out
	}
	outbox, githubActions, multiTarget := read("00024_adapter_outbox.sql"), read("00025_github_actions_adapter.sql"), read("00040_multi_target_sync.sql")
	for _, table := range []string{"adapter_route_move_claims", "adapter_route_move_targets", "adapter_ledger", "adapter_targets"} {
		drillExec(t, db, "DROP TABLE "+table)
	}
	drillExec(t, db, declaration(githubActions, "adapter_targets"))
	targetAlters := statements(multiTarget, "ALTER TABLE adapter_targets ADD COLUMN")
	if len(targetAlters) != 5 {
		t.Fatalf("legacy adapter_targets alters = %d, want the five 00040 columns", len(targetAlters))
	}
	for _, statement := range targetAlters {
		drillExec(t, db, statement)
	}
	drillExec(t, db, declaration(outbox, "adapter_ledger"))
	ledgerAlters := statements(githubActions, "ALTER TABLE adapter_ledger ADD COLUMN")
	if len(ledgerAlters) != 3 {
		t.Fatalf("legacy adapter_ledger alters = %d, want the three 00025 columns", len(ledgerAlters))
	}
	for _, statement := range ledgerAlters {
		drillExec(t, db, statement)
	}
	index := statements(githubActions, "CREATE UNIQUE INDEX adapter_ledger_active_provider_name")
	if len(index) != 1 {
		t.Fatal("missing legacy adapter_ledger provider-name index")
	}
	drillExec(t, db, index[0])
	drillExec(t, db, declaration(githubActions, "adapter_route_move_targets"))
	drillExec(t, db, declaration(githubActions, "adapter_route_move_claims"))
}

// reverseSocialSigninSQLite undoes 00057 on a pristine fixture (the evidence
// checks above hold every table it touches empty or unchanged). The rebuilt
// tables are recreated from their immutable legacy declarations, created by
// the same name the legacy migration used so the stored schema text matches
// byte-for-byte, with rows carried across. sessions is left at its 00056 shape
// (enrolment_required re-added by 00056's own statement) for the shared
// reversal below.
func reverseSocialSigninSQLite(t *testing.T, db *store.DB) {
	t.Helper()
	for _, table := range []string{
		"registration_policy_entry_values", "registration_policy_entries", "registration_policy_domains",
		"registration_signups", "registration_policies", "oauth2_transactions",
	} {
		drillExec(t, db, "DROP TABLE "+table)
	}
	restore := func(table, file, declared string, columns string, after ...string) {
		t.Helper()
		migration, err := store.MigrationsFS.ReadFile("migrations/sqlite/" + file)
		if err != nil {
			t.Fatal(err)
		}
		_, decl, ok := strings.Cut(string(migration), "CREATE TABLE "+declared+" (")
		if !ok {
			t.Fatalf("missing legacy %s declaration in %s", declared, file)
		}
		if decl, _, ok = strings.Cut(decl, "\n);"); !ok {
			t.Fatalf("unterminated legacy %s declaration in %s", declared, file)
		}
		source := table
		if declared == table {
			// Created under its own name: move the current table aside first.
			// None of these tables is a foreign-key parent, so the rename
			// rewrites no child reference.
			source = table + "_post_legacy"
			drillExec(t, db, "ALTER TABLE "+table+" RENAME TO "+source)
		}
		drillExec(t, db, "CREATE TABLE "+declared+" ("+decl+"\n)")
		drillExec(t, db, "INSERT INTO "+declared+" ("+columns+") SELECT "+columns+" FROM "+source)
		drillExec(t, db, "DROP TABLE "+source)
		if declared != table {
			drillExec(t, db, "ALTER TABLE "+declared+" RENAME TO "+table)
		}
		for _, statement := range after {
			drillExec(t, db, statement)
		}
	}
	legacyStatement := func(file, prefix string) string {
		t.Helper()
		migration, err := store.MigrationsFS.ReadFile("migrations/sqlite/" + file)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(migration), "\n") {
			if strings.HasPrefix(line, prefix) {
				return strings.TrimSuffix(line, ";")
			}
		}
		t.Fatalf("missing %q in %s", prefix, file)
		return ""
	}
	restore("oidc_transactions", "00007_oidc.sql", "oidc_transactions",
		"id, state_verifier, nonce, pkce_verifier, provider_id, issuer, redirect_uri, purpose, binding_kind, initiating_session_id, browser_binding_verifier, account_id, environment_id, ceremony_id, credential_epoch, created_at, expires_at, consumed_at",
		legacyStatement("00033_oidc_browser_callback.sql", "ALTER TABLE oidc_transactions ADD COLUMN browser"))
	restore("external_identities", "00010_saml.sql", "external_identities",
		"id, account_id, kind, issuer, subject, provider_id, credential_epoch, created_at")
	restore("grant_origins", "00012_permission.sql", "grant_origins",
		"id, grant_id, kind, subject, created_at",
		"CREATE INDEX grant_origins_grant ON grant_origins (grant_id)")
	restore("credential_authorities", "00037_invitation_issuer.sql", "credential_authorities_new",
		"id, verifier, account_id, purpose, issued_by, established_credential_kind, credential_epoch, expires_at, consumed_at, created_at")
	restore("sessions", "00020_multi_instance.sql", "sessions_rebuilt",
		"id, principal_id, verifier, artifact, session_generation, credential_epoch, auth_method, factors, authenticated_at, ceremony_id, created_at, last_seen_at, idle_expires_at, absolute_expires_at, source_ip, user_agent, csrf_verifier, provider_id, saml_provider_id, requesting_origin, handoff_id",
		"CREATE INDEX sessions_principal_idx ON sessions (principal_id)",
		"CREATE INDEX sessions_origin_idx ON sessions (requesting_origin)",
		legacyStatement("00056_second_factor.sql", "ALTER TABLE sessions ADD COLUMN enrolment_required"))
	drillExec(t, db, "DROP TABLE oauth2_providers")
	// The shared reversal drops accounts.email (00049); its 00057 unique index
	// and email_verified_at, whose CHECK names email, go first.
	drillExec(t, db, "DROP INDEX accounts_email")
	drillExec(t, db, "ALTER TABLE accounts DROP COLUMN email_verified_at")
	drillExec(t, db, "ALTER TABLE orgs DROP COLUMN registration_policy_id")
	drillExec(t, db, "ALTER TABLE orgs DROP COLUMN origin")
}

// reverseSocialSigninPostgres undoes 00057's in-place ALTERs, restoring every
// constraint under the name the legacy schema gave it.
func reverseSocialSigninPostgres(t *testing.T, db *store.DB) {
	t.Helper()
	for _, statement := range []string{
		"DROP TABLE registration_policy_entry_values",
		"DROP TABLE registration_policy_entries",
		"DROP TABLE registration_policy_domains",
		"DROP TABLE registration_signups",
		"DROP TABLE registration_policies",
		"DROP TABLE oauth2_transactions",
		"ALTER TABLE oidc_transactions DROP CONSTRAINT oidc_transactions_purpose_shape",
		"ALTER TABLE oidc_transactions DROP CONSTRAINT oidc_transactions_purpose_check",
		"ALTER TABLE oidc_transactions DROP COLUMN intent",
		"ALTER TABLE oidc_transactions DROP COLUMN signup_scope_org_id",
		"ALTER TABLE oidc_transactions DROP COLUMN authority_id",
		"ALTER TABLE oidc_transactions ADD CONSTRAINT oidc_transactions_purpose_check CHECK (purpose IN ('login', 'link', 'reauth'))",
		"ALTER TABLE oidc_transactions ADD CONSTRAINT oidc_transactions_check1 CHECK (purpose <> 'link' OR (account_id IS NOT NULL AND ceremony_id IS NOT NULL))",
		"ALTER TABLE oidc_transactions ADD CONSTRAINT oidc_transactions_check2 CHECK (purpose <> 'reauth' OR (account_id IS NOT NULL AND environment_id IS NOT NULL))",
		"ALTER TABLE external_identities DROP CONSTRAINT external_identities_kind_check",
		"ALTER TABLE external_identities ADD CONSTRAINT external_identities_kind_check CHECK (kind IN ('oidc', 'saml'))",
		"ALTER TABLE sessions DROP CONSTRAINT sessions_one_federated_provider",
		"ALTER TABLE sessions DROP COLUMN oauth2_provider_id",
		"ALTER TABLE sessions ADD CONSTRAINT sessions_one_federated_provider CHECK (provider_id IS NULL OR saml_provider_id IS NULL)",
		"DROP TABLE oauth2_providers",
		"ALTER TABLE credential_authorities DROP CONSTRAINT credential_authorities_established_credential_kind_check",
		"ALTER TABLE credential_authorities ADD CONSTRAINT credential_authorities_new_established_credential_kind_check1 CHECK (established_credential_kind IN ('password'))",
		"ALTER TABLE grant_origins DROP CONSTRAINT grant_origins_kind_check",
		"ALTER TABLE grant_origins ADD CONSTRAINT grant_origins_kind_check CHECK (kind IN ('manual', 'break-glass', 'scim', 'structural', 'lockout-retention'))",
		"ALTER TABLE orgs DROP COLUMN registration_policy_id",
		"ALTER TABLE orgs DROP COLUMN origin",
		// accounts.email itself is dropped by the shared 00049 reversal.
		"DROP INDEX accounts_email",
		"ALTER TABLE accounts DROP CONSTRAINT accounts_email_verified_check",
		"ALTER TABLE accounts DROP COLUMN email_verified_at",
	} {
		drillExec(t, db, statement)
	}
}

func TestUpgradeDrillActualBothEngineRecoveryAndConfigOnlyEscrow(t *testing.T) {
	t.Parallel()
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		for _, secret := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/secret=%t", engine, secret), func(t *testing.T) {
				f := newUpgradeDrillFixture(t, engine, secret, true)
				result, err := DrillUpgrade(t.Context(), f.request)
				if err != nil {
					t.Fatal(err)
				}
				if !result.HierarchyReadable || !bytes.Equal(f.request.RootKey, make([]byte, crypto.KeySize)) {
					t.Fatal("root escrow not proved and consumed")
				}
				want := "authoritatively-no-secret"
				if secret {
					want = "existing-secret-readable"
				}
				if result.SecretProof != want {
					t.Fatal("incorrect secret proof disposition")
				}
				if secret && result.CredentialProof != "reconciled-minted-revoked" {
					t.Fatal("actual recovery credential lifecycle missing")
				}
				a, err := backupreceipt.ParseAttestation(result.Attestation)
				if err != nil {
					t.Fatal(err)
				}
				if a.RecoveryIncarnation != f.proposal.RecoveryIncarnation || a.RestoreEpoch != f.source.RestoreEpoch || a.Authority != backupreceipt.LegacyProposalAuthority {
					t.Fatal("scratch recovery replaced original proposed authority")
				}
				material := backupreceipt.EvidenceMaterial{Receipt: f.request.Receipt, Attestation: result.Attestation, Signature: trustfixture.Sign(t, f.signer.PrimarySigner, result.Attestation)}
				evidence, err := backupreceipt.VerifyLegacyEvidence(t.Context(), f.request.Operator, f.request.Plan, f.request.Ciphertext, material, backupreceipt.LegacyInspection{InstanceID: f.source.InstanceID, Engine: releaseidentity.Engine(engine), SchemaSHA256: f.source.SchemaDigest, MigrationSHA256: f.source.MigrationDigest, RestoreEpoch: f.source.RestoreEpoch}, f.proposal, time.Now())
				if err != nil || !evidence.Valid() {
					t.Fatal("actual drill attestation failed public gate", err)
				}
			})
		}
	}
}

func TestUpgradeDrillRefusesMissingOrWrongPrivateCustody(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"missing hierarchy", "wrong root", "wrong age", "changed receipt", "changed original path"} {
		t.Run(name, func(t *testing.T) {
			f := newUpgradeDrillFixture(t, store.EngineSQLite, false, name != "missing hierarchy")
			switch name {
			case "wrong root":
				f.request.RootKey = bytes.Repeat([]byte{9}, crypto.KeySize)
			case "wrong age":
				identity, _, err := backup.GenerateIdentity()
				if err != nil {
					t.Fatal(err)
				}
				f.request.Unlock = backup.Unlock{Identity: identity}
			case "changed receipt":
				r, err := backupreceipt.ParseReceipt(f.request.Receipt)
				if err != nil {
					t.Fatal(err)
				}
				r.ManifestSHA256 = releaseidentity.Hash([]byte("other manifest"))
				f.request.Receipt = trustfixture.JSON(t, r)
			case "changed original path":
				if err := os.WriteFile(f.archive, []byte("replaced mutable original"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			result, err := DrillUpgrade(t.Context(), f.request)
			if name == "changed original path" {
				if err != nil || !result.HierarchyReadable {
					t.Fatal("owned pinned ciphertext followed replaced original path", err)
				}
				return
			}
			if err == nil || len(result.Attestation) != 0 || result.HierarchyReadable {
				t.Fatal("unproved custody produced an attestation")
			}
		})
	}
}

func TestUpgradeDrillAppliedLedgerKeepsSourceAuthorityAndRotatesScratch(t *testing.T) {
	t.Parallel()
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			f := newUpgradeDrillFixture(t, engine, true, true)
			initial, err := DrillUpgrade(t.Context(), f.request)
			if err != nil {
				t.Fatal(err)
			}
			material := backupreceipt.EvidenceMaterial{Receipt: f.request.Receipt, Attestation: initial.Attestation, Signature: trustfixture.Sign(t, f.signer.PrimarySigner, initial.Attestation)}
			evidence, err := backupreceipt.VerifyLegacyEvidence(t.Context(), f.request.Operator, f.request.Plan, f.request.Ciphertext, material, backupreceipt.LegacyInspection{InstanceID: f.source.InstanceID, Engine: releaseidentity.Engine(engine), SchemaSHA256: f.source.SchemaDigest, MigrationSHA256: f.source.MigrationDigest, RestoreEpoch: f.source.RestoreEpoch}, f.proposal, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			statement := evidence.Statement()
			var incarnation, nonce upgrade.Incarnation
			if err := incarnation.UnmarshalText([]byte(statement.RecoveryIncarnation)); err != nil {
				t.Fatal(err)
			}
			if err := nonce.UnmarshalText([]byte(statement.Nonce)); err != nil {
				t.Fatal(err)
			}
			manifest, err := f.request.Plan.SourceManifest(releaseidentity.Engine(engine))
			if err != nil {
				t.Fatal(err)
			}
			acceptance := upgrade.Acceptance{Floor: f.bundle.Bundle.Snapshot().Floor(), ReleaseRootDigest: releaseidentity.Hash(f.bundle.Pinned.Root), Attestation: &upgrade.AttestationUse{Authority: string(statement.Authority), Nonce: nonce, EvidenceDigest: evidence.Digest(), OperatorKeyID: statement.OperatorKeyID, InstanceID: statement.InstanceID, RestoreEpoch: statement.RestoreEpoch, RecoveryIncarnation: incarnation, RouteGeneration: statement.RouteGeneration, RouteDigest: statement.RouteSHA256, IssuedAt: statement.IssuedAt, ExpiresAt: statement.ExpiresAt}}
			operation := upgrade.Operation{Kind: upgrade.UpgradeOperation, Source: f.source.Source, RouteSource: f.source.Source, Target: f.request.Plan.Target(), SourceMigrationDigest: f.source.MigrationDigest, TargetMigrationDigest: f.source.MigrationDigest, SourceSchemaDigest: f.source.SchemaDigest, TargetSchemaDigest: f.source.SchemaDigest, RouteDigest: f.request.Plan.Digest(), RouteLength: 1, Generation: 1, RecoveryIncarnation: incarnation, BackupID: string(evidence.Receipt().Snapshot.BackupID), Phase: upgrade.Prepared, Acceptance: acceptance}
			var healthy upgrade.State
			err = upgrade.WithLock(t.Context(), upgrade.Config{Engine: releaseidentity.Engine(engine), Path: f.cfg.Path, DSN: f.cfg.DSN}, func(session *upgrade.Session) error {
				state, err := session.Bootstrap(t.Context(), manifest, operation, upgrade.Production)
				if err != nil {
					return err
				}
				// This signed fixture release changes no domain SQL. The actual source
				// catalog and complete migration bytes are identical at the next release.
				for _, phase := range []upgrade.Phase{upgrade.SchemaWriteStarted, upgrade.SchemaApplied, upgrade.Healthy} {
					state, err = session.Advance(t.Context(), state, phase)
					if err != nil {
						return err
					}
				}
				healthy = state
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			inspected, err := upgrade.InspectInstalled(t.Context(), upgrade.Config{Engine: releaseidentity.Engine(engine), Path: f.cfg.Path, DSN: f.cfg.DSN}, manifest)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := f.bundle.Bundle.Plan(upgradecompat.InstalledSource{Identity: inspected.Source, Migrations: manifest, SchemaSHA256: inspected.SchemaDigest}, f.bundle.Identities[1])
			if err != nil {
				t.Fatal(err)
			}
			identity, recipient, err := backup.GenerateIdentity()
			if err != nil {
				t.Fatal(err)
			}
			exported := exportDrillPreparation(t, f.cfg, backup.Options{Recipients: []string{recipient}}, plan, nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(exported.ReceiptPath)
			if err != nil {
				t.Fatal(err)
			}
			pinned, err := backupreceipt.PinCiphertext(t.Context(), exported.Path, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer pinned.Close()
			request := f.request
			request.Scratch = upgradeDrillDatabase(t, engine)
			request.Ciphertext = pinned
			request.Receipt = raw
			request.Plan = plan
			request.Unlock = backup.Unlock{Identity: identity}
			request.RootKey = slices.Clone(f.root)
			request.Now = time.Now().UTC()
			result, err := DrillUpgrade(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			if result.SecretProof != "existing-secret-readable" || result.CredentialProof != "reconciled-minted-revoked" {
				t.Fatal("applied-ledger real recovery lifecycle incomplete")
			}
			material = backupreceipt.EvidenceMaterial{Receipt: raw, Attestation: result.Attestation, Signature: trustfixture.Sign(t, f.signer.PrimarySigner, result.Attestation)}
			originalIncarnation, err := healthy.RecoveryIncarnation.MarshalText()
			if err != nil {
				t.Fatal(err)
			}
			live := backupreceipt.LiveSource{InstanceID: healthy.InstanceID, Engine: releaseidentity.Engine(engine), Source: healthy.Applied, SourceSchemaSHA256: healthy.SchemaDigest, MigrationSHA256: healthy.MigrationDigest, RestoreEpoch: healthy.RestoreEpoch, RecoveryIncarnation: backupreceipt.Nonce(originalIncarnation), Generation: healthy.Generation}
			verified, err := backupreceipt.VerifyEvidence(t.Context(), request.Operator, plan, pinned, material, live, time.Now())
			if err != nil || !verified.Valid() {
				t.Fatal("ledger drill failed original-source public verifier", err)
			}
			restored, err := upgrade.InspectInstalled(t.Context(), upgrade.Config{Engine: releaseidentity.Engine(engine), Path: request.Scratch.Path, DSN: request.Scratch.DSN}, manifest)
			if err != nil {
				t.Fatal(err)
			}
			if restored.Ledger == nil || restored.Ledger.RecoveryIncarnation == healthy.RecoveryIncarnation || restored.RestoreEpoch <= healthy.RestoreEpoch || restored.Ledger.Pending == nil || !restored.Ledger.Pending.Invalidated {
				t.Fatal("scratch retained reusable original authority")
			}
			live.RestoreEpoch = restored.RestoreEpoch
			if _, err := backupreceipt.VerifyEvidence(t.Context(), request.Operator, plan, pinned, material, live, time.Now()); err == nil {
				t.Fatal("original attestation accepted against restored authority")
			}
		})
	}
}

func exportDrillPreparation(t *testing.T, cfg store.Config, options backup.Options, plan upgradecompat.Plan, proposal *backupreceipt.LegacyProposal) service.ExportResult {
	t.Helper()
	var out service.ExportResult
	err := upgrade.WithLock(t.Context(), upgrade.Config{Engine: releaseidentity.Engine(cfg.Engine), Path: cfg.Path, DSN: cfg.DSN}, func(session *upgrade.Session) error {
		authority, err := session.PrepareExport(t.Context(), plan)
		if err != nil {
			return err
		}
		db, err := store.OpenPreparation(t.Context(), cfg, authority)
		if err != nil {
			return err
		}
		defer db.Close()
		out, err = service.ExportPreparedUpgrade(t.Context(), db, options, t.TempDir(), plan, proposal)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The same actual recovery on both engines with a hybrid operator identity: the
// v2 receipt, the hybrid fingerprint, the held-identity lookup, the scratch
// restore, and the public gate over the signed attestation.
func TestUpgradeDrillHybridBothEngineRecovery(t *testing.T) {
	t.Parallel()
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		for _, secret := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/secret=%t", engine, secret), func(t *testing.T) {
				f := newUpgradeDrillFixtureWith(t, engine, secret, true, backup.GenerateHybridIdentity)
				receipt, err := backupreceipt.ParseReceipt(f.request.Receipt)
				if err != nil {
					t.Fatal(err)
				}
				fingerprints := receipt.Snapshot.RecipientFingerprints
				if receipt.Format != backupreceipt.HybridReceiptFormat || len(fingerprints) != 1 || !strings.HasPrefix(fingerprints[0], backup.FingerprintPrefixHybrid) {
					t.Fatalf("hybrid export wrote receipt %q with %v", receipt.Format, fingerprints)
				}
				result, err := DrillUpgrade(t.Context(), f.request)
				if err != nil {
					t.Fatal(err)
				}
				if !result.HierarchyReadable || !bytes.Equal(f.request.RootKey, make([]byte, crypto.KeySize)) {
					t.Fatal("root escrow not proved and consumed")
				}
				material := backupreceipt.EvidenceMaterial{Receipt: f.request.Receipt, Attestation: result.Attestation, Signature: trustfixture.Sign(t, f.signer.PrimarySigner, result.Attestation)}
				evidence, err := backupreceipt.VerifyLegacyEvidence(t.Context(), f.request.Operator, f.request.Plan, f.request.Ciphertext, material, backupreceipt.LegacyInspection{InstanceID: f.source.InstanceID, Engine: releaseidentity.Engine(engine), SchemaSHA256: f.source.SchemaDigest, MigrationSHA256: f.source.MigrationDigest, RestoreEpoch: f.source.RestoreEpoch}, f.proposal, time.Now())
				if err != nil || !evidence.Valid() {
					t.Fatal("hybrid drill attestation failed public gate", err)
				}
			})
		}
	}
}

// A custody mismatch stays a refusal for hybrid: an identity of the other
// algorithm, a different hybrid identity, and a substituted receipt inventory
// each fail before any attestation exists.
func TestUpgradeDrillHybridRefusesCustodyMismatch(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"other hybrid identity", "x25519 identity", "classical fingerprint swapped in", "mixed inventory"} {
		t.Run(name, func(t *testing.T) {
			f := newUpgradeDrillFixtureWith(t, store.EngineSQLite, false, true, backup.GenerateHybridIdentity)
			switch name {
			case "other hybrid identity", "x25519 identity":
				generate := backup.GenerateHybridIdentity
				if name == "x25519 identity" {
					generate = backup.GenerateIdentity
				}
				identity, _, err := generate()
				if err != nil {
					t.Fatal(err)
				}
				f.request.Unlock = backup.Unlock{Identity: identity}
			case "classical fingerprint swapped in", "mixed inventory":
				r, err := backupreceipt.ParseReceipt(f.request.Receipt)
				if err != nil {
					t.Fatal(err)
				}
				classical := backup.FingerprintPrefixX25519 + strings.Repeat("4", 64)
				if name == "mixed inventory" {
					r.Snapshot.RecipientFingerprints = append(r.Snapshot.RecipientFingerprints, classical)
				} else {
					r.Snapshot.RecipientFingerprints = []string{classical}
				}
				f.request.Receipt = trustfixture.JSON(t, r)
			}
			result, err := DrillUpgrade(t.Context(), f.request)
			if err == nil || len(result.Attestation) != 0 || result.HierarchyReadable {
				t.Fatal("custody mismatch produced an attestation")
			}
		})
	}
}
