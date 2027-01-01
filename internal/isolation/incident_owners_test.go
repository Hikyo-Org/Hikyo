package isolation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// Incident owner functions (#1039 S3, #1471): the real owners driven through
// the ledger on both engines. Only a re-read that shows the target state writes
// done, and release never revives anything.

const keyContain = "account.contain|account|usr_itarget"

func (w *incidentWorld) realOwners() {
	w.svc.Owners = service.NewIncidentOwners(w.svc, service.IncidentOwnerServices{
		Identities: &service.Identities{DB: w.db},
		Invites:    &service.EmailInvitations{DB: w.db},
		SCIM:       &service.SCIM{DB: w.db},
		Dynamic:    &service.Dynamic{DB: w.db},
		Adapters:   &service.Adapters{DB: w.db},
	})
}

// rotationView reads the one rotation item of an incident through ItemViews.
func (w *incidentWorld) rotationView(t *testing.T, actor domain.PrincipalID, incident, rotation string) service.IncidentItemView {
	t.Helper()
	views, err := w.svc.ItemViews(t.Context(), w.as(actor), incident, "", 500, false)
	if err != nil {
		t.Fatalf("item views: %v", err)
	}
	for _, v := range views {
		if v.ObjectKind == "rotation" && v.ObjectID == rotation {
			return v
		}
	}
	t.Fatalf("no rotation item %s in the incident", rotation)
	return service.IncidentItemView{}
}

func (w *incidentWorld) resume(t *testing.T, actor domain.PrincipalID, id string) service.ResumeResult {
	t.Helper()
	res, err := w.svc.Resume(t.Context(), w.as(actor), id, "", nil)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	return res
}

// callOwner runs one owner function directly for an item an open incident of the
// actor's org carries. The ledger row is not needed: an owner trusts only the
// incident id and the object it names.
func (w *incidentWorld) callOwner(t *testing.T, actor domain.PrincipalID, incident, owner, kind, id, scope string) service.IncidentOwnerResult {
	t.Helper()
	res, err := w.callOwnerErr(t, actor, incident, owner, kind, id, scope)
	if err != nil {
		t.Fatalf("%s on %s: %v", owner, id, err)
	}
	return res
}

// callOwnerErr is callOwner returning the owner's error instead of failing on it.
func (w *incidentWorld) callOwnerErr(t *testing.T, actor domain.PrincipalID, incident, owner, kind, id, scope string) (service.IncidentOwnerResult, error) {
	t.Helper()
	fn := w.svc.Owners[owner]
	if fn == nil {
		t.Fatalf("no owner registered for %s", owner)
	}
	return fn(t.Context(), w.as(actor), w.ledgerItem(t, incident, owner, kind, id, scope))
}

// ledgerItem is the item an owner is handed: the incident's own ledger row for the
// object when it has one (the account owner re-reads its row), else a bare item.
func (w *incidentWorld) ledgerItem(t *testing.T, incident, owner, kind, id, scope string) authz.IncidentItem {
	t.Helper()
	item := authz.IncidentItem{IncidentID: incident, OwnerFunction: owner, ObjectKind: kind, ObjectID: id, Scope: scope}
	where := ` FROM incident_items WHERE incident_id='` + incident + `' AND owner_function='` + owner + `' AND object_kind='` + kind + `' AND object_id='` + id + `'`
	if queryInt(t, w.db, `SELECT COUNT(*)`+where) == 1 {
		item.ID = queryString(t, w.db, `SELECT id`+where)
		item.RowVersion = queryInt(t, w.db, `SELECT row_version`+where)
		if item.Scope == "" {
			item.Scope = queryString(t, w.db, `SELECT scope`+where)
		}
	}
	return item
}

func (w *incidentWorld) openOrg(t *testing.T, actor domain.PrincipalID) string {
	t.Helper()
	v, err := w.svc.Open(t.Context(), w.as(actor), service.IncidentTarget{Kind: domain.IncidentScopeOrg, Scope: domain.Scope{Org: orgA}})
	if err != nil {
		t.Fatalf("open org incident: %v", err)
	}
	return v.Incident.ID
}

func (w *incidentWorld) correlated(t *testing.T, typ, incident string) int64 {
	t.Helper()
	q := fmt.Sprintf(`SELECT (SELECT COUNT(*) FROM audit_tenant_events WHERE type='%s' AND correlation_id='%s') + (SELECT COUNT(*) FROM audit_instance_events WHERE type='%s' AND correlation_id='%s')`, typ, incident, typ, incident)
	return queryInt(t, w.db, q)
}

func (w *incidentWorld) containmentState(t *testing.T, p domain.PrincipalID) string {
	t.Helper()
	return queryString(t, w.db, `SELECT containment_state FROM principals WHERE id='`+string(p)+`'`)
}

// The delegation revoke confirms by one scoped lookup, so it holds in an org with
// more live delegations than a paged scan could read (20 pages of 500). An org
// incident has no single authority, so the fillers (another member's, sorting
// before the target) all sat in the old scan's way.
func TestIncidentOwnersRevokeConfirmsAmongManyLiveDelegations(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		inc := w.openOrg(t, incResponder)
		const rows = 10001
		cols := `org_id, project_id, env_id, prefix_hint, parent_session_id, provider_id, oauth2_provider_id, saml_provider_id, auth_method, authority_generation, credential_epoch, created_at, expires_at`
		// They appear once resume has checked the list, or it would stop for them.
		w.svc.AfterSnapshot = func() {
			if db.Engine() == store.EnginePostgres {
				execRaw(t, db, `INSERT INTO principals (id, kind, class, created_at) SELECT 'devp_fill_' || i, 'machine', 'developer', `+ts+` FROM generate_series(1, `+fmt.Sprint(rows)+`) AS i`)
				execRaw(t, db, `INSERT INTO developer_credentials (id, principal_id, authority_principal_id, verifier, `+cols+`) SELECT 'a_fill_' || i, 'devp_fill_' || i, '`+string(incLimited)+`', convert_to('v' || i, 'UTF8'), `+cols+` FROM developer_credentials, generate_series(1, `+fmt.Sprint(rows)+`) AS i WHERE id = 'devc_it'`)
			} else {
				series := `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ` + fmt.Sprint(rows) + `) `
				execRaw(t, db, series+`INSERT INTO principals (id, kind, class, created_at) SELECT 'devp_fill_' || i, 'machine', 'developer', `+ts+` FROM n`)
				execRaw(t, db, series+`INSERT INTO developer_credentials (id, principal_id, authority_principal_id, verifier, `+cols+`) SELECT 'a_fill_' || i, 'devp_fill_' || i, '`+string(incLimited)+`', CAST('v' || i AS BLOB), `+cols+` FROM developer_credentials, n WHERE id = 'devc_it'`)
			}
		}
		w.resume(t, incResponder, inc)
		if got := w.itemMap(t, incResponder, inc)[keyDevCred]; got != "done/" {
			t.Fatalf("delegation item = %q, want done", got)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM developer_credentials WHERE id = 'devc_it' AND revoked_at IS NULL`); n != 0 {
			t.Errorf("the target delegation survives the revoke")
		}
	})
}

func TestIncidentOwnersContainAccountEndToEnd(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		v := w.openAccount(t, incResponder)
		id := v.Incident.ID
		if got := w.itemMap(t, incResponder, id)[keyContain]; got != "pending/" {
			t.Fatalf("contain item = %q, want pending", got)
		}

		res := w.resume(t, incResponder, id)
		if res.Confirmed < 3 {
			t.Fatalf("resume = %+v, want contain, session and delegation confirmed", res)
		}
		wantItems(t, w.itemMap(t, incResponder, id), map[string]string{keyContain: "done/", keySession: "done/", keyDevCred: "done/"})

		if s := w.containmentState(t, incTarget); s != "contained" {
			t.Errorf("containment_state = %q, want contained", s)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM sessions WHERE principal_id='`+string(incTarget)+`'`); n != 0 {
			t.Errorf("%d sessions survive containment", n)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM developer_credentials WHERE id='devc_it' AND revoked_at IS NULL`); n != 0 {
			t.Errorf("developer delegation survives containment")
		}
		// Containment keeps grants: release never regrants (ADR O1, O4).
		if n := queryInt(t, db, `SELECT COUNT(*) FROM grants WHERE principal_id='`+string(incTarget)+`'`); n != 2 {
			t.Errorf("grants = %d, want the 2 originals kept", n)
		}
		if again := w.resume(t, incResponder, id); again.Examined != 0 {
			t.Errorf("second resume = %+v, want nothing examined", again)
		}
		// The delegation revocation joins the incident by correlation (ADR, Audit trail).
		if n := w.correlated(t, "identity.developer_credential_revoked", id); n == 0 {
			t.Errorf("no developer revocation event carries the incident id as correlation")
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type='incident.principal_contained' AND correlation_id='`+id+`' AND CAST(payload AS TEXT) LIKE '%`+string(incTarget)+`%'`); n != 1 {
			t.Errorf("principal_contained events for %s carrying the incident id = %d, want 1", incTarget, n)
		}
	})
}

// A refusal leaves the contain item open and the account uncontained: pending,
// never done, and the resume counts it as failed. The session and delegation
// items are independent owners and complete on their own (ADR, Concurrency).
func TestIncidentOwnerRefusesSelfContainment(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, email, email_verified_at, created_at) VALUES ('acc_iresp', '`+string(incResponder)+`', 'it-resp', 'Responder', 'it-resp@example.test', `+ts+`, `+ts+`)`)
		execRaw(t, db, `INSERT INTO sessions (id, principal_id, verifier, artifact, session_generation, credential_epoch, auth_method, factors, authenticated_at, created_at, last_seen_at, idle_expires_at, absolute_expires_at, source_ip, user_agent) `+
			`VALUES ('ses_it_resp', '`+string(incResponder)+`', `+blobLit(db, []byte("verifier-it-resp"))+`, 'cli', 1, 0, 'local', '[]', `+ts+`, `+ts+`, `+ts+`, '2099-01-01T00:00:00.000000Z', '2099-01-01T00:00:00.000000Z', '', '')`)
		v, err := w.svc.Open(t.Context(), w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: incResponder})
		if err != nil {
			t.Fatalf("open on own account: %v", err)
		}
		res := w.resume(t, incResponder, v.Incident.ID)
		if res.Failed != 1 {
			t.Errorf("resume = %+v, want the contain item failed", res)
		}
		if s := w.containmentState(t, incResponder); s == "contained" {
			t.Fatal("an operator contained their own account")
		}
		if got := w.itemMap(t, incResponder, v.Incident.ID)["account.contain|account|"+string(incResponder)]; got != "pending/owner_failed" {
			t.Errorf("self-containment item = %q, want pending/owner_failed", got)
		}
		// A refused item reads as refused, apart from one that has not run yet.
		views, err := w.svc.ItemViews(t.Context(), w.as(incResponder), v.Incident.ID, "", 500, false)
		if err != nil {
			t.Fatal(err)
		}
		refused := 0
		for _, view := range views {
			if view.Refused {
				refused++
			}
		}
		if refused != 1 {
			t.Errorf("refused items = %d, want the one containment", refused)
		}
		// The refusal is the contain owner's alone: session and delegation items are
		// independent owners and run on their own (ADR, Concurrency and fencing).
		if n := queryInt(t, db, `SELECT COUNT(*) FROM grants WHERE principal_id='`+string(incResponder)+`'`); n == 0 {
			t.Errorf("a refused containment removed the operator's grants")
		}
	})
}

func TestIncidentOwnerRefusesLastManager(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		// Make the target the only manage-members holder.
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE capability='manage-members')`)
		execRaw(t, db, `DELETE FROM grants WHERE capability='manage-members'`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_inc_mgr', '`+string(incTarget)+`', 'manage-members', 'org_a', `+ts+`)`)
		v := w.openAccount(t, incResponder)
		res := w.resume(t, incResponder, v.Incident.ID)
		if res.Failed != 1 {
			t.Errorf("resume = %+v, want the contain item failed", res)
		}
		if s := w.containmentState(t, incTarget); s == "contained" {
			t.Fatal("the last manage-members holder was contained")
		}
		got := w.itemMap(t, incResponder, v.Incident.ID)
		// Only the contain owner refuses: the session and delegation items are
		// independent owners, so they complete and the grants stay (ADR, Concurrency).
		wantItems(t, got, map[string]string{keyContain: "pending/owner_failed", keySession: "done/", keyDevCred: "done/"})
		if n := queryInt(t, db, `SELECT COUNT(*) FROM grants WHERE principal_id='`+string(incTarget)+`'`); n == 0 {
			t.Errorf("a refused containment removed the target's grants")
		}
	})
}

// An account incident whose account's footprint has moved, since the listing, to
// one other org that the operator does not hold. The containment's authorization
// at that org is refused with a masked not found, but the org is the one the
// footprint just read, so the item is blocked, as for a footprint across several
// orgs, never unknown. Nothing is written to the account.
func TestIncidentAccountContainBlocksAFootprintMovedToAnotherOrg(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		v, err := w.svc.Open(t.Context(), w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: incTarget})
		if err != nil {
			t.Fatal(err)
		}
		if v.Incident.OrgID != orgA {
			t.Fatalf("incident org = %q, want org_a", v.Incident.OrgID)
		}
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE principal_id='`+string(incTarget)+`')`)
		execRaw(t, db, `DELETE FROM grants WHERE principal_id='`+string(incTarget)+`'`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_it_moved', '`+string(incTarget)+`', 'read', 'org_b', `+ts+`)`)
		res, err := w.callOwnerErr(t, incResponder, v.Incident.ID, domain.OwnerAccountContain, domain.ObjectKindAccount, string(incTarget), "org_a")
		if res != service.OwnerBlocked || err != nil {
			t.Errorf("containing an account moved to another org = %v, %v; want blocked", res, err)
		}
		if s := w.containmentState(t, incTarget); s == "contained" {
			t.Errorf("a refused containment contained the account")
		}
	})
}

// ---- rotation.halt (#1471) -------------------------------------------------

type rotationIncident struct {
	x   *rotExec
	w   *incidentWorld
	rot service.RotationView
}

