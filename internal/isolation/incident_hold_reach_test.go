package isolation

import (
	"errors"
	"strconv"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// The incident hold (#1835) on settings that decide what existing access reaches.

// heldChange is one change that gives somebody access.
type heldChange struct {
	name string
	do   func() error
}

// wantHeld checks that each change is refused for p and works once p is a responder.
// state is what a refused change must leave alone.
func wantHeld(t *testing.T, db *store.DB, p domain.PrincipalID, state func() string, changes []heldChange) {
	t.Helper()
	for _, c := range changes {
		before := state()
		if err := c.do(); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("%s = %v, want ErrIncidentHold", c.name, err)
			continue
		}
		if after := state(); after != before {
			t.Errorf("%s was refused and changed something:\n%s\n%s", c.name, before, after)
		}
		makeResponder(t, db, p)
		if err := c.do(); err != nil {
			t.Errorf("%s by a responder: %v", c.name, err)
		}
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id = 'g_resp_`+string(p)+`'`)
		execRaw(t, db, `DELETE FROM grants WHERE id = 'g_resp_`+string(p)+`'`)
	}
}

// wantFree checks changes that give nobody access.
func wantFree(t *testing.T, changes []heldChange) {
	t.Helper()
	for _, c := range changes {
		if err := c.do(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestIncidentHoldsTransitKeyUse(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		svc, _ := transitEnv(t, db, "_hold")
		ctx, me := tctx(t), service.LocalPrincipal(alice)
		// Two people who may use keys, one who may not, and only one of them listed.
		for _, id := range []string{"usr_019b0000-0000-7000-8000-000000000001", "usr_019b0000-0000-7000-8000-000000000002", "usr_019b0000-0000-7000-8000-000000000003"} {
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+id+`', 'human', `+ts+`)`)
		}
		const listed, user, other = "usr_019b0000-0000-7000-8000-000000000001", "usr_019b0000-0000-7000-8000-000000000002", "usr_019b0000-0000-7000-8000-000000000003"
		for id, p := range map[string]string{"g_tr_listed": listed, "g_tr_user": user} {
			execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('`+id+`', '`+p+`', 'crypto-use', 'org_a', 'prj_a1', 'env_a1', `+ts+`)`)
		}
		both := []string{"encrypt", "decrypt"}
		callers := func(name string, entries ...service.TransitCallerEntry) error {
			_, err := svc.ConfigureKey(ctx, me, transitScope, name, service.ConfigureTransitKeyRequest{Callers: &entries})
			return err
		}
		version := func(name string, encrypt, decrypt uint32) error {
			_, err := svc.ConfigureKey(ctx, me, transitScope, name, service.ConfigureTransitKeyRequest{MinEncryptVersion: &encrypt, MinDecryptVersion: &decrypt})
			return err
		}
		change := func(name, action string) error {
			_, err := svc.ChangeKeyState(ctx, me, transitScope, name, action, 0)
			return err
		}
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		create := func(name string, state string) {
			t.Helper()
			mustTransitKey(t, svc, service.CreateTransitKeyRequest{Name: name, Algorithm: "xchacha20-poly1305"})
			must(callers(name, service.TransitCallerEntry{PrincipalID: listed, Operations: both}))
			if state != "" {
				must(change(name, state))
			}
		}
		create("held", "")
		create("old", "")
		_, err := svc.RotateKey(ctx, me, transitScope, "old")
		must(err)
		must(version("old", 2, 2))
		create("off", "disable")
		create("off-too", "disable")
		create("ended", "retire")
		create("spare", "disable")
		create("newer", "")
		_, err = svc.RotateKey(ctx, me, transitScope, "newer")
		must(err)
		must(version("newer", 2, 1))
		for _, name := range []string{"open", "unlisted"} {
			mustTransitKey(t, svc, service.CreateTransitKeyRequest{Name: name, Algorithm: "xchacha20-poly1305"})
		}
		// May use keys, but in another environment only.
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_tr_other', '`+other+`', 'crypto-use', 'org_a', 'prj_a1', 'env_prod', `+ts+`)`)
		state := func() string {
			t.Helper()
			return queryStrings(t, db, `SELECT name || state || min_encrypt_version || min_decrypt_version || ' ' FROM transit_keys ORDER BY name`) +
				queryStrings(t, db, `SELECT key_id || principal_id || operations || ' ' FROM transit_key_callers ORDER BY key_id, principal_id`)
		}

		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		wantFree(t, []heldChange{
			{"narrowing what a caller may do", func() error {
				return callers("held", service.TransitCallerEntry{PrincipalID: listed, Operations: []string{"decrypt"}})
			}},
			{"listing somebody who may not use keys here", func() error {
				return callers("held", service.TransitCallerEntry{PrincipalID: listed, Operations: []string{"decrypt"}}, service.TransitCallerEntry{PrincipalID: other, Operations: both})
			}},
			{"listing the first caller of an open key", func() error {
				return callers("open", service.TransitCallerEntry{PrincipalID: listed, Operations: both})
			}},
			{"raising the oldest versions", func() error { return version("newer", 2, 2) }},
			{"another rotation period on a key without callers", func() error {
				period := int64(30 * 24 * 3600)
				_, err := svc.ConfigureKey(ctx, me, transitScope, "unlisted", service.ConfigureTransitKeyRequest{RotationPeriodSeconds: &period})
				return err
			}},
			{"retiring an active key", func() error { return change("unlisted", "retire") }},
			{"disabling a key", func() error { return change("held", "disable") }},
			{"widening the callers of a disabled key", func() error { return callers("spare", service.TransitCallerEntry{PrincipalID: user, Operations: both}) }},
		})
		execRaw(t, db, `UPDATE transit_keys SET state = 'active' WHERE name = 'held'`)
		wantHeld(t, db, alice, state, []heldChange{
			{"giving a listed caller an operation", func() error {
				return callers("held", service.TransitCallerEntry{PrincipalID: listed, Operations: both})
			}},
			{"listing another caller", func() error {
				return callers("held", service.TransitCallerEntry{PrincipalID: listed, Operations: both}, service.TransitCallerEntry{PrincipalID: user, Operations: both})
			}},
			{"clearing the list of callers", func() error { return callers("held") }},
			{"reading with an older version", func() error { return version("old", 2, 1) }},
			{"writing with an older version", func() error { return version("old", 1, 1) }},
			{"enabling a disabled key", func() error { return change("off", "enable") }},
			{"retiring a disabled key", func() error { return change("off-too", "retire") }},
			{"enabling a retired key", func() error { return change("ended", "enable") }},
		})

		// An account incident covers what that person receives.
		closeIncidentRows(t, db)
		openIncidentRow(t, db, domain.IncidentScopeAccount, user, "org_a")
		must(callers("ended", service.TransitCallerEntry{PrincipalID: listed, Operations: []string{"decrypt"}}))
		wantFree(t, []heldChange{{"giving somebody else an operation", func() error {
			return callers("ended", service.TransitCallerEntry{PrincipalID: listed, Operations: both})
		}}})
		wantHeld(t, db, alice, state, []heldChange{
			{"listing the person", func() error {
				return callers("ended", service.TransitCallerEntry{PrincipalID: listed, Operations: both}, service.TransitCallerEntry{PrincipalID: user, Operations: both})
			}},
		})
		must(callers("ended", service.TransitCallerEntry{PrincipalID: listed, Operations: both}))
		wantHeld(t, db, alice, state, []heldChange{{"opening the key to everybody", func() error { return callers("ended") }}})
		// Somebody who may use keys on the whole instance is in nobody's org.
		closeIncidentRows(t, db)
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_tr_instance', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, created_at) VALUES ('g_tr_instance', 'usr_tr_instance', 'crypto-use', `+ts+`)`)
		openIncidentRow(t, db, domain.IncidentScopeAccount, "usr_tr_instance", "")
		must(change("ended", "disable"))
		if err := change("ended", "enable"); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("enabling a key the subject may use = %v, want ErrIncidentHold", err)
		}
		closeIncidentRows(t, db)
		openIncidentRow(t, db, domain.IncidentScopeAccount, other, "org_a")
		wantFree(t, []heldChange{{"enabling a key the subject may not use", func() error { return change("ended", "enable") }}})
	})
}

