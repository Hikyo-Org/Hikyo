package isolation

import (
	"errors"
	"strconv"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/scimproto"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// provisionExisting gives a person an account and a provider identity, then
// provisions them into org A with a mapped org-scope grant.
func provisionExisting(t *testing.T, db *store.DB, slug, binding, credential, name string, spec service.SCIMMappingSpec) domain.PrincipalID {
	t.Helper()
	principal := domain.PrincipalID("usr_" + name)
	execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_`+name+`', 'human', `+ts+`)`)
	execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, created_at) VALUES ('acc_`+name+`', 'usr_`+name+`', '`+name+`', '`+name+`', `+ts+`)`)
	execRaw(t, db, `INSERT INTO external_identities (id, account_id, kind, issuer, subject, provider_id, credential_epoch, created_at) `+
		`VALUES ('eid_`+name+`', 'acc_`+name+`', 'oidc', 'https://`+slug+`.example.test', '`+name+`', 'idp_`+slug+`', 0, `+ts+`)`)
	s := scimSvc(db)
	wire := service.SCIMCredentialActor(credential, binding)
	user, err := s.CreateUser(t.Context(), wire, orgA, binding, service.DesiredUser{
		Active: true, UserName: name + "@example.test", ExternalID: name, SubjectRaw: name,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := principalOf(t, db, accountOf(t, db, user.ID)); got != principal {
		t.Fatalf("provisioned principal = %s, want the existing %s", got, principal)
	}
	group, err := s.CreateGroup(t.Context(), wire, orgA, binding, service.DesiredGroup{DisplayName: name, Members: []string{user.ID}})
	if err != nil {
		t.Fatal(err)
	}
	spec.GroupID = group.ID
	if _, err := s.CreateMapping(t.Context(), service.LocalPrincipal(orgAdmin), orgA, binding, spec); err != nil {
		t.Fatal(err)
	}
	return principal
}

func grantInOrgB(t *testing.T, db *store.DB, principal domain.PrincipalID) {
	t.Helper()
	execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_b_`+string(principal)+`', '`+string(principal)+`', 'read', 'org_b', `+ts+`)`)
	seedOrigins(t, db)
}

// sessionLives reports whether the bearer still authorizes in org B.
func sessionLives(t *testing.T, db *store.DB, token string) bool {
	t.Helper()
	_, projects, _ := services(t, db)
	_, err := projects.Get(t.Context(), service.Bearer(token), scopeProject(orgB, prjB1))
	if err != nil && !errors.Is(err, domain.ErrUnauthenticated) {
		t.Fatal(err)
	}
	return err == nil
}

// developerCredential gives the person a live developer credential in one
// environment, held by a developer principal of its own.
func developerCredential(t *testing.T, db *store.DB, id string, authority domain.PrincipalID, org, project, env string) {
	t.Helper()
	execRaw(t, db, `INSERT INTO principals (id, kind, class, created_at) VALUES ('devp_`+id+`', 'machine', 'developer', `+ts+`)`)
	execRaw(t, db, `INSERT INTO developer_credentials (id, principal_id, authority_principal_id, org_id, project_id, env_id, verifier, prefix_hint, parent_session_id, provider_id, oauth2_provider_id, saml_provider_id, auth_method, authority_generation, credential_epoch, created_at, expires_at) `+
		`VALUES ('devc_`+id+`', 'devp_`+id+`', '`+string(authority)+`', '`+org+`', '`+project+`', '`+env+`', `+blobLit(db, []byte("verifier-"+id))+`, 'dev', 'ses_none', '', '', '', 'password', 1, 0, `+ts+`, '2099-01-01T00:00:00.000000Z')`)
}

