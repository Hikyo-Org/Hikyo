package isolation

import (
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/oidctest"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// The incident hold (#1835): while an incident is open, only an incident
// responder adds access or credentials in its area.

var incidentRows atomic.Int64

// openIncidentRow opens an incident without its enumeration. org is empty for an
// incident no org owns. Each row has its own id: a closed one stays, and the same
// scope can be opened again. It returns that id.
func openIncidentRow(t *testing.T, db *store.DB, kind domain.IncidentScopeKind, scopeID, org string) string {
	t.Helper()
	id := "inc_row_" + strconv.FormatInt(incidentRows.Add(1), 10)
	execRaw(t, db, `INSERT INTO incidents (id, scope_kind, scope_id, org_id, opened_by, opened_at) VALUES ('`+id+`', '`+string(kind)+`', '`+scopeID+`', '`+org+`', 'usr_x', `+ts+`)`)
	return id
}

func closeIncidentRows(t *testing.T, db *store.DB) {
	t.Helper()
	execRaw(t, db, `UPDATE incidents SET status = 'closed', closed_by = 'usr_x', closed_at = `+ts)
}

// makeResponder gives p the authority that opens org A's incidents.
func makeResponder(t *testing.T, db *store.DB, p domain.PrincipalID) {
	t.Helper()
	execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_resp_`+string(p)+`', '`+string(p)+`', 'credential-reset', 'org_a', `+ts+`)`)
	seedOrigins(t, db)
}

// openIncidentOnInsert opens an incident on project A1 together with every row that
// table gets: after the hold was asked for it and before the outside call it records. also
// are statements to run with it.
func openIncidentOnInsert(t *testing.T, db *store.DB, table string, also ...string) {
	t.Helper()
	open := strings.Join(also, "; ")
	if open != "" {
		open += "; "
	}
	open += `INSERT INTO incidents (id, scope_kind, scope_id, org_id, opened_by, opened_at) VALUES ('inc_during_' || NEW.id, 'project', 'prj_a1', 'org_a', 'usr_x', ` + ts + `)`
	if db.Engine() == store.EngineSQLite {
		execRaw(t, db, `CREATE TRIGGER incident_during AFTER INSERT ON `+table+` BEGIN `+open+`; END`)
		return
	}
	execRaw(t, db, `CREATE FUNCTION incident_during() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN `+open+`; RETURN NEW; END; $$`)
	execRaw(t, db, `CREATE TRIGGER incident_during AFTER INSERT ON `+table+` FOR EACH ROW EXECUTE FUNCTION incident_during()`)
}

// settledOutcomes lists the outcomes the trail holds for one event type, sorted.
func settledOutcomes(t *testing.T, db *store.DB, event string) string {
	t.Helper()
	return queryStrings(t, db, `SELECT outcome || ' ' FROM audit_tenant_events WHERE type = '`+event+`' ORDER BY outcome`)
}

// heldThenAllowed asks one writer in turn: a bystander is held while an incident
// covers it and free once that is closed, another org's incident holds nobody, and
// a responder is never held.
func heldThenAllowed(t *testing.T, db *store.DB, maker domain.PrincipalID, write func() error) {
	t.Helper()
	openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
	if err := write(); !errors.Is(err, service.ErrIncidentHold) || !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("under an open incident = %v, want ErrIncidentHold", err)
	}
	closeIncidentRows(t, db)
	openIncidentRow(t, db, domain.IncidentScopeOrg, string(orgB), string(orgB))
	openIncidentRow(t, db, domain.IncidentScopeProject, string(prjB1), string(orgB))
	if err := write(); err != nil {
		t.Fatalf("after the incident closed, with another org's open: %v", err)
	}
	openIncidentRow(t, db, domain.IncidentScopeOrg, string(orgA), string(orgA))
	if err := write(); !errors.Is(err, service.ErrIncidentHold) {
		t.Fatalf("under an open org incident = %v, want ErrIncidentHold", err)
	}
	makeResponder(t, db, maker)
	if err := write(); err != nil {
		t.Fatalf("made by a responder: %v", err)
	}
}

func TestIncidentHoldsGrants(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		caps := []domain.Capability{domain.CapPin, domain.CapEdit}
		next := 0
		heldThenAllowed(t, db, orgAdmin, func() error {
			_, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.GrantSpec{Target: reader, Capability: caps[next], Scope: prjScope()})
			if err == nil {
				next++
			}
			return err
		})
	})
}

func TestIncidentHoldArea(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		grant := func(c domain.Capability, scope domain.Scope) error {
			_, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(orgAdmin), service.GrantSpec{Target: reader, Capability: c, Scope: scope})
			return err
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		for name, scope := range map[string]domain.Scope{"environment": envScope(envA1), "whole org": orgAScope} {
			if err := grant(domain.CapEdit, scope); !errors.Is(err, service.ErrIncidentHold) {
				t.Errorf("a grant on the %s covering the project = %v, want ErrIncidentHold", name, err)
			}
		}
		if err := grant(domain.CapEdit, domain.Scope{Org: orgA, Project: prjA2}); err != nil {
			t.Errorf("a grant in another project: %v", err)
		}
		// An instance-wide grant reaches every org, so it takes a responder for each open
		// incident.
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, created_at) VALUES ('g_hold_root', '`+string(custodian)+`', 'manage-members', `+ts+`)`)
		makeResponder(t, db, custodian)
		instanceWide := func() error {
			_, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(custodian), service.GrantSpec{Target: reader, Capability: domain.CapRead, Scope: domain.Scope{}})
			return err
		}
		other := openIncidentRow(t, db, domain.IncidentScopeOrg, string(orgB), string(orgB))
		if err := instanceWide(); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("an instance-wide grant by a responder of one org, with an incident in another = %v, want ErrIncidentHold", err)
		}
		execRaw(t, db, `UPDATE incidents SET status = 'closed', closed_by = 'usr_x', closed_at = `+ts+` WHERE id = '`+other+`'`)
		if err := instanceWide(); err != nil {
			t.Errorf("the same with an incident in their own org only: %v", err)
		}
		// Access that exists already is no new access.
		if err := grant(domain.CapRead, orgAScope); err != nil {
			t.Errorf("repeating a held grant: %v", err)
		}
		// Taking access away is never held.
		if err := grantSvc(db).Revoke(t.Context(), service.LocalPrincipal(orgAdmin), service.GrantSpec{Target: reader, Capability: domain.CapEdit, Scope: domain.Scope{Org: orgA, Project: prjA2}}); err != nil {
			t.Errorf("revoking: %v", err)
		}
		// The host-local recovery command stays available.
		if _, err := grantSvc(db).BreakGlassGrant(t.Context(), service.GrantSpec{Target: grantee, Capability: domain.CapManageMembers, Scope: orgAScope}); err != nil {
			t.Errorf("break-glass: %v", err)
		}
	})
}

// An account incident follows the person. It binds a responder too when the
// incident is about their own account, and never shows in an org that neither
// owns it nor shares it with the instance.
func TestIncidentHoldOnAnAccount(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		grant := func(actor, target domain.PrincipalID, c domain.Capability, scope domain.Scope) error {
			_, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(actor), service.GrantSpec{Target: target, Capability: c, Scope: scope})
			return err
		}
		openIncidentRow(t, db, domain.IncidentScopeAccount, string(reader), "org_a")
		if err := grant(orgAdmin, reader, domain.CapEdit, prjScope()); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a grant to the account = %v, want ErrIncidentHold", err)
		}
		if err := grant(orgAdmin, grantee, domain.CapEdit, prjScope()); err != nil {
			t.Fatalf("a grant to somebody else: %v", err)
		}
		makeResponder(t, db, orgAdmin)
		if err := grant(orgAdmin, reader, domain.CapEdit, prjScope()); err != nil {
			t.Fatalf("a responder's grant to the account: %v", err)
		}
		openIncidentRow(t, db, domain.IncidentScopeAccount, string(orgAdmin), "org_a")
		if err := grant(orgAdmin, grantee, domain.CapPin, prjScope()); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a responder whose own account is the subject = %v, want ErrIncidentHold", err)
		}
		closeIncidentRows(t, db)
		openIncidentRow(t, db, domain.IncidentScopeAccount, string(grantee), "org_b")
		if err := grant(orgAdmin, grantee, domain.CapPin, prjScope()); err != nil {
			t.Fatalf("another org's account incident showed here: %v", err)
		}
		openIncidentRow(t, db, domain.IncidentScopeAccount, string(grantee), "")
		if err := grant(orgAdmin, grantee, domain.CapReveal, prjScope()); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("an instance incident on the account, by an org's responder = %v, want ErrIncidentHold", err)
		}
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, created_at) VALUES ('g_hold_inst', '`+string(orgAdmin)+`', 'credential-reset', `+ts+`)`)
		seedOrigins(t, db)
		if err := grant(orgAdmin, grantee, domain.CapReveal, prjScope()); err != nil {
			t.Fatalf("the same by an instance responder: %v", err)
		}
	})
}

