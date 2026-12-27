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

// databaseOf is the database pgx connects to for dsn.
func databaseOf(t *testing.T, dsn string) string {
	t.Helper()
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	return config.Database
}

func databaseExists(t *testing.T, dsn, name string) bool {
	t.Helper()
	conn, err := maintenance(t.Context(), dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var found bool
	if err := conn.QueryRow(t.Context(), "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname=$1)", name).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

func databaseComment(t *testing.T, dsn, name string) string {
	t.Helper()
	conn, err := maintenance(t.Context(), dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var comment string
	if err := conn.QueryRow(t.Context(), "SELECT COALESCE(shobj_description(oid, 'pg_database'), '') FROM pg_database WHERE datname=$1", name).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	return comment
}

func postgresServerConfig(t *testing.T) upgrade.Config {
	t.Helper()
	return upgrade.Config{Engine: releaseidentity.Postgres, DSN: postgresFixtureDSN(t)}
}

// Two clones live at once, each with its own root: writes stay in their clone,
// an admission refuses a clone the gate never booted, and the template stays
// closed to connections.
func TestPrepareTemplatePostgresClonesAreIndependent(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel() // concurrent clones of one template
			server := postgresServerConfig(t)
			admission, cfg := PrepareTemplate(t, server, store.MigrationsFS, "migrations/postgres", newRoot(t))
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
			template, err := schemaFor(server, store.MigrationsFS, "migrations/postgres")
			if err != nil {
				t.Fatal(err)
			}
			conn, err := maintenance(t.Context(), server.DSN, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close(context.Background()) }) // after the drop below
			// An admission never opens a database the gate did not boot, even one with
			// the full schema: an unbooted clone of the template. It would open another
			// booted clone, because PostgreSQL admission binds no database identity;
			// the one-copy-per-test guard keeps a test to its own clone.
			unbooted := fmt.Sprintf("hikyo_unbooted_%x", rand.Uint64())
			ident := pgx.Identifier{unbooted}.Sanitize()
			if _, err := conn.Exec(t.Context(), "CREATE DATABASE "+ident+" TEMPLATE "+pgx.Identifier{template.postgres}.Sanitize()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)"); err != nil {
					t.Error(err)
				}
			})
			unbootedDSN, err := postgresDSN(server.DSN, unbooted)
			if err != nil {
				t.Fatal(err)
			}
			if wrong, err := store.Open(t.Context(), store.Config{Engine: store.EnginePostgres, DSN: unbootedDSN}, admission); err == nil {
				_ = wrong.Close()
				t.Fatal("admission opened a database the gate never booted")
			}
			var allowed bool
			if err := conn.QueryRow(t.Context(), "SELECT datallowconn FROM pg_database WHERE datname=$1", template.postgres).Scan(&allowed); err != nil || allowed {
				t.Fatalf("template accepts connections: allowed=%t err=%v", allowed, err)
			}
		})
	}
}

// The fixture owns its database: it exists while the test runs, is named by the
// returned config alone, and is dropped when the test ends.
func TestPrepareTemplatePostgresOwnsAndDropsItsDatabase(t *testing.T) {
	server := postgresServerConfig(t)
	var name string
	t.Run("test", func(t *testing.T) {
		_, cfg := PrepareTemplate(t, server, store.MigrationsFS, "migrations/postgres", newRoot(t))
		name = databaseOf(t, cfg.DSN)
		if !strings.HasPrefix(name, postgresFixturePrefix) || name == databaseOf(t, server.DSN) {
			t.Fatalf("fixture database %q is not its own", name)
		}
		if !databaseExists(t, server.DSN, name) {
			t.Fatalf("fixture database %q does not exist during the test", name)
		}
		if got := databaseComment(t, server.DSN, name); !strings.HasPrefix(got, postgresFixtureMark+postgresTemplatePrefix) {
			t.Fatalf("fixture database %q carries %q, not its template's mark", name, got)
		}
	})
	if name == "" || databaseExists(t, server.DSN, name) {
		t.Fatalf("fixture database %q survived its test", name)
	}
}

