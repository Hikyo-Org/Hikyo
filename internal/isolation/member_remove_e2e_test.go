package isolation

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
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
	// A second credential in org B, a copy of the first at the current generation.
	execRaw(t, db, `INSERT INTO principals (id, kind, class, created_at) SELECT 'mch_leaver_b', kind, class, created_at FROM principals WHERE id = (SELECT principal_id FROM developer_credentials WHERE authority_principal_id = '`+string(leaver)+`')`)
	execRaw(t, db, `INSERT INTO developer_credentials (id, principal_id, authority_principal_id, org_id, project_id, env_id, verifier, prefix_hint, parent_session_id, provider_id, oauth2_provider_id, saml_provider_id, auth_method, authority_generation, credential_epoch, created_at, expires_at) `+
		`SELECT 'dev_leaver_b', 'mch_leaver_b', authority_principal_id, 'org_b', 'prj_b1', 'env_b1', verifier || verifier, prefix_hint, parent_session_id, provider_id, oauth2_provider_id, saml_provider_id, auth_method, (SELECT session_generation FROM principals WHERE id = authority_principal_id), credential_epoch, created_at, expires_at FROM developer_credentials WHERE authority_principal_id = '`+string(leaver)+`'`)
	// The same personal value and an open request in org B: both reads that span
	// org A's projects must stop at the org.
	execRaw(t, db, `INSERT INTO keys (id, org_id, project_id, name, folder_path, classification, description, deprecated, deprecation_note, declaration, required_mode, forbidden_mode, created_at) SELECT 'key_leaver_b', 'org_b', 'prj_b1', name, folder_path, classification, description, deprecated, deprecation_note, declaration, required_mode, forbidden_mode, created_at FROM keys WHERE id = '`+e.keyA+`'`)
	execRaw(t, db, `INSERT INTO personal_values (id, org_id, project_id, environment_id, key_id, owner_principal_id, ciphertext, created_at, updated_at) SELECT 'pv_leaver_b', 'org_b', 'prj_b1', 'env_b1', 'key_leaver_b', owner_principal_id, ciphertext, created_at, updated_at FROM personal_values WHERE owner_principal_id = '`+string(leaver)+`'`)
	execRaw(t, db, `INSERT INTO access_requests (id, org_id, project_id, environment_id, policy_id, policy_version, requester_principal_id, capabilities, duration_seconds, reason, state, created_at, review_expires_at) VALUES ('ar_leaver_b', 'org_b', 'prj_b1', 'env_b1', 'pol_b', 1, '`+string(leaver)+`', '["reveal"]', 3600, 'org b', 'open', `+ts+`, `+ts+`)`)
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
		"credentials": `SELECT COUNT(*) FROM developer_credentials WHERE org_id = 'org_a' AND revoked_at IS NULL AND authority_principal_id = ` + id,
		// Untouched rows elsewhere, and how many of them still authenticate.
		"credentials_b": `SELECT COUNT(*) FROM developer_credentials WHERE org_id = 'org_b' AND revoked_at IS NULL AND authority_principal_id = ` + id,
		"live_b":        `SELECT COUNT(*) FROM developer_credentials d JOIN principals p ON p.id = d.authority_principal_id AND p.session_generation = d.authority_generation WHERE d.org_id = 'org_b' AND p.id = ` + id,
		"requests_b":    `SELECT COUNT(*) FROM access_requests WHERE org_id = 'org_b' AND state = 'open' AND requester_principal_id = ` + id,
		"sessions":      `SELECT COUNT(*) FROM sessions s JOIN principals p ON p.id = s.principal_id AND p.session_generation = s.session_generation WHERE p.id = ` + id,
		"generation":    `SELECT COALESCE(SUM(session_generation), 0) FROM principals WHERE id = ` + id,
		"values":        `SELECT COUNT(*) FROM personal_values WHERE owner_principal_id = ` + id,
		"invitations":   `SELECT COUNT(*) FROM org_email_invitations WHERE org_id = 'org_a' AND account_id = (SELECT id FROM accounts WHERE principal_id = ` + id + `)`,
		"events":        `SELECT (SELECT COUNT(*) FROM audit_tenant_events) + (SELECT COUNT(*) FROM audit_instance_events)`,
	} {
		out[name] = queryInt(t, db, q)
	}
	return out
}

