package isolation

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Org incidents and the rotations of members that were already contained when the
// incident opened (#1471, owner answer A2 of 2026-12-03), and the org boundary of
// a halt (answer B1). Containment goes through the real account.contain owner.
// Release goes through the authorizer's setter: no release service exists yet.

// containMember contains a principal through an account incident's own owner and
// closes that incident, so its rotation items never ran.
func (w *incidentWorld) containMember(t *testing.T, actor, p domain.PrincipalID) {
	t.Helper()
	v, err := w.svc.Open(t.Context(), w.as(actor), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: p})
	if err != nil {
		t.Fatalf("open account incident: %v", err)
	}
	if res := w.resumeOwner(t, actor, v.Incident.ID, domain.OwnerAccountContain, domain.ObjectKindAccount, string(p), "instance"); res != service.OwnerConfirmed {
		t.Fatalf("contain %s = %v, want confirmed", p, res)
	}
	// The account incident stays open: it holds the member, and an incident
	// holding a contained principal does not close until it is released (#1039 S5).
	if got := w.containmentState(t, p); got != "contained" {
		t.Fatalf("%s is %q, want contained", p, got)
	}
}

// releasableTarget gives the incident target a linked identity, so an incident
// that contains it can attest that identity and release it before it closes: an
// incident holding a contained principal does not close (#1039 S5).
func (w *incidentWorld) releasableTarget(t *testing.T) {
	t.Helper()
	execRaw(t, w.db, `INSERT INTO external_identities (id,account_id,kind,issuer,subject,provider_id,credential_epoch,created_at) VALUES ('xid_rel','acc_itarget','oidc','https://idp.example.test','subject-rel','',`+acctEpoch(t, w.db)+`,`+ts+`)`)
}

// releaseTarget attests the target's linked identity and releases the target.
func (w *incidentWorld) releaseTarget(t *testing.T, actor domain.PrincipalID, id string) {
	t.Helper()
	if err := w.svc.Attest(t.Context(), w.as(actor), id, w.itemIDByKey(t, actor, id, "external_identity.remove|external_identity|xid_rel")); err != nil {
		t.Fatalf("attest the target's identity: %v", err)
	}
	if err := w.svc.ReleasePrincipal(t.Context(), w.as(actor), id, incTarget, ""); err != nil {
		t.Fatalf("release before close: %v", err)
	}
}

// seedRotation inserts an active rotation in an org's first environment.
func seedRotation(t *testing.T, db *store.DB, id, org, project, env string, authority domain.PrincipalID) {
	t.Helper()
	execRaw(t, db, `INSERT INTO dynamic_providers (id,org_id,project_id,kind,origin,tls_mode,grant_role,authority_principal_id,state,created_at) VALUES ('dpr_`+id+`','`+org+`','`+project+`','postgres','postgres://`+id+`.example/db','verify-full','reader','`+string(authority)+`','active',`+ts+`)`)
	execRaw(t, db, `INSERT INTO rotations (id, org_id, project_id, environment_id, provider_id, key_id, username_key_id, interval_seconds, revocation_delay_seconds, authority_principal_id, created_by, state, next_run_at, generation, created_at, updated_at) VALUES ('`+id+`','`+org+`','`+project+`','`+env+`','dpr_`+id+`','rk_`+id+`_pw','rk_`+id+`_user',86400,3600,'`+string(authority)+`','`+string(authority)+`','active',`+ts+`,1,`+ts+`,`+ts+`)`)
}

func rotationRow(t *testing.T, db *store.DB, id string) string {
	t.Helper()
	return queryString(t, db, `SELECT state || '/' || COALESCE(halt_reason,'') || '/' || CAST(generation AS TEXT) FROM rotations WHERE id='`+id+`'`)
}

