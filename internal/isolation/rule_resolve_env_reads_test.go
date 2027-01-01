package isolation

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
)

// rawRule is a rule row and its items, written past the service so a test can
// hold rules in any organisation, for machines, and ones a machine may not hold.
type rawRule struct {
	id       string
	holder   domain.PrincipalID
	org      domain.OrgID
	cap      domain.Capability
	projects []domain.ProjectID // none: all projects
	envMode  domain.AxisMode
	envs     []string
	keyMode  domain.AxisMode
	folders  []string
	keys     []string
	fault    string
}

func (r rawRule) insert(t *testing.T, db *store.DB) {
	t.Helper()
	mode := "only"
	if len(r.projects) == 0 {
		mode = "all"
	}
	if r.keyMode == "" {
		r.keyMode = domain.AxisAll
	}
	fault := "NULL"
	if r.fault != "" {
		fault = "'" + r.fault + "'"
	}
	execRaw(t, db, fmt.Sprintf("INSERT INTO rules (id, principal_id, capability, org_id, project_mode, env_mode, key_mode, env_fault, created_by, created_at) VALUES ('%s', '%s', '%s', '%s', '%s', '%s', '%s', %s, 'usr_orgadmin', %s)",
		r.id, r.holder, r.cap, r.org, mode, r.envMode, r.keyMode, fault, ts))
	for _, p := range r.projects {
		execRaw(t, db, fmt.Sprintf("INSERT INTO rule_items (id, rule_id, org_id, axis, project_id) VALUES ('%s_%s', '%s', '%s', 'project', '%s')", r.id, p, r.id, r.org, p))
	}
	for _, e := range r.envs {
		execRaw(t, db, fmt.Sprintf("INSERT INTO rule_items (id, rule_id, org_id, axis, env_name) VALUES ('%s_e_%s', '%s', '%s', 'env', '%s')", r.id, e, r.id, r.org, e))
	}
	for _, k := range r.keys {
		execRaw(t, db, fmt.Sprintf("INSERT INTO rule_items (id, rule_id, org_id, axis, project_id, key_id) VALUES ('%s_k', '%s', '%s', 'key', '%s', '%s')", r.id, r.id, r.org, r.projects[0], k))
	}
	for _, f := range r.folders {
		project := "NULL"
		if len(r.projects) > 0 {
			project = "'" + string(r.projects[0]) + "'"
		}
		execRaw(t, db, fmt.Sprintf("INSERT INTO rule_items (id, rule_id, org_id, axis, project_id, folder_path) VALUES ('%s_f_%s', '%s', '%s', 'folder', %s, '%s')", r.id, f, r.id, r.org, project, f))
	}
}

func seedOrgC(t *testing.T, db *store.DB) {
	t.Helper()
	execRaw(t, db, "INSERT INTO orgs (id, name, active, metadata, created_at) VALUES ('org_wc_c', 'wc-c', TRUE, '{}', "+ts+")")
	execRaw(t, db, "INSERT INTO projects (id, org_id, name, created_at) VALUES ('prj_wc_c1', 'org_wc_c', 'c1', "+ts+")")
}

