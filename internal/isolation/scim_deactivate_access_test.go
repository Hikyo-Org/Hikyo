package isolation

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Switching a person off at the identity provider also ends the access people
// gave them by hand in that org (#1831).

// scimPerson is one person whom an identity provider manages through a binding.
type scimPerson struct {
	s             *service.SCIM
	wire          service.Actor
	binding, user string
	principal     domain.PrincipalID
}

// attachedAccount returns the principal's account, creating one named slug.
func attachedAccount(t *testing.T, db *store.DB, slug string, principal domain.PrincipalID) string {
	t.Helper()
	if queryInt(t, db, `SELECT COUNT(*) FROM accounts WHERE principal_id = '`+string(principal)+`'`) == 0 {
		execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, created_at) `+
			`VALUES ('acc_`+slug+`', '`+string(principal)+`', '`+slug+`@example.test', 'Person', `+ts+`)`)
	}
	return queryString(t, db, `SELECT id FROM accounts WHERE principal_id = '`+string(principal)+`'`)
}

// attachSCIMPerson provisions an existing person through a new binding, as an
// identity provider does that already knows them.
func attachSCIMPerson(t *testing.T, db *store.DB, slug string, principal domain.PrincipalID) scimPerson {
	t.Helper()
	binding, token := newSCIMBinding(t, db, slug)
	attachedAccount(t, db, slug, principal)
	execRaw(t, db, `INSERT INTO external_identities (id, account_id, kind, issuer, subject, provider_id, credential_epoch, created_at) `+
		`SELECT 'eid_`+slug+`', id, 'oidc', 'https://`+slug+`.example.test', '`+slug+`', '`+slug+`', 0, `+ts+` FROM accounts WHERE principal_id = '`+string(principal)+`'`)
	p := scimPerson{s: scimSvc(db), wire: service.SCIMCredentialActor(token, binding), binding: binding, principal: principal}
	p.user = p.create(t, slug)
	if got := principalOf(t, db, accountOf(t, db, p.user)); got != principal {
		t.Fatalf("the SCIM user attached to %s, want %s", got, principal)
	}
	return p
}

func (p scimPerson) create(t *testing.T, subject string) string {
	t.Helper()
	user, err := p.s.CreateUser(t.Context(), p.wire, orgA, p.binding, service.DesiredUser{
		Active: true, UserName: subject + "@example.test", ExternalID: subject, SubjectRaw: subject,
	})
	if err != nil {
		t.Fatal(err)
	}
	return user.ID
}

func (p scimPerson) setActive(t *testing.T, user string, active bool) {
	t.Helper()
	if _, err := p.s.PatchUser(t.Context(), p.wire, orgA, p.binding, user,
		[]service.UserPatchCommand{service.UserPatchSetActive{Active: active}}); err != nil {
		t.Fatal(err)
	}
}

// seedManualRemains writes the warning a deactivation raised before it removed
// access given by hand.
func seedManualRemains(t *testing.T, db *store.DB, binding, user string) {
	t.Helper()
	execRaw(t, db, `INSERT INTO scim_attention (id, org_id, binding_id, state, subject_ref, cause, entered_at) `+
		`VALUES ('sat_`+user+`', 'org_a', '`+binding+`', 'manual_grants_remain', '`+user+`', 'deprovision', `+ts+`)`)
}

// blobLiteral is a distinct token verifier in the engine's own syntax.
func blobLiteral(db *store.DB, tag int) string {
	if db.Engine() == store.EnginePostgres {
		return `'\x` + fmt.Sprintf("%02x", tag) + `'::bytea`
	}
	return `X'` + fmt.Sprintf("%02x", tag) + `'`
}

func manualRemains(t *testing.T, db *store.DB) int64 {
	t.Helper()
	return queryInt(t, db, `SELECT COUNT(*) FROM scim_attention WHERE state = 'manual_grants_remain'`)
}

// wantManualRecorded checks that exactly one deactivation is recorded with this answer
// to whether grants given by hand remain.
func wantManualRecorded(t *testing.T, db *store.DB, remain bool) {
	t.Helper()
	if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'scim.user_deprovisioned' AND payload LIKE '%"manual_grants_remain":`+strconv.FormatBool(remain)+`%'`); n != 1 {
		t.Fatalf("%d deactivations recorded with manual_grants_remain %v, want 1", n, remain)
	}
}