func orgEventCount(t *testing.T, db *store.DB, typ string) int64 {
	t.Helper()
	return queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE org_id = 'org_a' AND type = '`+typ+`'`)
}

// The other tests connect as the table owner, which row-level security exempts.
func TestRemoveMemberUnderRowLevelSecurity(t *testing.T) {
	t.Parallel()
	owner := seededDB(t, openPostgres)
	_, leaver := leaverFixture(t, owner, "leaver-rls")
	db := runtimeLogin(t, owner)
	if n := queryInt(t, db, `SELECT COUNT(*) FROM personal_values`); n != 0 {
		t.Fatalf("the policies do not bind this login: it sees %d personal values", n)
	}
	before := memberState(t, owner, leaver)
	res, err := grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, leaver)
	if err != nil {
		t.Fatal(err)
	}
	if int64(res.Grants) != before["grants"] || res.Rules != 1 || res.DeveloperCredentials != 1 || len(res.PersonalValues) != 1 {
		t.Fatalf("result = %+v, want %d grants, 1 rule, 1 developer credential and 1 personal value", res, before["grants"])
	}
	after := memberState(t, owner, leaver)
	if after["grants"]+after["rules"]+after["credentials"] != 0 {
		t.Fatalf("access left in the org: %v", after)
	}
	for _, kept := range []string{"grants_b", "credentials_b", "live_b", "sessions", "requests_b", "values"} {
		if before[kept] == 0 || after[kept] != before[kept] {
			t.Errorf("%s = %d, want %d", kept, after[kept], before[kept])
		}
	}
	// One event per grant, rule, developer credential and personal value.
	if got, want := after["events"]-before["events"], before["grants"]+3; got != want {
		t.Errorf("events = %d, want %d", got, want)
	}
}

func TestRemoveMemberEndsEverythingInTheOrg(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e, leaver := leaverFixture(t, db, "leaver-all")
		before := memberState(t, db, leaver)
		if before["sessions"] == 0 || before["credentials"] != 1 || before["live_b"] != 1 {
			t.Fatalf("the member starts without a session and a credential to end: %v", before)
		}
		types := []string{"grant.revoked", "rule.revoked", "identity.developer_credential_revoked", "personal_value.holders_read", "personal_value.deleted"}
		events := map[string]int64{}
		for _, typ := range types {
			events[typ] = orgEventCount(t, db, typ)
		}

		res, err := grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, leaver)
		if err != nil {
			t.Fatal(err)
		}
		if int64(res.Grants) != before["grants"] || res.Rules != 1 || res.DeveloperCredentials != 1 || res.TemporaryAccess != 0 {
			t.Fatalf("result = %+v, want %d grants, 1 rule and 1 developer credential", res, before["grants"])
		}
		after := memberState(t, db, leaver)
		if after["grants"]+after["rules"]+after["credentials"] != 0 {
			t.Fatalf("access left in the org: %v", after)
		}
		if after["grants_b"] != 1 || after["credentials_b"] != 1 || after["requests_b"] != 1 || before["values"] != 2 || after["instance"] != before["instance"] || after["origins"] != 1+before["instance"] || after["values"] != before["values"] {
			t.Fatalf("removal changed something outside the org or a personal value: before %v, after %v", before, after)
		}

		// The caller does not administer org B, so the person's sessions and their
		// credential there are not the caller's to end (human-auth ADR).
		if after["sessions"] != before["sessions"] || after["generation"] != before["generation"] || after["live_b"] != 1 {
			t.Fatalf("a removal ended a session or a credential of another org: before %v, after %v", before, after)
		}

		// Each part keeps its own event, one per grant, rule, credential and value.
		for typ, want := range map[string]int64{
			"grant.revoked": before["grants"], "rule.revoked": 1, "identity.developer_credential_revoked": 1,
			"personal_value.holders_read": 1, "personal_value.deleted": 0,
		} {
			if got := orgEventCount(t, db, typ) - events[typ]; got != want {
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

		if _, err := (&service.Projects{DB: db}).List(t.Context(), service.Bearer(e.admin.token), orgB); err != nil {
			t.Fatalf("the open session in the other org: %v", err)
		}
		if _, err := grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, leaver); !errors.Is(err, service.ErrNoSuchMember) {
			t.Fatalf("second removal = %v, want ErrNoSuchMember", err)
		}
	})
}

// A session that outlives the removal reaches nothing in the org from its next
// request on, and the org's developer credential stops working.
func TestRemovedMemberOpenSessionLosesTheOrg(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := ceremonyFixture(t, db, "leaver-open-session")
		leaver := domain.PrincipalID(f.admin.boot.PrincipalID)
		minted, token := mintDeveloper(t, db, &f, time.Hour, false)
		// Membership in both orgs only: no authority from instance scope.
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE org_id IS NULL AND principal_id = '`+string(leaver)+`')`)
		execRaw(t, db, `DELETE FROM grants WHERE org_id IS NULL AND principal_id = '`+string(leaver)+`'`)
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE org_id = 'org_a' AND principal_id = '`+string(leaver)+`')`)
		execRaw(t, db, `DELETE FROM grants WHERE org_id = 'org_a' AND principal_id = '`+string(leaver)+`'`)
		grantOrgCap(t, db, "g_open_read", leaver, domain.CapRead)
		grantOrgCap(t, db, "g_open_reveal", leaver, domain.CapReveal)
		grantInOrgB(t, db, leaver)

		_, projects, _ := services(t, db)
		delivery := deliverySvc(t, db)
		if _, err := projects.Get(t.Context(), service.Bearer(token), prjScope()); err != nil {
			t.Fatalf("the session before the removal: %v", err)
		}
		if _, err := delivery.Fetch(t.Context(), minted.Value, envScope(envA1), "", service.FetchOptions{}); err != nil {
			t.Fatalf("the developer credential before the removal: %v", err)
		}

		if _, err := grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, leaver); err != nil {
			t.Fatal(err)
		}
		if !sessionLives(t, db, token) {
			t.Fatal("the removal ended the session")
		}
		if _, err := projects.Get(t.Context(), service.Bearer(token), prjScope()); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("the open session in the org after the removal = %v, want not found", err)
		}
		if _, err := delivery.Fetch(t.Context(), minted.Value, envScope(envA1), "", service.FetchOptions{}); !errors.Is(err, domain.ErrUnauthenticated) {
			t.Fatalf("the developer credential after the removal = %v, want unauthenticated", err)
		}
	})
}

// Removing yourself ends your own sessions, also when you belong to an org you
// do not administer.
func TestRemoveMemberYourselfEndsSessions(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		_, leaver := leaverFixture(t, db, "leaver-self")
		// Without instance authority, which would cover org B by itself.
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE org_id IS NULL AND principal_id = '`+string(leaver)+`')`)
		execRaw(t, db, `DELETE FROM grants WHERE org_id IS NULL AND principal_id = '`+string(leaver)+`'`)
		grantOrgCap(t, db, "g_self_mm", leaver, domain.CapManageMembers)
		if _, err := grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(leaver), orgA, leaver); err != nil {
			t.Fatal(err)
		}
		after := memberState(t, db, leaver)
		if after["grants"]+after["sessions"]+after["live_b"] != 0 || after["grants_b"] != 1 {
			t.Fatalf("state after removing yourself: %v", after)
		}
	})
}