func TestIncidentHoldsRules(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		rules := &service.Rules{DB: db}
		where := func(all bool, projects ...domain.ProjectID) domain.Where {
			return domain.Where{AllProjects: all, Projects: projects, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll}
		}
		create := func(w domain.Where) error {
			spec := service.RuleSpec{Target: grantee, Capability: domain.CapRead, Org: orgA, Where: w}
			if w.AllProjects {
				spec.ClaimedProjects = []domain.ProjectID{prjA1, prjA2}
			}
			_, err := rules.Create(t.Context(), service.LocalPrincipal(orgAdmin), spec)
			return err
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		for name, w := range map[string]domain.Where{"the project": where(false, prjA1), "one of two projects": where(false, prjA2, prjA1), "all projects": where(true)} {
			if err := create(w); !errors.Is(err, service.ErrIncidentHold) {
				t.Errorf("a rule on %s = %v, want ErrIncidentHold", name, err)
			}
		}
		if err := create(where(false, prjA2)); err != nil {
			t.Errorf("a rule on another project: %v", err)
		}
		// Replacing rules can widen them, so it is held too.
		_, err := rules.Replace(t.Context(), service.LocalPrincipal(orgAdmin), service.ReplaceRulesSpec{Target: grantee, Org: orgA,
			Create: []service.RuleSpec{{Target: grantee, Capability: domain.CapEdit, Org: orgA, Where: where(false, prjA1)}}})
		if !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("replacing rules = %v, want ErrIncidentHold", err)
		}
		// Narrowing one is no new access: from both projects to the held one, edit to edit.
		closeIncidentRows(t, db)
		wide, err := rules.Create(t.Context(), service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: grantee, Capability: domain.CapPin, Org: orgA, Where: where(false, prjA1, prjA2)})
		if err != nil {
			t.Fatal(err)
		}
		openIncidentRow(t, db, domain.IncidentScopeOrg, string(orgA), string(orgA))
		replace := func(id string, w domain.Where) ([]service.RuleView, error) {
			return rules.Replace(t.Context(), service.LocalPrincipal(orgAdmin), service.ReplaceRulesSpec{Target: grantee, Org: orgA, Revoke: []string{id},
				Create: []service.RuleSpec{{Target: grantee, Capability: domain.CapPin, Org: orgA, Where: w}}})
		}
		narrow, err := replace(wide.ID, where(false, prjA1))
		if err != nil {
			t.Fatalf("narrowing a rule: %v", err)
		}
		if _, err := replace(narrow[0].ID, where(false, prjA1, prjA2)); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("widening it again = %v, want ErrIncidentHold", err)
		}

		// From a folder to one key in it is narrower too, and to a key of another folder not.
		closeIncidentRows(t, db)
		keys := map[string]string{}
		for name, folder := range map[string]string{"OPS_KEY": "ops", "OTHER_KEY": "other"} {
			key, err := keySvc(t, db).Create(t.Context(), service.LocalPrincipal(custodian), prjScope(), service.KeySpec{Name: name, FolderPath: folder, Classification: string(schema.Config),
				Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeString}}, Presence: schema.DefaultPresenceRules()}, nil)
			if err != nil {
				t.Fatal(err)
			}
			keys[name] = key.ID
		}
		byKey := func(item domain.RuleKeyItem) service.RuleSpec {
			return service.RuleSpec{Target: grantee, Capability: domain.CapEdit, Org: orgA, Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisAll,
				KeyMode: domain.AxisOnly, Keys: map[domain.ProjectID][]domain.RuleKeyItem{prjA1: {item}}}}
		}
		ops, err := rules.Create(t.Context(), service.LocalPrincipal(orgAdmin), byKey(folderItem("ops")))
		if err != nil {
			t.Fatal(err)
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		toKey := func(name string) error {
			_, err := rules.Replace(t.Context(), service.LocalPrincipal(orgAdmin), service.ReplaceRulesSpec{Target: grantee, Org: orgA, Revoke: []string{ops.ID},
				Create: []service.RuleSpec{byKey(domain.RuleKeyItem{KeyID: keys[name]})}})
			return err
		}
		if err := toKey("OTHER_KEY"); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("from a folder to a key of another one = %v, want ErrIncidentHold", err)
		}
		if err := toKey("OPS_KEY"); err != nil {
			t.Errorf("from a folder to one key in it: %v", err)
		}
	})
}

func TestIncidentHoldsMachineCredentials(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newFedRig(t, db)
		admin := service.LocalPrincipal(identAdmin)
		sa, err := r.ident.CreateServiceAccount(t.Context(), admin, prjScope(), "held", domain.ClassWorkload)
		if err != nil {
			t.Fatal(err)
		}
		heldThenAllowed(t, db, identAdmin, func() error {
			_, err := r.ident.MintCredential(t.Context(), admin, prjScope(), sa.ID, service.MintRequest{})
			return err
		})
	})
}

// Two switches give credentials that exist more reach. They are held in that
// direction and free in the other.
func TestIncidentHoldsMachineWidening(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newFedRig(t, db)
		admin := service.LocalPrincipal(identAdmin)
		sa, err := r.ident.CreateServiceAccount(t.Context(), admin, prjScope(), "held-net", domain.ClassWorkload)
		if err != nil {
			t.Fatal(err)
		}
		networks := func(list ...string) error {
			_, err := r.ident.SetAllowedNetworks(t.Context(), admin, prjScope(), sa.ID, list, true)
			return err
		}
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, created_at) VALUES ('g_hold_ps', '`+string(identAdmin)+`', 'project-settings', 'org_a', 'prj_a1', `+ts+`), ('g_hold_rv', '`+string(identAdmin)+`', 'reveal', 'org_a', 'prj_a1', `+ts+`)`)
		seedOrigins(t, db)
		reveal := func(on bool) error {
			_, err := (&service.ProjectSettings{DB: db}).SetMachineReveal(t.Context(), admin, prjScope(), on)
			return err
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		if err := networks("10.0.0.0/8"); err != nil {
			t.Fatalf("narrowing the networks: %v", err)
		}
		if err := networks("10.0.0.0/8", "192.0.2.0/24"); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("widening the networks = %v, want ErrIncidentHold", err)
		}
		if err := reveal(true); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("turning machine reveal on = %v, want ErrIncidentHold", err)
		}
		closeIncidentRows(t, db)
		if err := reveal(true); err != nil {
			t.Fatal(err)
		}
		openIncidentRow(t, db, domain.IncidentScopeOrg, string(orgA), string(orgA))
		if err := reveal(false); err != nil {
			t.Fatalf("turning machine reveal off: %v", err)
		}
	})
}

// A responder is one with the session they use, not only by their grants: without
// a second factor they could not open the incident either.
func TestIncidentHoldAsksTheSession(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		makeResponder(t, db, orgAdmin)
		openIncidentRow(t, db, domain.IncidentScopeOrg, string(orgA), string(orgA))
		mint := func(name, factors string) error {
			session := service.Bearer(seedSessionFactors(t, db, orgAdmin, factors))
			sa, err := identitySvc(db).CreateServiceAccount(t.Context(), session, prjScope(), name, domain.ClassWorkload)
			if err != nil {
				t.Fatal(err)
			}
			_, err = identitySvc(db).MintCredential(t.Context(), session, prjScope(), sa.ID, service.MintRequest{})
			return err
		}
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_hold_mi', '`+string(orgAdmin)+`', 'manage-identities', 'org_a', `+ts+`)`)
		seedOrigins(t, db)
		if err := mint("one-factor", `["password"]`); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a responder signed in with a password only = %v, want ErrIncidentHold", err)
		}
		if err := mint("two-factors", `["password","totp"]`); err != nil {
			t.Fatalf("a responder with a second factor: %v", err)
		}
	})
}

