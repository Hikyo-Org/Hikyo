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
		// Another org's incident can hold the same adapter id; it must not hear of
		// this org's abandon.
		other, err := w.svc.Open(ctx, w.as(incOrgB), service.IncidentTarget{Kind: domain.IncidentScopeAdapter, Scope: domain.Scope{Org: orgB, Project: prjB1}, AdapterID: "adp_w1"})
		if err != nil {
			t.Fatal(err)
		}
		if queryInt(t, db, `SELECT COUNT(*) FROM incident_items WHERE object_kind='adapter' AND object_id='adp_w1' AND incident_id='`+other.Incident.ID+`'`) == 0 {
			t.Fatal("fixture: org B's incident does not hold the adapter id")
		}
		// A set with no active target is a conflict on the wire, not an internal error.
		if !errors.Is(service.ErrAdapterBootstrapCeremonyUnspecified, domain.ErrConflict) {
			t.Fatal("zero-target credential set must answer as a conflict")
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

		// A failed ledger write undoes the clear with it.
		execRaw(t, db, `ALTER TABLE incident_items RENAME TO incident_items_gone`)
		if err := dyn.RevokeCredential(ctx, actor, a1, "dpr_it_a1", true); err == nil {
			t.Fatal("abandon with an unwritable ledger succeeded")
		}
		execRaw(t, db, `ALTER TABLE incident_items_gone RENAME TO incident_items`)
		if queryInt(t, db, kept) != 1 {
			t.Fatal("a failed record still cleared custody")
		}
		// A route move alone, with no scrub job, also needs the adapter credential.
		execRaw(t, db, `UPDATE adapters SET credential_ciphertext='x' WHERE id='adp_w2'`)
		execRaw(t, db, `UPDATE adapter_outbox SET state='succeeded' WHERE id IN ('scr_w2','scr_w2td')`)
		if _, err := adapters.RevokeCredential(ctx, actor, a1, "adp_w2", false); !errors.Is(err, service.ErrCleanupPending) {
			t.Fatalf("adapter clear with an open move = %v, want ErrCleanupPending", err)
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
		if queryInt(t, db, `SELECT COUNT(*) FROM incident_items WHERE owner_function='cleanup.abandoned' AND incident_id='`+other.Incident.ID+`'`) != 0 {
			t.Fatal("another org's incident recorded this org's abandon")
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
		// Nothing is stored any more, so a repeat revoke abandons nothing.
		if err := dyn.RevokeCredential(ctx, actor, a1, "dpr_it_a1", false); err != nil {
			t.Fatalf("revoke with no stored credential = %v", err)
		}
		// An attestation covers the loss it was given for, not a later one.
		const attested = `SELECT COUNT(*) FROM incident_items WHERE owner_function='cleanup.abandoned' AND object_id='dpr_it_a1' AND outcome='attested'`
		var itemID string
		page, err := w.svc.Items(ctx, actor, inc.Incident.ID, "", 500, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range page {
			if it.OwnerFunction == domain.OwnerCleanupAbandoned && it.ObjectID == "dpr_it_a1" {
				itemID = it.ID
			}
		}
		if err := w.svc.Attest(ctx, actor, inc.Incident.ID, itemID); err != nil || queryInt(t, db, attested) != 1 {
			t.Fatalf("attest = %v", err)
		}
		execRaw(t, db, `UPDATE dynamic_providers SET admin_credential_ciphertext='x' WHERE id='dpr_it_a1'`)
		if err := dyn.RevokeCredential(ctx, actor, a1, "dpr_it_a1", true); err != nil {
			t.Fatal(err)
		}
		if queryInt(t, db, attested) != 0 {
			t.Fatal("a second abandon stayed covered by the earlier attestation")
		}
		// A statement prepared against what was shown before a later abandon
		// does not settle it, whether that item was attested or still open.
		current := func() string {
			t.Helper()
			page, err := w.svc.Items(ctx, actor, inc.Incident.ID, "", 500, false)
			if err != nil {
				t.Fatal(err)
			}
			for _, it := range page {
				if it.OwnerFunction == domain.OwnerCleanupAbandoned && it.ObjectID == "dpr_it_a1" {
					return it.ID
				}
			}
			t.Fatal("no abandoned item")
			return ""
		}
		shown := current()
		execRaw(t, db, `UPDATE dynamic_providers SET admin_credential_ciphertext='x' WHERE id='dpr_it_a1'`)
		if err := dyn.RevokeCredential(ctx, actor, a1, "dpr_it_a1", true); err != nil {
			t.Fatal(err)
		}
		for _, stale := range []string{itemID, shown} {
			if err := w.svc.Attest(ctx, actor, inc.Incident.ID, stale); !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("attest of the item shown before a later abandon = %v, want not found", err)
			}
		}
		if queryInt(t, db, attested) != 0 {
			t.Fatal("a stale attestation settled a later abandon")
		}
		// A listing read while the item is renewed lists every item once, and as
		// many as a close counts.
		seen, after := map[string]bool{}, ""
		for pages := 0; ; pages++ {
			page, err := w.svc.Items(ctx, actor, inc.Incident.ID, after, 1, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(page) == 0 {
				break
			}
			key := string(page[0].OwnerFunction) + "|" + page[0].ObjectKind + "|" + page[0].ObjectID
			if seen[key] || pages > 100 {
				t.Fatalf("listing repeated %s", key)
			}
			seen[key], after = true, page[0].ID
			execRaw(t, db, `UPDATE dynamic_providers SET admin_credential_ciphertext='x' WHERE id='dpr_it_a1'`)
			if err := dyn.RevokeCredential(ctx, actor, a1, "dpr_it_a1", true); err != nil {
				t.Fatal(err)
			}
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM incident_items WHERE incident_id='`+inc.Incident.ID+`'`); int64(len(seen)) != n {
			t.Fatalf("listed %d items, a close counts %d", len(seen), n)
		}
		// An attested item renewed after an open-items listing passed it is still
		// met by that listing.
		openNow := func() int {
			return int(queryInt(t, db, `SELECT COUNT(*) FROM incident_items WHERE outcome IN ('pending','unknown','blocked') AND incident_id='`+inc.Incident.ID+`'`))
		}
		if err := w.svc.Attest(ctx, actor, inc.Incident.ID, current()); err != nil {
			t.Fatal(err)
		}
		before, read := openNow(), 0
		for after = ""; ; {
			page, err := w.svc.Items(ctx, actor, inc.Incident.ID, after, 1, true)
			if err != nil {
				t.Fatal(err)
			}
			if len(page) == 0 {
				break
			}
			read, after = read+1, page[0].ID
			if read == before {
				execRaw(t, db, `UPDATE dynamic_providers SET admin_credential_ciphertext='x' WHERE id='dpr_it_a1'`)
				if err := dyn.RevokeCredential(ctx, actor, a1, "dpr_it_a1", true); err != nil {
					t.Fatal(err)
				}
			}
			if read > 100 {
				t.Fatal("listing does not end")
			}
		}
		if n := openNow(); read != n || n != before+1 {
			t.Fatalf("listed %d open items, a close counts %d", read, n)
		}
		// An abandon that lands while a resume runs leaves that resume going.
		w.svc.AfterSnapshot = func() {
			execRaw(t, db, `UPDATE dynamic_providers SET admin_credential_ciphertext='x' WHERE id='dpr_it_a1'`)
			if err := dyn.RevokeCredential(ctx, actor, a1, "dpr_it_a1", true); err != nil {
				t.Error(err)
			}
		}
		if res, err := w.svc.Resume(ctx, actor, inc.Incident.ID, "", nil); err != nil || res.Stale != 1 {
			t.Fatalf("resume across a later abandon = %+v, %v", res, err)
		}
		w.svc.AfterSnapshot = nil
		if now := current(); now == shown || now == itemID {
			t.Fatalf("item id %s did not change", now)
		}
		if _, err := w.svc.Close(ctx, actor, inc.Incident.ID, false); !errors.Is(err, service.ErrIncidentOpenItems) {
			t.Errorf("clean close after an abandon = %v, want ErrIncidentOpenItems", err)
		}
	})
}