func newRotationIncident(t *testing.T, db *store.DB) rotationIncident {
	t.Helper()
	x := newRotExec(t, db)
	rot := x.create(rotPasswordKey, rotUsernameKey)
	w := newIncidentWorld(t, db)
	w.realOwners()
	execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, email, email_verified_at, created_at) VALUES ('acc_ialice', '`+string(alice)+`', 'it-alice', 'Alice', 'it-alice@example.test', `+ts+`, `+ts+`)`)
	return rotationIncident{x: x, w: w, rot: rot}
}

func (r rotationIncident) state(t *testing.T) string {
	t.Helper()
	return queryString(t, r.w.db, `SELECT state FROM rotations WHERE id='`+r.rot.ID+`'`)
}

func (r rotationIncident) key() string { return "rotation.halt|rotation|" + r.rot.ID }

func (r rotationIncident) scope() string {
	return string(orgA) + "/" + string(prjA1) + "/" + string(r.x.env)
}

func TestIncidentOwnerHaltsRotationsAndReleaseNeverResumes(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		v, err := r.w.svc.Open(t.Context(), r.w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: alice})
		if err != nil {
			t.Fatal(err)
		}
		id := v.Incident.ID
		if got := r.w.itemMap(t, incResponder, id)[r.key()]; got != "pending/" {
			t.Fatalf("rotation item = %q, want pending", got)
		}
		// The item view reads the rotation's own state live; nothing is stored.
		if got := r.w.rotationView(t, incResponder, id, r.rot.ID); got.ObjectState != store.RotationStateActive || got.Refused {
			t.Fatalf("before resume the view = state %q refused %v, want active and not refused", got.ObjectState, got.Refused)
		}
		r.w.resume(t, incResponder, id)
		if got := r.w.itemMap(t, incResponder, id)[r.key()]; got != "done/" {
			t.Fatalf("rotation item = %q, want done", got)
		}
		if got := r.w.rotationView(t, incResponder, id, r.rot.ID); got.ObjectState != store.RotationStateHalted {
			t.Fatalf("after resume the view state = %q, want halted", got.ObjectState)
		}
		if r.state(t) != store.RotationStateHalted {
			t.Fatalf("rotation state = %q, want halted", r.state(t))
		}
		if reason := queryString(t, db, `SELECT halt_reason FROM rotations WHERE id='`+r.rot.ID+`'`); reason != "incident_contained" {
			t.Errorf("halt reason = %q, want incident_contained", reason)
		}
		// The halt event joins the incident by correlation (ADR, Audit trail).
		if n := r.w.correlated(t, "rotation.configured", id); n == 0 {
			t.Errorf("the rotation halt event does not carry the incident id as correlation")
		}
		// Release of the principal never resumes the rotation. The release is a raw
		// UPDATE because the release service is a later slice. Beyond staying halted,
		// the halt must be untouched: same reason, same generation, and no run started
		// after the executor was given a full day to act on a principal whose
		// authority is back.
		generation := queryInt(t, db, `SELECT generation FROM rotations WHERE id='`+r.rot.ID+`'`)
		runs := queryInt(t, db, `SELECT COUNT(*) FROM rotation_runs WHERE rotation_id='`+r.rot.ID+`'`)
		execRaw(t, db, `UPDATE principals SET containment_state='none' WHERE id='`+string(alice)+`'`)
		r.x.advance(25 * 3600 * 1e9)
		r.x.drain()
		if r.state(t) != store.RotationStateHalted {
			t.Errorf("release resumed the rotation: %q", r.state(t))
		}
		if got := queryInt(t, db, `SELECT generation FROM rotations WHERE id='`+r.rot.ID+`'`); got != generation {
			t.Errorf("generation %d -> %d after release, want unchanged", generation, got)
		}
		if got := queryInt(t, db, `SELECT COUNT(*) FROM rotation_runs WHERE rotation_id='`+r.rot.ID+`'`); got != runs {
			t.Errorf("runs %d -> %d after release, want unchanged", runs, got)
		}
		if reason := queryString(t, db, `SELECT halt_reason FROM rotations WHERE id='`+r.rot.ID+`'`); reason != "incident_contained" {
			t.Errorf("halt reason %q after release, want incident_contained", reason)
		}
	})
}

// An account whose footprint spans two orgs, or none, needs an instance holder, who
// lists its rotations across orgs and halts them under the same credential-reset the
// incident was opened with.
func TestIncidentInstanceAccountIncidentListsAndHaltsRotations(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*testing.T, *store.DB){
		"two orgs": func(t *testing.T, db *store.DB) {
			execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_rot_b', '`+string(alice)+`', 'read', 'org_b', `+ts+`)`)
		},
		"no org": func(t *testing.T, db *store.DB) {
			execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE principal_id='`+string(alice)+`')`)
			execRaw(t, db, `DELETE FROM grants WHERE principal_id='`+string(alice)+`'`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				r := newRotationIncident(t, db)
				prepare(t, db)
				target := service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: alice}
				if _, err := r.w.svc.Open(t.Context(), r.w.as(incResponder), target); err == nil {
					t.Fatal("an org-scope responder opened an incident that spans orgs")
				}
				v, err := r.w.svc.Open(t.Context(), r.w.as(incInstance), target)
				if err != nil {
					t.Fatal(err)
				}
				if v.Incident.OrgID != "" {
					t.Fatalf("incident org = %q, want an instance-owned incident", v.Incident.OrgID)
				}
				if got := r.w.itemMap(t, incInstance, v.Incident.ID)[r.key()]; got != "pending/" {
					t.Fatalf("instance rotation item = %q, want pending (items: %v)", got, r.w.itemMap(t, incInstance, v.Incident.ID))
				}
				r.w.resume(t, incInstance, v.Incident.ID)
				if r.state(t) != store.RotationStateHalted {
					t.Errorf("rotation state = %q, want halted", r.state(t))
				}
			})
		})
	}
}

// Project and adapter scopes select no account, so they list no rotation of their own.
func TestIncidentProjectScopeListsNoRotation(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		v, err := r.w.svc.Open(t.Context(), r.w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeProject, Scope: domain.Scope{Org: orgA, Project: prjA1}})
		if err != nil {
			t.Fatal(err)
		}
		for k := range r.w.itemMap(t, incResponder, v.Incident.ID) {
			if strings.HasPrefix(k, "rotation.halt|") {
				t.Errorf("a project incident lists a rotation item %q", k)
			}
		}
	})
}

// The live state is read under the caller's own authority over the rotation's
// scope. A rotation the ledger names that no longer exists reads "gone"; one
// whose scope the caller cannot reach reads nothing at all, so the presentation
// read never tells a caller whether a rotation outside their reach exists
// (#1471 m8). The ledger row is edited directly: the scope and id columns are the
// only inputs the read takes from it.
func TestIncidentRotationViewGoneAndUnreadable(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		v, err := r.w.svc.Open(t.Context(), r.w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: alice})
		if err != nil {
			t.Fatal(err)
		}
		id := v.Incident.ID
		if got := r.w.rotationView(t, incResponder, id, r.rot.ID); got.ObjectState != store.RotationStateActive {
			t.Fatalf("a live rotation read %q, want active", got.ObjectState)
		}
		// Gone: the rotation row no longer exists.
		execRaw(t, db, `UPDATE incident_items SET object_id='rot_gone' WHERE incident_id='`+id+`' AND object_id='`+r.rot.ID+`'`)
		if got := r.w.rotationView(t, incResponder, id, "rot_gone"); got.ObjectState != "gone" {
			t.Errorf("a rotation that no longer exists read %q, want gone", got.ObjectState)
		}
		if got := r.w.rotationView(t, incResponder, id, "rot_gone"); got.Attestable {
			t.Errorf("a halt item must not be offered for attestation")
		}
		// Unreadable: the item's scope is an environment the caller holds nothing on.
		execRaw(t, db, `UPDATE incident_items SET scope='`+string(orgB)+`/`+string(prjB1)+`/`+string(envB1)+`' WHERE incident_id='`+id+`' AND object_id='rot_gone'`)
		if got := r.w.rotationView(t, incResponder, id, "rot_gone"); got.ObjectState != "" {
			t.Errorf("a rotation outside the caller's reach read %q, want nothing", got.ObjectState)
		}
		// A scope that does not parse reads nothing either.
		execRaw(t, db, `UPDATE incident_items SET scope='not-a-scope' WHERE incident_id='`+id+`' AND object_id='rot_gone'`)
		if got := r.w.rotationView(t, incResponder, id, "rot_gone"); got.ObjectState != "" {
			t.Errorf("a malformed scope read %q, want nothing", got.ObjectState)
		}
	})
}

// An org incident inherits the rotations of the accounts it selects (#1471 B).
func TestIncidentOrgListsAndHaltsSelectedMembersRotations(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		id := r.w.openOrg(t, incResponder)
		if got := r.w.itemMap(t, incResponder, id)[r.key()]; got != "pending/" {
			t.Fatalf("org incident rotation item = %q, want pending (items: %v)", got, r.w.itemMap(t, incResponder, id))
		}
		r.w.resume(t, incResponder, id)
		if r.state(t) != store.RotationStateHalted {
			t.Errorf("rotation state = %q, want halted", r.state(t))
		}
	})
}

// An item scoped to another org is refused for the incident's own org even when
// the operator holds the capability in both orgs: the owner never acts outside
// the org the incident was opened on.
func TestIncidentOwnerRefusesAnItemOutsideTheIncidentOrg(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		w := r.w
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_inc_resp_b', '`+string(incResponder)+`', 'credential-reset', 'org_b', `+ts+`)`)
		// A real org B rotation whose authority (alice) has a footprint in org A and
		// whose scope the responder can act in: only the org binding refuses it.
		execRaw(t, db, `INSERT INTO dynamic_providers (id,org_id,project_id,kind,origin,tls_mode,grant_role,authority_principal_id,state,created_at) VALUES ('dpr_orgb_rot','org_b','prj_b1','postgres','postgres://orgb.example/db','verify-full','reader','`+string(alice)+`','active',`+ts+`)`)
		execRaw(t, db, `INSERT INTO rotations (id, org_id, project_id, environment_id, provider_id, key_id, username_key_id, interval_seconds, revocation_delay_seconds, authority_principal_id, created_by, state, next_run_at, generation, created_at, updated_at) VALUES ('rot_orgb','org_b','prj_b1','env_b1','dpr_orgb_rot','rk_orgb_pw','rk_orgb_user',86400,3600,'`+string(alice)+`','`+string(alice)+`','active',`+ts+`,1,`+ts+`,`+ts+`)`)
		orgInc := w.openOrg(t, incResponder)
		res, err := w.svc.Owners[domain.OwnerRotationHalt](t.Context(), w.as(incResponder), authz.IncidentItem{IncidentID: orgInc, OwnerFunction: domain.OwnerRotationHalt, ObjectKind: domain.ObjectKindRotation, ObjectID: "rot_orgb", Scope: "org_b/prj_b1/env_b1"})
		if !errors.Is(err, domain.ErrNotFound) || res == service.OwnerConfirmed {
			t.Errorf("an org B rotation on an org A incident = %v, %v, want ErrNotFound", res, err)
		}
		if got := queryString(t, db, `SELECT state FROM rotations WHERE id='rot_orgb'`); got != store.RotationStateActive {
			t.Errorf("a refused halt changed the org B rotation: %q", got)
		}
		if r.state(t) != store.RotationStateActive {
			t.Errorf("a refused halt changed the rotation: %q", r.state(t))
		}
	})
}

func TestIncidentRotationHaltNegativeControls(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		w := r.w
		run := func(actor domain.PrincipalID, incident string) service.IncidentOwnerResult {
			return w.callOwner(t, actor, incident, domain.OwnerRotationHalt, domain.ObjectKindRotation, r.rot.ID, r.scope())
		}
		// The authority is alice, not the incident's account: refused, untouched.
		other, err := w.svc.Open(t.Context(), w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: incTarget})
		if err != nil {
			t.Fatal(err)
		}
		if res, err := w.svc.Owners[domain.OwnerRotationHalt](t.Context(), w.as(incResponder), authz.IncidentItem{IncidentID: other.Incident.ID, OwnerFunction: domain.OwnerRotationHalt, ObjectKind: domain.ObjectKindRotation, ObjectID: r.rot.ID, Scope: r.scope()}); err == nil || res == service.OwnerConfirmed {
			t.Errorf("a rotation of another authority = %v, %v, want refused", res, err)
		}
		if r.state(t) != store.RotationStateActive {
			t.Fatalf("a refused halt changed the rotation: %q", r.state(t))
		}
		// An org B responder cannot reach an org A incident or its rotation.
		acc, err := w.svc.Open(t.Context(), w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: alice})
		if err != nil {
			t.Fatal(err)
		}
		if res, err := w.svc.Owners[domain.OwnerRotationHalt](t.Context(), w.as(incOrgB), authz.IncidentItem{IncidentID: acc.Incident.ID, OwnerFunction: domain.OwnerRotationHalt, ObjectKind: domain.ObjectKindRotation, ObjectID: r.rot.ID, Scope: r.scope()}); err == nil || res == service.OwnerConfirmed {
			t.Errorf("an org B responder = %v, %v, want refused", res, err)
		}
		if r.state(t) != store.RotationStateActive {
			t.Fatalf("a refused halt changed the rotation: %q", r.state(t))
		}
		// An org incident reaches only a rotation whose authority has a footprint in
		// that org: with the authority moved to a principal that has none there, the
		// halt is refused and the rotation untouched.
		orgInc := w.openOrg(t, incResponder)
		execRaw(t, db, `UPDATE rotations SET authority_principal_id='`+string(incOrgB)+`' WHERE id='`+r.rot.ID+`'`)
		if res, err := w.svc.Owners[domain.OwnerRotationHalt](t.Context(), w.as(incResponder), authz.IncidentItem{IncidentID: orgInc, OwnerFunction: domain.OwnerRotationHalt, ObjectKind: domain.ObjectKindRotation, ObjectID: r.rot.ID, Scope: r.scope()}); err == nil || res == service.OwnerConfirmed {
			t.Errorf("an org incident halted a rotation whose authority has no footprint in the org: %v, %v", res, err)
		}
		if r.state(t) != store.RotationStateActive {
			t.Fatalf("a refused halt changed the rotation: %q", r.state(t))
		}
		execRaw(t, db, `UPDATE rotations SET authority_principal_id='`+string(alice)+`' WHERE id='`+r.rot.ID+`'`)
		// A restore hold stays open: the rotation is not halted, and the held call
		// writes nothing (state, generation and halt reason unchanged).
		execRaw(t, db, `UPDATE rotations SET restore_hold=TRUE WHERE id='`+r.rot.ID+`'`)
		row := `SELECT state || '|' || generation || '|' || COALESCE(halt_reason, '') FROM rotations WHERE id='` + r.rot.ID + `'`
		held := queryString(t, db, row)
		if res := run(incResponder, acc.Incident.ID); res == service.OwnerConfirmed {
			t.Errorf("a restore-held rotation was confirmed")
		}
		if got := queryString(t, db, row); got != held {
			t.Errorf("a restore-held rotation changed: %q, was %q", got, held)
		}
		execRaw(t, db, `UPDATE rotations SET restore_hold=FALSE WHERE id='`+r.rot.ID+`'`)
		// A paused rotation is halted too, and a retry is idempotent.
		execRaw(t, db, `UPDATE rotations SET state='paused', next_run_at=NULL WHERE id='`+r.rot.ID+`'`)
		if res := run(incResponder, acc.Incident.ID); res != service.OwnerConfirmed || r.state(t) != store.RotationStateHalted {
			t.Errorf("paused rotation: result %v state %q, want confirmed and halted", res, r.state(t))
		}
		if res := run(incResponder, acc.Incident.ID); res != service.OwnerConfirmed {
			t.Errorf("retry = %v, want confirmed", res)
		}
		// A deleted rotation is confirmed: it schedules nothing.
		if res := w.callOwner(t, incResponder, acc.Incident.ID, domain.OwnerRotationHalt, domain.ObjectKindRotation, "rot_missing", r.scope()); res != service.OwnerConfirmed {
			t.Errorf("a missing rotation = %v, want confirmed", res)
		}
	})
}

// ---- tenant owners (M4) ----------------------------------------------------
//
// Each owner is run directly, for an item of an open org incident: confirmed on
// a live object, confirmed again on retry, confirmed on one already gone, and
// blocked, with the object untouched, for an operator without the owner's own
// capability (incLimited holds credential-reset only).