// An incident whose org is gone belongs to the instance: its responder is not held,
// and an account incident can still be resumed.
func TestIncidentHoldOfADeletedOrg(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		openIncidentRow(t, db, domain.IncidentScopeOrg, "org_gone", "org_gone")
		orgGone := openIncidentRow(t, db, domain.IncidentScopeAccount, string(incTarget), "org_gone")
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, created_at) VALUES ('g_hold_gone_mm', '`+string(incInstance)+`', 'manage-members', `+ts+`), ('g_hold_gone_root', '`+string(orgAdmin)+`', 'manage-members', `+ts+`)`)
		seedOrigins(t, db)
		give := func(actor domain.PrincipalID) error {
			_, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(actor), service.GrantSpec{Target: reader, Capability: domain.CapRead, Scope: domain.Scope{}})
			return err
		}
		if err := give(orgAdmin); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("an instance-wide grant by a bystander = %v, want ErrIncidentHold", err)
		}
		if err := give(incInstance); err != nil {
			t.Fatalf("the same by an instance responder: %v", err)
		}
		if _, err := w.svc.Resume(t.Context(), w.as(incInstance), orgGone, "", nil); err != nil {
			t.Fatalf("resuming an account incident whose org is gone: %v", err)
		}
	})
}

// A rule binds environments by name and keys by folder, so a rename, a create, a delete
// or a move can give access through a rule that is already there. Each of these is held
// like a new grant, and each stays possible while it gives nobody access.
func TestIncidentHoldsAccessThroughExistingRules(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx, actor := t.Context(), service.LocalPrincipal(alice)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_alice_hold', 'usr_alice', 'manage-members', 'org_a', `+ts+`)`)
		f := seedDefinitionsProject(t, db, "heldrules", true)
		project := domain.Scope{Org: orgA, Project: f.project}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		svc, keys := definitionsService(t, db), &service.Keys{DB: db}
		rule := func(id string, c domain.Capability, where domain.Where) domain.PrincipalID {
			t.Helper()
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+id+`', 'human', `+ts+`)`)
			where.Projects = []domain.ProjectID{f.project}
			if _, err := (&service.Rules{DB: db}).Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: domain.PrincipalID(id), Capability: c, Org: orgA, Where: where}); err != nil {
				t.Fatalf("rule for %s: %v", id, err)
			}
			return domain.PrincipalID(id)
		}
		only := rule("usr_held_only", domain.CapRead, domain.Where{EnvMode: domain.AxisOnly, EnvNames: []string{"born", "renamed", "planned"}, KeyMode: domain.AxisAll})
		except := rule("usr_held_except", domain.CapRead, domain.Where{EnvMode: domain.AxisAll, EnvNames: []string{"gone"}, KeyMode: domain.AxisAll})
		folder := rule("usr_held_folder", domain.CapEdit, domain.Where{EnvMode: domain.AxisAll, KeyMode: domain.AxisOnly,
			Keys: map[domain.ProjectID][]domain.RuleKeyItem{f.project: {folderItem("moved"), folderItem("planmoved")}}})
		newEnv := func(name string) domain.Scope {
			t.Helper()
			env, err := envs.CreateConfirming(ctx, actor, project, name, nil, nil)
			if err != nil {
				t.Fatalf("creating %s: %v", name, err)
			}
			return scopeEnv(orgA, f.project, domain.EnvID(env.ID))
		}
		gone, plain := newEnv("gone"), newEnv("plain")
		const machine = domain.PrincipalID("mch_held_robot")
		execRaw(t, db, `INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_held_robot', 'machine', 'workload', `+ts+`)`)
		execRaw(t, db, `INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by) VALUES ('sa_held_robot', 'mch_held_robot', 'org_a', '`+string(f.project)+`', 'held-robot', 'workload', `+ts+`, 'usr_alice')`)
		if _, err := (&service.Rules{DB: db}).Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: machine, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{f.project}, EnvMode: domain.AxisOnly, EnvNames: []string{"robot"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("rule for the machine: %v", err)
		}
		key := queryString(t, db, `SELECT id FROM keys WHERE project_id = '`+string(f.project)+`' AND name = 'BASE_KEY'`)
		move := func(to string, confirm []domain.PrincipalID) error {
			_, err := keys.UpdateMetadata(ctx, actor, project, key, service.KeyMetadataUpdate{FolderPath: &to, ConfirmWidening: confirm}, nil)
			return err
		}
		apply := func(change func(*definitions.Bundle)) func([]domain.PrincipalID) error {
			t.Helper()
			bundle := parseDefinitions(t, exportDefinitions(t, svc, f))
			change(&bundle)
			plan := planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
			return func(confirm []domain.PrincipalID) error {
				_, err := svc.Apply(ctx, actor, f.scope(), plan.ID, service.ApplyOptions{ConfirmWidening: confirm})
				return err
			}
		}
		renameEnv := func(from, to string) func(*definitions.Bundle) {
			return func(b *definitions.Bundle) {
				for i := range b.Environments {
					if b.Environments[i].Name == from {
						b.Environments[i].Name = to
					}
				}
			}
		}
		// What the held changes would alter, and what they would record.
		state := func() string {
			t.Helper()
			return queryStrings(t, db, `SELECT name || ' ' FROM environments WHERE project_id = '`+string(f.project)+`' ORDER BY id`) +
				queryStrings(t, db, `SELECT name || '=' || folder_path || ' ' FROM keys WHERE project_id = '`+string(f.project)+`' ORDER BY id`) +
				queryStrings(t, db, `SELECT type || ' ' FROM audit_tenant_events WHERE type IN ('rule.env_widening_confirmed', 'rule.move_widening_confirmed') ORDER BY seq`)
		}

		clone := func(name string, source domain.Scope) error {
			_, _, err := envs.CloneConfirming(ctx, actor, project, name, string(source.Env), nil, nil)
			return err
		}
		// An incident on another project of the org holds nothing here.
		sibling := openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		if err := move("moved", []domain.PrincipalID{folder}); err != nil {
			t.Errorf("a move while another project has an incident: %v", err)
		}
		if err := move("start", nil); err != nil {
			t.Fatal(err)
		}
		execRaw(t, db, `UPDATE incidents SET status = 'closed', closed_by = 'usr_x', closed_at = `+ts+` WHERE id = '`+sibling+`'`)

		// An account incident covers what that person gains, not what somebody else does.
		if err := move("moved", []domain.PrincipalID{folder}); err != nil {
			t.Fatal(err)
		}
		if err := move("start", nil); err != nil {
			t.Fatal(err)
		}
		second := rule("usr_held_second", domain.CapEdit, domain.Where{EnvMode: domain.AxisAll, KeyMode: domain.AxisOnly,
			Keys: map[domain.ProjectID][]domain.RuleKeyItem{f.project: {folderItem("moved")}}})
		own := openIncidentRow(t, db, domain.IncidentScopeAccount, string(second), "org_a")
		if err := move("moved", []domain.PrincipalID{folder, second}); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("a move that gives the subject of an account incident access = %v, want ErrIncidentHold", err)
		}
		if err := move("planmoved", []domain.PrincipalID{folder}); err != nil {
			t.Errorf("a move that gives only somebody else access: %v", err)
		}
		// The same person gains by an environment and by an apply.
		subject := openIncidentRow(t, db, domain.IncidentScopeAccount, string(only), "org_a")
		if _, err := envs.CreateConfirming(ctx, actor, project, "born", nil, []domain.PrincipalID{only}); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("an environment that gives the subject access = %v, want ErrIncidentHold", err)
		}
		if err := apply(renameEnv("plain", "planned"))([]domain.PrincipalID{only}); !errors.Is(err, service.ErrIncidentHold) {
			t.Errorf("an apply that gives the subject access = %v, want ErrIncidentHold", err)
		}
		execRaw(t, db, `UPDATE incidents SET status = 'closed', closed_by = 'usr_x', closed_at = `+ts+` WHERE id = '`+subject+`'`)
		if err := move("start", nil); err != nil {
			t.Fatal(err)
		}
		execRaw(t, db, `UPDATE incidents SET status = 'closed', closed_by = 'usr_x', closed_at = `+ts+` WHERE id = '`+own+`'`)
		execRaw(t, db, `DELETE FROM rule_items WHERE rule_id IN (SELECT id FROM rules WHERE principal_id = 'usr_held_second')`)
		execRaw(t, db, `DELETE FROM rules WHERE principal_id = 'usr_held_second'`)

		openIncidentRow(t, db, domain.IncidentScopeProject, string(f.project), string(orgA))
		// Changes that give nobody access.
		if err := clone("plaincopy", plain); err != nil {
			t.Errorf("cloning an environment that the same people reach: %v", err)
		}
		if _, err := envs.CreateConfirming(ctx, actor, project, "extra", nil, nil); err != nil {
			t.Errorf("creating an environment no rule names: %v", err)
		}
		if _, err := envs.RenameConfirming(ctx, actor, plain, "simple", nil, nil); err != nil {
			t.Errorf("a rename no rule names: %v", err)
		}
		if err := move("elsewhere", nil); err != nil {
			t.Errorf("a move no rule names: %v", err)
		}
		if err := apply(renameEnv("simple", "plain"))(nil); err != nil {
			t.Errorf("an apply that gives nobody access: %v", err)
		}
		for _, c := range []struct {
			name  string
			gains domain.PrincipalID
			do    func() func([]domain.PrincipalID) error
		}{
			{"creating an environment", only, func() func([]domain.PrincipalID) error {
				return func(confirm []domain.PrincipalID) error {
					_, err := envs.CreateConfirming(ctx, actor, project, "born", nil, confirm)
					return err
				}
			}},
			{"creating an environment for a machine", machine, func() func([]domain.PrincipalID) error {
				return func(confirm []domain.PrincipalID) error {
					_, err := envs.CreateConfirming(ctx, actor, project, "robot", nil, confirm)
					return err
				}
			}},
			{"renaming an environment", only, func() func([]domain.PrincipalID) error {
				return func(confirm []domain.PrincipalID) error {
					_, err := envs.RenameConfirming(ctx, actor, plain, "renamed", nil, confirm)
					return err
				}
			}},
			{"cloning an environment", except, func() func([]domain.PrincipalID) error {
				return func([]domain.PrincipalID) error { return clone("gonecopy", gone) }
			}},
			{"deleting an environment", except, func() func([]domain.PrincipalID) error {
				return func(confirm []domain.PrincipalID) error { return envs.DeleteConfirming(ctx, actor, gone, confirm) }
			}},
			{"moving a key", folder, func() func([]domain.PrincipalID) error {
				return func(confirm []domain.PrincipalID) error { return move("moved", confirm) }
			}},
			{"an apply that renames an environment", only, func() func([]domain.PrincipalID) error { return apply(renameEnv("extra", "planned")) }},
			{"an apply that moves a key", folder, func() func([]domain.PrincipalID) error {
				if err := move("elsewhere", nil); err != nil {
					t.Fatal(err)
				}
				return apply(func(b *definitions.Bundle) {
					for i := range b.Keys {
						if b.Keys[i].Name == "BASE_KEY" {
							b.Keys[i].FolderPath = "planmoved"
						}
					}
				})
			}},
		} {
			if c.name == "deleting an environment" {
				// Whoever may read the source by a grant gains nothing from a clone.
				execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_held_except', 'usr_held_except', 'read', 'org_a', '`+string(f.project)+`', '`+string(gone.Env)+`', `+ts+`)`)
				if err := clone("gonecopy2", gone); err != nil {
					t.Errorf("cloning an environment everybody concerned may read: %v", err)
				}
				execRaw(t, db, `DELETE FROM grants WHERE id = 'g_held_except'`)
			}
			do, confirm := c.do(), []domain.PrincipalID{c.gains}
			before := state()
			if err := do(confirm); !errors.Is(err, service.ErrIncidentHold) {
				t.Errorf("%s = %v, want ErrIncidentHold", c.name, err)
				continue
			}
			if after := state(); after != before {
				t.Errorf("%s was refused and changed something:\n%s\n%s", c.name, before, after)
			}
			makeResponder(t, db, alice)
			// A responder passes the hold. The machine widening gate still refuses a new
			// environment whose name gives a machine `read` (#1630).
			var want error
			if c.gains == machine {
				want = service.ErrDisclosureAuthority
			}
			if err := do(confirm); !errors.Is(err, want) {
				t.Errorf("%s by a responder = %v, want %v", c.name, err, want)
			}
			execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id = 'g_resp_usr_alice'`)
			execRaw(t, db, `DELETE FROM grants WHERE id = 'g_resp_usr_alice'`)
		}
	})
}

func TestIncidentHoldsFederationBindings(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newFedRig(t, db)
		shape := oidctest.GitHubActionsShape("acme/app", 4242, 77, "refs/heads/main", "push")
		r.configureIssuer(t, domain.IssuerGitHubActions, []string{shape.DefaultAudience})
		admin := service.LocalPrincipal(identAdmin)
		sa, err := r.ident.CreateServiceAccount(t.Context(), admin, prjScope(), "held-fed", domain.ClassWorkload)
		if err != nil {
			t.Fatal(err)
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		bind := func() error {
			_, err := r.fed.CreateBinding(t.Context(), admin, prjScope(), sa.ID, service.BindingRequest{
				Issuer: r.idp.Issuer(), Subject: shape.Subject, Audience: hikyoAudience, RequiredClaims: pinsOf(t, shape),
			})
			return err
		}
		if err := bind(); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a federation binding = %v, want ErrIncidentHold", err)
		}
		closeIncidentRows(t, db)
		if err := bind(); err != nil {
			t.Fatalf("after the incident closed: %v", err)
		}
	})
}

func TestIncidentHoldsDeveloperCredentials(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := ceremonyFixture(t, db, "held-developer")
		openIncidentRow(t, db, domain.IncidentScopeAccount, string(f.admin.boot.PrincipalID), "org_a")
		_, err := (&service.DeveloperCredentials{DB: db, Auth: f.admin.auth}).Mint(t.Context(), service.Bearer(f.admin.token), envScope(envA1),
			service.MintDeveloperCredentialRequest{Lifetime: time.Hour, ConsentCurrentAndFuture: true})
		if !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a developer credential = %v, want ErrIncidentHold", err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type = 'identity.developer_credential_mint_refused' AND payload LIKE '%"cause":"incident-hold"%'`); n != 1 {
			t.Fatalf("recorded refusals = %d, want 1", n)
		}
		closeIncidentRows(t, db)
		mintDeveloper(t, db, &f, time.Hour, false)
	})
}

