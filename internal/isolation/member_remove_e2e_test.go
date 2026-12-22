package isolation

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// Removing an org member in one transaction (#1832).

// leaverFixture is a person with every kind of access one removal ends in org
// A, a personal value there, and a grant in org B that must survive it.
func leaverFixture(t *testing.T, db *store.DB, username string) (personalEnv, domain.PrincipalID) {
	t.Helper()
	e := personalFixture(t, db, username)
	leaver := domain.PrincipalID(e.admin.boot.PrincipalID)
	e.setOwn(t, ceremonySecretA, e.keyA, personalPlain)
	mintDeveloper(t, db, &e.ceremonyEnv, time.Hour, false)
	for i, scope := range []domain.Scope{prjScope(), envScope(envA1)} {
		if _, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.GrantSpec{Target: leaver, Capability: domain.CapPin, Scope: scope}); err != nil {
			t.Fatalf("grant %d: %v", i, err)
		}
	}
	if _, err := (&service.Rules{DB: db}).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.RuleSpec{
		Target: leaver, Capability: domain.CapRead, Org: orgA,
		Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll},
	}); err != nil {
		t.Fatal(err)
	}
	execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_leaver_b', '`+string(leaver)+`', 'read', 'org_b', `+ts+`)`)
	seedOrigins(t, db)
	// Each grant above ended the earlier sessions; this one is live.
	e.admin.token = mintStrongSession(t, db, leaver)
	return e, leaver
}

// memberState counts what a removal may change for one principal, and the
// events it writes.
func memberState(t *testing.T, db *store.DB, p domain.PrincipalID) map[string]int64 {
	t.Helper()
	id := "'" + string(p) + "'"
	out := map[string]int64{}
	for name, q := range map[string]string{
		"grants":      `SELECT COUNT(*) FROM grants WHERE org_id = 'org_a' AND principal_id = ` + id,
		"grants_b":    `SELECT COUNT(*) FROM grants WHERE org_id = 'org_b' AND principal_id = ` + id,
		"instance":    `SELECT COUNT(*) FROM grants WHERE org_id IS NULL AND principal_id = ` + id,
		"origins":     `SELECT COUNT(*) FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE principal_id = ` + id + `)`,
		"rules":       `SELECT COUNT(*) FROM rules WHERE principal_id = ` + id,
		"credentials": `SELECT COUNT(*) FROM developer_credentials WHERE revoked_at IS NULL AND authority_principal_id = ` + id,
		"sessions":    `SELECT COUNT(*) FROM sessions s JOIN principals p ON p.id = s.principal_id AND p.session_generation = s.session_generation WHERE p.id = ` + id,
		"generation":  `SELECT COALESCE(SUM(session_generation), 0) FROM principals WHERE id = ` + id,
		"values":      `SELECT COUNT(*) FROM personal_values WHERE owner_principal_id = ` + id,
		"events":      `SELECT (SELECT COUNT(*) FROM audit_tenant_events) + (SELECT COUNT(*) FROM audit_instance_events)`,
	} {
		out[name] = queryInt(t, db, q)
	}
	return out
}

// eventCount counts one event type across org A's trail and the instance trail,
// which records developer credentials.
func eventCount(t *testing.T, db *store.DB, typ string) int64 {
	t.Helper()
	return queryInt(t, db, `SELECT (SELECT COUNT(*) FROM audit_tenant_events WHERE org_id = 'org_a' AND type = '`+typ+`') + (SELECT COUNT(*) FROM audit_instance_events WHERE type = '`+typ+`')`)
}

