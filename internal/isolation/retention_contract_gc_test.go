package isolation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// TestRetentionGCReclaimsParameterContractBytes is the F02 regression: the
// parameter contract is payload-class, charged to the project quota beside
// the entries, so collecting a snapshot must release its contract bytes too
// and leave the empty contract behind.
func TestRetentionGCReclaimsParameterContractBytes(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		actor := service.LocalPrincipal(identAdmin)
		scope := scopeEnv(orgA, prjA1, envA1)
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
		if err := envs.SetParameter(t.Context(), actor, scope, "LABEL", "^é+$", false); err != nil {
			t.Fatal(err)
		}
		// Revision 2 carries the contract; revision 3 makes it collectable
		// under a keep-only-the-newest policy.
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": "${LABEL}"})
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": "postgres://dev-3"})
		contract := queryString(t, db, `SELECT parameter_contract FROM snapshots WHERE environment_id = 'env_a1' AND revision = 2`)
		if !strings.Contains(contract, "é") {
			t.Fatalf("revision 2 contract %q does not carry the declared parameter", contract)
		}
		if raw := queryString(t, db, `SELECT parameter_contract FROM snapshots WHERE environment_id = 'env_a1' AND revision = 1`); raw != "{}" {
			t.Fatalf("revision 1 contract = %q, want the empty contract before any parameter existed", raw)
		}
		collectedEntryBytes := queryInt(t, db, `SELECT COALESCE(SUM(LENGTH(ciphertext)), 0) FROM snapshot_entries
			WHERE environment_id = 'env_a1' AND snapshot_id IN (SELECT id FROM snapshots WHERE environment_id = 'env_a1' AND revision IN (1, 2))`)

		payloadBytes := func() int64 {
			t.Helper()
			var got int64
			if err := tx.Read(t.Context(), db, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
				p, err := az.Authorize(ctx, authz.Identity{Principal: identAdmin}, authz.OpValuePublish, scope)
				if err != nil {
					return err
				}
				got, err = r.Snapshots().PayloadBytesForProject(ctx, p)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return got
		}
		before := payloadBytes()

		retention := &service.Retention{DB: db, Now: func() time.Time { return time.Now().UTC().Add(365 * 24 * time.Hour) }}
		if _, err := retention.SetProject(t.Context(), service.LocalPrincipal(orgAdmin), scopeProject(orgA, prjA1),
			&service.RetentionPolicy{MaxAge: time.Hour, LastRevisions: 1}); err != nil {
			t.Fatalf("set project retention: %v", err)
		}
		collected, err := retention.Sweep(t.Context())
		if err != nil {
			t.Fatalf("retention sweep: %v", err)
		}
		if collected != 2 {
			t.Fatalf("collected = %d, want revisions 1 and 2 of env_a1 (env_prod keeps its only revision)", collected)
		}
		if raw := queryString(t, db, `SELECT parameter_contract FROM snapshots WHERE environment_id = 'env_a1' AND revision = 2`); raw != "{}" {
			t.Fatalf("collected revision 2 contract = %q, want the empty contract", raw)
		}
		if raw := queryString(t, db, `SELECT parameter_contract FROM snapshots WHERE environment_id = 'env_a1' AND revision = 3`); !strings.Contains(raw, "é") {
			t.Fatalf("live revision 3 contract = %q, want it retained as published", raw)
		}
		after := payloadBytes()
		want := before - collectedEntryBytes - int64(len(contract))
		if after != want {
			t.Fatalf("quota after GC = %d, want %d (before %d minus %d entry bytes minus %d contract bytes)",
				after, want, before, collectedEntryBytes, len(contract))
		}
	})
}

