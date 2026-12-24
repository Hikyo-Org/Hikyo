package store

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestPostgresSerializedAdmissionHoldsLockUntilSettlement(t *testing.T) {
	t.Parallel()
	for _, commit := range []bool{false, true} {
		t.Run(fmt.Sprintf("commit=%t", commit), func(t *testing.T) {
			db, err := admittedStoreFixture(t, ownedAdmissionConfig(t, EnginePostgres))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			const namespace, key int32 = 1464159830, 619
			tx, err := db.BeginPostgresSerialized(t.Context(), namespace, key)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			observer, err := db.pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer observer.Release()
			var held bool
			if err := observer.QueryRow(t.Context(), "SELECT pg_try_advisory_lock($1,$2)", namespace, key).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held {
				_, _ = observer.Exec(t.Context(), "SELECT pg_advisory_unlock($1,$2)", namespace, key)
				t.Fatal("serialized admission released its session lock before settlement")
			}
			if commit {
				err = tx.Commit(t.Context())
			} else {
				err = tx.Rollback(t.Context())
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := observer.QueryRow(t.Context(), "SELECT pg_try_advisory_lock($1,$2)", namespace, key).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if !held {
				t.Fatal("serialized admission kept its session lock after settlement")
			}
			if _, err := observer.Exec(t.Context(), "SELECT pg_advisory_unlock($1,$2)", namespace, key); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// BEGIN and the fence lock are one command. When only the lock fails, the owner
// must get its connection back outside a transaction, or it cannot unlock.
func TestPostgresSerializedAdmissionRecoversFromFailedFenceLock(t *testing.T) {
	t.Parallel()
	db, err := admittedStoreFixture(t, ownedAdmissionConfig(t, EnginePostgres))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	fence, err := db.PG().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fence.Rollback(t.Context()) }()
	name := pgx.Identifier{fence.Conn().Config().Database}.Sanitize()
	if _, err := db.PG().Exec(t.Context(), "ALTER DATABASE "+name+" SET lock_timeout='100ms'"); err != nil {
		t.Fatal(err)
	}
	if _, err := fence.Exec(t.Context(), "LOCK TABLE upgrade_control IN EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	db.PG().Reset() // New connections read the setting.
	const namespace, key int32 = 1464159830, 2175
	_, err = db.BeginPostgresSerialized(t.Context(), namespace, key)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "55P03" {
		t.Fatalf("admission behind the fence: %v, want a lock timeout", err)
	}
	if err.Error() != refused.Error() {
		t.Fatalf("the serialization lock was not released on its own connection: %v", err)
	}
	if err := fence.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginPostgresSerialized(t.Context(), namespace, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
}
