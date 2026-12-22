package testfixture

import (
	"context"
	"errors"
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

func postgresFixtureDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("HIKYO_TEST_POSTGRES_DSN")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI run without HIKYO_TEST_POSTGRES_DSN")
		}
		t.Skip("HIKYO_TEST_POSTGRES_DSN not set")
	}
	return dsn
}

// createDatabase creates a database named name and drops it on cleanup.
func createDatabase(t *testing.T, dsn, name string) {
	t.Helper()
	conn, err := maintenance(t.Context(), dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := conn.Exec(t.Context(), "CREATE DATABASE "+ident); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
}

// emptyPostgresDatabase creates a uniquely named empty database the way the
// package helpers do, and drops it on cleanup.
func emptyPostgresDatabase(t *testing.T) upgrade.Config {
	t.Helper()
	dsn := postgresFixtureDSN(t)
	name := fmt.Sprintf("hikyo_fixture_%x", rand.Uint64())
	createDatabase(t, dsn, name)
	target, err := postgresDSN(dsn, name)
	if err != nil {
		t.Fatal(err)
	}
	return upgrade.Config{Engine: releaseidentity.Postgres, DSN: target}
}

// Each clone gets its own root, writes stay in their clone, an admission opens
// no unbooted database, and the template stays closed to connections.
func TestPrepareTemplatePostgresClonesAreIndependent(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			cfg := emptyPostgresDatabase(t)
			admission := PrepareTemplate(t, cfg, store.MigrationsFS, "migrations/postgres", newRoot(t))
			db, err := store.Open(t.Context(), store.Config{Engine: store.EnginePostgres, DSN: cfg.DSN}, admission)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var principals int
			if err := db.PG().QueryRow(t.Context(), `SELECT count(*) FROM principals WHERE id='template_private'`).Scan(&principals); err != nil || principals != 0 {
				t.Fatalf("clone observed another clone's writes: count=%d err=%v", principals, err)
			}
			if _, err := db.PG().Exec(t.Context(), `INSERT INTO principals (id,kind,created_at) VALUES ('template_private','human','2026-12-22T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			// An admission never opens a database the gate did not boot. Unlike SQLite,
			// it does open another booted clone of the same template: PostgreSQL
			// admission binds no database identity, so the one-copy-per-test guard is
			// what keeps a test to its own clone.
			unbooted := emptyPostgresDatabase(t)
			if wrong, err := store.Open(t.Context(), store.Config{Engine: store.EnginePostgres, DSN: unbooted.DSN}, admission); err == nil {
				_ = wrong.Close()
				t.Fatal("admission opened a database the gate never booted")
			}
			template, err := schemaFor(cfg, store.MigrationsFS, "migrations/postgres")
			if err != nil {
				t.Fatal(err)
			}
			conn, err := maintenance(t.Context(), cfg.DSN, "")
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
	for name, populate := range map[string]string{
		"function":     "CREATE FUNCTION populated() RETURNS int LANGUAGE sql AS 'SELECT 1'",
		"large object": "SELECT lo_from_bytea(0, decode('01', 'hex'))",
	} {
		t.Run(name, func(t *testing.T) {
			cfg := emptyPostgresDatabase(t)
			conn, err := pgx.Connect(t.Context(), cfg.DSN)
			if err != nil {
				t.Fatal(err)
			}
			_, err = conn.Exec(t.Context(), populate)
			if closeErr := conn.Close(t.Context()); err != nil || closeErr != nil {
				t.Fatalf("populate: %v; close: %v", err, closeErr)
			}
			if message := fatalOf(&fatalRecorder{TB: t}, func(tb testing.TB) {
				PrepareTemplate(tb, cfg, store.MigrationsFS, "migrations/postgres", newRoot(t))
			}); !strings.Contains(message, "already holds objects") {
				t.Fatalf("template did not refuse a populated database: %q", message)
			}
			kept, err := pgx.Connect(t.Context(), cfg.DSN)
			if err != nil {
				t.Fatalf("populated database was dropped: %v", err)
			}
			_ = kept.Close(t.Context())
		})
	}
}

// A dbname or database query option would otherwise override the database the
// rewritten DSN names.
func TestPostgresDSNOverridesTheQueryDatabase(t *testing.T) {
	rewritten, err := postgresDSN("postgres://u@h/caller?dbname=caller&database=caller&sslmode=disable", "other")
	if err != nil {
		t.Fatal(err)
	}
	if name, err := postgresDatabase(rewritten); err != nil || name != "other" {
		t.Fatalf("rewritten DSN %q selects %q (%v), want other", rewritten, name, err)
	}
	if name, err := postgresDatabase("postgres://u@h/path?dbname=query"); err != nil || name != "query" {
		t.Fatalf("effective database = %q (%v), want the query option's", name, err)
	}
}

// A build drops this role's marked templates without an owner session, keeps
// templates whose owner session is open, and never drops an unmarked database
// that only shares the prefix.
func TestBuildPostgresTemplateDropsOnlyTemplatesWithoutAnOwner(t *testing.T) {
	dsn := postgresFixtureDSN(t)
	stale := fmt.Sprintf("%sstale%x", postgresTemplatePrefix, rand.Uint64())
	live := fmt.Sprintf("%slive%x", postgresTemplatePrefix, rand.Uint64())
	// As in the builder, the owner session exists before its template, so a
	// parallel build never sees the live template without one.
	owner, err := maintenance(t.Context(), dsn, live)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(context.Background()) }()
	unmarked := fmt.Sprintf("%sunmarked%x", postgresTemplatePrefix, rand.Uint64())
	createDatabase(t, dsn, stale)
	createDatabase(t, dsn, live)
	createDatabase(t, dsn, unmarked)
	for _, name := range []string{stale, live} {
		if _, err := owner.Exec(t.Context(), "COMMENT ON DATABASE "+pgx.Identifier{name}.Sanitize()+" IS "+quoteLiteral(postgresTemplateMark)); err != nil {
			t.Fatal(err)
		}
	}
	built, err := buildPostgresTemplate(t.Context(), dsn, func(upgrade.Config) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn, err := maintenance(context.Background(), dsn, "")
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close(context.Background()) }()
		if _, err := conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{built}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	exists := func(name string) bool {
		var found bool
		if err := owner.QueryRow(t.Context(), "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname=$1)", name).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if exists(stale) {
		t.Fatal("a template without an owner session survived the build")
	}
	if !exists(live) || !exists(built) {
		t.Fatal("the build dropped a template whose owner session is open")
	}
	if !exists(unmarked) {
		t.Fatal("the build dropped a database that only shares the template prefix")
	}
}

// A build that fails after creating its template drops the template again, so
// a failure never leaves an unmarked or ownerless database behind.
func TestBuildPostgresTemplateDropsItsDatabaseOnFailure(t *testing.T) {
	dsn := postgresFixtureDSN(t)
	var created string
	_, err := buildPostgresTemplate(t.Context(), dsn, func(cfg upgrade.Config) error {
		created = cfg.DSN
		return errors.New("injected migration failure")
	})
	if err == nil || !strings.Contains(err.Error(), "injected migration failure") {
		t.Fatalf("build did not report the migration failure: %v", err)
	}
	name, err := postgresDatabase(created)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := maintenance(t.Context(), dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var found bool
	if err := conn.QueryRow(t.Context(), "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname=$1)", name).Scan(&found); err != nil || found {
		t.Fatalf("failed build left its template %q behind: found=%t err=%v", name, found, err)
	}
}