func TestIncidentHoldsLeases(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f, _ := fakeRenewalFixture(t, db)
		mint := func() error {
			_, err := f.svc.MintLease(t.Context(), f.actor, f.scope, service.MintLeaseRequest{ProviderID: f.lease.Lease.ProviderID, MaxTTLSeconds: 3600})
			return err
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		if err := mint(); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a new lease = %v, want ErrIncidentHold", err)
		}
		// A lease in use can still be renewed: the hold is no outage switch.
		if _, err := f.svc.RenewLease(t.Context(), f.actor, f.scope, f.lease.Lease.ID, 3600); err != nil {
			t.Fatalf("renewing a lease: %v", err)
		}
		closeIncidentRows(t, db)
		if err := mint(); err != nil {
			t.Fatalf("after the incident closed: %v", err)
		}
	})
}

// A person hears that a lease is held before they reauthenticate for it, and only when they
// could mint one otherwise.
func TestIncidentHoldsALeaseBeforeReauthentication(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f, _ := fakeRenewalFixture(t, db)
		f.svc.Auth = authWithWindow(db)
		person := service.Bearer(seedSessionFactors(t, db, alice, `["password"]`))
		mint := func() error {
			_, err := f.svc.MintLease(t.Context(), person, f.scope, service.MintLeaseRequest{ProviderID: f.lease.Lease.ProviderID, MaxTTLSeconds: 3600})
			return err
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		if err := mint(); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("a lease for somebody without reveal = %v, want not found", err)
		}
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_hold_lease_reveal', 'usr_alice', 'reveal', 'org_a', 'prj_a1', 'env_a1', `+ts+`)`)
		seedOrigins(t, db)
		if err := mint(); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a held lease without reauthentication = %v, want ErrIncidentHold", err)
		}
		closeIncidentRows(t, db)
		if err := mint(); !errors.Is(err, service.ErrReauthRequired) {
			t.Fatalf("a lease without reauthentication after the incident = %v, want ErrReauthRequired", err)
		}
	})
}

// An incident that opens while the provider creates the role holds the lease: nobody gets
// the password, and the worker drops the role.
func TestIncidentOpenedWhileALeaseIsMinted(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f, _ := fakeRenewalFixture(t, db)
		openIncidentOnInsert(t, db, "dynamic_leases")
		got, err := f.svc.MintLease(t.Context(), f.actor, f.scope, service.MintLeaseRequest{ProviderID: f.lease.Lease.ProviderID, MaxTTLSeconds: 3600})
		if !errors.Is(err, service.ErrIncidentHold) || got.Password != "" || got.Username != "" {
			t.Fatalf("a lease minted while an incident opened = %+v, %v; want ErrIncidentHold and nothing else", got.Lease, err)
		}
		state := func() string {
			return queryString(t, db, `SELECT state FROM dynamic_leases WHERE id <> '`+f.lease.Lease.ID+`'`)
		}
		if state() != "revoking" {
			t.Fatalf("the held lease is %s, want revoking", state())
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'dynamic.lease_disclosed'`); n != 1 {
			t.Fatalf("disclosed leases = %d, want only the one before the incident", n)
		}
		if got := settledOutcomes(t, db, "dynamic.lease_transition_outcome"); got != "failure success " {
			t.Fatalf("recorded outcomes = %q, want one success before the incident and one failure", got)
		}
		if worked, err := f.svc.RunLeaseSweep(t.Context(), "worker-hold"); err != nil || !worked {
			t.Fatalf("the sweep = %v, %v; want it to take the held lease", worked, err)
		}
		if state() != "revoked" {
			t.Fatalf("after the sweep the held lease is %s, want revoked", state())
		}
	})
}

func TestIncidentHoldsPKICertificates(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		svc := pkiSvc(t, db, &pkiClock{now: time.Now().UTC().Truncate(time.Second)})
		op := service.LocalPrincipal(root)
		if _, err := svc.CreateIssuer(ctx, op, service.PKIIssuerRequest{Mode: "root", Name: "parent", CommonName: "Parent", TTL: 365 * 24 * time.Hour}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.CreateIssuer(ctx, op, service.PKIIssuerRequest{Mode: "intermediate", Name: "issuing", CommonName: "Child", ParentName: "parent", TTL: 48 * time.Hour}); err != nil {
			t.Fatal(err)
		}
		pkiGrant(t, db, "g_hold_pki", alice, domain.CapIssueCertificate, envA1)
		if _, err := svc.CreateProfile(ctx, op, "web", pkiWebPolicy()); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.BindProfile(ctx, op, "web", string(orgA), string(prjA1), string(envA1)); err != nil {
			t.Fatal(err)
		}
		heldThenAllowed(t, db, alice, func() error {
			csr, _ := pkiCSR(t)
			_, err := svc.IssueCertificate(ctx, service.LocalPrincipal(alice), envScope(envA1), service.CertificateIssueRequest{Profile: "web", CSRPEM: csr, DNSNames: []string{"api.svc.example.com"}, TTL: time.Hour})
			return err
		})
	})
}

// An incident that opens while a certificate is being signed holds a new one, which is
// recorded as failed. A renewal goes through.
func TestIncidentOpenedWhileACertificateIsSigned(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx, clock := t.Context(), &pkiClock{now: time.Now().UTC().Truncate(time.Second)}
		svc, op := pkiSvc(t, db, clock), service.LocalPrincipal(root)
		if _, err := svc.CreateIssuer(ctx, op, service.PKIIssuerRequest{Mode: "root", Name: "issuing", CommonName: "Root", TTL: 365 * 24 * time.Hour}); err != nil {
			t.Fatal(err)
		}
		pkiGrant(t, db, "g_hold_pki", alice, domain.CapIssueCertificate, envA1)
		if _, err := svc.CreateProfile(ctx, op, "web", pkiWebPolicy()); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.BindProfile(ctx, op, "web", string(orgA), string(prjA1), string(envA1)); err != nil {
			t.Fatal(err)
		}
		issue := func() (service.CertificateIssueResult, error) {
			return svc.IssueCertificate(ctx, service.LocalPrincipal(alice), envScope(envA1), service.CertificateIssueRequest{Profile: "web", GenerateKey: true, KeyAlgorithm: "ecdsa-p256", DNSNames: []string{"api.svc.example.com"}, TTL: time.Hour})
		}
		first, err := issue()
		if err != nil {
			t.Fatal(err)
		}
		openIncidentOnInsert(t, db, "pki_certificates")
		if got, err := issue(); !errors.Is(err, service.ErrIncidentHold) || len(got.PrivateKeyPEM) != 0 || got.Certificate.ID != "" {
			t.Fatalf("a certificate signed while an incident opened = %+v, %v; want ErrIncidentHold and nothing else", got.Certificate, err)
		}
		if got := queryStrings(t, db, `SELECT state || ' ' FROM pki_certificates ORDER BY created_at, state`); got != "failed issued " && got != "issued failed " {
			t.Fatalf("certificate states = %q, want the first issued and the second failed", got)
		}
		if got := settledOutcomes(t, db, "pki.certificate_transition_outcome"); got != "failure success " {
			t.Fatalf("recorded outcomes = %q, want one success before the incident and one failure", got)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'pki.certificate_key_disclosed'`); n != 1 {
			t.Fatalf("disclosed keys = %d, want only the one before the incident", n)
		}
		closeIncidentRows(t, db)
		if _, err := svc.RenewCertificate(ctx, service.LocalPrincipal(alice), envScope(envA1), first.Certificate.ID); err != nil {
			t.Fatalf("a renewal while an incident opened: %v", err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM incidents WHERE status = 'open'`); n != 1 {
			t.Fatalf("incidents opened during the renewal = %d, want 1", n)
		}
	})
}

// A certificate that was moved while it was being signed keeps that state. The worker, which
// moves it to unknown, records that itself. A revocation of the issuer does not name it.
func TestIncidentKeepsTheStateACertificateWasMovedTo(t *testing.T) {
	for _, c := range []struct{ state, set, want string }{
		{"unknown", "", ""},
		{"revoked", `, revocation_reason = 'unspecified', revoked_at = ` + ts, "failure revoked "},
	} {
		t.Run(c.state, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				ctx := t.Context()
				svc, op := pkiSvc(t, db, &pkiClock{now: time.Now().UTC().Truncate(time.Second)}), service.LocalPrincipal(root)
				if _, err := svc.CreateIssuer(ctx, op, service.PKIIssuerRequest{Mode: "root", Name: "issuing", CommonName: "Root", TTL: 365 * 24 * time.Hour}); err != nil {
					t.Fatal(err)
				}
				pkiGrant(t, db, "g_hold_pki", alice, domain.CapIssueCertificate, envA1)
				if _, err := svc.CreateProfile(ctx, op, "web", pkiWebPolicy()); err != nil {
					t.Fatal(err)
				}
				if _, err := svc.BindProfile(ctx, op, "web", string(orgA), string(prjA1), string(envA1)); err != nil {
					t.Fatal(err)
				}
				openIncidentOnInsert(t, db, "pki_certificates", `UPDATE pki_certificates SET state = '`+c.state+`'`+c.set+` WHERE id = NEW.id`)
				csr, _ := pkiCSR(t)
				if _, err := svc.IssueCertificate(ctx, service.LocalPrincipal(alice), envScope(envA1), service.CertificateIssueRequest{Profile: "web", CSRPEM: csr, DNSNames: []string{"api.svc.example.com"}, TTL: time.Hour}); !errors.Is(err, service.ErrIncidentHold) {
					t.Fatalf("a certificate signed while an incident opened = %v, want ErrIncidentHold", err)
				}
				if got := queryString(t, db, `SELECT state FROM pki_certificates`); got != c.state {
					t.Fatalf("certificate state = %s, want %s", got, c.state)
				}
				recorded := ""
				for _, s := range []string{"issued", "failed", "unknown", "revoked"} {
					recorded += queryStrings(t, db, `SELECT outcome || ' `+s+` ' FROM audit_tenant_events WHERE type = 'pki.certificate_transition_outcome' AND payload LIKE '%"state":"`+s+`"%'`)
				}
				if recorded != c.want {
					t.Fatalf("recorded outcomes = %q, want %q", recorded, c.want)
				}
			})
		})
	}
}

func TestIncidentHoldsAccessVotes(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		h := newAccessHarness(t, db)
		if _, err := h.access.CreatePolicy(t.Context(), h.session(prjAdmin, true), h.proj, h.policy(nil, custodian)); err != nil {
			t.Fatal(err)
		}
		id := h.request("reveal")
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		if _, err := h.access.Vote(t.Context(), h.session(custodian, false), h.scope, id, "approve"); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("an approval = %v, want ErrIncidentHold", err)
		}
		if h.state(id) != string(store.AccessStateOpen) || h.liveRows(id) != 0 {
			t.Fatalf("a held approval left state %s and %d rows", h.state(id), h.liveRows(id))
		}
		closeIncidentRows(t, db)
		h.approve(id)
		if h.liveRows(id) != 1 {
			t.Fatal("the request could not be approved after the incident closed")
		}
	})
}

func TestIncidentHoldsSCIM(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		s := scimSvc(db)
		ctx := t.Context()
		binding, token := newSCIMBinding(t, db, "hold")
		wire := service.SCIMCredentialActor(token, binding)
		user, err := s.CreateUser(ctx, wire, orgA, binding, service.DesiredUser{Active: true, UserName: "hold@example.test", ExternalID: "hold", SubjectRaw: "hold"})
		if err != nil {
			t.Fatal(err)
		}
		group, err := s.CreateGroup(ctx, wire, orgA, binding, service.DesiredGroup{DisplayName: "Held"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateMapping(ctx, service.LocalPrincipal(orgAdmin), orgA, binding, service.SCIMMappingSpec{GroupID: group.ID, Template: domain.TemplateViewer, ProjectID: string(prjA1)}); err != nil {
			t.Fatal(err)
		}
		principal := principalOf(t, db, accountOf(t, db, user.ID))
		openIncidentRow(t, db, domain.IncidentScopeOrg, string(orgA), string(orgA))
		join := func() error {
			_, err := s.ReplaceGroup(ctx, wire, orgA, binding, group.ID, service.DesiredGroup{DisplayName: "Held", Members: []string{user.ID}})
			return err
		}
		if err := join(); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a push that gives access = %v, want ErrIncidentHold", err)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM scim_group_members`); n != 0 {
			t.Fatalf("the refused push left %d group members", n)
		}
		if _, err := s.MintCredential(ctx, service.LocalPrincipal(orgAdmin), orgA, binding, false, ""); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a provisioning credential = %v, want ErrIncidentHold", err)
		}
		closeIncidentRows(t, db)
		if err := join(); err != nil {
			t.Fatal(err)
		}
		if !held(t, db, principal, domain.CapRead, prjScope()) {
			t.Fatal("the push gave no access after the incident closed")
		}
		// Taking access away works during an incident.
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		off := false
		if _, err := s.PatchUser(ctx, wire, orgA, binding, user.ID, []service.UserPatchCommand{service.UserPatchSetActive{Active: off}}); err != nil {
			t.Fatalf("deactivating during an incident: %v", err)
		}
		if held(t, db, principal, domain.CapRead, prjScope()) {
			t.Fatal("deactivation left the access")
		}
	})
}

