package isolation

import (
	"errors"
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
		mustTransitKey(t, svc, service.CreateTransitKeyRequest{Name: "open", Algorithm: "xchacha20-poly1305"})
		must(change("open", "disable"))
		state := func() string {
			t.Helper()
			return queryStrings(t, db, `SELECT name || state || min_decrypt_version || ' ' FROM transit_keys ORDER BY name`) +
				queryStrings(t, db, `SELECT key_id || principal_id || ' ' FROM transit_key_callers ORDER BY key_id, principal_id`)
		}

		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		wantFree(t, []heldChange{
			{"narrowing what a caller may do", func() error {
				return callers("held", service.TransitCallerEntry{PrincipalID: listed, Operations: []string{"decrypt"}})
			}},
			{"listing somebody who may not use keys", func() error {
				return callers("held", service.TransitCallerEntry{PrincipalID: listed, Operations: []string{"decrypt"}}, service.TransitCallerEntry{PrincipalID: other, Operations: both})
			}},
			{"listing the first caller of an open key", func() error {
				return callers("open", service.TransitCallerEntry{PrincipalID: listed, Operations: both})
			}},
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
			{"accepting an older version", func() error { return version("old", 2, 1) }},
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
			{"pinning a workload that may not reveal history", func() error { return pin(plain.Principal, 1) }},
			{"pinning the current revision", func() error { return pin(historian.Principal, 3) }},
		})
		wantHeld(t, db, identAdmin, func() string {
			t.Helper()
			return queryStrings(t, db, `SELECT workload_principal_id || revision || ' ' FROM revision_pins ORDER BY workload_principal_id`)
		}, []heldChange{{"pinning an earlier revision", func() error { return pin(historian.Principal, 1) }}})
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