// An org incident lists and halts the rotation of a member that was contained
// before it opened, active or paused, and does not list the account again. After
// the release nothing runs until an explicit resume.
func TestIncidentOrgHaltsAnAlreadyContainedMembersRotation(t *testing.T) {
	t.Parallel()
	for _, start := range []string{store.RotationStateActive, store.RotationStatePaused} {
		t.Run(start, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				r := newRotationIncident(t, db)
				r.x.cycle(r.rot.ID)
				if start == store.RotationStatePaused {
					if _, err := r.x.transition(r.x.actor, "pause", r.rot.ID); err != nil {
						t.Fatal(err)
					}
				}
				r.w.containMember(t, incResponder, alice)
				if got := r.state(t); got != start {
					t.Fatalf("the rotation is %q before the org incident, want %q", got, start)
				}
				id := r.w.openOrg(t, incResponder)
				items := r.w.itemMap(t, incResponder, id)
				if got := items[r.key()]; got != "pending/" {
					t.Errorf("the contained member's rotation item = %q, want pending", got)
				}
				if got, listed := items["account.contain|account|"+string(alice)]; listed {
					t.Errorf("the contained account is listed again: %q", got)
				}
				r.w.resume(t, incResponder, id)
				if got := r.w.itemMap(t, incResponder, id)[r.key()]; got != "done/" {
					t.Errorf("rotation item after resume = %q, want done", got)
				}
				if got := queryString(t, db, `SELECT state || '/' || COALESCE(halt_reason,'') FROM rotations WHERE id='`+r.rot.ID+`'`); got != "halted/incident_contained" {
					t.Errorf("rotation = %q, want halted/incident_contained", got)
				}
				if n := r.w.correlated(t, "rotation.configured", id); n != 1 {
					t.Errorf("%d halt events join the incident, want 1", n)
				}

				// Released before the next start: no run of its own accord.
				mints := r.x.effects("mint", "success")
				releaseContainmentForTest(t, db, alice)
				r.x.advance(25 * time.Hour)
				r.x.drain()
				if got := r.state(t); got != store.RotationStateHalted || r.x.effects("mint", "success") != mints {
					t.Errorf("after the release: state %q, mints %d -> %d; want halted and none", got, mints, r.x.effects("mint", "success"))
				}
				// The resume is the operator's own explicit act.
				if _, err := r.x.transition(r.x.session(alice, true), "resume", r.rot.ID); err != nil {
					t.Fatalf("resume after the release: %v", err)
				}
				r.x.advance(25 * time.Hour)
				r.x.drain()
				if got := r.state(t); got != store.RotationStateActive || r.x.effects("mint", "success") == mints {
					t.Errorf("after the resume: state %q, mints %d -> %d; want active and a new mint", got, mints, r.x.effects("mint", "success"))
				}
			})
		})
	}
}

// Opening the incident again, after it contained the member itself, adds nothing
// for that member and resets nothing.
func TestIncidentOrgReopenAddsNoItemForAMemberItContained(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		id := r.w.openOrg(t, incResponder)
		r.w.resume(t, incResponder, id)
		if got := r.w.containmentState(t, alice); got != "contained" {
			t.Fatalf("alice is %q, want contained", got)
		}
		before := r.w.itemMap(t, incResponder, id)
		v, err := r.w.svc.Open(t.Context(), r.w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeOrg, Scope: domain.Scope{Org: orgA}})
		if err != nil {
			t.Fatal(err)
		}
		if v.Incident.ID != id || !v.Reopened || v.Added != 0 {
			t.Errorf("reopen = %s reopened=%v added=%d, want the same incident with nothing added", v.Incident.ID, v.Reopened, v.Added)
		}
		after := r.w.itemMap(t, incResponder, id)
		for _, key := range []string{r.key(), "account.contain|account|" + string(alice)} {
			if before[key] != "done/" || after[key] != "done/" {
				t.Errorf("%s = %q, then %q; want done twice", key, before[key], after[key])
			}
			owner, object, _ := strings.Cut(key, "|")
			_, object, _ = strings.Cut(object, "|")
			if n := queryInt(t, db, `SELECT COUNT(*) FROM incident_items WHERE incident_id='`+id+`' AND owner_function='`+owner+`' AND object_id='`+object+`'`); n != 1 {
				t.Errorf("%d items for %s, want 1", n, key)
			}
		}
	})
}