func TestAccessChangeEndsOnlySessionsTheCallerAdministers(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		grants, rules, access := &service.Grants{DB: db}, &service.Rules{DB: db}, &service.Access{DB: db}
		binding, credential := newSCIMBinding(t, db, "boundary")

		ruleOf := func(p domain.PrincipalID) service.RuleSpec {
			return service.RuleSpec{Target: p, Capability: domain.CapRead, Org: orgA, Where: whereIn(domain.AxisAll, nil, domain.AxisAll)}
		}
		ruleID := func(p domain.PrincipalID) string { return "rul_" + string(p) }
		held := func(p domain.PrincipalID) string {
			return `SELECT COUNT(*) FROM grants WHERE org_id = 'org_a' AND principal_id = '` + string(p) + `' AND capability = 'edit'`
		}
		// Every person starts with a mapped SCIM grant, a manual grant, a rule
		// and an access grant in org A, all written before they join org B.
		changes := map[string]func(service.Actor, domain.PrincipalID) error{
			"grant": func(a service.Actor, p domain.PrincipalID) error {
				_, err := grants.Create(ctx, a, service.GrantSpec{Target: p, Capability: domain.CapPublish, Scope: orgAScope})
				return err
			},
			"template": func(a service.Actor, p domain.PrincipalID) error {
				_, err := grants.ApplyTemplate(ctx, a, domain.TemplateMaintainer, p, orgAScope)
				return err
			},
			"revocation": func(a service.Actor, p domain.PrincipalID) error {
				err := grants.Revoke(ctx, a, service.GrantSpec{Target: p, Capability: domain.CapEdit, Scope: orgAScope})
				if err == nil && queryInt(t, db, held(p)) != 0 {
					return errors.New("the grant survived its revocation")
				}
				return err
			},
			"rule": func(a service.Actor, p domain.PrincipalID) error {
				spec := ruleOf(p)
				spec.Capability = domain.CapEdit
				_, err := rules.Create(ctx, a, spec)
				return err
			},
			"rule revocation": func(a service.Actor, p domain.PrincipalID) error {
				return rules.Revoke(ctx, a, orgA, ruleID(p))
			},
			"rule replacement": func(a service.Actor, p domain.PrincipalID) error {
				spec := ruleOf(p)
				spec.Capability = domain.CapEdit
				_, err := rules.Replace(ctx, a, service.ReplaceRulesSpec{Target: p, Org: orgA, Revoke: []string{ruleID(p)}, Create: []service.RuleSpec{spec}})
				return err
			},
			"access revocation": func(a service.Actor, p domain.PrincipalID) error {
				_, err := access.Revoke(ctx, a, envScope(envA1), "ar_"+string(p))
				return err
			},
		}
		person := func(name string, inOrgB bool) (domain.PrincipalID, string) {
			p := provisionExisting(t, db, "boundary", binding, credential, name, service.SCIMMappingSpec{Template: domain.TemplateViewer})
			if _, err := grants.Create(ctx, service.LocalPrincipal(orgAdmin), service.GrantSpec{Target: p, Capability: domain.CapEdit, Scope: orgAScope}); err != nil {
				t.Fatal(err)
			}
			execRaw(t, db, `INSERT INTO rules (id, principal_id, capability, org_id, env_mode, key_mode, created_by, created_at) VALUES ('`+ruleID(p)+`', '`+string(p)+`', 'read', 'org_a', 'all', 'all', 'usr_orgadmin', `+ts+`)`)
			execRaw(t, db, `INSERT INTO rule_items (id, rule_id, org_id, axis, project_id) VALUES ('rli_`+string(p)+`', '`+ruleID(p)+`', 'org_a', 'project', 'prj_a1')`)
			execRaw(t, db, `INSERT INTO access_requests(id,org_id,project_id,environment_id,policy_id,policy_version,requester_principal_id,capabilities,duration_seconds,reason,state,created_at,review_expires_at,granted_at,expires_at) `+
				`VALUES ('ar_`+string(p)+`','org_a','prj_a1','env_a1','policy_fixture',1,'`+string(p)+`','["read"]',1,'fixture','granted',`+ts+`,`+ts+`,`+ts+`,'2099-01-01T00:00:00.000000Z')`)
			execRaw(t, db, `INSERT INTO access_grants(id,principal_id,capability,org_id,project_id,env_id,request_id,created_at,expires_at) `+
				`VALUES ('ag_`+string(p)+`','`+string(p)+`','read','org_a','prj_a1','env_a1','ar_`+string(p)+`',`+ts+`,'2099-01-01T00:00:00.000000Z')`)
			if inOrgB {
				grantInOrgB(t, db, p)
			}
			return p, seedSessionFactors(t, db, p, `[]`)
		}
		sessions := func(p domain.PrincipalID) int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM sessions WHERE principal_id = '`+string(p)+`'`)
		}

		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_both_admin', 'human', `+ts+`)`)
		for _, org := range []string{"org_a", "org_b"} {
			for _, c := range []string{"manage-members", "read"} {
				execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_both_`+org+c+`', 'usr_both_admin', '`+c+`', '`+org+`', `+ts+`)`)
			}
		}
		seedOrigins(t, db)

		// A project-scope manager, an instance-grant holder, a person changing
		// their own access.
		inProject := service.GrantSpec{Capability: domain.CapRead, Scope: scopeProject(orgA, prjA1)}
		shared, token := person("project-shared", true)
		inProject.Target = shared
		if _, err := grants.Create(ctx, service.LocalPrincipal(prjAdmin), inProject); err != nil {
			t.Error(err)
		}
		if !sessionLives(t, db, token) {
			t.Error("a project manager ended the session of a member of org B")
		}
		instance, _ := person("instance", false)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, created_at) VALUES ('g_instance_person', '`+string(instance)+`', 'read', `+ts+`)`)
		seedOrigins(t, db)
		if err := changes["revocation"](service.LocalPrincipal(orgAdmin), instance); err != nil {
			t.Error(err)
		}
		if sessions(instance) != 1 {
			t.Error("org A's admin ended the session of someone with instance access")
		}
		own, _ := person("own", true)
		if err := changes["access revocation"](service.LocalPrincipal(own), own); err != nil {
			t.Error(err)
		}
		if sessions(own) != 0 {
			t.Error("giving up one's own access left a session")
		}

		n := 0
		for name, change := range changes {
			n++
			id := "p" + strconv.Itoa(n)
			shared, token := person(id+"-shared", true)
			if !sessionLives(t, db, token) {
				t.Fatalf("%s: no session to begin with", name)
			}
			if err := change(service.LocalPrincipal(orgAdmin), shared); err != nil {
				t.Errorf("%s by org A's admin: %v", name, err)
			}
			if !sessionLives(t, db, token) {
				t.Errorf("%s by org A's admin ended the session of a member of org B", name)
			}
			local, _ := person(id+"-local", false)
			if err := change(service.LocalPrincipal(orgAdmin), local); err != nil {
				t.Errorf("%s for a member of org A only: %v", name, err)
			}
			if sessions(local) != 0 {
				t.Errorf("%s left the session of a member of org A only", name)
			}
			// The caller administers every org the person belongs to.
			covered, _ := person(id+"-covered", true)
			if err := change(service.LocalPrincipal(root), covered); err != nil {
				t.Errorf("%s by the instance admin: %v", name, err)
			}
			if sessions(covered) != 0 {
				t.Errorf("%s by the instance admin left a session", name)
			}
			both, _ := person(id+"-both", true)
			if err := change(service.LocalPrincipal("usr_both_admin"), both); err != nil {
				t.Errorf("%s by the admin of both orgs: %v", name, err)
			}
			if sessions(both) != 0 {
				t.Errorf("%s by the admin of both orgs left a session", name)
			}
		}
		// The org's trail must not say whose sessions stayed: that would name
		// the people who belong to another org.
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'grant.revoked' AND payload LIKE '%sessions_revoked%'`); n != 0 {
			t.Errorf("%d org-trail revocations state what happened to the sessions", n)
		}
	})
}