func TestIncidentHoldsEmailInvitations(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		rig := newEmailInvitationRig(t, db, true)
		guest := rig.account("usr_guest", "guest@example.test")
		if _, err := rig.send(orgAdmin, "guest@example.test"); err != nil {
			t.Fatal(err)
		}
		token := rig.token(0)
		// Even a responder's invitation is held at acceptance: the guest makes the access.
		makeResponder(t, db, orgAdmin)
		openIncidentRow(t, db, domain.IncidentScopeOrg, string(orgA), string(orgA))
		session := service.Bearer(mintStrongSession(t, db, guest))
		if _, err := rig.svc.Accept(t.Context(), session, token); !errors.Is(err, domain.ErrNotFound) || errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("acceptance during an incident = %v, want the uniform not found", err)
		}
		if rig.refusals("incident-hold") != 1 || rig.rows() != 1 || rig.grantsOf(guest) != 0 {
			t.Fatalf("refusals %d, invitations %d, grants %d; want 1, 1 and 0", rig.refusals("incident-hold"), rig.rows(), rig.grantsOf(guest))
		}
		// A guest who is a responder passes only with a session that could open the incident.
		makeResponder(t, db, guest)
		weak := service.Bearer(seedSessionFactors(t, db, guest, `["password"]`))
		if _, err := rig.svc.Accept(t.Context(), weak, token); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("acceptance by a responder with a password only = %v, want not found", err)
		}
		if n := rig.refusals("incident-hold"); n != 2 {
			t.Fatalf("recorded holds = %d, want 2", n)
		}
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id = 'g_resp_usr_guest'`)
		execRaw(t, db, `DELETE FROM grants WHERE id = 'g_resp_usr_guest'`)
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id = 'g_resp_usr_orgadmin'`)
		execRaw(t, db, `DELETE FROM grants WHERE id = 'g_resp_usr_orgadmin'`)
		if _, err := rig.send(orgAdmin, "other@example.test"); !errors.Is(err, service.ErrIncidentHold) {
			t.Fatalf("a new invitation = %v, want ErrIncidentHold", err)
		}
		if rig.rows() != 1 {
			t.Fatalf("a refused invitation left a row: %d rows, want 1", rig.rows())
		}
		closeIncidentRows(t, db)
		if _, err := rig.svc.Accept(t.Context(), session, token); err != nil {
			t.Fatalf("the invitation after the incident closed: %v", err)
		}
	})
}

// Previewing an invitation gives the answer that accepting it would give, with and
// without an open incident.
func TestIncidentInvitationPreviewAnswersAsAccept(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		rig := newEmailInvitationRig(t, db, true)
		guest := rig.account("usr_guest", "guest@example.test")
		if _, err := rig.send(orgAdmin, "guest@example.test"); err != nil {
			t.Fatal(err)
		}
		token := rig.token(0)
		strong := service.Bearer(mintStrongSession(t, db, guest))
		offered := func(what string, actor service.Actor) {
			t.Helper()
			if offer, err := rig.svc.Preview(t.Context(), actor, token); err != nil || offer.Org != orgA {
				t.Fatalf("%s: preview = %+v, %v; want the offer", what, offer, err)
			}
		}
		// Both refuse with the same error, and the trail names the step of each.
		refused := func(what string, actor service.Actor) {
			t.Helper()
			before := rig.refusals("incident-hold")
			offer, previewed := rig.svc.Preview(t.Context(), actor, token)
			_, accepted := rig.svc.Accept(t.Context(), actor, token)
			uniform := func(err error) bool {
				return errors.Is(err, domain.ErrNotFound) && err.Error() == domain.ErrNotFound.Error()
			}
			if !uniform(previewed) || !uniform(accepted) || offer != (service.EmailInvitationOffer{}) {
				t.Fatalf("%s: preview = %+v, %v and accept = %v; want the uniform not found for both", what, offer, previewed, accepted)
			}
			if n := rig.refusals("incident-hold") - before; n != 2 || rig.rows() != 1 {
				t.Fatalf("%s: %d recorded holds and %d invitations, want 2 and 1", what, n, rig.rows())
			}
		}

		offered("no incident", strong)
		openIncidentRow(t, db, domain.IncidentScopeOrg, string(orgB), string(orgB))
		offered("another org's incident", strong)
		for _, in := range []struct {
			kind  domain.IncidentScopeKind
			scope string
		}{{domain.IncidentScopeOrg, string(orgA)}, {domain.IncidentScopeProject, string(prjA1)}, {domain.IncidentScopeAccount, string(guest)}} {
			openIncidentRow(t, db, in.kind, in.scope, string(orgA))
			refused(string(in.kind)+" incident", strong)
			closeIncidentRows(t, db)
			offered("after the "+string(in.kind)+" incident", strong)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type = 'member.email_invitation_refused' AND payload LIKE '%"cause":"incident-hold"%' AND payload LIKE '%"step":"preview"%'`); n != 3 {
			t.Fatalf("holds recorded for a preview = %d, want 3", n)
		}

		// A responder passes, with a session that could open the incident.
		openIncidentRow(t, db, domain.IncidentScopeOrg, string(orgA), string(orgA))
		makeResponder(t, db, guest)
		offered("a responder", strong)
		refused("a responder with a password only", service.Bearer(seedSessionFactors(t, db, guest, `["password"]`)))
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id = 'g_resp_usr_guest'`)
		execRaw(t, db, `DELETE FROM grants WHERE id = 'g_resp_usr_guest'`)

		// Only a grant the guest does not have yet is held.
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_guest_read', 'usr_guest', 'read', 'org_a', `+ts+`)`)
		seedOrigins(t, db)
		execRaw(t, db, `UPDATE org_email_invitations SET template = 'editor'`)
		refused("a template that adds to what the guest has", strong)
		execRaw(t, db, `UPDATE org_email_invitations SET template = 'viewer'`)
		offered("a template the guest has already", strong)
		if _, err := rig.svc.Accept(t.Context(), strong, token); err != nil {
			t.Fatalf("accepting what the guest has already, during an incident: %v", err)
		}
	})
}

// ---- the list is checked again before the incident continues ---------------

