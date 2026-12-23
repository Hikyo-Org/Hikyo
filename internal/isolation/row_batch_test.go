package isolation

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// rowBatchEvents crosses the batch bound, so ordering and rollback hold across
// batches as well as inside one.
func rowBatchEvents(n int) []audit.Event {
	events := make([]audit.Event, n)
	for i := range events {
		events[i] = audit.Event{
			ID: fmt.Sprintf("evt_batch_%04d", i), Type: audit.EventValueSet, SchemaVersion: 1, OccurredAt: time.Now(),
			Actor: audit.Actor{ID: string(custodian)}, Object: audit.Object{Type: "key", ID: keyA1},
			Outcome: audit.OutcomeSuccess, Origin: audit.OriginSystem,
			Payload: audit.Payload{"key_id": keyA1, "name": "SHARED_KEY", "classification": "config"},
		}
	}
	return events
}

func writeAsCustodian(t *testing.T, db *store.DB, fn func(context.Context, store.Repos, authz.Proof) error) error {
	t.Helper()
	return tx.Write(t.Context(), db, func(ctx context.Context, repos store.Repos, az *authz.TxAuthorizer) error {
		proof, err := az.Authorize(ctx, authz.Identity{Principal: custodian}, authz.OpValuePublish, scopeEnv(orgA, prjA1, envA1))
		if err != nil {
			return err
		}
		return fn(ctx, repos, proof)
	})
}

func TestRowBatchKeepsOrder(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		if err := writeAsCustodian(t, db, func(ctx context.Context, repos store.Repos, proof authz.Proof) error {
			return repos.Audit().InsertTenant(ctx, proof, rowBatchEvents(501)...)
		}); err != nil {
			t.Fatal(err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE id LIKE 'evt_batch_%' AND actor_class='human' AND org_id='org_a' AND project_id='prj_a1' AND env_id='env_a1'`); n != 501 {
			t.Fatalf("attributed rows=%d, want 501", n)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM (SELECT id, LAG(id) OVER (ORDER BY seq) AS previous FROM audit_tenant_events WHERE id LIKE 'evt_batch_%') AS ordered WHERE previous >= id`); n != 0 {
			t.Fatalf("%d rows are out of argument order", n)
		}
	})
}

// A refused row in the middle of a batch fails the write, with the error a
// single insert reports, and leaves none of its neighbours behind.
func TestRowBatchFailureRollsBackEveryRow(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		retained := func() int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE id LIKE 'evt_batch_%'`) +
				queryInt(t, db, `SELECT COUNT(*) FROM snapshots WHERE id='snp_batch'`) +
				queryInt(t, db, `SELECT COUNT(*) FROM snapshot_entries WHERE snapshot_id='snp_batch'`)
		}

		err := writeAsCustodian(t, db, func(ctx context.Context, repos store.Repos, proof authz.Proof) error {
			if err := repos.Audit().InsertTenant(ctx, proof, rowBatchEvents(3)...); err != nil {
				return err
			}
			if err := repos.Snapshots().Insert(ctx, proof, store.NewSnapshot{ID: "snp_batch", Revision: 20, SchemaRevision: 1, PublishedBy: string(custodian), PublishedAt: time.Now()}); err != nil {
				return err
			}
			entry := func(id string) store.NewSnapshotEntry {
				return store.NewSnapshotEntry{ID: id, SnapshotID: "snp_batch", KeyID: keyA1, KeyName: "KEY_" + id, Classification: "config", Ciphertext: []byte{1}, ValueEntryID: "val_" + id}
			}
			return repos.Snapshots().InsertEntry(ctx, proof, entry("sne_1"), entry("sne_1"), entry("sne_2"))
		})
		if !errors.Is(err, store.ErrConflict) {
			t.Fatalf("duplicate snapshot entry: %v, want ErrConflict", err)
		}
		if n := retained(); n != 0 {
			t.Fatalf("a failed batch left %d rows", n)
		}

		events := rowBatchEvents(501)
		events[500].ID = events[0].ID // the second batch fails after the first succeeded
		err = writeAsCustodian(t, db, func(ctx context.Context, repos store.Repos, proof authz.Proof) error {
			err := repos.Audit().InsertTenant(ctx, proof, events...)
			if err == nil {
				t.Error("a refused audit row was not reported")
			}
			return err
		})
		if err == nil || retained() != 0 {
			t.Fatalf("a refused audit row: err=%v, retained=%d rows", err, retained())
		}

		// An event the proof does not license stops the write before any SQL.
		events = rowBatchEvents(3)
		events[1].Type = audit.EventOrgCreated
		err = writeAsCustodian(t, db, func(ctx context.Context, repos store.Repos, proof authz.Proof) error {
			return repos.Audit().InsertTenant(ctx, proof, events...)
		})
		if err == nil || retained() != 0 {
			t.Fatalf("an unlicensed audit row: err=%v, retained=%d rows", err, retained())
		}
	})
}

// A serialization failure raised by a row inside a batch reaches the retry
// loop like one raised by a single statement.
func TestPostgresRowBatchSerializationFailureRetries(t *testing.T) {
	db := seededDB(t, openPostgres)
	attempts := 0
	err := writeAsCustodian(t, db, func(ctx context.Context, repos store.Repos, proof authz.Proof) error {
		attempts++
		if attempts == 1 {
			// Commits the middle row after this attempt's snapshot was taken.
			if err := writeAsCustodian(t, db, func(ctx context.Context, repos store.Repos, proof authz.Proof) error {
				return repos.Snapshots().RecordSecretValueOccurrence(ctx, proof, "val_batch_2")
			}); err != nil {
				return err
			}
		}
		return repos.Snapshots().RecordSecretValueOccurrence(ctx, proof, "val_batch_1", "val_batch_2", "val_batch_3")
	})
	if err != nil || attempts != 2 {
		t.Fatalf("attempts=%d err=%v, want a successful second attempt", attempts, err)
	}
	if n := queryInt(t, db, `SELECT COUNT(*) FROM secret_value_occurrences WHERE value_entry_id LIKE 'val_batch_%'`); n != 3 {
		t.Fatalf("occurrences=%d, want 3", n)
	}
}
