package isolation

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// An object absent from the whole instance, named at a project or environment
// that does not exist, is confirmed and never blocked (#1682).
func TestIncidentOwnersConfirmAnAbsentObjectAtAGoneScope(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		inc := w.openOrg(t, incResponder)
		for _, c := range []struct{ owner, kind, id, scope string }{
			{domain.OwnerMachineCredential, domain.ObjectKindMachineCredential, "mcr_none", "org_a/prj_gone"},
			{domain.OwnerLeaseRevoke, domain.ObjectKindLease, "lse_none", "org_a/prj_a1/env_gone"},
			{domain.OwnerAdapterTargetPause, domain.ObjectKindAdapterTarget, "tgt_none", "org_a/prj_gone"},
		} {
			if res := w.callOwner(t, incResponder, inc, c.owner, c.kind, c.id, c.scope); res != service.OwnerConfirmed {
				t.Errorf("%s of an absent object at %s = %v, want confirmed", c.owner, c.scope, res)
			}
		}
	})
}

// The lease's or target's placement is deleted after the owner's preflight: the
// lease's in its revoke's own transaction, before the confirming re-read, the
// target's before its pause (#1682, #1714). The re-read finds a scope that no
// longer resolves and takes the incident's deleted-placement rule: gone from the
// instance is confirmed, held elsewhere stays unconfirmed. For a deleted org the
// check takes the instance operation, so an instance responder settles the item and
// an org responder is blocked. The only denial an instance responder records is the
// target pause service's own.
func TestIncidentLeaseAndTargetOwnersSettleAPlacementDeletedAfterThePreflight(t *testing.T) {
	t.Parallel()
	const objects = `DELETE FROM dynamic_leases WHERE id='lse_it_gone'; DELETE FROM adapter_targets WHERE id='tgt_it_gone'; `
	const moved = `UPDATE dynamic_leases SET org_id='org_a', project_id='prj_a1', environment_id='env_a1', provider_id='dpr_it_a1' WHERE id='lse_it_gone'; ` +
		`UPDATE adapter_targets SET org_id='org_a', project_id='prj_a1', environment_id='env_a1', adapter_id='adp_it_a1' WHERE id='tgt_it_gone'; `
	const dropProject = `DELETE FROM dynamic_providers WHERE id='dpr_it_gone'; DELETE FROM adapters WHERE id='adp_it_gone'; DELETE FROM environments WHERE id='env_it_gone'; DELETE FROM projects WHERE id='prj_it_gone'; `
	const dropOrg = dropProject + `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE org_id='org_it_del'); DELETE FROM grants WHERE org_id='org_it_del'; DELETE FROM orgs WHERE id='org_it_del';`
	for _, tc := range []struct {
		name   string
		org    string
		caller domain.PrincipalID
		change string
		want   service.IncidentOwnerResult
		err    error
		denies map[string]int64
	}{
		{"project-gone", "org_a", incResponder, objects + dropProject, service.OwnerConfirmed, nil, map[string]int64{domain.OwnerAdapterTargetPause: 1}},
		{"project-elsewhere", "org_a", incResponder, moved + dropProject, service.OwnerUnconfirmed, domain.ErrNotFound, map[string]int64{domain.OwnerAdapterTargetPause: 1}},
		{"env-gone", "org_a", incResponder, objects + `DELETE FROM environments WHERE id='env_it_gone';`, service.OwnerConfirmed, nil, nil},
		{"org-gone", "org_it_del", incInstance, objects + dropOrg, service.OwnerConfirmed, nil, map[string]int64{domain.OwnerAdapterTargetPause: 1}},
		{"org-elsewhere", "org_it_del", incInstance, moved + dropOrg, service.OwnerUnconfirmed, domain.ErrNotFound, map[string]int64{domain.OwnerAdapterTargetPause: 1}},
		{"org-caller", "org_it_del", incResponder, objects + dropOrg, service.OwnerBlocked, nil, nil},
	} {
		for _, o := range []struct{ owner, kind, id, scope string }{
			{domain.OwnerLeaseRevoke, domain.ObjectKindLease, "lse_it_gone", "/prj_it_gone/env_it_gone"},
			{domain.OwnerAdapterTargetPause, domain.ObjectKindAdapterTarget, "tgt_it_gone", "/prj_it_gone"},
		} {
			// A target has no environment.
			if tc.name == "env-gone" && o.owner != domain.OwnerLeaseRevoke {
				continue
			}
			t.Run(tc.name+"/"+o.owner, func(t *testing.T) {
				forEngines(t, func(t *testing.T, db *store.DB) {
					w := newIncidentWorld(t, db)
					w.realOwners()
					seedIncidentLeases(t, db)
					if tc.org == "org_it_del" {
						execRaw(t, db, `INSERT INTO orgs (id, name, active, metadata, created_at) VALUES ('org_it_del', 'it-del', TRUE, '{}', `+ts+`)`)
						execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_it_del_cr', '`+string(incResponder)+`', 'credential-reset', 'org_it_del', `+ts+`)`)
						for i, c := range []string{"read", "manage-dynamic", "manage-adapters"} {
							execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_it_del_`+string(rune('a'+i))+`', '`+string(tc.caller)+`', '`+c+`', 'org_it_del', `+ts+`)`)
						}
						// A second org in the target's footprint makes its account incident instance-scope.
						execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_it_del_tb', '`+string(incTarget)+`', 'read', 'org_b', `+ts+`)`)
					}
					for _, q := range []string{
						`INSERT INTO projects (id, org_id, name, created_at) VALUES ('prj_it_gone', '` + tc.org + `', 'it-gone', ` + ts + `)`,
						`INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_it_gone', '` + tc.org + `', 'prj_it_gone', 'prod', '', ` + ts + `, 0)`,
						`INSERT INTO dynamic_providers (id,org_id,project_id,kind,origin,tls_mode,grant_role,authority_principal_id,state,created_at) VALUES ('dpr_it_gone','` + tc.org + `','prj_it_gone','postgres','postgres://dpr_it_gone.example/db','verify-full','reader','usr_alice','active',` + ts + `)`,
						`INSERT INTO dynamic_leases (id,org_id,project_id,environment_id,provider_id,principal_id,principal_class,provider_handle,state,max_ttl_seconds,last_transition_at,next_attempt_at,created_at) VALUES ('lse_it_gone','` + tc.org + `','prj_it_gone','env_it_gone','dpr_it_gone','mch_a1','automation','h_lse_it_gone','active',3600,` + ts + `,` + ts + `,` + ts + `)`,
						`INSERT INTO adapters (id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) VALUES ('adp_it_gone','` + tc.org + `','prj_it_gone','forgejo','https://git-gone.example','usr_alice','active',` + ts + `)`,
						`INSERT INTO adapters (id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) VALUES ('adp_it_a1','org_a','prj_a1','forgejo','https://git-a1.example','usr_alice','active',` + ts + `)`,
						`INSERT INTO adapter_targets (id,org_id,project_id,environment_id,adapter_id,destination_kind,destination_owner,destination_name,destination_id,name_prefix,generation,state,sync_status,created_at) VALUES ('tgt_it_gone','` + tc.org + `','prj_it_gone','env_it_gone','adp_it_gone','repository','acme','gone',42,'',1,'active','converged',` + ts + `)`,
					} {
						execRaw(t, db, q)
					}
					var inc string
					switch {
					case tc.caller == incInstance:
						v := w.openAccount(t, incInstance)
						if v.Incident.OrgID != "" {
							t.Fatalf("incident org = %q, want an instance-scope incident", v.Incident.OrgID)
						}
						inc = v.Incident.ID
					default:
						v, err := w.svc.Open(t.Context(), w.as(tc.caller), service.IncidentTarget{Kind: domain.IncidentScopeOrg, Scope: domain.Scope{Org: domain.OrgID(tc.org)}})
						if err != nil {
							t.Fatal(err)
						}
						inc = v.Incident.ID
					}
					if o.owner == domain.OwnerLeaseRevoke {
						// The audit event is the revoke's last write, so the revoke commits
						// and the placement is gone for the confirming re-read.
						when := `new.type = 'dynamic.lease_transition_intent'`
						if db.Engine() == store.EnginePostgres {
							when = `NEW.type = 'dynamic.lease_transition_intent'`
						}
						onRowChange(t, db, "drop_placement", "INSERT", "audit_tenant_events", when, tc.change)
					} else {
						// The preflight's clock read is inside its transaction and the pause
						// is the next write, so the delete commits between them.
						var calls atomic.Int32
						w.svc.Now = func() time.Time {
							if calls.Add(1) == 1 {
								execRawFromNextTx(t, db, tc.change)
							}
							return time.Now()
						}
					}
					denials := grantDenials(t, db)
					res, err := w.callOwnerErr(t, tc.caller, inc, o.owner, o.kind, o.id, tc.org+o.scope)
					if n := queryInt(t, db, `SELECT COUNT(*) FROM environments WHERE id='env_it_gone'`); n != 0 {
						t.Fatalf("the placement was not deleted during the owner (%v, %v)", res, err)
					}
					if res != tc.want || !errors.Is(err, tc.err) {
						t.Errorf("= %v, %v; want %v, %v", res, err, tc.want, tc.err)
					}
					if tc.caller == incInstance || tc.org == "org_a" {
						if n := grantDenials(t, db) - denials; n != tc.denies[o.owner] {
							t.Errorf("grant.denied events = %d, want %d", n, tc.denies[o.owner])
						}
					}
				})
			})
		}
	}
}

