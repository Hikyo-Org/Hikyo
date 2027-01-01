package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

// One database per engine for both parts: creating it is most of the cost.
func TestUnusedProjectKeys(t *testing.T) {
	for engine, postgres := range map[string]bool{"sqlite": false, "postgres": true} {
		t.Run(engine, func(t *testing.T) {
			cfg := engineDevConfig(t, postgres)
			auth, closeDB, err := adminAuth(t.Context(), cfg, testLogger())
			if err != nil {
				t.Fatal(err)
			}
			defer closeDB()
			for _, scope := range [][2]string{{"org_a", "prj_a"}, {"org_gone", "prj_gone"}} {
				if _, err := auth.Keyring.ForProject(t.Context(), scope[0], scope[1]); err != nil {
					t.Fatal(err)
				}
			}
			t.Run("start checks every key in use", func(t *testing.T) { startChecksEveryKeyInUse(t, cfg, postgres) })
			t.Run("clean deletes only when confirmed", func(t *testing.T) { cleanDeletesOnlyWhenConfirmed(t, cfg, auth) })
		})
	}
}

// Every start checks each key in use, and only those.
func startChecksEveryKeyInUse(t *testing.T, cfg *config.Config, postgres bool) {
	start := func() error {
		_, closeStarted, err := adminAuth(t.Context(), cfg, testLogger())
		if err == nil {
			closeStarted()
		}
		return err
	}
	db := upgrade.Config{Engine: releaseidentity.SQLite, Path: cfg.Store.Path}
	if postgres {
		db = upgrade.Config{Engine: releaseidentity.Postgres, DSN: cfg.Store.DSN}
	}
	for _, statement := range []string{
		`INSERT INTO orgs (id, name, active, metadata, created_at) VALUES ('org_a', 'org-a', TRUE, '{}', '2026-01-01T00:00:00.000000Z')`,
		`INSERT INTO projects (id, org_id, name, created_at) VALUES ('prj_a', 'org_a', 'project-a', '2026-01-01T00:00:00.000000Z')`,
	} {
		if _, err := execSQL(t, db, statement); err != nil {
			t.Fatal(err)
		}
	}
	// A wrapped key is bound to its version, so another version breaks it.
	shift := func(by, where string) {
		t.Helper()
		if _, err := execSQL(t, db, `UPDATE tier3_keys SET version = version `+by+` WHERE `+where); err != nil {
			t.Fatal(err)
		}
	}
	for name, key := range map[string]struct{ where, want string }{
		"missing project":  {`project_id = 'prj_gone'`, ""},
		"existing project": {`project_id = 'prj_a'`, "did not authenticate"},
		"instance":         {`purpose = 'instance'`, "did not authenticate"},
		"token":            {`purpose = 'token'`, "did not authenticate"},
	} {
		shift("+ 1", key.where)
		if err := start(); (err == nil) != (key.want == "") || err != nil && !strings.Contains(err.Error(), key.want) {
			t.Errorf("start with a broken key, %s: %v; want %q", name, err, key.want)
		}
		shift("- 1", key.where)
	}

	good := cfg.RootKeyFile
	other, err := crypto.GenerateRootKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg.RootKeyFile = filepath.Join(t.TempDir(), "other.rootkey")
	if err := os.WriteFile(cfg.RootKeyFile, []byte(crypto.EncodeRootKey(other)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := start(); !errors.Is(err, crypto.ErrRootKeyMismatch) {
		t.Errorf("start with another root key: %v; want ErrRootKeyMismatch", err)
	}
	cfg.RootKeyFile = good
	if err := start(); err != nil {
		t.Errorf("start with everything repaired: %v", err)
	}
}