func TestIncidentResumeStopsWhenSomethingNewAppeared(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		id := w.openAccount(t, incResponder).Incident.ID
		owner := newFakeOwner()
		w.withOwner(owner)
		insertDeveloperCredential(t, db, "devc_new", "devp_new", string(incTarget), "org_a", "prj_a1", "env_a1", "2099-01-01T00:00:00.000000Z")

		if _, err := w.svc.Resume(t.Context(), w.as(incResponder), id, "", nil); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("resume over a new credential = %v, want a conflict", err)
		}
		if owner.actions != 0 || w.events(t, "incident.item_intent", id) != 0 {
			t.Fatalf("the stopped resume ran %d items", owner.actions)
		}
		const key = "developer_credential.revoke|developer_credential|devc_new"
		if got := w.itemMap(t, incResponder, id)[key]; got != "pending/" {
			t.Fatalf("the new credential's item = %q, want pending", got)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type = 'incident.opened' AND correlation_id = '`+id+`' AND payload LIKE '%"added":1%'`); n != 1 {
			t.Fatalf("events naming one added item = %d, want 1", n)
		}

		if _, err := w.svc.Resume(t.Context(), w.as(incResponder), id, "", nil); err != nil {
			t.Fatalf("resume of the list that now names it: %v", err)
		}
		if got := w.itemMap(t, incResponder, id)[key]; got != "done/" {
			t.Fatalf("the new credential's item = %q, want done", got)
		}
	})
}

// A suspected account must not hold off its own containment by signing in or
// enrolling a passkey between two attempts.
func TestIncidentResumeIsNotHeldOffBySigningIn(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		id := w.openAccount(t, incResponder).Incident.ID
		mintStrongSession(t, db, incTarget)
		if _, err := w.svc.Resume(t.Context(), w.as(incResponder), id, "", nil); err != nil {
			t.Fatalf("resume after the account signed in again: %v", err)
		}
		if got := w.containmentState(t, incTarget); got != "contained" {
			t.Fatalf("the account is %q, want contained", got)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM sessions WHERE principal_id = '`+string(incTarget)+`'`); n != 0 {
			t.Fatalf("%d sessions survived the containment", n)
		}
		// The new session is in the ledger, for the next resume to confirm.
		open := 0
		for key, state := range w.itemMap(t, incResponder, id) {
			if strings.HasPrefix(key, "session.revoke|session|") && state == "pending/" {
				open++
			}
		}
		if open != 1 {
			t.Fatalf("open session items = %d, want the new one", open)
		}
	})
}

// The clean manager a responder adds while an org incident is open must not be
// contained by the next resume.
func TestIncidentResumeLeavesAPersonAddedByAResponder(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		id := w.openOrg(t, incResponder)
		execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, created_at) VALUES ('acc_clean', 'usr_grantee', 'clean', 'Clean', `+ts+`)`)
		if _, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(incResponder), service.GrantSpec{Target: grantee, Capability: domain.CapManageMembers, Scope: orgAScope}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.svc.Resume(t.Context(), w.as(incResponder), id, "", nil); err != nil {
			t.Fatal(err)
		}
		for key := range w.itemMap(t, incResponder, id) {
			if strings.HasSuffix(key, "|"+string(grantee)) {
				t.Fatalf("the ledger lists the person a responder just added: %s", key)
			}
		}
		if _, err := w.svc.Resume(t.Context(), w.as(incResponder), id, "", nil); err != nil {
			t.Fatal(err)
		}
		if got := w.containmentState(t, grantee); got == "contained" {
			t.Fatal("a resume contained the person a responder just added")
		}
	})
}

// Responders need replacements, so a resume must not revoke the one they made. Only
// somebody who was a responder before the incident opened gets that, and only while
// they still are one.
func TestIncidentResumeKeepsAReplacementMadeByAResponder(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		target := service.IncidentTarget{Kind: domain.IncidentScopeProject, Scope: prjScope()}
		opened, err := w.svc.Open(t.Context(), w.as(incResponder), target)
		if err != nil {
			t.Fatal(err)
		}
		id := opened.Incident.ID
		// Someone who becomes a responder during the incident, with every right to mint.
		late := orgAdmin
		makeResponder(t, db, late)
		execRaw(t, db, `UPDATE grants SET created_at = '2098-01-01T00:00:00.000000Z' WHERE id = 'g_resp_`+string(late)+`'`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_late_mi', '`+string(late)+`', 'manage-identities', 'org_a', `+ts+`)`)
		seedOrigins(t, db)
		mint := func(maker domain.PrincipalID) string {
			minted, err := identitySvc(db).MintCredential(t.Context(), w.as(maker), prjScope(), "sa_it", service.MintRequest{})
			if err != nil {
				t.Fatalf("mint by %s: %v", maker, err)
			}
			return minted.Credential.ID
		}
		state := func(owner, credential string) string {
			return w.itemMap(t, incResponder, id)[owner+"|machine_credential|"+credential]
		}
		live := func(credential string) bool {
			return queryInt(t, db, `SELECT COUNT(*) FROM machine_credentials WHERE id = '`+credential+`' AND revoked_at IS NULL`) == 1
		}

		// One the responder made before the opening is no replacement.
		execRaw(t, db, `UPDATE incidents SET opened_at = '2098-01-01T00:00:00.000000Z' WHERE id = '`+id+`'`)
		early := mint(incResponder)
		if _, err := w.svc.Resume(t.Context(), w.as(incResponder), id, "", nil); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("a credential from before the opening = %v, want a stop", err)
		}
		w.resume(t, incResponder, id)
		if live(early) {
			t.Fatal("a credential from before the opening survived")
		}
		execRaw(t, db, `UPDATE incidents SET opened_at = '2026-01-02T00:00:00.000000Z' WHERE id = '`+id+`'`)

		replacement := mint(incResponder)
		w.resume(t, incResponder, id) // does not stop
		if !live(replacement) || state("consumer.adopt", replacement) != "unknown/owner_unconfirmed" || state("machine_credential.revoke", replacement) != "" {
			t.Fatalf("the replacement: live %v, adoption item %q, revoke item %q", live(replacement), state("consumer.adopt", replacement), state("machine_credential.revoke", replacement))
		}
		w.resume(t, incResponder, id)
		if !live(replacement) {
			t.Fatal("a later resume revoked the replacement")
		}
		if _, err := w.svc.Open(t.Context(), w.as(incResponder), target); err != nil {
			t.Fatal(err)
		}
		if got := state("machine_credential.revoke", replacement); got != "" {
			t.Fatalf("opening the scope again lists the replacement to revoke: %q", got)
		}
		if err := w.svc.Attest(t.Context(), w.as(incResponder), id, w.itemID(t, id, replacement)); err != nil {
			t.Fatalf("attesting the replacement: %v", err)
		}

		foreign := mint(late)
		if _, err := w.svc.Resume(t.Context(), w.as(incResponder), id, "", nil); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("a credential by somebody who became a responder later = %v, want a stop", err)
		}
		w.resume(t, incResponder, id)
		if live(foreign) {
			t.Fatal("the credential of a later responder survived")
		}

		// One revoked by hand settles by itself.
		unknown := mint(incResponder)
		w.resume(t, incResponder, id)
		if err := identitySvc(db).RevokeCredential(t.Context(), w.as(incResponder), prjScope(), "sa_it", unknown); err != nil {
			t.Fatal(err)
		}
		w.resume(t, incResponder, id)
		if got := state("consumer.adopt", unknown); got != "done/" {
			t.Fatalf("the item of a replacement revoked by hand = %q, want done", got)
		}

		// A responder who may not revoke there does not leave the item blocked, which
		// nobody could attest.
		last := mint(incResponder)
		w.resume(t, incLimited, id) // lists it
		w.resume(t, incLimited, id) // asks its owner
		if got := state("consumer.adopt", last); got != "unknown/owner_unconfirmed" {
			t.Fatalf("a replacement after a resume by a limited responder = %q", got)
		}
		// One made after the last listing is seen before the incident ends.
		unseen := mint(incResponder)
		if _, err := w.svc.Close(t.Context(), w.as(incResponder), id, true); !errors.Is(err, domain.ErrConflict) || state("consumer.adopt", unseen) == "" {
			t.Fatalf("closing over an unseen replacement = %v, item %q; want a refusal that lists it", err, state("consumer.adopt", unseen))
		}

		// The maker of the attested one was the attacker. Their account has been
		// contained, reset and released since, and that incident is closed: closing
		// this one must still not leave the credential behind.
		openIncidentRow(t, db, domain.IncidentScopeAccount, string(incResponder), "org_a")
		execRaw(t, db, `UPDATE incidents SET status = 'closed', closed_by = 'usr_x', closed_at = '2098-06-01T00:00:00.000000Z' WHERE scope_kind = 'account'`)
		if _, err := w.svc.Close(t.Context(), w.as(incLimited), id, true); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("closing over the replacement of a suspected maker = %v, want a refusal", err)
		}
		found := false
		page, err := w.svc.Items(t.Context(), w.as(incLimited), id, "", 500, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range page {
			found = found || it.OwnerFunction == domain.OwnerMachineCredential && it.ObjectID == replacement
		}
		if !found {
			t.Fatal("the replacement of a suspected maker is not listed to revoke")
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM incidents WHERE id = '`+id+`' AND status = 'open'`); n != 1 {
			t.Fatal("the refused close ended the incident")
		}
	})
}

// replacementWorld opens a project incident on the second day of the year, so the
// responders, seeded on the first, were responders before it.
func replacementWorld(t *testing.T, db *store.DB) (w *incidentWorld, id string, mint func(domain.PrincipalID) string, state func(owner, credential string) string) {
	t.Helper()
	w = newIncidentWorld(t, db)
	w.realOwners()
	opened, err := w.svc.Open(t.Context(), w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeProject, Scope: prjScope()})
	if err != nil {
		t.Fatal(err)
	}
	id = opened.Incident.ID
	execRaw(t, db, `UPDATE incidents SET opened_at = '2026-01-02T00:00:00.000000Z' WHERE id = '`+id+`'`)
	mint = func(maker domain.PrincipalID) string {
		t.Helper()
		minted, err := identitySvc(db).MintCredential(t.Context(), w.as(maker), prjScope(), "sa_it", service.MintRequest{})
		if err != nil {
			t.Fatalf("mint by %s: %v", maker, err)
		}
		return minted.Credential.ID
	}
	state = func(owner, credential string) string {
		t.Helper()
		return w.itemMap(t, incLimited, id)[owner+"|machine_credential|"+credential]
	}
	return w, id, mint, state
}

// A replacement is one only while nothing makes its maker doubtful. An incident that
// ended before the credential was made does not; one still open then does, also when
// it released the maker before that.
func TestIncidentReplacementMaker(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w, id, mint, state := replacementWorld(t, db)
		list := func() {
			t.Helper()
			if _, err := w.svc.Open(t.Context(), w.as(incLimited), service.IncidentTarget{Kind: domain.IncidentScopeProject, Scope: prjScope()}); err != nil {
				t.Fatal(err)
			}
		}
		verdict := func(name, credential string, trusted bool) {
			t.Helper()
			adopt, revoke := state("consumer.adopt", credential), state("machine_credential.revoke", credential)
			if trusted != (adopt != "" && revoke == "") || trusted == (adopt == "" && revoke != "") {
				t.Errorf("%s: adoption item %q, revoke item %q; trusted should be %v", name, adopt, revoke, trusted)
			}
			// A service account holds only a few live credentials.
			execRaw(t, db, `UPDATE machine_credentials SET revoked_at = `+ts+` WHERE id = '`+credential+`'`)
		}
		checkBy := func(name string, maker domain.PrincipalID, trusted bool) {
			t.Helper()
			credential := mint(maker)
			list()
			verdict(name, credential, trusted)
		}
		check := func(name string, trusted bool) {
			t.Helper()
			checkBy(name, incResponder, trusted)
		}
		closed := func(incident, at string) {
			t.Helper()
			execRaw(t, db, `UPDATE incidents SET status = 'closed', closed_by = 'usr_x', closed_at = `+at+` WHERE id = '`+incident+`'`)
		}
		check("no other incident", true)

		account := openIncidentRow(t, db, domain.IncidentScopeAccount, string(incResponder), "org_a")
		closed(account, ts)
		check("an account incident that ended before", true)
		openIncidentRow(t, db, domain.IncidentScopeAccount, string(incTarget), "org_a")
		check("an open account incident on somebody else", true)

		// One maker, one listing: made before and after an incident on them ended.
		before := mint(incResponder)
		ended := openIncidentRow(t, db, domain.IncidentScopeAccount, string(incResponder), "org_a")
		closed(ended, "'"+time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")+"'")
		time.Sleep(time.Millisecond) // the clock moves past the end of that incident
		after := mint(incResponder)
		list()
		verdict("made before an account incident ended", before, false)
		verdict("made after it ended", after, true)
		third := mint(incResponder)
		execRaw(t, db, `UPDATE incidents SET closed_at = (SELECT created_at FROM machine_credentials WHERE id = '`+third+`') WHERE id = '`+ended+`'`)
		list()
		verdict("made at the moment an account incident ended", third, false)
		closed(ended, ts)

		// Suspected only after making it.
		replacement := mint(incResponder)
		later := openIncidentRow(t, db, domain.IncidentScopeAccount, string(incResponder), "org_a")
		execRaw(t, db, `UPDATE incidents SET opened_at = '2098-01-01T00:00:00.000000Z' WHERE id = '`+later+`'`)
		list()
		verdict("made before an account incident opened", replacement, false)
		closed(later, ts)

		// Which grants make a responder: one for this org or the whole instance.
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_rep_1', '`+string(incInstance)+`', 'manage-identities', 'org_a', `+ts+`), ('g_rep_2', '`+string(incOrgB)+`', 'manage-identities', 'org_a', `+ts+`), ('g_rep_3', '`+string(incOrgB)+`', 'credential-reset', 'org_a', '2026-01-03T00:00:00.000000Z')`)
		seedOrigins(t, db)
		checkBy("a responder of the whole instance", incInstance, true)
		checkBy("a responder of another org who became one here later", incOrgB, false)

		org := openIncidentRow(t, db, domain.IncidentScopeOrg, string(orgA), string(orgA))
		item := func(suffix, person, outcome string) {
			execRaw(t, db, `INSERT INTO incident_items (id, incident_id, owner_function, object_kind, object_id, scope, outcome, reason, row_version, created_at, updated_at) VALUES ('itm_`+suffix+`', '`+org+`', 'account.contain', 'account', '`+person+`', '', '`+outcome+`', '', 1, `+ts+`, `+ts+`)`)
		}
		item("other", string(incTarget), "done")
		item("maker", string(incResponder), "pending")
		check("an open org incident that contained somebody else", true)
		execRaw(t, db, `UPDATE incident_items SET outcome = 'done' WHERE id = 'itm_maker'`)
		check("contained and released by an org incident still open", false)
		closed(org, ts)
		check("contained by an org incident that ended before", true)
		elsewhere := openIncidentRow(t, db, domain.IncidentScopeOrg, string(orgB), string(orgB))
		execRaw(t, db, `UPDATE incident_items SET incident_id = '`+elsewhere+`' WHERE id = 'itm_maker'`)
		check("contained by another org's open incident", false)
		closed(elsewhere, ts)
		mine := mint(incResponder) // the subject of an account incident makes nothing after it opens
		everywhere := openIncidentRow(t, db, domain.IncidentScopeAccount, string(incResponder), "")
		list()
		verdict("the maker is under an account incident that no org owns", mine, false)
		closed(everywhere, ts)

		execRaw(t, db, `UPDATE incidents SET opened_at = `+ts+` WHERE id = '`+id+`'`)
		check("became a responder at the moment of the opening", false)
	})
}

