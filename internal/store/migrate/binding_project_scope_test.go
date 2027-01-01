package migrate

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/store"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

// 00117 scopes a binding's uniqueness to its project. On SQLite that rebuilds
// machine_credentials, so the proof is that every existing credential keeps
// every column, takes its service account's project, and that the new index and
// foreign key hold.
func TestBindingProjectScopeMigrationSQLite(t *testing.T) {
	gatefixture.SkipSQLiteUnderRace(t)
	for _, from := range bindingScopeSources {
		t.Run(fmt.Sprint(from), func(t *testing.T) {
			testBindingProjectScopeMigration(t, store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "binding.db")}, from)
		})
	}
}

func TestBindingProjectScopeMigrationPostgres(t *testing.T) {
	for _, from := range bindingScopeSources {
		t.Run(fmt.Sprint(from), func(t *testing.T) {
			testBindingProjectScopeMigration(t, postgresTestConfig(t, fmt.Sprintf("binding_project_scope_%d", from)), from)
		})
	}
}

// bindingScopeSources are the schema 1.1.0 shipped and the last one before 00117.
var bindingScopeSources = []int64{87, 115}

func testBindingProjectScopeMigration(t *testing.T, cfg store.Config, from int64) {
	t.Helper()
	ctx := t.Context()
	if err := RunUpTo(ctx, cfg, from); err != nil {
		t.Fatal(err)
	}
	db := migrationFixtureSQL(t, cfg)
	const at = `'2026-01-01T00:00:00Z'`
	verifier := map[store.Engine]string{store.EngineSQLite: "X'00112233'", store.EnginePostgres: `'\x00112233'::bytea`}[cfg.Engine]
	exec := func(statement string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	refused := func(what, statement string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement); err == nil {
			t.Errorf("%s was accepted", what)
		}
	}
	count := func(want int, what, query string) {
		t.Helper()
		if n := countUpgrade(t, cfg, query); n != want {
			t.Errorf("%s: %d rows, want %d", what, n, want)
		}
	}
	// 00112 added the last-used address.
	ipColumn, ipValue, ip := "", "", ""
	if from >= 112 {
		ipColumn, ipValue, ip = ",last_used_ip", ",'192.0.2.7'", "192.0.2.7"
	}
	for _, statement := range []string{
		`INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ('org_1','one',TRUE,'{}',` + at + `),('org_2','two',TRUE,'{}',` + at + `)`,
		`INSERT INTO projects (id,org_id,name,created_at) VALUES ('prj_1','org_1','one',` + at + `),('prj_2','org_2','two',` + at + `)`,
		`INSERT INTO principals (id,kind,created_at) VALUES ('mch_1','machine',` + at + `),('mch_2','machine',` + at + `)`,
		`INSERT INTO service_accounts (id,principal_id,org_id,project_id,name,kind,created_at,created_by) VALUES
			('sa_1','mch_1','org_1','prj_1','one','workload',` + at + `,'usr'),('sa_2','mch_2','org_2','prj_2','two','workload',` + at + `,'usr')`,
		`INSERT INTO federation_issuers (id,issuer,issuer_type,jwks_mode,refused_audiences,created_at,created_by) VALUES ('iss_1','https://issuer.example','kubernetes','discovery','x',` + at + `,'usr')`,
		`INSERT INTO machine_credentials (id,service_account_id,kind,verifier,prefix_hint,lifetime,expires_at,credential_epoch,created_at,created_by,last_used_at` + ipColumn + `)
			VALUES ('mcr_token','sa_2','hikyo-token',` + verifier + `,'hk','finite','2026-02-01T00:00:00Z',3,` + at + `,'usr','2026-01-02T00:00:00Z'` + ipValue + `)`,
		`INSERT INTO machine_credentials (id,service_account_id,kind,lifetime,credential_epoch,created_at,created_by,revoked_at,issuer_id,subject,audience,required_claims,reactivated_at)
			VALUES ('mcr_old','sa_1','oidc-federation','indefinite',3,` + at + `,'usr','2026-01-03T00:00:00Z','iss_1','sub','aud','{"a":"1"}',NULL),
			       ('mcr_live','sa_1','oidc-federation','indefinite',3,` + at + `,'usr',NULL,'iss_1','sub','aud','{"a":"2"}','2026-01-04T00:00:00Z')`,
	} {
		exec(statement)
	}
	const second = `INSERT INTO machine_credentials (id,service_account_id,kind,lifetime,credential_epoch,created_at,created_by,issuer_id,subject,audience,required_claims,org_id,project_id) VALUES `
	refused("before 00117, the pair in a second project",
		`INSERT INTO machine_credentials (id,service_account_id,kind,lifetime,credential_epoch,created_at,created_by,issuer_id,subject,audience,required_claims)
			VALUES ('mcr_second','sa_2','oidc-federation','indefinite',3,`+at+`,'usr','iss_1','sub','aud','{}')`)

	if err := Run(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	count(3, "credentials kept", `SELECT COUNT(*) FROM machine_credentials`)
	count(1, "bearer credential unchanged", `SELECT COUNT(*) FROM machine_credentials WHERE id='mcr_token' AND service_account_id='sa_2' AND org_id='org_2' AND project_id='prj_2'
		AND kind='hikyo-token' AND verifier=`+verifier+` AND prefix_hint='hk' AND lifetime='finite' AND expires_at='2026-02-01T00:00:00Z' AND credential_epoch=3
		AND created_at=`+at+` AND created_by='usr' AND revoked_at IS NULL AND last_used_at='2026-01-02T00:00:00Z' AND last_used_ip='`+ip+`' AND issuer_id IS NULL`)
	count(1, "live binding unchanged", `SELECT COUNT(*) FROM machine_credentials WHERE id='mcr_live' AND org_id='org_1' AND project_id='prj_1' AND verifier IS NULL
		AND lifetime='indefinite' AND expires_at IS NULL AND revoked_at IS NULL AND issuer_id='iss_1' AND subject='sub' AND audience='aud'
		AND required_claims='{"a":"2"}' AND reactivated_at='2026-01-04T00:00:00Z' AND last_used_ip=''`)
	count(1, "revoked binding unchanged", `SELECT COUNT(*) FROM machine_credentials WHERE id='mcr_old' AND org_id='org_1' AND project_id='prj_1'
		AND revoked_at='2026-01-03T00:00:00Z' AND required_claims='{"a":"1"}' AND reactivated_at IS NULL`)

	values := func(id, account, org, project string) string {
		return second + `('` + id + `','` + account + `','oidc-federation','indefinite',3,` + at + `,'usr','iss_1','sub','aud','{}',` + org + `,` + project + `)`
	}
	refused("a second live binding in the same project", values("mcr_dup", "sa_1", "'org_1'", "'prj_1'"))
	refused("a binding under another project than its account", values("mcr_cross", "sa_2", "'org_1'", "'prj_1'"))
	refused("a binding without a project", values("mcr_null", "sa_2", "NULL", "NULL"))
	exec(values("mcr_second", "sa_2", "'org_2'", "'prj_2'"))
	refused("a bearer credential that carries a subject", `UPDATE machine_credentials SET subject='sub' WHERE id='mcr_token'`)
	refused("a binding without an audience", `UPDATE machine_credentials SET audience=NULL WHERE id='mcr_live'`)
	refused("an indefinite credential with an expiry", `UPDATE machine_credentials SET expires_at=`+at+` WHERE id='mcr_live'`)
	refused("an unknown issuer", `UPDATE machine_credentials SET issuer_id='iss_none' WHERE id='mcr_live'`)

	// The copied columns follow their account, never the other way round.
	refused("moving a credential away from its account", `UPDATE machine_credentials SET org_id='org_1', project_id='prj_1' WHERE id='mcr_token'`)
	refused("moving an account whose identity is live in the target project", `UPDATE service_accounts SET org_id='org_1', project_id='prj_1' WHERE id='sa_2'`)
	exec(`UPDATE machine_credentials SET revoked_at=` + at + ` WHERE id='mcr_second'`)
	exec(`UPDATE service_accounts SET org_id='org_1', project_id='prj_1' WHERE id='sa_2'`)
	count(2, "credentials that followed their account", `SELECT COUNT(*) FROM machine_credentials WHERE service_account_id='sa_2' AND org_id='org_1' AND project_id='prj_1'`)
}
