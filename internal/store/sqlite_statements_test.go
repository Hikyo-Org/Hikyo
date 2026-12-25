package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// idleStatement returns the statement the connection keeps for query, or nil.
func idleStatement(t *testing.T, conn *sql.Conn, query string) sqliteNativeStatement {
	t.Helper()
	var statement sqliteNativeStatement
	if err := conn.Raw(func(raw any) error {
		statement = raw.(*sqliteStatementConn).idle[query]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return statement
}

func openStatementConn(t *testing.T) *sql.Conn {
	t.Helper()
	db, err := sql.Open(cachedSQLiteDriver, SQLiteDSN(filepath.Join(t.TempDir(), "statements.db")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(t.Context(), "CREATE TABLE items(id INTEGER PRIMARY KEY, name TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestSQLiteStatementsAreReusedAcrossTransactions(t *testing.T) {
	t.Parallel()
	conn := openStatementConn(t)
	const insert, read = "INSERT INTO items(id, name) VALUES(?, ?)", "SELECT name FROM items WHERE id = ?"
	var kept sqliteNativeStatement
	for id := range 3 {
		transaction, err := conn.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := transaction.ExecContext(t.Context(), insert, id, fmt.Sprint("item-", id)); err != nil {
			t.Fatal(err)
		}
		if err := transaction.Commit(); err != nil {
			t.Fatal(err)
		}
		var name string
		if err := conn.QueryRowContext(t.Context(), read, id).Scan(&name); err != nil || name != fmt.Sprint("item-", id) {
			t.Fatalf("read %d = %q, %v", id, name, err)
		}
		statement := idleStatement(t, conn, insert)
		if statement == nil || kept != nil && statement != kept {
			t.Fatal("the insert was prepared again")
		}
		kept = statement
	}

	// A failed statement is dropped, and the next use starts clean.
	if _, err := conn.ExecContext(t.Context(), insert, 0, "duplicate"); err == nil {
		t.Fatal("duplicate id accepted")
	}
	if idleStatement(t, conn, insert) != nil {
		t.Fatal("a failed statement was kept")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := conn.ExecContext(canceled, insert, 3, "canceled"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled insert: %v", err)
	}
	if _, err := conn.ExecContext(t.Context(), insert, 3, "item-3"); err != nil {
		t.Fatal(err)
	}

	// SQLite prepares a kept statement again after a schema change.
	if _, err := conn.ExecContext(t.Context(), "ALTER TABLE items RENAME COLUMN name TO label"); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(t.Context(), read, 1).Scan(new(string)); err == nil {
		t.Fatal("a kept statement survived the removal of its column")
	}
}

func TestSQLiteOpenRowsDoNotShareTheirStatement(t *testing.T) {
	t.Parallel()
	conn := openStatementConn(t)
	if _, err := conn.ExecContext(t.Context(), "INSERT INTO items(id, name) VALUES(1, 'a'), (2, 'b'), (3, 'c')"); err != nil {
		t.Fatal(err)
	}
	const read = "SELECT id FROM items WHERE id >= ? ORDER BY id"
	ids := func(from int, inner func()) (got []int) {
		rows, err := conn.QueryContext(t.Context(), read, from)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		if idleStatement(t, conn, read) != nil {
			t.Fatal("a running statement is still offered for reuse")
		}
		for rows.Next() {
			var id int
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			got = append(got, id)
			inner()
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	for range 2 {
		outer := ids(1, func() {
			if nested := fmt.Sprint(ids(2, func() {})); nested != "[2 3]" {
				t.Fatalf("nested rows = %s", nested)
			}
		})
		if fmt.Sprint(outer) != "[1 2 3]" {
			t.Fatalf("outer rows = %v", outer)
		}
	}
}

func TestSQLiteKeepsABoundedNumberOfStatements(t *testing.T) {
	t.Parallel()
	conn := openStatementConn(t)
	for i := range sqliteStatementsPerConnection + 10 {
		if err := conn.QueryRowContext(t.Context(), fmt.Sprintf("SELECT %d", i)).Scan(new(int)); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Raw(func(raw any) error {
		if got := len(raw.(*sqliteStatementConn).idle); got != sqliteStatementsPerConnection {
			return fmt.Errorf("%d idle statements, want %d", got, sqliteStatementsPerConnection)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// queryRecorder keeps the generated SQL so the test can explain it.
type queryRecorder struct {
	*sql.DB
	queries []string
}

func (r *queryRecorder) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	r.queries = append(r.queries, query)
	return r.DB.QueryRowContext(ctx, query, args...)
}

func (r *queryRecorder) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	r.queries = append(r.queries, query)
	return r.DB.QueryContext(ctx, query, args...)
}

func (r *queryRecorder) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	r.queries = append(r.queries, query)
	return r.DB.ExecContext(ctx, query, args...)
}

// SQLite reads all of `x IN (SELECT id FROM principals ...)` before it looks at
// one account, so these lookups must stay correlated. The pin state must start
// from the pin, not from every snapshot.
func TestSQLiteLookupsDoNotScanPrincipalsOrSnapshots(t *testing.T) {
	t.Parallel()
	db, err := admittedStoreFixture(t, ownedAdmissionConfig(t, EngineSQLite))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	recorder := &queryRecorder{DB: db.sqRead}
	q := sqlitegen.New(recorder)
	ctx := t.Context()
	_, _ = q.GetAccountByUsername(ctx, "x")
	_, _ = q.GetAccountByID(ctx, "x")
	_, _ = q.ListAccountPrincipals(ctx, "[]")
	_, _ = q.GetAccountByPrincipal(ctx, "x")
	_, _ = q.GetAccountByEmail(ctx, sql.NullString{String: "x", Valid: true})
	_, _ = q.GetAccountByWebAuthnUserHandle(ctx, []byte("x"))
	_, _ = q.GetAccountForRecovery(ctx, sqlitegen.GetAccountForRecoveryParams{AccountID: "x"})
	_, _ = q.ListManageMembersHoldersForOrg(ctx, sql.NullString{String: "x", Valid: true})
	_, _ = q.ListManageMembersHoldersAtInstance(ctx)
	_, _ = q.ClearPersonalSuspensionForOwner(ctx, "x")
	_, _ = q.WorkloadPinState(ctx, sqlitegen.WorkloadPinStateParams{WorkloadPrincipalID: "x", EnvironmentID: "x"})
	_, _ = q.CountProjectKeysInUse(ctx)
	_, _ = q.ListTier3KeysInUse(ctx)
	if len(recorder.queries) != 13 {
		t.Fatalf("recorded %d queries, want 13", len(recorder.queries))
	}
	for _, query := range recorder.queries {
		rows, err := db.sqRead.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, make([]any, strings.Count(query, "?"))...)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(detail, "SCAN principals") || strings.HasPrefix(detail, "SCAN latest") {
				t.Errorf("%s\nplan: %s", query, detail)
			}
			// Project keys are looked up by project.
			if strings.HasPrefix(detail, "SCAN k") || strings.HasPrefix(detail, "SEARCH k ") && !strings.Contains(detail, "project_id=?") {
				t.Errorf("%s\nplan does not look project keys up by project: %s", query, detail)
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
	}
}