// A group sync changes only the binding's org: the grants follow every push, the
// org's developer credential ends with the authority behind it, and the sessions
// and credentials of a person who also belongs to another org stay.
func TestSCIMGroupSyncKeepsOtherOrgSession(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		binding, credential := newSCIMBinding(t, db, "boundary")
		person := provisionExisting(t, db, "boundary", binding, credential, "synced", service.SCIMMappingSpec{Template: domain.TemplateViewer})
		grantInOrgB(t, db, person)
		token := seedSessionFactors(t, db, person, `[]`)

		s, wire := scimSvc(db), service.SCIMCredentialActor(credential, binding)
		users, _, err := s.ListUsers(ctx, wire, orgA, binding, scimproto.Filter{Shape: scimproto.FilterNone}, scimproto.Page{StartIndex: 1, Count: 10})
		if err != nil || len(users) != 1 {
			t.Fatalf("users = %d, %v", len(users), err)
		}
		group, err := s.CreateGroup(ctx, wire, orgA, binding, service.DesiredGroup{DisplayName: "editors"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateMapping(ctx, service.LocalPrincipal(orgAdmin), orgA, binding, service.SCIMMappingSpec{GroupID: group.ID, Template: domain.TemplateEditor}); err != nil {
			t.Fatal(err)
		}
		// A developer credential needs read and reveal; the second group maps reveal.
		revealers, err := s.CreateGroup(ctx, wire, orgA, binding, service.DesiredGroup{DisplayName: "revealers", Members: []string{users[0].ID}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateMapping(ctx, service.LocalPrincipal(orgAdmin), orgA, binding, service.SCIMMappingSpec{GroupID: revealers.ID, Template: domain.TemplateRevealer}); err != nil {
			t.Fatal(err)
		}
		developerCredential(t, db, "sync_a", person, "org_a", "prj_a1", "env_a1")
		developerCredential(t, db, "sync_b", person, "org_b", "prj_b1", "env_b1")
		live := func(id string) int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM developer_credentials WHERE id = 'devc_`+id+`' AND revoked_at IS NULL`)
		}
		for _, step := range []struct {
			name    string
			members []string
			held    int64
		}{
			{"adding push", []string{users[0].ID}, 1},
			{"repeated push", []string{users[0].ID}, 1},
			{"removing push", nil, 0},
		} {
			if _, err := s.ReplaceGroup(ctx, wire, orgA, binding, group.ID, service.DesiredGroup{DisplayName: "editors", Members: step.members}); err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
			if n := queryInt(t, db, `SELECT COUNT(*) FROM grants WHERE org_id = 'org_a' AND principal_id = '`+string(person)+`' AND capability = 'edit'`); n != step.held {
				t.Errorf("%s: %d edit grants, want %d", step.name, n, step.held)
			}
			if !sessionLives(t, db, token) {
				t.Errorf("%s ended the session of a member of org B", step.name)
			}
		}
		if live("sync_a") != 1 {
			t.Error("losing edit alone ended a developer credential that needs read and reveal")
		}
		if err := s.DeleteGroup(ctx, wire, orgA, binding, revealers.ID); err != nil {
			t.Fatal(err)
		}
		if a, b := live("sync_a"), live("sync_b"); a != 0 || b != 1 {
			t.Errorf("after losing reveal in org A: %d live credentials there and %d in org B, want 0 and 1", a, b)
		}
		if !sessionLives(t, db, token) {
			t.Error("deleting a group ended the session of a member of org B")
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type = 'identity.developer_credential_revoked' AND payload LIKE '%scim-access-lost%'`); n != 1 {
			t.Errorf("%d revocations recorded as lost SCIM access, want 1", n)
		}
	})
}

// A kept session does not keep delegated authority: the changed org's developer
// credentials that lost it end, and another org's do not.
func TestAccessChangeRevokesOnlyItsOrgsDeveloperCredentials(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		grants := &service.Grants{DB: db}
		p := domain.PrincipalID("usr_delegator")
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_delegator', 'human', `+ts+`)`)
		for _, c := range []domain.Capability{domain.CapRead, domain.CapReveal} {
			for _, org := range []string{"org_a", "org_b"} {
				execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_dl_`+org+string(c)+`', 'usr_delegator', '`+string(c)+`', '`+org+`', `+ts+`)`)
			}
		}
		seedOrigins(t, db)
		developerCredential(t, db, "dl_a", p, "org_a", "prj_a1", "env_a1")
		developerCredential(t, db, "dl_b", p, "org_b", "prj_b1", "env_b1")
		for _, c := range []domain.Capability{domain.CapRead, domain.CapReveal} {
			if err := grants.Revoke(ctx, service.LocalPrincipal(orgAdmin), service.GrantSpec{Target: p, Capability: c, Scope: orgAScope}); err != nil {
				t.Fatal(err)
			}
		}
		for id, live := range map[string]int64{"devc_dl_a": 0, "devc_dl_b": 1} {
			if n := queryInt(t, db, `SELECT COUNT(*) FROM developer_credentials WHERE id = '`+id+`' AND revoked_at IS NULL`); n != live {
				t.Errorf("live %s = %d, want %d", id, n, live)
			}
		}
		if n := queryInt(t, db, `SELECT session_generation FROM principals WHERE id = 'usr_delegator'`); n != 1 {
			t.Errorf("generation = %d: org B's credential no longer matches it", n)
		}
	})
}