func TestIncidentOwnerMachineCredential(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by, org_id, project_id) VALUES ('mcr_it', 'sa_it', 'hikyo-token', `+blobLit(db, []byte("verifier-mcr-it"))+`, 'hk', 'indefinite', (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`, 'usr_itarget', (SELECT org_id FROM service_accounts WHERE id = 'sa_it'), (SELECT project_id FROM service_accounts WHERE id = 'sa_it'))`)
		inc := w.openOrg(t, incResponder)
		limited := w.openOrg(t, incLimited)
		const scope = "org_a/prj_a1"
		call := func(actor domain.PrincipalID, incident, id string) service.IncidentOwnerResult {
			return w.callOwner(t, actor, incident, domain.OwnerMachineCredential, domain.ObjectKindMachineCredential, id, scope)
		}
		live := func() int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM machine_credentials WHERE id='mcr_it' AND revoked_at IS NULL`)
		}
		// An absent id must find nothing, whatever else is live: a lookup that ignored the
		// id would hand back one of these (mcr_it, the first row, is still live here) and revoke or mistake it for the item.
		execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by, org_id, project_id) VALUES ('mcr_same_project', 'sa_it', 'hikyo-token', `+blobLit(db, []byte("verifier-mcr-same"))+`, 'hk', 'indefinite', (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`, 'usr_itarget', (SELECT org_id FROM service_accounts WHERE id = 'sa_it'), (SELECT project_id FROM service_accounts WHERE id = 'sa_it'))`)
		execRaw(t, db, `INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_it_b', 'machine', 'workload', `+ts+`)`)
		execRaw(t, db, `INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by) VALUES ('sa_it_b', 'mch_it_b', 'org_a', 'prj_a2', 'it-sa-b', 'workload', `+ts+`, 'usr_itarget')`)
		execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by, org_id, project_id) VALUES ('mcr_other_project', 'sa_it_b', 'hikyo-token', `+blobLit(db, []byte("verifier-mcr-other"))+`, 'hk', 'indefinite', (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`, 'usr_itarget', (SELECT org_id FROM service_accounts WHERE id = 'sa_it_b'), (SELECT project_id FROM service_accounts WHERE id = 'sa_it_b'))`)
		liveOthers := func() int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM machine_credentials WHERE id IN ('mcr_same_project','mcr_other_project') AND revoked_at IS NULL`)
		}
		if res := call(incResponder, inc, "mcr_missing"); res != service.OwnerConfirmed || liveOthers() != 2 || live() != 1 {
			t.Errorf("already gone = %v, live others = %d, want confirmed and both untouched", res, liveOthers())
		}
		if res := call(incLimited, limited, "mcr_it"); res != service.OwnerBlocked || live() != 1 {
			t.Fatalf("limited operator = %v live=%d, want blocked and untouched", res, live())
		}
		if res := call(incResponder, inc, "mcr_it"); res != service.OwnerConfirmed || live() != 0 {
			t.Fatalf("revoke = %v live=%d, want confirmed and revoked", res, live())
		}
		if res := call(incResponder, inc, "mcr_it"); res != service.OwnerConfirmed {
			t.Errorf("retry = %v, want confirmed", res)
		}
		// A credential of another project of the org is not this project's: it is not
		// found here, is not confirmed, and stays live.
		w.ownerRefusedNotFound(t, incResponder, inc, domain.OwnerMachineCredential, domain.ObjectKindMachineCredential, "mcr_other_project", scope)
		if liveOthers() != 2 {
			t.Errorf("a credential of another project changed: live others = %d", liveOthers())
		}
		// A credential deleted from the org holds no authority and is confirmed.
		execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by, org_id, project_id) VALUES ('mcr_deleted', 'sa_it', 'hikyo-token', `+blobLit(db, []byte("verifier-mcr-deleted"))+`, 'hk', 'indefinite', (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`, 'usr_itarget', (SELECT org_id FROM service_accounts WHERE id = 'sa_it'), (SELECT project_id FROM service_accounts WHERE id = 'sa_it'))`)
		execRaw(t, db, `DELETE FROM machine_credentials WHERE id='mcr_deleted'`)
		if res := call(incResponder, inc, "mcr_deleted"); res != service.OwnerConfirmed {
			t.Errorf("a deleted credential = %v, want confirmed", res)
		}
	})
}

func TestIncidentOwnerEmailInvitation(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		execRaw(t, db, `INSERT INTO org_email_invitations (id, org_id, email, template, inviter_principal_id, account_id, token_verifier, credential_epoch, created_at, expires_at) VALUES ('ein_it', 'org_a', 'inv-it@example.test', 'viewer', 'usr_irsp', NULL, `+blobLit(db, []byte("verifier-ein-it"))+`, 0, `+ts+`, '2099-01-01T00:00:00.000000Z')`)
		inc := w.openOrg(t, incResponder)
		limited := w.openOrg(t, incLimited)
		call := func(actor domain.PrincipalID, incident, id string) service.IncidentOwnerResult {
			return w.callOwner(t, actor, incident, domain.OwnerEmailInvitation, domain.ObjectKindEmailInvitation, id, "org_a")
		}
		present := func() int64 { return queryInt(t, db, `SELECT COUNT(*) FROM org_email_invitations WHERE id='ein_it'`) }
		if res := call(incLimited, limited, "ein_it"); res != service.OwnerBlocked || present() != 1 {
			t.Fatalf("limited operator = %v present=%d, want blocked and untouched", res, present())
		}
		if res := call(incResponder, inc, "ein_it"); res != service.OwnerConfirmed || present() != 0 {
			t.Fatalf("revoke = %v present=%d, want confirmed and deleted", res, present())
		}
		if res := call(incResponder, inc, "ein_it"); res != service.OwnerConfirmed {
			t.Errorf("retry = %v, want confirmed", res)
		}
		if res := call(incResponder, inc, "ein_missing"); res != service.OwnerConfirmed {
			t.Errorf("already gone = %v, want confirmed", res)
		}
	})
}

func TestIncidentOwnerSCIMCredential(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		execRaw(t, db, `INSERT INTO scim_bindings(id,org_id,provider_kind,provider_id,provider_slug,provider_issuer,subject_source,connection_principal_id,created_at) VALUES ('sbn_it','org_a','oidc','sbn_it','sbn_it','https://idp.example','externalId','mch_it',`+ts+`)`)
		execRaw(t, db, `INSERT INTO scim_credentials (id, org_id, binding_id, principal_id, verifier, credential_epoch, created_at) VALUES ('scc_it','org_a','sbn_it','mch_it',`+blobLit(db, []byte("verifier-scc-it"))+`, (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`)`)
		inc := w.openOrg(t, incResponder)
		limited := w.openOrg(t, incLimited)
		call := func(actor domain.PrincipalID, incident, id string) service.IncidentOwnerResult {
			return w.callOwner(t, actor, incident, domain.OwnerSCIMCredential, domain.ObjectKindSCIMCredential, id, "org_a")
		}
		live := func() int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM scim_credentials WHERE id='scc_it' AND revoked_at IS NULL`)
		}
		if res := call(incLimited, limited, "scc_it"); res != service.OwnerBlocked || live() != 1 {
			t.Fatalf("limited operator = %v live=%d, want blocked and untouched", res, live())
		}
		if res := call(incResponder, inc, "scc_it"); res != service.OwnerConfirmed || live() != 0 {
			t.Fatalf("revoke = %v live=%d, want confirmed and revoked", res, live())
		}
		if res := call(incResponder, inc, "scc_it"); res != service.OwnerConfirmed {
			t.Errorf("retry = %v, want confirmed", res)
		}
		if res := call(incResponder, inc, "scc_missing"); res != service.OwnerConfirmed {
			t.Errorf("already gone = %v, want confirmed", res)
		}
	})
}

// A lease is revoked by the provider worker, so the owner only queues it: an
// active lease stays unconfirmed (revoking) and a retry queues nothing more.
func TestIncidentOwnerLease(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		seedIncidentLeases(t, db)
		inc := w.openOrg(t, incResponder)
		limited := w.openOrg(t, incLimited)
		const scope = "org_a/prj_a1/env_a1"
		call := func(actor domain.PrincipalID, incident, id string) service.IncidentOwnerResult {
			return w.callOwner(t, actor, incident, domain.OwnerLeaseRevoke, domain.ObjectKindLease, id, scope)
		}
		state := func(id string) string {
			return queryString(t, db, `SELECT state FROM dynamic_leases WHERE id='`+id+`'`)
		}
		if res := call(incLimited, limited, "lse_it_01"); res != service.OwnerBlocked || state("lse_it_01") != "active" {
			t.Fatalf("limited operator = %v state=%s, want blocked and untouched", res, state("lse_it_01"))
		}
		if res := call(incResponder, inc, "lse_it_01"); res != service.OwnerUnconfirmed || state("lse_it_01") != "revoking" {
			t.Fatalf("active lease = %v state=%s, want queued (unconfirmed, revoking)", res, state("lse_it_01"))
		}
		if res := call(incResponder, inc, "lse_it_01"); res != service.OwnerUnconfirmed || state("lse_it_01") != "revoking" {
			t.Errorf("retry = %v state=%s, want still revoking and not confirmed", res, state("lse_it_01"))
		}
		if res := call(incResponder, inc, "lse_it_02"); res != service.OwnerConfirmed {
			t.Errorf("a revoked lease = %v, want confirmed", res)
		}
		if res := call(incResponder, inc, "lse_it_missing"); res != service.OwnerConfirmed {
			t.Errorf("already gone = %v, want confirmed", res)
		}
	})
}

func TestIncidentOwnerAdapterTargetPause(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		execRaw(t, db, `INSERT INTO adapters (id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) VALUES ('adp_it','org_a','prj_a1','forgejo','https://git.example','usr_alice','active',`+ts+`)`)
		execRaw(t, db, `INSERT INTO adapter_targets (id,org_id,project_id,environment_id,adapter_id,destination_kind,destination_owner,destination_name,destination_id,name_prefix,generation,state,sync_status,created_at) VALUES ('tgt_it','org_a','prj_a1','env_a1','adp_it','repository','acme','app',41,'',1,'active','converged',`+ts+`)`)
		inc := w.openOrg(t, incResponder)
		limited := w.openOrg(t, incLimited)
		call := func(actor domain.PrincipalID, incident, id string) service.IncidentOwnerResult {
			return w.callOwner(t, actor, incident, domain.OwnerAdapterTargetPause, domain.ObjectKindAdapterTarget, id, "org_a/prj_a1")
		}
		paused := func() int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM adapter_targets WHERE id='tgt_it' AND paused_at IS NOT NULL`)
		}
		if res := call(incLimited, limited, "tgt_it"); res != service.OwnerBlocked || paused() != 0 {
			t.Fatalf("limited operator = %v paused=%d, want blocked and untouched", res, paused())
		}
		if res := call(incResponder, inc, "tgt_it"); res != service.OwnerConfirmed || paused() != 1 {
			t.Fatalf("pause = %v paused=%d, want confirmed and paused", res, paused())
		}
		if res := call(incResponder, inc, "tgt_it"); res != service.OwnerConfirmed {
			t.Errorf("retry = %v, want confirmed", res)
		}
		if res := call(incResponder, inc, "tgt_missing"); res != service.OwnerConfirmed {
			t.Errorf("already gone = %v, want confirmed", res)
		}
	})
}

// The lease and target owners treat not-found as absent, but the authorizer masks
// a lost grant as not found too. The two predicates they confirm absence with
// authorize first, so absent is true only for an authorized caller and a missing
// row; a caller without authority is ErrUnauthorized, and a store failure is its
// own error, never absence.
func TestIncidentAbsencePredicatesAuthorizeFirst(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		seedIncidentLeases(t, db)
		execRaw(t, db, `INSERT INTO adapters (id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) VALUES ('adp_it','org_a','prj_a1','forgejo','https://git.example','usr_alice','active',`+ts+`)`)
		execRaw(t, db, `INSERT INTO adapter_targets (id,org_id,project_id,environment_id,adapter_id,destination_kind,destination_owner,destination_name,destination_id,name_prefix,generation,state,sync_status,created_at) VALUES ('tgt_it','org_a','prj_a1','env_a1','adp_it','repository','acme','app',41,'',1,'active','converged',`+ts+`)`)
		dyn, adp := &service.Dynamic{DB: db}, &service.Adapters{DB: db}
		leaseScope := domain.Scope{Org: "org_a", Project: "prj_a1", Env: "env_a1"}
		projectScope := domain.Scope{Org: "org_a", Project: "prj_a1"}
		holder, stranger := w.as(incResponder), w.as(incOrgB)

		lease := func(a service.Actor, id string) (string, bool, error) {
			return dyn.LeaseStateIfAuthorized(t.Context(), a, leaseScope, id)
		}
		target := func(a service.Actor, id string) (bool, error) {
			return adp.TargetAbsentIfAuthorized(t.Context(), a, projectScope, id)
		}
		if state, absent, err := lease(holder, "lse_it_01"); err != nil || absent || state != "active" {
			t.Errorf("an existing lease = %q, absent=%v, %v; want active and present", state, absent, err)
		}
		if _, absent, err := lease(holder, "lse_it_missing"); err != nil || !absent {
			t.Errorf("a missing lease for an authorized caller = absent=%v, %v; want absent", absent, err)
		}
		if _, absent, err := lease(stranger, "lse_it_missing"); !errors.Is(err, domain.ErrUnauthorized) || absent {
			t.Errorf("a missing lease for a caller without authority = absent=%v, %v; want ErrUnauthorized and not absent", absent, err)
		}
		if _, absent, err := lease(stranger, "lse_it_01"); !errors.Is(err, domain.ErrUnauthorized) || absent {
			t.Errorf("an existing lease for a caller without authority = absent=%v, %v; want ErrUnauthorized and not absent", absent, err)
		}
		if absent, err := target(holder, "tgt_it"); err != nil || absent {
			t.Errorf("an existing target = absent=%v, %v; want present", absent, err)
		}
		if absent, err := target(holder, "tgt_missing"); err != nil || !absent {
			t.Errorf("a missing target for an authorized caller = absent=%v, %v; want absent", absent, err)
		}
		if absent, err := target(stranger, "tgt_missing"); !errors.Is(err, domain.ErrUnauthorized) || absent {
			t.Errorf("a missing target for a caller without authority = absent=%v, %v; want ErrUnauthorized and not absent", absent, err)
		}

		// A scope that no longer resolves cannot be authorized at: neither a holder nor
		// a stranger is told the object is absent.
		goneScope := domain.Scope{Org: "org_a", Project: "prj_a1", Env: "env_gone"}
		for name, a := range map[string]service.Actor{"holder": holder, "stranger": stranger} {
			if _, absent, err := dyn.LeaseStateIfAuthorized(t.Context(), a, goneScope, "lse_it_01"); absent || !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("a %s lease read at a gone environment = absent=%v, %v; want not found and not absent", name, absent, err)
			}
			if absent, err := adp.TargetAbsentIfAuthorized(t.Context(), a, domain.Scope{Org: "org_a", Project: "prj_gone"}, "tgt_it"); absent || !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("a %s target read at a gone project = absent=%v, %v; want not found and not absent", name, absent, err)
			}
		}

		// A store failure on the read is neither absence nor a lost grant.
		execRaw(t, db, "ALTER TABLE dynamic_leases RENAME TO dynamic_leases_broken")
		_, absent, err := lease(holder, "lse_it_01")
		execRaw(t, db, "ALTER TABLE dynamic_leases_broken RENAME TO dynamic_leases")
		if err == nil || absent || errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrUnauthorized) {
			t.Errorf("a failing lease read = absent=%v, %v; want a store error", absent, err)
		}
		execRaw(t, db, "ALTER TABLE adapter_targets RENAME TO adapter_targets_broken")
		absent, err = target(holder, "tgt_it")
		execRaw(t, db, "ALTER TABLE adapter_targets_broken RENAME TO adapter_targets")
		if err == nil || absent || errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrUnauthorized) {
			t.Errorf("a failing target read = absent=%v, %v; want a store error", absent, err)
		}
	})
}

// The executor's own safety, with no incident at all: a rotation whose authority
// is contained halts at the gate of its next start without minting. An account
// incident cannot be opened on an account that is already contained, so it cannot
// list that rotation; an org incident that selects the account does.
func TestIncidentContainedAuthorityRotationHaltsAtTheExecutorGate(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		x := newRotExec(t, db)
		rot := x.create(rotPasswordKey, rotUsernameKey)
		execRaw(t, db, `UPDATE principals SET containment_state='contained' WHERE id='`+string(alice)+`'`)
		before := x.ctl.count("create:")
		x.advance(48 * time.Hour)
		x.drain()
		if x.ctl.count("create:") != before {
			t.Fatal("a rotation whose authority is contained minted a candidate")
		}
		if got := queryString(t, db, `SELECT state FROM rotations WHERE id='`+rot.ID+`'`); got != store.RotationStateHalted {
			t.Fatalf("state = %s, want halted", got)
		}
		if n := x.halts("authority_lost"); n != 1 {
			t.Fatalf("%d authority_lost halts, want 1", n)
		}
	})
}