// An incident already open picks up a contained member's rotation it has no item
// for when it is opened again, and only that.
func TestIncidentOrgReopenAddsAContainedMembersMissingRotation(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		id := r.w.openOrg(t, incResponder)
		r.w.resume(t, incResponder, id)
		seedRotation(t, db, "rot_late", "org_a", "prj_a1", "env_a1", alice)
		v, err := r.w.svc.Open(t.Context(), r.w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeOrg, Scope: domain.Scope{Org: orgA}})
		if err != nil {
			t.Fatal(err)
		}
		if v.Incident.ID != id || v.Added != 1 {
			t.Errorf("reopen = %s added=%d, want the same incident with the one rotation added", v.Incident.ID, v.Added)
		}
		r.w.resume(t, incResponder, id)
		if got := r.w.itemMap(t, incResponder, id)["rotation.halt|rotation|rot_late"]; got != "done/" {
			t.Errorf("late rotation item = %q, want done", got)
		}
		if got := rotationRow(t, db, "rot_late"); !strings.HasPrefix(got, "halted/incident_contained/") {
			t.Errorf("late rotation = %q, want halted", got)
		}
	})
}

// A contained member whose rotations were listed is not also named as unreached,
// although its rule makes it a candidate a second time, after the cut. org_b's
// candidates run usr_b1, usr_b2, usr_bob, its responder, then usr_b1 by its rule: a
// budget of 17 lists the first three (5 + 5 + 4 lookups), cuts at the responder and
// pays for checking the rest.
func TestIncidentOrgTruncationTailSkipsAContainedMemberAlreadyListed(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		seedContainMember(t, db, "usr_b1", [2]string{"read", "'org_b'"})
		seedContainMember(t, db, "usr_b2", [2]string{"read", "'org_b'"})
		execRaw(t, db, `INSERT INTO rules (id, principal_id, capability, org_id, env_mode, key_mode, created_by, created_at) VALUES ('rul_b1', 'usr_b1', 'read', 'org_b', 'all', 'all', 'usr_alice', `+ts+`)`)
		seedRotation(t, db, "rot_b1", "org_b", "prj_b1", "env_b1", "usr_b1")
		execRaw(t, db, `UPDATE principals SET containment_state='contained' WHERE id='usr_b1'`)
		w.svc.MaxLookups = 17
		v, err := w.svc.Open(t.Context(), w.as(incOrgB), service.IncidentTarget{Kind: domain.IncidentScopeOrg, Scope: domain.Scope{Org: "org_b"}})
		if err != nil {
			t.Fatal(err)
		}
		items := w.itemMap(t, incOrgB, v.Incident.ID)
		if got := items["rotation.halt|rotation|rot_b1"]; got != "pending/" {
			t.Errorf("the contained member's rotation = %q, want pending", got)
		}
		truncated := []string{}
		for k, o := range items {
			if o == "unknown/enumeration_truncated" {
				truncated = append(truncated, k)
			}
		}
		if len(truncated) != 1 || !strings.HasPrefix(truncated[0], "account.contain|") || !strings.HasSuffix(truncated[0], "|org_b") {
			t.Errorf("truncation rows = %v, want only the account cut at org_b", truncated)
		}
	})
}

// A restricted member is not selected, contained or not: A2 does not list it.
func TestIncidentOrgOpenSkipsAContainedMemberPrivacyRestricted(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		r.w.containMember(t, incResponder, alice)
		restrictPrincipal(t, db, alice)
		before := rotationRow(t, db, r.rot.ID)
		id := r.w.openOrg(t, incResponder)
		if got, listed := r.w.itemMap(t, incResponder, id)[r.key()]; listed {
			t.Errorf("a restricted member's rotation is listed: %q", got)
		}
		r.w.resume(t, incResponder, id)
		if got := rotationRow(t, db, r.rot.ID); got != before {
			t.Errorf("rotation = %q, want %q untouched", got, before)
		}
	})
}

