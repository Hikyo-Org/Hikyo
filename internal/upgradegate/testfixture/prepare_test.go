package testfixture

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

func templateConfig(t *testing.T, name string) upgrade.Config {
	return upgrade.Config{Engine: releaseidentity.SQLite, Path: filepath.Join(t.TempDir(), name)}
}

func newRoot(t *testing.T) []byte {
	t.Helper()
	root, err := crypto.GenerateRootKey()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { crypto.Zero(root) })
	return root
}

func TestSchemaTemplateStillRequiresAuthenticAdmission(t *testing.T) {
	template, err := schemaFor(upgrade.Config{Engine: releaseidentity.SQLite}, store.MigrationsFS, "migrations/sqlite")
	if err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []string{"none", "schema", "release-root", "encryption-root"} {
		t.Run(mutation, func(t *testing.T) {
			cfg := templateConfig(t, "copy.db")
			material, _ := template.install(t, cfg)
			runtimeCfg := store.Config{Engine: store.EngineSQLite, Path: cfg.Path}
			if db, err := store.Open(t.Context(), runtimeCfg, upgrade.Admission{}); err == nil {
				_ = db.Close()
				t.Fatal("schema-only template admitted without boot-gate authority")
			}
			copied := request(cfg, material, store.MigrationsFS, "migrations/sqlite", newRoot(t), upgradegate.Boot)
			copied.AllowMigrations = false
			switch mutation {
			case "schema":
				db, err := sql.Open("sqlite", cfg.Path)
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.ExecContext(t.Context(), `CREATE TABLE unexpected_schema (id TEXT)`)
				closeErr := db.Close()
				if err != nil || closeErr != nil {
					t.Fatalf("mutate schema: %v; close: %v", err, closeErr)
				}
			case "release-root":
				copied.Pinned.Root[0] ^= 1
			case "encryption-root":
				if _, err := upgradegate.RunDevelopment(t.Context(), copied); err != nil {
					t.Fatal(err)
				}
				copied.RootKey = newRoot(t)
			}
			result, err := upgradegate.RunDevelopment(t.Context(), copied)
			if mutation != "none" {
				if err == nil || result.Admission.Valid() {
					t.Fatal("mutated template copy admitted runtime access")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			other := templateConfig(t, "other.db")
			_, _ = template.install(t, other)
			if db, err := store.Open(t.Context(), store.Config{Engine: store.EngineSQLite, Path: other.Path}, result.Admission); err == nil {
				_ = db.Close()
				t.Fatal("admission accepted another copy's database identity")
			}
		})
	}
}

// Each copy takes its own root, and a write to one copy never reaches the
// template or the next copy.
func TestPrepareTemplateCopiesAreIndependent(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			cfg := templateConfig(t, "copy.db")
			root := newRoot(t)
			_, cfg, material := PrepareTemplateWithMaterial(t, cfg, store.MigrationsFS, "migrations/sqlite", root)
			// The returned material must admit the same copy again.
			admission := boot(t, request(cfg, material, store.MigrationsFS, "migrations/sqlite", root, upgradegate.Boot))
			db, err := store.Open(t.Context(), store.Config{Engine: store.EngineSQLite, Path: cfg.Path}, admission)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var principals int
			if err := db.SQLiteRead().QueryRowContext(t.Context(), `SELECT count(*) FROM principals WHERE id='template_private'`).Scan(&principals); err != nil || principals != 0 {
				t.Fatalf("copy observed another copy's writes: count=%d err=%v", principals, err)
			}
			if _, err := db.SQLiteWrite().ExecContext(t.Context(), `INSERT INTO principals (id,kind,created_at) VALUES ('template_private','human','2026-12-19T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Linux passes a directory's setgid bit on to new subdirectories; a pod volume
// with fsGroup has it.
func TestSchemaTemplateWorksUnderASetgidTemporaryDirectory(t *testing.T) {
	SkipSQLiteUnderRace(t)
	shared := t.TempDir()
	if err := os.Chmod(shared, 0700|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", shared)
	// A subtest, so that its own t.TempDir is made below shared too.
	t.Run("copy", func(t *testing.T) {
		var template schemaTemplate
		if err := template.build(upgrade.Config{Engine: releaseidentity.SQLite}, store.MigrationsFS, "migrations/sqlite"); err != nil {
			t.Fatal(err)
		}
		cfg := templateConfig(t, "copy.db")
		material, _ := template.install(t, cfg)
		copied := request(cfg, material, store.MigrationsFS, "migrations/sqlite", newRoot(t), upgradegate.Boot)
		copied.AllowMigrations = false
		boot(t, copied)
	})
}

func TestPrepareTemplateRefusals(t *testing.T) {
	// The subtests call PrepareTemplate on their own goroutines, where its skip would
	// end only that goroutine and read as a missing refusal; skip the whole test here.
	SkipSQLiteUnderRace(t)
	t.Run("existing database", func(t *testing.T) {
		cfg := templateConfig(t, "existing.db")
		if err := os.WriteFile(cfg.Path, []byte("populated"), 0600); err != nil {
			t.Fatal(err)
		}
		root := newRoot(t)
		if message := fatalOf(&fatalRecorder{TB: t}, func(tb testing.TB) { _, _ = PrepareTemplate(tb, cfg, store.MigrationsFS, "migrations/sqlite", root) }); !strings.Contains(message, "file exists") {
			t.Fatalf("template did not refuse an existing database: %q", message)
		}
		if raw, _ := os.ReadFile(cfg.Path); string(raw) != "populated" {
			t.Fatal("existing database was modified")
		}
	})
	t.Run("second copy in one test", func(t *testing.T) {
		recorder := &fatalRecorder{TB: t}
		first, second, root := templateConfig(t, "first.db"), templateConfig(t, "second.db"), newRoot(t)
		if message := fatalOf(recorder, func(tb testing.TB) { _, _ = PrepareTemplate(tb, first, store.MigrationsFS, "migrations/sqlite", root) }); message != "" {
			t.Fatalf("first copy: %s", message)
		}
		if message := fatalOf(recorder, func(tb testing.TB) { _, _ = PrepareTemplate(tb, second, store.MigrationsFS, "migrations/sqlite", root) }); !strings.Contains(message, "share one instance ID") {
			t.Fatalf("template did not refuse a second copy of one instance: %q", message)
		}
	})
}

// fatalOf runs fn on its own goroutine and returns the message of the Fatal
// that stopped it, or "" when fn returned normally.
func fatalOf(recorder *fatalRecorder, fn func(testing.TB)) string {
	recorder.message = ""
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(recorder)
	}()
	<-done
	return recorder.message
}

type fatalRecorder struct {
	testing.TB
	message string
}

func (r *fatalRecorder) Fatal(args ...any) {
	r.message = fmt.Sprint(args...)
	runtime.Goexit()
}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}