// A credential the ledger already lists to revoke stays that and gets no second item
// that says the opposite.
func TestIncidentReplacementListedToRevokeStaysSo(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w, id, mint, state := replacementWorld(t, db)
		credential := mint(incResponder)
		restrictPrincipal(t, db, incResponder)
		if _, err := w.svc.Close(t.Context(), w.as(incLimited), id, true); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("closing over the credential of a restricted maker = %v, want a refusal", err)
		}
		execRaw(t, db, `UPDATE principals SET privacy_state = 'active' WHERE id = '`+string(incResponder)+`'`)
		if _, err := w.svc.Close(t.Context(), w.as(incLimited), id, true); err != nil {
			t.Fatalf("closing again: %v", err)
		}
		if adopt, revoke := state("consumer.adopt", credential), state("machine_credential.revoke", credential); adopt != "" || revoke == "" {
			t.Fatalf("adoption item %q, revoke item %q; want the revoke item only", adopt, revoke)
		}
	})
}

// What changes after Close listed the scope and before it closes still counts.
func TestIncidentCloseListsAgainAsItCloses(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w, id, mint, state := replacementWorld(t, db)
		closeAfter := func(change func()) {
			t.Helper()
			w.svc.AfterSnapshot = change
			defer func() { w.svc.AfterSnapshot = nil }()
			if _, err := w.svc.Close(t.Context(), w.as(incLimited), id, true); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("close = %v, want a refusal", err)
			}
		}
		var credential string
		closeAfter(func() { credential = mint(incResponder) })
		if state("consumer.adopt", credential) == "" {
			t.Fatal("the credential made during the close is not listed")
		}
		if err := w.svc.Attest(t.Context(), w.as(incLimited), id, w.itemID(t, id, credential)); err != nil {
			t.Fatal(err)
		}
		unlisted := mint(incResponder)
		closeAfter(func() { openIncidentRow(t, db, domain.IncidentScopeAccount, string(incResponder), "org_a") })
		if adopt, revoke := state("consumer.adopt", unlisted), state("machine_credential.revoke", unlisted); adopt != "" || revoke == "" {
			t.Fatalf("listed when the maker was already suspected: adoption item %q, revoke item %q; want the revoke item only", adopt, revoke)
		}
		if state("machine_credential.revoke", credential) == "" {
			t.Fatal("the credential of a maker suspected during the close is not listed to revoke")
		}
		if _, err := w.svc.Close(t.Context(), w.as(incLimited), id, true); err != nil {
			t.Fatalf("closing with nothing new: %v", err)
		}
	})
}

// A source that has grown past what the ledger lists keeps the incident open. A new
// object that people make without a responder does not.
func TestIncidentCloseStopsForACutListingOnly(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w, id, _, _ := replacementWorld(t, db)
		execRaw(t, db, `INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_it2', 'machine', 'workload', `+ts+`)`)
		execRaw(t, db, `INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by) VALUES ('sa_it2', 'mch_it2', 'org_a', 'prj_a1', 'it-sa2', 'workload', `+ts+`, 'usr_itarget')`)
		w.svc.MaxLookups = 1
		if _, err := w.svc.Close(t.Context(), w.as(incLimited), id, true); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("closing over a cut listing = %v, want a refusal", err)
		}
		if got := w.itemMap(t, incLimited, id)["machine_credential.revoke|enumeration|prj_a1"]; got != "unknown/enumeration_truncated" {
			t.Fatalf("the marker of the cut listing = %q", got)
		}

		w.svc.MaxLookups = 0
		account := w.openAccount(t, incResponder).Incident.ID
		execRaw(t, db, `INSERT INTO sessions (id, principal_id, verifier, artifact, session_generation, credential_epoch, auth_method, factors, authenticated_at, created_at, last_seen_at, idle_expires_at, absolute_expires_at, source_ip, user_agent) `+
			`VALUES ('ses_again', 'usr_itarget', `+blobLit(db, []byte("verifier-again"))+`, 'cli', 1, 0, 'local', '[]', `+ts+`, `+ts+`, `+ts+`, '2099-01-01T00:00:00.000000Z', '2099-01-01T00:00:00.000000Z', '', '')`)
		before := len(w.itemMap(t, incResponder, account))
		if _, err := w.svc.Close(t.Context(), w.as(incResponder), account, true); err != nil {
			t.Fatalf("closing after the person signed in again: %v", err)
		}
		if after := len(w.itemMap(t, incResponder, account)); after != before {
			t.Fatalf("the close took the ledger from %d to %d items", before, after)
		}

		// In an org incident the cut stops the close, and so does what a tenant reader finds.
		makeResponder(t, db, orgAdmin)
		makeResponder(t, db, root) // creates the SCIM binding
		org := w.openOrg(t, incResponder)
		newSCIMBinding(t, db, "idp-during")
		refused := func(what, marker string) {
			t.Helper()
			if _, err := w.svc.Close(t.Context(), w.as(incResponder), org, true); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("closing over %s = %v, want a refusal", what, err)
			}
			n := 0
			for key := range w.itemMap(t, incResponder, org) {
				if strings.HasPrefix(key, marker) {
					n++
				}
			}
			if n != 1 {
				t.Fatalf("%s: %d items %s, want 1", what, n, marker)
			}
		}
		refused("a new SCIM credential", "scim_credential.revoke|scim_credential|")
		w.svc.MaxLookups = 8
		refused("a cut listing", "account.contain|enumeration|org_a")
	})
}