// A secret made config is readable for everybody with read.
func TestIncidentHoldsMakingASecretReadable(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedDefinitionsProject(t, db, "heldclass", true)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, created_at) VALUES ('g_class_reveal', 'usr_alice', 'reveal', 'org_a', '`+string(f.project)+`', `+ts+`)`)
		classify := func(classification string) error {
			_, _, err := keySvc(t, db).Reclassify(t.Context(), service.LocalPrincipal(alice), f.scope(), f.key, classification)
			return err
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(f.project), string(orgA))
		wantFree(t, []heldChange{{"making a value secret", func() error { return classify("secret") }}})
		state := func() string {
			t.Helper()
			return queryString(t, db, `SELECT classification FROM keys WHERE id = '`+f.key+`'`)
		}
		wantHeld(t, db, alice, state, []heldChange{{"making a secret readable", func() error { return classify("config") }}})

		closeIncidentRows(t, db)
		for id, scope := range map[string]string{"usr_class_env": `'org_a', '` + string(f.project) + `', '` + f.env + `'`, "usr_class_other": `'org_a', 'prj_a1', NULL`} {
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+id+`', 'human', `+ts+`)`)
			execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_`+id+`', '`+id+`', 'read', `+scope+`, `+ts+`)`)
		}
		openIncidentRow(t, db, domain.IncidentScopeAccount, "usr_class_other", "org_a")
		if err := classify("secret"); err != nil {
			t.Fatal(err)
		}
		wantFree(t, []heldChange{{"making it readable while the subject reads only elsewhere", func() error { return classify("config") }}})
		if err := classify("secret"); err != nil {
			t.Fatal(err)
		}
		openIncidentRow(t, db, domain.IncidentScopeAccount, "usr_class_env", "org_a")
		wantHeld(t, db, alice, state, []heldChange{{"making it readable for the subject", func() error { return classify("config") }}})
	})
}

