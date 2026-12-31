package isolation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// Member access rules (member-access-rules ADR), stage A. Every test here is
// built to discriminate fail-closed from fail-open: each denial has a
// positive control proving the same call succeeds for someone who should
// reach it, so a denial for the wrong reason cannot pass.

const (
	carol = domain.PrincipalID("usr_carol")
	dave  = domain.PrincipalID("usr_dave")
	erin  = domain.PrincipalID("usr_erin")
	frank = domain.PrincipalID("usr_frank")
	gina  = domain.PrincipalID("usr_gina")
	hank  = domain.PrincipalID("usr_hank")
	ivan  = domain.PrincipalID("usr_ivan")
)

type rulesFixture struct {
	rules    *service.Rules
	keys     *service.Keys
	values   *service.Values
	dbKeyID  string
	strKeyID string
}

func seedRulesFixture(t *testing.T, db *store.DB) rulesFixture {
	t.Helper()
	for _, p := range []domain.PrincipalID{carol, dave, erin, frank, gina, hank, ivan} {
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+string(p)+"', 'human', "+ts+")")
	}
	f := rulesFixture{rules: &service.Rules{DB: db}, keys: keySvc(t, db), values: valueSvc(t, db)}
	project := scopeProject(orgA, prjA1)
	for _, k := range []struct {
		name, folder string
		id           *string
	}{{"DB_PASSWORD", "db", &f.dbKeyID}, {"STRIPE_KEY", "stripe", &f.strKeyID}} {
		key, err := f.keys.Create(t.Context(), service.LocalPrincipal(custodian), project, service.KeySpec{
			Name: k.name, FolderPath: k.folder, Classification: string(schema.Secret),
			Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeString}},
			Presence:    schema.DefaultPresenceRules(),
		}, nil)
		if err != nil {
			t.Fatalf("create %s: %v", k.name, err)
		}
		*k.id = key.ID
		if _, _, err := f.values.Declare(t.Context(), service.LocalPrincipal(custodian), project,
			[]string{string(envA1), string(envProd)}, k.name, "plain-"+k.name); err != nil {
			t.Fatalf("declare %s: %v", k.name, err)
		}
	}
	return f
}

func onlyEnvs(envs ...domain.EnvID) (domain.AxisMode, map[domain.ProjectID][]domain.EnvID) {
	return domain.AxisOnly, map[domain.ProjectID][]domain.EnvID{prjA1: envs}
}

func (f rulesFixture) create(t *testing.T, by domain.PrincipalID, spec service.RuleSpec) string {
	t.Helper()
	view, err := f.rules.Create(t.Context(), service.LocalPrincipal(by), spec)
	if err != nil {
		t.Fatalf("create rule %+v: %v", spec, err)
	}
	return view.ID
}

func whereIn(envMode domain.AxisMode, envs map[domain.ProjectID][]domain.EnvID, keyMode domain.AxisMode, keys ...domain.RuleKeyItem) domain.Where {
	w := domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: envMode, Envs: envs, KeyMode: keyMode}
	if len(keys) > 0 {
		w.Keys = map[domain.ProjectID][]domain.RuleKeyItem{prjA1: keys}
	}
	return w
}

func folderItem(path string) domain.RuleKeyItem {
	return domain.RuleKeyItem{Folder: path, IsFolder: true}
}

func TestMemberAccessRules(t *testing.T) {
	forEngines(t, runMemberAccessRules)
}

