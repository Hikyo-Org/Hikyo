package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenSQLiteCapsConnectionPools(t *testing.T) {
	t.Parallel()
	db, err := admittedStoreFixture(t, Config{Engine: EngineSQLite, Path: filepath.Join(t.TempDir(), "pool.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if got := db.SQLiteWrite().Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("write pool maximum = %d, want 1", got)
	}
	if got := db.SQLiteRead().Stats().MaxOpenConnections; got != 4 {
		t.Fatalf("read pool maximum = %d, want 4", got)
	}
	if got := db.ConnectionPoolLimits(); got != (ConnectionPoolLimits{Primary: 1, ReadOnly: 4}) {
		t.Fatalf("ConnectionPoolLimits() = %+v, want primary 1 and read-only 4", got)
	}
}

func TestOpenSQLiteKeepsEveryReaderAndItsStatements(t *testing.T) {
	t.Parallel()
	db, err := admittedStoreFixture(t, Config{Engine: EngineSQLite, Path: filepath.Join(t.TempDir(), "pool.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, pool := range []*sql.DB{db.SQLiteWrite(), db.SQLiteRead()} {
		limit := pool.Stats().MaxOpenConnections
		var conns []*sql.Conn
		for range limit {
			conn, err := pool.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			conns = append(conns, conn)
			if err := conn.Raw(func(raw any) error {
				if _, ok := raw.(*sqliteStatementConn); !ok {
					return fmt.Errorf("connection %T does not keep its statements", raw)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		for _, conn := range conns {
			if err := conn.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if got := pool.Stats().Idle; got != limit {
			t.Fatalf("idle connections = %d, want %d", got, limit)
		}
	}
}

func TestOpenPostgresRejectsNegativePoolMaximum(t *testing.T) {
	t.Parallel()
	_, err := openConfigured(t.Context(), Config{
		Engine:          EnginePostgres,
		DSN:             "postgres://u:p@localhost/hikyo",
		PostgresPoolMax: -1,
	})
	if err == nil || !strings.Contains(err.Error(), "pool maximum must be positive") {
		t.Fatalf("Open() error = %v, want pool maximum refusal", err)
	}
}