// "Who can...?" asks about one project, so it binds the rules of every
// principal it answers about from that project's environments (#1447): it
// reads no organisation's environments for them, and their rules in other
// organisations add no statement. The asker here holds no rule: reading the
// asker's own rules to choose the rules it may name is outside this test.
func TestRuleResolveReadsOneProjectsEnvironments(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		f := seedRulesFixture(t, db)
		seedOrgC(t, db)
		rawRule{id: "rul_wc_a", holder: carol, org: orgA, cap: domain.CapRead, projects: []domain.ProjectID{prjA1, prjA2}, envMode: domain.AxisAll, envs: []string{"prod"}}.insert(t, db)
		rawRule{id: "rul_wc_m", holder: mchWork, org: orgA, cap: domain.CapEdit, projects: []domain.ProjectID{prjA1}, envMode: domain.AxisOnly, envs: []string{"dev"}}.insert(t, db)
		statements := func(c domain.Capability) []string {
			t.Helper()
			var seen []string
			restore := authn.SetQueryObserver(func(sql string) { seen = append(seen, queryIdentity(sql)) })
			defer restore()
			if _, err := f.rules.Resolve(t.Context(), service.LocalPrincipal(orgAdmin), scopeEnv(orgA, prjA1, envA1), c, ""); err != nil {
				t.Fatalf("resolve %s: %v", c, err)
			}
			return seen
		}
		caps := []domain.Capability{domain.CapRead, domain.CapManageMembers}
		projectReads := map[domain.Capability]int{domain.CapRead: 2, domain.CapManageMembers: 3}
		before := map[domain.Capability][]string{}
		for _, c := range caps {
			before[c] = statements(c)
			// One read of the project's environments per answered principal
			// whose rules are bound (authn bindRules), never a second for the
			// same principal, and for manage-members one more per question
			// to name the asked environment (authz accessQuestion.envRefs):
			// two for read, three for manage-members here.
			if slices.Contains(before[c], "ListRuleEnvRefsInOrg") || countOf(before[c], "ListRuleEnvRefsInProject") != projectReads[c] {
				t.Errorf("%s: want %d reads of the project's environments and none of an organisation's: %v", c, projectReads[c], before[c])
			}
		}
		rawRule{id: "rul_wc_b", holder: carol, org: orgB, cap: domain.CapRead, projects: []domain.ProjectID{prjB1}, envMode: domain.AxisOnly, envs: []string{"dev"}}.insert(t, db)
		rawRule{id: "rul_wc_c", holder: carol, org: "org_wc_c", cap: domain.CapRead, projects: []domain.ProjectID{"prj_wc_c1"}, envMode: domain.AxisAll}.insert(t, db)
		for _, c := range caps {
			if after := statements(c); !slices.Equal(after, before[c]) {
				t.Errorf("%s: rules in two other organisations changed the statements:\nbefore %v\nafter  %v", c, before[c], after)
			}
		}
	})
}