func TestRemoveMemberEndsEverythingInTheOrg(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e, leaver := leaverFixture(t, db, "leaver-all")
		before := memberState(t, db, leaver)
		if before["sessions"] == 0 || before["credentials"] != 1 {
			t.Fatalf("the member starts without a session and a credential to end: %v", before)
		}
		types := []string{"grant.revoked", "rule.revoked", "identity.developer_credential_revoked", "personal_value.holders_read", "personal_value.deleted"}
		events := map[string]int64{}
		for _, typ := range types {
			events[typ] = eventCount(t, db, typ)
		}

		res, err := grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, leaver)
		if err != nil {
			t.Fatal(err)
		}
		if int64(res.Grants) != before["grants"] || res.Rules != 1 || res.DeveloperCredentials != 1 || res.TemporaryAccess != 0 {
			t.Fatalf("result = %+v, want %d grants, 1 rule and 1 developer credential", res, before["grants"])
		}
		after := memberState(t, db, leaver)
		if after["grants"]+after["rules"]+after["credentials"]+after["sessions"] != 0 {
			t.Fatalf("access left in the org: %v", after)
		}
		if after["grants_b"] != 1 || after["instance"] != before["instance"] || after["origins"] != 1+before["instance"] || after["values"] != before["values"] {
			t.Fatalf("removal changed something outside the org or a personal value: before %v, after %v", before, after)
		}

		// Each part keeps its own event, one per grant, rule, credential and value.
		for typ, want := range map[string]int64{
			"grant.revoked": before["grants"], "rule.revoked": 1, "identity.developer_credential_revoked": 1,
			"personal_value.holders_read": 1, "personal_value.deleted": 0,
		} {
			if got := eventCount(t, db, typ) - events[typ]; got != want {
				t.Errorf("%s events = %d, want %d", typ, got, want)
			}
		}

		// The value is named and located, never shown.
		if len(res.PersonalValues) != 1 {
			t.Fatalf("personal values = %d, want 1", len(res.PersonalValues))
		}
		v := res.PersonalValues[0]
		if v.KeyName != ceremonySecretA || v.KeyID != e.keyA || v.EnvironmentID != string(envA1) || v.ProjectID != string(prjA1) || v.ProjectName == "" || v.EnvironmentName == "" {
			t.Fatalf("personal value location = %+v", v)
		}
		if strings.Contains(fmt.Sprintf("%+v", res), personalPlain) {
			t.Fatal("the result carries a personal value's contents")
		}
		// The next action the result names works on someone already removed.
		if err := e.pv.DeleteMember(t.Context(), service.Bearer(e.adminTok), envScope(envA1), ceremonySecretA, string(leaver)); err != nil {
			t.Fatalf("deleting the value left behind: %v", err)
		}

		if _, err := (&service.Projects{DB: db}).List(t.Context(), service.Bearer(e.admin.token), orgB); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("the removed member's old session = %v, want unauthenticated", err)
		}
		// Org B still admits them after a new sign-in.
		fresh := service.Bearer(mintStrongSession(t, db, leaver))
		if _, err := (&service.Projects{DB: db}).List(t.Context(), fresh, orgB); err != nil {
			t.Fatalf("access in the other org: %v", err)
		}
		if _, err := grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, leaver); !errors.Is(err, service.ErrNoSuchMember) {
			t.Fatalf("second removal = %v, want ErrNoSuchMember", err)
		}
	})
}

// The developer credential's event is the last write. Refusing it must undo
// every grant, rule, session and event before it.
func TestRemoveMemberRollsBackWhole(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e, leaver := leaverFixture(t, db, "leaver-rollback")
		if db.Engine() == store.EngineSQLite {
			execRaw(t, db, `CREATE TRIGGER refuse_removal BEFORE INSERT ON audit_instance_events WHEN NEW.type='identity.developer_credential_revoked' BEGIN SELECT RAISE(ABORT, 'removal refused'); END`)
		} else {
			execRaw(t, db, `CREATE FUNCTION refuse_removal() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN IF NEW.type='identity.developer_credential_revoked' THEN RAISE EXCEPTION 'removal refused'; END IF; RETURN NEW; END; $$; CREATE TRIGGER refuse_removal BEFORE INSERT ON audit_instance_events FOR EACH ROW EXECUTE FUNCTION refuse_removal()`)
		}
		before := memberState(t, db, leaver)
		_, err := grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, leaver)
		if err == nil || !strings.Contains(err.Error(), "removal refused") {
			t.Fatalf("removal = %v, want the injected failure", err)
		}
		if after := memberState(t, db, leaver); !mapsEqual(before, after) {
			t.Fatalf("a failed removal left changes: before %v, after %v", before, after)
		}
		if _, err := e.pv.List(t.Context(), service.Bearer(e.admin.token), envScope(envA1)); err != nil {
			t.Fatalf("the member's session after a failed removal: %v", err)
		}
	})
}