// A clone gives access to whoever reaches the new environment and not its source with
// the same capability.
func TestIncidentHoldsClonesForWhoeverGains(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedDefinitionsProject(t, db, "heldclone", true)
		source := queryString(t, db, `SELECT name FROM environments WHERE id = '`+f.env+`'`)
		envs := cloneSvc(t, db)
		other, err := envs.CreateConfirming(t.Context(), service.LocalPrincipal(alice), f.scope(), "other", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Everywhere but in the source, and only there. A machine's rule names its
		// environments, so a machine gains by a name and never by a clone alone.
		elsewhere := domain.Where{EnvMode: domain.AxisAll, EnvNames: []string{source}, KeyMode: domain.AxisAll}
		there := domain.Where{EnvMode: domain.AxisOnly, EnvNames: []string{source}, KeyMode: domain.AxisAll}
		inFolder := func(where domain.Where, folder string) domain.Where {
			where.KeyMode, where.Keys = domain.AxisOnly, map[domain.ProjectID][]domain.RuleKeyItem{f.project: {folderItem(folder)}}
			return where
		}
		type rule struct {
			capability domain.Capability
			where      domain.Where
		}
		for i, c := range []struct {
			name  string
			rules []rule
			grant string // capability, project and environment of one grant
			held  bool
		}{
			{"reads elsewhere", []rule{{domain.CapRead, elsewhere}}, "", true},
			{"reads elsewhere, holds another capability there", []rule{{domain.CapRead, elsewhere}}, `'pin', '` + string(f.project) + `', '` + f.env + `'`, true},
			{"reads elsewhere, also by a grant", []rule{{domain.CapRead, elsewhere}}, `'read', '` + string(f.project) + `', '` + other.ID + `'`, true},
			{"edits elsewhere, reads there", []rule{{domain.CapEdit, elsewhere}, {domain.CapRead, there}}, "", true},
			{"edits other keys there", []rule{{domain.CapEdit, inFolder(elsewhere, "one")}, {domain.CapEdit, inFolder(there, "two")}, {domain.CapRead, there}}, "", true},
			{"edits all keys there", []rule{{domain.CapEdit, inFolder(elsewhere, "one")}, {domain.CapEdit, there}, {domain.CapRead, there}}, "", false},
			{"reads the project by a grant", []rule{{domain.CapRead, elsewhere}}, `'read', '` + string(f.project) + `', NULL`, false},
		} {
			n := strconv.Itoa(i)
			id := "usr_clone_" + n
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+id+`', 'human', `+ts+`)`)
			if c.grant != "" {
				execRaw(t, db, `INSERT INTO grants (id, principal_id, org_id, created_at, capability, project_id, env_id) VALUES ('g_clone_`+n+`', '`+id+`', 'org_a', `+ts+`, `+c.grant+`)`)
			}
			for _, r := range c.rules {
				r.where.Projects = []domain.ProjectID{f.project}
				if _, err := (&service.Rules{DB: db}).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: domain.PrincipalID(id), Capability: r.capability, Org: orgA, Where: r.where}); err != nil {
					t.Fatalf("%s: rule: %v", c.name, err)
				}
			}
			for kind, scope := range map[domain.IncidentScopeKind]string{domain.IncidentScopeProject: string(f.project), domain.IncidentScopeAccount: id} {
				incident := openIncidentRow(t, db, kind, scope, string(orgA))
				made, _, err := envs.CloneConfirming(t.Context(), service.LocalPrincipal(alice), f.scope(), "copy", f.env, nil, nil)
				if held := errors.Is(err, service.ErrIncidentHold); held != c.held || !held && err != nil {
					t.Errorf("%s, %s incident: cloning = %v, want held %v", c.name, kind, err, c.held)
				}
				execRaw(t, db, `UPDATE incidents SET status = 'closed', closed_by = 'usr_x', closed_at = `+ts+` WHERE id = '`+incident+`'`)
				if err == nil {
					if err := envs.DeleteConfirming(t.Context(), service.LocalPrincipal(alice), scopeEnv(orgA, f.project, domain.EnvID(made.ID)), nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			execRaw(t, db, `DELETE FROM rule_items WHERE rule_id IN (SELECT id FROM rules WHERE principal_id = '`+id+`')`)
			execRaw(t, db, `DELETE FROM rules WHERE principal_id = '`+id+`'`)
		}
	})
}