// The rotation listing spends the lookup budget: past it a member's rotations
// are an open enumeration_truncated row, never silently dropped (#1471, S5). The
// budget is raised until the member is reached (her account item is listed) but
// her rotation page is not (her open truncation row), in the same pass: the
// unreached-member tail writes the same row for a member it never reached, so the
// row alone does not show the page lookup ran out. Earlier budgets that stop
// before her are covered by any open truncation row.
func TestIncidentRotationListingIsBoundedByTheLookupBudget(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]func(*testing.T) *store.DB{"sqlite": openSQLite, "postgres": openPostgres} {
		t.Run(name, func(t *testing.T) {
			_ = open(t) // an engine the run does not configure skips here, not per budget
			for budget := 3; budget <= 30; budget++ {
				found := false
				t.Run(fmt.Sprint(budget), func(t *testing.T) {
					r := newRotationIncident(t, seededDB(t, open))
					r.w.svc.MaxLookups = budget
					id := r.w.openOrg(t, incResponder)
					got := r.w.itemMap(t, incResponder, id)
					_, listed := got[r.key()]
					_, reached := got["account.contain|account|"+string(alice)]
					marker, marked := got["rotation.halt|enumeration|"+string(alice)]
					truncated := marker == "unknown/enumeration_truncated"
					if marked && !truncated {
						t.Errorf("budget %d: truncation row = %q, want unknown/enumeration_truncated", budget, marker)
					}
					if listed && marked {
						t.Errorf("rotation both listed and truncated: %v", got)
					}
					found = reached && truncated
					if !listed && !truncated && !hasTruncatedRow(got) {
						t.Errorf("budget %d dropped the rotation silently: %v", budget, got)
					}
				})
				if found {
					return
				}
			}
			t.Fatal("no budget truncated the rotation listing")
		})
	}
}

// A member the lookup budget cannot reach is not silently skipped: each human
// member is either listed as an account item or carries an open rotation
// truncation row, at every budget. The one exception is a budget that runs out
// inside the truncation path itself: its account reads are charged to the budget
// too, so the members left are covered by a single scope-level row (never one
// per member, which would be unbounded). The row is the right answer there: the
// candidates left are principals the spent budget could not tell from accounts, so
// they have no row of their own to name, and a member without a row is accepted
// only when that scope row exists.
func TestIncidentOrgTruncationNamesEveryUnreachedMember(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		sawUnreached, sawScopeRow := false, false
		var members []domain.PrincipalID
		for _, p := range strings.Fields(queryStrings(t, db, `SELECT DISTINCT a.principal_id || ' ' FROM accounts a JOIN grants g ON g.principal_id = a.principal_id WHERE g.org_id = 'org_a'`)) {
			members = append(members, domain.PrincipalID(p))
		}
		prev := ""
		for budget := 3; budget <= 30; budget++ {
			r.w.svc.MaxLookups = budget
			// Each budget opens its own incident: Open adds to an open incident without
			// removing earlier markers, so one left open would let an earlier budget's
			// scope row stand in for this pass's.
			id := r.w.openOrg(t, incResponder)
			if id == prev {
				t.Fatalf("budget %d reopened the previous incident", budget)
			}
			prev = id
			got := r.w.itemMap(t, incResponder, id)
			if _, err := r.w.svc.Close(t.Context(), r.w.as(incResponder), id, true); err != nil {
				t.Fatalf("budget %d: close: %v", budget, err)
			}
			// A truncation row counts only when it is open: unknown/enumeration_truncated.
			open := func(key string) bool {
				v, ok := got[key]
				if ok && v != "unknown/enumeration_truncated" {
					t.Errorf("budget %d: %s = %q, want unknown/enumeration_truncated", budget, key, v)
				}
				return ok && v == "unknown/enumeration_truncated"
			}
			scopeRow := open("rotation.halt|enumeration|" + string(orgA))
			sawScopeRow = sawScopeRow || scopeRow
			for _, p := range members {
				_, listed := got["account.contain|account|"+string(p)]
				truncated := open("rotation.halt|enumeration|" + string(p))
				if !listed && !truncated {
					if !scopeRow {
						t.Errorf("budget %d: member %s neither listed nor marked truncated: %v", budget, p, got)
					}
				}
				if !listed {
					sawUnreached = true
				}
			}
		}
		if !sawUnreached {
			t.Fatal("no budget left a member unreached")
		}
		// The account reads of the truncation path are charged to the budget: at some
		// budget it runs out there, which only the scope-level row can report.
		if !sawScopeRow {
			t.Fatal("no budget ran out inside the truncation path: its reads are not charged")
		}
	})
}

func hasTruncatedRow(items map[string]string) bool {
	for _, v := range items {
		if v == "unknown/enumeration_truncated" {
			return true
		}
	}
	return false
}

// A temporary grant is checked against each transaction's own clock, so an owner
// can lose its authority between two of its steps with no stub: the Incidents
// clock (real time) probes the grant before it expires, and the owner service's
// clock reads past the expiry. Dynamic.Now and Adapters.Now are read once per
// transaction, so a counter chooses the step at which the grant is lost.
//
// The target owner cannot be driven this way: pausing a target needs manage-adapters
// at project level, and a temporary grant is always environment-scoped
// (access_requests.project_id/environment_id and access_grants.env_id are NOT NULL),
// so no temporary grant can satisfy it and the grant cannot expire between the
// Incidents probe and the pause. Its lost-grant branches (a pause that answers not
// found and an absence read that answers unauthorized, absent, or a conflict) are
// covered by the stubbed TestPauseTargetFlow cases in the service package.

// tempIncidentGrant gives the principal a capability in environment env_a1 until expiry.
func tempIncidentGrant(t *testing.T, db *store.DB, principal domain.PrincipalID, capability string, expiry time.Time) {
	t.Helper()
	stamp, exp := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"), expiry.UTC().Format("2006-01-02T15:04:05.000000Z")
	execRaw(t, db, fmt.Sprintf(`INSERT INTO access_requests(id,org_id,project_id,environment_id,policy_id,policy_version,requester_principal_id,capabilities,duration_seconds,reason,state,created_at,review_expires_at,granted_at,expires_at) VALUES ('ar_inc_%[1]s','org_a','prj_a1','env_a1','policy_fixture',1,'%[2]s','["%[1]s"]',3600,'incident owner clock fixture','granted','%[3]s','%[4]s','%[3]s','%[4]s')`, capability, principal, stamp, exp))
	execRaw(t, db, fmt.Sprintf(`INSERT INTO access_grants(id,principal_id,capability,org_id,project_id,env_id,request_id,created_at,expires_at) VALUES ('ag_inc_%[1]s','%[2]s','%[1]s','org_a','prj_a1','env_a1','ar_inc_%[1]s','%[3]s','%[4]s')`, capability, principal, stamp, exp))
}

// lossClock reads before the grant's expiry for its first `live` calls and after it
// from then on; calls counts every read.
func lossClock(live int32, expiry time.Time, calls *atomic.Int32) func() time.Time {
	before, after := expiry.Add(-30*time.Minute), expiry.Add(time.Hour)
	return func() time.Time {
		if calls.Add(1) <= live {
			return before
		}
		return after
	}
}

func TestIncidentLeaseOwnerBlocksWhenTheGrantIsLostAtEachStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		live  int32
		state string // the lease after the call: only a revoke under authority moves it
		reads int32  // clock reads, so each case stops at the step it names
	}{
		{"before the first read", 0, "active", 1},
		{"between the first read and the revoke", 1, "active", 3},
		{"between the revoke and the confirming read", 2, "revoking", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				w := newIncidentWorld(t, db)
				seedIncidentLeases(t, db)
				expiry := time.Now().Add(time.Hour)
				tempIncidentGrant(t, db, incLimited, "read", expiry)
				var reads atomic.Int32
				w.svc.Owners = service.NewIncidentOwners(w.svc, service.IncidentOwnerServices{
					Dynamic: &service.Dynamic{DB: db, Now: lossClock(tc.live, expiry, &reads)},
				})
				inc := w.openOrg(t, incLimited)
				res := w.callOwner(t, incLimited, inc, domain.OwnerLeaseRevoke, domain.ObjectKindLease, "lse_it_01", "org_a/prj_a1/env_a1")
				if res != service.OwnerBlocked {
					t.Fatalf("a grant lost %s = %v, want blocked", tc.name, res)
				}
				if got := queryString(t, db, `SELECT state FROM dynamic_leases WHERE id='lse_it_01'`); got != tc.state {
					t.Fatalf("a grant lost %s left the lease %s, want %s", tc.name, got, tc.state)
				}
				if got := reads.Load(); got != tc.reads {
					t.Fatalf("a grant lost %s read the clock %d times, want %d", tc.name, got, tc.reads)
				}
			})
		})
	}
}

// The delegation revoke records exactly one revocation event per row it revokes,
// whether it is called once or by several responders at the same time, and a
// repeat on the already revoked row confirms without a second event.
func TestIncidentDeveloperRevokeRecordsOneEventPerRow(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		insertDeveloperCredential(t, db, "devc_conc", "devp_conc", string(incTarget), "org_a", "prj_a1", "env_a1", "2099-01-01T00:00:00.000000Z")
		inc := w.openOrg(t, incResponder)
		revocations := func(id string) int64 {
			return queryInt(t, db, `SELECT (SELECT COUNT(*) FROM audit_tenant_events WHERE type='identity.developer_credential_revoked' AND object_id='`+id+`') + (SELECT COUNT(*) FROM audit_instance_events WHERE type='identity.developer_credential_revoked' AND object_id='`+id+`')`)
		}
		revoke := func(id string) (service.IncidentOwnerResult, error) {
			return w.svc.Owners[domain.OwnerDeveloperRevoke](t.Context(), w.as(incResponder), authz.IncidentItem{IncidentID: inc, OwnerFunction: domain.OwnerDeveloperRevoke, ObjectKind: domain.ObjectKindDeveloperCred, ObjectID: id, Scope: "org_a/prj_a1/env_a1"})
		}

		// Sequential: one call, then a repeat.
		for i := range 2 {
			if res, err := revoke("devc_it"); err != nil || res != service.OwnerConfirmed {
				t.Errorf("sequential call %d = %v, %v, want confirmed", i, res, err)
			}
		}
		if n := revocations("devc_it"); n != 1 {
			t.Errorf("sequential revocation events = %d, want exactly 1", n)
		}

		// Concurrent: eight calls at once, then a repeat.
		const n = 8
		var wg sync.WaitGroup
		start := make(chan struct{})
		res := make([]service.IncidentOwnerResult, n)
		errs := make([]error, n)
		for i := range n {
			wg.Go(func() {
				<-start
				res[i], errs[i] = revoke("devc_conc")
			})
		}
		close(start)
		wg.Wait()
		for i := range n {
			if errs[i] != nil || res[i] != service.OwnerConfirmed {
				t.Errorf("concurrent call %d = %v, %v, want confirmed", i, res[i], errs[i])
			}
		}
		if r, err := revoke("devc_conc"); err != nil || r != service.OwnerConfirmed {
			t.Errorf("repeat = %v, %v, want confirmed", r, err)
		}
		if got := revocations("devc_conc"); got != 1 {
			t.Errorf("concurrent revocation events = %d, want exactly 1", got)
		}
		if got := queryInt(t, db, `SELECT COUNT(*) FROM developer_credentials WHERE id IN ('devc_it','devc_conc') AND revoked_at IS NULL`); got != 0 {
			t.Errorf("%d delegations still live", got)
		}
	})
}

// ---- placement probes ------------------------------------------------------
//
// An object absent from the item's placement is confirmed only when it is gone
// from the org. One placed in another project of the org is outside the item: the
// owner answers not found and leaves it live.

func TestIncidentOwnerLeaseConfirmsOnlyWhenGoneFromTheInstance(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		seedIncidentLeases(t, db)
		inc := w.openOrg(t, incResponder)
		const scope = "org_a/prj_a1/env_a1"
		// lse_it_09 is active in org_a/prj_a2/env_a2.
		w.ownerRefusedNotFound(t, incResponder, inc, domain.OwnerLeaseRevoke, domain.ObjectKindLease, "lse_it_09", scope)
		if got := queryString(t, db, `SELECT state FROM dynamic_leases WHERE id='lse_it_09'`); got != "active" {
			t.Errorf("a lease of another project changed: %s", got)
		}
		execRaw(t, db, `INSERT INTO dynamic_leases (id,org_id,project_id,environment_id,provider_id,principal_id,principal_class,provider_handle,state,max_ttl_seconds,last_transition_at,next_attempt_at,created_at) VALUES ('lse_it_deleted','org_a','prj_a1','env_a1','dpr_it_a1','mch_a1','automation','h_lse_it_deleted','active',3600,`+ts+`,`+ts+`,`+ts+`)`)
		execRaw(t, db, `DELETE FROM dynamic_leases WHERE id='lse_it_deleted'`)
		if res := w.callOwner(t, incResponder, inc, domain.OwnerLeaseRevoke, domain.ObjectKindLease, "lse_it_deleted", scope); res != service.OwnerConfirmed {
			t.Errorf("a deleted lease = %v, want confirmed", res)
		}
	})
}

func TestIncidentOwnerTargetConfirmsOnlyWhenGoneFromTheInstance(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		for _, a := range []struct{ adapter, project, env, target string }{{"adp_it", "prj_a1", "env_a1", "tgt_deleted"}, {"adp_it_b", "prj_a2", "env_a2", "tgt_other_project"}} {
			execRaw(t, db, `INSERT INTO adapters (id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) VALUES ('`+a.adapter+`','org_a','`+a.project+`','forgejo','https://git.example','usr_alice','active',`+ts+`)`)
			execRaw(t, db, `INSERT INTO adapter_targets (id,org_id,project_id,environment_id,adapter_id,destination_kind,destination_owner,destination_name,destination_id,name_prefix,generation,state,sync_status,created_at) VALUES ('`+a.target+`','org_a','`+a.project+`','`+a.env+`','`+a.adapter+`','repository','acme','app',41,'',1,'active','converged',`+ts+`)`)
		}
		inc := w.openOrg(t, incResponder)
		const scope = "org_a/prj_a1"
		w.ownerRefusedNotFound(t, incResponder, inc, domain.OwnerAdapterTargetPause, domain.ObjectKindAdapterTarget, "tgt_other_project", scope)
		if n := queryInt(t, db, `SELECT COUNT(*) FROM adapter_targets WHERE id='tgt_other_project' AND paused_at IS NULL`); n != 1 {
			t.Errorf("a target of another project was paused")
		}
		execRaw(t, db, `DELETE FROM adapter_targets WHERE id='tgt_deleted'`)
		if res := w.callOwner(t, incResponder, inc, domain.OwnerAdapterTargetPause, domain.ObjectKindAdapterTarget, "tgt_deleted", scope); res != service.OwnerConfirmed {
			t.Errorf("a deleted target = %v, want confirmed", res)
		}
	})
}

func TestIncidentRotationHaltConfirmsOnlyWhenGoneFromTheInstance(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		w := r.w
		acc, err := w.svc.Open(t.Context(), w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: alice})
		if err != nil {
			t.Fatal(err)
		}
		// The rotation lives in org_a/prj_a1; an item placing it in prj_a2 is not it.
		w.ownerRefusedNotFound(t, incResponder, acc.Incident.ID, domain.OwnerRotationHalt, domain.ObjectKindRotation, r.rot.ID, "org_a/prj_a2/env_a2")
		if r.state(t) != store.RotationStateActive {
			t.Fatalf("a rotation of another project changed: %q", r.state(t))
		}
		// Named on another org's incident, it is still not that item's: not found,
		// and it stays active (owner decision: gone means gone from the instance).
		grantOrgB(t, db, incResponder)
		ob, err := w.svc.Open(t.Context(), w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeOrg, Scope: domain.Scope{Org: "org_b"}})
		if err != nil {
			t.Fatal(err)
		}
		w.ownerRefusedNotFound(t, incResponder, ob.Incident.ID, domain.OwnerRotationHalt, domain.ObjectKindRotation, r.rot.ID, "org_b/prj_b1/env_b1")
		if r.state(t) != store.RotationStateActive {
			t.Fatalf("a rotation of another org changed: %q", r.state(t))
		}
		// A new rotation has no runs; its key claims go with it.
		execRaw(t, db, `DELETE FROM rotation_key_claims WHERE rotation_id='`+r.rot.ID+`'`)
		execRaw(t, db, `DELETE FROM rotations WHERE id='`+r.rot.ID+`'`)
		if res := w.callOwner(t, incResponder, acc.Incident.ID, domain.OwnerRotationHalt, domain.ObjectKindRotation, r.rot.ID, r.scope()); res != service.OwnerConfirmed {
			t.Errorf("a deleted rotation = %v, want confirmed", res)
		}
	})
}