// The sweep collects several snapshots of one project in one transaction and
// takes no project lock, while a publish holds that lock and waits for the
// project's storage row. The sweep must be able to go on without needing
// anything the waiting publish holds.
func TestRetentionSweepDoesNotDeadlockWithPublish(t *testing.T) {
	db := seededDB(t, openPostgres) // SQLite runs one writer at a time
	identityFixtures(t, db)
	seedDeliveryCatalogue(t, db)
	for i := range 2 { // after the fixture's own revision, so two become collectable
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": fmt.Sprintf("postgres://dev-%d", i)})
	}
	retention := &service.Retention{DB: db, Now: func() time.Time { return time.Now().UTC().Add(365 * 24 * time.Hour) }}
	if _, err := retention.SetProject(t.Context(), service.LocalPrincipal(orgAdmin), scopeProject(orgA, prjA1),
		&service.RetentionPolicy{MaxAge: time.Hour, LastRevisions: 1}); err != nil {
		t.Fatalf("set project retention: %v", err)
	}
	staged, err := valueSvc(t, db).Set(t.Context(), service.LocalPrincipal(identAdmin), scopeEnv(orgA, prjA1, envA1), "DATABASE_URL", "postgres://dev-new", nil)
	if err != nil {
		t.Fatal(err)
	}
	// waiting names the transaction that waits for a lock, or is empty.
	waiting := func() string {
		return queryString(t, db, `SELECT COALESCE(MIN(pid || ' ' || xact_start), '') FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`)
	}
	published := make(chan error, 1)
	revisions := revisionSvc(t, db)
	marks, publish := 0, ""
	retention.AfterMarkCollected = func(ctx context.Context, _ string) error {
		marks++
		switch marks {
		case 1:
			go func() {
				_, err := revisions.PublishPlanned(t.Context(), service.LocalPrincipal(identAdmin), scopeEnv(orgA, prjA1, envA1), service.PublishRequest{VersionIDs: []string{staged.VersionID}})
				published <- err
			}()
			for publish = waiting(); publish == ""; publish = waiting() {
				select {
				case <-ctx.Done():
					return errors.New("the publish never waited for the sweep")
				case <-time.After(5 * time.Millisecond):
				}
			}
		case 2:
			// A deadlock ends with PostgreSQL killing one side: the publish waits
			// again in a new transaction, or the sweep starts over and marks a
			// third time.
			if now := waiting(); now != publish {
				t.Errorf("the publish waited in transaction %q and then in %q: it was aborted while the sweep marked its second snapshot", publish, now)
			}
		}
		return nil
	}
	collected, err := retention.Sweep(t.Context())
	if err != nil || collected != 2 || marks != 2 {
		t.Errorf("sweep collected %d with %d marks, %v; want 2 and 2", collected, marks, err)
	}
	if marks == 0 {
		t.Fatal("the sweep marked nothing, so no publish ran beside it")
	}
	if err := <-published; err != nil {
		t.Errorf("publish beside the sweep: %v", err)
	}
}

// The sweep and an environment delete both take the project's storage row and
// the environment's snapshots. In opposite orders PostgreSQL ended one of the
// two after its deadlock check (#2207).
func TestRetentionSweepDoesNotDeadlockWithEnvironmentDelete(t *testing.T) {
	for _, tc := range []struct {
		name string
		// deleted is the environment that goes; the sweep reaches envA1 first.
		deleted domain.EnvID
		// noValues leaves only history, so that nothing but the delete's own
		// first read takes the storage row before the snapshot entries.
		noValues bool
		// deleteFirst pauses the delete after its values are gone until the
		// sweep waits for it.
		deleteFirst bool
		// collected is what the sweep collects, with one mark each.
		collected int
	}{
		{name: "no current value", deleted: envA1, noValues: true, collected: 2},
		{name: "sweep in a sibling environment", deleted: "env_a9", noValues: true, collected: 4},
		{name: "current values, delete first", deleted: envA1, deleteFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testSweepBesideEnvironmentDelete(t, tc.deleted, tc.noValues, tc.deleteFirst, tc.collected)
		})
	}
}