func TestIncidentHoldsFileTargetKeys(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db)
		admin, svc := fileTargetAdmin(t, db), fileTargetSvc(db)
		sa, _ := reportingWorkload(t, db, "held-sync", envScope(envA1))
		target, err := svc.Create(t.Context(), admin, prjScope(), service.FileTargetInput{
			EnvironmentID: string(envA1), Name: "held-host", ServiceAccountID: sa.ID,
			KeySelection: service.AdapterKeySelection{Names: []string{"DATABASE_PASSWORD", "DATABASE_URL"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		selectKeys := func(names ...string) error {
			current, err := svc.Get(t.Context(), admin, prjScope(), target.ID)
			if err != nil {
				return err
			}
			_, err = svc.UpdateKeys(t.Context(), admin, prjScope(), target.ID, current.Generation, nil, service.AdapterKeySelection{Names: names})
			return err
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		wantFree(t, []heldChange{
			{"selecting the same keys", func() error { return selectKeys("DATABASE_PASSWORD", "DATABASE_URL") }},
			{"selecting fewer keys", func() error { return selectKeys("DATABASE_URL") }},
		})
		wantHeld(t, db, identAdmin, func() string {
			t.Helper()
			return queryStrings(t, db, `SELECT key_id || ' ' FROM file_target_keys ORDER BY key_id`)
		}, []heldChange{
			{"swapping one key for another", func() error { return selectKeys("DATABASE_PASSWORD") }},
			{"selecting one key more", func() error { return selectKeys("DATABASE_PASSWORD", "DATABASE_URL") }},
		})
	})
}

func TestIncidentHoldsPinsToEarlierSecrets(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		seedDeliveryCatalogue(t, db) // revision 1
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": "postgres://dev-v2"})
		publishDeliveryValues(t, db, envA1, map[string]string{"DATABASE_URL": "postgres://dev-v3"})
		for _, c := range []string{"pin", "reveal-history"} {
			execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_hold_`+c+`', '`+string(identAdmin)+`', '`+c+`', 'org_a', 'prj_a1', 'env_a1', `+ts+`)`)
		}
		seedOrigins(t, db)
		pins := &service.Pins{DB: db, Keyring: probeKeyring(t, db)}
		historian, _ := reportingWorkload(t, db, "historian", envScope(envA1))
		plain, _ := reportingWorkload(t, db, "plain", envScope(envA1))
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_hold_history_prod', '`+string(plain.Principal)+`', 'reveal-history', 'org_a', 'prj_a1', 'env_prod', `+ts+`)`)
		// Somebody else who may pin, and may lose that.
		const author = domain.PrincipalID("usr_held_author")
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_held_author', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) SELECT 'g_author_' || id, 'usr_held_author', capability, org_id, project_id, env_id, created_at FROM grants WHERE principal_id = '`+string(identAdmin)+`'`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_hold_history', '`+string(historian.Principal)+`', 'reveal-history', 'org_a', 'prj_a1', 'env_a1', `+ts+`)`)
		pin := func(workload domain.PrincipalID, revision int64) error {
			_, err := pins.Set(t.Context(), service.LocalPrincipal(identAdmin), envScope(envA1), service.SetPinRequest{WorkloadPrincipalID: workload, Revision: revision})
			return err
		}
		if err := pin(historian.Principal, 2); err != nil {
			t.Fatal(err)
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		wantFree(t, []heldChange{
			{"renewing a pin", func() error { return pin(historian.Principal, 2) }},
			{"pinning a workload that may not reveal history here", func() error { return pin(plain.Principal, 1) }},
			{"pinning the current revision", func() error { return pin(historian.Principal, 3) }},
		})
		wantHeld(t, db, identAdmin, func() string {
			t.Helper()
			return queryStrings(t, db, `SELECT workload_principal_id || revision || ' ' FROM revision_pins ORDER BY workload_principal_id`)
		}, []heldChange{{"pinning an earlier revision", func() error { return pin(historian.Principal, 1) }}})

		// Delivery refuses a pin whose author lost the right to set it, so setting the same
		// one again starts it.
		if _, err := pins.Release(t.Context(), service.LocalPrincipal(identAdmin), envScope(envA1), historian.Principal); err != nil {
			t.Fatal(err)
		}
		closeIncidentRows(t, db)
		if _, err := pins.Set(t.Context(), service.LocalPrincipal(author), envScope(envA1), service.SetPinRequest{WorkloadPrincipalID: historian.Principal, Revision: 1}); err != nil {
			t.Fatal(err)
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE principal_id = 'usr_held_author' AND capability = 'reveal-history')`)
		execRaw(t, db, `DELETE FROM grants WHERE principal_id = 'usr_held_author' AND capability = 'reveal-history'`)
		if err := pin(historian.Principal, 1); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("setting a pin again that no longer delivers = %v, want ErrIncidentHold", err)
		}
	})
}

