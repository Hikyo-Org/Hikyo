package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
)

func raiseWebhookProtocolFloor(t *testing.T, runtime *AdapterRuntime, origin string, protocol int) error {
	t.Helper()
	return runtime.transaction(t.Context(), func(tx adapterDBTX) error {
		return tx.adapterRuntimeQueries().adapterWorkerRaiseWebhookProtocolFloor(t.Context(), adapter.ProtocolFloor{Origin: origin, Protocol: protocol})
	})
}

// A floor only rises, per origin. A replica with an older registry can still finish a
// delivery after another one raised it.
func TestWebhookProtocolFloorOnlyRises(t *testing.T) {
	t.Parallel()
	const a, b, c = "https://a.example", "https://b.example", "https://c.example"
	for _, engine := range []Engine{EngineSQLite, EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			t.Parallel()
			db, _, err := admittedStoreFixtureConfig(t, ownedAdmissionConfig(t, engine))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			runtime := NewAdapterRuntime(db, nil)
			for _, step := range []struct {
				origin   string
				protocol int
				want     []adapter.ProtocolFloor
			}{
				{b, 2, []adapter.ProtocolFloor{{Origin: b, Protocol: 2}}},
				{a, 2, []adapter.ProtocolFloor{{Origin: a, Protocol: 2}, {Origin: b, Protocol: 2}}},
				{a, 3, []adapter.ProtocolFloor{{Origin: a, Protocol: 3}, {Origin: b, Protocol: 2}}},
				{a, 2, []adapter.ProtocolFloor{{Origin: a, Protocol: 3}, {Origin: b, Protocol: 2}}},
				{c, 3, []adapter.ProtocolFloor{{Origin: a, Protocol: 3}, {Origin: b, Protocol: 2}, {Origin: c, Protocol: 3}}},
				// This adds a row, and the older protocol is the newest one then.
				{c, 2, []adapter.ProtocolFloor{{Origin: a, Protocol: 3}, {Origin: b, Protocol: 2}, {Origin: c, Protocol: 3}}},
			} {
				if err := raiseWebhookProtocolFloor(t, runtime, step.origin, step.protocol); err != nil {
					t.Fatal(err)
				}
				if floors, err := runtime.WebhookProtocolFloors(t.Context()); err != nil || !slices.Equal(floors, step.want) {
					t.Fatalf("after protocol %d on %s: floors %+v, %v, want %+v", step.protocol, step.origin, floors, err, step.want)
				}
			}
		})
	}
}

// Every delivery confirms a floor that is mostly there already, and the nodes share its row.
// The runtime mostly makes them take turns, but it skips that lock when the holder hangs.
func TestAnExistingWebhookProtocolFloorIsConfirmedWithoutALock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, _, err := admittedStoreFixtureConfig(t, ownedAdmissionConfig(t, EnginePostgres))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := raiseWebhookProtocolFloor(t, NewAdapterRuntime(db, nil), "https://a.example", 2); err != nil {
		t.Fatal(err)
	}
	var nodes []*PostgresTransaction
	for _, node := range []string{"first", "second"} {
		tx, err := db.BeginPostgres(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
		if err != nil {
			t.Fatal(err)
		}
		// The first transaction stays open while the second one confirms the same floor.
		defer func() { _ = tx.Rollback(ctx) }()
		nodes = append(nodes, tx)
		if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '2s'"); err != nil {
			t.Fatal(err)
		}
		if err := (pgAdapterTx{tx: tx}).adapterRuntimeQueries().adapterWorkerRaiseWebhookProtocolFloor(ctx, adapter.ProtocolFloor{Origin: "https://a.example", Protocol: 2}); err != nil {
			t.Fatalf("the %s node: %v", node, err)
		}
	}
	// A lock, also one that two nodes can share, leaves its transaction in the row.
	var locked bool
	if err := db.PG().QueryRow(ctx, "SELECT xmax::text <> '0' FROM encrypted_webhook_protocol_floors").Scan(&locked); err != nil || locked {
		t.Fatalf("the row is locked: %v, %v", locked, err)
	}
	// Each node also records a first floor. A query that read the table before would make one fail.
	for i, tx := range nodes {
		if err := (pgAdapterTx{tx: tx}).adapterRuntimeQueries().adapterWorkerRaiseWebhookProtocolFloor(ctx, adapter.ProtocolFloor{Origin: fmt.Sprintf("https://node-%d.example", i), Protocol: 2}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tx := range nodes {
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// Two nodes can record the first floor of an origin at the same time.
func TestTwoNodesRecordTheFirstWebhookProtocolFloor(t *testing.T) {
	t.Parallel()
	db, _, err := admittedStoreFixtureConfig(t, ownedAdmissionConfig(t, EnginePostgres))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	first, err := db.BeginPostgres(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	const origin = "https://a.example"
	if err := (pgAdapterTx{tx: first}).adapterRuntimeQueries().adapterWorkerRaiseWebhookProtocolFloor(ctx, adapter.ProtocolFloor{Origin: origin, Protocol: 2}); err != nil {
		t.Fatal(err)
	}
	second := NewAdapterRuntime(db, nil)
	second.skipLockUntil = time.Now().Add(time.Hour)
	done := make(chan error, 1)
	go func() { done <- raiseWebhookProtocolFloor(t, second, origin, 2) }()
	for waiting := 0; waiting == 0; {
		select {
		case err := <-done:
			t.Fatalf("the second node did not wait for the first: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
		if err := db.PG().QueryRow(ctx, "SELECT COUNT(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the second node: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the second node still waits after the first one finished")
	}
	if floors, err := second.WebhookProtocolFloors(ctx); err != nil || !slices.Equal(floors, []adapter.ProtocolFloor{{Origin: origin, Protocol: 2}}) {
		t.Fatalf("floors %+v, %v", floors, err)
	}
}
