package isolation

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// seedAuditUnit writes one correlation unit of size rows in a single statement.
// An empty org selects the instance trail.
func seedAuditUnit(t *testing.T, db *store.DB, org, unit, typ string, size int, at time.Time) {
	t.Helper()
	table, columns, values := "audit_instance_events", "", ""
	if org != "" {
		table, columns, values = "audit_tenant_events", ",scope_class,org_id", ",'org','"+org+"'"
	}
	asserted := "0"
	if db.Engine() == store.EnginePostgres {
		asserted = "false"
	}
	execRaw(t, db, fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<%d)
		INSERT INTO %s (id,type,schema_version,occurred_at,occurred_asserted,recorded_at,actor_class,outcome,origin,payload,correlation_id%s)
		SELECT '%s-'||i,'%s',1,'%s',%s,'%s','system','success','system','{}','%s'%s FROM n`,
		size, table, columns, unit, typ, audit.FormatTime(at), asserted, audit.FormatTime(at), unit, values))
	// PostgreSQL stamps insertion time itself. Aging is a fixture-only write.
	execRaw(t, db, fmt.Sprintf("UPDATE %s SET recorded_at='%s' WHERE correlation_id='%s'", table, audit.FormatTime(at), unit))
}

func TestAuditRetentionLargeUnits(t *testing.T) {
	for name, sizes := range map[string][]int{
		"ten of 1000":  {1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000},
		"one of 5000":  {5000},
		"one of 10001": {10001},
	} {
		t.Run(name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				now := store.CanonTime(time.Now())
				old := now.Add(-91 * 24 * time.Hour)
				for i, size := range sizes {
					seedAuditUnit(t, db, "org_a", fmt.Sprintf("large-%d", i), "grant.denied", size, old)
				}
				seedAuditUnit(t, db, "org_b", "other-org", "grant.denied", 3, old.Add(time.Minute))
				seedAuditUnit(t, db, "", "large-instance", "grant.denied", 1000, old)
				// A unit with one unexpired member stays whole, however old the rest is.
				seedAuditUnit(t, db, "org_a", "kept", "grant.denied", 1200, old)
				seedAuditExpiry(t, db, "tenant", "kept-member", "retention.payload_gc", "kept", old)

				start := time.Now()
				_, err := (&service.Retention{DB: db, Now: func() time.Time { return now }}).Sweep(t.Context())
				t.Logf("sweep took %s", time.Since(start))
				if err != nil {
					t.Fatal(err)
				}
				for _, table := range []string{"audit_tenant_events", "audit_instance_events"} {
					if n := queryInt(t, db, "SELECT COUNT(*) FROM "+table+" WHERE correlation_id LIKE 'large-%' OR correlation_id='other-org'"); n != 0 {
						t.Fatalf("%s expired rows left=%d", table, n)
					}
				}
				if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE correlation_id='kept'"); n != 1201 {
					t.Fatalf("kept unit rows=%d", n)
				}
			})
		})
	}
}

func TestAuditRetentionExportUnaffectedByOtherTrails(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		now := store.CanonTime(time.Now())
		for i := range 3 {
			seedAuditExpiry(t, db, "tenant", fmt.Sprintf("live-%d", i), "grant.denied", "", now.Add(-time.Hour))
		}
		old := now.Add(-91 * 24 * time.Hour)
		seedAuditUnit(t, db, "org_b", "other-org", "grant.denied", 3, old)
		seedAuditUnit(t, db, "", "instance-unit", "grant.denied", 3, old)
		svc := &service.Retention{DB: db, Now: func() time.Time { return now }}
		sink := &auditRetentionSink{prune: func() error { _, err := svc.Sweep(t.Context()); return err }}
		if err := (&service.Audits{DB: db}).Export(t.Context(), alice, domain.Scope{Org: orgA}, store.AuditFilter{}, 1, sink); err != nil {
			t.Fatalf("export: %v", err)
		}
		if !sink.called {
			t.Fatal("no prune ran during the export")
		}
	})
}

// A receipt that names no trail (the form earlier releases write) still aborts.
func TestAuditRetentionExportRefusesUnscopedReceipt(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		now := store.CanonTime(time.Now())
		for i := range 3 {
			seedAuditExpiry(t, db, "tenant", fmt.Sprintf("live-%d", i), "grant.denied", "", now.Add(-time.Hour))
		}
		sink := &auditRetentionSink{prune: func() error {
			asserted := "0"
			if db.Engine() == store.EnginePostgres {
				asserted = "false"
			}
			at := audit.FormatTime(store.CanonTime(time.Now().Add(time.Second)))
			execRaw(t, db, fmt.Sprintf(`INSERT INTO audit_instance_events (id,type,schema_version,occurred_at,occurred_asserted,recorded_at,actor_class,outcome,origin,payload,object_type,object_id)
				VALUES ('unscoped-receipt','retention.audit_pruned',1,'%s',%s,'%s','system','success','system','{}','audit_retention','instance')`, at, asserted, at))
			if db.Engine() == store.EnginePostgres {
				execRaw(t, db, fmt.Sprintf("UPDATE audit_instance_events SET recorded_at='%s' WHERE id='unscoped-receipt'", at))
			}
			return nil
		}}
		err := (&service.Audits{DB: db}).Export(context.WithoutCancel(t.Context()), alice, domain.Scope{Org: orgA}, store.AuditFilter{}, 1, sink)
		if !errors.Is(err, store.ErrAuditRetentionChanged) {
			t.Fatalf("export error=%v", err)
		}
	})
}

func TestAuditRetentionFailureKeepsPayloadCleanup(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		now := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)
		svc := &service.Retention{DB: db, Now: func() time.Time { return now }}
		if _, err := svc.SetProject(t.Context(), service.LocalPrincipal(orgAdmin),
			scopeProject(orgA, prjA1), &service.RetentionPolicy{MaxAge: 20 * 24 * time.Hour, LastRevisions: 2}); err != nil {
			t.Fatal(err)
		}
		seedRetentionCorpus(t, db)
		seedAuditExpiry(t, db, "tenant", "stuck", "grant.denied", "", now.Add(-91*24*time.Hour))
		if db.Engine() == store.EngineSQLite {
			execRaw(t, db, `CREATE TRIGGER refuse_prune_receipt BEFORE INSERT ON audit_instance_events WHEN NEW.type='retention.audit_pruned' BEGIN SELECT RAISE(ABORT, 'receipt refused'); END`)
		} else {
			execRaw(t, db, `CREATE FUNCTION refuse_prune_receipt() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN IF NEW.type='retention.audit_pruned' THEN RAISE EXCEPTION 'receipt refused'; END IF; RETURN NEW; END; $$; CREATE TRIGGER refuse_prune_receipt BEFORE INSERT ON audit_instance_events FOR EACH ROW EXECUTE FUNCTION refuse_prune_receipt()`)
		}
		collected, err := svc.Sweep(t.Context())
		if err == nil {
			t.Fatal("audit failure not reported")
		}
		if collected == 0 {
			t.Fatalf("payload cleanup did not run: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type='retention.prune_run' AND outcome='success'"); n != 0 {
			t.Fatal("failed sweep recorded success")
		}
	})
}

func TestAuditRetentionRefusedUnitHoldsNothingElse(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		now := store.CanonTime(time.Now())
		old := now.Add(-91 * 24 * time.Hour)
		seedAuditUnit(t, db, "org_a", "ahead", "grant.denied", 3, old.Add(-time.Minute))
		seedAuditUnit(t, db, "org_a", "refused", "grant.denied", 3, old)
		seedAuditUnit(t, db, "org_a", "behind", "grant.denied", 3, old.Add(time.Minute))
		seedAuditUnit(t, db, "org_b", "other-org", "grant.denied", 3, old.Add(time.Minute))
		if db.Engine() == store.EngineSQLite {
			execRaw(t, db, `CREATE TRIGGER refuse_org_prune BEFORE DELETE ON audit_tenant_events WHEN OLD.correlation_id='refused' BEGIN SELECT RAISE(ABORT, 'delete refused'); END`)
		} else {
			execRaw(t, db, `CREATE FUNCTION refuse_org_prune() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN IF OLD.correlation_id='refused' THEN RAISE EXCEPTION 'delete refused'; END IF; RETURN OLD; END; $$; CREATE TRIGGER refuse_org_prune BEFORE DELETE ON audit_tenant_events FOR EACH ROW EXECUTE FUNCTION refuse_org_prune()`)
		}
		if _, err := (&service.Retention{DB: db, Now: func() time.Time { return now }}).Sweep(t.Context()); err == nil {
			t.Fatal("refused delete not reported")
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE correlation_id='refused'"); n != 3 {
			t.Fatalf("refused unit rows=%d", n)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE correlation_id IN ('ahead','behind','other-org')"); n != 0 {
			t.Fatalf("rows left around the refused unit=%d", n)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type='retention.audit_pruned' AND object_id='org_b'"); n != 1 {
			t.Fatalf("receipts naming the pruned organization=%d", n)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type='retention.audit_pruned' AND object_id='org_a' AND payload LIKE '%"deleted":3,%'`); n != 2 {
			t.Fatalf("receipts for the units around the refused one=%d", n)
		}
	})
}

func TestAuditRetentionKeepsDatabaseMinimumAges(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		now := store.CanonTime(time.Now())
		seedAuditUnit(t, db, "org_a", "below-floor", "grant.denied", 3, now.Add(-100*24*time.Hour))
		svc := &service.Retention{DB: db, Now: func() time.Time { return now }, PruneFloor: store.AuditRetentionPolicy{AccessDays: 200, SecurityDays: 400}}
		if _, err := svc.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE correlation_id='below-floor'"); n != 3 {
			t.Fatalf("rows younger than the minimum age=%d", n)
		}
	})
}