// A mapping gives access like a grant, so it asks for the same session: a responder of
// the whole instance has stepped up in it.
func TestIncidentHoldsSCIMMappingsWithoutStepUp(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := localsocket.WithPublic(t.Context(), false)
		setInstanceStepUp(t, db, true)
		scim := scimSvc(db)
		binding, token := newSCIMBinding(t, db, "idp-held")
		wire := service.SCIMCredentialActor(token, binding)
		user, err := scim.CreateUser(ctx, wire, orgA, binding, service.DesiredUser{Active: true, UserName: "held@example.test", ExternalID: "held", SubjectRaw: "held"})
		if err != nil {
			t.Fatal(err)
		}
		groups := map[string]string{}
		for name, members := range map[string][]string{"Empty": nil, "Readers": {user.ID}} {
			group, err := scim.CreateGroup(ctx, wire, orgA, binding, service.DesiredGroup{DisplayName: name, Members: members})
			if err != nil {
				t.Fatal(err)
			}
			groups[name] = group.ID
		}
		const maker = domain.PrincipalID("usr_held_mapper")
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_held_mapper', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_held_mapper_mm', 'usr_held_mapper', 'manage-members', 'org_a', `+ts+`), ('g_held_mapper_cr', 'usr_held_mapper', 'credential-reset', NULL, `+ts+`)`)
		seedOrigins(t, db)
		const session = "ses_held_mapper"
		actor := service.Bearer(cliSessionFor(t, db, maker, session))
		mapping := func(group string, template domain.Template) error {
			_, err := scim.CreateMapping(ctx, actor, orgA, binding, service.SCIMMappingSpec{GroupID: group, Template: template, ProjectID: string(prjA1)})
			return err
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		if err := mapping(groups["Empty"], domain.TemplateViewer); err != nil {
			t.Errorf("mapping a group without members: %v", err)
		}
		if _, err := grantSvc(db).Create(ctx, actor, service.GrantSpec{Target: reader, Capability: domain.CapPin, Scope: prjScope()}); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a direct grant before the step-up = %v, want ErrIncidentHold", err)
		}
		if err := mapping(groups["Readers"], domain.TemplateViewer); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a mapping before the step-up = %v, want ErrIncidentHold", err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM grants WHERE org_id = 'org_a' AND principal_id = (SELECT principal_id FROM accounts WHERE id = '`+accountOf(t, db, user.ID)+`')`); n != 0 {
			t.Fatalf("the refused mapping gave %d grants", n)
		}
		stampStepUp(t, db, session)
		if err := mapping(groups["Readers"], domain.TemplateViewer); err != nil {
			t.Fatalf("a mapping after the step-up: %v", err)
		}
	})
}
