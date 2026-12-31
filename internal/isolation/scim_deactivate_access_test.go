package isolation

import (
	"encoding/hex"
	"errors"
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

// scimPerson attaches an existing person to a new binding, as an identity
// provider does that already knows them.
type scimPerson struct {
	s             *service.SCIM
	wire          service.Actor
	binding, user string
	principal     domain.PrincipalID
}

func attachSCIMPerson(t *testing.T, db *store.DB, slug string, principal domain.PrincipalID) scimPerson {
	t.Helper()
	binding, token := newSCIMBinding(t, db, slug)
	if queryInt(t, db, `SELECT COUNT(*) FROM accounts WHERE principal_id = '`+string(principal)+`'`) == 0 {
		execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, created_at) `+
			`VALUES ('acc_`+slug+`', '`+string(principal)+`', '`+slug+`@example.test', 'Person', `+ts+`)`)
	}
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
func blobLiteral(db *store.DB, tag string) string {
	if db.PG() != nil {
		return `'\x` + hex.EncodeToString([]byte(tag)) + `'::bytea`
	}
	return `X'` + hex.EncodeToString([]byte(tag)) + `'`
}

func manualRemains(t *testing.T, db *store.DB) int64 {
	t.Helper()
	return queryInt(t, db, `SELECT COUNT(*) FROM scim_attention WHERE state = 'manual_grants_remain'`)
}

func TestSCIMDeactivationEndsAccessGivenByHand(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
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
		for _, org := range []string{"a", "b"} {
			execRaw(t, db, `INSERT INTO org_email_invitations (id, org_id, email, template, inviter_principal_id, account_id, token_verifier, credential_epoch, created_at, expires_at) `+
				`SELECT 'inv_leaver_`+org+`', 'org_`+org+`', 'leaver@example.test', 'viewer', '`+string(orgAdmin)+`', id, `+blobLiteral(db, org)+`, 0, `+ts+`, `+ts+` FROM accounts WHERE principal_id = `+id)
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
		for _, typ := range []string{"grant.revoked", "rule.revoked", "access.cancelled", "member.email_invitation_revoked"} {
			events[typ] = orgEventCount(t, db, typ)
		}

		p.setActive(t, p.user, false)

		after := memberState(t, db, leaver)
		if after["grants"]+after["rules"]+after["credentials"] != 0 {
			t.Fatalf("access left in the org: %v", after)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM access_requests WHERE id = 'ar_leaver_a' AND state = 'cancelled'`); n != 1 {
			t.Fatal("an open request survived: approving it would give access back")
		}
		if ids := queryStrings(t, db, `SELECT id FROM org_email_invitations`); strings.TrimSpace(ids) != "inv_leaver_b" {
			t.Fatalf("invitations left = %q, want only the other org's: accepting one would give access back", ids)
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
		for typ, want := range map[string]int64{"grant.revoked": before["grants"], "rule.revoked": 1, "access.cancelled": 1, "member.email_invitation_revoked": 1} {
			if got := orgEventCount(t, db, typ) - events[typ]; got != want {
				t.Errorf("%s events = %d, want %d", typ, got, want)
			}
		}
		// The trail tells a grant given by hand from one the group gave.
		payloads := queryStrings(t, db, `SELECT payload FROM audit_tenant_events WHERE type = 'grant.revoked' ORDER BY seq`)
		for _, kind := range []string{`"origin_kind":"manual"`, `"origin_kind":"manual,scim"`} {
			if !strings.Contains(payloads, kind) {
				t.Errorf("no grant.revoked event carries %s", kind)
			}
		}
		if manualRemains(t, db) != 0 {
			t.Error("nothing given by hand remains, so nothing may warn about it")
		}

		p.setActive(t, p.user, true)
		if !held(t, db, leaver, domain.CapRead, prjScope()) || memberState(t, db, leaver)["grants"] != 1 {
			t.Fatal("reactivation must give back the group's grant and nothing given by hand")
		}
	})
}

func TestSCIMDeactivationEndsTemporaryAccess(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		h := newAccessHarness(t, db)
		if _, err := h.access.CreatePolicy(t.Context(), h.session(prjAdmin, true), h.proj, h.policy(nil, custodian)); err != nil {
			t.Fatal(err)
		}
		p := attachSCIMPerson(t, db, "temporary", reader)
		granted := h.request("reveal")
		h.approve(granted)
		open := h.request("edit")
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
		for _, typ := range []string{"access.cancelled", "access.revoked"} {
			if n := orgEventCount(t, db, typ); n != 1 {
				t.Errorf("%s events = %d, want 1", typ, n)
			}
		}
		if got := memberState(t, db, reader)["generation"]; got != generation {
			t.Errorf("session generation moved from %d to %d", generation, got)
		}
	})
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
		before := memberState(t, db, leaver)
		if before["grants"] == 0 || before["rules"] != 1 {
			t.Fatalf("setup: %v", before)
		}

		p.setActive(t, p.user, false)
		after := memberState(t, db, leaver)
		if after["grants"] != before["grants"] || after["rules"] != 1 {
			t.Fatalf("access ended while the person's other user is active: %v to %v", before, after)
		}

		p.setActive(t, second, false)
		after = memberState(t, db, leaver)
		if after["grants"]+after["rules"] != 0 {
			t.Fatalf("access left after the last user was deactivated: %v", after)
		}
		if manualRemains(t, db) != 0 {
			t.Fatal("the warning on the person's first user outlived the access it warned about")
		}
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