func mapsEqual(a, b map[string]int64) bool {
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return len(a) == len(b)
}

func TestRemoveMemberRefusals(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		g := grantSvc(db)
		grantOrgB(t, db, bob)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_scim_read', 'usr_grantee', 'read', 'org_a', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grant_origins (id, grant_id, kind, subject, created_at) VALUES ('gor_scim_read', 'g_scim_read', 'scim', 'group', `+ts+`)`)
		seedOrigins(t, db)

		weak := service.Bearer(mintSession(t, db, orgAdmin, `["password"]`))
		for name, tc := range map[string]struct {
			actor  service.Actor
			org    domain.OrgID
			target domain.PrincipalID
			want   error
		}{
			"project admin":                     {service.LocalPrincipal(prjAdmin), orgA, alice, domain.ErrNotFound},
			"no capability":                     {service.LocalPrincipal(nobody), orgA, alice, domain.ErrNotFound},
			"yourself without manage-members":   {service.LocalPrincipal(alice), orgA, alice, domain.ErrNotFound},
			"manager of another org":            {service.LocalPrincipal(bob), orgA, alice, domain.ErrNotFound},
			"member of another org":             {service.LocalPrincipal(bob), orgB, alice, service.ErrNoSuchMember},
			"unknown principal":                 {service.LocalPrincipal(orgAdmin), orgA, "usr_absent", service.ErrNoSuchMember},
			"instance operator is not a member": {service.LocalPrincipal(orgAdmin), orgA, root, service.ErrNoSuchMember},
			"grant held by SCIM":                {service.LocalPrincipal(orgAdmin), orgA, grantee, service.ErrSCIMOriginOnly},
			"session without a second factor":   {weak, orgA, alice, domain.ErrUnauthorized},
		} {
			before := memberState(t, db, tc.target)
			delete(before, "events") // a refusal is audited
			_, err := g.RemoveMember(t.Context(), tc.actor, tc.org, tc.target)
			if !errors.Is(err, tc.want) {
				t.Errorf("%s: got %v, want %v", name, err, tc.want)
			}
			after := memberState(t, db, tc.target)
			delete(after, "events")
			if !mapsEqual(before, after) {
				t.Errorf("%s changed the member: before %v, after %v", name, before, after)
			}
		}

		// With no instance holder left, orgAdmin is the last manager of org A.
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id = 'g_ro_mm'`)
		execRaw(t, db, `DELETE FROM grants WHERE id = 'g_ro_mm'`)
		before := memberState(t, db, orgAdmin)
		if _, err := g.RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, orgAdmin); !errors.Is(err, service.ErrLastMemberManager) {
			t.Fatalf("the last manager removing themselves = %v, want ErrLastMemberManager", err)
		}
		if after := memberState(t, db, orgAdmin); after["grants"] != before["grants"] {
			t.Fatalf("a refused removal took grants: %v to %v", before, after)
		}
	})
}

// Two managers leaving at once, each removing the other or themselves: exactly
// one removal wins and the org keeps a manager.
func TestRemoveMemberConcurrentLastManagers(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id = 'g_ro_mm'`)
		execRaw(t, db, `DELETE FROM grants WHERE id = 'g_ro_mm'`)
		const other = grantee
		for round, pairs := range [][2][2]domain.PrincipalID{
			{{orgAdmin, other}, {other, orgAdmin}},
			{{orgAdmin, orgAdmin}, {other, other}},
		} {
			for i, p := range []domain.PrincipalID{orgAdmin, other} {
				if !held(t, db, p, domain.CapManageMembers, orgAScope) {
					grantOrgCap(t, db, fmt.Sprintf("g_conc_%d_%d", round, i), p, domain.CapManageMembers)
				}
			}
			start := make(chan struct{})
			errs := make([]error, len(pairs))
			var wg sync.WaitGroup
			for i, pair := range pairs {
				wg.Go(func() {
					<-start
					_, errs[i] = grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(pair[0]), orgA, pair[1])
				})
			}
			close(start)
			wg.Wait()
			won := 0
			for _, err := range errs {
				switch {
				case err == nil:
					won++
				case !errors.Is(err, service.ErrLastMemberManager) && !errors.Is(err, domain.ErrNotFound):
					t.Fatalf("round %d: %v", round, err)
				}
			}
			if holders := manageMembersHolders(t, db, "org_a"); won != 1 || len(holders) != 1 {
				t.Fatalf("round %d: %d removals won with managers %v left, want 1 and 1", round, won, holders)
			}
		}
	})
}

