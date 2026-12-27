package migrate

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/store"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

func TestPrincipalDeleteIndexesSQLite(t *testing.T) {
	gatefixture.SkipSQLiteUnderRace(t)
	testPrincipalDeleteIndexes(t, store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "principal-delete.db")})
}

func TestPrincipalDeleteIndexesPostgres(t *testing.T) {
	testPrincipalDeleteIndexes(t, postgresTestConfig(t, "principal_delete_indexes"))
}

// The lookup a principal delete's foreign key check makes must seek its index.
func testPrincipalDeleteIndexes(t *testing.T, cfg store.Config) {
	t.Helper()
	ctx := t.Context()
	if err := Run(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	db := migrationFixtureSQL(t, cfg)
	if cfg.Engine == store.EnginePostgres {
		// Empty tables are cheapest to scan; ask only whether an index serves.
		db.SetMaxOpenConns(1)
		if _, err := db.ExecContext(ctx, "SET enable_seqscan = off"); err != nil {
			t.Fatal(err)
		}
	}
	for query, index := range map[string]string{
		"SELECT 1 FROM adapter_outbox WHERE authority_principal_id = 'usr_gone'": "adapter_outbox_authority",
		"SELECT 1 FROM dynamic_leases WHERE principal_id = 'usr_gone'":           "dynamic_leases_principal",
	} {
		if plan := indexFixturePlan(t, db, cfg.Engine, query); !strings.Contains(plan, index) {
			t.Errorf("plan does not use %s:\n%s", index, plan)
		}
	}
}
