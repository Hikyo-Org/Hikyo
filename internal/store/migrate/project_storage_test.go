package migrate

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/store"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

func TestProjectStorageSQLite(t *testing.T) {
	gatefixture.SkipSQLiteUnderRace(t)
	testProjectStorage(t, store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "storage.db")})
}

func TestProjectStoragePostgres(t *testing.T) {
	testProjectStorage(t, postgresTestConfig(t, "project_storage"))
}

// Migration 00109 must count what is already stored, and its triggers must
// follow every later change of either payload table.
func testProjectStorage(t *testing.T, cfg store.Config) {
	t.Helper()
	ctx := t.Context()
	if err := RunUpTo(ctx, cfg, 108); err != nil {
		t.Fatal(err)
	}
	db := migrationFixtureSQL(t, cfg)
	exec := func(statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if _, err := db.ExecContext(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	const at = `'2026-01-01T00:00:00Z'`
	bytesOf := map[store.Engine]string{store.EngineSQLite: "X'00112233'", store.EnginePostgres: `'\x00112233'::bytea`}[cfg.Engine]
	entry := func(id, project, env, snapshot string) string {
		return `INSERT INTO snapshot_entries (id,org_id,project_id,environment_id,snapshot_id,key_id,key_name,classification,ciphertext,value_entry_id)
			VALUES ('` + id + `','org_s','` + project + `','` + env + `','` + snapshot + `','` + id + `','K','secret',` + bytesOf + `,'val_1')`
	}
	value := func(id, key string) string {
		return `INSERT INTO value_entries (id,org_id,project_id,environment_id,key_id,ciphertext,updated_at,updated_by)
			VALUES ('` + id + `','org_s','prj_1','env_1','` + key + `',` + bytesOf + `,` + at + `,'usr')`
	}
	exec(
		`INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ('org_s','s',TRUE,'{}',`+at+`)`,
		`INSERT INTO projects (id,org_id,name,created_at) VALUES ('prj_1','org_s','one',`+at+`),('prj_2','org_s','two',`+at+`),('prj_empty','org_s','empty',`+at+`)`,
		`INSERT INTO environments (id,org_id,project_id,name,note,created_at,display_order) VALUES ('env_1','org_s','prj_1','dev','',`+at+`,0),('env_2','org_s','prj_2','dev','',`+at+`,0)`,
		`INSERT INTO keys (id,org_id,project_id,name,folder_path,classification,description,deprecated,deprecation_note,declaration,required_mode,forbidden_mode,created_at)
			VALUES ('key_1','org_s','prj_1','K1','','secret','',FALSE,'','{}','none','none',`+at+`),('key_2','org_s','prj_1','K2','','secret','',FALSE,'','{}','none','none',`+at+`)`,
		value("val_1", "key_1"),
		// The contract is seven characters and eight bytes.
		`INSERT INTO snapshots (id,org_id,project_id,environment_id,revision,schema_revision,published_by,published_at,parameter_contract)
			VALUES ('snp_1','org_s','prj_1','env_1',1,1,'usr',`+at+`,'{"é":1}'),('snp_2','org_s','prj_1','env_1',2,1,'usr',`+at+`,'{}'),('snp_3','org_s','prj_2','env_2',1,1,'usr',`+at+`,'{}')`,
		entry("sne_1", "prj_1", "env_1", "snp_1"), entry("sne_2", "prj_1", "env_1", "snp_1"),
		entry("sne_3", "prj_1", "env_1", "snp_2"), entry("sne_4", "prj_2", "env_2", "snp_3"),
	)
	if err := Run(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	stored := func(step, project string, values, snapshots int64) {
		t.Helper()
		var gotValues, gotSnapshots int64
		if err := db.QueryRowContext(ctx, `SELECT value_bytes, snapshot_bytes FROM project_storage WHERE org_id='org_s' AND project_id='`+project+`'`).Scan(&gotValues, &gotSnapshots); err != nil {
			t.Fatalf("%s: %s: %v", step, project, err)
		}
		if gotValues != values || gotSnapshots != snapshots {
			t.Errorf("%s: %s holds values=%d snapshots=%d, want %d and %d", step, project, gotValues, gotSnapshots, values, snapshots)
		}
	}
	stored("backfill", "prj_1", 4, 8+8+4)
	stored("backfill", "prj_2", 0, 4)
	stored("backfill", "prj_empty", 0, 0)

	exec(`INSERT INTO projects (id,org_id,name,created_at) VALUES ('prj_new','org_s','new',` + at + `)`)
	stored("new project", "prj_new", 0, 0)
	exec(value("val_2", "key_2"))
	stored("second cell", "prj_1", 8, 20)
	exec(`UPDATE value_entries SET ciphertext = ` + strings.Replace(bytesOf, "00112233", "0011223300112233", 1) + ` WHERE id='val_2'`)
	stored("resized cell", "prj_1", 12, 20)
	exec(`DELETE FROM value_entries WHERE id='val_1'`)
	stored("cleared cell", "prj_1", 8, 20)
	exec(`INSERT INTO snapshots (id,org_id,project_id,environment_id,revision,schema_revision,published_by,published_at,payload_bytes) VALUES ('snp_4','org_s','prj_1','env_1',3,1,'usr',` + at + `,100)`)
	stored("published", "prj_1", 8, 120)
	exec(`UPDATE snapshots SET payload_bytes = 0 WHERE id='snp_1'`)
	stored("collected", "prj_1", 8, 104)
	exec(`DELETE FROM snapshot_entries WHERE environment_id='env_1'`, `DELETE FROM snapshots WHERE environment_id='env_1'`)
	stored("environment gone", "prj_1", 8, 0)
	stored("other project untouched", "prj_2", 0, 4)
	exec(`DELETE FROM projects WHERE id='prj_new'`)
	if n := countUpgrade(t, cfg, `SELECT COUNT(*) FROM project_storage WHERE project_id='prj_new'`); n != 0 {
		t.Errorf("a deleted project left %d storage rows", n)
	}
}

// The publish check runs inside every publish transaction, so its cost must not
// follow the size of the instance, and on PostgreSQL it must leave no predicate
// lock that a publish in another org could run into (#185). A project without an
// accounting row must fail the check, never count as zero.
func TestProjectStorageReadsOneRowSQLite(t *testing.T) {
	gatefixture.SkipSQLiteUnderRace(t)
	cfg := store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "plan.db")}
	if err := Run(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	args := map[string]string{"chain_org_id": "'org_1'", "chain_project_id": "'prj_1'"}
	for file, name := range map[string]string{"values": "ProjectValueBytes", "revisions": "ProjectSnapshotBytes"} {
		plan := indexFixturePlan(t, migrationFixtureSQL(t, cfg), cfg.Engine, indexFixtureQuery(t, cfg.Engine, file, name, args))
		if !strings.Contains(plan, "SEARCH project_storage USING") || strings.Contains(plan, "SCAN") {
			t.Errorf("%s does not read one row:\n%s", name, plan)
		}
		var bytes int64
		if err := migrationFixtureSQL(t, cfg).QueryRowContext(t.Context(), indexFixtureQuery(t, cfg.Engine, file, name, args)).Scan(&bytes); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("%s of a project without a row = %d, %v; want no row", name, bytes, err)
		}
	}
}

func TestProjectStorageReadsOneRowPostgres(t *testing.T) {
	cfg := postgresTestConfig(t, "project_storage_plan")
	if err := Run(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	db := migrationFixtureSQL(t, cfg)
	for _, statement := range []string{
		`INSERT INTO orgs (id,name,active,metadata,created_at) SELECT 'org_'||g, 'o'||g, TRUE, '{}', now() FROM generate_series(1,50) g`,
		`INSERT INTO projects (id,org_id,name,created_at) SELECT 'prj_'||g, 'org_'||g, 'p', now() FROM generate_series(1,50) g`,
		`ANALYZE project_storage`,
	} {
		if _, err := db.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	// held runs a query under SERIALIZABLE and names what it left locked against
	// concurrent writers.
	held := func(query string) (string, error) {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(t.Context(), query); err != nil {
			return "", err
		}
		var locks string
		if err := tx.QueryRowContext(t.Context(), `SELECT COALESCE(string_agg(relation::regclass || ':' || locktype, ' '), 'nothing') FROM pg_locks
			WHERE mode = 'SIReadLock' AND pid = pg_backend_pid()`).Scan(&locks); err != nil {
			t.Fatal(err)
		}
		return locks, nil
	}
	// Control: at 50 projects the planner scans the table, which locks all of it.
	if locks, err := held(`SELECT value_bytes FROM project_storage WHERE org_id='org_1' AND project_id='prj_1'`); err != nil || locks != "project_storage:relation" {
		t.Fatalf("a plain read holds %q, %v; this test no longer shows what the accounting avoids", locks, err)
	}
	// The value trigger 200 times in one transaction: more versions of the row
	// than a page holds, so PostgreSQL also writes new index entries.
	if locks, err := held(`SELECT count(add_project_storage('org_1','prj_1',1,1)) FROM generate_series(1,200)`); err != nil || strings.Contains(locks, "project_storage") {
		t.Errorf("200 updates hold %q, %v; want nothing on project_storage", locks, err)
	}
	if _, err := db.ExecContext(t.Context(), `DELETE FROM project_storage WHERE project_id='prj_2'`); err != nil {
		t.Fatal(err)
	}
	for file, name := range map[string]string{"values": "ProjectValueBytes", "revisions": "ProjectSnapshotBytes"} {
		query := func(n string) string {
			return indexFixtureQuery(t, cfg.Engine, file, name, map[string]string{"chain_org_id": "'org_" + n + "'", "chain_project_id": "'prj_" + n + "'"})
		}
		if locks, err := held(query("1")); err != nil || locks != "nothing" {
			t.Errorf("%s holds %q, %v; want nothing", name, locks, err)
		}
		if _, err := held(query("2")); err == nil || !strings.Contains(err.Error(), "no storage accounting row") {
			t.Errorf("%s of a project without a row = %v, want a refusal", name, err)
		}
	}
}

// An environment delete must find its entries through its snapshots: scanning
// snapshot_entries reads every retained revision of every org.
func TestEnvironmentEntryDeleteUsesSnapshotIndexSQLite(t *testing.T) {
	gatefixture.SkipSQLiteUnderRace(t)
	testEnvironmentEntryDelete(t, store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "delete.db")}, "DeleteSnapshotEntriesForEnvironment")
}

func TestEnvironmentEntryDeleteUsesSnapshotIndexPostgres(t *testing.T) {
	testEnvironmentEntryDelete(t, postgresTestConfig(t, "environment_entry_delete"), "DeleteSnapshotEntriesForEnvironment")
}

func testEnvironmentEntryDelete(t *testing.T, cfg store.Config, name string) {
	t.Helper()
	ctx := t.Context()
	if err := Run(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	db := migrationFixtureSQL(t, cfg)
	// 50 projects with one environment, 10 revisions and 20 keys each.
	const numbers = `WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i < `
	empty := map[store.Engine]string{store.EngineSQLite: "zeroblob(200)", store.EnginePostgres: `decode(repeat('00',200),'hex')`}[cfg.Engine]
	for _, statement := range []string{
		`INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ('org_1','o',TRUE,'{}','2026-01-01T00:00:00Z')`,
		numbers + `49) INSERT INTO projects (id,org_id,name,created_at) SELECT 'prj_'||i,'org_1','p'||i,'2026-01-01T00:00:00Z' FROM n`,
		`INSERT INTO environments (id,org_id,project_id,name,note,display_order,created_at) SELECT 'env_'||id,org_id,id,'e','',0,'2026-01-01T00:00:00Z' FROM projects`,
		numbers + `9) INSERT INTO snapshots (id,org_id,project_id,environment_id,revision,schema_revision,published_by,published_at)
			SELECT e.id||'_'||i,e.org_id,e.project_id,e.id,i,1,'usr','2026-01-01T00:00:00Z' FROM n CROSS JOIN environments e`,
		numbers + `19) INSERT INTO snapshot_entries (id,org_id,project_id,environment_id,snapshot_id,key_id,key_name,classification,ciphertext,value_entry_id)
			SELECT s.id||'_'||i,s.org_id,s.project_id,s.environment_id,s.id,'key_'||i,'K'||i,'secret',` + empty + `,'val' FROM n CROSS JOIN snapshots s`,
		`ANALYZE`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	query := indexFixtureQuery(t, cfg.Engine, "revisions", name, map[string]string{
		"chain_org_id": "'org_1'", "chain_project_id": "'prj_7'", "chain_env_id": "'env_prj_7'",
	})
	plan := indexFixturePlan(t, db, cfg.Engine, query)
	index := map[store.Engine]string{store.EngineSQLite: "SEARCH snapshot_entries USING", store.EnginePostgres: "snapshot_entries_snapshot_id_key_id_key"}[cfg.Engine]
	if !strings.Contains(plan, index) || strings.Contains(plan, "SCAN snapshot_entries") || strings.Contains(plan, "Seq Scan on snapshot_entries") {
		t.Errorf("environment delete scans snapshot_entries:\n%s", plan)
	}
	if cfg.Engine == store.EngineSQLite { // the PostgreSQL plan came from running it
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if gone, kept := countUpgrade(t, cfg, `SELECT COUNT(*) FROM snapshot_entries WHERE environment_id='env_prj_7'`),
		countUpgrade(t, cfg, `SELECT COUNT(*) FROM snapshot_entries`); gone != 0 || kept != 49*200 {
		t.Errorf("after the delete the environment holds %d entries and the others %d, want 0 and %d", gone, kept, 49*200)
	}
}
