package store

import (
	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	mathrand "math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestExportSQLiteManifestUsesArchivedSchemaDuringMigration(t *testing.T) {
	t.Parallel()
	db, err := admittedStoreFixture(t, Config{Engine: EngineSQLite, Path: filepath.Join(t.TempDir(), "source.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var originalVersion int64
	if err := db.sqWrite.QueryRowContext(t.Context(), "SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version").Scan(&originalVersion); err != nil {
		t.Fatal(err)
	}
	nextVersion := originalVersion + 1
	held, err := db.sqWrite.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	before := db.sqWrite.Stats().WaitCount
	var archive bytes.Buffer
	result := make(chan error, 1)
	work := t.TempDir()
	// No budget of its own: Export, restore and the checks below each take seconds
	// under -race on a loaded runner, and a fixed 10 s for all of them expired
	// after both had succeeded. An early Export return is caught through result,
	// and a hang by the package timeout.
	ctx := t.Context()
	go func() { _, err := Export(ctx, db, &archive, work); result <- err }()
	// The only writer connection is held. Once VACUUM waits for it, any old
	// live preflight has completed, but the actual snapshot has not started.
	for db.sqWrite.Stats().WaitCount == before {
		select {
		case err := <-result:
			t.Fatalf("export returned before snapshot barrier: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	if _, err := held.ExecContext(ctx, "INSERT INTO goose_db_version(version_id,is_applied) VALUES(?,true)", nextVersion); err != nil {
		t.Fatal(err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	manifest, err := ReadManifest(bytes.NewReader(archive.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(t.TempDir(), "restored.db")
	if _, err := RestoreSQLite(ctx, bytes.NewReader(archive.Bytes()), restored, nil); err != nil {
		t.Fatal(err)
	}
	copy, err := sql.Open("sqlite", "file:"+restored+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer copy.Close()
	var version int64
	if err := copy.QueryRowContext(ctx, "SELECT max(version_id) FROM goose_db_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != nextVersion || manifest.SchemaVersion != version {
		t.Fatalf("manifest schema %d, archived schema %d; want both %d", manifest.SchemaVersion, version, nextVersion)
	}
}

type schemaChangeTracer struct {
	once   sync.Once
	change func()
}

func (s *schemaChangeTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, snapshotQueryKey{}, data.SQL == "SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version")
}

type snapshotQueryKey struct{}

func (s *schemaChangeTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if match, _ := ctx.Value(snapshotQueryKey{}).(bool); match {
		s.once.Do(s.change)
	}
}

func TestPostgresRestoreSequenceBoundsUseTargetSchemaCatalog(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv("HIKYO_TEST_POSTGRES_DSN")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI requires HIKYO_TEST_POSTGRES_DSN")
		}
		t.Skip("HIKYO_TEST_POSTGRES_DSN not set")
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	schema := fmt.Sprintf("hikyo_sequence_bounds_%x", mathrand.Uint64())
	other := schema + "_other"
	for _, name := range []string{schema, other} {
		if _, err := tx.Exec(t.Context(), "CREATE SCHEMA "+pgx.Identifier{name}.Sanitize()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(t.Context(), "SET LOCAL search_path TO "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "CREATE SEQUENCE "+pgx.Identifier{schema, "archive_counter"}.Sanitize()+" MINVALUE 2 MAXVALUE 42"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "CREATE SEQUENCE "+pgx.Identifier{other, "not_in_target"}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	bounds, err := pgSequenceBounds(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	if len(bounds) != 1 || bounds["archive_counter"] != (pgSequenceBound{min: 2, max: 42}) {
		t.Fatalf("target schema sequence bounds = %+v, want only archive_counter [2,42]", bounds)
	}
}

func TestExportPostgresManifestUsesCopySnapshotDuringMigration(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv("HIKYO_TEST_POSTGRES_DSN")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI requires HIKYO_TEST_POSTGRES_DSN")
		}
		t.Skip("HIKYO_TEST_POSTGRES_DSN not set")
	}
	// No fixed budget across database creation, admission, export and checks:
	// together they outlast one under a loaded runner; the package timeout bounds a hang.
	ctx := t.Context()
	admitted, fixture, err := admittedStoreFixtureConfig(t, Config{Engine: EnginePostgres, DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admitted.Close() }()
	cfg, err := pgxpool.ParseConfig(fixture.DSN)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close(context.Background()) }()
	var originalVersion int64
	if err := writer.QueryRow(ctx, "SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version").Scan(&originalVersion); err != nil {
		t.Fatal(err)
	}
	nextVersion := originalVersion + 1
	var changeErr error
	cfg.ConnConfig.Tracer = &schemaChangeTracer{change: func() {
		_, changeErr = writer.Exec(ctx, "INSERT INTO goose_db_version(version_id,is_applied) VALUES($1,true)", nextVersion)
	}}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := &DB{engine: EnginePostgres, pool: newPostgresPool(pool, pool.Config().MaxConns), admission: admitted.admission}
	var archive bytes.Buffer
	manifest, err := Export(ctx, db, &archive, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if changeErr != nil {
		t.Fatal(changeErr)
	}
	tr := tar.NewReader(bytes.NewReader(archive.Bytes()))
	var payload string
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == pgMemberPrefix+"goose_db_version" {
			b, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			payload = string(b)
		}
	}
	// The schema change commits immediately after the version read. Both the
	// version and COPY must remain on that transaction's original snapshot.
	if manifest.SchemaVersion != originalVersion || !strings.Contains(payload, fmt.Sprintf("\t%d\tt\t", originalVersion)) || strings.Contains(payload, fmt.Sprintf("\t%d\tt\t", nextVersion)) {
		t.Fatalf("manifest=%d COPY=%q; want consistent original schema %d", manifest.SchemaVersion, payload, originalVersion)
	}
	var live int64
	if err := writer.QueryRow(ctx, "SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version").Scan(&live); err != nil {
		t.Fatal(err)
	}
	if live != nextVersion {
		t.Fatalf("concurrent schema change did not commit: %d", live)
	}
}

// beforeSchemaVersion runs strike once, just before an export reads the schema
// version, and counts those reads: one per setup attempt.
type beforeSchemaVersion struct {
	attempts int
	strike   func()
}

func (b *beforeSchemaVersion) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == schemaVersionQuery {
		if b.attempts++; b.attempts == 1 {
			b.strike()
		}
	}
	return ctx
}
func (*beforeSchemaVersion) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The export's SERIALIZABLE snapshot can lose a real conflict while it is set
// up: it sees the first commit, but not the pivot, which ran before that commit
// and writes what the export reads next. The setup must rerun on a fresh
// transaction and archive one consistent snapshot.
func TestExportPostgresRetriesSerializationFailureDuringSetup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, cfg, err := admittedStoreFixtureConfig(t, ownedAdmissionConfig(t, EnginePostgres))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	open := func() pgx.Tx {
		t.Helper()
		conn, err := pgx.Connect(ctx, cfg.DSN)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
	pivot, first := open(), open()
	var next int64
	if err := pivot.QueryRow(ctx, "SELECT (SELECT max(version_id)+1 FROM goose_db_version) + 0*(SELECT count(*) FROM singleton_leases)").Scan(&next); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Exec(ctx, "INSERT INTO singleton_leases(name,owner,fence_token,acquired_at,expires_at) VALUES('conflict','first',1,now(),now())"); err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	tracer := &beforeSchemaVersion{strike: func() {
		if _, err := pivot.Exec(ctx, "INSERT INTO goose_db_version(version_id,is_applied) VALUES($1,true)", next); err != nil {
			t.Error(err)
		}
		if err := pivot.Commit(ctx); err != nil {
			t.Error(err)
		}
	}}
	var archive bytes.Buffer
	manifest, err := Export(ctx, TracePostgres(t, db, tracer), &archive, t.TempDir())
	if err != nil {
		t.Fatalf("export after one serialization failure: %v", err)
	}
	if tracer.attempts != 2 || manifest.SchemaVersion != next {
		t.Fatalf("attempts=%d schema=%d, want 2 and the fresh snapshot's %d", tracer.attempts, manifest.SchemaVersion, next)
	}
}

// A setup failure after BEGIN must return the error (no nil-transaction panic)
// and roll back, leaving the pooled connection outside any transaction.
func TestBeginPostgresExportSnapshotRollsBackOnSetupFailure(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv("HIKYO_TEST_POSTGRES_DSN")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI requires HIKYO_TEST_POSTGRES_DSN")
		}
		t.Skip("HIKYO_TEST_POSTGRES_DSN not set")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	setupErr := errors.New("setup failed")
	tx, err := beginPostgresExportSnapshot(t.Context(), conn.BeginTx, func(pgx.Tx) error { return setupErr })
	if !errors.Is(err, setupErr) || tx != nil {
		t.Fatalf("tx=%v err=%v, want the setup error and no transaction", tx, err)
	}
	if status := conn.Conn().PgConn().TxStatus(); status != 'I' {
		t.Fatalf("connection tx status = %q, want idle 'I' (rolled back)", status)
	}
}