// A rotation purged with its environment leaves an item whose environment no
// longer resolves, so the halt's own authorization there is refused as not found.
// That item is settled by the same instance-wide check as a missing rotation: an
// id gone from the instance is confirmed, while the live rotation named at that
// environment is elsewhere, not found, and stays active.
func TestIncidentRotationHaltConfirmsARotationWhoseEnvironmentIsGone(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		w := r.w
		acc, err := w.svc.Open(t.Context(), w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: alice})
		if err != nil {
			t.Fatal(err)
		}
		const gone = "org_a/prj_a1/env_gone"
		denials := grantDenials(t, db)
		res, err := w.callOwnerErr(t, incResponder, acc.Incident.ID, domain.OwnerRotationHalt, domain.ObjectKindRotation, "rot_purged", gone)
		if res != service.OwnerConfirmed || err != nil {
			t.Errorf("a purged rotation of a deleted environment = %v, %v; want confirmed", res, err)
		}
		w.ownerRefusedNotFound(t, incResponder, acc.Incident.ID, domain.OwnerRotationHalt, domain.ObjectKindRotation, r.rot.ID, gone)
		if r.state(t) != store.RotationStateActive {
			t.Fatalf("a rotation named at a deleted environment changed: %q", r.state(t))
		}
		// The environment is resolved before the halt is authorized there, so a
		// confirmed item carries no denial of the halt.
		if n := grantDenials(t, db) - denials; n != 0 {
			t.Errorf("settling a deleted environment recorded %d grant.denied events, want 0", n)
		}
	})
}

// An instance-scope account incident's rotation item whose placement org no longer
// resolves (CR 4815390471; an org that never existed reads the same as one
// deleted). The org rotation operation has no org to authorize at, so the instance
// responder settles the item under the instance rotation operation: an id gone
// from the instance is confirmed, and the live rotation named at that org is
// elsewhere, not found, and stays active. A caller without the instance rotation
// operation cannot reach an instance-scope incident (both take credential-reset at
// instance scope); its blocked outcome is the shared rule (absenceAuthorizer), driven
// directly by the service test TestIncidentSettleGoneAtADeletedOrgTakesTheInstanceOperation.
func TestIncidentRotationHaltConfirmsARotationWhoseOrgIsGone(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		w := r.w
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_rot_b', '`+string(alice)+`', 'read', 'org_b', `+ts+`)`)
		v, err := w.svc.Open(t.Context(), w.as(incInstance), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: alice})
		if err != nil {
			t.Fatal(err)
		}
		if v.Incident.OrgID != "" {
			t.Fatalf("incident org = %q, want an instance-scope incident", v.Incident.OrgID)
		}
		const gone = "org_it_gone/prj_it_gone/env_it_gone"
		denials := grantDenials(t, db)
		res, err := w.callOwnerErr(t, incInstance, v.Incident.ID, domain.OwnerRotationHalt, domain.ObjectKindRotation, "rot_purged", gone)
		if res != service.OwnerConfirmed || err != nil {
			t.Errorf("a purged rotation of a deleted org = %v, %v; want confirmed", res, err)
		}
		// The org is resolved before anything is authorized at it, so the instance
		// responder's confirmation records no denial.
		if n := grantDenials(t, db) - denials; n != 0 {
			t.Errorf("settling a deleted org recorded %d grant.denied events, want 0", n)
		}
		w.ownerRefusedNotFound(t, incInstance, v.Incident.ID, domain.OwnerRotationHalt, domain.ObjectKindRotation, r.rot.ID, gone)
		if r.state(t) != store.RotationStateActive {
			t.Fatalf("a rotation named at a deleted org changed: %q", r.state(t))
		}
	})
}

// grantDenials counts the grant.denied events on both audit trails.
func grantDenials(t *testing.T, db *store.DB) int64 {
	t.Helper()
	return queryInt(t, db, `SELECT (SELECT COUNT(*) FROM audit_tenant_events WHERE type='grant.denied') + (SELECT COUNT(*) FROM audit_instance_events WHERE type='grant.denied')`)
}

// A rotation in the instance's protected self-config org. The halt is refused there
// with the same masked not found as at a deleted environment, but the environment
// resolves, so the refusal is a want of authority: the item is blocked and the
// rotation stays active, never settled as absent. The account spans two orgs, so
// the incident is the instance holder's, which the protected org does not refuse.
func TestIncidentRotationHaltBlocksARotationInTheSelfConfigOrg(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newRotationIncident(t, db)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_rot_b', '`+string(alice)+`', 'read', 'org_b', `+ts+`)`)
		v, err := r.w.svc.Open(t.Context(), r.w.as(incInstance), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: alice})
		if err != nil {
			t.Fatal(err)
		}
		env := string(r.x.env)
		execRaw(t, db, `INSERT INTO snapshots (id, org_id, project_id, environment_id, revision, schema_revision, published_by, published_at) `+
			`SELECT 'snp_it_self_config', 'org_a', 'prj_a1', '`+env+`', COALESCE(MAX(revision), 0) + 1, 1, 'it-admin', `+ts+` FROM snapshots WHERE environment_id = '`+env+`'`)
		execRaw(t, db, `INSERT INTO self_config_binding (id, owner_instance_id, adoption_key, adopted_by, org_id, project_id, environment_id, schema_version, generation, desired_revision, desired_snapshot_id, incarnation, created_at, updated_at) `+
			`SELECT 1, 'it-owner', 'it-adoption', 'it-admin', org_id, project_id, environment_id, 1, 1, revision, id, 'it-incarnation', `+ts+`, `+ts+` FROM snapshots WHERE id = 'snp_it_self_config'`)
		res, err := r.w.callOwnerErr(t, incInstance, v.Incident.ID, domain.OwnerRotationHalt, domain.ObjectKindRotation, r.rot.ID, r.scope())
		if res != service.OwnerBlocked || err != nil {
			t.Errorf("a rotation in the protected self-config org = %v, %v; want blocked", res, err)
		}
		if r.state(t) != store.RotationStateActive {
			t.Errorf("a refused halt changed the rotation: %q", r.state(t))
		}
	})
}

// ---- owner refusals and re-reads --------------------------------------------

// grantLossClock is a service clock that deletes one org grant of the principal on
// its call number `at`. The delete commits at once on another connection, so the
// loss shows from the next transaction on: a clock read outside any transaction
// loses the grant for what follows, while a transaction already open keeps its
// snapshot even before its first query. Inside a write transaction use
// grantLossClockFromNextTx.
func grantLossClock(t *testing.T, db *store.DB, p domain.PrincipalID, capability string, at int32) func() time.Time {
	var calls atomic.Int32
	return func() time.Time {
		if calls.Add(1) == at {
			where := `principal_id='` + string(p) + `' AND capability='` + capability + `' AND org_id='org_a'`
			execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE `+where+`)`)
			execRaw(t, db, `DELETE FROM grants WHERE `+where)
		}
		return time.Now()
	}
}

// grantLossClockFromNextTx is grantLossClock for a clock read inside a write
// transaction: the grant is gone from the next transaction on (execRawFromNextTx).
func grantLossClockFromNextTx(t *testing.T, db *store.DB, p domain.PrincipalID, capability string, at int32) func() time.Time {
	var calls atomic.Int32
	return func() time.Time {
		if calls.Add(1) == at {
			where := `principal_id='` + string(p) + `' AND capability='` + capability + `' AND org_id='org_a'`
			execRawFromNextTx(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE `+where+`); DELETE FROM grants WHERE `+where)
		}
		return time.Now()
	}
}

// The placement probe runs under the incident's org operation. With that grant lost
// during the lease read (the Dynamic clock), the probe after it is refused and a
// lease absent from its environment is blocked, never read as gone.
func TestIncidentLeaseOwnerBlocksWhenTheOrgGrantIsLostAtTheProbe(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		seedIncidentLeases(t, db)
		w.svc.Owners = service.NewIncidentOwners(w.svc, service.IncidentOwnerServices{
			Dynamic: &service.Dynamic{DB: db, Now: grantLossClock(t, db, incResponder, "credential-reset", 1)},
		})
		inc := w.openOrg(t, incResponder)
		if res := w.callOwner(t, incResponder, inc, domain.OwnerLeaseRevoke, domain.ObjectKindLease, "lse_it_missing", "org_a/prj_a1/env_a1"); res != service.OwnerBlocked {
			t.Errorf("a lease probe without the org grant = %v, want blocked", res)
		}
	})
}

// The machine credential reads run under the incident's org operation. A trigger
// drops that grant in the revoke's own transaction, so the revoke (under
// manage-identities) lands, but the confirming read is refused: the owner ends
// blocked, not confirmed, with the credential revoked.
func TestIncidentMachineCredentialOwnerBlocksWhenTheOrgGrantIsLost(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by, org_id, project_id) VALUES ('mcr_it', 'sa_it', 'hikyo-token', `+blobLit(db, []byte("verifier-mcr-it"))+`, 'hk', 'indefinite', (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`, 'usr_itarget', (SELECT org_id FROM service_accounts WHERE id = 'sa_it'), (SELECT project_id FROM service_accounts WHERE id = 'sa_it'))`)
		inc := w.openOrg(t, incResponder)
		loseGrantOn(t, db, incResponder, "credential-reset", "UPDATE", "machine_credentials", map[bool]string{true: `NEW.id = 'mcr_it' AND NEW.revoked_at IS NOT NULL`, false: `new.id = 'mcr_it' AND new.revoked_at IS NOT NULL`}[db.Engine() == store.EnginePostgres])
		if res := w.callOwner(t, incResponder, inc, domain.OwnerMachineCredential, domain.ObjectKindMachineCredential, "mcr_it", "org_a/prj_a1"); res != service.OwnerBlocked {
			t.Errorf("a confirming read without the org grant = %v, want blocked", res)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM machine_credentials WHERE id='mcr_it' AND revoked_at IS NOT NULL`); n != 1 {
			t.Errorf("revoked credentials = %d, want 1: the revoke ran before the grant was lost", n)
		}
	})
}

// The project is deleted, with its service account and credentials, after the
// machine credential owner's first read (on the Incidents clock's second call,
// inside that read's transaction, so the delete shows from the next transaction
// on). The revoke there is refused as not found, and the confirming read finds a
// project that no longer resolves: like a credential absent from its project, it
// is settled by the instance-wide check, so the item is confirmed, never blocked.
// The only denial is the revoke's own; the owner's read records none.
func TestIncidentMachineCredentialOwnerConfirmsWhenTheProjectIsDeleted(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		execRaw(t, db, `INSERT INTO projects (id, org_id, name, created_at) VALUES ('prj_it_gone', 'org_a', 'it-gone', `+ts+`)`)
		execRaw(t, db, `INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_it_gone', 'machine', 'workload', `+ts+`)`)
		execRaw(t, db, `INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by) VALUES ('sa_it_gone', 'mch_it_gone', 'org_a', 'prj_it_gone', 'it-gone-sa', 'workload', `+ts+`, 'usr_itarget')`)
		execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by, org_id, project_id) VALUES ('mcr_it_gone', 'sa_it_gone', 'hikyo-token', `+blobLit(db, []byte("verifier-mcr-it-gone"))+`, 'hk', 'indefinite', (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`, 'usr_itarget', (SELECT org_id FROM service_accounts WHERE id = 'sa_it_gone'), (SELECT project_id FROM service_accounts WHERE id = 'sa_it_gone'))`)
		inc := w.openOrg(t, incResponder)
		var calls atomic.Int32
		w.svc.Now = func() time.Time {
			if calls.Add(1) == 2 {
				execRaw(t, db, `DELETE FROM machine_credentials WHERE service_account_id='sa_it_gone'; DELETE FROM service_accounts WHERE id='sa_it_gone'; DELETE FROM projects WHERE id='prj_it_gone'`)
			}
			return time.Now()
		}
		denials := grantDenials(t, db)
		res, err := w.callOwnerErr(t, incResponder, inc, domain.OwnerMachineCredential, domain.ObjectKindMachineCredential, "mcr_it_gone", "org_a/prj_it_gone")
		if res != service.OwnerConfirmed || err != nil {
			t.Errorf("a credential whose project was deleted = %v, %v; want confirmed", res, err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM projects WHERE id='prj_it_gone'`); n != 0 {
			t.Fatalf("the project was not deleted during the owner (clock calls %d)", calls.Load())
		}
		if n := grantDenials(t, db) - denials; n != 1 {
			t.Errorf("grant.denied events = %d, want 1 (the revoke's own refusal at the deleted project)", n)
		}
	})
}

// A project deleted before the owner runs: the preflight does not hold the revoke
// at a project that no longer resolves, but that answers the same state as a
// deletion after the preflight (above), so the instance-wide check settles it too
// (CR 4815390465). A credential gone from the instance is confirmed; one whose
// service account now sits in another project is held elsewhere and stays
// unconfirmed (not found). Neither authorizes the revoke at the deleted project,
// so neither records a denial. A lost grant at a live project stays blocked
// (TestIncidentOwnerMachineCredential).
func TestIncidentMachineCredentialOwnerSettlesAProjectDeletedBeforeThePreflight(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		delete  string
		want    service.IncidentOwnerResult
		wantErr error
	}{
		{"gone", `DELETE FROM machine_credentials WHERE service_account_id='sa_it_gone'; DELETE FROM service_accounts WHERE id='sa_it_gone'; DELETE FROM projects WHERE id='prj_it_gone'`, service.OwnerConfirmed, nil},
		{"elsewhere", `UPDATE service_accounts SET project_id='prj_a1' WHERE id='sa_it_gone'; DELETE FROM projects WHERE id='prj_it_gone'`, service.OwnerUnconfirmed, domain.ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				w := newIncidentWorld(t, db)
				w.realOwners()
				execRaw(t, db, `INSERT INTO projects (id, org_id, name, created_at) VALUES ('prj_it_gone', 'org_a', 'it-gone', `+ts+`)`)
				execRaw(t, db, `INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_it_gone', 'machine', 'workload', `+ts+`)`)
				execRaw(t, db, `INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by) VALUES ('sa_it_gone', 'mch_it_gone', 'org_a', 'prj_it_gone', 'it-gone-sa', 'workload', `+ts+`, 'usr_itarget')`)
				execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by, org_id, project_id) VALUES ('mcr_it_gone', 'sa_it_gone', 'hikyo-token', `+blobLit(db, []byte("verifier-mcr-it-gone"))+`, 'hk', 'indefinite', (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`, 'usr_itarget', (SELECT org_id FROM service_accounts WHERE id = 'sa_it_gone'), (SELECT project_id FROM service_accounts WHERE id = 'sa_it_gone'))`)
				inc := w.openOrg(t, incResponder)
				execRaw(t, db, tc.delete)
				denials := grantDenials(t, db)
				res, err := w.callOwnerErr(t, incResponder, inc, domain.OwnerMachineCredential, domain.ObjectKindMachineCredential, "mcr_it_gone", "org_a/prj_it_gone")
				if res != tc.want || !errors.Is(err, tc.wantErr) {
					t.Errorf("a credential whose project was deleted before the preflight = %v, %v; want %v, %v", res, err, tc.want, tc.wantErr)
				}
				if n := grantDenials(t, db) - denials; n != 0 {
					t.Errorf("grant.denied events = %d, want 0", n)
				}
			})
		})
	}
}