// Temporary access and open requests end with the member. Approved access can
// only be taken by someone who could revoke it alone; an open request never
// shields its owner.
func TestRemoveMemberEndsTemporaryAccess(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		h := newAccessHarness(t, db)
		if _, err := h.access.CreatePolicy(t.Context(), h.session(prjAdmin, true), h.proj, h.policy(nil, custodian)); err != nil {
			t.Fatal(err)
		}
		// grantee manages members and reads nothing.
		grantOrgCap(t, db, "g_blind_mm", grantee, domain.CapManageMembers)

		open := h.request("reveal")
		if res, err := h.grants.RemoveMember(t.Context(), service.LocalPrincipal(grantee), orgA, reader); err != nil || res.Grants != 1 || res.TemporaryAccess != 0 {
			t.Fatalf("removal over an open request = %+v, %v", res, err)
		}
		if h.state(open) != string(store.AccessStateCancelled) {
			t.Fatalf("open request = %s, want cancelled", h.state(open))
		}

		grantOrgCap(t, db, "g_rd_again", reader, domain.CapRead)
		granted := h.request("reveal", "edit")
		h.approve(granted)
		before := memberState(t, db, reader)
		delete(before, "events")
		if _, err := h.grants.RemoveMember(t.Context(), service.LocalPrincipal(grantee), orgA, reader); !errors.Is(err, service.ErrMemberTemporaryAccess) {
			t.Fatalf("removal by a manager without read = %v, want ErrMemberTemporaryAccess", err)
		}
		after := memberState(t, db, reader)
		delete(after, "events")
		if !mapsEqual(before, after) || h.liveRows(granted) != 2 {
			t.Fatalf("a refused removal changed the member: %v to %v, %d temporary rows", before, after, h.liveRows(granted))
		}

		res, err := h.grants.RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, reader)
		if err != nil || res.TemporaryAccess != 1 {
			t.Fatalf("removal with temporary access = %+v, %v", res, err)
		}
		if h.liveRows(granted) != 0 || h.state(granted) != string(store.AccessStateRevoked) || h.authorizedAt(reader, authz.OpValueReveal, time.Now()) {
			t.Fatalf("temporary access survived: %d rows, state %s", h.liveRows(granted), h.state(granted))
		}
		for _, typ := range []string{"access.cancelled", "access.revoked"} {
			if eventCount(t, db, typ) != 1 {
				t.Errorf("%s events = %d, want 1", typ, eventCount(t, db, typ))
			}
		}
	})
}

// A removal names every key a person holds a value for, in a stable order.
func TestRemoveMemberListsEveryPersonalValue(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e := personalFixture(t, db, "leaver-values")
		leaver := domain.PrincipalID(e.admin.boot.PrincipalID)
		e.setOwn(t, ceremonySecretB, "key_"+ceremonySecretB, personalPlain)
		e.setOwn(t, ceremonySecretA, e.keyA, personalPlain)
		res, err := grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, leaver)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, v := range res.PersonalValues {
			names = append(names, v.KeyName)
		}
		if want := []string{ceremonySecretA, ceremonySecretB}; !slices.Equal(names, want) {
			t.Fatalf("personal values = %v, want %v", names, want)
		}
	})
}