// A caller who administers every org the person belongs to does end their
// sessions, and with them the credentials of the other orgs.
func TestRemoveMemberByInstanceManagerEndsSessions(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		_, leaver := leaverFixture(t, db, "leaver-instance")
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, created_at) VALUES ('g_instance_mm', '`+string(orgAdmin)+`', 'manage-members', `+ts+`)`)
		seedOrigins(t, db)
		res, err := grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, leaver)
		if err != nil || res.DeveloperCredentials != 1 {
			t.Fatalf("removal = %+v, %v", res, err)
		}
		after := memberState(t, db, leaver)
		if after["sessions"] != 0 || after["live_b"] != 0 || after["credentials_b"] != 1 {
			t.Fatalf("sessions left after the removal: %v", after)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE org_id = 'org_a' AND type = 'identity.developer_credential_revoked' AND payload LIKE '%"member-removed"%'`); n != 1 {
			t.Fatalf("credential events naming the removal = %d, want 1", n)
		}
	})
}

// inviteMember binds a pending invitation to org A to the person's account.
func inviteMember(t *testing.T, db *store.DB, p domain.PrincipalID) {
	t.Helper()
	if queryInt(t, db, `SELECT COUNT(*) FROM accounts WHERE principal_id = '`+string(p)+`'`) == 0 {
		execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, created_at) VALUES ('acc_inv_`+string(p)+`', '`+string(p)+`', 'inv-`+string(p)+`', 'Member', `+ts+`)`)
	}
	tag := queryInt(t, db, `SELECT COUNT(*) FROM org_email_invitations`) + 1
	execRaw(t, db, `INSERT INTO org_email_invitations (id, org_id, email, template, inviter_principal_id, account_id, token_verifier, credential_epoch, created_at, expires_at) `+
		`SELECT 'inv_`+string(p)+`', 'org_a', '`+string(p)+`@example.test', 'viewer', 'usr_orgadmin', id, `+blobLiteral(db, int(tag))+`, 0, `+ts+`, '2099-01-01T00:00:00.000000Z' FROM accounts WHERE principal_id = '`+string(p)+`'`)
}

// A failure must undo everything before it: the first is met when the invitation is
// withdrawn, the second when the developer credential ends, the last when removing
// yourself deletes the sessions.
func TestRemoveMemberRollsBackWhole(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		e, leaver := leaverFixture(t, db, "leaver-rollback")
		inviteMember(t, db, leaver)
		if db.Engine() == store.EnginePostgres {
			execRaw(t, db, `CREATE FUNCTION refuse_removal() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'removal refused at %', TG_TABLE_NAME; END; $$`)
		}
		for _, at := range []struct{ table, write string }{{"org_email_invitations", "UPDATE"}, {"developer_credentials", "UPDATE"}, {"sessions", "DELETE"}} {
			drop := `DROP TRIGGER refuse_removal`
			if db.Engine() == store.EngineSQLite {
				execRaw(t, db, `CREATE TRIGGER refuse_removal BEFORE `+at.write+` ON `+at.table+` BEGIN SELECT RAISE(ABORT, 'removal refused at `+at.table+`'); END`)
			} else {
				execRaw(t, db, `CREATE TRIGGER refuse_removal BEFORE `+at.write+` ON `+at.table+` FOR EACH ROW EXECUTE FUNCTION refuse_removal()`)
				drop += ` ON ` + at.table
			}
			before := memberState(t, db, leaver)
			_, err := grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(leaver), orgA, leaver)
			if err == nil || !strings.Contains(err.Error(), "removal refused at "+at.table) {
				t.Fatalf("removal = %v, want the failure injected at %s", err, at.table)
			}
			if after := memberState(t, db, leaver); !mapsEqual(before, after) || after["invitations"] != 1 {
				t.Fatalf("a removal that failed at %s left changes: before %v, after %v", at.table, before, after)
			}
			execRaw(t, db, drop)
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

		// A refusal reads the same with and without an invitation.
		refusal := func(p domain.PrincipalID) string {
			t.Helper()
			_, err := g.RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, p)
			var detail interface{ SafeDetail() string }
			if err == nil || !errors.As(err, &detail) {
				t.Fatalf("removing %s = %v, want a refusal with a detail", p, err)
			}
			return err.Error() + "|" + detail.SafeDetail()
		}
		uninvited := refusal(grantee)
		inviteMember(t, db, grantee)
		if got := refusal(grantee); got != uninvited {
			t.Errorf("the refusal shows the invitation: %q, without one %q", got, uninvited)
		}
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
			if tc.target == grantee && after["invitations"] != 1 {
				t.Errorf("%s: %d bound invitations, want 1", name, after["invitations"])
			}
			if !mapsEqual(before, after) {
				t.Errorf("%s changed the member: before %v, after %v", name, before, after)
			}
		}

		// A workspace session never learns where personal values are.
		workspace := mintStrongSession(t, db, orgAdmin)
		execRaw(t, db, `UPDATE sessions SET artifact = 'workspace', requesting_origin = 'https://shell.example', handoff_id = 'hnd_test' WHERE principal_id = 'usr_orgadmin' AND factors LIKE '%webauthn%'`)
		wctx := audit.WithContext(t.Context(), audit.Context{Origin: audit.OriginAPI, RequestOrigin: "https://shell.example"})
		if _, err := g.List(wctx, service.Bearer(workspace), orgAScope); err != nil {
			t.Fatalf("positive control: the workspace session lists members: %v", err)
		}
		if _, err := g.RemoveMember(wctx, service.Bearer(workspace), orgA, alice); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("removal through a workspace session = %v, want not found", err)
		}

		// With no instance holder left, orgAdmin is the last manager of org A.
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id = 'g_ro_mm'`)
		execRaw(t, db, `DELETE FROM grants WHERE id = 'g_ro_mm'`)
		uninvited = refusal(orgAdmin)
		inviteMember(t, db, orgAdmin)
		if got := refusal(orgAdmin); got != uninvited {
			t.Errorf("the last manager's refusal shows the invitation: %q, without one %q", got, uninvited)
		}
		before := memberState(t, db, orgAdmin)
		if _, err := g.RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, orgAdmin); !errors.Is(err, service.ErrLastMemberManager) {
			t.Fatalf("the last manager removing themselves = %v, want ErrLastMemberManager", err)
		}
		if after := memberState(t, db, orgAdmin); after["grants"] != before["grants"] || after["invitations"] != 1 {
			t.Fatalf("a refused removal took grants or an invitation: %v to %v", before, after)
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
			if orgEventCount(t, db, typ) != 1 {
				t.Errorf("%s events = %d, want 1", typ, orgEventCount(t, db, typ))
			}
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'access.cancelled' AND payload LIKE '%"target_principal":"`+string(reader)+`"%'`); n != 1 {
			t.Errorf("access.cancelled events naming the requester = %d, want 1", n)
		}
	})
}

// Cancelling an open request changes no authority, so a removal that finds
// nothing else must not sign the person out or end their developer credentials:
// the caller could not do that alone. A credential on its own, held under
// inherited authority, is not a membership.
func TestRemoveMemberWithOnlyAnOpenRequest(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		_, leaver := leaverFixture(t, db, "leaver-request")
		id := "'" + string(leaver) + "'"
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE org_id = 'org_a' AND principal_id = `+id+`)`)
		execRaw(t, db, `DELETE FROM grants WHERE org_id = 'org_a' AND principal_id = `+id)
		execRaw(t, db, `DELETE FROM rule_items WHERE rule_id IN (SELECT id FROM rules WHERE principal_id = `+id+`)`)
		execRaw(t, db, `DELETE FROM rules WHERE principal_id = `+id)
		execRaw(t, db, `INSERT INTO access_requests (id, org_id, project_id, environment_id, policy_id, policy_version, requester_principal_id, capabilities, duration_seconds, reason, state, created_at, review_expires_at) VALUES ('ar_leaver_a', 'org_a', 'prj_a1', 'env_a1', 'pol_a', 1, `+id+`, '["reveal"]', 3600, 'org a', 'open', `+ts+`, `+ts+`)`)
		before := memberState(t, db, leaver)
		if before["sessions"] == 0 || before["credentials"] != 1 || before["live_b"] != 1 {
			t.Fatalf("the person starts without a session and a credential to keep: %v", before)
		}
		res, err := grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, leaver)
		if err != nil || res.Grants+res.Rules+res.TemporaryAccess+res.DeveloperCredentials != 0 || len(res.PersonalValues) != 1 {
			t.Fatalf("removal over only an open request = %+v, %v", res, err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM access_requests WHERE id = 'ar_leaver_a' AND state = 'cancelled'`); n != 1 {
			t.Fatal("the open request was not cancelled")
		}
		after := memberState(t, db, leaver)
		delete(before, "events")
		delete(after, "events")
		if !mapsEqual(before, after) {
			t.Fatalf("cancelling a request changed the person's access: %v to %v", before, after)
		}
		if _, err := grantSvc(db).RemoveMember(t.Context(), service.LocalPrincipal(orgAdmin), orgA, leaver); !errors.Is(err, service.ErrNoSuchMember) {
			t.Fatalf("removal over only a developer credential = %v, want ErrNoSuchMember", err)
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