// The halt never leaves the incident's org: not for the contained person's own
// rotation in another org, not for another org's contained member, and not for a
// contained account that has no grant or rule in this org.
func TestIncidentOrgLeavesOtherOrgsContainedMembersRotations(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_cm_b','`+string(alice)+`','read','org_b',`+ts+`)`)
		seedContainMember(t, db, "usr_orgb", [2]string{"read", "'org_b'"})
		seedRotation(t, db, "rot_cm_alice", "org_b", "prj_b1", "env_b1", alice)
		seedRotation(t, db, "rot_cm_other", "org_b", "prj_b1", "env_b1", "usr_orgb")
		seedRotation(t, db, "rot_cm_stray", "org_a", "prj_a1", "env_a1", "usr_orgb")
		r.w.containMember(t, incInstance, alice)
		r.w.containMember(t, incOrgB, "usr_orgb")
		others := []string{"rot_cm_alice", "rot_cm_other", "rot_cm_stray"}
		before := map[string]string{}
		for _, o := range others {
			before[o] = rotationRow(t, db, o)
		}
		id := r.w.openOrg(t, incResponder)
		items := r.w.itemMap(t, incResponder, id)
		if got := items[r.key()]; got != "pending/" {
			t.Errorf("the contained member's own rotation = %q, want pending", got)
		}
		for _, o := range others {
			if got, listed := items["rotation.halt|rotation|"+o]; listed {
				t.Errorf("%s is listed: %q", o, got)
			}
		}
		r.w.resume(t, incResponder, id)
		if got := r.state(t); got != store.RotationStateHalted {
			t.Errorf("own rotation = %q, want halted", got)
		}
		for _, o := range others {
			if got := rotationRow(t, db, o); got != before[o] {
				t.Errorf("%s = %q, want %q untouched", o, got, before[o])
			}
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE org_id='org_b' AND correlation_id='`+id+`'`); n != 0 {
			t.Errorf("%d events of the incident in org B, want none", n)
		}
	})
}

// Owner answer B1: rotation.halt needs credential-reset at the incident's org and
// does not read the footprint. An org responder halts the org's own rotation of a
// member whose containment it may not do, and cannot touch that person's rotation
// in another org.
func TestIncidentOrgHaltsOnlyItsOwnRotationOfAMemberItCannotContain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, capability, org string }{
		{"several_orgs", "read", "'org_b'"},
		{"instance_capability", "instance-config", "NULL"},
	} {
		t.Run(c.name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				r := newRotationIncident(t, db)
				execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_b1','`+string(alice)+`','`+c.capability+`',`+c.org+`,`+ts+`)`)
				seedRotation(t, db, "rot_b1", "org_b", "prj_b1", "env_b1", alice)
				before := rotationRow(t, db, "rot_b1")
				id := r.w.openOrg(t, incResponder)
				if got, listed := r.w.itemMap(t, incResponder, id)["rotation.halt|rotation|rot_b1"]; listed {
					t.Errorf("the org B rotation is listed: %q", got)
				}
				r.w.resume(t, incResponder, id)
				items := r.w.itemMap(t, incResponder, id)
				if got := items["account.contain|account|"+string(alice)]; !strings.HasPrefix(got, "blocked/") {
					t.Errorf("contain item = %q, want blocked", got)
				}
				if got := r.w.containmentState(t, alice); got != "none" {
					t.Errorf("alice is %q, want none", got)
				}
				if got := items[r.key()]; got != "done/" || r.state(t) != store.RotationStateHalted {
					t.Errorf("own rotation: item %q, state %q; want done and halted", got, r.state(t))
				}
				for _, scope := range []string{"org_b/prj_b1/env_b1", r.scope()} {
					r.w.ownerRefusedNotFound(t, incResponder, id, domain.OwnerRotationHalt, domain.ObjectKindRotation, "rot_b1", scope)
				}
				if res, err := r.w.svc.Owners[domain.OwnerRotationHalt](t.Context(), r.w.as(incOrgB), authz.IncidentItem{IncidentID: id, OwnerFunction: domain.OwnerRotationHalt, ObjectKind: domain.ObjectKindRotation, ObjectID: r.rot.ID, Scope: r.scope()}); !errors.Is(err, domain.ErrNotFound) {
					t.Errorf("an org B holder on the org A incident = %v, %v, want not found", res, err)
				}
				if got := rotationRow(t, db, "rot_b1"); got != before {
					t.Errorf("org B rotation = %q, want %q untouched", got, before)
				}
				if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE org_id='org_b' AND correlation_id='`+id+`'`); n != 0 {
					t.Errorf("%d events of the incident in org B, want none", n)
				}
			})
		})
	}
}

// While its authority person is contained a rotation cannot be resumed by another
// fully authorized operator either, paused or halted by the incident. After the
// release that operator can.
func TestRotationResumeByAnotherOperatorRefusedWhileTheAuthorityIsContained(t *testing.T) {
	t.Parallel()
	for _, halted := range []bool{false, true} {
		name := map[bool]string{false: "paused", true: "halted_by_incident"}[halted]
		t.Run(name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				r := newRotationIncident(t, db)
				operator := r.x.session(custodian, true)
				if _, err := r.x.transition(r.x.actor, "pause", r.rot.ID); err != nil {
					t.Fatal(err)
				}
				// Control: the operator may resume while the authority person is not contained.
				if _, err := r.x.transition(operator, "resume", r.rot.ID); err != nil {
					t.Fatalf("control resume: %v", err)
				}
				if _, err := r.x.transition(operator, "pause", r.rot.ID); err != nil {
					t.Fatal(err)
				}
				if halted {
					// One item only: a resume of the org incident would contain the operator too.
					id := r.w.openOrg(t, incResponder)
					if res := r.w.resumeOwner(t, incResponder, id, domain.OwnerRotationHalt, domain.ObjectKindRotation, r.rot.ID, r.scope()); res != service.OwnerConfirmed {
						t.Fatalf("rotation.halt = %v, want confirmed", res)
					}
				}
				r.w.containMember(t, incResponder, alice)
				// The row reads state/reason/generation: the prefix ends at the reason separator.
				want := map[bool]string{false: "paused//", true: "halted/incident_contained/"}[halted]
				if got := rotationRow(t, db, r.rot.ID); !strings.HasPrefix(got, want) {
					t.Fatalf("rotation = %q, want %s", got, want)
				}
				before := rotationRow(t, db, r.rot.ID)
				if _, err := r.x.transition(operator, "resume", r.rot.ID); !errors.Is(err, service.ErrRotationAuthorityLost) {
					t.Errorf("resume while the authority person is contained = %v, want authority lost", err)
				}
				if got := rotationRow(t, db, r.rot.ID); got != before {
					t.Errorf("a refused resume changed the rotation: %q -> %q", before, got)
				}
				releaseContainmentForTest(t, db, alice)
				if _, err := r.x.transition(operator, "resume", r.rot.ID); err != nil {
					t.Errorf("resume after the release: %v", err)
				}
			})
		})
	}
}

// An incident that lists a contained member's rotation closes like any other: the
// rotation is open until its halt and no residual after it. An incident that also
// lists the operator keeps their own account open, so it closes only with that one
// residual (ADR, Owner decisions: self-containment stays refused).
func TestIncidentOrgWithAContainedMembersRotationCloses(t *testing.T) {
	t.Parallel()
	for _, listsOperator := range []bool{false, true} {
		name := map[bool]string{false: "clean", true: "lists_the_operator"}[listsOperator]
		t.Run(name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				r := newRotationIncident(t, db)
				own := "account.contain|account|" + string(incResponder)
				if listsOperator {
					execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, email, email_verified_at, created_at) VALUES ('acc_iresp', '`+string(incResponder)+`', 'it-resp', 'Responder', 'it-resp@example.test', `+ts+`, `+ts+`)`)
				}
				r.w.releasableTarget(t)
				r.w.containMember(t, incResponder, alice)
				id := r.w.openOrg(t, incResponder)
				if _, listed := r.w.itemMap(t, incResponder, id)[own]; listed != listsOperator {
					t.Fatalf("the operator is listed = %v, want %v", listed, listsOperator)
				}
				if _, err := r.w.svc.Close(t.Context(), r.w.as(incResponder), id, false); !errors.Is(err, service.ErrIncidentOpenItems) {
					t.Errorf("clean close before the resume = %v, want open items", err)
				}
				r.w.resume(t, incResponder, id)
				r.w.releaseTarget(t, incResponder, id)
				open := []string{}
				items := r.w.itemMap(t, incResponder, id)
				for k, v := range items {
					if !strings.HasPrefix(v, "done/") && !strings.HasPrefix(v, "out_of_scope/") && !strings.HasPrefix(v, "attested/") {
						open = append(open, k)
					}
				}
				if got := items[r.key()]; got != "done/" {
					t.Errorf("the contained member's rotation = %q, want done", got)
				}
				if !listsOperator {
					if len(open) != 0 {
						t.Errorf("open after the resume: %v, want none", open)
					}
					v, err := r.w.svc.Close(t.Context(), r.w.as(incResponder), id, false)
					if err != nil || v.Incident.Status != domain.IncidentClosed {
						t.Errorf("clean close = %q, %v", v.Incident.Status, err)
					}
					return
				}
				if len(open) != 1 || open[0] != own {
					t.Errorf("open after the resume: %v, want only %s", open, own)
				}
				if _, err := r.w.svc.Close(t.Context(), r.w.as(incResponder), id, false); !errors.Is(err, service.ErrIncidentOpenItems) {
					t.Errorf("clean close with the operator's account open = %v, want it refused", err)
				}
				v, err := r.w.svc.Close(t.Context(), r.w.as(incResponder), id, true)
				if err != nil || v.Incident.Status != domain.IncidentClosedWithResiduals {
					t.Fatalf("close with residuals = %q, %v", v.Incident.Status, err)
				}
				closed := queryString(t, db, `SELECT CAST(payload AS TEXT) FROM audit_instance_events WHERE type='incident.closed' AND correlation_id='`+id+`'`)
				if res := r.w.itemIDByKey(t, incResponder, id, own); strings.Count(closed, `"itm_`) != 1 || !strings.Contains(closed, `"`+res+`"`) {
					t.Errorf("the close event's residuals are not exactly %s: %s", res, closed)
				}
			})
		})
	}
}

