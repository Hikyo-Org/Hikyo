package migrate

import (
	"path/filepath"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/store"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

func TestInstallProfileMigrationSQLite(t *testing.T) {
	gatefixture.SkipSQLiteUnderRace(t)
	testInstallProfileMigration(t, func(t *testing.T, name string) store.Config {
		return store.Config{Engine: store.EngineSQLite, Path: filepath.Join(t.TempDir(), name+".db")}
	})
}

func TestInstallProfileMigrationPostgres(t *testing.T) {
	testInstallProfileMigration(t, func(t *testing.T, name string) store.Config { return postgresTestConfig(t, "install_profile_"+name) })
}

// Migration 00100 records an install as new exactly when it holds no root key
// wrapper at that moment (DEC-05 amended, DEC-25).
func testInstallProfileMigration(t *testing.T, config func(*testing.T, string) store.Config) {
	t.Helper()
	for name, c := range map[string]struct {
		seed  string
		fresh int
	}{
		"new":      {"", 1},
		"existing": {"INSERT INTO master_keys (version,root_key_epoch,state,blob,created_at) VALUES (1,1,'active',{b1}," + socialTS + ")", 0},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cfg := t.Context(), config(t, name)
			if err := RunUpTo(ctx, cfg, 99); err != nil {
				t.Fatal(err)
			}
			db := migrationFixtureSQL(t, cfg)
			if c.seed != "" {
				if _, err := db.ExecContext(ctx, socialSQL(cfg, c.seed)); err != nil {
					t.Fatal(err)
				}
			}
			if err := RunUpTo(ctx, cfg, 100); err != nil {
				t.Fatal(err)
			}
			var n int
			if err := db.QueryRowContext(ctx, socialSQL(cfg, "SELECT COUNT(*) FROM instance_identity WHERE install_profile_at IS NOT NULL AND CAST(fresh_install AS INTEGER) = "+[]string{"0", "1"}[c.fresh])).Scan(&n); err != nil || n != 1 {
				t.Fatalf("fresh_install != %d (%d rows, %v)", c.fresh, n, err)
			}
		})
	}
}
