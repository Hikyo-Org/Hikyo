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
	"net/url"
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
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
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
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	name := fmt.Sprintf("hikyo_snapshot_%x", mathrand.Uint64())
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		t.Fatal(err)
	}
	defer func() {
		// DROP DATABASE forces an immediate checkpoint; under a loaded CI
		// runner its fsync alone took about 5 s (#694). Bound the drop far
		// above that so cleanup fails only when the server is truly stuck.
		cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP DATABASE "+ident+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	}()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Database = name
	targetURL, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	targetURL.Path = "/" + name
	// pgx lets a dbname or database query option override the path.
	query := targetURL.Query()
	query.Del("dbname")
	query.Del("database")
	targetURL.RawQuery = query.Encode()
	targetConfig := Config{Engine: EnginePostgres, DSN: targetURL.String()}
	// The fixture replaces the database with a template clone, which no other
	// session may hold open, so the writer connects only afterwards.
	admitted, err := admittedStoreFixture(t, targetConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer admitted.Close()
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
	tx, err := beginPostgresExportSnapshot(t.Context(), conn, func(pgx.Tx) error { return setupErr })
	if !errors.Is(err, setupErr) || tx != nil {
		t.Fatalf("tx=%v err=%v, want the setup error and no transaction", tx, err)
	}
	if status := conn.Conn().PgConn().TxStatus(); status != 'I' {
		t.Fatalf("connection tx status = %q, want idle 'I' (rolled back)", status)
	}
}