// A lease and an adapter target whose project was deleted before the owner's
// preflight. A placement that no longer resolves holds nothing, so the owners settle
// the item by the instance-wide check under the incident's org operation, as for an
// object deleted after the preflight: gone from the instance is confirmed, and an
// object now placed in another project is held elsewhere and stays unconfirmed (not
// found) and untouched. The org operation is held, so neither records a denial. A
// lost grant at a live placement stays blocked (TestIncidentOwnerLease,
// TestIncidentOwnerAdapterTargetPause).
func TestIncidentLeaseAndTargetOwnersSettleAProjectDeletedBeforeThePreflight(t *testing.T) {
	t.Parallel()
	const dropPlacement = `DELETE FROM dynamic_providers WHERE id='dpr_it_gone'; DELETE FROM adapters WHERE id='adp_it_gone'; DELETE FROM environments WHERE id='env_it_gone'; DELETE FROM projects WHERE id='prj_it_gone'`
	for _, tc := range []struct {
		name    string
		change  string
		want    service.IncidentOwnerResult
		wantErr error
	}{
		{"gone", `DELETE FROM dynamic_leases WHERE id='lse_it_gone'; DELETE FROM adapter_targets WHERE id='tgt_it_gone'; ` + dropPlacement, service.OwnerConfirmed, nil},
		{"elsewhere", `UPDATE dynamic_leases SET project_id='prj_a1', environment_id='env_a1', provider_id='dpr_it_a1' WHERE id='lse_it_gone'; ` +
			`UPDATE adapter_targets SET project_id='prj_a1', environment_id='env_a1', adapter_id='adp_it_a1' WHERE id='tgt_it_gone'; ` + dropPlacement, service.OwnerUnconfirmed, domain.ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				w := newIncidentWorld(t, db)
				w.realOwners()
				seedIncidentLeases(t, db)
				execRaw(t, db, `INSERT INTO projects (id, org_id, name, created_at) VALUES ('prj_it_gone', 'org_a', 'it-gone', `+ts+`)`)
				execRaw(t, db, `INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_it_gone', 'org_a', 'prj_it_gone', 'prod', '', `+ts+`, 0)`)
				execRaw(t, db, `INSERT INTO dynamic_providers (id,org_id,project_id,kind,origin,tls_mode,grant_role,authority_principal_id,state,created_at) VALUES ('dpr_it_gone','org_a','prj_it_gone','postgres','postgres://dpr_it_gone.example/db','verify-full','reader','usr_alice','active',`+ts+`)`)
				execRaw(t, db, `INSERT INTO dynamic_leases (id,org_id,project_id,environment_id,provider_id,principal_id,principal_class,provider_handle,state,max_ttl_seconds,last_transition_at,next_attempt_at,created_at) VALUES ('lse_it_gone','org_a','prj_it_gone','env_it_gone','dpr_it_gone','mch_a1','automation','h_lse_it_gone','active',3600,`+ts+`,`+ts+`,`+ts+`)`)
				execRaw(t, db, `INSERT INTO adapters (id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) VALUES ('adp_it_gone','org_a','prj_it_gone','forgejo','https://git-gone.example','usr_alice','active',`+ts+`)`)
				execRaw(t, db, `INSERT INTO adapters (id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) VALUES ('adp_it_a1','org_a','prj_a1','forgejo','https://git-a1.example','usr_alice','active',`+ts+`)`)
				execRaw(t, db, `INSERT INTO adapter_targets (id,org_id,project_id,environment_id,adapter_id,destination_kind,destination_owner,destination_name,destination_id,name_prefix,generation,state,sync_status,created_at) VALUES ('tgt_it_gone','org_a','prj_it_gone','env_it_gone','adp_it_gone','repository','acme','gone',42,'',1,'active','converged',`+ts+`)`)
				inc := w.openOrg(t, incResponder)
				execRaw(t, db, tc.change)
				denials := grantDenials(t, db)
				res, err := w.callOwnerErr(t, incResponder, inc, domain.OwnerLeaseRevoke, domain.ObjectKindLease, "lse_it_gone", "org_a/prj_it_gone/env_it_gone")
				if res != tc.want || !errors.Is(err, tc.wantErr) {
					t.Errorf("a lease whose project was deleted before the preflight = %v, %v; want %v, %v", res, err, tc.want, tc.wantErr)
				}
				res, err = w.callOwnerErr(t, incResponder, inc, domain.OwnerAdapterTargetPause, domain.ObjectKindAdapterTarget, "tgt_it_gone", "org_a/prj_it_gone")
				if res != tc.want || !errors.Is(err, tc.wantErr) {
					t.Errorf("a target whose project was deleted before the preflight = %v, %v; want %v, %v", res, err, tc.want, tc.wantErr)
				}
				if n := grantDenials(t, db) - denials; n != 0 {
					t.Errorf("grant.denied events = %d, want 0", n)
				}
				if tc.name == "elsewhere" {
					if got := queryString(t, db, `SELECT state FROM dynamic_leases WHERE id='lse_it_gone'`); got != "active" {
						t.Errorf("a lease held elsewhere changed: %s", got)
					}
					if n := queryInt(t, db, `SELECT COUNT(*) FROM adapter_targets WHERE id='tgt_it_gone' AND paused_at IS NULL`); n != 1 {
						t.Errorf("a target held elsewhere was paused")
					}
				}
			})
		})
	}
}

// A tenant item whose whole org no longer resolves, on an instance-scope account
// incident (owner decision B of the #1538 review). No org operation can be
// authorized at a deleted org, so the owners settle the item under the instance
// incident operation, authorized before anything at the org: the instance
// responder confirms an id gone from the instance, sees an id held in another org
// unconfirmed (not found) and untouched, and records no denial. A caller without
// instance authority cannot load an instance-scope incident (both take
// credential-reset at instance scope), so its blocked outcome is driven on the
// shared settle path directly (TestIncidentSettleGoneAtADeletedOrgTakesTheInstanceOperation).
func TestIncidentTenantOwnersSettleAnItemWhoseOrgIsGone(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		seedIncidentLeases(t, db)
		epoch := `(SELECT credential_epoch FROM auth_instance_state WHERE id = 1)`
		execRaw(t, db, `INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_gone_b', 'machine', 'workload', `+ts+`)`)
		execRaw(t, db, `INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by) VALUES ('sa_gone_b', 'mch_gone_b', 'org_b', 'prj_b1', 'gone-sa', 'workload', `+ts+`, 'usr_itarget')`)
		execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by, org_id, project_id) VALUES ('mcr_gone_b', 'sa_gone_b', 'hikyo-token', `+blobLit(db, []byte("verifier-mcr-gone-b"))+`, 'hk', 'indefinite', `+epoch+`, `+ts+`, 'usr_itarget', (SELECT org_id FROM service_accounts WHERE id = 'sa_gone_b'), (SELECT project_id FROM service_accounts WHERE id = 'sa_gone_b'))`)
		execRaw(t, db, `INSERT INTO org_email_invitations (id, org_id, email, template, inviter_principal_id, account_id, token_verifier, credential_epoch, created_at, expires_at) VALUES ('ein_gone_b', 'org_b', 'gone-b@example.test', 'viewer', 'usr_irsp', NULL, `+blobLit(db, []byte("verifier-ein-gone-b"))+`, 0, `+ts+`, '2099-01-01T00:00:00.000000Z')`)
		execRaw(t, db, `INSERT INTO scim_bindings(id,org_id,provider_kind,provider_id,provider_slug,provider_issuer,subject_source,connection_principal_id,created_at) VALUES ('sbn_gone_b','org_b','oidc','sbn_gone_b','sbn_gone_b','https://idp.example','externalId','mch_gone_b',`+ts+`)`)
		execRaw(t, db, `INSERT INTO scim_credentials (id, org_id, binding_id, principal_id, verifier, credential_epoch, created_at) VALUES ('scc_gone_b','org_b','sbn_gone_b','mch_gone_b',`+blobLit(db, []byte("verifier-scc-gone-b"))+`, `+epoch+`, `+ts+`)`)
		execRaw(t, db, `INSERT INTO adapters (id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) VALUES ('adp_gone_b','org_b','prj_b1','forgejo','https://git-gone-b.example','usr_bob','active',`+ts+`)`)
		execRaw(t, db, `INSERT INTO adapter_targets (id,org_id,project_id,environment_id,adapter_id,destination_kind,destination_owner,destination_name,destination_id,name_prefix,generation,state,sync_status,created_at) VALUES ('tgt_gone_b','org_b','prj_b1','env_b1','adp_gone_b','repository','acme','gone-b',43,'',1,'active','converged',`+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_it_gone_b', '`+string(incTarget)+`', 'read', 'org_b', `+ts+`)`)
		v, err := w.svc.Open(t.Context(), w.as(incInstance), service.IncidentTarget{Kind: domain.IncidentScopeAccount, Principal: incTarget})
		if err != nil {
			t.Fatal(err)
		}
		if v.Incident.OrgID != "" {
			t.Fatalf("incident org = %q, want an instance-scope incident", v.Incident.OrgID)
		}
		denials := grantDenials(t, db)
		for _, c := range []struct{ owner, kind, gone, elsewhere, scope string }{
			{domain.OwnerLeaseRevoke, domain.ObjectKindLease, "lse_it_none", "lse_it_b1", "org_it_gone/prj_it_gone/env_it_gone"},
			{domain.OwnerAdapterTargetPause, domain.ObjectKindAdapterTarget, "tgt_it_none", "tgt_gone_b", "org_it_gone/prj_it_gone"},
			{domain.OwnerMachineCredential, domain.ObjectKindMachineCredential, "mcr_it_none", "mcr_gone_b", "org_it_gone/prj_it_gone"},
			{domain.OwnerEmailInvitation, domain.ObjectKindEmailInvitation, "ein_it_none", "ein_gone_b", "org_it_gone"},
			{domain.OwnerSCIMCredential, domain.ObjectKindSCIMCredential, "scc_it_none", "scc_gone_b", "org_it_gone"},
		} {
			res, err := w.callOwnerErr(t, incInstance, v.Incident.ID, c.owner, c.kind, c.gone, c.scope)
			if res != service.OwnerConfirmed || err != nil {
				t.Errorf("%s of an id gone from the instance at a deleted org = %v, %v; want confirmed", c.owner, res, err)
			}
			res, err = w.callOwnerErr(t, incInstance, v.Incident.ID, c.owner, c.kind, c.elsewhere, c.scope)
			if res != service.OwnerUnconfirmed || !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("%s of an id held in another org, named at a deleted org = %v, %v; want unconfirmed, not found", c.owner, res, err)
			}
		}
		if n := grantDenials(t, db) - denials; n != 0 {
			t.Errorf("settling items at a deleted org recorded %d grant.denied events, want 0", n)
		}
		for what, q := range map[string]string{
			"lease":              `SELECT COUNT(*) FROM dynamic_leases WHERE id='lse_it_b1' AND state='active'`,
			"target":             `SELECT COUNT(*) FROM adapter_targets WHERE id='tgt_gone_b' AND paused_at IS NULL`,
			"machine credential": `SELECT COUNT(*) FROM machine_credentials WHERE id='mcr_gone_b' AND revoked_at IS NULL`,
			"invitation":         `SELECT COUNT(*) FROM org_email_invitations WHERE id='ein_gone_b'`,
			"SCIM credential":    `SELECT COUNT(*) FROM scim_credentials WHERE id='scc_gone_b' AND revoked_at IS NULL`,
		} {
			if queryInt(t, db, q) != 1 {
				t.Errorf("the %s held in another org changed", what)
			}
		}
	})
}