func runMemberAccessRules(t *testing.T, db *store.DB) {
	f := seedRulesFixture(t, db)
	dev := scopeEnv(orgA, prjA1, envA1)
	prod := scopeEnv(orgA, prjA1, envProd)

	// carol: See on dev only, Reveal on dev only for the db/ folder only.
	envMode, envs := onlyEnvs(envA1)
	f.create(t, orgAdmin, service.RuleSpec{Target: carol, Capability: domain.CapRead, Org: orgA,
		Where: whereIn(envMode, envs, domain.AxisAll)})
	revealRule := f.create(t, orgAdmin, service.RuleSpec{Target: carol, Capability: domain.CapReveal, Org: orgA,
		Where: whereIn(envMode, envs, domain.AxisOnly, folderItem("db"))})

	t.Run("key_narrowed_reveal", func(t *testing.T) {
		cell, err := f.values.Get(t.Context(), service.LocalPrincipal(carol), dev, "DB_PASSWORD", true)
		if err != nil {
			t.Fatalf("covered single-cell reveal: %v", err)
		}
		if !cell.Revealed || cell.Value != "plain-DB_PASSWORD" {
			t.Fatalf("covered reveal returned %+v", cell)
		}
		_, other := f.values.Get(t.Context(), service.LocalPrincipal(carol), dev, "STRIPE_KEY", true)
		_, missing := f.values.Get(t.Context(), service.LocalPrincipal(carol), dev, "NO_SUCH_KEY", true)
		assertUniformNotFound(t, other, missing)
		if _, err := f.values.Get(t.Context(), service.LocalPrincipal(carol), prod, "DB_PASSWORD", true); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("reveal outside the rule's environments = %v, want not found", err)
		}
	})

	t.Run("operations_naming_no_key_are_out_of_reach", func(t *testing.T) {
		// Bulk reveal: the custodian control proves the call itself works.
		if _, err := f.values.List(t.Context(), service.LocalPrincipal(custodian), dev, true); err != nil {
			t.Fatalf("control bulk reveal: %v", err)
		}
		if _, err := f.values.List(t.Context(), service.LocalPrincipal(carol), dev, true); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("bulk reveal via a key-narrowed rule = %v, want not found", err)
		}
		// Values export with reveal.
		revisions := &service.Revisions{DB: db, Keyring: probeKeyring(t, db)}
		if _, _, err := revisions.ExportWithParameters(t.Context(), service.LocalPrincipal(custodian), dev, 0, true, nil); err != nil {
			t.Fatalf("control export: %v", err)
		}
		if _, _, err := revisions.ExportWithParameters(t.Context(), service.LocalPrincipal(carol), dev, 0, true, nil); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("revealing export via a key-narrowed rule = %v, want not found", err)
		}
		// Delivery projects reveal from grants only: carol's rule-held See
		// admits the fetch, but no secret plaintext is delivered.
		del := &service.Delivery{DB: db, Keyring: probeKeyring(t, db)}
		res, err := del.FetchAs(t.Context(), service.LocalPrincipal(carol), dev, "", service.FetchOptions{})
		if err == nil {
			for _, k := range res.Keys {
				if k.Name == "DB_PASSWORD" && k.Value != nil {
					t.Fatal("delivery disclosed a secret through a key-narrowed rule")
				}
			}
		} else if !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("delivery = %v", err)
		}
		// Definitions: a key-narrowed rule never satisfies a whole-project op.
		defs := definitionsService(t, db)
		if _, err := defs.Export(t.Context(), service.LocalPrincipal(custodian), scopeProject(orgA, prjA1), false); err != nil {
			t.Fatalf("control definitions export: %v", err)
		}
		f.create(t, orgAdmin, service.RuleSpec{Target: carol, Capability: domain.CapDefinitionsEdit, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisOnly, folderItem("db"))})
		if _, err := defs.Apply(t.Context(), service.LocalPrincipal(carol), scopeProject(orgA, prjA1), "dpl_none", service.ApplyOptions{}); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("definitions apply via a folder-narrowed rule = %v, want not found", err)
		}
	})

	t.Run("excepts_are_rule_local", func(t *testing.T) {
		// dave: rule A (edit and See on every environment except prod) and rule
		// B (See on prod only). B admits See on prod; A's except does not
		// block it, and nothing admits edit on prod.
		all := domain.AxisAll
		except := map[domain.ProjectID][]domain.EnvID{prjA1: {envProd}}
		f.create(t, orgAdmin, service.RuleSpec{Target: dave, Capability: domain.CapEdit, Org: orgA, Where: whereIn(all, except, all)})
		f.create(t, orgAdmin, service.RuleSpec{Target: dave, Capability: domain.CapRead, Org: orgA, Where: whereIn(all, except, all)})
		mode, only := onlyEnvs(envProd)
		f.create(t, orgAdmin, service.RuleSpec{Target: dave, Capability: domain.CapRead, Org: orgA, Where: whereIn(mode, only, all)})

		if _, err := f.values.Get(t.Context(), service.LocalPrincipal(dave), prod, "SHARED_KEY", false); err != nil {
			t.Fatalf("See on prod through rule B: %v", err)
		}
		if _, err := f.values.Set(t.Context(), service.LocalPrincipal(dave), dev, "SHARED_KEY", "draft", nil); err != nil {
			t.Fatalf("edit on dev through rule A (control): %v", err)
		}
		if _, err := f.values.Set(t.Context(), service.LocalPrincipal(dave), prod, "SHARED_KEY", "draft", nil); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("edit on prod = %v, want not found", err)
		}
	})

	t.Run("machine_rules_follow_the_class_rules", func(t *testing.T) {
		// mch_a1 is an automation principal bound to project A1.
		// A machine holds rules only through its service-account row (the
		// fixture principal predates the table), so give it one.
		execRaw(t, db, `INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by) `+
			`VALUES ('sa_mch_a1', 'mch_a1', 'org_a', 'prj_a1', 'mch-a1', 'automation', `+ts+`, 'usr_orgadmin')`)
		bothProjects := whereIn(domain.AxisAll, nil, domain.AxisAll)
		bothProjects.Projects = []domain.ProjectID{prjA1, prjA2}
		foreign := domain.Where{Projects: []domain.ProjectID{prjA2}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll}
		for name, tc := range map[string]struct {
			spec service.RuleSpec
			want error
		}{
			"key items":       {service.RuleSpec{Capability: domain.CapEdit, Where: whereIn(domain.AxisAll, nil, domain.AxisOnly, folderItem("db"))}, service.ErrRuleMachineKeys},
			"reveal":          {service.RuleSpec{Capability: domain.CapReveal, Where: whereIn(domain.AxisAll, nil, domain.AxisAll)}, service.ErrMachineCapability},
			"manage-members":  {service.RuleSpec{Capability: domain.CapManageMembers, Where: whereIn(domain.AxisAll, nil, domain.AxisAll)}, service.ErrMachineCapability},
			"two projects":    {service.RuleSpec{Capability: domain.CapRead, Where: bothProjects}, service.ErrMachineScope},
			"foreign project": {service.RuleSpec{Capability: domain.CapRead, Where: foreign}, service.ErrMachineProject},
		} {
			tc.spec.Target, tc.spec.Org = mchA1, orgA
			if _, err := f.rules.Create(t.Context(), service.LocalPrincipal(orgAdmin), tc.spec); !errors.Is(err, tc.want) {
				t.Errorf("%s: machine rule = %v, want %v", name, err, tc.want)
			}
		}
		// The control: the same principal takes an allowlisted, whole-key rule.
		f.create(t, orgAdmin, service.RuleSpec{Target: mchA1, Capability: domain.CapEdit, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisAll)})
	})

	t.Run("shape_refusals", func(t *testing.T) {
		for name, spec := range map[string]service.RuleSpec{
			"pin narrowed by keys":  {Target: gina, Capability: domain.CapPin, Org: orgA, Where: whereIn(domain.AxisAll, nil, domain.AxisOnly, folderItem("db"))},
			"settings on some envs": {Target: gina, Capability: domain.CapProjectSettings, Org: orgA, Where: whereIn(domain.AxisOnly, map[domain.ProjectID][]domain.EnvID{prjA1: {envA1}}, domain.AxisAll)},
			"manage-projects":       {Target: gina, Capability: domain.CapManageProjects, Org: orgA, Where: whereIn(domain.AxisAll, nil, domain.AxisAll)},
			"empty only list":       {Target: gina, Capability: domain.CapEdit, Org: orgA, Where: whereIn(domain.AxisOnly, nil, domain.AxisAll)},
		} {
			if _, err := f.rules.Create(t.Context(), service.LocalPrincipal(orgAdmin), spec); !errors.Is(err, domain.ErrInvalid) {
				t.Errorf("%s: %v, want invalid", name, err)
			}
		}
		// An id no environment of the project has, another org's included, is
		// a stale item to a proved caller, as an unknown one is (#1447).
		foreign := service.RuleSpec{Target: gina, Capability: domain.CapEdit, Org: orgA, Where: whereIn(domain.AxisOnly, map[domain.ProjectID][]domain.EnvID{prjA1: {envB1}}, domain.AxisAll)}
		if _, err := f.rules.Create(t.Context(), service.LocalPrincipal(orgAdmin), foreign); !errors.Is(err, service.ErrRuleEnvItemsStale) {
			t.Errorf("foreign env: %v, want the stale refusal", err)
		}
	})

	t.Run("rule_based_manage_members_is_selector_bound", func(t *testing.T) {
		f.create(t, orgAdmin, service.RuleSpec{Target: frank, Capability: domain.CapManageMembers, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisAll)})
		f.create(t, orgAdmin, service.RuleSpec{Target: frank, Capability: domain.CapRead, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisAll)})
		// A held atom may be delegated inside the management selector.
		_, err := f.rules.Create(t.Context(), service.LocalPrincipal(frank), service.RuleSpec{
			Target: gina, Capability: domain.CapRead, Org: orgA, Where: whereIn(domain.AxisAll, nil, domain.AxisAll)})
		if err != nil {
			t.Fatalf("rule create by a rule-based member manager = %v", err)
		}
		grants := &service.Grants{DB: db}
		if _, err := grants.Create(t.Context(), service.LocalPrincipal(frank), service.GrantSpec{
			Target: gina, Capability: domain.CapRead, Scope: scopeProject(orgA, prjA1)}); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("grant create by a rule-based member manager = %v, want not found", err)
		}
		// A project-scope member manager (legacy) may not grant atoms it lacks.
		if _, err := f.rules.Create(t.Context(), service.LocalPrincipal(prjAdmin), service.RuleSpec{
			Target: gina, Capability: domain.CapReveal, Org: orgA, Where: whereIn(domain.AxisAll, nil, domain.AxisAll)}); !errors.Is(err, service.ErrGrantorLacksCapability) {
			t.Fatalf("unheld rule by a project manager = %v, want ErrGrantorLacksCapability", err)
		}
		// Nor outside its project.
		if _, err := f.rules.Create(t.Context(), service.LocalPrincipal(prjAdmin), service.RuleSpec{
			Target: gina, Capability: domain.CapRead, Org: orgA, Where: domain.Where{Projects: []domain.ProjectID{prjA2}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll}}); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("rule outside the manager's project = %v, want not found", err)
		}
		// Lockout census: rules are invisible to it.
		err = tx.Read(t.Context(), db, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
			holders, err := az.ManageMembersHolders(ctx, string(orgA))
			for _, h := range holders {
				if h == frank {
					t.Fatal("a rule-based member manager counted in the lockout census")
				}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("folder_move_needs_confirmation", func(t *testing.T) {
		// erin: edit everywhere except the stripe/ folder. Moving STRIPE_KEY
		// from stripe/ to db/ admits erin (her except no longer covers it)
		// and carol (her only-db/ reveal now does).
		f.create(t, orgAdmin, service.RuleSpec{Target: erin, Capability: domain.CapEdit, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisAll, folderItem("stripe"))})
		to := "db"
		move := func(confirm ...domain.PrincipalID) error {
			_, err := f.keys.UpdateMetadata(t.Context(), service.LocalPrincipal(custodian), scopeProject(orgA, prjA1), f.strKeyID,
				service.KeyMetadataUpdate{FolderPath: &to, ConfirmWidening: confirm}, nil)
			return err
		}
		var widening *service.MoveWideningError
		// The custodian administers keys, not members: it learns how many
		// people gain, never who.
		if err := move(); !errors.As(err, &widening) || !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("unconfirmed widening move = %v, want MoveWideningError", err)
		}
		if widening.Count != 2 || widening.Principals != nil || strings.Contains(widening.SafeDetail(), string(carol)) {
			t.Fatalf("a non-member-manager was told %+v (%q), want only the count 2", widening, widening.SafeDetail())
		}
		// Resending the exact set learned elsewhere does not let a
		// non-member-manager confirm: only the count comes back.
		if err := move(carol, erin); !errors.As(err, &widening) || widening.Principals != nil {
			t.Fatalf("a non-member-manager confirmed a widening move: %v", err)
		}
		if _, err := f.values.Get(t.Context(), service.LocalPrincipal(carol), dev, "STRIPE_KEY", true); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("a non-member-manager's confirmation still widened: %v", err)
		}
		// With manage-members on the project the same refusal names them.
		grantCustodianMemberManagement(t, db)
		if err := move(); !errors.As(err, &widening) || !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("unconfirmed widening move = %v, want MoveWideningError", err)
		}
		if widening.Count != 2 || len(widening.Principals) != 2 || widening.Principals[0] != carol || widening.Principals[1] != erin {
			t.Fatalf("widening names %v, want [carol erin]", widening.Principals)
		}
		if err := move(carol); !errors.As(err, &widening) {
			t.Fatalf("partial confirmation = %v, want refusal", err)
		}
		if _, err := f.values.Get(t.Context(), service.LocalPrincipal(carol), dev, "STRIPE_KEY", true); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("a refused move still widened: %v", err)
		}
		if err := move(erin, carol); err != nil {
			t.Fatalf("confirmed move: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.move_widening_confirmed'"); n != 1 {
			t.Fatalf("confirmation audited %d times, want 1", n)
		}
		if _, err := f.values.Get(t.Context(), service.LocalPrincipal(carol), dev, "STRIPE_KEY", true); err != nil {
			t.Fatalf("reveal after the confirmed move: %v", err)
		}
		// Moving it back only narrows: no confirmation needed.
		back := "stripe"
		if _, err := f.keys.UpdateMetadata(t.Context(), service.LocalPrincipal(custodian), scopeProject(orgA, prjA1), f.strKeyID,
			service.KeyMetadataUpdate{FolderPath: &back}, nil); err != nil {
			t.Fatalf("narrowing move: %v", err)
		}
		revokeCustodianMemberManagement(t, db)
	})

	t.Run("census_names_subfolder_excepts_and_restricted_people", func(t *testing.T) {
		// hank: edit everywhere except the vault/ folder, which also excepts
		// vault/sub. Moving a key out of vault/sub admits him, and the census
		// names him even while his account is restricted: the restriction can
		// be lifted later, and nobody would have confirmed that access.
		project := scopeProject(orgA, prjA1)
		sub, err := f.keys.Create(t.Context(), service.LocalPrincipal(custodian), project, service.KeySpec{
			Name: "SUB_KEY", FolderPath: "vault/sub", Classification: string(schema.Secret),
			Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeString}}, Presence: schema.DefaultPresenceRules(),
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		rule := f.create(t, orgAdmin, service.RuleSpec{Target: hank, Capability: domain.CapEdit, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisAll, folderItem("vault"))})
		execRaw(t, db, "UPDATE principals SET privacy_state = 'restricted' WHERE id = '"+string(hank)+"'")
		to := "misc"
		var widening *service.MoveWideningError
		grantCustodianMemberManagement(t, db)
		defer revokeCustodianMemberManagement(t, db)
		_, err = f.keys.UpdateMetadata(t.Context(), service.LocalPrincipal(custodian), project, sub.ID,
			service.KeyMetadataUpdate{FolderPath: &to}, nil)
		if !errors.As(err, &widening) {
			t.Fatalf("moving out of an excepted subfolder = %v, want MoveWideningError", err)
		}
		if len(widening.Principals) != 1 || widening.Principals[0] != hank {
			t.Fatalf("widening names %v, want [hank]", widening.Principals)
		}
		execRaw(t, db, "UPDATE principals SET privacy_state = 'active' WHERE id = '"+string(hank)+"'")
		if err := f.rules.Revoke(t.Context(), service.LocalPrincipal(orgAdmin), orgA, rule); err != nil {
			t.Fatal(err)
		}
		if err := f.keys.Delete(t.Context(), service.LocalPrincipal(custodian), project, sub.ID); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("rule_decided_key_writes_conceal_outside_objects", func(t *testing.T) {
		// ivan defines keys in the db/ folder only. A name clash with a key
		// in stripe/ must not tell him that key exists; the custodian, who
		// reads the whole catalogue, gets the precise conflict.
		project := scopeProject(orgA, prjA1)
		rule := f.create(t, orgAdmin, service.RuleSpec{Target: ivan, Capability: domain.CapDefinitionsEdit, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisOnly, folderItem("db"))})
		spec := func(name string) service.KeySpec {
			return service.KeySpec{Name: name, FolderPath: "db", Classification: string(schema.Secret),
				Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeString}}, Presence: schema.DefaultPresenceRules()}
		}
		if _, err := f.keys.Create(t.Context(), service.LocalPrincipal(custodian), project, spec("STRIPE_KEY"), nil); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("custodian clash = %v, want conflict (positive control)", err)
		}
		_, clash := f.keys.Create(t.Context(), service.LocalPrincipal(ivan), project, spec("STRIPE_KEY"), nil)
		_, outside := f.keys.Create(t.Context(), service.LocalPrincipal(ivan), project, service.KeySpec{Name: "NEW_KEY", FolderPath: "stripe",
			Classification: string(schema.Secret), Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeString}}, Presence: schema.DefaultPresenceRules()}, nil)
		assertUniformNotFound(t, clash, outside)
		_, missingGroup := f.keys.Create(t.Context(), service.LocalPrincipal(ivan), project, func() service.KeySpec {
			k := spec("GROUPED_KEY")
			k.GroupID = "kgr_elsewhere"
			return k
		}(), nil)
		assertUniformNotFound(t, missingGroup, outside)
		// At the key limit (#1816) only a caller who reads the whole catalogue
		// is told the number.
		full := *f.keys
		full.DefaultKeysPerProject = int(queryInt(t, db, "SELECT COUNT(*) FROM keys WHERE project_id='"+string(prjA1)+"'"))
		_, ruledFull := full.Create(t.Context(), service.LocalPrincipal(ivan), project, spec("ONE_MORE"), nil)
		_, grantedFull := full.Create(t.Context(), service.LocalPrincipal(custodian), project, spec("ONE_MORE"), nil)
		if !errors.Is(ruledFull, domain.ErrLimitExceeded) || strings.Contains(safeError(ruledFull), "at most") {
			t.Fatalf("rule-bound key at the limit = %q", safeError(ruledFull))
		}
		if !errors.Is(grantedFull, service.ErrKeyCapacity) || !strings.Contains(safeError(grantedFull), "at most") {
			t.Fatalf("granted key at the limit = %q", safeError(grantedFull))
		}
		if _, err := f.keys.Rename(t.Context(), service.LocalPrincipal(custodian), project, f.dbKeyID, "STRIPE_KEY", nil); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("custodian rename clash = %v, want conflict (positive control)", err)
		}
		_, renameClash := f.keys.Rename(t.Context(), service.LocalPrincipal(ivan), project, f.dbKeyID, "STRIPE_KEY", nil)
		_, renameOutside := f.keys.Rename(t.Context(), service.LocalPrincipal(ivan), project, f.strKeyID, "RENAMED", nil)
		assertUniformNotFound(t, renameClash, renameOutside)
		if err := f.rules.Revoke(t.Context(), service.LocalPrincipal(orgAdmin), orgA, rule); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("definitions_apply_move_needs_confirmation", func(t *testing.T) {
		df := seedDefinitionsProject(t, db, "rulemove", true)
		svc := definitionsService(t, db)
		f.create(t, orgAdmin, service.RuleSpec{Target: grantee, Capability: domain.CapEdit, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{df.project}, EnvMode: domain.AxisAll, KeyMode: domain.AxisOnly,
				Keys: map[domain.ProjectID][]domain.RuleKeyItem{df.project: {folderItem("moved")}}}})
		bundle := parseDefinitions(t, exportDefinitions(t, svc, df))
		for i := range bundle.Keys {
			if bundle.Keys[i].Name == "BASE_KEY" {
				bundle.Keys[i].FolderPath = "moved"
			}
		}
		plan := planDefinitions(t, svc, df, encodeDefinitions(t, bundle))
		var widening *service.MoveWideningError
		if _, err := svc.Apply(t.Context(), service.LocalPrincipal(alice), df.scope(), plan.ID, service.ApplyOptions{}); !errors.As(err, &widening) {
			t.Fatalf("unconfirmed widening apply = %v, want MoveWideningError", err)
		}
		if widening.Count != 1 || widening.Principals != nil {
			t.Fatalf("apply refusal told a non-member-manager %+v, want only the count 1", widening)
		}
		before := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.move_widening_confirmed'")
		// alice was told only the count: the exact set, learned elsewhere,
		// does not let her confirm.
		if _, err := svc.Apply(t.Context(), service.LocalPrincipal(alice), df.scope(), plan.ID,
			service.ApplyOptions{ConfirmWidening: []domain.PrincipalID{grantee}}); !errors.As(err, &widening) || widening.Principals != nil {
			t.Fatalf("a non-member-manager confirmed a widening apply: %v", err)
		}
		// With legacy manage-members on the project she may confirm.
		execRaw(t, db, fmt.Sprintf("INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_alice_mm_move', '%s', 'manage-members', 'org_a', '%s', NULL, %s)", alice, df.project, ts))
		seedOrigins(t, db)
		if _, err := svc.Apply(t.Context(), service.LocalPrincipal(alice), df.scope(), plan.ID,
			service.ApplyOptions{ConfirmWidening: []domain.PrincipalID{grantee}}); err != nil {
			t.Fatalf("confirmed apply by a member manager: %v", err)
		}
		if after := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.move_widening_confirmed'"); after != before+1 {
			t.Fatalf("apply confirmation audited %d times, want 1", after-before)
		}
	})

	t.Run("revoke_takes_effect", func(t *testing.T) {
		if err := f.rules.Revoke(t.Context(), service.LocalPrincipal(orgAdmin), orgA, revealRule); err != nil {
			t.Fatal(err)
		}
		if _, err := f.values.Get(t.Context(), service.LocalPrincipal(carol), dev, "DB_PASSWORD", true); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("reveal after revoke = %v, want not found", err)
		}
		if err := f.rules.Revoke(t.Context(), service.LocalPrincipal(orgAdmin), orgA, revealRule); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("second revoke = %v, want not found", err)
		}
	})

	t.Run("revoke_missing_and_unreachable_are_identical", func(t *testing.T) {
		// A rule the caller cannot reach and a rule that does not exist (or
		// lives in another org) answer with the same error and the same
		// captured denial.
		live := f.create(t, orgAdmin, service.RuleSpec{Target: dave, Capability: domain.CapEdit, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisAll)})
		denials := func() int64 {
			return queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'grant.denied'") +
				queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type = 'grant.denied'")
		}
		before := denials()
		unreachable := f.rules.Revoke(t.Context(), service.LocalPrincipal(reader), orgA, live)
		afterUnreachable := denials()
		missing := f.rules.Revoke(t.Context(), service.LocalPrincipal(reader), orgA, "rul_nonexistent")
		afterMissing := denials()
		otherOrg := f.rules.Revoke(t.Context(), service.LocalPrincipal(orgAdmin), orgB, live)
		afterOtherOrg := denials()
		assertUniformNotFound(t, unreachable, missing)
		assertUniformNotFound(t, unreachable, otherOrg)
		if afterUnreachable-before != 1 || afterMissing-afterUnreachable != 1 || afterOtherOrg-afterMissing != 1 {
			t.Fatalf("denials captured: unreachable %d, missing %d, other org %d; want one each",
				afterUnreachable-before, afterMissing-afterUnreachable, afterOtherOrg-afterMissing)
		}
		if err := f.rules.Revoke(t.Context(), service.LocalPrincipal(orgAdmin), orgA, live); err != nil {
			t.Fatalf("positive control: %v", err)
		}
	})

	t.Run("deletion_leaves_nothing_to_match", func(t *testing.T) {
		project := scopeProject(orgA, prjA1)
		// A throwaway key named by id in an only-list.
		tmp, err := f.keys.Create(t.Context(), service.LocalPrincipal(custodian), project, service.KeySpec{
			Name: "TMP_KEY", FolderPath: "tmp", Classification: string(schema.Secret),
			Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeString}}, Presence: schema.DefaultPresenceRules(),
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		onlyKey := f.create(t, orgAdmin, service.RuleSpec{Target: gina, Capability: domain.CapEdit, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisOnly, domain.RuleKeyItem{KeyID: tmp.ID})})
		exceptKey := f.create(t, orgAdmin, service.RuleSpec{Target: gina, Capability: domain.CapRevealHistory, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisAll, domain.RuleKeyItem{KeyID: tmp.ID}, folderItem("db"))})
		if err := f.keys.Delete(t.Context(), service.LocalPrincipal(custodian), project, tmp.ID); err != nil {
			t.Fatalf("delete key: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM rules WHERE id = '"+onlyKey+"'"); n != 0 {
			t.Fatal("a rule whose only key was deleted survived")
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM rules WHERE id = '"+exceptKey+"'"); n != 1 {
			t.Fatal("a rule that merely excepted the deleted key was removed")
		}
		// A throwaway environment in an only-list and an except-list.
		_, _, envs := services(t, db)
		env, err := envs.CreateConfirming(t.Context(), service.LocalPrincipal(alice), project, "tmp", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		envID := domain.EnvID(env.ID)
		mode, only := onlyEnvs(envID)
		onlyEnv := f.create(t, orgAdmin, service.RuleSpec{Target: gina, Capability: domain.CapRead, Org: orgA, Where: whereIn(mode, only, domain.AxisAll)})
		exceptEnv := f.create(t, orgAdmin, service.RuleSpec{Target: gina, Capability: domain.CapReveal, Org: orgA,
			Where: whereIn(domain.AxisAll, map[domain.ProjectID][]domain.EnvID{prjA1: {envID}}, domain.AxisAll)})
		// The except-list rule would reach the whole project once tmp is gone:
		// the delete fails closed until that gain is confirmed (2026-11-27).
		var widening *service.EnvWideningError
		if err := envs.DeleteConfirming(t.Context(), service.LocalPrincipal(alice), scopeEnv(orgA, prjA1, envID), nil); !errors.As(err, &widening) || widening.Count != 1 {
			t.Fatalf("unconfirmed delete env: %v, want a widening refusal for one principal", err)
		}
		// Only a member manager may confirm it.
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_alice_mm_tmp', 'usr_alice', 'manage-members', 'org_a', NULL, NULL, "+ts+")")
		seedOrigins(t, db)
		if err := envs.DeleteConfirming(t.Context(), service.LocalPrincipal(alice), scopeEnv(orgA, prjA1, envID), []domain.PrincipalID{gina}); err != nil {
			t.Fatalf("delete env: %v", err)
		}
		// Rules name environments (D3, #1447): deleting one touches no rule,
		// and an only list keeps its name, reaching nothing until an
		// environment of that name is created again (confirmed as a widening).
		for _, id := range []string{onlyEnv, exceptEnv} {
			if n := queryInt(t, db, "SELECT COUNT(*) FROM rules WHERE id = '"+id+"'"); n != 1 {
				t.Fatalf("rule %s naming the deleted environment was removed", id)
			}
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.revoked' AND object_id = '"+onlyKey+"' AND payload LIKE '%\"cause\":\"emptied-by-deletion\"%'"); n != 1 {
			t.Fatalf("rule.revoked for the emptied key rule recorded %d times, want 1 with cause emptied-by-deletion", n)
		}
		// No item references a key that no longer exists (environments are
		// named, not referenced, since #1447).
		if n := queryInt(t, db, `SELECT COUNT(*) FROM rule_items i WHERE
			i.key_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM keys k WHERE k.id = i.key_id)`); n != 0 {
			t.Fatalf("%d rule items reference deleted objects", n)
		}
		// Leave gina only the read rule frank delegated, for the query-count
		// checks below.
		for _, id := range []string{exceptKey, onlyEnv, exceptEnv} {
			if err := f.rules.Revoke(t.Context(), service.LocalPrincipal(orgAdmin), orgA, id); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("query_counts", func(t *testing.T) {
		// A grant-less principal authorized by a rule costs two reads more
		// than a grant-authorized one: chain + grants + rules + the checked
		// project's environment names the rules bind to (D3, #1447; no cache).
		if n, err := countedAuthorize(t, db, carol, dev); err != nil || n != 4 {
			t.Fatalf("rule-authorized env read: %d queries, err %v; want 4", n, err)
		}
		// A key-aware denial costs chain + grants + rules + environment
		// names (gina's delegated read rule binds) + key, whether the key
		// exists or not. The names are the checked project's environments,
		// never the org's: a publish checks every changed key, so an org-wide
		// read would cost keys x org environments (#1447).
		want, err := countedAuthorizeKey(t, db, gina, dev, authz.KeyByName("DB_PASSWORD"))
		if !errors.Is(err, domain.ErrNotFound) || len(want) != 5 || !slices.Contains(want, "ListRuleEnvRefsInProject") || slices.Contains(want, "ListRuleEnvRefsInOrg") {
			t.Fatalf("key-aware denial: statements %v, err %v; want 5 reading one project's environments, not found", want, err)
		}
		// A missing key, and a missing project (the decoy), issue the same
		// statements.
		missing := scopeEnv(orgA, "prj_missing", "env_missing")
		for name, c := range map[string]struct {
			scope domain.Scope
			key   string
		}{"missing key": {dev, "NO_SUCH_KEY"}, "missing project": {missing, "DB_PASSWORD"}} {
			got, err := countedAuthorizeKey(t, db, gina, c.scope, authz.KeyByName(c.key))
			if !errors.Is(err, domain.ErrNotFound) || !slices.Equal(got, want) {
				t.Fatalf("key-aware denial, %s: statements %v, err %v; want %v and not found", name, got, err, want)
			}
		}
		// A machine holding a rule (mchA1's edit rule) binds within the
		// project too, and a missing project issues the same statements.
		machine, err := countedAuthorizeKey(t, db, mchA1, dev, authz.KeyByName("DB_PASSWORD"), domain.ClassAutomation)
		if !errors.Is(err, domain.ErrNotFound) || !slices.Contains(machine, "ListRuleEnvRefsInProject") || slices.Contains(machine, "ListRuleEnvRefsInOrg") {
			t.Fatalf("machine key-aware denial: statements %v, err %v; want one project's environments, not found", machine, err)
		}
		if got, err := countedAuthorizeKey(t, db, mchA1, missing, authz.KeyByName("DB_PASSWORD"), domain.ClassAutomation); !errors.Is(err, domain.ErrNotFound) || !slices.Equal(got, machine) {
			t.Fatalf("machine key-aware denial, missing project: statements %v, err %v; want %v and not found", got, err, machine)
		}
	})

	t.Run("discard_is_authorized_per_draft_key", func(t *testing.T) {
		dev := scopeEnv(orgA, prjA1, envA1)
		wide := f.create(t, orgAdmin, service.RuleSpec{Target: hank, Capability: domain.CapEdit, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisAll)})
		var ids []string
		for _, key := range []string{"DB_PASSWORD", "STRIPE_KEY"} {
			staged, err := f.values.Set(t.Context(), service.LocalPrincipal(hank), dev, key, "draft", nil)
			if err != nil {
				t.Fatalf("stage %s: %v", key, err)
			}
			ids = append(ids, staged.VersionID)
		}
		// hank keeps edit on the db/ folder only; the stripe/ draft stays his.
		if err := f.rules.Revoke(t.Context(), service.LocalPrincipal(orgAdmin), orgA, wide); err != nil {
			t.Fatalf("revoke the wide rule: %v", err)
		}
		f.create(t, orgAdmin, service.RuleSpec{Target: hank, Capability: domain.CapEdit, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisOnly, folderItem("db"))})
		for _, batch := range [][]string{{ids[1]}, {ids[0], ids[1]}} {
			if _, err := f.values.Discard(t.Context(), service.LocalPrincipal(hank), dev, batch); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("discard outside the rule = %v, want not found", err)
			}
		}
		// Another owner's draft, on the key hank's rule covers and on one it does not.
		for _, key := range []string{"DB_PASSWORD", "STRIPE_KEY"} {
			theirs, err := f.values.Set(t.Context(), service.LocalPrincipal(custodian), dev, key, "theirs", nil)
			if err != nil {
				t.Fatalf("stage %s for another owner: %v", key, err)
			}
			assertDiscardUniform(t, f.values, hank, dev, theirs.VersionID)
		}
		if _, err := f.values.Discard(t.Context(), service.LocalPrincipal(hank), dev, ids[:1]); err != nil {
			t.Fatalf("discard inside the rule: %v", err)
		}
	})

	// An editor of the db/ folder only may not read the environment, so
	// the save answer must not move when a parameter appears (#1799).
	t.Run("stage_verdict_does_not_reveal_environment_parameters", func(t *testing.T) {
		dev := scopeEnv(orgA, prjA1, envA1)
		const kim = domain.PrincipalID("usr_kim")
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+string(kim)+"', 'human', "+ts+")")
		f.create(t, orgAdmin, service.RuleSpec{Target: kim, Capability: domain.CapEdit, Org: orgA,
			Where: whereIn(domain.AxisAll, nil, domain.AxisOnly, folderItem("db"))})
		if _, err := f.keys.Create(t.Context(), service.LocalPrincipal(custodian), scopeProject(orgA, prjA1), service.KeySpec{
			Name: "DB_PORT", FolderPath: "db", Classification: string(schema.Config),
			Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeInteger}},
			Presence:    schema.DefaultPresenceRules(),
		}, nil); err != nil {
			t.Fatalf("create DB_PORT: %v", err)
		}
		environments := &service.Environments{DB: db, Keyring: probeKeyring(t, db)}
		if _, err := environments.Parameters(t.Context(), service.LocalPrincipal(kim), dev); err == nil {
			t.Fatal("kim can read the environment's parameters, so this test proves nothing")
		}
		save := func() service.DraftVerdict {
			staged, err := f.values.Set(t.Context(), service.LocalPrincipal(kim), dev, "DB_PORT", "${HIDDEN_PORT}", nil)
			if err != nil || staged.Advisory == nil {
				t.Fatalf("stage a template: %+v, %v", staged, err)
			}
			return *staged.Advisory
		}
		without := save()
		if err := environments.SetParameter(t.Context(), service.LocalPrincipal(custodian), dev, "HIDDEN_PORT", "[0-9]+", false); err != nil {
			t.Fatalf("declare the parameter: %v", err)
		}
		if with := save(); with != without {
			t.Fatalf("the save answer tells whether the parameter exists: %+v, then %+v", without, with)
		}
	})
}