// What an org can list about its developer credentials must not depend on
// whether the person also belongs elsewhere.
func TestDeveloperCredentialRowsDoNotShowOtherMembership(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		for _, name := range []string{"rows_local", "rows_shared"} {
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_`+name+`', 'human', `+ts+`)`)
			for _, c := range []string{"read", "reveal"} {
				execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_`+name+c+`', 'usr_`+name+`', '`+c+`', 'org_a', `+ts+`)`)
			}
			developerCredential(t, db, name, domain.PrincipalID("usr_"+name), "org_a", "prj_a1", "env_a1")
		}
		grantInOrgB(t, db, "usr_rows_shared")
		seedOrigins(t, db)
		revoked := func(name string) int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM developer_credentials WHERE id = 'devc_`+name+`' AND revoked_at IS NOT NULL`)
		}
		grants := &service.Grants{DB: db}
		for step, want := range []int64{0, 1} {
			for _, name := range []string{"rows_local", "rows_shared"} {
				target := domain.PrincipalID("usr_" + name)
				var err error
				if step == 0 {
					_, err = grants.Create(ctx, service.LocalPrincipal(orgAdmin), service.GrantSpec{Target: target, Capability: domain.CapEdit, Scope: orgAScope})
				} else {
					err = grants.Revoke(ctx, service.LocalPrincipal(orgAdmin), service.GrantSpec{Target: target, Capability: domain.CapReveal, Scope: orgAScope})
				}
				if err != nil {
					t.Fatal(err)
				}
				if got := revoked(name); got != want {
					t.Errorf("step %d, %s: revoked rows = %d, want %d", step, name, got, want)
				}
			}
		}
	})
}

// A rule replaced by an equal one costs the person no delegation.
func TestRuleReplacementKeepsUnaffectedDeveloperCredential(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx, rules := t.Context(), &service.Rules{DB: db}
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_replaced', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_replaced', 'usr_replaced', 'read', 'org_a', `+ts+`)`)
		grantInOrgB(t, db, "usr_replaced")
		spec := service.RuleSpec{Target: "usr_replaced", Capability: domain.CapReveal, Org: orgA, Where: whereIn(domain.AxisAll, nil, domain.AxisAll)}
		rule, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), spec)
		if err != nil {
			t.Fatal(err)
		}
		developerCredential(t, db, "replaced", "usr_replaced", "org_a", "prj_a1", "env_a1")
		live := func() int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM developer_credentials WHERE id = 'devc_replaced' AND revoked_at IS NULL`)
		}
		replaced, err := rules.Replace(ctx, service.LocalPrincipal(orgAdmin), service.ReplaceRulesSpec{Target: "usr_replaced", Org: orgA, Revoke: []string{rule.ID}, Create: []service.RuleSpec{spec}})
		if err != nil {
			t.Fatal(err)
		}
		if live() != 1 {
			t.Error("an equal replacement revoked the credential")
		}
		if err := rules.Revoke(ctx, service.LocalPrincipal(orgAdmin), orgA, replaced[0].ID); err != nil {
			t.Fatal(err)
		}
		if live() != 0 {
			t.Error("the credential outlived its authority")
		}
	})
}

// Temporary access lapsing in one org follows the same rule as an admin's change.
func TestAccessExpiryKeepsOtherOrgSession(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		tokens := map[string]string{}
		// One run settles access in two orgs.
		for name, at := range map[string][3]string{
			"lapsed_local":  {"org_a", "prj_a1", "env_a1"},
			"lapsed_shared": {"org_a", "prj_a1", "env_a1"},
			"lapsed_org_b":  {"org_b", "prj_b1", "env_b1"},
		} {
			scope := `'` + at[0] + `','` + at[1] + `','` + at[2] + `'`
			p := domain.PrincipalID("usr_" + name)
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_`+name+`', 'human', `+ts+`)`)
			execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_`+name+`', 'usr_`+name+`', 'read', '`+at[0]+`', `+ts+`)`)
			execRaw(t, db, `INSERT INTO access_requests(id,org_id,project_id,environment_id,policy_id,policy_version,requester_principal_id,capabilities,duration_seconds,reason,state,created_at,review_expires_at,granted_at,expires_at) `+
				`VALUES ('ar_`+name+`',`+scope+`,'policy_fixture',1,'usr_`+name+`','["reveal"]',1,'fixture','granted',`+ts+`,`+ts+`,`+ts+`,`+ts+`)`)
			execRaw(t, db, `INSERT INTO access_grants(id,principal_id,capability,org_id,project_id,env_id,request_id,created_at,expires_at) `+
				`VALUES ('ag_`+name+`','usr_`+name+`','reveal',`+scope+`,'ar_`+name+`',`+ts+`,`+ts+`)`)
			developerCredential(t, db, name, p, at[0], at[1], at[2])
			if name == "lapsed_shared" {
				grantInOrgB(t, db, p)
			}
			seedOrigins(t, db)
			tokens[name] = seedSessionFactors(t, db, p, `[]`)
		}
		if n, err := (&service.Access{DB: db}).ExpireDue(t.Context()); err != nil || n != 3 {
			t.Fatalf("expired %d, %v; want 3", n, err)
		}
		for org, want := range map[string]int64{"org_a": 2, "org_b": 1} {
			if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'access.expired' AND org_id = '`+org+`'`); n != want {
				t.Errorf("%s's trail has %d expiries, want %d", org, n, want)
			}
		}
		if !sessionLives(t, db, tokens["lapsed_shared"]) {
			t.Error("access lapsing in org A ended the session of a member of org B")
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM sessions WHERE principal_id IN ('usr_lapsed_local', 'usr_lapsed_org_b')`); n != 0 {
			t.Error("access lapsing left the session of a member of that org only")
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM developer_credentials WHERE id LIKE 'devc_lapsed%' AND revoked_at IS NULL`); n != 0 {
			t.Errorf("%d developer credentials outlived the access", n)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type = 'identity.developer_credential_revoked' AND actor_class = 'system' AND payload LIKE '%org-access-lost%'`); n != 3 {
			t.Errorf("%d revocations recorded as the system's, want 3", n)
		}
	})
}