// The item's org is deleted between the preflight and the confirming re-read: a
// trigger wipes org_it_del in the revoke's own transaction, so the revoke runs at
// a live org and the re-read finds an org that no longer resolves. The re-read
// follows the deleted-org rule (absenceAuthorizer) for the machine credential,
// email invitation and SCIM credential owners: a caller holding credential-reset
// at instance scope confirms an object gone from the instance and sees one moved
// to another org unconfirmed (not found), recording no grant.denied; a caller
// entitled only at the deleted org is blocked.
func TestIncidentTenantOwnersSettleAnOrgDeletedBeforeTheReRead(t *testing.T) {
	t.Parallel()
	const wipe = `DELETE FROM machine_credentials WHERE service_account_id IN (SELECT id FROM service_accounts WHERE org_id='org_it_del');
		DELETE FROM service_accounts WHERE org_id='org_it_del';
		DELETE FROM scim_credentials WHERE org_id='org_it_del';
		DELETE FROM scim_attention WHERE org_id='org_it_del';
		DELETE FROM scim_bindings WHERE org_id='org_it_del';
		DELETE FROM org_email_invitations WHERE org_id='org_it_del';
		DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE org_id='org_it_del');
		DELETE FROM grants WHERE org_id='org_it_del';
		DELETE FROM projects WHERE org_id='org_it_del';
		DELETE FROM orgs WHERE id='org_it_del';`
	owners := []struct {
		name, owner, kind, id, scope, event, table, when, elsewhere, moved string
	}{
		{"machine-credential", domain.OwnerMachineCredential, domain.ObjectKindMachineCredential, "mcr_it_del", "org_it_del/prj_it_del",
			"UPDATE", "machine_credentials", `NEW.id = 'mcr_it_del' AND NEW.revoked_at IS NOT NULL`,
			`UPDATE service_accounts SET org_id='org_b', project_id='prj_b1' WHERE id='sa_it_del';`,
			`SELECT COUNT(*) FROM machine_credentials c JOIN service_accounts a ON a.id = c.service_account_id WHERE c.id='mcr_it_del' AND a.org_id='org_b'`},
		{"invitation", domain.OwnerEmailInvitation, domain.ObjectKindEmailInvitation, "ein_it_del", "org_it_del",
			"DELETE", "org_email_invitations", `OLD.id = 'ein_it_del' AND OLD.org_id = 'org_it_del'`,
			`INSERT INTO org_email_invitations (id, org_id, email, template, inviter_principal_id, account_id, token_verifier, credential_epoch, created_at, expires_at) VALUES ('ein_it_del', 'org_b', 'it-del-b@example.test', 'viewer', 'usr_irsp', NULL, OLD.token_verifier, 0, ` + ts + `, '2099-01-01T00:00:00.000000Z');`,
			`SELECT COUNT(*) FROM org_email_invitations WHERE id='ein_it_del' AND org_id='org_b'`},
		{"scim-credential", domain.OwnerSCIMCredential, domain.ObjectKindSCIMCredential, "scc_it_del", "org_it_del",
			"UPDATE", "scim_credentials", `NEW.id = 'scc_it_del' AND NEW.org_id = 'org_it_del' AND NEW.revoked_at IS NOT NULL`,
			`UPDATE scim_credentials SET org_id='org_b', binding_id='sbn_it_del_b' WHERE id='scc_it_del';`,
			`SELECT COUNT(*) FROM scim_credentials WHERE id='scc_it_del' AND org_id='org_b'`},
	}
	for _, o := range owners {
		for _, tc := range []struct {
			name      string
			caller    domain.PrincipalID
			elsewhere bool
			want      service.IncidentOwnerResult
			wantErr   error
		}{
			{"instance-gone", incInstance, false, service.OwnerConfirmed, nil},
			{"instance-elsewhere", incInstance, true, service.OwnerUnconfirmed, domain.ErrNotFound},
			{"org-caller", incResponder, false, service.OwnerBlocked, nil},
		} {
			t.Run(o.name+"/"+tc.name, func(t *testing.T) {
				forEngines(t, func(t *testing.T, db *store.DB) {
					w := newIncidentWorld(t, db)
					w.realOwners()
					epoch := `(SELECT credential_epoch FROM auth_instance_state WHERE id = 1)`
					for _, q := range []string{
						`INSERT INTO orgs (id, name, active, metadata, created_at) VALUES ('org_it_del', 'it-del', TRUE, '{}', ` + ts + `)`,
						`INSERT INTO projects (id, org_id, name, created_at) VALUES ('prj_it_del', 'org_it_del', 'it-del', ` + ts + `)`,
						`INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_it_del', 'machine', 'workload', ` + ts + `)`,
						`INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by) VALUES ('sa_it_del', 'mch_it_del', 'org_it_del', 'prj_it_del', 'it-del-sa', 'workload', ` + ts + `, 'usr_itarget')`,
						`INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by, org_id, project_id) VALUES ('mcr_it_del', 'sa_it_del', 'hikyo-token', ` + blobLit(db, []byte("verifier-mcr-it-del")) + `, 'hk', 'indefinite', ` + epoch + `, ` + ts + `, 'usr_itarget', (SELECT org_id FROM service_accounts WHERE id = 'sa_it_del'), (SELECT project_id FROM service_accounts WHERE id = 'sa_it_del'))`,
						`INSERT INTO org_email_invitations (id, org_id, email, template, inviter_principal_id, account_id, token_verifier, credential_epoch, created_at, expires_at) VALUES ('ein_it_del', 'org_it_del', 'it-del@example.test', 'viewer', 'usr_irsp', NULL, ` + blobLit(db, []byte("verifier-ein-it-del")) + `, 0, ` + ts + `, '2099-01-01T00:00:00.000000Z')`,
						`INSERT INTO scim_bindings (id, org_id, provider_kind, provider_id, provider_slug, provider_issuer, subject_source, connection_principal_id, created_at) VALUES ('sbn_it_del', 'org_it_del', 'oidc', 'sbn_it_del', 'sbn_it_del', 'https://idp.example', 'externalId', 'mch_it_del', ` + ts + `)`,
						`INSERT INTO scim_bindings (id, org_id, provider_kind, provider_id, provider_slug, provider_issuer, subject_source, connection_principal_id, created_at) VALUES ('sbn_it_del_b', 'org_b', 'oidc', 'sbn_it_del_b', 'sbn_it_del_b', 'https://idp.example', 'externalId', 'mch_it_del', ` + ts + `)`,
						`INSERT INTO scim_credentials (id, org_id, binding_id, principal_id, verifier, credential_epoch, created_at) VALUES ('scc_it_del', 'org_it_del', 'sbn_it_del', 'mch_it_del', ` + blobLit(db, []byte("verifier-scc-it-del")) + `, ` + epoch + `, ` + ts + `)`,
					} {
						execRaw(t, db, q)
					}
					for i, g := range []struct {
						p   domain.PrincipalID
						cap string
					}{
						{incResponder, "credential-reset"}, {incResponder, "manage-identities"}, {incResponder, "manage-members"}, {incResponder, "read"},
						{incInstance, "manage-identities"}, {incInstance, "manage-members"},
					} {
						execRaw(t, db, fmt.Sprintf(`INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_it_del_%02d', '%s', '%s', 'org_it_del', %s)`, i, g.p, g.cap, ts))
					}
					// A second org in the target's footprint makes its account incident instance-scope.
					execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_it_del_tb', '`+string(incTarget)+`', 'read', 'org_b', `+ts+`)`)
					var incident string
					if tc.caller == incInstance {
						v := w.openAccount(t, incInstance)
						if v.Incident.OrgID != "" {
							t.Fatalf("incident org = %q, want an instance-scope incident", v.Incident.OrgID)
						}
						incident = v.Incident.ID
					} else {
						v, err := w.svc.Open(t.Context(), w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeOrg, Scope: domain.Scope{Org: "org_it_del"}})
						if err != nil {
							t.Fatalf("open org incident: %v", err)
						}
						incident = v.Incident.ID
					}
					body := wipe
					if tc.elsewhere {
						body = o.elsewhere + wipe
					}
					onRowChange(t, db, "delete_org_it_del", o.event, o.table, o.when, body)
					denials := grantDenials(t, db)
					res, err := w.callOwnerErr(t, tc.caller, incident, o.owner, o.kind, o.id, o.scope)
					if n := queryInt(t, db, `SELECT COUNT(*) FROM orgs WHERE id='org_it_del'`); n != 0 {
						t.Fatalf("the org was not deleted in the revoke's transaction (owner %v, %v)", res, err)
					}
					if res != tc.want || !errors.Is(err, tc.wantErr) {
						t.Errorf("%s at an org deleted before the re-read = %v, %v; want %v, %v", o.owner, res, err, tc.want, tc.wantErr)
					}
					if tc.caller == incInstance {
						if n := grantDenials(t, db) - denials; n != 0 {
							t.Errorf("an instance caller recorded %d grant.denied events, want 0", n)
						}
					} else {
						t.Logf("org caller: %d grant.denied events", grantDenials(t, db)-denials)
					}
					if tc.elsewhere && queryInt(t, db, o.moved) != 1 {
						t.Errorf("the object moved to org_b is missing")
					}
				})
			})
		}
	}
}

// loseGrantOn installs a trigger that deletes one org_a grant of the principal in
// the same transaction as the named row change, so the grant is lost exactly
// between an owner's mutation and its confirming read, on both engines and with no
// second connection (SQLite has one write connection).
func loseGrantOn(t *testing.T, db *store.DB, p domain.PrincipalID, capability, event, table, when string) {
	t.Helper()
	where := `principal_id='` + string(p) + `' AND capability='` + capability + `' AND org_id='org_a'`
	onRowChange(t, db, "lose_org_grant", event, table, when, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE `+where+`); DELETE FROM grants WHERE `+where+`;`)
}

// onRowChange installs a trigger named name that runs body (statements ending in
// ";") in the same transaction as the named row change.
func onRowChange(t *testing.T, db *store.DB, name, event, table, when, body string) {
	t.Helper()
	if db.Engine() == store.EnginePostgres {
		ret := "NEW"
		if event == "DELETE" {
			ret = "OLD"
		}
		execRaw(t, db, `CREATE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN `+body+` RETURN `+ret+`; END $$`)
		execRaw(t, db, `CREATE TRIGGER `+name+` AFTER `+event+` ON `+table+` FOR EACH ROW WHEN (`+when+`) EXECUTE FUNCTION `+name+`()`)
		return
	}
	execRaw(t, db, `CREATE TRIGGER `+name+` AFTER `+event+` ON `+table+` WHEN `+when+` BEGIN `+body+` END`)
}

// The SCIM credential reads run under the incident's org operation and the SCIM
// revoke operation. A trigger drops one of those grants in the revoke's own
// transaction, so the revoke still lands, but the confirming read is refused: the
// owner ends blocked, never confirmed. Losing credential-reset refuses the
// incident authorization; losing manage-members refuses the SCIM read, whose
// masked not found must not read as a credential that is gone.
func TestIncidentSCIMOwnerBlocksWhenTheOrgGrantIsLost(t *testing.T) {
	t.Parallel()
	for _, capability := range []string{"credential-reset", "manage-members"} {
		t.Run(capability, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				w := newIncidentWorld(t, db)
				w.realOwners()
				execRaw(t, db, `INSERT INTO scim_bindings(id,org_id,provider_kind,provider_id,provider_slug,provider_issuer,subject_source,connection_principal_id,created_at) VALUES ('sbn_gl','org_a','oidc','sbn_gl','sbn_gl','https://idp.example','externalId','mch_it',`+ts+`)`)
				execRaw(t, db, `INSERT INTO scim_credentials (id, org_id, binding_id, principal_id, verifier, credential_epoch, created_at) VALUES ('scc_gl','org_a','sbn_gl','mch_it',`+blobLit(db, []byte("verifier-scc-gl"))+`, (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`)`)
				inc := w.openOrg(t, incResponder)
				loseGrantOn(t, db, incResponder, capability, "UPDATE", "scim_credentials", map[bool]string{true: `NEW.id = 'scc_gl' AND NEW.revoked_at IS NOT NULL`, false: `new.id = 'scc_gl' AND new.revoked_at IS NOT NULL`}[db.Engine() == store.EnginePostgres])
				if res := w.callOwner(t, incResponder, inc, domain.OwnerSCIMCredential, domain.ObjectKindSCIMCredential, "scc_gl", "org_a"); res != service.OwnerBlocked {
					t.Errorf("a confirming read without %s = %v, want blocked", capability, res)
				}
				if n := queryInt(t, db, `SELECT COUNT(*) FROM scim_credentials WHERE id='scc_gl' AND revoked_at IS NOT NULL`); n != 1 {
					t.Errorf("the revoke did not land")
				}
			})
		})
	}
}

// The invitation re-read runs under the incident's org operation. A trigger drops
// that grant in the revoke's own transaction (the revoke itself runs under
// manage-members), so the re-read is refused: the owner ends blocked, not
// confirmed, though the invitation is gone.
func TestIncidentInvitationOwnerBlocksWhenTheOrgGrantIsLost(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		execRaw(t, db, `INSERT INTO org_email_invitations (id, org_id, email, template, inviter_principal_id, account_id, token_verifier, credential_epoch, created_at, expires_at) VALUES ('ein_gl', 'org_a', 'inv-gl@example.test', 'viewer', 'usr_irsp', NULL, `+blobLit(db, []byte("verifier-ein-gl"))+`, 0, `+ts+`, '2099-01-01T00:00:00.000000Z')`)
		inc := w.openOrg(t, incResponder)
		loseGrantOn(t, db, incResponder, "credential-reset", "DELETE", "org_email_invitations", map[bool]string{true: `OLD.id = 'ein_gl'`, false: `old.id = 'ein_gl'`}[db.Engine() == store.EnginePostgres])
		if res := w.callOwner(t, incResponder, inc, domain.OwnerEmailInvitation, domain.ObjectKindEmailInvitation, "ein_gl", "org_a"); res != service.OwnerBlocked {
			t.Errorf("a re-read without the org grant = %v, want blocked", res)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM org_email_invitations WHERE id='ein_gl'`); n != 0 {
			t.Errorf("the revoke did not land")
		}
	})
}

// The machine credential revoke runs under manage-identities at the project and
// masks a refusal as not found. With that grant lost after the first read (on the
// Identities clock, read before the revoke's own transaction), the revoke is
// refused; the confirming read takes the same operation, so the item ends blocked,
// never unknown, and the credential stays live.
func TestIncidentMachineCredentialOwnerBlocksWhenTheRevokeGrantIsLost(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by, org_id, project_id) VALUES ('mcr_rg', 'sa_it', 'hikyo-token', `+blobLit(db, []byte("verifier-mcr-rg"))+`, 'hk', 'indefinite', (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`, 'usr_itarget', (SELECT org_id FROM service_accounts WHERE id = 'sa_it'), (SELECT project_id FROM service_accounts WHERE id = 'sa_it'))`)
		w.svc.Owners = service.NewIncidentOwners(w.svc, service.IncidentOwnerServices{
			Identities: &service.Identities{DB: db, Now: grantLossClock(t, db, incResponder, "manage-identities", 1)},
		})
		inc := w.openOrg(t, incResponder)
		res, err := w.callOwnerErr(t, incResponder, inc, domain.OwnerMachineCredential, domain.ObjectKindMachineCredential, "mcr_rg", "org_a/prj_a1")
		if res != service.OwnerBlocked || err != nil {
			t.Errorf("a revoke refused for a lost manage-identities = %v, %v; want blocked", res, err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM machine_credentials WHERE id='mcr_rg' AND revoked_at IS NULL`); n != 1 {
			t.Errorf("a refused revoke changed the credential")
		}
	})
}

// opDenials counts the grant.denied events of one operation on both audit trails.
func opDenials(t *testing.T, db *store.DB, op authz.Operation) int64 {
	t.Helper()
	like := `type='grant.denied' AND CAST(payload AS TEXT) LIKE '%"` + string(op) + `"%'`
	return queryInt(t, db, `SELECT (SELECT COUNT(*) FROM audit_tenant_events WHERE `+like+`) + (SELECT COUNT(*) FROM audit_instance_events WHERE `+like+`)`)
}

// The invitation revoke runs under manage-members and masks a refusal as not found.
// With that grant lost after the owner's preflight (on the Incidents clock, read in
// the preflight's transaction, so the loss shows from the next one), the revoke is
// refused while the invitation still exists. The re-read takes the same operation,
// so the item ends blocked, never unknown, and the invitation stays. The preflight
// probe records no denial, so exactly two denials of the revoke operation (the
// revoke's own and the re-read's) show the revoke ran and was refused, rather than
// a preflight that blocked first (none) or an owner that skipped the revoke (one).
func TestIncidentInvitationOwnerBlocksWhenTheRevokeGrantIsLost(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		execRaw(t, db, `INSERT INTO org_email_invitations (id, org_id, email, template, inviter_principal_id, account_id, token_verifier, credential_epoch, created_at, expires_at) VALUES ('ein_rg', 'org_a', 'inv-rg@example.test', 'viewer', 'usr_irsp', NULL, `+blobLit(db, []byte("verifier-ein-rg"))+`, 0, `+ts+`, '2099-01-01T00:00:00.000000Z')`)
		inc := w.openOrg(t, incResponder)
		w.svc.Now = grantLossClockFromNextTx(t, db, incResponder, "manage-members", 1)
		denials := opDenials(t, db, authz.OpEmailInvitationRevoke)
		res, err := w.callOwnerErr(t, incResponder, inc, domain.OwnerEmailInvitation, domain.ObjectKindEmailInvitation, "ein_rg", "org_a")
		if res != service.OwnerBlocked || err != nil {
			t.Errorf("a revoke refused for a lost manage-members = %v, %v; want blocked", res, err)
		}
		if n := opDenials(t, db, authz.OpEmailInvitationRevoke) - denials; n != 2 {
			t.Errorf("%s denials = %d, want 2 (the revoke's and the re-read's)", authz.OpEmailInvitationRevoke, n)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM org_email_invitations WHERE id='ein_rg'`); n != 1 {
			t.Errorf("a refused revoke deleted the invitation")
		}
	})
}

// The SCIM credential revoke masks a refusal as not found. With manage-members lost
// after the first read (on the Incidents clock, read in that read's transaction, so
// the loss shows from the next one), the revoke is refused while the credential is
// live. Its not found goes to the confirming read, which takes the SCIM revoke
// operation, so the item ends blocked, never unknown, and the credential stays live.
// As for invitations, exactly two denials of the revoke operation (the revoke's and
// the confirming read's) show the revoke ran: a first read that blocked records one.
func TestIncidentSCIMOwnerBlocksWhenTheRevokeGrantIsLost(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		execRaw(t, db, `INSERT INTO scim_bindings(id,org_id,provider_kind,provider_id,provider_slug,provider_issuer,subject_source,connection_principal_id,created_at) VALUES ('sbn_rg','org_a','oidc','sbn_rg','sbn_rg','https://idp.example','externalId','mch_it',`+ts+`)`)
		execRaw(t, db, `INSERT INTO scim_credentials (id, org_id, binding_id, principal_id, verifier, credential_epoch, created_at) VALUES ('scc_rg','org_a','sbn_rg','mch_it',`+blobLit(db, []byte("verifier-scc-rg"))+`, (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`)`)
		inc := w.openOrg(t, incResponder)
		w.svc.Now = grantLossClockFromNextTx(t, db, incResponder, "manage-members", 2)
		denials := opDenials(t, db, authz.OpSCIMCredentialRevoke)
		res, err := w.callOwnerErr(t, incResponder, inc, domain.OwnerSCIMCredential, domain.ObjectKindSCIMCredential, "scc_rg", "org_a")
		if res != service.OwnerBlocked || err != nil {
			t.Errorf("a revoke refused for a lost manage-members = %v, %v; want blocked", res, err)
		}
		if n := opDenials(t, db, authz.OpSCIMCredentialRevoke) - denials; n != 2 {
			t.Errorf("%s denials = %d, want 2 (the revoke's and the confirming read's)", authz.OpSCIMCredentialRevoke, n)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM scim_credentials WHERE id='scc_rg' AND revoked_at IS NULL`); n != 1 {
			t.Errorf("a refused revoke changed the credential")
		}
	})
}

// A target the pause cannot reach while it still exists (here one moving between
// environments: the pause matches only an active target and answers not found) is
// not confirmed: the item stays open with a conflict and the target is not paused.
func TestIncidentTargetOwnerDoesNotConfirmATargetThePauseCannotReach(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		execRaw(t, db, `INSERT INTO adapters (id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) VALUES ('adp_mv','org_a','prj_a1','forgejo','https://git.example','usr_alice','active',`+ts+`)`)
		execRaw(t, db, `INSERT INTO adapter_targets (id,org_id,project_id,environment_id,adapter_id,destination_kind,destination_owner,destination_name,destination_id,name_prefix,generation,state,sync_status,created_at) VALUES ('tgt_moving','org_a','prj_a1','env_a1','adp_mv','repository','acme','app',43,'',1,'moving','converged',`+ts+`)`)
		inc := w.openOrg(t, incResponder)
		res, err := w.svc.Owners[domain.OwnerAdapterTargetPause](t.Context(), w.as(incResponder), authz.IncidentItem{IncidentID: inc, OwnerFunction: domain.OwnerAdapterTargetPause, ObjectKind: domain.ObjectKindAdapterTarget, ObjectID: "tgt_moving", Scope: "org_a/prj_a1"})
		if res == service.OwnerConfirmed || !errors.Is(err, domain.ErrConflict) {
			t.Errorf("an unpausable target that exists = %v, %v; want unconfirmed with a conflict", res, err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM adapter_targets WHERE id='tgt_moving' AND paused_at IS NULL`); n != 1 {
			t.Errorf("the target changed")
		}
	})
}

