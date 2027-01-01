package isolation

import (
	"errors"
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// The open incident list shows exactly the incidents a caller could read one by
// one, and an item carries a name only for a caller who may list the object
// (#1835).
func TestIncidentListShowsOnlyWhatTheCallerMayRead(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.svc.Identities = &service.Identities{DB: db}
		ctx := t.Context()
		open := func(actor domain.PrincipalID, target service.IncidentTarget) string {
			t.Helper()
			v, err := w.svc.Open(ctx, w.as(actor), target)
			if err != nil {
				t.Fatalf("%s opens %+v: %v", actor, target, err)
			}
			return v.Incident.ID
		}
		inA := open(incResponder, service.IncidentTarget{Kind: domain.IncidentScopeProject, Scope: domain.Scope{Org: orgA, Project: prjA1}})
		account := open(incResponder, service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: incTarget})
		inB := open(incOrgB, service.IncidentTarget{Kind: domain.IncidentScopeOrg, Scope: domain.Scope{Org: orgB}})
		// An incident no organisation owns, as one spanning two is recorded.
		const instance = "inc_01900000-0000-7000-8000-00000000000f"
		execRaw(t, db, `INSERT INTO incidents (id, scope_kind, scope_id, org_id, opened_by, opened_at) VALUES ('`+instance+`', 'account', 'usr_spanning', '', 'usr_iinst', `+ts+`)`)

		all := []string{inA, account, inB, instance}
		for _, actor := range []domain.PrincipalID{incResponder, incLimited, incOrgB, incInstance, incTarget, incHostLocal, incGhost} {
			for _, org := range []domain.OrgID{orgA, orgB, "", "org_nowhere"} {
				views, err := w.svc.ListOpen(ctx, w.as(actor), org, "", 500)
				if err != nil {
					if !errors.Is(err, domain.ErrNotFound) && !errors.Is(err, domain.ErrUnauthenticated) {
						t.Fatalf("%s lists %q: %v, want not found", actor, org, err)
					}
					continue
				}
				for _, v := range views {
					if v.Incident.OrgID != org || !slices.Contains(all, v.Incident.ID) {
						t.Fatalf("%s lists %q: %s belongs to %q", actor, org, v.Incident.ID, v.Incident.OrgID)
					}
					if _, err := w.svc.Get(ctx, w.as(actor), v.Incident.ID); err != nil {
						t.Fatalf("%s was listed %s and cannot read it: %v", actor, v.Incident.ID, err)
					}
				}
			}
		}
		ids := func(actor domain.PrincipalID, org domain.OrgID, after string, limit int) []string {
			t.Helper()
			views, err := w.svc.ListOpen(ctx, w.as(actor), org, after, limit)
			if err != nil {
				t.Fatalf("%s lists %q: %v", actor, org, err)
			}
			var out []string
			for _, v := range views {
				out = append(out, v.Incident.ID)
			}
			return out
		}
		if got := ids(incResponder, orgA, "", 500); !slices.Equal(got, []string{inA, account}) {
			t.Fatalf("org A list = %v", got)
		}
		if got := ids(incResponder, orgA, inA, 1); !slices.Equal(got, []string{account}) {
			t.Fatalf("second page = %v", got)
		}
		if got := ids(incInstance, "", "", 500); !slices.Equal(got, []string{instance}) {
			t.Fatalf("instance list = %v", got)
		}
		for _, refused := range []domain.PrincipalID{incOrgB, incTarget} {
			if _, err := w.svc.ListOpen(ctx, w.as(refused), orgA, "", 500); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("%s listed org A: %v", refused, err)
			}
		}
		if _, err := w.svc.ListOpen(ctx, w.as(incResponder), "", "", 500); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("an org responder listed the instance's incidents: %v", err)
		}

		name := func(actor domain.PrincipalID) string {
			t.Helper()
			views, err := w.svc.ItemViews(ctx, w.as(actor), account, "", 500, false)
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range views {
				if v.ObjectKind == domain.ObjectKindServiceAccount && v.ObjectID == "sa_it" {
					return v.ObjectName
				}
			}
			t.Fatalf("%s: no service account item", actor)
			return ""
		}
		if got := name(incResponder); got != "it-sa" {
			t.Fatalf("name for a caller who may list it = %q", got)
		}
		if got := name(incLimited); got != "" {
			t.Fatalf("name for a caller who may not list it = %q", got)
		}
		// A credential is named by its service account, through one audited
		// listing; a caller who may not list it gets no name and no denial.
		execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, org_id, project_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by) VALUES ('mcr_it', 'sa_it', '`+string(orgA)+`', '`+string(prjA1)+`', 'hikyo-token', `+blobLit(db, []byte("verifier-mcr-it"))+`, 'hk', 'indefinite', (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`, 'usr_itarget')`)
		open(incResponder, service.IncidentTarget{Kind: domain.IncidentScopeProject, Scope: domain.Scope{Org: orgA, Project: prjA1}})
		credential := func(actor domain.PrincipalID) string {
			t.Helper()
			views, err := w.svc.ItemViews(ctx, w.as(actor), inA, "", 500, false)
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range views {
				if v.ObjectKind == domain.ObjectKindMachineCredential && v.ObjectID == "mcr_it" {
					return v.ObjectName
				}
			}
			t.Fatalf("%s: no machine credential item", actor)
			return ""
		}
		count := func(kind string) int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = '`+kind+`'`)
		}
		listed := count("identity.credentials_listed")
		if got := credential(incResponder); got != "it-sa" || count("identity.credentials_listed") != listed+1 {
			t.Fatalf("credential name = %q, listings recorded %d", got, count("identity.credentials_listed")-listed)
		}
		denied := count("grant.denied")
		if got := credential(incLimited); got != "" || count("grant.denied") != denied || count("identity.credentials_listed") != listed+1 {
			t.Fatalf("unauthorized caller saw %q or left a record", got)
		}

		// An incident outlives its organisation: instance authority reads it by
		// id, so the instance list shows it.
		const orphan = "inc_01900000-0000-7000-8000-0000000000ff"
		execRaw(t, db, `INSERT INTO incidents (id, scope_kind, scope_id, org_id, opened_by, opened_at) VALUES ('`+orphan+`', 'org', 'org_gone', 'org_gone', 'usr_irsp', `+ts+`)`)
		if got := ids(incInstance, "", "", 500); !slices.Contains(got, orphan) || !slices.Contains(got, instance) || len(got) != 2 {
			t.Fatalf("instance list with a deleted organisation = %v", got)
		}
		if _, err := w.svc.Get(ctx, w.as(incInstance), orphan); err != nil {
			t.Fatalf("reading the listed orphan: %v", err)
		}
		if _, err := w.svc.Close(ctx, w.as(incResponder), inA, true); err != nil {
			t.Fatal(err)
		}
		if got := ids(incResponder, orgA, "", 500); !slices.Equal(got, []string{account}) {
			t.Fatalf("list after close = %v", got)
		}
	})
}