func TestSCIMDeactivationEndsAccessGivenByHand(t *testing.T) {
	forEngines(t, runSCIMDeactivationEndsAccessGivenByHand)
}

func runSCIMDeactivationEndsAccessGivenByHand(t *testing.T, db *store.DB) {
	_, leaver := leaverFixture(t, db, "leaver-scim")
	p := attachSCIMPerson(t, db, "leaver", leaver)
	// One grant is held both ways: a person gave read on the project and a
	// group mapping gives it too.
	if _, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.GrantSpec{Target: leaver, Capability: domain.CapRead, Scope: prjScope()}); err != nil {
		t.Fatal(err)
	}
	group, err := p.s.CreateGroup(t.Context(), p.wire, orgA, p.binding, service.DesiredGroup{DisplayName: "Readers", Members: []string{p.user}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.s.CreateMapping(t.Context(), service.LocalPrincipal(orgAdmin), orgA, p.binding,
		service.SCIMMappingSpec{GroupID: group.ID, Template: domain.TemplateViewer, ProjectID: string(prjA1)}); err != nil {
		t.Fatal(err)
	}
	id := "'" + string(leaver) + "'"
	execRaw(t, db, `INSERT INTO access_requests (id, org_id, project_id, environment_id, policy_id, policy_version, requester_principal_id, capabilities, duration_seconds, reason, state, created_at, review_expires_at) VALUES ('ar_leaver_a', 'org_a', 'prj_a1', 'env_a1', 'pol_a', 1, `+id+`, '["reveal"]', 3600, 'org a', 'open', `+ts+`, `+ts+`)`)
	// Break-glass access was given by a person too.
	if _, err := grantSvc(db).BreakGlassGrant(t.Context(), service.GrantSpec{Target: leaver, Capability: domain.CapEdit, Scope: orgAScope}); err != nil {
		t.Fatal(err)
	}
	// Someone else in the org, whose rule and invitation must stay.
	bystander := attachedAccount(t, db, "bystander", reader)
	if _, err := (&service.Rules{DB: db}).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.RuleSpec{
		Target: reader, Capability: domain.CapRead, Org: orgA,
		Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll},
	}); err != nil {
		t.Fatal(err)
	}
	account := accountOf(t, db, p.user)
	for i, inv := range [][3]string{{"inv_a", "org_a", account}, {"inv_b", "org_b", account}, {"inv_other", "org_a", bystander}} {
		execRaw(t, db, `INSERT INTO org_email_invitations (id, org_id, email, template, inviter_principal_id, account_id, token_verifier, credential_epoch, created_at, expires_at) `+
			`VALUES ('`+inv[0]+`', '`+inv[1]+`', '`+inv[0]+`@example.test', 'viewer', '`+string(orgAdmin)+`', '`+inv[2]+`', `+blobLiteral(db, i)+`, 0, `+ts+`, '2099-01-01T00:00:00.000000Z')`)
	}
	token := mintStrongSession(t, db, leaver)
	_, projects, _ := services(t, db)
	if _, err := projects.Get(t.Context(), service.Bearer(token), prjScope()); err != nil {
		t.Fatalf("setup: the person reads the project: %v", err)
	}
	before := memberState(t, db, leaver)
	if before["grants"] < 3 || before["rules"] != 1 || before["credentials"] != 1 || before["sessions"] == 0 {
		t.Fatalf("setup: %v", before)
	}
	events := map[string]int64{}
	for _, typ := range []string{"grant.revoked", "rule.revoked", "access.cancelled"} {
		events[typ] = orgEventCount(t, db, typ)
	}

	p.setActive(t, p.user, false)

	after := memberState(t, db, leaver)
	if after["grants"]+after["rules"]+after["credentials"] != 0 {
		t.Fatalf("access left in the org: %v", after)
	}
	// The access in org B is not this org's to report.
	wantManualRecorded(t, db, false)
	if n := queryInt(t, db, `SELECT COUNT(*) FROM access_requests WHERE id = 'ar_leaver_a' AND state = 'cancelled'`); n != 1 {
		t.Fatal("an open request survived: approving it would give access back")
	}
	// The invitation can no longer be accepted, and stays listed so that nobody
	// learns whose address it is.
	for id, want := range map[string]int64{"inv_a": 0, "inv_b": 1, "inv_other": 1} {
		if got := queryInt(t, db, `SELECT COUNT(account_id) FROM org_email_invitations WHERE id = '`+id+`'`); got != want {
			t.Errorf("invitation %s bound to an account = %d, want %d", id, got, want)
		}
	}
	if n := queryInt(t, db, `SELECT COUNT(*) FROM org_email_invitations`); n != 3 {
		t.Errorf("invitations listed = %d, want all 3", n)
	}
	if n := memberState(t, db, reader)["rules"]; n != 1 {
		t.Errorf("someone else's rules = %d, want 1", n)
	}
	for _, same := range []string{"sessions", "generation", "instance", "grants_b", "credentials_b", "live_b", "requests_b", "values"} {
		if after[same] != before[same] {
			t.Errorf("%s changed from %d to %d: only access in this org may end", same, before[same], after[same])
		}
	}
	if _, err := projects.Get(t.Context(), service.Bearer(token), prjScope()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("the same session in this org = %v, want not found", err)
	}
	if _, err := (&service.Projects{DB: db}).List(t.Context(), service.Bearer(token), orgB); err != nil {
		t.Fatalf("the same session in the other org: %v", err)
	}
	for typ, want := range map[string]int64{"grant.revoked": before["grants"], "rule.revoked": 1, "access.cancelled": 1} {
		if got := orgEventCount(t, db, typ) - events[typ]; got != want {
			t.Errorf("%s events = %d, want %d", typ, got, want)
		}
	}
	// The trail tells a grant given by hand from one the group gave.
	payloads := queryStrings(t, db, `SELECT payload FROM audit_tenant_events WHERE type = 'grant.revoked' ORDER BY seq`)
	for _, kind := range []string{`"origin_kind":"manual"`, `"origin_kind":"manual,scim"`, `"origin_kind":"break-glass`} {
		if !strings.Contains(payloads, kind) {
			t.Errorf("no grant.revoked event carries %s", kind)
		}
	}
	if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'grant.revoked' AND payload LIKE '%"origin_kind":"manual"%' AND payload LIKE '%"origin_binding"%'`); n != 0 {
		t.Errorf("%d events name a binding for a grant given only by hand", n)
	}
	if manualRemains(t, db) != 0 {
		t.Error("nothing given by hand remains, so nothing may warn about it")
	}

	p.setActive(t, p.user, true)
	if !held(t, db, leaver, domain.CapRead, prjScope()) || memberState(t, db, leaver)["grants"] != 1 {
		t.Fatal("reactivation must give back the group's grant and nothing given by hand")
	}
}

func TestSCIMDeactivationEndsTemporaryAccess(t *testing.T) {
	forEngines(t, runSCIMDeactivationEndsTemporaryAccess)
}

func runSCIMDeactivationEndsTemporaryAccess(t *testing.T, db *store.DB) {
	h := newAccessHarness(t, db)
	if _, err := h.access.CreatePolicy(t.Context(), h.session(prjAdmin, true), h.proj, h.policy(nil, custodian)); err != nil {
		t.Fatal(err)
	}
	p := attachSCIMPerson(t, db, "temporary", reader)
	granted := h.request("reveal")
	h.approve(granted)
	open := h.request("edit")
	// Access that already ended keeps its own ending: the expiry sweep records it.
	execRaw(t, db, `INSERT INTO access_requests (id, org_id, project_id, environment_id, policy_id, policy_version, requester_principal_id, capabilities, duration_seconds, reason, state, created_at, review_expires_at, granted_at, expires_at) VALUES ('ar_ended', 'org_a', 'prj_a1', 'env_a1', 'pol_a', 1, '`+string(reader)+`', '["reveal"]', 60, 'ended', 'granted', `+ts+`, `+ts+`, `+ts+`, `+ts+`)`)
	if h.liveRows(granted) != 1 || !h.authorizedAt(reader, authz.OpValueReveal, time.Now()) {
		t.Fatal("setup: the person needs live temporary access")
	}
	generation := memberState(t, db, reader)["generation"]

	p.setActive(t, p.user, false)

	if h.liveRows(granted) != 0 || h.state(granted) != string(store.AccessStateRevoked) || h.authorizedAt(reader, authz.OpValueReveal, time.Now()) {
		t.Fatalf("temporary access survived: %d rows, state %s", h.liveRows(granted), h.state(granted))
	}
	if h.state(open) != string(store.AccessStateCancelled) {
		t.Fatalf("open request = %s, want cancelled", h.state(open))
	}
	if h.state("ar_ended") != string(store.AccessStateGranted) {
		t.Fatalf("access that had ended = %s, want it left to the expiry sweep", h.state("ar_ended"))
	}
	for _, typ := range []string{"access.cancelled", "access.revoked"} {
		if n := orgEventCount(t, db, typ); n != 1 {
			t.Errorf("%s events = %d, want 1", typ, n)
		}
	}
	if got := memberState(t, db, reader)["generation"]; got != generation {
		t.Errorf("session generation moved from %d to %d", generation, got)
	}
}

// Two SCIM users can belong to one account. While the provider keeps one of
// them active it has not switched the person off.
func TestSCIMDeactivationKeepsAccessOfAnActiveSecondUser(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		_, leaver := leaverFixture(t, db, "leaver-twice")
		p := attachSCIMPerson(t, db, "twice", leaver)
		execRaw(t, db, `INSERT INTO external_identities (id, account_id, kind, issuer, subject, provider_id, credential_epoch, created_at) `+
			`SELECT 'eid_twice_2', id, 'oidc', 'https://twice.example.test', 'twice-2', 'twice', 0, `+ts+` FROM accounts WHERE principal_id = '`+string(leaver)+`'`)
		second := p.create(t, "twice-2")
		seedManualRemains(t, db, p.binding, p.user)
		id := "'" + string(leaver) + "'"
		execRaw(t, db, `INSERT INTO access_requests (id, org_id, project_id, environment_id, policy_id, policy_version, requester_principal_id, capabilities, duration_seconds, reason, state, created_at, review_expires_at) VALUES ('ar_twice', 'org_a', 'prj_a1', 'env_a1', 'pol_a', 1, `+id+`, '["reveal"]', 3600, 'org a', 'open', `+ts+`, `+ts+`)`)
		execRaw(t, db, `INSERT INTO org_email_invitations (id, org_id, email, template, inviter_principal_id, account_id, token_verifier, credential_epoch, created_at, expires_at) `+
			`VALUES ('inv_twice', 'org_a', 'twice@example.test', 'viewer', '`+string(orgAdmin)+`', '`+accountOf(t, db, second)+`', `+blobLiteral(db, 1)+`, 0, `+ts+`, '2099-01-01T00:00:00.000000Z')`)
		pending := func() int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM access_requests WHERE id = 'ar_twice' AND state = 'open'`) +
				queryInt(t, db, `SELECT COUNT(account_id) FROM org_email_invitations WHERE id = 'inv_twice'`)
		}
		before := memberState(t, db, leaver)
		if before["grants"] == 0 || before["rules"] != 1 || pending() != 2 {
			t.Fatalf("setup: %v", before)
		}

		p.setActive(t, p.user, false)
		after := memberState(t, db, leaver)
		if after["grants"] != before["grants"] || after["rules"] != 1 || after["credentials"] != before["credentials"] || pending() != 2 {
			t.Fatalf("access ended while the person's other user is active: %v to %v", before, after)
		}
		if manualRemains(t, db) != 1 {
			t.Fatal("the warning went away while the grants it names remain")
		}
		wantManualRecorded(t, db, true)

		p.setActive(t, second, false)
		after = memberState(t, db, leaver)
		if after["grants"]+after["rules"]+after["credentials"]+pending() != 0 {
			t.Fatalf("access left after the last user was deactivated: %v", after)
		}
		if manualRemains(t, db) != 0 {
			t.Fatal("the warning on the person's first user outlived the access it warned about")
		}
	})
}