// A project delegation needs the project owner's own revoke: a responder with the
// incident's credential-reset but no manage-identities is refused, the item is
// blocked (it needs another operator), and the delegation stays live. A project
// that does not exist is refused the same way by the authorizer, but it is not a
// missing grant: that item stays unknown, not found, and is never blocked.
func TestIncidentDeveloperRevokeRefusesAProjectDelegationWithoutManageIdentities(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		inc := w.openOrg(t, incLimited)
		res, err := w.callOwnerErr(t, incLimited, inc, domain.OwnerDeveloperRevoke, domain.ObjectKindDeveloperCred, "devc_it", "org_a/prj_a1/env_a1")
		if res != service.OwnerBlocked || err != nil {
			t.Errorf("a project delegation without manage-identities = %v, %v; want blocked", res, err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM developer_credentials WHERE id='devc_it' AND revoked_at IS NULL`); n != 1 {
			t.Errorf("a refused owner revoked the project delegation")
		}
		full := w.openOrg(t, incResponder)
		res, err = w.callOwnerErr(t, incResponder, full, domain.OwnerDeveloperRevoke, domain.ObjectKindDeveloperCred, "devc_it", "org_a/prj_gone/env_gone")
		if res != service.OwnerUnconfirmed || !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("a delegation at a project that does not exist = %v, %v; want unknown, not found", res, err)
		}
	})
}

// The SCIM owner reads the one credential it names: the first call writes exactly
// the revocation event, a retry writes nothing, whatever other bindings the org has.
func TestIncidentSCIMOwnerWritesOnlyTheRevocationEvent(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		for _, b := range []string{"sbn_one", "sbn_two", "sbn_three"} {
			execRaw(t, db, `INSERT INTO scim_bindings(id,org_id,provider_kind,provider_id,provider_slug,provider_issuer,subject_source,connection_principal_id,created_at) VALUES ('`+b+`','org_a','oidc','`+b+`','`+b+`','https://idp.example','externalId','mch_it',`+ts+`)`)
		}
		execRaw(t, db, `INSERT INTO scim_credentials (id, org_id, binding_id, principal_id, verifier, credential_epoch, created_at) VALUES ('scc_three','org_a','sbn_three','mch_it',`+blobLit(db, []byte("verifier-scc-three"))+`, (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`)`)
		inc := w.openOrg(t, incResponder)
		rows := func() int64 { return queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events`) }
		revoked := func() int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type='scim.credential_revoked'`)
		}
		before, beforeRevoked := rows(), revoked()
		if res := w.callOwner(t, incResponder, inc, domain.OwnerSCIMCredential, domain.ObjectKindSCIMCredential, "scc_three", "org_a"); res != service.OwnerConfirmed {
			t.Fatalf("revoke = %v, want confirmed", res)
		}
		if d, r := rows()-before, revoked()-beforeRevoked; d != 1 || r != 1 {
			t.Errorf("first call wrote %d tenant audit rows (%d revocations), want exactly the one revocation", d, r)
		}
		mid := rows()
		if res := w.callOwner(t, incResponder, inc, domain.OwnerSCIMCredential, domain.ObjectKindSCIMCredential, "scc_three", "org_a"); res != service.OwnerConfirmed {
			t.Fatalf("retry = %v, want confirmed", res)
		}
		if d := rows() - mid; d != 0 {
			t.Errorf("retry wrote %d tenant audit rows, want none", d)
		}
	})
}

// The session owner confirms by re-reading the account's sessions. A session the
// revoke did not remove (a test trigger ignores its delete) is still listed, so the
// item stays open; once the delete goes through, it is confirmed.
func TestIncidentSessionOwnerConfirmsOnlyWhenTheReReadDropsTheSession(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		execRaw(t, db, `INSERT INTO sessions (id, principal_id, verifier, artifact, session_generation, credential_epoch, auth_method, factors, authenticated_at, created_at, last_seen_at, idle_expires_at, absolute_expires_at, source_ip, user_agent) `+
			`VALUES ('ses_keep', '`+string(incTarget)+`', `+blobLit(db, []byte("verifier-ses-keep"))+`, 'cli', 1, 0, 'local', '[]', `+ts+`, `+ts+`, `+ts+`, '2099-01-01T00:00:00.000000Z', '2099-01-01T00:00:00.000000Z', '', '')`)
		if db.Engine() == store.EnginePostgres {
			execRaw(t, db, `CREATE FUNCTION keep_session() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$`)
			execRaw(t, db, `CREATE TRIGGER keep_ses_keep BEFORE DELETE ON sessions FOR EACH ROW WHEN (OLD.id = 'ses_keep') EXECUTE FUNCTION keep_session()`)
		} else {
			execRaw(t, db, `CREATE TRIGGER keep_ses_keep BEFORE DELETE ON sessions WHEN old.id = 'ses_keep' BEGIN SELECT RAISE(IGNORE); END`)
		}
		inc := w.openAccount(t, incResponder).Incident.ID
		if res := w.callOwner(t, incResponder, inc, domain.OwnerSessionRevoke, domain.ObjectKindSession, "ses_keep", "instance"); res == service.OwnerConfirmed {
			t.Errorf("a session still listed after the revoke was confirmed")
		}
		execRaw(t, db, `DROP TRIGGER keep_ses_keep`+map[bool]string{true: ` ON sessions`, false: ``}[db.Engine() == store.EnginePostgres])
		if res := w.callOwner(t, incResponder, inc, domain.OwnerSessionRevoke, domain.ObjectKindSession, "ses_keep", "instance"); res != service.OwnerConfirmed {
			t.Errorf("a revoked session = %v, want confirmed", res)
		}
	})
}

// session.revoke re-applies the account's current footprint, as account.contain
// does (CR 4815390468). The account incident is opened on an org A-only account by
// the org A responder; then the account gains an org B access grant. Ending its
// session (and the delegation minted from it) now needs instance authority: the
// org A responder is blocked and both stay live, the instance responder confirms.
// An account holding an instance capability is blocked even for the instance
// responder, and the unchanged single-org account still confirms.
func TestIncidentSessionRevokeAppliesTheAccountsCurrentFootprint(t *testing.T) {
	t.Parallel()
	const orgBAccess = `INSERT INTO access_requests(id,org_id,project_id,environment_id,policy_id,policy_version,requester_principal_id,capabilities,duration_seconds,reason,state,created_at,review_expires_at,granted_at,expires_at) ` +
		`VALUES ('ar_it_ses_b','org_b','prj_b1','env_b1','policy_fixture',1,'usr_itarget','["read"]',3600,'session footprint fixture','granted',` + ts + `,` + ts + `,` + ts + `,'2099-01-01T00:00:00.000000Z');` +
		`INSERT INTO access_grants(id,principal_id,capability,org_id,project_id,env_id,request_id,created_at,expires_at) ` +
		`VALUES ('ag_it_ses_b','usr_itarget','read','org_b','prj_b1','env_b1','ar_it_ses_b',` + ts + `,'2099-01-01T00:00:00.000000Z')`
	const instanceCap = `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_it_ses_inst', 'usr_itarget', 'instance-config', NULL, ` + ts + `)`
	for _, tc := range []struct {
		name  string
		grow  []string
		actor domain.PrincipalID
		want  service.IncidentOwnerResult
	}{
		{"single-org", nil, incResponder, service.OwnerConfirmed},
		{"org-b-access/org-responder", strings.Split(orgBAccess, ";"), incResponder, service.OwnerBlocked},
		{"org-b-access/instance-responder", strings.Split(orgBAccess, ";"), incInstance, service.OwnerConfirmed},
		{"instance-capability", []string{instanceCap}, incInstance, service.OwnerBlocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				w := newIncidentWorld(t, db)
				w.realOwners()
				insertDeveloperCredential(t, db, "devc_it_ses", "devp_it_ses", string(incTarget), "org_a", "prj_a1", "env_a1", "2099-01-01T00:00:00.000000Z")
				execRaw(t, db, `UPDATE developer_credentials SET parent_session_id='ses_it_1' WHERE id='devc_it_ses'`)
				v := w.openAccount(t, incResponder)
				if v.Incident.OrgID != orgA {
					t.Fatalf("incident org = %q, want org_a", v.Incident.OrgID)
				}
				for _, q := range tc.grow {
					execRaw(t, db, q)
				}
				res, err := w.callOwnerErr(t, tc.actor, v.Incident.ID, domain.OwnerSessionRevoke, domain.ObjectKindSession, "ses_it_1", "instance")
				if res != tc.want || err != nil {
					t.Fatalf("session.revoke = %v, %v; want %v", res, err, tc.want)
				}
				live := int64(1)
				if tc.want == service.OwnerConfirmed {
					live = 0
				}
				if n := queryInt(t, db, `SELECT COUNT(*) FROM sessions WHERE id='ses_it_1'`); n != live {
					t.Errorf("sessions ses_it_1 = %d, want %d", n, live)
				}
				if n := queryInt(t, db, `SELECT COUNT(*) FROM developer_credentials WHERE id='devc_it_ses' AND revoked_at IS NULL`); n != live {
					t.Errorf("live delegations minted from ses_it_1 = %d, want %d", n, live)
				}
			})
		})
	}
}

// An org incident's account owner answers a principal of another org exactly as
// it answers no principal: not found, with no audit row on either trail.
func TestIncidentAccountContainRefusesForeignAndMissingPrincipalsAlike(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		inc := w.openOrg(t, incResponder)
		events := func() int64 {
			return queryInt(t, db, `SELECT (SELECT COUNT(*) FROM audit_tenant_events) + (SELECT COUNT(*) FROM audit_instance_events)`)
		}
		for _, p := range []domain.PrincipalID{incOrgB, "usr_missing"} {
			before := events()
			w.ownerRefusedNotFound(t, incResponder, inc, domain.OwnerAccountContain, domain.ObjectKindAccount, string(p), "org_a")
			if n := events() - before; n != 0 {
				t.Errorf("refusing %s wrote %d audit events, want 0", p, n)
			}
		}
	})
}

// The incident reads only the rows it needs (#1679). Each case plants one row
// that no read can decode, outside what the incident asks about: reading the
// wider listing again fails on it. SQLite only, since a PostgreSQL timestamp
// cannot hold an undecodable value.
func TestIncidentReadsOnlyTheRowsItAsksAbout(t *testing.T) {
	t.Parallel()
	const bad = `'not-a-time'`
	badGrant := func(t *testing.T, db *store.DB, principal domain.PrincipalID, project string) {
		t.Helper()
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, created_at) VALUES ('g_it_bad', '`+string(principal)+`', 'read', 'org_a', `+project+`, `+bad+`)`)
		execRaw(t, db, `INSERT INTO grant_origins (id, grant_id, kind, subject, created_at) VALUES ('gro_it_bad', 'g_it_bad', 'manual', '`+string(principal)+`', `+ts+`)`)
	}
	t.Run("owner membership check", func(t *testing.T) {
		db := seededDB(t, openSQLite)
		w := newIncidentWorld(t, db)
		w.realOwners()
		inc := w.openOrg(t, incResponder)
		badGrant(t, db, alice, "NULL")
		if res := w.callOwner(t, incResponder, inc, domain.OwnerAccountContain, domain.ObjectKindAccount, string(incTarget), "org_a"); res != service.OwnerConfirmed {
			t.Errorf("contain beside another member's undecodable grant = %v, want confirmed", res)
		}
	})
	t.Run("project grant census", func(t *testing.T) {
		db := seededDB(t, openSQLite)
		w := newIncidentWorld(t, db)
		target := service.IncidentTarget{Kind: domain.IncidentScopeProject, Scope: domain.Scope{Org: orgA, Project: prjA1}}
		want := queryInt(t, db, `SELECT COUNT(*) FROM grants g WHERE g.org_id='org_a' AND g.project_id='prj_a1' AND EXISTS (SELECT 1 FROM grant_origins o WHERE o.grant_id=g.id)`)
		badGrant(t, db, alice, "'prj_a2'")
		v, err := w.svc.Open(t.Context(), w.as(incResponder), target)
		if err != nil {
			t.Fatalf("open beside a sibling project's undecodable grant: %v", err)
		}
		if want == 0 || int64(v.Census.Grants) != want {
			t.Errorf("project census = %+v, want %d grants", v.Census, want)
		}
	})
	t.Run("account rule census", func(t *testing.T) {
		db := seededDB(t, openSQLite)
		w := newIncidentWorld(t, db)
		rule := func(id string, principal domain.PrincipalID, at string) {
			execRaw(t, db, `INSERT INTO rules (id,org_id,principal_id,capability,project_mode,env_mode,key_mode,created_by,created_at) VALUES ('`+id+`', 'org_a', '`+string(principal)+`', 'read', 'all', 'all', 'all', '`+string(principal)+`', `+at+`)`)
		}
		rule("rul_it_target", incTarget, ts)
		rule("rul_it_bad", alice, bad)
		if v := w.openAccount(t, incResponder); v.Census.Rules != 1 {
			t.Errorf("account census = %+v, want 1 rule", v.Census)
		}
	})
}

// A second item under one page prefix is refused, not left out in silence: the
// insert ignores only a repeat of the same object (#2345).
func TestIncidentItemPrefixCollisionFails(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		incident := w.openOrg(t, incResponder)
		add := func(id, object string) error {
			return tx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
				_, err := az.AddIncidentItem(ctx, authz.NewIncidentItem{ID: id, IncidentID: incident, OwnerFunction: domain.OwnerDeveloperRevoke, ObjectKind: domain.ObjectKindDeveloperCred, ObjectID: object,
					Scope: "org_a", Outcome: domain.ItemPending, At: time.Now().UTC()})
				return err
			})
		}
		const prefix = "inci_00000000000000000000000"
		if err := add(prefix+"-a", "one"); err != nil {
			t.Fatal(err)
		}
		if err := add(prefix+"-b", "one"); err != nil {
			t.Fatalf("repeat of the same object: %v", err)
		}
		if err := add(prefix+"-c", "two"); err == nil {
			t.Fatal("a second object under the same prefix was accepted")
		}
	})
}