// Deleting a project or an org ends no session the caller does not administer.
func TestHierarchyDeletionKeepsOtherOrgSession(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		_, projects, _ := services(t, db)
		orgs := &service.Orgs{DB: db}
		// Holds what deleting an org takes, and no member management.
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_config_admin', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, created_at) VALUES ('g_config_admin', 'usr_config_admin', 'instance-config', `+ts+`)`)
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_deleted', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO projects (id, org_id, name, created_at) VALUES ('prj_gone', 'org_a', 'gone', `+ts+`)`)
		execRaw(t, db, `INSERT INTO rules (id, principal_id, capability, org_id, env_mode, key_mode, created_by, created_at) VALUES ('rul_gone', 'usr_deleted', 'read', 'org_a', 'all', 'all', 'usr_orgadmin', `+ts+`)`)
		execRaw(t, db, `INSERT INTO rule_items (id, rule_id, org_id, axis, project_id) VALUES ('rli_gone', 'rul_gone', 'org_a', 'project', 'prj_gone')`)
		created, err := orgs.Create(ctx, service.LocalPrincipal(root), "gone", true, []byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_gone_org', 'usr_deleted', 'read', '`+string(created.ID)+`', `+ts+`)`)
		grantInOrgB(t, db, "usr_deleted")
		token := seedSessionFactors(t, db, "usr_deleted", `[]`)
		if err := projects.Delete(ctx, service.LocalPrincipal(alice), scopeProject(orgA, "prj_gone")); err != nil {
			t.Fatal(err)
		}
		if queryInt(t, db, `SELECT COUNT(*) FROM rules WHERE id = 'rul_gone'`) != 0 {
			t.Fatal("the rule outlived its only project")
		}
		if !sessionLives(t, db, token) {
			t.Error("deleting a project ended the session of a member of org B")
		}
		if err := orgs.Delete(ctx, service.LocalPrincipal("usr_config_admin"), domain.OrgID(created.ID)); err != nil {
			t.Fatal(err)
		}
		if !sessionLives(t, db, token) {
			t.Error("deleting an org ended the session of a member of org B")
		}
	})
}