// While the person's other user is active, the event says whether a grant given by
// hand remains: one that a group gave too counts, one that only a group gives does not.
func TestSCIMDeactivationRecordsWhetherAGrantByHandRemains(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		for _, byHand := range []bool{true, false} {
			slug, person := "groupandhand", domain.PrincipalID("usr_groupandhand")
			if !byHand {
				slug, person = "grouponly", "usr_grouponly"
			}
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+string(person)+`', 'human', `+ts+`)`)
			p := attachSCIMPerson(t, db, slug, person)
			execRaw(t, db, `INSERT INTO external_identities (id, account_id, kind, issuer, subject, provider_id, credential_epoch, created_at) `+
				`SELECT 'eid_`+slug+`_2', id, 'oidc', 'https://`+slug+`.example.test', '`+slug+`-2', '`+slug+`', 0, `+ts+` FROM accounts WHERE principal_id = '`+string(person)+`'`)
			p.create(t, slug+"-2")
			group, err := p.s.CreateGroup(t.Context(), p.wire, orgA, p.binding, service.DesiredGroup{DisplayName: "Readers", Members: []string{p.user}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.s.CreateMapping(t.Context(), service.LocalPrincipal(orgAdmin), orgA, p.binding,
				service.SCIMMappingSpec{GroupID: group.ID, Template: domain.TemplateViewer, ProjectID: string(prjA1)}); err != nil {
				t.Fatal(err)
			}
			if byHand {
				if _, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.GrantSpec{Target: person, Capability: domain.CapRead, Scope: prjScope()}); err != nil {
					t.Fatal(err)
				}
			}
			p.setActive(t, p.user, false)
			wantManualRecorded(t, db, byHand)
		}
	})
}

