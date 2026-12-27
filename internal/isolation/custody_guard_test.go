package isolation

import (
	"errors"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Replace-before-clear (incident-containment ADR O6): a credential Hikyo still
// needs for cleanup is not cleared without an explicit abandon, and an abandon
// leaves an open item in every incident that lists the object.
func TestCredentialClearRefusesWhileCleanupNeedsIt(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		seedIncidentLeases(t, db)
		seedAdapterWork(t, db)
		execRaw(t, db, `UPDATE dynamic_providers SET admin_credential_ciphertext='x' WHERE id='dpr_it_a1'`)
		execRaw(t, db, `UPDATE adapters SET credential_ciphertext='x' WHERE id='adp_w1'`)
		ctx := t.Context()
		a1 := domain.Scope{Org: orgA, Project: prjA1}
		actor := w.as(incResponder)
		inc, err := w.svc.Open(ctx, actor, service.IncidentTarget{Kind: domain.IncidentScopeProject, Scope: a1})
		if err != nil {
			t.Fatal(err)
		}
		dyn := &service.Dynamic{DB: db}
		adapters := &service.Adapters{DB: db}
		const (
			kept      = `SELECT COUNT(*) FROM dynamic_providers WHERE id='dpr_it_a1' AND admin_credential_ciphertext IS NOT NULL`
			keptPAT   = `SELECT COUNT(*) FROM adapters WHERE id='adp_w1' AND credential_ciphertext IS NOT NULL`
			abandoned = `SELECT COUNT(*) FROM incident_items WHERE owner_function='cleanup.abandoned' AND outcome='unknown'`
		)

		if err := dyn.RevokeCredential(ctx, actor, a1, "dpr_it_a1", false); !errors.Is(err, service.ErrCleanupPending) || !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("provider clear with live leases = %v, want ErrCleanupPending", err)
		}
		if _, err := adapters.RevokeCredential(ctx, actor, a1, "adp_w1", false); !errors.Is(err, service.ErrCleanupPending) {
			t.Fatalf("adapter clear with a pending scrub = %v, want ErrCleanupPending", err)
		}
		if queryInt(t, db, kept) != 1 || queryInt(t, db, keptPAT) != 1 || queryInt(t, db, abandoned) != 0 {
			t.Fatal("a refused clear changed custody or the ledger")
		}
		// An abandon is still refused to someone who may not clear at all, and an
		// unknown object stays not found.
		if err := dyn.RevokeCredential(ctx, w.as(incLimited), a1, "dpr_it_a1", true); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("unauthorized abandon = %v, want not found", err)
		}
		if err := dyn.RevokeCredential(ctx, actor, a1, "dpr_missing", false); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("unknown provider = %v, want not found", err)
		}

		if err := dyn.RevokeCredential(ctx, actor, a1, "dpr_it_a1", true); err != nil {
			t.Fatal(err)
		}
		if _, err := adapters.RevokeCredential(ctx, actor, a1, "adp_w1", true); err != nil {
			t.Fatal(err)
		}
		if queryInt(t, db, kept) != 0 || queryInt(t, db, keptPAT) != 0 {
			t.Fatal("abandon did not clear custody")
		}
		items := w.itemMap(t, incResponder, inc.Incident.ID)
		for _, key := range []string{"cleanup.abandoned|dynamic_provider|dpr_it_a1", "cleanup.abandoned|adapter|adp_w1"} {
			if items[key] != "unknown/upstream_not_observable" {
				t.Errorf("%s = %q, want an open unknown item", key, items[key])
			}
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE CAST(payload AS TEXT) LIKE '%abandoned_%' AND actor_id='usr_irsp'`); n != 2 {
			t.Errorf("audit events naming an abandon = %d, want 2", n)
		}
		if _, err := w.svc.Close(ctx, actor, inc.Incident.ID, false); !errors.Is(err, service.ErrIncidentOpenItems) {
			t.Errorf("clean close after an abandon = %v, want ErrIncidentOpenItems", err)
		}
	})
}