// The answers "Who can...?" gives for people and machines, for rules over one
// project, several and all projects, by environment name, beside rules of
// other organisations. They must not depend on how the environments are read:
// the expected lines were recorded with the organisation-wide read.
func TestRuleResolveAnswers(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedRulesFixture(t, db)
		seedOrgC(t, db)
		const bot, badBot = domain.PrincipalID("mch_wc_bot"), domain.PrincipalID("mch_wc_bad")
		execRaw(t, db, "INSERT INTO principals (id, kind, class, created_at) VALUES ('"+string(bot)+"', 'machine', 'automation', "+ts+")")
		execRaw(t, db, "INSERT INTO principals (id, kind, class, created_at) VALUES ('"+string(badBot)+"', 'machine', 'workload', "+ts+")")
		// prod also in the sibling project, and two environments only one of
		// the two projects has.
		for _, e := range [][3]string{{"env_wc_prod2", "prj_a2", "prod"}, {"env_wc_qa", "prj_a1", "qa"}, {"env_wc_only2", "prj_a2", "only2"}} {
			execRaw(t, db, fmt.Sprintf("INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('%s', 'org_a', '%s', '%s', '', %s, 9)", e[0], e[1], e[2], ts))
		}
		one, two := []domain.ProjectID{prjA1}, []domain.ProjectID{prjA1, prjA2}
		const only, all = domain.AxisOnly, domain.AxisAll
		for _, r := range []rawRule{
			// People: one project, several and all projects, only and all-except.
			{id: "r1_only", holder: carol, org: orgA, cap: domain.CapRead, projects: one, envMode: only, envs: []string{"dev", "qa"}},
			{id: "r2_except", holder: dave, org: orgA, cap: domain.CapRead, projects: two, envMode: all, envs: []string{"prod", "qa"}},
			{id: "r2_only2", holder: erin, org: orgA, cap: domain.CapRead, projects: two, envMode: only, envs: []string{"only2", "later"}},
			{id: "rall_except", holder: frank, org: orgA, cap: domain.CapRead, envMode: all, envs: []string{"prod"}},
			{id: "rall_only", holder: gina, org: orgA, cap: domain.CapRead, envMode: only, envs: []string{"prod"}},
			{id: "rall_every", holder: hank, org: orgA, cap: domain.CapRead, envMode: all},
			// The only rule of its holder in the organisation names no
			// environment, while its rules elsewhere do.
			{id: "rb_named", holder: hank, org: orgB, cap: domain.CapRead, projects: []domain.ProjectID{prjB1}, envMode: only, envs: []string{"dev"}},
			{id: "rc_named", holder: hank, org: "org_wc_c", cap: domain.CapReveal, envMode: all, envs: []string{"prod"}},
			// Only other organisations' rules for what is asked.
			{id: "rb_edit", holder: carol, org: orgB, cap: domain.CapEdit, envMode: all, envs: []string{"prod"}},
			// Reveal beside See, without See, and limited to keys.
			{id: "r1_reveal", holder: carol, org: orgA, cap: domain.CapReveal, projects: one, envMode: all, envs: []string{"prod"}},
			{id: "r2_reveal", holder: ivan, org: orgA, cap: domain.CapReveal, projects: two, envMode: only, envs: []string{"prod"}},
			{id: "rall_keys", holder: frank, org: orgA, cap: domain.CapReveal, envMode: all, envs: []string{"qa"}, keyMode: only, folders: []string{"db"}},
			{id: "r1_exkeys", holder: dave, org: orgA, cap: domain.CapReveal, projects: one, envMode: all, keyMode: all, folders: []string{"db"}},
			// Two rules at once, and a whole-project permission.
			{id: "r1_edit", holder: erin, org: orgA, cap: domain.CapEdit, projects: one, envMode: all, envs: []string{"dev"}},
			{id: "r2_edit", holder: erin, org: orgA, cap: domain.CapEdit, projects: two, envMode: only, envs: []string{"dev"}},
			{id: "rall_define", holder: gina, org: orgA, cap: domain.CapDefinitionsEdit, envMode: all, envs: []string{"only2"}},
			// Manage access: alone, and only as the union of two rules.
			{id: "r2_manage", holder: carol, org: orgA, cap: domain.CapManageMembers, projects: two, envMode: all, envs: []string{"qa"}},
			{id: "rall_manage", holder: hank, org: orgA, cap: domain.CapManageMembers, envMode: only, envs: []string{"prod", "only2"}},
			{id: "u_keys", holder: ivan, org: orgA, cap: domain.CapManageMembers, projects: one, envMode: only, envs: []string{"dev"}, keyMode: only, keys: []string{f.dbKeyID}},
			{id: "u_rest", holder: ivan, org: orgA, cap: domain.CapManageMembers, projects: one, envMode: all, envs: []string{"prod"}, keyMode: all, keys: []string{f.dbKeyID}},
			// Reveal history, a rule the upgrade disabled, and a stored rule
			// that does not validate (only keys, naming none).
			{id: "r1_history", holder: gina, org: orgA, cap: domain.CapRevealHistory, projects: one, envMode: all, envs: []string{"qa"}},
			{id: "r1_faulted", holder: ivan, org: orgA, cap: domain.CapRead, projects: one, envMode: only, envs: []string{"dev"}, fault: "disabled by the upgrade"},
			{id: "r1_invalid", holder: erin, org: orgA, cap: domain.CapRead, projects: one, envMode: all, keyMode: only},
			// Machines: listed environments, all-except, rules they may
			// not hold (Reveal, all projects, two projects), and one with no
			// class, which is never answered.
			{id: "m_listed", holder: mchWork, org: orgA, cap: domain.CapRead, projects: one, envMode: only, envs: []string{"dev"}},
			{id: "m_reveal", holder: mchWork, org: orgA, cap: domain.CapReveal, projects: one, envMode: only, envs: []string{"dev", "prod"}},
			{id: "m_except", holder: bot, org: orgA, cap: domain.CapRead, projects: one, envMode: all, envs: []string{"prod"}},
			{id: "m_all", holder: badBot, org: orgA, cap: domain.CapRead, envMode: all, envs: []string{"prod"}},
			{id: "m_two", holder: badBot, org: orgA, cap: domain.CapEdit, projects: two, envMode: only, envs: []string{"dev"}},
			{id: "m_noclass", holder: mchNoCls, org: orgA, cap: domain.CapRead, projects: one, envMode: only, envs: []string{"dev"}},
		} {
			r.insert(t, db)
		}
		// Reveal by grant is withdrawn from a machine while the project's
		// machine-reveal opt-in is off.
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_wc_reveal', 'mch_workload', 'reveal', 'org_a', 'prj_a1', NULL, "+ts+")")
		seedOrigins(t, db)
		mine := []domain.PrincipalID{carol, dave, erin, frank, gina, hank, ivan, mchWork, mchNoCls, bot, badBot}
		ask := func(label string, at domain.Scope, c domain.Capability, key string) string {
			t.Helper()
			views, err := f.rules.Resolve(t.Context(), service.LocalPrincipal(orgAdmin), at, c, key)
			if err != nil {
				t.Fatalf("%s: %v", label, err)
			}
			var parts []string
			for _, v := range views {
				if !slices.Contains(mine, v.Principal) {
					continue
				}
				line := string(v.Principal) + "=" + string(v.State)
				for _, g := range v.Grants {
					line += " grant:" + string(g.Project) + string(g.Env)
				}
				for _, r := range v.Rules {
					line += " " + r
				}
				for _, e := range v.Excepts {
					line += fmt.Sprintf(" except(%s envs%v keys%d limited=%t)", e.RuleID, e.Envs, len(e.Keys), e.KeyLimited)
				}
				parts = append(parts, line)
			}
			return label + ": " + strings.Join(parts, "; ")
		}
		var got []string
		places := []struct {
			name  string
			scope domain.Scope
		}{
			{"a1/dev", scopeEnv(orgA, prjA1, envA1)}, {"a1/prod", scopeEnv(orgA, prjA1, envProd)}, {"a1/qa", scopeEnv(orgA, prjA1, "env_wc_qa")},
			{"a2/dev", scopeEnv(orgA, prjA2, envA2)}, {"a2/prod", scopeEnv(orgA, prjA2, "env_wc_prod2")}, {"a2/only2", scopeEnv(orgA, prjA2, "env_wc_only2")},
		}
		for _, p := range places {
			for _, c := range []domain.Capability{domain.CapRead, domain.CapReveal, domain.CapRevealHistory, domain.CapEdit, domain.CapDefinitionsEdit, domain.CapManageMembers} {
				got = append(got, ask(p.name+" "+string(c), p.scope, c, ""))
			}
		}
		for _, p := range places[:3] {
			for _, c := range []domain.Capability{domain.CapReveal, domain.CapManageMembers} {
				got = append(got, ask(p.name+" "+string(c)+" db key", p.scope, c, f.dbKeyID))
			}
		}
		execRaw(t, db, "UPDATE projects SET machine_reveal = TRUE WHERE id = 'prj_a1'")
		got = append(got, ask("a1/dev reveal opted in", places[0].scope, domain.CapReveal, ""))
		want := strings.Split(strings.TrimSpace(ruleResolveAnswers), "\n")
		if !slices.Equal(got, want) {
			t.Errorf("answers:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
}

const ruleResolveAnswers = `
a1/dev read: mch_wc_bad=none; mch_wc_bot=can m_except; mch_workload=can grant:prj_a1 m_listed; usr_carol=can r1_only; usr_dave=can r2_except; usr_erin=none; usr_frank=can rall_except; usr_gina=none; usr_hank=can rall_every; usr_ivan=none
a1/dev reveal: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=can r1_reveal; usr_dave=excepted except(r1_exkeys envs[] keys0 limited=true); usr_erin=none; usr_frank=excepted except(rall_keys envs[] keys0 limited=true); usr_gina=none; usr_hank=none; usr_ivan=none
a1/dev reveal-history: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=needs-see r1_history; usr_hank=none; usr_ivan=none
a1/dev edit: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=none; usr_dave=none; usr_erin=can r2_edit; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=none
a1/dev definitions-edit: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=can rall_define; usr_hank=none; usr_ivan=none
a1/dev manage-members: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=can r2_manage; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=can u_keys u_rest
a1/prod read: mch_wc_bad=none; mch_wc_bot=excepted except(m_except envs[env_prod] keys0 limited=false); mch_workload=can grant:prj_a1; usr_carol=none; usr_dave=excepted except(r2_except envs[env_prod] keys0 limited=false); usr_erin=none; usr_frank=excepted except(rall_except envs[env_prod] keys0 limited=false); usr_gina=can rall_only; usr_hank=can rall_every; usr_ivan=none
a1/prod reveal: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=excepted except(r1_reveal envs[env_prod] keys0 limited=false); usr_dave=excepted except(r1_exkeys envs[] keys0 limited=true); usr_erin=none; usr_frank=excepted except(rall_keys envs[] keys0 limited=true); usr_gina=none; usr_hank=none; usr_ivan=needs-see r2_reveal
a1/prod reveal-history: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=can r1_history; usr_hank=none; usr_ivan=none
a1/prod edit: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=none; usr_dave=none; usr_erin=can r1_edit; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=none
a1/prod definitions-edit: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=can rall_define; usr_hank=none; usr_ivan=none
a1/prod manage-members: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=can r2_manage; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=can rall_manage; usr_ivan=excepted except(u_rest envs[env_prod] keys0 limited=true)
a1/qa read: mch_wc_bad=none; mch_wc_bot=can m_except; mch_workload=can grant:prj_a1; usr_carol=can r1_only; usr_dave=excepted except(r2_except envs[env_wc_qa] keys0 limited=false); usr_erin=none; usr_frank=can rall_except; usr_gina=none; usr_hank=can rall_every; usr_ivan=none
a1/qa reveal: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=can r1_reveal; usr_dave=excepted except(r1_exkeys envs[] keys0 limited=true); usr_erin=none; usr_frank=excepted except(rall_keys envs[env_wc_qa] keys0 limited=true); usr_gina=none; usr_hank=none; usr_ivan=none
a1/qa reveal-history: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=excepted except(r1_history envs[env_wc_qa] keys0 limited=false); usr_hank=none; usr_ivan=none
a1/qa edit: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=none; usr_dave=none; usr_erin=can r1_edit; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=none
a1/qa definitions-edit: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=can rall_define; usr_hank=none; usr_ivan=none
a1/qa manage-members: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=excepted except(r2_manage envs[env_wc_qa] keys0 limited=false); usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=excepted except(u_rest envs[] keys0 limited=true)
a2/dev read: mch_wc_bad=none; usr_carol=none; usr_dave=can r2_except; usr_erin=none; usr_frank=can rall_except; usr_gina=none; usr_hank=can rall_every; usr_ivan=none
a2/dev reveal: mch_wc_bad=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=excepted except(rall_keys envs[] keys0 limited=true); usr_gina=none; usr_hank=none; usr_ivan=none
a2/dev reveal-history: mch_wc_bad=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=none
a2/dev edit: mch_wc_bad=none; usr_carol=none; usr_dave=none; usr_erin=can r2_edit; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=none
a2/dev definitions-edit: mch_wc_bad=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=can rall_define; usr_hank=none; usr_ivan=none
a2/dev manage-members: mch_wc_bad=none; usr_carol=can r2_manage; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=none
a2/prod read: mch_wc_bad=none; usr_carol=none; usr_dave=excepted except(r2_except envs[env_wc_prod2] keys0 limited=false); usr_erin=none; usr_frank=excepted except(rall_except envs[env_wc_prod2] keys0 limited=false); usr_gina=can rall_only; usr_hank=can rall_every; usr_ivan=none
a2/prod reveal: mch_wc_bad=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=excepted except(rall_keys envs[] keys0 limited=true); usr_gina=none; usr_hank=none; usr_ivan=needs-see r2_reveal
a2/prod reveal-history: mch_wc_bad=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=none
a2/prod edit: mch_wc_bad=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=none
a2/prod definitions-edit: mch_wc_bad=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=can rall_define; usr_hank=none; usr_ivan=none
a2/prod manage-members: mch_wc_bad=none; usr_carol=can r2_manage; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=can rall_manage; usr_ivan=none
a2/only2 read: mch_wc_bad=none; usr_carol=none; usr_dave=can r2_except; usr_erin=can r2_only2; usr_frank=can rall_except; usr_gina=none; usr_hank=can rall_every; usr_ivan=none
a2/only2 reveal: mch_wc_bad=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=excepted except(rall_keys envs[] keys0 limited=true); usr_gina=none; usr_hank=none; usr_ivan=none
a2/only2 reveal-history: mch_wc_bad=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=none
a2/only2 edit: mch_wc_bad=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=none
a2/only2 definitions-edit: mch_wc_bad=none; usr_carol=none; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=excepted except(rall_define envs[env_wc_only2] keys0 limited=false); usr_hank=none; usr_ivan=none
a2/only2 manage-members: mch_wc_bad=none; usr_carol=can r2_manage; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=can rall_manage; usr_ivan=none
a1/dev reveal db key: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=can r1_reveal; usr_dave=excepted except(r1_exkeys envs[] keys1 limited=false); usr_erin=none; usr_frank=can rall_keys; usr_gina=none; usr_hank=none; usr_ivan=none
a1/dev manage-members db key: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=can r2_manage; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=can u_keys
a1/prod reveal db key: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=excepted except(r1_reveal envs[env_prod] keys0 limited=false); usr_dave=excepted except(r1_exkeys envs[] keys1 limited=false); usr_erin=none; usr_frank=needs-see rall_keys; usr_gina=none; usr_hank=none; usr_ivan=needs-see r2_reveal
a1/prod manage-members db key: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=can r2_manage; usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=can rall_manage; usr_ivan=excepted except(u_rest envs[env_prod] keys1 limited=false)
a1/qa reveal db key: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=can r1_reveal; usr_dave=excepted except(r1_exkeys envs[] keys1 limited=false); usr_erin=none; usr_frank=excepted except(rall_keys envs[env_wc_qa] keys0 limited=false); usr_gina=none; usr_hank=none; usr_ivan=none
a1/qa manage-members db key: mch_wc_bad=none; mch_wc_bot=none; mch_workload=none; usr_carol=excepted except(r2_manage envs[env_wc_qa] keys0 limited=false); usr_dave=none; usr_erin=none; usr_frank=none; usr_gina=none; usr_hank=none; usr_ivan=excepted except(u_rest envs[] keys1 limited=false)
a1/dev reveal opted in: mch_wc_bad=none; mch_wc_bot=none; mch_workload=can grant:prj_a1; usr_carol=can r1_reveal; usr_dave=excepted except(r1_exkeys envs[] keys0 limited=true); usr_erin=none; usr_frank=excepted except(rall_keys envs[] keys0 limited=true); usr_gina=none; usr_hank=none; usr_ivan=none
`

// countOf counts the statements named name.
func countOf(statements []string, name string) int {
	n := 0
	for _, s := range statements {
		if s == name {
			n++
		}
	}
	return n
}