// A database the caller made on the same server, even one the input DSN names,
// is never replaced, reset or dropped.
func TestPrepareTemplatePostgresLeavesACallerDatabaseAlone(t *testing.T) {
	server := postgresServerConfig(t)
	owned := fmt.Sprintf("hikyo_caller_%x", rand.Uint64())
	createDatabase(t, server.DSN, owned)
	ownedDSN, err := postgresDSN(server.DSN, owned)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := pgx.Connect(t.Context(), ownedDSN)
	if err != nil {
		t.Fatal(err)
	}
	_, err = seed.Exec(t.Context(), "CREATE TABLE caller_rows (id int); INSERT INTO caller_rows VALUES (1)")
	if closeErr := seed.Close(t.Context()); err != nil || closeErr != nil {
		t.Fatalf("seed: %v; close: %v", err, closeErr)
	}
	// The input DSN names the caller's database; the fixture must ignore it, during
	// the test and in the cleanup that drops its own database afterwards.
	t.Run("fixture", func(t *testing.T) {
		_, cfg := PrepareTemplate(t, upgrade.Config{Engine: releaseidentity.Postgres, DSN: ownedDSN}, store.MigrationsFS, "migrations/postgres", newRoot(t))
		if databaseOf(t, cfg.DSN) == owned {
			t.Fatal("fixture returned the caller's database")
		}
	})
	kept, err := pgx.Connect(t.Context(), ownedDSN)
	if err != nil {
		t.Fatalf("caller database is gone: %v", err)
	}
	defer func() { _ = kept.Close(context.Background()) }()
	var rows int
	if err := kept.QueryRow(t.Context(), "SELECT count(*) FROM caller_rows").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("caller database changed: rows=%d err=%v", rows, err)
	}
}

// A dbname or database query option would otherwise override the database the
// rewritten DSN names, and a re-encoded query would turn %20 into +, which pgx
// does not decode back to a space.
func TestPostgresDSNOverridesTheQueryDatabase(t *testing.T) {
	rewritten, err := postgresDSN("postgres://u@h/caller?dbname=caller&options=-c%20search_path%3Dpublic&database=caller&sslmode=disable", "other")
	if err != nil {
		t.Fatal(err)
	}
	config, err := pgx.ParseConfig(rewritten)
	if err != nil {
		t.Fatal(err)
	}
	if config.Database != "other" || config.RuntimeParams["options"] != "-c search_path=public" {
		t.Fatalf("rewritten DSN %q selects %q with options %q", rewritten, config.Database, config.RuntimeParams["options"])
	}
	if !strings.Contains(rewritten, "options=-c%20search_path%3Dpublic") || strings.Contains(rewritten, "+") {
		t.Fatalf("rewritten DSN %q re-encoded its query", rewritten)
	}
	if config, err := pgx.ParseConfig("postgres://u@h/path?dbname=query"); err != nil || config.Database != "query" {
		t.Fatalf("effective database = %q (%v), want the query option's", config.Database, err)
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
	// Fixtures: of a template whose owner ended (one of them in use), of a live
	// template, and one with only the prefix.
	mark := func(name, template string) {
		if _, err := owner.Exec(t.Context(), "COMMENT ON DATABASE "+pgx.Identifier{name}.Sanitize()+" IS "+quoteLiteral(postgresFixtureMark+template)); err != nil {
			t.Fatal(err)
		}
	}
	fixture := func(kind, template string) string {
		name := fmt.Sprintf("%s%s%x", postgresFixturePrefix, kind, rand.Uint64())
		createDatabase(t, dsn, name)
		if template != "" {
			mark(name, template)
		}
		return name
	}
	orphan, held, plain := fixture("orphan", stale), fixture("held", live), fixture("plain", "")
	busy := fixture("busy", "")
	busyDSN, err := postgresDSN(dsn, busy)
	if err != nil {
		t.Fatal(err)
	}
	user, err := pgx.Connect(t.Context(), busyDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = user.Close(context.Background()) }()
	mark(busy, stale) // marked once in use, so no parallel build sees it unused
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
	// A parallel package's build may reap the orphan first; it is gone either way.
	if exists(orphan) {
		t.Fatal("a fixture of a template without an owner session survived the build")
	}
	if !exists(held) || !exists(busy) || !exists(plain) {
		t.Fatal("the build dropped a fixture that is held, in use or unmarked")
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
	if name := databaseOf(t, created); databaseExists(t, dsn, name) {
		t.Fatalf("failed build left its template %q behind", name)
	}
}