// An org-owned incident whose org was deleted is opened under instance authority,
// recording no denial, and by nobody else (#1714).
func TestIncidentOfADeletedOrgOpensUnderInstanceAuthorityOnly(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		execRaw(t, db, `INSERT INTO orgs (id, name, active, metadata, created_at) VALUES ('org_it_del', 'it-del', TRUE, '{}', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_it_del_cr', '`+string(incResponder)+`', 'credential-reset', 'org_it_del', `+ts+`)`)
		v, err := w.svc.Open(t.Context(), w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeOrg, Scope: domain.Scope{Org: "org_it_del"}})
		if err != nil {
			t.Fatal(err)
		}
		id := v.Incident.ID
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE org_id='org_it_del')`)
		execRaw(t, db, `DELETE FROM grants WHERE org_id='org_it_del'`)
		execRaw(t, db, `DELETE FROM orgs WHERE id='org_it_del'`)

		denials := grantDenials(t, db)
		if _, err := w.svc.Get(t.Context(), w.as(incInstance), id); err != nil {
			t.Fatalf("instance responder = %v, want the incident", err)
		}
		if n := grantDenials(t, db) - denials; n != 0 {
			t.Errorf("instance responder recorded %d grant.denied events, want 0", n)
		}
		for _, p := range []domain.PrincipalID{incResponder, incOrgB} {
			if _, err := w.svc.Get(t.Context(), w.as(p), id); !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("%s = %v, want not found", p, err)
			}
		}
		w.resume(t, incInstance, id)
		if _, err := w.svc.Close(t.Context(), w.as(incInstance), id, true); err != nil {
			t.Errorf("close by the instance responder: %v", err)
		}
	})
}