// A blocked item counts as open: when it is the only open item a clean close is
// refused and a close with residuals names it (#1538 review M1).
func TestIncidentCleanCloseRefusedWhenOnlyABlockedItemIsOpen(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_m1','`+string(alice)+`','read','org_b',`+ts+`)`)
		r.w.releasableTarget(t)
		id := r.w.openOrg(t, incResponder)
		r.w.resume(t, incResponder, id)
		r.w.releaseTarget(t, incResponder, id)
		contain := "account.contain|account|" + string(alice)
		open := []string{}
		for k, v := range r.w.itemMap(t, incResponder, id) {
			if !strings.HasPrefix(v, "done/") && !strings.HasPrefix(v, "out_of_scope/") && !strings.HasPrefix(v, "attested/") {
				open = append(open, k+" "+v)
			}
		}
		if len(open) != 1 || !strings.HasPrefix(open[0], contain+" blocked/") {
			t.Fatalf("open after the resume: %v, want only %s blocked", open, contain)
		}
		if _, err := r.w.svc.Close(t.Context(), r.w.as(incResponder), id, false); !errors.Is(err, service.ErrIncidentOpenItems) {
			t.Errorf("clean close with only a blocked item open = %v, want it refused", err)
		}
		v, err := r.w.svc.Close(t.Context(), r.w.as(incResponder), id, true)
		if err != nil || v.Incident.Status != domain.IncidentClosedWithResiduals {
			t.Fatalf("close with residuals = %q, %v", v.Incident.Status, err)
		}
		closed := queryString(t, db, `SELECT CAST(payload AS TEXT) FROM audit_instance_events WHERE type='incident.closed' AND correlation_id='`+id+`'`)
		if res := r.w.itemIDByKey(t, incResponder, id, contain); strings.Count(closed, `"itm_`) != 1 || !strings.Contains(closed, `"`+res+`"`) {
			t.Errorf("the close event's residuals are not exactly %s: %s", res, closed)
		}
	})
}
