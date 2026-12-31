package store

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
)

// A node that hangs with the adapter write lock costs every other node one wait. They
// write without the lock for a minute, and then wait for it again.
func TestAdapterWritesPassAHeldLockForOneMinute(t *testing.T) {
	t.Parallel()
	db, cfg, err := admittedStoreFixtureConfig(t, ownedAdmissionConfig(t, EnginePostgres))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	stuck, err := pgx.Connect(t.Context(), cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stuck.Close(context.Background()) })
	if _, err := stuck.Exec(t.Context(), `SELECT pg_advisory_lock($1::int, 0)`, adapterWriteLock); err != nil {
		t.Fatal(err)
	}
	runtime := NewAdapterRuntime(db, nil)
	// claim reports whether the write waited: only a vain wait moves skipLockUntil.
	claim := func() bool {
		t.Helper()
		before, began := runtime.skipLockUntil, time.Now()
		if _, ok, err := runtime.ClaimDue(t.Context(), "node", began, began.Add(adapter.LeaseTime)); ok || err != nil {
			t.Fatalf("claim beside a held lock: ok=%v err=%v", ok, err)
		}
		if runtime.skipLockUntil.Equal(before) {
			return false
		}
		if earliest := began.Add(2*time.Second + time.Minute); runtime.skipLockUntil.Before(earliest) || runtime.skipLockUntil.After(time.Now().Add(time.Minute)) {
			t.Fatalf("the node passes the lock until %s, want a minute after a wait of 2s from %s", runtime.skipLockUntil, began)
		}
		return true
	}
	if !claim() {
		t.Fatal("the first write did not wait for the lock")
	}
	if claim() {
		t.Fatal("a write waited again within the minute")
	}
	runtime.skipLockUntil = time.Now()
	if !claim() {
		t.Fatal("a write after the minute did not wait for the lock")
	}
}

// Both waits together must leave time to record a result after the attempt deadline.
func TestAdapterWriteWaitsFitTheSettlementWindow(t *testing.T) {
	t.Parallel()
	if waits, window := adapterWriteTurnWait+adapterWriteLockWait, adapter.LeaseTime-adapter.AttemptTimeout; waits >= window {
		t.Fatalf("a write can wait %s for its turn, but a result has only %s to be recorded", waits, window)
	}
}

// Another node holds the lock, a write of this node hangs, and the transaction fails to
// serialize three times: its result is still recorded within the settlement window.
func TestAdapterWriteReplaysShareTheirWaits(t *testing.T) {
	t.Parallel()
	db, cfg, err := admittedStoreFixtureConfig(t, ownedAdmissionConfig(t, EnginePostgres))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	stuck, err := pgx.Connect(t.Context(), cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stuck.Close(context.Background()) })
	if _, err := stuck.Exec(t.Context(), `SELECT pg_advisory_lock($1::int, 0)`, adapterWriteLock); err != nil {
		t.Fatal(err)
	}
	runtime := NewAdapterRuntime(db, nil)
	ctx, cancel := context.WithTimeout(t.Context(), adapter.LeaseTime-adapter.AttemptTimeout)
	defer cancel()
	tries := 0
	if err := runtime.transaction(ctx, func(adapterDBTX) error {
		if tries++; tries == 1 {
			// The next write of this node gets the turn after this try, and hangs.
			go func() { runtime.writing <- struct{}{} }()
		}
		if tries <= len(postgresRetryBackoff) {
			return &pgconn.PgError{Code: "40001"}
		}
		return nil
	}); err != nil || tries != len(postgresRetryBackoff)+1 {
		t.Fatalf("after %d tries: %v", tries, err)
	}
}

// A slow try uses up the waits of its replay, but does not show that another node hangs.
func TestAdapterSlowWriteKeepsTheLock(t *testing.T) {
	t.Parallel()
	db, _, err := admittedStoreFixtureConfig(t, ownedAdmissionConfig(t, EnginePostgres))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	waits := adapterWriteTurnWait + adapterWriteLockWait
	var nodes sync.WaitGroup
	// Without a wait left, a replay takes a free turn only half of the time: one run proves little.
	for range 8 {
		nodes.Go(func() {
			runtime := NewAdapterRuntime(db, nil)
			runtime.skipLockUntil = time.Now().Add(waits) // the slow tries run beside each other
			tries := 0
			err := runtime.transaction(t.Context(), func(adapterDBTX) error {
				if tries++; tries > 1 {
					return nil
				}
				time.Sleep(waits + 100*time.Millisecond)
				return &pgconn.PgError{Code: "40001"}
			})
			if err != nil || tries != 2 || runtime.skipLockUntil.After(time.Now()) {
				t.Errorf("after %d tries the node passes a free lock until %s: %v", tries, runtime.skipLockUntil, err)
			}
		})
	}
	nodes.Wait()
}

// A write that hangs on this node must not keep another attempt from recording its result.
func TestAdapterWritePassesAHangingWriteOfItsNode(t *testing.T) {
	t.Parallel()
	for _, engine := range []Engine{EngineSQLite, EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			t.Parallel()
			db, _, err := admittedStoreFixtureConfig(t, ownedAdmissionConfig(t, engine))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			runtime := NewAdapterRuntime(db, nil)
			runtime.writing <- struct{}{} // the write that hangs
			// Less than the 5 seconds that an attempt has to record its result.
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			now := time.Now()
			if _, ok, err := runtime.ClaimDue(ctx, "node", now, now.Add(adapter.LeaseTime)); ok || err != nil {
				t.Fatalf("write beside a hanging one: ok=%v err=%v", ok, err)
			}
		})
	}
}