// Deleting an environment follows the same rule, whatever origins held the
// grants (scim-provisioning ADR §9).
func TestEnvironmentDeletionKeepsOtherOrgSession(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedDefinitionsProject(t, db, "scim_only", true)
		binding, credential := newSCIMBinding(t, db, "deletion")
		shared := provisionExisting(t, db, "deletion", binding, credential, "scim-deleted", service.SCIMMappingSpec{
			Template: domain.TemplateViewer, ProjectID: string(f.project), EnvID: string(f.env),
		})
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_env_manual', '`+string(shared)+`', 'edit', 'org_a', '`+string(f.project)+`', '`+string(f.env)+`', `+ts+`)`)
		grantInOrgB(t, db, shared)
		token := seedSessionFactors(t, db, shared, `[]`)
		held := `SELECT COUNT(*) FROM grants WHERE env_id = '` + string(f.env) + `' AND principal_id = '` + string(shared) + `'`
		if n := queryInt(t, db, held); n < 2 {
			t.Fatalf("%d environment grants, want the mapped and the manual one", n)
		}
		if err := (&service.Environments{DB: db, Keyring: probeKeyring(t, db)}).DeleteConfirming(t.Context(), service.LocalPrincipal(alice), f.envScope(), nil); err != nil {
			t.Fatal(err)
		}
		if queryInt(t, db, held) != 0 {
			t.Fatal("environment grant retained")
		}
		if !sessionLives(t, db, token) {
			t.Error("deleting org A's environment ended the session of a member of org B")
		}
	})
}