// When only one member's rotations were not all read, the ledger has a marker for that
// member and none for the org. Nothing new then stops a close. After a complete opening
// the same cut does, and names nobody.
func TestIncidentCloseWhenOnlyOneMemberWasCut(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		// Everybody is a member the incident selects, the last one listed included.
		execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, created_at) SELECT 'acc_cut_' || id, id, 'cut-' || id, 'Member', `+ts+` FROM principals WHERE kind = 'human' AND id NOT IN (SELECT principal_id FROM accounts)`)
		markers := func(id string) (member, org int) {
			for key := range w.itemMap(t, incResponder, id) {
				switch {
				case key == "rotation.halt|enumeration|org_a" || key == "account.contain|enumeration|org_a":
					org++
				case strings.HasPrefix(key, "rotation.halt|enumeration|"):
					member++
				}
			}
			return member, org
		}
		cuts := 0
		for budget := 50; budget < 85; budget++ {
			w.svc.MaxLookups = budget
			id := w.openOrg(t, incResponder)
			member, org := markers(id)
			if _, err := w.svc.Close(t.Context(), w.as(incResponder), id, true); err != nil {
				t.Fatalf("budget %d: closing with nothing new: %v", budget, err)
			}
			if member == 0 || org != 0 {
				continue
			}
			cuts++
			w.svc.MaxLookups = 0
			id = w.openOrg(t, incResponder)
			w.svc.MaxLookups = budget
			if _, err := w.svc.Close(t.Context(), w.as(incResponder), id, true); !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("budget %d: closing over a new cut = %v, want a refusal", budget, err)
			}
			if member, org := markers(id); member != 0 || org != 1 {
				t.Fatalf("budget %d: %d markers of a member and %d of the org, want only one of the org", budget, member, org)
			}
			if _, err := w.svc.Close(t.Context(), w.as(incResponder), id, true); err != nil {
				t.Fatalf("budget %d: closing again: %v", budget, err)
			}
		}
		if cuts == 0 {
			t.Fatal("no budget cut only one member; the fixture no longer reaches this case")
		}
	})
}

// A federation binding is a replacement like a machine credential.
func TestIncidentReplacementFederationBinding(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w, _, _, state := replacementWorld(t, db)
		r := newFedRig(t, db)
		shape := oidctest.GitHubActionsShape("acme/app", 4242, 77, "refs/heads/main", "push")
		r.configureIssuer(t, domain.IssuerGitHubActions, []string{shape.DefaultAudience})
		bound, err := r.fed.CreateBinding(t.Context(), w.as(incResponder), prjScope(), "sa_it", service.BindingRequest{
			Issuer: r.idp.Issuer(), Subject: shape.Subject, Audience: hikyoAudience, RequiredClaims: pinsOf(t, shape),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.svc.Open(t.Context(), w.as(incLimited), service.IncidentTarget{Kind: domain.IncidentScopeProject, Scope: prjScope()}); err != nil {
			t.Fatal(err)
		}
		if adopt, revoke := state("consumer.adopt", bound.CredentialID), state("machine_credential.revoke", bound.CredentialID); adopt == "" || revoke != "" {
			t.Fatalf("adoption item %q, revoke item %q; want the adoption item only", adopt, revoke)
		}
	})
}

// A listing that is cut names the people it did not reach. Somebody a responder added
// since the opening is not among them. The opening was cut too here, so the ledger
// already has the org's markers and the close goes through.
func TestIncidentCloseLeavesAPersonAddedByAResponderWhenTheListingIsCut(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		w.realOwners()
		w.svc.MaxLookups = 8
		id := w.openOrg(t, incResponder)
		execRaw(t, db, `INSERT INTO accounts (id, principal_id, username, display_name, created_at) VALUES ('acc_clean', 'usr_grantee', 'clean', 'Clean', `+ts+`)`)
		if _, err := grantSvc(db).Create(t.Context(), service.LocalPrincipal(incResponder), service.GrantSpec{Target: grantee, Capability: domain.CapManageMembers, Scope: orgAScope}); err != nil {
			t.Fatal(err)
		}
		w.svc.MaxLookups = 40 // enough to check who the rest are
		if _, err := w.svc.Close(t.Context(), w.as(incResponder), id, true); err != nil {
			t.Fatalf("closing after a responder added somebody: %v", err)
		}
		for key := range w.itemMap(t, incResponder, id) {
			if strings.HasSuffix(key, "|"+string(grantee)) {
				t.Fatalf("the ledger lists the person a responder just added: %s", key)
			}
		}
	})
}

// An account that joined another org since needs more authority than the owning
// org's, so a resume by that org's responder does not list it again.
func TestIncidentResumeDoesNotListAnAccountThatReachedFurther(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		id := w.openAccount(t, incResponder).Incident.ID
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_further', '`+string(incTarget)+`', 'read', 'org_b', `+ts+`)`)
		seedOrigins(t, db)
		insertDeveloperCredential(t, db, "devc_further", "devp_further", string(incTarget), "org_b", "prj_b1", "env_b1", "2099-01-01T00:00:00.000000Z")
		before := len(w.itemMap(t, incResponder, id))
		if _, err := w.svc.Resume(t.Context(), w.as(incResponder), id, "", nil); err != nil {
			t.Fatal(err)
		}
		if after := len(w.itemMap(t, incResponder, id)); after != before {
			t.Fatalf("the ledger went from %d to %d items", before, after)
		}
	})
}

// A responder who may not read one source still resumes: the ledger keeps what
// it has there and gains no marker.
func TestIncidentResumeByAResponderWhoReadsLess(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		w := newIncidentWorld(t, db)
		v, err := w.svc.Open(t.Context(), w.as(incResponder), service.IncidentTarget{Kind: domain.IncidentScopeProject, Scope: domain.Scope{Org: orgA, Project: prjA1}})
		if err != nil {
			t.Fatal(err)
		}
		before := len(w.itemMap(t, incResponder, v.Incident.ID))
		if _, err := w.svc.Resume(t.Context(), w.as(incLimited), v.Incident.ID, "", nil); err != nil {
			t.Fatalf("resume by the limited responder: %v", err)
		}
		if after := len(w.itemMap(t, incResponder, v.Incident.ID)); after != before {
			t.Fatalf("the ledger went from %d to %d items", before, after)
		}
	})
}

// A change that an incident holds is refused before the reauthentication: nobody is
// sent to prove themselves for a change that is refused anyway.
func TestIncidentHoldComesBeforeReauthentication(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		r := newFedRig(t, db)
		shape := oidctest.GitHubActionsShape("acme/app", 4242, 77, "refs/heads/main", "push")
		r.configureIssuer(t, domain.IssuerGitHubActions, []string{shape.DefaultAudience})
		caller := service.LocalPrincipal(identRevatr) // may do all of it, and holds no window
		accounts := map[string]service.ServiceAccountView{}
		for _, name := range []string{"reaching", "new"} {
			sa, err := r.ident.CreateServiceAccount(t.Context(), service.LocalPrincipal(identAdmin), prjScope(), name, domain.ClassWorkload)
			if err != nil {
				t.Fatal(err)
			}
			accounts[name] = sa
		}
		reaching, fresh := accounts["reaching"], accounts["new"]
		seedMachineReveal(t, db, "g_first_read", reaching.Principal, domain.CapRead, envA1)
		seedMachineReveal(t, db, "g_first_reveal", reaching.Principal, domain.CapReveal, envA1)
		rules := &service.Rules{DB: db, Auth: authWithWindow(db)}
		rule := service.RuleSpec{Target: fresh.Principal, Capability: domain.CapRead, Org: orgA, Where: domain.Where{
			Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, Envs: map[domain.ProjectID][]domain.EnvID{prjA1: {envA1}}, KeyMode: domain.AxisAll}}
		writes := []struct {
			name  string
			write func() error
		}{
			{"grant", func() error {
				_, err := grantSvcWithAuth(db).Create(t.Context(), caller, service.GrantSpec{Target: fresh.Principal, Capability: domain.CapRead, Scope: envScope(envA1)})
				return err
			}},
			{"rule", func() error {
				_, err := rules.Create(t.Context(), caller, rule)
				return err
			}},
			{"rule replacement", func() error {
				_, err := rules.Replace(t.Context(), caller, service.ReplaceRulesSpec{Org: orgA, Target: fresh.Principal, Create: []service.RuleSpec{rule}})
				return err
			}},
			{"token", func() error {
				_, err := r.ident.MintCredential(t.Context(), caller, prjScope(), reaching.ID, service.MintRequest{})
				return err
			}},
			{"federation binding", func() error {
				_, err := r.fed.CreateBinding(t.Context(), caller, prjScope(), reaching.ID, service.BindingRequest{
					Issuer: r.idp.Issuer(), Subject: shape.Subject, Audience: hikyoAudience, RequiredClaims: pinsOf(t, shape),
				})
				return err
			}},
		}
		for _, w := range writes {
			if err := w.write(); !errors.Is(err, service.ErrReauthRequired) {
				t.Errorf("%s without an incident = %v, want ErrReauthRequired", w.name, err)
			}
		}
		openIncidentRow(t, db, domain.IncidentScopeProject, string(prjA1), string(orgA))
		for _, w := range writes {
			if err := w.write(); !errors.Is(err, service.ErrIncidentHold) {
				t.Errorf("%s under an incident = %v, want ErrIncidentHold", w.name, err)
			}
		}
	})
}
