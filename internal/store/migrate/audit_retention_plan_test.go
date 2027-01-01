package migrate

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/store"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

// The sweep runs one delete per retention unit, so each has to reach its rows
// through the unit index. A plan that scans the trail cannot keep up.
func TestAuditRetentionUnitDeleteUsesIndexSQLite(t *testing.T) {
	gatefixture.SkipSQLiteUnderRace(t)
	cfg := store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), "audit.db")}
	if err := Run(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	db := migrationFixtureSQL(t, cfg)
	source, err := os.ReadFile(filepath.Join("..", "queries", "sqlite", "audit_retention.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"PruneTenantAuditRetention", "PruneInstanceAuditRetention"} {
		_, query, found := strings.Cut(string(source), "-- name: "+name+" :many\n")
		if !found {
			t.Fatalf("query %s not found", name)
		}
		query, _, _ = strings.Cut(query, ";")
		query = regexp.MustCompile(`sqlc\.arg\(\w+\)`).ReplaceAllString(query, "'[]'")
		rows, err := db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query)
		if err != nil {
			t.Fatal(err)
		}
		searches := 0
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				_ = rows.Close()
				t.Fatal(err)
			}
			if !strings.Contains(detail, "audit_") && !strings.Contains(detail, "sibling") {
				continue
			}
			if !strings.Contains(detail, "<expr>=?") {
				t.Errorf("%s does not use the unit index: %s", name, detail)
			}
			searches++
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
		if searches != 2 {
			t.Errorf("%s: trail lookups=%d, want the delete and its sibling check", name, searches)
		}
	}
}
