package isolation

import (
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/dynamic"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// untilExtend drives a rotation whose mints fail until the executor reaches the
// extension of the delivered credential and reached reports it.
func (x *rotExec) untilExtend(reached func() bool) {
	x.t.Helper()
	x.ctl.set(func() { x.ctl.createErr = dynamic.ErrUnreachable })
	for i := 0; i < 100 && !reached(); i++ {
		x.advance(30 * time.Minute)
		x.drain()
	}
	if !reached() {
		x.t.Fatal("the delivered credential never fell due for an extension")
	}
}

// A halt, pause or hold that lands after the extend's first check, while the
// provider is being opened, stops the call and closes the intent as skipped (#1649).
func TestRotationExtendStopsForAHaltWhileTheProviderOpens(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]string{
		"halt":  "state='halted', halt_reason='incident_contained', generation=generation+1, next_run_at=NULL",
		"pause": "state='paused', generation=generation+1, next_run_at=NULL",
		"hold":  "restore_hold=TRUE",
	} {
		t.Run(name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				x := newRotExec(t, db)
				rot := x.create(rotPasswordKey, rotUsernameKey)
				x.cycle(rot.ID)
				stopped := false
				inner := x.exec.ProviderFactory
				x.exec.ProviderFactory = func(kind dynamic.Kind, origin, mode, secret string) (dynamic.Provider, error) {
					if !stopped && x.effects("extend", "open") == 1 {
						stopped = true
						execRaw(t, db, "UPDATE rotations SET "+set+" WHERE id='"+rot.ID+"'")
					}
					return inner(kind, origin, mode, secret)
				}
				x.untilExtend(func() bool { return stopped })
				if n := x.ctl.count("extend:"); n != 0 {
					t.Fatalf("%d extend calls after the %s, want none", n, name)
				}
				if x.effects("extend", "open") != 0 || x.effects("extend", "failure") != 1 {
					t.Fatal("the extend intent was not closed as skipped")
				}
				if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE payload LIKE '%"error_code":"extend_skipped"%'`); n != 1 {
					t.Fatalf("%d skipped outcomes, want 1", n)
				}
				if name == "hold" {
					// The run stayed due: the release alone brings the extension.
					execRaw(t, db, "UPDATE rotations SET restore_hold=FALSE WHERE id='"+rot.ID+"'")
					x.drain()
					if n := x.ctl.count("extend:"); n != 1 {
						t.Fatalf("%d extend calls after the release, want 1", n)
					}
					return
				}
				x.advance(100 * time.Hour)
				x.drain()
				if n := x.ctl.count("extend:"); n != 0 {
					t.Fatalf("%d extend calls later, want none", n)
				}
			})
		})
	}
}

// assertPossiblyUntil requires a view that names the recorded expiry and, a slack
// later, the one the unsettled extend may set.
func assertPossiblyUntil(t *testing.T, view service.RotationView, recorded string) {
	t.Helper()
	if view.CredentialExpiresAt != recorded {
		t.Errorf("credential_expires_at = %q, want the recorded %q", view.CredentialExpiresAt, recorded)
	}
	if view.CredentialPossiblyUntil == "" {
		t.Fatal("no possibly-until expiry while the extend is unsettled")
	}
	if got := mustParseStamp(t, view.CredentialPossiblyUntil).Sub(mustParseStamp(t, recorded)); got != 24*time.Hour {
		t.Errorf("possibly-until is %v after the recorded expiry, want 24h", got)
	}
}

const possiblyAudit = `SELECT COUNT(*) FROM audit_tenant_events WHERE type='rotation.configured' AND payload LIKE '%"credential_expires_possibly_until":%' AND payload LIKE `

// A pause or delete that lands at the extend call reports the expiry that extend
// may set, in the reply, in a list and in the audit row (#1661).
func TestRotationStopDuringExtendReportsPossiblyUntil(t *testing.T) {
	t.Parallel()
	for verb, action := range map[string]string{"pause": "paused", "delete": "deleted"} {
		t.Run(verb, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				x := newRotExec(t, db)
				rot := x.create(rotPasswordKey, rotUsernameKey)
				x.cycle(rot.ID)
				recorded := x.state(rot.ID).CredentialExpiresAt
				var reply service.RotationView
				var listed []service.RotationView
				done := false
				x.ctl.set(func() {
					x.ctl.at = func(point, _ string) {
						if point != "extend:before" || done {
							return
						}
						done = true
						view, err := x.transition(x.actor, verb, rot.ID)
						if err != nil {
							t.Errorf("%s: %v", verb, err)
							return
						}
						reply = view
						page, err := x.svc.List(tctx(t), x.actor, x.scope, service.RotationListRequest{IncludeDisabled: true})
						if err != nil {
							t.Errorf("list: %v", err)
							return
						}
						listed = page.Items
					}
				})
				x.untilExtend(func() bool { return done })
				assertPossiblyUntil(t, reply, recorded)
				if len(listed) != 1 {
					t.Fatalf("%d rotations listed, want 1", len(listed))
				}
				assertPossiblyUntil(t, listed[0], recorded)
				if n := queryInt(t, db, possiblyAudit+`'%"action":"`+action+`"%'`); n != 1 {
					t.Errorf("%d %s audit rows name the possibly-until expiry, want 1", n, action)
				}
				settled := x.state(rot.ID)
				if settled.CredentialExpiresAt != reply.CredentialPossiblyUntil || settled.CredentialPossiblyUntil != "" {
					t.Errorf("settled expiry %q (possibly %q), want %q", settled.CredentialExpiresAt, settled.CredentialPossiblyUntil, reply.CredentialPossiblyUntil)
				}
			})
		})
	}
}

// An extend of unknown outcome stays unsettled until a later one succeeds.
func TestRotationAmbiguousExtendStaysPossiblyUntil(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		x := newRotExec(t, db)
		rot := x.create(rotPasswordKey, rotUsernameKey)
		x.cycle(rot.ID)
		recorded := x.state(rot.ID).CredentialExpiresAt
		x.ctl.set(func() { x.ctl.extendErr = dynamic.ErrAmbiguous })
		x.untilExtend(func() bool { return x.ctl.count("extend:") > 0 })
		assertPossiblyUntil(t, x.state(rot.ID), recorded)
		x.ctl.set(func() { x.ctl.extendErr = nil })
		for i := 0; i < 20 && x.effects("extend", "success") == 0; i++ {
			x.advance(30 * time.Minute)
			x.drain()
		}
		if got := x.state(rot.ID); x.effects("extend", "success") == 0 || got.CredentialPossiblyUntil != "" {
			t.Fatalf("after a successful extend: possibly-until %q, want none", got.CredentialPossiblyUntil)
		}
	})
}

// The same for an incident halt, on its audit row.
func TestRotationIncidentHaltDuringExtendAuditsPossiblyUntil(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		r.x.cycle(r.rot.ID)
		done := false
		r.x.ctl.set(func() {
			r.x.ctl.at = func(point, _ string) {
				if point != "extend:before" || done {
					return
				}
				done = true
				r.w.containMember(t, incResponder, alice)
				r.w.resume(t, incResponder, r.w.openOrg(t, incResponder))
			}
		})
		r.x.untilExtend(func() bool { return done })
		if n := queryInt(t, db, possiblyAudit+`'%"action":"halted"%'`); n != 1 {
			t.Errorf("%d halt audit rows name the possibly-until expiry, want 1", n)
		}
	})
}