// Break-glass access counts as given by hand, and a later grant that only another
// binding still gives does not undo the answer.
func TestSCIMDeactivationRecordsBreakGlassAccessThatRemains(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		person := domain.PrincipalID("usr_glass")
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_glass', 'human', `+ts+`)`)
		p := attachSCIMPerson(t, db, "glass", person)
		execRaw(t, db, `INSERT INTO external_identities (id, account_id, kind, issuer, subject, provider_id, credential_epoch, created_at) `+
			`SELECT 'eid_glass_2', id, 'oidc', 'https://glass.example.test', 'glass-2', 'glass', 0, `+ts+` FROM accounts WHERE principal_id = 'usr_glass'`)
		p.create(t, "glass-2")
		if _, err := grantSvc(db).BreakGlassGrant(t.Context(), service.GrantSpec{Target: person, Capability: domain.CapEdit, Scope: orgAScope}); err != nil {
			t.Fatal(err)
		}
		// The deactivation reads grants in id order, so these come last.
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, created_at) VALUES ('zz_shared', 'usr_glass', 'read', 'org_a', 'prj_a1', `+ts+`), ('zzz_other', 'usr_glass', 'read', 'org_a', 'prj_a2', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grant_origins (id, grant_id, kind, subject, created_at) VALUES ('gor_glass_other', 'zzz_other', '`+string(domain.OriginSCIM)+`', '`+domain.SCIMOriginKey{Binding: "scb_other", MappingRow: "map_other", Group: "grp_glass"}.Subject()+`', `+ts+`)`)
		for i, binding := range []string{p.binding, "scb_other"} {
			key := domain.SCIMOriginKey{Binding: binding, MappingRow: "map_glass", Group: "grp_glass"}
			execRaw(t, db, `INSERT INTO grant_origins (id, grant_id, kind, subject, created_at) VALUES ('gor_glass_`+strconv.Itoa(i)+`', 'zz_shared', '`+string(domain.OriginSCIM)+`', '`+key.Subject()+`', `+ts+`)`)
		}

		p.setActive(t, p.user, false)

		if n := queryInt(t, db, `SELECT COUNT(*) FROM grant_origins WHERE grant_id = 'zz_shared'`); n != 1 {
			t.Fatalf("%d origins on the shared grant, want the other binding's only", n)
		}
		wantManualRecorded(t, db, true)
	})
}

// A person deactivated by an earlier version keeps what they were given and the
// warning about it. Deleting the user at the provider ends both.
func TestSCIMDeleteEndsAccessLeftByAnEarlierDeactivation(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		p := attachSCIMPerson(t, db, "earlier", reader)
		p.setActive(t, p.user, false)
		if _, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.GrantSpec{Target: reader, Capability: domain.CapEdit, Scope: prjScope()}); err != nil {
			t.Fatal(err)
		}
		seedManualRemains(t, db, p.binding, p.user)
		if err := p.s.DeleteUser(t.Context(), p.wire, orgA, p.binding, p.user); err != nil {
			t.Fatal(err)
		}
		if n := memberState(t, db, reader)["grants"]; n != 0 || manualRemains(t, db) != 0 {
			t.Fatalf("%d grants and %d warnings left after the user was deleted", n, manualRemains(t, db))
		}
	})
}

// Deleting the flagged user while the account's other user is active keeps the
// access, but the warning goes: its user is gone.
func TestSCIMDeleteClearsTheWarningOfOneOfTwoUsers(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		p := attachSCIMPerson(t, db, "one-of-two", reader)
		execRaw(t, db, `INSERT INTO external_identities (id, account_id, kind, issuer, subject, provider_id, credential_epoch, created_at) `+
			`SELECT 'eid_two', id, 'oidc', 'https://one-of-two.example.test', 'two', 'one-of-two', 0, `+ts+` FROM accounts WHERE principal_id = '`+string(reader)+`'`)
		p.create(t, "two")
		seedManualRemains(t, db, p.binding, p.user)
		before := memberState(t, db, reader)["grants"]
		if err := p.s.DeleteUser(t.Context(), p.wire, orgA, p.binding, p.user); err != nil {
			t.Fatal(err)
		}
		if n := memberState(t, db, reader)["grants"]; before == 0 || n != before {
			t.Fatalf("grants went from %d to %d while the other user is active", before, n)
		}
		if n := manualRemains(t, db); n != 0 {
			t.Fatalf("%d warnings left on a deleted user", n)
		}
	})
}

// The last member manager keeps that one grant whoever gave it: refusing would
// leave the provider retrying for ever, and removing it would leave nobody who
// can manage the org. It is no longer a grant given by hand.
func TestSCIMDeactivationRetainsTheLastManagerGivenByHand(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		p := attachSCIMPerson(t, db, "last-manager", reader)
		for _, c := range []domain.Capability{domain.CapManageMembers, domain.CapEdit} {
			if _, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.GrantSpec{Target: reader, Capability: c, Scope: orgAScope}); err != nil {
				t.Fatal(err)
			}
		}
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE capability = 'manage-members' AND principal_id <> '`+string(reader)+`')`)
		execRaw(t, db, `DELETE FROM grants WHERE capability = 'manage-members' AND principal_id <> '`+string(reader)+`'`)

		p.setActive(t, p.user, false)

		if n := memberState(t, db, reader)["grants"]; n != 1 || !held(t, db, reader, domain.CapManageMembers, orgAScope) {
			t.Fatalf("%d grants left, want only manage-members", n)
		}
		wantManualRecorded(t, db, false)
		if kinds := queryStrings(t, db, `SELECT kind FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE principal_id = '`+string(reader)+`')`); strings.TrimSpace(kinds) != string(domain.OriginLockoutRetention) {
			t.Fatalf("the kept grant's origins = %q, want only the retention", kinds)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM scim_attention WHERE state = 'lockout_retention'`); n != 1 {
			t.Fatalf("lockout warnings = %d, want 1", n)
		}
		if _, err := grantSvc(db).BreakGlassGrant(t.Context(), service.GrantSpec{Target: grantee, Capability: domain.CapManageMembers, Scope: orgAScope}); err != nil {
			t.Fatal(err)
		}
		if n := memberState(t, db, reader)["grants"]; n != 0 {
			t.Fatalf("%d grants left once somebody else manages members", n)
		}
	})
}
