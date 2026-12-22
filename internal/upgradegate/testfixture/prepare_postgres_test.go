package testfixture

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
)

// emptyPostgresDatabase creates a uniquely named empty database the way the
// package helpers do, and drops it on cleanup.
func emptyPostgresDatabase(t *testing.T) upgrade.Config {
	t.Helper()
	dsn := os.Getenv("HIKYO_TEST_POSTGRES_DSN")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI run without HIKYO_TEST_POSTGRES_DSN")
		}
		t.Skip("HIKYO_TEST_POSTGRES_DSN not set")
	}
	conn, err := maintenance(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("hikyo_fixture_%x", rand.Uint64())
	if _, err := conn.Exec(t.Context(), "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		_ = conn.Close(context.Background())
	})
	target, err := postgresDSN(dsn, name)
	if err != nil {
		t.Fatal(err)
	}
	return upgrade.Config{Engine: releaseidentity.Postgres, DSN: target}
}

// Each clone gets its own root, writes stay in their clone, and the template
// stays closed to sessions after every clone.
func TestPrepareTemplatePostgresClonesAreIndependent(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			cfg := emptyPostgresDatabase(t)
			admission := PrepareTemplate(t, cfg, store.MigrationsFS, "migrations/postgres", newRoot(t))
			db, err := store.Open(t.Context(), store.Config{Engine: store.EnginePostgres, DSN: cfg.DSN}, admission)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var principals int
			if err := db.PG().QueryRow(t.Context(), `SELECT count(*) FROM principals WHERE id='template_private'`).Scan(&principals); err != nil || principals != 0 {
				t.Fatalf("clone observed another clone's writes: count=%d err=%v", principals, err)
			}
			if _, err := db.PG().Exec(t.Context(), `INSERT INTO principals (id,kind,created_at) VALUES ('template_private','human','2026-12-22T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			template, err := schemaFor(cfg, store.MigrationsFS, "migrations/postgres")
			if err != nil {
				t.Fatal(err)
			}
			conn, err := maintenance(t.Context(), cfg.DSN)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close(context.Background()) }()
			var allowed bool
			if err := conn.QueryRow(t.Context(), "SELECT datallowconn FROM pg_database WHERE datname=$1", template.postgres).Scan(&allowed); err != nil || allowed {
				t.Fatalf("template accepts connections: allowed=%t err=%v", allowed, err)
			}
		})
	}
}

func TestPrepareTemplatePostgresRefusesAPopulatedDatabase(t *testing.T) {
	cfg := emptyPostgresDatabase(t)
	conn, err := pgx.Connect(t.Context(), cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(t.Context(), "CREATE TABLE populated (id int)")
	if closeErr := conn.Close(t.Context()); err != nil || closeErr != nil {
		t.Fatalf("populate: %v; close: %v", err, closeErr)
	}
	if message := fatalOf(&fatalRecorder{TB: t}, func(tb testing.TB) {
		PrepareTemplate(tb, cfg, store.MigrationsFS, "migrations/postgres", newRoot(t))
	}); !strings.Contains(message, "already holds relations") {
		t.Fatalf("template did not refuse a populated database: %q", message)
	}
	check, err := pgx.Connect(t.Context(), cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = check.Close(context.Background()) }()
	var kept bool
	if err := check.QueryRow(t.Context(), "SELECT to_regclass('public.populated') IS NOT NULL").Scan(&kept); err != nil || !kept {
		t.Fatalf("populated database was replaced: kept=%t err=%v", kept, err)
	}
}