// A binding names an instance-wide provider, so creating one takes instance
// authority; the org's own admins run it from there.
func TestSCIMBindingCreationNeedsInstanceAuthority(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx, s := t.Context(), scimSvc(db)
		seedSCIMProvider(t, db, "gate", "https://gate.example.test", true)
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_config_only', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, created_at) VALUES ('g_config_only', 'usr_config_only', 'instance-config', `+ts+`)`)
		seedOrigins(t, db)
		in := service.SCIMBindingInput{ProviderKind: domain.ProviderOIDC, ProviderSlug: "gate", SubjectSource: domain.SubjectSourceExternalID}
		for _, p := range []domain.PrincipalID{orgAdmin, "usr_config_only"} {
			if _, err := s.CreateBinding(ctx, service.LocalPrincipal(p), orgA, in); !errors.Is(err, domain.ErrNotFound) && !errors.Is(err, domain.ErrUnauthorized) {
				t.Errorf("binding created by %s: %v, want a refusal", p, err)
			}
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM scim_bindings`); n != 0 {
			t.Fatalf("%d bindings after refusals", n)
		}
		b, err := s.CreateBinding(ctx, service.LocalPrincipal(root), orgA, in)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.MintCredential(ctx, service.LocalPrincipal(orgAdmin), orgA, b.ID, false, ""); err != nil {
			t.Errorf("org admin minting on an existing binding: %v", err)
		}
		if err := s.DeleteBinding(ctx, service.LocalPrincipal(orgAdmin), orgA, b.ID); err != nil {
			t.Errorf("org admin deleting an existing binding: %v", err)
		}
	})
}

// Whether a pushed account already existed is in the instance trail only (#23).
func TestSCIMAccountExistenceStaysOutOfTheOrgTrail(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		binding, credential := newSCIMBinding(t, db, "trail")
		provisionExisting(t, db, "trail", binding, credential, "known", service.SCIMMappingSpec{Template: domain.TemplateViewer})
		if _, err := scimSvc(db).CreateUser(t.Context(), service.SCIMCredentialActor(credential, binding), orgA, binding, service.DesiredUser{
			Active: true, UserName: "new@example.test", ExternalID: "new", SubjectRaw: "new"}); err != nil {
			t.Fatal(err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'scim.account_linked' OR (type = 'scim.user_provisioned' AND payload LIKE '%disposition%')`); n != 0 {
			t.Errorf("%d org-trail events carry the disposition", n)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'scim.user_provisioned'`); n != 2 {
			t.Errorf("org trail has %d provisioning events, want 2", n)
		}
		for _, disposition := range []string{"attach", "create"} {
			if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type = 'scim.account_linked' AND payload LIKE '%"`+disposition+`"%'`); n != 1 {
				t.Errorf("instance trail has %d %s events, want 1", n, disposition)
			}
		}
	})
}
