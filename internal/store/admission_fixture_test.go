package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store/rowsec"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

// Fixtures connect as the table owner, which row-level security does not bind. A
// statement that forgets its org would pass here and fail on a server with
// HIKYO_DB_RUNTIME, so this package's tests treat it as an error.
func init() { rowsec.Strict.Store(true) }

// admittedStoreFixture is admittedStoreFixtureConfig for callers that never
// reach the database again: SQLite, or a PostgreSQL store used only through db.
func admittedStoreFixture(t testing.TB, cfg Config) (*DB, error) {
	t.Helper()
	db, _, err := admittedStoreFixtureConfig(t, cfg)
	return db, err
}

// admittedStoreFixtureConfig opens cfg through the template fixture and
// returns the config that reaches the opened database. On PostgreSQL cfg.DSN
// names only the server: the fixture makes and drops its own database, and a
// caller that reconnects uses the returned DSN.
func admittedStoreFixtureConfig(t testing.TB, cfg Config) (*DB, Config, error) {
	t.Helper()
	root, err := crypto.GenerateRootKey()
	if err != nil {
		return nil, cfg, err
	}
	admission, gated := gatefixture.PrepareTemplate(t, upgrade.Config{Engine: releaseidentity.Engine(cfg.Engine), Path: cfg.Path, DSN: cfg.DSN}, MigrationsFS, "migrations/"+string(cfg.Engine), root)
	cfg.DSN = gated.DSN
	db, err := Open(t.Context(), cfg, admission)
	return db, cfg, err
}

// TracePostgres opens db's admission on a second pool that reports to tracer.
func TracePostgres(t testing.TB, db *DB, tracer pgx.QueryTracer) *DB {
	t.Helper()
	cfg := db.PG().Config()
	cfg.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &DB{engine: EnginePostgres, pool: newPostgresPool(pool, cfg.MaxConns), admission: db.admission}
}
