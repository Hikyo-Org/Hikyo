package migrate

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/store"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

func TestIncidentAndCredentialIndexesSQLite(t *testing.T) {
	gatefixture.SkipSQLiteUnderRace(t)
	testIncidentAndCredentialIndexes(t, store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "incident-indexes.db")})
}

func TestIncidentAndCredentialIndexesPostgres(t *testing.T) {
	testIncidentAndCredentialIndexes(t, postgresTestConfig(t, "incident_credential_indexes"))
}

// The item page, the project's credential read and the valid certificate list
// seek their indexes, and no two items of one incident share the prefix a page
// ends on.
func testIncidentAndCredentialIndexes(t *testing.T, cfg store.Config) {
	t.Helper()
	ctx := t.Context()
	if err := Run(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	db := migrationFixtureSQL(t, cfg)
	collate := ""
	if cfg.Engine == store.EnginePostgres {
		collate = ` COLLATE "C"`
		// Empty tables are cheapest to scan; ask only whether an index serves.
		db.SetMaxOpenConns(1)
		if _, err := db.ExecContext(ctx, "SET enable_seqscan = off"); err != nil {
			t.Fatal(err)
		}
	}
	for query, index := range map[string]string{
		"SELECT id FROM incident_items WHERE incident_id = 'inc_1' AND substr(id, 1, 28)" + collate + " > 'a' ORDER BY substr(id, 1, 28)" + collate + " LIMIT 10": "incident_items_prefix",
		"SELECT id FROM developer_credentials WHERE org_id = 'org_1' AND project_id = 'prj_1'":                                                                    "developer_credentials_project",
		// The first page of PKIListCertificates: the predicate must match the index's.
		"SELECT id FROM pki_certificates WHERE org_id = 'org_1' AND project_id = 'prj_1' AND environment_id = 'env_1' AND state NOT IN ('revoked','failed','expired') AND not_after > '2026-01-01T00:00:00Z' AND created_at < '2026-01-01T00:00:00Z' ORDER BY created_at DESC, id DESC LIMIT 100": "pki_certificates_unended",
	} {
		if plan := indexFixturePlan(t, db, cfg.Engine, query); !strings.Contains(plan, index) {
			t.Errorf("plan does not use %s:\n%s", index, plan)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO incidents (id, scope_kind, scope_id, org_id, opened_by, opened_at) VALUES ('inc_1', 'org', 'org_1', 'org_1', 'usr_1', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	insert := func(id, object string) error {
		_, err := db.ExecContext(ctx, `INSERT INTO incident_items (id, incident_id, owner_function, object_kind, object_id, scope, created_at, updated_at)
			VALUES ('`+id+`', 'inc_1', 'owner', 'kind', '`+object+`', '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
		return err
	}
	prefix := "inci_" + strings.Repeat("0", 23)
	if err := insert(prefix+"-a", "one"); err != nil {
		t.Fatal(err)
	}
	if err := insert(prefix+"-b", "two"); err == nil {
		t.Error("two items of one incident share a page prefix")
	}
}
