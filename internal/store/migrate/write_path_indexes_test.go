package migrate

import (
	"path/filepath"
	"regexp"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/store"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

func TestWritePathIndexesSQLite(t *testing.T) {
	gatefixture.SkipSQLiteUnderRace(t)
	testWritePathIndexes(t, store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "write-path.db")})
}

func TestWritePathIndexesPostgres(t *testing.T) {
	testWritePathIndexes(t, postgresTestConfig(t, "write_path_indexes"))
}

// These reads run inside write transactions over tables that grow with use, so
// each must seek its own index and find as many rows as before.
func testWritePathIndexes(t *testing.T, cfg store.Config) {
	t.Helper()
	ctx := t.Context()
	if err := RunUpTo(ctx, cfg, 108); err != nil {
		t.Fatal(err)
	}
	db := migrationFixtureSQL(t, cfg)
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	const at = "'2026-01-01T00:00:00Z'"
	n := func(last string) string {
		return "WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i<" + last + ") "
	}
	// Ten targets, forty publishes each, 25 names per publish. Each target has
	// one effect whose attempt died before its outcome. Job ids sort in creation
	// order, as the UUIDv7 ids of real jobs do: PostgreSQL's plan depends on it.
	for _, query := range []string{
		`INSERT INTO orgs(id,name,active,metadata,created_at) VALUES ('org_w','Write path',TRUE,'{}',` + at + `)`,
		`INSERT INTO projects(id,org_id,name,created_at) VALUES ('prj_w','org_w','Write path',` + at + `)`,
		`INSERT INTO environments(id,org_id,project_id,name,note,display_order,created_at) VALUES ('env_w','org_w','prj_w','prod','',0,` + at + `)`,
		n("99") + `INSERT INTO principals(id,kind,created_at) SELECT 'usr_'||i,'human',` + at + ` FROM n`,
		`INSERT INTO adapters(id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) VALUES ('adp_w','org_w','prj_w','forgejo','https://git.example','usr_0','active',` + at + `)`,
		n("9") + `INSERT INTO adapter_targets(id,org_id,project_id,environment_id,adapter_id,destination_kind,destination_owner,destination_name,destination_id,name_prefix,generation,state,sync_status,created_at) SELECT 'tgt_'||i,'org_w','prj_w','env_w','adp_w','repository','acme','app'||i,42+i,'',39,'active','converging',` + at + ` FROM n`,
		n("399") + `INSERT INTO adapter_outbox(id,org_id,project_id,environment_id,target_id,kind,authority_principal_id,generation,dedup_key,next_attempt_at,state,created_at) SELECT 'job_'||(1000+i),'org_w','prj_w','env_w','tgt_'||(i%10),'converge','usr_0',i/10,'dedup_'||i,` + at + `,'succeeded',` + at + ` FROM n`,
		n("9999") + `INSERT INTO adapter_effects(id,org_id,project_id,environment_id,target_id,job_id,surface,effective_name,disposition,intent_audit_id,outcome_audit_id,outcome,finding,created_at,finished_at) SELECT 'effect_'||i,'org_w','prj_w','env_w','tgt_'||(i/25%10),'job_'||(1000+i/25),'secret','NAME_'||(i%25),'update','intent_'||i,'outcome_'||i,'failure',CASE WHEN i%25=0 THEN 'owned_missing' ELSE '' END,` + at + `,` + at + ` FROM n`,
		n("9") + `INSERT INTO adapter_effects(id,org_id,project_id,environment_id,target_id,job_id,surface,effective_name,disposition,intent_audit_id,created_at) SELECT 'open_'||i,'org_w','prj_w','env_w','tgt_'||i,'job_'||(1000+i),'secret','OPEN','update','intent_open_'||i,` + at + ` FROM n`,
		n("9999") + `INSERT INTO adapter_conflicts(id,artifact_id,org_id,project_id,environment_id,target_id,destination_id,target_generation,surface,effective_name,created_at) SELECT 'conflict_'||i,'artifact_'||i,'org_w','prj_w','env_w','tgt_'||(i/25%10),42,i/250,'secret','NAME_'||(i%25),` + at + ` FROM n`,
		`INSERT INTO service_accounts(id,principal_id,org_id,project_id,name,kind,created_at,created_by) VALUES ('sa_w','usr_7','org_w','prj_w','deploy','workload',` + at + `,'usr_0')`,
		`INSERT INTO pki_issuers(id,name,version,kind,origin,state,key_algorithm,key_fingerprint,subject_cn,created_by,created_at,updated_at) VALUES ('iss_w','ca',1,'root','generated','revoked','ecdsa-p256','fp','ca','usr_0',` + at + `,` + at + `)`,
		n("9999") + `INSERT INTO pki_certificates(id,org_id,project_id,environment_id,profile_id,profile_name,issuer_id,serial,state,key_source,key_algorithm,key_fingerprint,sans,not_before,not_after,principal_id,principal_class,issuing_deadline,created_at,updated_at) SELECT 'crt_'||i,'org_w','prj_w','env_w','prf_w','web','iss_w','serial_'||i,'failed','csr','ecdsa-p256','fp','[]',` + at + `,` + at + `,'usr_'||(i%100),'service_account',` + at + `,` + at + `,` + at + ` FROM n`,
		// Ten rotations, a thousand runs each: all settled but one due run.
		`INSERT INTO dynamic_providers(id,org_id,project_id,kind,origin,tls_mode,grant_role,authority_principal_id,state,created_at) VALUES ('dpr_w','org_w','prj_w','postgres','postgres://db.example/db','verify-full','reader','usr_0','active',` + at + `)`,
		n("9") + `INSERT INTO rotations(id,org_id,project_id,environment_id,provider_id,key_id,username_key_id,interval_seconds,revocation_delay_seconds,authority_principal_id,created_by,state,next_run_at,created_at,updated_at) SELECT 'rot_'||i,'org_w','prj_w','env_w','dpr_w','password_'||i,'username_'||i,3600,60,'usr_0','usr_0','active','2027-01-01T00:00:00Z',` + at + `,` + at + ` FROM n`,
		n("9999") + `INSERT INTO rotation_runs(id,org_id,project_id,environment_id,rotation_id,generation,run_trigger,phase,candidate_handle,candidate_valid_until,published_revision,revocation_delay_seconds,started_at,phase_at,next_attempt_at) SELECT 'run_'||i,'org_w','prj_w','env_w','rot_'||(i%10),1,'schedule','done','role_'||i,` + at + `,i+1,60,` + at + `,` + at + `,'9000-01-01T00:00:00Z' FROM n`,
		`UPDATE rotation_runs SET next_attempt_at=` + at + ` WHERE id='run_7'`,
	} {
		exec(query)
	}
	args := map[string]string{
		"target_id": "'tgt_3'", "chain_org": "'org_w'", "chain_project": "'prj_w'", "chain_env": "'env_w'", "environment_id": "'env_w'",
		"at": "'2026-01-02T00:00:00Z'", "now": "'2026-01-02T00:00:00Z'", "lease_cut": "'2026-01-02T00:00:00Z'", "generation": "39", "surface": "'secret'", "effective_name": "'NAME_4'",
		"principal_id": "'usr_7'", "org_id": "'org_w'", "project_id": "'prj_w'",
	}
	// AdapterConfigFindings takes a list of targets: an array or an IN list.
	args["target_ids"] = "'tgt_3'"
	if cfg.Engine == store.EnginePostgres {
		args["target_ids"] = "ARRAY['tgt_3']"
	}
	type read struct {
		file, name, index string
		count             bool // the query returns one COUNT(*), not rows
		want              int
	}
	reads := []read{
		{"adapter_runtime", "AdapterWorkerCloseIndeterminateEffectsQuery", "adapter_effects_open", false, 1},
		{"adapter_config", "AdapterConfigFindings", "adapter_effects_job", false, 1},
		{"adapter_runtime", "AdapterWorkerInsertConflictDedup", "adapter_conflicts_open", true, 1},
		{"machine", "CountServiceAccountPKICertificates", "pki_certificates_principal", true, 100},
	}
	if cfg.Engine == store.EngineSQLite {
		reads = append(reads, read{"rotation_runtime", "RotationRtClaimDueRun", "rotation_runs_leased", false, 1})
	}
	check := func(indexed bool) {
		t.Helper()
		for _, read := range reads {
			query := indexFixtureQuery(t, cfg.Engine, read.file, read.name, args)
			counted := query
			if !read.count {
				counted = "SELECT COUNT(*) FROM (" + query + ") AS result"
			}
			var got int
			if err := db.QueryRowContext(ctx, counted).Scan(&got); err != nil || got != read.want {
				t.Fatalf("%s = %d, %v; want %d", read.name, got, err, read.want)
			}
			plan := indexFixturePlan(t, db, cfg.Engine, query)
			t.Logf("indexed=%v %s:\n%s", indexed, read.name, plan)
			if regexp.MustCompile(`\b`+read.index+`\b`).MatchString(plan) != indexed {
				t.Fatalf("%s: plan uses %s = %v, want %v:\n%s", read.name, read.index, !indexed, indexed, plan)
			}
		}
	}
	check(false)
	if err := Run(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	// PostgreSQL keeps statistics by itself. The server never collects them on
	// SQLite, so the plan must hold there without any.
	if cfg.Engine == store.EnginePostgres {
		for _, table := range []string{"adapter_effects", "adapter_outbox", "adapter_targets", "adapter_conflicts", "pki_certificates"} {
			exec("ANALYZE " + table)
		}
	}
	check(true)
}