func testSweepBesideEnvironmentDelete(t *testing.T, gone domain.EnvID, noValues, deleteFirst bool, want int) {
	db := seededDB(t, openPostgres) // SQLite runs one writer at a time
	identityFixtures(t, db)
	seedDeliveryCatalogue(t, db)
	for i := range 2 { // after the fixture's own revision, so two become collectable
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": fmt.Sprintf("postgres://dev-%d", i)})
	}
	if gone != envA1 {
		// The same history, without current values, in a sibling that the sweep
		// reaches second.
		execRaw(t, db, `INSERT INTO environments (id,org_id,project_id,name,note,created_at,display_order)
			SELECT '`+string(gone)+`',org_id,project_id,'sibling',note,created_at,display_order+10 FROM environments WHERE id = '`+string(envA1)+`'`)
		execRaw(t, db, `INSERT INTO snapshots (id,org_id,project_id,environment_id,revision,schema_revision,published_by,published_at,payload_bytes)
			SELECT 'sib_'||id,org_id,project_id,'`+string(gone)+`',revision,schema_revision,published_by,published_at,payload_bytes FROM snapshots WHERE environment_id = '`+string(envA1)+`'`)
		execRaw(t, db, `INSERT INTO snapshot_entries (id,org_id,project_id,environment_id,snapshot_id,key_id,key_name,classification,ciphertext,value_entry_id)
			SELECT 'sib_'||id,org_id,project_id,'`+string(gone)+`','sib_'||snapshot_id,key_id,key_name,classification,ciphertext,value_entry_id FROM snapshot_entries WHERE environment_id = '`+string(envA1)+`'`)
	}
	if noValues {
		for _, table := range []string{"value_entries", "pending_changes"} {
			execRaw(t, db, "DELETE FROM "+table+" WHERE environment_id = '"+string(gone)+"'")
		}
	}
	retention := &service.Retention{DB: db, Now: func() time.Time { return time.Now().UTC().Add(365 * 24 * time.Hour) }}
	if _, err := retention.SetProject(t.Context(), service.LocalPrincipal(orgAdmin), scopeProject(orgA, prjA1),
		&service.RetentionPolicy{MaxAge: time.Hour, LastRevisions: 1}); err != nil {
		t.Fatalf("set project retention: %v", err)
	}
	envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
	deleted := make(chan error, 1)
	remove := func() {
		go func() {
			deleted <- envs.DeleteConfirming(t.Context(), service.LocalPrincipal(alice), scopeEnv(orgA, prjA1, gone), nil)
		}()
	}
	// waiting names the transaction that waits for a lock, or is empty.
	waiting := func() string {
		return queryString(t, db, `SELECT COALESCE(MIN(pid || ' ' || xact_start), '') FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`)
	}
	await := func(ctx context.Context) (string, error) {
		for {
			if got := waiting(); got != "" {
				return got, nil
			}
			select {
			case <-ctx.Done():
				return "", errors.New("nothing waited for a lock")
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	marks, removal := 0, ""
	if deleteFirst {
		// The delete's history removal waits, with its values gone, until some
		// other transaction waits for it.
		execRaw(t, db, `CREATE SEQUENCE delete_blocked_sweep`)
		execRaw(t, db, `CREATE FUNCTION hold_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			FOR i IN 1..1000 LOOP
				PERFORM pg_stat_clear_snapshot();
				IF EXISTS (SELECT FROM pg_stat_activity WHERE datname = current_database() AND pg_backend_pid() = ANY (pg_blocking_pids(pid))) THEN
					PERFORM nextval('delete_blocked_sweep');
					EXIT;
				END IF;
				PERFORM pg_sleep(0.01);
			END LOOP;
			RETURN NULL; END $$`)
		execRaw(t, db, `CREATE TRIGGER hold_delete BEFORE DELETE ON revision_key_changes FOR EACH STATEMENT EXECUTE FUNCTION hold_delete()`)
		remove()
		for deadline := time.Now().Add(10 * time.Second); queryString(t, db, `SELECT COALESCE(MIN(wait_event), '') FROM pg_stat_activity WHERE datname = current_database() AND wait_event = 'PgSleep'`) == ""; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the environment delete never reached its history")
			}
		}
	}
	retention.AfterMarkCollected = func(ctx context.Context, _ string) error {
		marks++
		if deleteFirst {
			return nil
		}
		switch marks {
		case 1:
			remove()
			var err error
			removal, err = await(ctx)
			return err
		case 2:
			if now := waiting(); now != removal {
				t.Errorf("the delete waited in transaction %q and then in %q: it was aborted while the sweep marked its second snapshot", removal, now)
			}
		}
		return nil
	}
	before := queryInt(t, db, "SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()")
	collected, err := retention.Sweep(t.Context())
	// A delete that goes first leaves the retried sweep nothing to collect.
	if err != nil || int(collected) != want || marks != want {
		t.Errorf("sweep collected %d with %d marks, %v; want %d and %d", collected, marks, err, want, want)
	}
	if !deleteFirst && marks == 0 {
		t.Fatal("the sweep marked nothing, so no delete ran beside it")
	}
	if err := <-deleted; err != nil {
		t.Errorf("environment delete beside the sweep: %v", err)
	}
	if deleteFirst && queryString(t, db, "SELECT is_called::text FROM delete_blocked_sweep") != "true" {
		t.Error("the sweep never waited for the delete, so the two did not overlap")
	}
	// The statistics of an ended transaction are flushed within a second.
	time.Sleep(1500 * time.Millisecond)
	if after := queryInt(t, db, "SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()"); after != before {
		t.Errorf("PostgreSQL broke %d deadlocks between the sweep and the delete", after-before)
	}
}