// countedAuthorizeKey is countedAuthorize for the key-aware entry point, on
// value.reveal.
func countedAuthorizeKey(t *testing.T, db *store.DB, principal domain.PrincipalID, scope domain.Scope, key authz.KeyTarget, classes ...domain.PrincipalClass) ([]string, error) {
	t.Helper()
	ctx := t.Context()
	tok := authz.NewTxToken()
	defer tok.Invalidate()
	caller := authz.Identity{Principal: principal}
	if len(classes) != 0 {
		caller.Class = classes[0]
	}
	var err error
	names := countedStatements(t, ctx, db, func(r *authn.Resolver) {
		_, err = authz.NewTxAuthorizer(r, tok).AuthorizeKey(ctx, caller, authz.OpValueReveal, scope, key)
	})
	return names, err
}

// runRuleAuditLifecycle drives every rule audit event once for the
// every-registered-type-is-emitted invariant.
func runRuleAuditLifecycle(t *testing.T, db *store.DB) {
	t.Helper()
	rules := &service.Rules{DB: db}
	keys := keySvc(t, db)
	project := scopeProject(orgA, prjA2)
	key, err := keys.Create(t.Context(), service.LocalPrincipal(alice), project, service.KeySpec{
		Name: "RULE_AUDIT_KEY", FolderPath: "fenced", Classification: string(schema.Config),
		Declaration: schema.Declaration{Rule: &schema.Rule{Type: schema.TypeString}}, Presence: schema.DefaultPresenceRules(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	created, err := rules.Create(t.Context(), service.LocalPrincipal(orgAdmin), service.RuleSpec{
		Target: grantee, Capability: domain.CapEdit, Org: orgA,
		Where: domain.Where{Projects: []domain.ProjectID{prjA2}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll,
			Keys: map[domain.ProjectID][]domain.RuleKeyItem{prjA2: {folderItem("fenced")}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	open := "open"
	// Only a member manager may confirm a widening move: alice gets legacy
	// manage-members on the project for this step.
	execRaw(t, db, fmt.Sprintf("INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_alice_mm_audit', '%s', 'manage-members', 'org_a', '%s', NULL, %s)", alice, prjA2, ts))
	seedOrigins(t, db)
	if _, err := keys.UpdateMetadata(t.Context(), service.LocalPrincipal(alice), project, key.ID,
		service.KeyMetadataUpdate{FolderPath: &open, ConfirmWidening: []domain.PrincipalID{grantee}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := rules.Revoke(t.Context(), service.LocalPrincipal(orgAdmin), orgA, created.ID); err != nil {
		t.Fatal(err)
	}
	// An environment created under a name a rule selects widens that rule:
	// the confirmation is audited (#1447).
	named, err := rules.Create(t.Context(), service.LocalPrincipal(orgAdmin), service.RuleSpec{
		Target: grantee, Capability: domain.CapEdit, Org: orgA,
		Where: domain.Where{Projects: []domain.ProjectID{prjA2}, EnvMode: domain.AxisOnly, EnvNames: []string{"audit-named"}, KeyMode: domain.AxisAll},
	})
	if err != nil {
		t.Fatalf("rule naming the new environment: %v", err)
	}
	envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
	if _, err := envs.CreateConfirming(t.Context(), service.LocalPrincipal(alice), project, "audit-named", nil, []domain.PrincipalID{grantee}); err != nil {
		t.Fatalf("confirmed create: %v", err)
	}
	if err := rules.Revoke(t.Context(), service.LocalPrincipal(orgAdmin), orgA, named.ID); err != nil {
		t.Fatalf("revoking the named rule: %v", err)
	}
}

// grantCustodianMemberManagement gives the custodian legacy manage-members on
// prj_a1 so a widening refusal may name the people who gain.
func grantCustodianMemberManagement(t *testing.T, db *store.DB) {
	t.Helper()
	execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_cu_mm_tmp', 'usr_custodian', 'manage-members', 'org_a', 'prj_a1', NULL, "+ts+")")
	seedOrigins(t, db)
}

func revokeCustodianMemberManagement(t *testing.T, db *store.DB) {
	t.Helper()
	execRaw(t, db, "DELETE FROM grant_origins WHERE grant_id = 'g_cu_mm_tmp'")
	execRaw(t, db, "DELETE FROM grants WHERE id = 'g_cu_mm_tmp'")
}

// A census rule is bound to its project's environments alone, so it must
// reach nothing in another project (#1447): bound against prj_a1, an `all
// except prod` rule knows no environment of prj_a2, and unconfined it would
// reach prj_a2's prod, which it excepts.
func TestRuleCensusIsConfinedToItsProject(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedRulesFixture(t, db)
		const otherProd = domain.EnvID("env_a2prod")
		execRaw(t, db, "INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('"+string(otherProd)+"', 'org_a', 'prj_a2', 'prod', '', "+ts+", 1)")
		w := domain.Where{Projects: []domain.ProjectID{prjA1, prjA2}, EnvMode: domain.AxisAll, EnvNames: []string{"prod"}, KeyMode: domain.AxisAll}
		f.create(t, orgAdmin, service.RuleSpec{Target: frank, Capability: domain.CapRead, Org: orgA, Where: w})

		ctx := t.Context()
		var census []authn.CensusRule
		var err error
		countedResolver(t, ctx, db, func(r *authn.Resolver) {
			census, err = r.RulesForProject(ctx, string(orgA), string(prjA1))
		})
		if err != nil {
			t.Fatal(err)
		}
		var rule *domain.Rule
		for i := range census {
			if census[i].Rule.Principal == frank {
				rule = &census[i].Rule
			}
		}
		if rule == nil {
			t.Fatalf("frank's rule is missing from the census %+v", census)
		}
		reaches := func(project domain.ProjectID, env domain.EnvID) bool {
			return rule.Reaches(domain.CapRead, domain.LevelEnv, domain.Scope{Org: orgA, Project: project, Env: env}, nil)
		}
		// Control: within its project the rule reaches dev and excepts prod.
		if !reaches(prjA1, envA1) || reaches(prjA1, envProd) {
			t.Fatalf("in prj_a1: dev %v, prod %v; want true, false", reaches(prjA1, envA1), reaches(prjA1, envProd))
		}
		for _, env := range []domain.EnvID{envA2, otherProd} {
			if reaches(prjA2, env) {
				t.Fatalf("a census rule bound in prj_a1 reaches %s in prj_a2", env)
			}
		}
		if rule.Reaches(domain.CapRead, domain.LevelProject, domain.Scope{Org: orgA, Project: prjA2}, nil) {
			t.Fatal("a census rule bound in prj_a1 reaches prj_a2 itself")
		}
	})
}
