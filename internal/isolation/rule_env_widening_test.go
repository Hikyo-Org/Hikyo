package isolation

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// newEnvGuidance reports whether detail is the create and clone guidance
// naming the environment name: never a retry over the id the refusal rolls
// back (#1447).
func newEnvGuidance(detail, name string) bool {
	return strings.Contains(detail, "reauthenticate over the environments") && !strings.Contains(detail, "then retry") &&
		strings.Contains(detail, fmt.Sprintf("the environment %q does not exist yet", name)) &&
		strings.Contains(detail, "create it under a name no only list names, reauthenticate over it, then rename it")
}

// Environment selectors bind by name (#1447, member-access-rules ADR D3): an
// environment renamed or created to a name changes what rules reach. A gain
// (renamed out of an except, renamed or created into an only) needs a
// confirmation naming exactly who gains, from a member manager, and is
// audited; a narrowing, or a new environment an `all` rule does not except,
// needs none.

const (
	envMgr   = domain.PrincipalID("usr_envmgr")   // the custodian's environment authority plus manage-members at org_a
	envOnly  = domain.PrincipalID("usr_envonly")  // See, only prod, over prj_a1 and prj_a2
	envExcpt = domain.PrincipalID("usr_envexcpt") // See, all except prod, over prj_a1 and prj_a2
	envPin   = domain.PrincipalID("usr_envpin")   // Pin, only pinned, over prj_a2
	envMM    = domain.PrincipalID("usr_envmm")    // manage-members, only pinned, over prj_a2
)

// reachesEnv reports whether p's rules, a person's or a machine's, as the
// chokepoint reads them, reach See in env.
func reachesEnv(t *testing.T, db *store.DB, p domain.PrincipalID, env domain.Scope) bool {
	t.Helper()
	resolver := authn.NewSQLite(db.SQLiteRead())
	if db.Engine() == store.EnginePostgres {
		resolver = authn.NewPG(db.PG())
	}
	rules, err := resolver.Rules(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	machine, err := resolver.MachineRules(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	rules = append(rules, machine...)
	return slices.ContainsFunc(rules, func(r domain.Rule) bool { return r.Reaches(domain.CapRead, domain.LevelEnv, env, nil) })
}

func TestEnvironmentNamesWidenRules(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		for _, p := range []domain.PrincipalID{envMgr, envOnly, envExcpt} {
			execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+string(p)+"', 'human', "+ts+")")
		}
		for _, c := range []string{"definitions-edit", "manage-members", "read", "edit", "publish"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_em_"+c+"', 'usr_envmgr', '"+c+"', 'org_a', NULL, NULL, "+ts+")")
		}
		rules := &service.Rules{DB: db}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		byName := func(p domain.PrincipalID, mode domain.AxisMode) {
			t.Helper()
			if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: p, Capability: domain.CapRead, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{prjA1, prjA2}, EnvMode: mode, EnvNames: []string{"prod"}, KeyMode: domain.AxisAll}}); err != nil {
				t.Fatalf("rule for %s: %v", p, err)
			}
		}
		// confirmed is every widening confirmation recorded for env, in
		// order, as from>to@principals: a row with other names or other
		// principals is not filtered out.
		confirmed := func(t *testing.T, env domain.EnvID) []string {
			t.Helper()
			var out []string
			for _, row := range strings.Split(queryStrings(t, db, "SELECT payload || '\n' FROM audit_tenant_events WHERE type = 'rule.env_widening_confirmed' AND object_id = '"+string(env)+"' ORDER BY seq"), "\n") {
				if row == "" {
					continue
				}
				var names struct {
					From       *string  `json:"from_name"`
					To         string   `json:"to_name"`
					Principals []string `json:"principals"`
				}
				if err := json.Unmarshal([]byte(row), &names); err != nil {
					t.Fatalf("confirmation payload %q: %v", row, err)
				}
				if names.From == nil {
					t.Fatalf("confirmation payload %q has no from_name", row)
				}
				out = append(out, *names.From+">"+names.To+"@"+strings.Join(names.Principals, ","))
			}
			return out
		}
		refusedFor := func(t *testing.T, err error, want ...domain.PrincipalID) *service.EnvWideningError {
			t.Helper()
			var widening *service.EnvWideningError
			if !errors.As(err, &widening) || !errors.Is(err, domain.ErrConflict) {
				t.Fatalf("got %v, want an environment widening refusal", err)
			}
			if want != nil && !slices.Equal(widening.Principals, want) {
				t.Fatalf("widening names %v, want %v", widening.Principals, want)
			}
			return widening
		}
		prodA1 := scopeEnv(orgA, prjA1, envProd)
		byName(envOnly, domain.AxisOnly)

		t.Run("a_name_no_environment_could_carry_is_refused", func(t *testing.T) {
			for _, name := range []string{"prod ", "pro\u202ed"} {
				_, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: envExcpt, Capability: domain.CapRead, Org: orgA,
					Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisAll, EnvNames: []string{name}, KeyMode: domain.AxisAll}})
				if !errors.Is(err, domain.ErrInvalid) {
					t.Fatalf("rule excepting %q: %v, want invalid", name, err)
				}
			}
		})

		t.Run("a_rule_without_names_keeps_hidden_exceptions", func(t *testing.T) {
			// A client before revision 22 sees an exception only as the
			// environments carrying it, so a name no environment of a project
			// carries is hidden from it there and must not be dropped silently.
			as := service.LocalPrincipal(orgAdmin)
			spec := func(mode domain.AxisMode, names []string, projects ...domain.ProjectID) service.RuleSpec {
				return service.RuleSpec{Target: envExcpt, Capability: domain.CapEdit, Org: orgA,
					Where: domain.Where{Projects: projects, EnvMode: mode, EnvNames: names, KeyMode: domain.AxisAll}}
			}
			refused := func(t *testing.T, err error) {
				t.Helper()
				if !errors.Is(err, service.ErrRuleUnmatchedNamesDropped) {
					t.Fatalf("got %v, want the hidden exception kept", err)
				}
			}
			replace := func(held string, add service.RuleSpec) ([]service.RuleView, error) {
				return rules.Replace(ctx, as, service.ReplaceRulesSpec{Org: orgA, Target: envExcpt, Revoke: []string{held}, Create: []service.RuleSpec{add}})
			}
			// "ghost" is nowhere; prod is only in the first project, so a rule
			// over the second hides it, and so does one over both once the
			// edit keeps only the second.
			for _, c := range []struct {
				name     string
				projects []domain.ProjectID
				resend   []domain.ProjectID
			}{{"ghost", []domain.ProjectID{prjA1}, []domain.ProjectID{prjA1}}, {"prod", []domain.ProjectID{prjA2}, []domain.ProjectID{prjA2}}, {"prod", []domain.ProjectID{prjA1, prjA2}, []domain.ProjectID{prjA2}}} {
				held, err := rules.Create(ctx, as, spec(domain.AxisAll, []string{c.name}, c.projects...))
				if err != nil {
					t.Fatal(err)
				}
				_, err = replace(held.ID, spec(domain.AxisAll, nil, c.resend...))
				refused(t, err)
				// Adding a permission beside it is a plain create: refused too.
				add := spec(domain.AxisAll, nil, c.resend...)
				add.Capability = domain.CapPublish
				_, err = rules.Create(ctx, as, add)
				refused(t, err)
				views, err := replace(held.ID, spec(domain.AxisAll, []string{}, c.resend...))
				if err != nil {
					t.Fatalf("dropping %s by name explicitly: %v", c.name, err)
				}
				if err := rules.Revoke(ctx, as, orgA, views[0].ID); err != nil {
					t.Fatal(err)
				}
			}
			// An only list naming ghost, which no environment carries, shows
			// that client prod alone: replacing it by ids would drop ghost
			// unseen, so it is refused too (#1447). A plain create
			// beside it drops nothing and stands.
			held, err := rules.Create(ctx, as, spec(domain.AxisOnly, []string{"prod", "ghost"}, prjA1))
			if err != nil {
				t.Fatal(err)
			}
			old := spec(domain.AxisOnly, nil, prjA1)
			old.Where.Envs = map[domain.ProjectID][]domain.EnvID{prjA1: {envProd}}
			_, err = replace(held.ID, old)
			refused(t, err)
			beside := old
			beside.Capability = domain.CapPublish
			created, err := rules.Create(ctx, as, beside)
			if err != nil {
				t.Fatalf("an only create by ids beside the rule: %v", err)
			}
			if err := rules.Revoke(ctx, as, orgA, created.ID); err != nil {
				t.Fatal(err)
			}
			// Sent by name, dropping ghost is explicit.
			views, err := replace(held.ID, spec(domain.AxisOnly, []string{"prod"}, prjA1))
			if err != nil {
				t.Fatalf("dropping ghost by name explicitly: %v", err)
			}
			// Ids that are the whole selector still replace it.
			views, err = replace(views[0].ID, old)
			if err != nil {
				t.Fatalf("replacing an only list its ids cover without names: %v", err)
			}
			if err := rules.Revoke(ctx, as, orgA, views[0].ID); err != nil {
				t.Fatal(err)
			}
		})

		t.Run("a_narrowing_rename_needs_no_confirmation", func(t *testing.T) {
			// Later subtests expect prod, should a focused run skip the rename back.
			// t.Context() is cancelled before cleanups run.
			t.Cleanup(func() {
				restore := "UPDATE environments SET name = 'prod' WHERE id = '" + string(envProd) + "'"
				var err error
				if db.Engine() == store.EnginePostgres {
					_, err = db.PG().Exec(context.WithoutCancel(t.Context()), restore)
				} else {
					_, err = db.SQLiteWrite().ExecContext(context.WithoutCancel(t.Context()), restore)
				}
				if err != nil {
					t.Errorf("restore prod: %v", err)
				}
			})
			if !reachesEnv(t, db, envOnly, prodA1) {
				t.Fatal("the only-prod rule does not reach prod before the rename")
			}
			if _, err := envs.RenameConfirming(ctx, service.LocalPrincipal(envMgr), prodA1, "production", nil, nil); err != nil {
				t.Fatalf("narrowing rename: %v", err)
			}
			if reachesEnv(t, db, envOnly, prodA1) {
				t.Fatal("the only-prod rule still reaches the environment renamed away from prod")
			}
			if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.env_widening_confirmed'"); n != 0 {
				t.Fatalf("a narrowing rename recorded %d confirmations", n)
			}
		})

		t.Run("a_rename_into_an_only_list_needs_confirmation", func(t *testing.T) {
			// The narrowing rename above, should a focused run skip it. prod is
			// restored on the way out even if a check below fails, for the
			// subtests after it.
			defer execRaw(t, db, "UPDATE environments SET name = 'prod' WHERE id = '"+string(envProd)+"'")
			execRaw(t, db, "UPDATE environments SET name = 'production' WHERE id = '"+string(envProd)+"'")
			_, err := envs.RenameConfirming(ctx, service.LocalPrincipal(envMgr), prodA1, "prod", nil, nil)
			_ = refusedFor(t, err, envOnly)
			if reachesEnv(t, db, envOnly, prodA1) {
				t.Fatal("a refused rename still widened the rule")
			}
			if _, err := envs.RenameConfirming(ctx, service.LocalPrincipal(envMgr), prodA1, "prod", nil, []domain.PrincipalID{envOnly}); err != nil {
				t.Fatalf("confirmed rename: %v", err)
			}
			if !reachesEnv(t, db, envOnly, prodA1) || !slices.Equal(confirmed(t, envProd), []string{"production>prod@" + string(envOnly)}) {
				t.Fatal("the confirmed rename did not widen the rule with one audited confirmation")
			}
		})

		byName(envExcpt, domain.AxisAll)
		var prodA2 domain.Scope

		t.Run("a_created_environment_in_an_only_list_needs_confirmation", func(t *testing.T) {
			project := domain.Scope{Org: orgA, Project: prjA2}
			// The all-except-prod rule does not gain the new prod, so only the
			// only-prod rule's holder is named.
			_, err := envs.CreateConfirming(ctx, service.LocalPrincipal(envMgr), project, "prod", nil, nil)
			// The new environment's id rolls back with the refusal, so the
			// gain names it too.
			if gains := refusedFor(t, err, envOnly).Gains; len(gains) != 1 || gains[0].Principal != envOnly || gains[0].Capability != domain.CapRead ||
				len(gains[0].Envs) != 1 || gains[0].EnvNames[gains[0].Envs[0]] != "prod" {
				t.Fatalf("create refusal gains %+v, want one read gain for %s naming the new environment prod", gains, envOnly)
			}
			_, err = envs.CreateConfirming(ctx, service.LocalPrincipal(envMgr), project, "prod", nil, []domain.PrincipalID{envOnly, envExcpt})
			_ = refusedFor(t, err, envOnly)
			// A caller who may not manage members may not confirm, and learns
			// only how many gain.
			undisclosed := refusedFor(t, func() error {
				_, err := envs.CreateConfirming(ctx, service.LocalPrincipal(custodian), project, "prod", nil, []domain.PrincipalID{envOnly})
				return err
			}())
			if undisclosed.Count != 1 || len(undisclosed.Principals) != 0 || len(undisclosed.Gains) != 0 {
				t.Fatalf("refusal to a non-manager discloses %+v", undisclosed)
			}
			if n := queryInt(t, db, "SELECT COUNT(*) FROM environments WHERE project_id = 'prj_a2' AND name = 'prod'"); n != 0 {
				t.Fatalf("a refused create wrote %d environments", n)
			}
			env, err := envs.CreateConfirming(ctx, service.LocalPrincipal(envMgr), project, "prod", nil, []domain.PrincipalID{envOnly})
			if err != nil {
				t.Fatalf("confirmed create: %v", err)
			}
			prodA2 = scopeEnv(orgA, prjA2, domain.EnvID(env.ID))
			if !reachesEnv(t, db, envOnly, prodA2) || reachesEnv(t, db, envExcpt, prodA2) || !slices.Equal(confirmed(t, domain.EnvID(env.ID)), []string{">prod@" + string(envOnly)}) {
				t.Fatal("the confirmed create did not give exactly the only-prod rule the new prod, audited")
			}
			// The except names every prod: the first project's stays excepted too.
			if reachesEnv(t, db, envExcpt, prodA1) {
				t.Fatal("the all-except-prod rule reaches the first project's prod")
			}
			// The steps below need the prod just created, so they run under it
			// and a focused -run of either still creates it first.
			t.Run("ids_without_names_must_be_every_environment_their_names_match", func(t *testing.T) {
				// A client before revision 22 sends ids alone. prod is in both
				// projects now, so naming only the first project's would widen.
				spec := service.RuleSpec{Target: envExcpt, Capability: domain.CapEdit, Org: orgA,
					Where: domain.Where{Projects: []domain.ProjectID{prjA1, prjA2}, EnvMode: domain.AxisOnly,
						Envs: map[domain.ProjectID][]domain.EnvID{prjA1: {envProd}}, KeyMode: domain.AxisAll}}
				if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), spec); !errors.Is(err, service.ErrRuleEnvItemsStale) {
					t.Fatalf("ids naming one prod of two: %v, want stale items", err)
				}
			})
			t.Run("a_rename_out_of_an_except_list_needs_confirmation", func(t *testing.T) {
				_, err := envs.RenameConfirming(ctx, service.LocalPrincipal(envMgr), prodA2, "staging", nil, nil)
				_ = refusedFor(t, err, envExcpt)
				if _, err := envs.RenameConfirming(ctx, service.LocalPrincipal(envMgr), prodA2, "staging", nil, []domain.PrincipalID{envExcpt}); err != nil {
					t.Fatalf("confirmed rename: %v", err)
				}
				if !reachesEnv(t, db, envExcpt, prodA2) || reachesEnv(t, db, envOnly, prodA2) || !slices.Equal(confirmed(t, prodA2.Env), []string{">prod@" + string(envOnly), "prod>staging@" + string(envExcpt)}) {
					t.Fatal("renaming out of the except list did not move the reach, audited")
				}
			})
		})

		t.Run("a_rule_listed_above_the_item_bound_is_refused", func(t *testing.T) {
			// Two projects list 1 + n items each: 250 names list 502 items,
			// above MaxRuleItems.
			names := make([]string, 250)
			for i := range names {
				names[i] = fmt.Sprintf("n%03d", i)
			}
			spec := service.RuleSpec{Target: envExcpt, Capability: domain.CapEdit, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{prjA1, prjA2}, EnvMode: domain.AxisAll, EnvNames: names, KeyMode: domain.AxisAll}}
			if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), spec); !errors.Is(err, service.ErrRuleTooLarge) {
				t.Fatalf("502 listed items: %v, want too large", err)
			}
		})

		t.Run("a_created_environment_an_all_rule_does_not_except_needs_none", func(t *testing.T) {
			env, err := envs.CreateConfirming(ctx, service.LocalPrincipal(envMgr), domain.Scope{Org: orgA, Project: prjA2}, "qa", nil, nil)
			if err != nil {
				t.Fatalf("create qa: %v", err)
			}
			qa := scopeEnv(orgA, prjA2, domain.EnvID(env.ID))
			if !reachesEnv(t, db, envExcpt, qa) || reachesEnv(t, db, envOnly, qa) {
				t.Fatal("qa is not reached by exactly the all-except-prod rule")
			}
		})

		t.Run("every_environment_shaped_capability_is_counted", func(t *testing.T) {
			// Pin and manage-members (counted by its selector reach as Edit)
			// gain through an only list like See does.
			for _, held := range []struct {
				p domain.PrincipalID
				c domain.Capability
			}{{envPin, domain.CapPin}, {envMM, domain.CapManageMembers}} {
				execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+string(held.p)+"', 'human', "+ts+")")
				if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: held.p, Capability: held.c, Org: orgA,
					Where: domain.Where{Projects: []domain.ProjectID{prjA2}, EnvMode: domain.AxisOnly, EnvNames: []string{"pinned"}, KeyMode: domain.AxisAll}}); err != nil {
					t.Fatalf("%s rule: %v", held.c, err)
				}
			}
			project := domain.Scope{Org: orgA, Project: prjA2}
			_, err := envs.CreateConfirming(ctx, service.LocalPrincipal(envMgr), project, "pinned", nil, nil)
			_ = refusedFor(t, err, envMM, envPin)
			if _, err := envs.CreateConfirming(ctx, service.LocalPrincipal(envMgr), project, "pinned", nil, []domain.PrincipalID{envPin, envMM}); err != nil {
				t.Fatalf("confirmed create: %v", err)
			}
		})

		t.Run("a_cloned_environment_in_an_only_list_needs_confirmation", func(t *testing.T) {
			if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: envOnly, Capability: domain.CapRead, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{prjA1, prjA2}, EnvMode: domain.AxisOnly, EnvNames: []string{"uat"}, KeyMode: domain.AxisAll}}); err != nil {
				t.Fatalf("only-uat rule: %v", err)
			}
			project := domain.Scope{Org: orgA, Project: prjA1}
			_, _, err := envs.CloneConfirming(ctx, service.LocalPrincipal(envMgr), project, "uat", string(envProd), nil, nil)
			_ = refusedFor(t, err, envOnly)
			if n := queryInt(t, db, "SELECT COUNT(*) FROM environments WHERE project_id = 'prj_a1' AND name = 'uat'"); n != 0 {
				t.Fatalf("a refused clone wrote %d environments", n)
			}
			env, _, err := envs.CloneConfirming(ctx, service.LocalPrincipal(envMgr), project, "uat", string(envProd), nil, []domain.PrincipalID{envOnly})
			if err != nil {
				t.Fatalf("confirmed clone: %v", err)
			}
			if !reachesEnv(t, db, envOnly, scopeEnv(orgA, prjA1, domain.EnvID(env.ID))) || !slices.Equal(confirmed(t, domain.EnvID(env.ID)), []string{">uat@" + string(envOnly)}) {
				t.Fatal("the confirmed clone did not give the only-uat rule the new environment, audited")
			}
		})
	})
}

// A machine that gains reach through an environment name passes the machine
// widening gate (#1473, #1480) like a grant or rule widening.
func TestEnvironmentNameWideningGatesMachines(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		ctx := t.Context()
		execRaw(t, db, `UPDATE projects SET machine_reveal = TRUE WHERE id = 'prj_a1'`)
		// Environment create republishes, so it also needs read, edit and publish.
		for _, c := range []string{"definitions-edit", "read", "edit", "publish"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_idr_"+c+"', 'usr_idrev', '"+c+"', 'org_a', 'prj_a1', NULL, "+ts+")")
		}
		identities := identitySvc(db)
		sa, err := identities.CreateServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), "named-reader", domain.ClassAutomation)
		if err != nil {
			t.Fatal(err)
		}
		// Reveal without read reaches no plaintext; the rule's read on
		// `staging` reaches nothing until an environment is named so. The
		// reveal grant is project-wide, so a new staging is plaintext-reachable.
		// An automation credential may hold it at project depth under the
		// opt-in; seeded directly, as no fixture principal holds reveal there.
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_named_reveal', '"+string(sa.Principal)+"', 'reveal', 'org_a', 'prj_a1', NULL, "+ts+")")
		if _, err := (&service.Rules{DB: db, Auth: authWithWindow(db)}).Create(ctx, service.LocalPrincipal(identAdmin), service.RuleSpec{
			Target: sa.Principal, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"staging"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("named rule: %v", err)
		}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		dev := envScope(envA1)
		confirm := []domain.PrincipalID{sa.Principal}
		// Creating or cloning an environment the machine's rules make
		// plaintext-reachable fails closed: the gate asks for a window over the
		// new environment's id, which no session can hold before the
		// environment exists. Rename is the way (disclosed in the ADR, D3).
		// The caller may disclose project-wide, so only reauthentication is left.
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_idr_reveal_prj', 'usr_idrev', 'reveal', 'org_a', 'prj_a1', NULL, "+ts+")")
		var windowed []domain.EnvID
		for _, id := range strings.Fields(queryStrings(t, db, "SELECT id || ' ' FROM environments WHERE project_id = 'prj_a1' ORDER BY id")) {
			windowed = append(windowed, domain.EnvID(id))
		}
		windows := service.Bearer(sessionWithWindows(t, db, identRevatr, windowed...))
		// The refusal says how to get there; the CLI and the browser show it.
		var detail interface{ SafeDetail() string }
		if _, err := envs.CreateConfirming(ctx, windows, prjScope(), "staging", nil, confirm); !errors.Is(err, service.ErrReauthRequired) ||
			!errors.As(err, &detail) || !newEnvGuidance(detail.SafeDetail(), "staging") {
			t.Fatalf("create widening a machine = %v, want ErrReauthRequired saying to rename", err)
		}
		if _, _, err := envs.CloneConfirming(ctx, windows, prjScope(), "staging", string(envA1), nil, confirm); !errors.Is(err, service.ErrReauthRequired) ||
			!errors.As(err, &detail) || !newEnvGuidance(detail.SafeDetail(), "staging") {
			t.Fatalf("clone widening a machine = %v, want ErrReauthRequired saying to rename", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM environments WHERE project_id = 'prj_a1' AND name = 'staging'"); n != 0 {
			t.Fatalf("a refused create or clone wrote %d environments", n)
		}
		if _, err := envs.RenameConfirming(ctx, service.LocalPrincipal(identRevatr), dev, "staging", nil, confirm); !errors.Is(err, service.ErrReauthRequired) {
			t.Fatalf("confirmed rename widening a machine without a window = %v, want ErrReauthRequired", err)
		}
		if reachesEnv(t, db, sa.Principal, dev) {
			t.Fatal("a refused rename widened the machine")
		}
		if _, err := envs.RenameConfirming(ctx, windows, dev, "staging", nil, confirm); err != nil {
			t.Fatalf("rename under a live window: %v", err)
		}
		if !reachesEnv(t, db, sa.Principal, dev) {
			t.Fatal("the machine does not reach the renamed environment")
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'identity.grant_widened' AND object_id = '"+string(sa.Principal)+"'"); n != 1 {
			t.Fatalf("identity.grant_widened rows for the machine = %d, want 1", n)
		}
		// Deleting the environment a machine's `all` rule excepts gains it the
		// project: it must be confirmed like a person, but makes no remaining
		// environment newly plaintext-reachable, so needs no window.
		qa, err := envs.CreateConfirming(ctx, service.LocalPrincipal(identRevatr), prjScope(), "qa", nil, nil)
		if err != nil {
			t.Fatalf("create qa: %v", err)
		}
		// The rule reaches every other environment in plaintext, so its
		// creator must be able to disclose them.
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_ida_reveal_prj', '"+string(identAdmin)+"', 'reveal', 'org_a', 'prj_a1', NULL, "+ts+")")
		seedOrigins(t, db)
		adminWindows := service.Bearer(sessionWithWindows(t, db, identAdmin, windowed...))
		if _, err := (&service.Rules{DB: db, Auth: authWithWindow(db)}).Create(ctx, adminWindows, service.RuleSpec{
			Target: sa.Principal, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisAll, EnvNames: []string{"qa"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("all-except-qa rule: %v", err)
		}
		qaScope := envScope(domain.EnvID(qa.ID))
		var widening *service.EnvWideningError
		if err := envs.DeleteConfirming(ctx, service.LocalPrincipal(identRevatr), qaScope, nil); !errors.As(err, &widening) ||
			!slices.Equal(widening.Principals, confirm) {
			t.Fatalf("unconfirmed delete widening a machine = %v, want a refusal naming it", err)
		}
		project := domain.Scope{Org: orgA, Project: prjA1}
		if reachesProject(t, db, sa.Principal, project) {
			t.Fatal("the machine reaches the project while qa is excepted")
		}
		if err := envs.DeleteConfirming(ctx, service.LocalPrincipal(identRevatr), qaScope, confirm); err != nil {
			t.Fatalf("confirmed delete widening a machine without a window: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM environments WHERE id = '"+qa.ID+"'"); n != 0 {
			t.Fatalf("a confirmed delete left qa: %d rows", n)
		}
		if !reachesProject(t, db, sa.Principal, project) {
			t.Fatal("the machine does not reach the project after the confirmed delete")
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.env_widening_confirmed' AND object_id = '"+qa.ID+"'"); n != 1 {
			t.Fatalf("delete confirmations for the machine = %d, want 1", n)
		}
		// The workaround's precondition: the machine's all rule, now excepting
		// a name no environment carries, reaches a new name before and after,
		// so a create or clone under it gains nothing by name and needs neither
		// a confirmation nor a window.
		uat, err := envs.CreateConfirming(ctx, service.LocalPrincipal(identRevatr), prjScope(), "uat", nil, nil)
		if err != nil {
			t.Fatalf("create reached by the machine's all rule: %v, want no confirmation", err)
		}
		uatClone, _, err := envs.CloneConfirming(ctx, service.LocalPrincipal(identRevatr), prjScope(), "uat2", uat.ID, nil, nil)
		if err != nil {
			t.Fatalf("clone reached by the machine's all rule: %v, want no confirmation", err)
		}
		if !reachesEnv(t, db, sa.Principal, envScope(domain.EnvID(uat.ID))) || !reachesEnv(t, db, sa.Principal, envScope(domain.EnvID(uatClone.ID))) {
			t.Fatal("the machine's all rule does not reach the new environments")
		}
	})
}

// machineRace is a machine holding project-wide reveal, a create giving it
// read over the name staging, and a rename of dev to staging: run one after
// the other, the second is refused, since the creator holds no window and
// the renamer confirms no one.
type machineRace struct {
	db      *store.DB
	machine domain.PrincipalID
	dev     domain.Scope
	create  func() error
	rename  func() error
}

func newMachineRace(t *testing.T) machineRace {
	t.Helper()
	db := seededDB(t, openPostgres)
	identityFixtures(t, db)
	ctx := t.Context()
	execRaw(t, db, `UPDATE projects SET machine_reveal = TRUE WHERE id = 'prj_a1'`)
	for _, c := range []string{"definitions-edit", "read", "edit", "publish"} {
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_idr_"+c+"', 'usr_idrev', '"+c+"', 'org_a', 'prj_a1', NULL, "+ts+")")
	}
	sa, err := identitySvc(db).CreateServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), "racing-reader", domain.ClassAutomation)
	if err != nil {
		t.Fatal(err)
	}
	execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_race_reveal', '"+string(sa.Principal)+"', 'reveal', 'org_a', 'prj_a1', NULL, "+ts+")")
	// The creator may disclose project-wide and holds no window, so only
	// reauthentication refuses a create that sees a staging.
	execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_ida_reveal_prj', '"+string(identAdmin)+"', 'reveal', 'org_a', 'prj_a1', NULL, "+ts+")")
	seedOrigins(t, db)
	rules := &service.Rules{DB: db, Auth: authWithWindow(db)}
	envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
	dev := envScope(envA1)
	return machineRace{
		db: db, machine: sa.Principal, dev: dev,
		create: func() error {
			_, err := rules.Create(ctx, service.LocalPrincipal(identAdmin), service.RuleSpec{
				Target: sa.Principal, Capability: domain.CapRead, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"staging"}, KeyMode: domain.AxisAll}})
			return err
		},
		rename: func() error {
			_, err := envs.RenameConfirming(ctx, service.LocalPrincipal(identRevatr), dev, "staging", nil, nil)
			return err
		},
	}
}

// rules counts the machine's rules.
func (m machineRace) rules(t *testing.T) int64 {
	t.Helper()
	return queryInt(t, m.db, "SELECT COUNT(*) FROM rules WHERE principal_id = '"+string(m.machine)+"'")
}

// devName is the committed name of the raced environment.
func (m machineRace) devName(t *testing.T) string {
	t.Helper()
	var name string
	if err := m.db.PG().QueryRow(t.Context(), "SELECT name FROM environments WHERE id = $1", string(m.dev.Env)).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

// failedClosed fails t unless exactly one side committed and the other was
// refused by its own gate: the rename for want of confirmation, or the
// create for want of reauthentication.
func (m machineRace) failedClosed(t *testing.T, created, renamed error) {
	t.Helper()
	var widening *service.EnvWideningError
	switch {
	case created == nil && renamed == nil:
		t.Fatal("the create and the rename both committed: the machine gained the renamed environment with neither gate asked")
	case created == nil:
		if !errors.As(renamed, &widening) || !slices.Equal(widening.Principals, []domain.PrincipalID{m.machine}) {
			t.Fatalf("rename after the create = %v, want a widening refusal naming the machine", renamed)
		}
		if n := m.rules(t); n != 1 || reachesEnv(t, m.db, m.machine, m.dev) {
			t.Fatalf("after a refused rename the machine holds %d rules, or reaches dev", n)
		}
		if name := m.devName(t); name != "dev" {
			t.Fatalf("after a refused rename the environment is named %q, want dev", name)
		}
	case renamed == nil:
		if !errors.Is(created, service.ErrReauthRequired) {
			t.Fatalf("create after the rename = %v, want ErrReauthRequired", created)
		}
		if n := m.rules(t); n != 0 || reachesEnv(t, m.db, m.machine, m.dev) {
			t.Fatalf("after a refused create the machine holds %d rules, or reaches the renamed environment", n)
		}
		if name := m.devName(t); name != "staging" {
			t.Fatalf("after a committed rename the environment is named %q, want staging", name)
		}
	default:
		t.Fatalf("both refused: create %v, rename %v", created, renamed)
	}
}

// A machine rule create and a rename into its name cannot both commit
// (#1447): each side's widening check reads what the other writes, so on
// PostgreSQL the SERIALIZABLE write transactions abort one of them, and its
// retry meets its gate. No lock orders them. SQLite admits one writer at a
// time, so neither can be held mid-transaction while the other runs there.
func TestMachineRuleCreateRacingEnvironmentRenameFailsClosed(t *testing.T) {
	t.Parallel()
	postgresTestDSN(t) // PostgreSQL only: it skips when no server is configured
	// The same create and rename, one after the other: the create alone
	// commits with no window, so a gate always asking for one fails here.
	t.Run("control_create_then_rename", func(t *testing.T) {
		m := newMachineRace(t)
		created := m.create()
		if created != nil {
			t.Fatalf("the create alone, with no staging = %v, want it committed without a window", created)
		}
		m.failedClosed(t, created, m.rename())
	})
	t.Run("control_rename_then_create", func(t *testing.T) {
		m := newMachineRace(t)
		renamed := m.rename()
		if renamed != nil {
			t.Fatalf("the rename alone, with no rule = %v, want it committed unconfirmed", renamed)
		}
		m.failedClosed(t, m.create(), renamed)
	})
	// The create binds its names, then waits on the machine's principal row
	// lock, which the rename does not take, while the rename commits.
	t.Run("create_held_after_binding", func(t *testing.T) {
		m := newMachineRace(t)
		hold := func(ctx context.Context, az *authz.TxAuthorizer) error {
			return az.LockTargetPrincipal(ctx, m.machine)
		}
		var renamed error
		created := runBehindHolderThen(t, m.db, hold, func() { renamed = m.rename() }, m.create)
		if renamed != nil {
			t.Fatalf("the rename, run while the create was held: %v", renamed)
		}
		m.failedClosed(t, created, renamed)
	})
	// The rename reads its census, then waits to write the environment row,
	// locked here, while the create runs to its end or blocks on the rename.
	t.Run("rename_held_after_census", func(t *testing.T) {
		m := newMachineRace(t)
		ctx := t.Context()
		holder, err := m.db.PG().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if _, err := holder.Exec(ctx, "SELECT id FROM environments WHERE id = $1 FOR UPDATE", string(envA1)); err != nil {
			t.Fatal(err)
		}
		base := writerWaiters(t, m.db)
		renames, creates := make(chan error, 1), make(chan error, 1)
		go func() { renames <- m.rename() }()
		if done, err := awaitBlocked(t, m.db, base, renames, nil); done {
			t.Fatalf("the rename finished (%v) without waiting on the environment row: the interleaving did not occur", err)
		}
		go func() { creates <- m.create() }()
		createdFirst, created := awaitBlocked(t, m.db, base+1, creates, nil)
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		renamed := <-renames
		if !createdFirst {
			created = <-creates
		}
		t.Logf("the create ended before the rename resumed: %v", createdFirst)
		m.failedClosed(t, created, renamed)
	})
}

// Two machines gaining the same environment through one confirmed change
// spend one reauthentication decision, not one each (#1447): a
// single-decision window over the environment admits the change once, and a
// change it does not cover is still refused.
func TestEnvironmentNameWideningGatesMachinesOnOneDecision(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		ctx := t.Context()
		execRaw(t, db, `UPDATE projects SET machine_reveal = TRUE WHERE id = 'prj_a1'`)
		for _, c := range []string{"definitions-edit", "read", "edit", "publish", "reveal"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_idr_"+c+"', 'usr_idrev', '"+c+"', 'org_a', 'prj_a1', NULL, "+ts+")")
		}
		identities := identitySvc(db)
		var confirm []domain.PrincipalID
		for _, name := range []string{"named-one", "named-two"} {
			sa, err := identities.CreateServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), name, domain.ClassAutomation)
			if err != nil {
				t.Fatal(err)
			}
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_"+name+"_reveal', '"+string(sa.Principal)+"', 'reveal', 'org_a', 'prj_a1', NULL, "+ts+")")
			if _, err := (&service.Rules{DB: db, Auth: authWithWindow(db)}).Create(ctx, service.LocalPrincipal(identAdmin), service.RuleSpec{
				Target: sa.Principal, Capability: domain.CapRead, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"staging"}, KeyMode: domain.AxisAll}}); err != nil {
				t.Fatalf("named rule: %v", err)
			}
			confirm = append(confirm, sa.Principal)
		}
		slices.Sort(confirm)
		token := service.Bearer(sessionWithWindows(t, db, identRevatr))
		decide := func(id string, env domain.EnvID) { openSingleDecisionWindow(t, db, identRevatr, id, env) }
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		dev := envScope(envA1)
		decide("rw_one_decision", envA1)
		if _, err := envs.RenameConfirming(ctx, token, dev, "staging", nil, confirm); err != nil {
			t.Fatalf("a rename two machines gain through, under one decision: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM reauth_windows WHERE id = 'rw_one_decision' AND consumed_at IS NOT NULL"); n != 1 {
			t.Fatalf("the decision was consumed %d times, want 1", n)
		}
		for _, sa := range confirm {
			if !reachesEnv(t, db, sa, dev) {
				t.Fatalf("machine %s does not reach the renamed environment", sa)
			}
			if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'identity.grant_widened' AND object_id = '"+string(sa)+"'"); n != 1 {
				t.Fatalf("identity.grant_widened rows for %s = %d, want 1", sa, n)
			}
		}
		// The spent decision admits nothing more: renaming back narrows, and
		// widening both machines again is refused.
		if _, err := envs.RenameConfirming(ctx, token, dev, "dev", nil, nil); err != nil {
			t.Fatalf("rename back: %v", err)
		}
		if _, err := envs.RenameConfirming(ctx, token, dev, "staging", nil, confirm); !errors.Is(err, service.ErrReauthRequired) {
			t.Fatalf("a widening rename under a spent decision = %v, want ErrReauthRequired", err)
		}
	})
}

// One environment can be current for one gaining machine and historical-only
// for another (#1447). The gate's union keeps both classes: a caller holding
// reveal but not reveal-history is refused naming reveal-history, and with
// both it passes on one decision.
func TestEnvironmentNameWideningGatesMixedDisclosureClasses(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		ctx := t.Context()
		execRaw(t, db, `UPDATE projects SET machine_reveal = TRUE WHERE id = 'prj_a1'`)
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id = 'g_idr_rh'`) // the caller starts without reveal-history
		execRaw(t, db, `DELETE FROM grants WHERE id = 'g_idr_rh'`)
		for _, c := range []string{"definitions-edit", "read", "edit", "publish", "reveal"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_idr_"+c+"', 'usr_idrev', '"+c+"', 'org_a', 'prj_a1', NULL, "+ts+")")
		}
		identities := identitySvc(db)
		var confirm []domain.PrincipalID
		for name, disclosure := range map[string]string{"mixed-current": "reveal", "mixed-history": "reveal-history"} {
			sa, err := identities.CreateServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), name, domain.ClassAutomation)
			if err != nil {
				t.Fatal(err)
			}
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_"+name+"', '"+string(sa.Principal)+"', '"+disclosure+"', 'org_a', 'prj_a1', NULL, "+ts+")")
			if _, err := (&service.Rules{DB: db, Auth: authWithWindow(db)}).Create(ctx, service.LocalPrincipal(identAdmin), service.RuleSpec{
				Target: sa.Principal, Capability: domain.CapRead, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"staging"}, KeyMode: domain.AxisAll}}); err != nil {
				t.Fatalf("named rule: %v", err)
			}
			confirm = append(confirm, sa.Principal)
		}
		slices.Sort(confirm)
		token := service.Bearer(sessionWithWindows(t, db, identRevatr))
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		dev := envScope(envA1)
		// One decision: a gate validating current and historical access
		// separately would spend it twice and be refused the second time.
		openSingleDecisionWindow(t, db, identRevatr, "rw_mixed_decision", envA1)
		if _, err := envs.RenameConfirming(ctx, token, dev, "staging", nil, confirm); !errors.Is(err, service.ErrDisclosureAuthority) ||
			!strings.Contains(err.Error(), string(domain.CapRevealHistory)) {
			t.Fatalf("a rename one machine gains historical plaintext through, by a caller without reveal-history = %v, want ErrDisclosureAuthority naming %s", err, domain.CapRevealHistory)
		}
		for _, sa := range confirm {
			if reachesEnv(t, db, sa, dev) {
				t.Fatalf("machine %s reaches the environment after a refused rename", sa)
			}
		}
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_idr_reveal-history', 'usr_idrev', 'reveal-history', 'org_a', 'prj_a1', NULL, "+ts+")")
		if _, err := envs.RenameConfirming(ctx, token, dev, "staging", nil, confirm); err != nil {
			t.Fatalf("a rename by a caller holding both disclosure capabilities: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM reauth_windows WHERE id = 'rw_mixed_decision' AND consumed_at IS NOT NULL"); n != 1 {
			t.Fatalf("the decision was consumed %d times, want 1", n)
		}
		for _, sa := range confirm {
			if !reachesEnv(t, db, sa, dev) {
				t.Fatalf("machine %s does not reach the renamed environment", sa)
			}
		}
	})
}

// Historical plaintext is secret plaintext too: a machine gaining `read` with
// `reveal-history` through an only name is refused a create or clone, as one
// with `reveal` is.
func TestEnvironmentNameWideningRefusesHistoricalPlaintextOnCreate(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		ctx := t.Context()
		execRaw(t, db, `UPDATE projects SET machine_reveal = TRUE WHERE id = 'prj_a1'`)
		for _, c := range []string{"definitions-edit", "read", "edit", "publish", "reveal-history"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_idr_"+c+"', 'usr_idrev', '"+c+"', 'org_a', 'prj_a1', NULL, "+ts+")")
		}
		sa, err := identitySvc(db).CreateServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), "history-reader", domain.ClassAutomation)
		if err != nil {
			t.Fatal(err)
		}
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_hist_reveal', '"+string(sa.Principal)+"', 'reveal-history', 'org_a', 'prj_a1', NULL, "+ts+")")
		if _, err := (&service.Rules{DB: db, Auth: authWithWindow(db)}).Create(ctx, service.LocalPrincipal(identAdmin), service.RuleSpec{
			Target: sa.Principal, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"staging"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("named rule: %v", err)
		}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		var windowed []domain.EnvID
		for _, id := range strings.Fields(queryStrings(t, db, "SELECT id || ' ' FROM environments WHERE project_id = 'prj_a1' ORDER BY id")) {
			windowed = append(windowed, domain.EnvID(id))
		}
		windows := service.Bearer(sessionWithWindows(t, db, identRevatr, windowed...))
		confirm := []domain.PrincipalID{sa.Principal}
		var detail interface{ SafeDetail() string }
		if _, err := envs.CreateConfirming(ctx, windows, prjScope(), "staging", nil, confirm); !errors.Is(err, service.ErrReauthRequired) ||
			!errors.As(err, &detail) || !newEnvGuidance(detail.SafeDetail(), "staging") {
			t.Fatalf("create giving a machine historical plaintext = %v, want ErrReauthRequired saying to rename", err)
		}
		if _, _, err := envs.CloneConfirming(ctx, windows, prjScope(), "staging", string(envA1), nil, confirm); !errors.Is(err, service.ErrReauthRequired) ||
			!errors.As(err, &detail) || !newEnvGuidance(detail.SafeDetail(), "staging") {
			t.Fatalf("clone giving a machine historical plaintext = %v, want ErrReauthRequired saying to rename", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM environments WHERE project_id = 'prj_a1' AND name = 'staging'"); n != 0 {
			t.Fatalf("a refused create or clone wrote %d environments", n)
		}
	})
}

// A create or clone giving machines `edit` through an only name reaches no
// plaintext (#1447): it needs the confirmation and no reauthentication window,
// and audits no machine widening. One giving `read` is refused (#1630).
func TestEnvironmentNameWideningMachinesWithoutSecretPlaintext(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		ctx := t.Context()
		for _, c := range []string{"definitions-edit", "read", "edit", "publish"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_idr_"+c+"', 'usr_idrev', '"+c+"', 'org_a', 'prj_a1', NULL, "+ts+")")
		}
		// The rule creator delegates edit, so it holds it.
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_ida_edit_prj', 'usr_ident', 'edit', 'org_a', 'prj_a1', NULL, "+ts+")")
		identities := identitySvc(db)
		var confirm []domain.PrincipalID
		for _, name := range []string{"plain-editor", "clone-editor"} {
			sa, err := identities.CreateServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), name, domain.ClassAutomation)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := (&service.Rules{DB: db, Auth: authWithWindow(db)}).Create(ctx, service.LocalPrincipal(identAdmin), service.RuleSpec{
				Target: sa.Principal, Capability: domain.CapEdit, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"uat", "uat-clone"}, KeyMode: domain.AxisAll}}); err != nil {
				t.Fatalf("%s rule: %v", name, err)
			}
			confirm = append(confirm, sa.Principal)
		}
		slices.Sort(confirm)
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		// No session window anywhere: success proves the machine gate asked nothing.
		caller := service.LocalPrincipal(identRevatr)
		var widening *service.EnvWideningError
		if _, err := envs.CreateConfirming(ctx, caller, prjScope(), "uat", nil, nil); !errors.As(err, &widening) || !slices.Equal(widening.Principals, confirm) {
			t.Fatalf("unconfirmed create = %v, want a refusal naming %v", err, confirm)
		}
		created, err := envs.CreateConfirming(ctx, caller, prjScope(), "uat", nil, confirm)
		if err != nil {
			t.Fatalf("confirmed create without a window: %v", err)
		}
		if _, _, err := envs.CloneConfirming(ctx, caller, prjScope(), "uat-clone", string(envA1), nil, nil); !errors.As(err, &widening) || !slices.Equal(widening.Principals, confirm) {
			t.Fatalf("unconfirmed clone = %v, want a refusal naming %v", err, confirm)
		}
		cloned, _, err := envs.CloneConfirming(ctx, caller, prjScope(), "uat-clone", string(envA1), nil, confirm)
		if err != nil {
			t.Fatalf("confirmed clone without a window: %v", err)
		}
		for _, env := range []string{created.ID, cloned.ID} {
			if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.env_widening_confirmed' AND object_id = '"+env+"'"); n != 1 {
				t.Fatalf("confirmations for %s = %d, want 1", env, n)
			}
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'identity.grant_widened' AND object_id IN ('"+string(confirm[0])+"', '"+string(confirm[1])+"')"); n != 0 {
			t.Fatalf("identity.grant_widened rows = %d, want 0", n)
		}
		// A machine that would gain `read` in the new environment does pass the
		// gate (#1630), which no window can cover before the environment exists.
		reader, err := identities.CreateServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), "plain-reader", domain.ClassAutomation)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (&service.Rules{DB: db, Auth: authWithWindow(db)}).Create(ctx, windowedActor(t, db), service.RuleSpec{
			Target: reader.Principal, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"qa-read"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("read rule: %v", err)
		}
		// The caller has a window over every environment there is.
		var windowed []domain.EnvID
		for _, id := range strings.Fields(queryStrings(t, db, "SELECT id || ' ' FROM environments WHERE project_id = 'prj_a1' ORDER BY id")) {
			windowed = append(windowed, domain.EnvID(id))
		}
		windows := service.Bearer(sessionWithWindows(t, db, identRevatr, windowed...))
		var detail interface{ SafeDetail() string }
		if _, err := envs.CreateConfirming(ctx, windows, prjScope(), "qa-read", nil, []domain.PrincipalID{reader.Principal}); !errors.Is(err, service.ErrReauthRequired) ||
			!errors.As(err, &detail) || !newEnvGuidance(detail.SafeDetail(), "qa-read") {
			t.Fatalf("create giving a machine read = %v, want ErrReauthRequired saying to rename", err)
		}
		if _, _, err := envs.CloneConfirming(ctx, windows, prjScope(), "qa-read", string(envA1), nil, []domain.PrincipalID{reader.Principal}); !errors.Is(err, service.ErrReauthRequired) ||
			!errors.As(err, &detail) || !newEnvGuidance(detail.SafeDetail(), "qa-read") {
			t.Fatalf("clone giving a machine read = %v, want ErrReauthRequired saying to rename", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM environments WHERE project_id = 'prj_a1' AND name = 'qa-read'"); n != 0 {
			t.Fatalf("a refused create or clone wrote %d environments", n)
		}
	})
}

// D7 with environment names (#1446, #1447): an all-projects rule also
// reaches projects created later, so its names must be held over the
// future-project witness too, by an org grant or another all-projects rule
// whose names contain them. Rules naming today's projects never do.
func TestAllProjectsRulesFutureProjectsHoldNames(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedAllProjectsFixture(t, db)
		ctx := t.Context()
		const mgr = domain.PrincipalID("usr_apnamed")
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('usr_apnamed', 'human', "+ts+")")
		p1, p2 := f.newProject(t, "one"), f.newProject(t, "two")
		named := func(where domain.Where, names ...string) domain.Where {
			where.EnvMode, where.EnvNames = domain.AxisOnly, names
			return where
		}
		give := func(c domain.Capability, where domain.Where) string {
			t.Helper()
			spec := service.RuleSpec{Target: mgr, Capability: c, Org: orgAP, Where: where}
			if where.AllProjects {
				spec = claimAll(t, db, spec)
			}
			view, err := f.rules.Create(ctx, service.LocalPrincipal(apAdmin), spec)
			if err != nil {
				t.Fatalf("give %s: %v", c, err)
			}
			return view.ID
		}
		create := func(names ...string) error {
			_, err := f.rules.Create(ctx, service.LocalPrincipal(mgr), claimAll(t, db, service.RuleSpec{Target: apHolder, Capability: domain.CapRead, Org: orgAP,
				Where: named(allProjectsWhere(domain.AxisAll), names...)}))
			return err
		}
		give(domain.CapManageMembers, allProjectsWhere(domain.AxisAll))
		// See on prod in every current project, by project-bound rule: the
		// current projects are held, the future-project witness is not.
		bound := give(domain.CapRead, named(domain.Where{Projects: []domain.ProjectID{p1, p2}, KeyMode: domain.AxisAll}, "prod"))
		if err := create("prod"); !errors.Is(err, service.ErrGrantorLacksCapability) {
			t.Fatalf("all-projects prod rule from project-bound prod = %v, want ErrGrantorLacksCapability", err)
		}
		// Positive control: the same rules hold prod in the current projects.
		if _, err := f.rules.Create(ctx, service.LocalPrincipal(mgr), service.RuleSpec{Target: apHolder, Capability: domain.CapRead, Org: orgAP,
			Where: named(domain.Where{Projects: []domain.ProjectID{p1, p2}, KeyMode: domain.AxisAll}, "prod")}); err != nil {
			t.Fatalf("project-bound prod rule from project-bound prod: %v", err)
		}
		if err := f.rules.Revoke(ctx, service.LocalPrincipal(apAdmin), orgAP, bound); err != nil {
			t.Fatal(err)
		}
		give(domain.CapRead, named(allProjectsWhere(domain.AxisAll), "prod"))
		if err := create("prod"); err != nil {
			t.Fatalf("all-projects prod rule from all-projects prod: %v", err)
		}
		if err := create("dev"); !errors.Is(err, service.ErrGrantorLacksCapability) {
			t.Fatalf("all-projects dev rule from all-projects prod = %v, want ErrGrantorLacksCapability", err)
		}
	})
}

// The v1 selector bound counts names (#1447): an all-projects rule lists
// projects * (1 + folders + names) items.
func TestAllProjectsRulesBoundCountsNames(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedAllProjectsFixture(t, db)
		ctx := t.Context()
		spec := func(names ...string) service.RuleSpec {
			w := allProjectsWhere(domain.AxisAll)
			w.EnvMode, w.EnvNames = domain.AxisOnly, names
			return claimAll(t, db, service.RuleSpec{Target: apHolder, Capability: domain.CapRead, Org: orgAP, Where: w})
		}
		// One name: 2 items per project, so 250 projects list 500 and 251 list 502.
		projects := domain.MaxRuleItems / 2
		seedBoundProjects(t, db, projects-1)
		if _, err := f.rules.Create(ctx, service.LocalPrincipal(apAdmin), spec("prod")); err != nil {
			t.Fatalf("one-name rule over %d projects: %v", projects-1, err)
		}
		f.newProject(t, "at-the-bound")
		if _, err := f.projects.Create(ctx, service.LocalPrincipal(apAdmin), orgAP, "past-the-bound"); !errors.Is(err, service.ErrProjectAboveAllProjectsRules) {
			t.Fatalf("project %d under a one-name rule = %v, want ErrProjectAboveAllProjectsRules", projects+1, err)
		}
		if _, err := f.rules.Create(ctx, service.LocalPrincipal(apAdmin), spec("prod", "dev")); !errors.Is(err, service.ErrRuleAllProjectsTooLarge) {
			t.Fatalf("two-name rule over %d projects = %v, want ErrRuleAllProjectsTooLarge", projects, err)
		}
	})
}

// An old client's create of one environment id per project is bounded by the
// names those ids carry, not one per id: 30 projects' prod list 60 items.
func TestRuleCreateBoundCountsDerivedNames(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedAllProjectsFixture(t, db)
		have := int(queryInt(t, db, "SELECT COUNT(*) FROM projects WHERE org_id = 'org_ap'"))
		seedBoundProjects(t, db, have+30)
		w := domain.Where{EnvMode: domain.AxisOnly, Envs: map[domain.ProjectID][]domain.EnvID{}, KeyMode: domain.AxisAll}
		var rows []string
		for i := range 30 {
			project := domain.ProjectID(fmt.Sprintf("prj_bound_%04d", have+i))
			env := domain.EnvID("env_bound_" + string(project))
			w.Projects = append(w.Projects, project)
			w.Envs[project] = []domain.EnvID{env}
			rows = append(rows, fmt.Sprintf("('%s', 'org_ap', '%s', 'prod', '', %s, 0)", env, project, ts))
		}
		execRaw(t, db, "INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES "+strings.Join(rows, ", "))
		view, err := f.rules.Create(t.Context(), service.LocalPrincipal(apAdmin), service.RuleSpec{Target: apHolder, Capability: domain.CapRead, Org: orgAP, Where: w})
		if err != nil {
			t.Fatalf("ids naming prod in 30 projects: %v", err)
		}
		if !slices.Equal(view.Where.EnvNames, []string{"prod"}) {
			t.Fatalf("stored names %v, want [prod]", view.Where.EnvNames)
		}
	})
}

// A definitions apply renaming or creating environments widens rules like the
// single operations, confirmed by the apply's ConfirmWidening (#1447).
func TestDefinitionsApplyEnvironmentNameWidening(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		const reader = domain.PrincipalID("usr_envplan")
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('usr_envplan', 'human', "+ts+")")
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_alice_mm', 'usr_alice', 'manage-members', 'org_a', NULL, NULL, "+ts+")")
		f := seedDefinitionsProject(t, db, "envnames", true)
		if _, err := (&service.Rules{DB: db}).Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: reader, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{f.project}, EnvMode: domain.AxisOnly, EnvNames: []string{"uat"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("only-uat rule: %v", err)
		}
		svc := definitionsService(t, db)
		bundle := parseDefinitions(t, exportDefinitions(t, svc, f))
		bundle.Environments[0].Name = "uat"
		plan := planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
		var widening *service.EnvWideningError
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{}); !errors.As(err, &widening) || !slices.Equal(widening.Principals, []domain.PrincipalID{reader}) {
			t.Fatalf("unconfirmed widening apply = %v, want a refusal naming %s", err, reader)
		}
		if reachesEnv(t, db, reader, f.envScope()) {
			t.Fatal("a refused apply widened the rule")
		}
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{ConfirmWidening: []domain.PrincipalID{reader}}); err != nil {
			t.Fatalf("confirmed apply: %v", err)
		}
		if !reachesEnv(t, db, reader, f.envScope()) {
			t.Fatal("the confirmed apply did not give the only-uat rule the renamed environment")
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.env_widening_confirmed' AND object_id = '"+string(f.env)+"'"); n != 1 {
			t.Fatalf("confirmations recorded = %d, want 1", n)
		}
	})
}

// reachesProject reports whether p's rules, a person's or a machine's, as
// the chokepoint reads them, reach See at project level: every environment.
func reachesProject(t *testing.T, db *store.DB, p domain.PrincipalID, project domain.Scope) bool {
	t.Helper()
	resolver := authn.NewSQLite(db.SQLiteRead())
	if db.Engine() == store.EnginePostgres {
		resolver = authn.NewPG(db.PG())
	}
	rules, err := resolver.Rules(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	machine, err := resolver.MachineRules(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	rules = append(rules, machine...)
	return slices.ContainsFunc(rules, func(r domain.Rule) bool { return r.Reaches(domain.CapRead, domain.LevelProject, project, nil) })
}

// Deleting the environment an `all, except` rule names fails closed (#1447,
// ADR owner decision 2026-11-27): the rule would reach the rest of the
// project, so the delete is refused naming who gains until a member manager
// confirms exactly them. The rule keeps the name, so a later environment of
// that name is excepted again without a confirmation.
func TestEnvironmentDeleteWideningExceptRules(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		for _, p := range []domain.PrincipalID{envMgr, envExcpt} {
			execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+string(p)+"', 'human', "+ts+")")
		}
		for _, c := range []string{"definitions-edit", "manage-members", "read", "edit", "publish"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_em_"+c+"', 'usr_envmgr', '"+c+"', 'org_a', NULL, NULL, "+ts+")")
		}
		rules := &service.Rules{DB: db}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: envExcpt, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisAll, EnvNames: []string{"prod"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("all-except-prod rule: %v", err)
		}
		project := domain.Scope{Org: orgA, Project: prjA1}
		prod := scopeEnv(orgA, prjA1, envProd)
		if reachesProject(t, db, envExcpt, project) || reachesEnv(t, db, envExcpt, prod) {
			t.Fatal("the all-except-prod rule reaches past its exception before the delete")
		}
		var widening *service.EnvWideningError
		err := envs.DeleteConfirming(ctx, service.LocalPrincipal(envMgr), prod, nil)
		if !errors.As(err, &widening) || !errors.Is(err, domain.ErrConflict) || !widening.Deleting ||
			!slices.Equal(widening.Principals, []domain.PrincipalID{envExcpt}) || !strings.Contains(widening.SafeDetail(), `deleting the environment "prod"`) {
			t.Fatalf("unconfirmed delete = %v, want a delete widening refusal naming %s", err, envExcpt)
		}
		// A caller who may not manage members may not confirm, and learns
		// only how many gain.
		err = envs.DeleteConfirming(ctx, service.LocalPrincipal(custodian), prod, []domain.PrincipalID{envExcpt})
		if !errors.As(err, &widening) || widening.Count != 1 || len(widening.Principals) != 0 || len(widening.Gains) != 0 {
			t.Fatalf("non-manager confirmation = %v (%+v), want a count-only refusal", err, widening)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM environments WHERE id = '"+string(envProd)+"'"); n != 1 || reachesProject(t, db, envExcpt, project) {
			t.Fatal("a refused delete removed the environment or widened the rule")
		}
		if err := envs.DeleteConfirming(ctx, service.LocalPrincipal(envMgr), prod, []domain.PrincipalID{envExcpt}); err != nil {
			t.Fatalf("confirmed delete: %v", err)
		}
		if !reachesProject(t, db, envExcpt, project) {
			t.Fatal("the confirmed delete did not widen the rule to the project")
		}
		// Every confirmation of the deleted environment, unfiltered: exactly
		// one, naming prod as the old name and no new one.
		confirmations := "FROM audit_tenant_events WHERE type = 'rule.env_widening_confirmed' AND object_id = '" + string(envProd) + "'"
		if n := queryInt(t, db, "SELECT COUNT(*) "+confirmations); n != 1 {
			t.Fatalf("delete confirmations recorded = %d, want 1", n)
		}
		var names struct {
			From       *string              `json:"from_name"`
			To         *string              `json:"to_name"`
			Principals []domain.PrincipalID `json:"principals"`
		}
		if payload := queryStrings(t, db, "SELECT payload "+confirmations); json.Unmarshal([]byte(payload), &names) != nil ||
			names.From == nil || *names.From != "prod" || names.To == nil || *names.To != "" || !slices.Equal(names.Principals, []domain.PrincipalID{envExcpt}) {
			t.Fatalf("delete confirmation payload = %s, want from_name prod, an empty to_name and principals [%s]", payload, envExcpt)
		}
		// The rule kept the name: a new prod is excepted again, a narrowing
		// that needs no confirmation.
		env, err := envs.CreateConfirming(ctx, service.LocalPrincipal(envMgr), project, "prod", nil, nil)
		if err != nil {
			t.Fatalf("re-creating prod: %v", err)
		}
		if reachesProject(t, db, envExcpt, project) || reachesEnv(t, db, envExcpt, scopeEnv(orgA, prjA1, domain.EnvID(env.ID))) {
			t.Fatal("the re-created prod is not excepted again")
		}
		// Deleting an environment no rule excepts needs none.
		if err := envs.DeleteConfirming(ctx, service.LocalPrincipal(envMgr), scopeEnv(orgA, prjA1, "env_a1"), nil); err != nil {
			t.Fatalf("deleting dev: %v", err)
		}
	})
}

// A definitions apply deleting the environment an `all, except` rule names
// fails closed like the single delete (#1447).
func TestDefinitionsApplyEnvironmentDeleteWidening(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		const reader = domain.PrincipalID("usr_envplan")
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('usr_envplan', 'human', "+ts+")")
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_alice_mm', 'usr_alice', 'manage-members', 'org_a', NULL, NULL, "+ts+")")
		f := seedDefinitionsProject(t, db, "envdel", true)
		execRaw(t, db, fmt.Sprintf("INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_def_envdel_prod', 'org_a', '%s', 'prod', '', %s, 1)", f.project, ts))
		if _, err := (&service.Rules{DB: db}).Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: reader, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{f.project}, EnvMode: domain.AxisAll, EnvNames: []string{"prod"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("all-except-prod rule: %v", err)
		}
		svc := definitionsService(t, db)
		bundle := parseDefinitions(t, exportDefinitions(t, svc, f))
		bundle.Environments = slices.DeleteFunc(bundle.Environments, func(e definitions.Environment) bool { return e.Name == "prod" })
		// A harmless rename beside it: the refusal names the delete.
		bundle.Environments[0].Name = "qa"
		plan := planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
		project := domain.Scope{Org: orgA, Project: f.project}
		var widening *service.EnvWideningError
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{AllowDelete: true}); !errors.As(err, &widening) ||
			!widening.Deleting || !slices.Equal(widening.Principals, []domain.PrincipalID{reader}) {
			t.Fatalf("unconfirmed deleting apply = %v, want a delete refusal naming %s", err, reader)
		}
		if reachesProject(t, db, reader, project) {
			t.Fatal("a refused apply widened the rule")
		}
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{AllowDelete: true, ConfirmWidening: []domain.PrincipalID{reader}}); err != nil {
			t.Fatalf("confirmed apply: %v", err)
		}
		if !reachesProject(t, db, reader, project) {
			t.Fatal("the confirmed apply did not widen the rule to the project")
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.env_widening_confirmed' AND object_id = 'env_def_envdel_prod'"); n != 1 {
			t.Fatalf("confirmations recorded = %d, want 1", n)
		}
		// The harmless rename caused nothing and records no confirmation.
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.env_widening_confirmed'"); n != 1 {
			t.Fatalf("confirmations recorded across the plan = %d, want only the delete's", n)
		}
	})
}

// A definitions plan whose changes widen only together (#1447): deleting
// prod or staging alone leaves the other excepted, so the refusal names the
// plan rather than a change, and the confirmation is recorded once, on a
// delete, not on the harmless rename beside them.
func TestDefinitionsApplyEnvironmentChangesWidenTogether(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		const reader = domain.PrincipalID("usr_envplan")
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('usr_envplan', 'human', "+ts+")")
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_alice_mm', 'usr_alice', 'manage-members', 'org_a', NULL, NULL, "+ts+")")
		f := seedDefinitionsProject(t, db, "envboth", true)
		for i, name := range []string{"prod", "staging"} {
			execRaw(t, db, fmt.Sprintf("INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_def_envboth_%s', 'org_a', '%s', '%s', '', %s, %d)", name, f.project, name, ts, i+1))
		}
		if _, err := (&service.Rules{DB: db}).Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: reader, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{f.project}, EnvMode: domain.AxisAll, EnvNames: []string{"prod", "staging"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("all-except-prod-and-staging rule: %v", err)
		}
		svc := definitionsService(t, db)
		bundle := parseDefinitions(t, exportDefinitions(t, svc, f))
		bundle.Environments = slices.DeleteFunc(bundle.Environments, func(e definitions.Environment) bool { return e.Name == "prod" || e.Name == "staging" })
		bundle.Environments[0].Name = "qa"
		plan := planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
		var widening *service.EnvWideningError
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{AllowDelete: true}); !errors.As(err, &widening) ||
			!widening.Plan || widening.EnvName != "" || !slices.Equal(widening.Principals, []domain.PrincipalID{reader}) ||
			!strings.HasPrefix(widening.SafeDetail(), "this plan's changes widen access") {
			t.Fatalf("unconfirmed apply = %v, want a plan-level refusal naming %s", err, reader)
		}
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{AllowDelete: true, ConfirmWidening: []domain.PrincipalID{reader}}); err != nil {
			t.Fatalf("confirmed apply: %v", err)
		}
		if !reachesProject(t, db, reader, domain.Scope{Org: orgA, Project: f.project}) {
			t.Fatal("the confirmed apply did not widen the rule to the project")
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.env_widening_confirmed'"); n != 1 {
			t.Fatalf("confirmations recorded = %d, want one for the plan", n)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.env_widening_confirmed' AND object_id IN ('env_def_envboth_prod', 'env_def_envboth_staging')"); n != 1 {
			t.Fatal("the plan's confirmation is not recorded on a delete")
		}
	})
}

// The delete census across rule shapes (#1447): an exception still bound by
// another name keeps the rule from the project, the confirmation must be the
// exact set, an all-projects rule widens like a named-project one, and a
// definitions apply that deletes an excepted environment while renaming
// another to its name narrows.
func TestEnvironmentDeleteWideningShapes(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		for _, p := range []domain.PrincipalID{envMgr, envExcpt, envOnly} {
			execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+string(p)+"', 'human', "+ts+")")
		}
		for _, c := range []string{"definitions-edit", "manage-members", "read", "edit", "publish"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_em_"+c+"', 'usr_envmgr', '"+c+"', 'org_a', NULL, NULL, "+ts+")")
		}
		rules := &service.Rules{DB: db}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		as := service.LocalPrincipal(envMgr)
		except := func(t *testing.T, p domain.PrincipalID, names ...string) {
			t.Helper()
			if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: p, Capability: domain.CapRead, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisAll, EnvNames: names, KeyMode: domain.AxisAll}}); err != nil {
				t.Fatalf("rule for %s: %v", p, err)
			}
		}
		refused := func(t *testing.T, err error, want ...domain.PrincipalID) {
			t.Helper()
			var widening *service.EnvWideningError
			if !errors.As(err, &widening) || !widening.Deleting || !slices.Equal(widening.Principals, want) {
				t.Fatalf("got %v, want a delete refusal naming %v", err, want)
			}
		}

		t.Run("exceptions_left_and_the_exact_set", func(t *testing.T) {
			except(t, envExcpt, "prod", "dev")
			except(t, envOnly, "dev")
			// dev still carries an exception of envExcpt's rule: no gain.
			if err := envs.DeleteConfirming(ctx, as, scopeEnv(orgA, prjA1, envProd), nil); err != nil {
				t.Fatalf("deleting prod while dev is excepted too: %v", err)
			}
			dev := scopeEnv(orgA, prjA1, "env_a1")
			refused(t, envs.DeleteConfirming(ctx, as, dev, nil), envExcpt, envOnly)
			for _, wrong := range [][]domain.PrincipalID{{envExcpt}, {envExcpt, envOnly, envMgr}} {
				refused(t, envs.DeleteConfirming(ctx, as, dev, wrong), envExcpt, envOnly)
			}
			if err := envs.DeleteConfirming(ctx, as, dev, []domain.PrincipalID{envOnly, envExcpt, envOnly}); err != nil {
				t.Fatalf("exact confirmation, unordered and repeated: %v", err)
			}
			if !reachesProject(t, db, envExcpt, domain.Scope{Org: orgA, Project: prjA1}) {
				t.Fatal("the confirmed delete did not widen the rule")
			}
		})

		t.Run("an_all_projects_rule", func(t *testing.T) {
			f := seedAllProjectsFixture(t, db)
			for _, c := range []string{"definitions-edit", "manage-members", "read", "edit", "publish"} {
				execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_apm_"+c+"', 'usr_envmgr', '"+c+"', 'org_ap', NULL, NULL, "+ts+")")
			}
			seedOrigins(t, db)
			p1 := f.newProject(t, "one")
			project := domain.Scope{Org: orgAP, Project: p1}
			prod, err := envs.CreateConfirming(ctx, as, project, "prod", nil, nil)
			if err != nil {
				t.Fatalf("create prod: %v", err)
			}
			if _, err := envs.CreateConfirming(ctx, as, project, "dev", nil, nil); err != nil {
				t.Fatalf("create dev: %v", err)
			}
			w := allProjectsWhere(domain.AxisAll)
			w.EnvNames = []string{"prod"}
			if _, err := f.rules.Create(ctx, service.LocalPrincipal(apAdmin), claimAll(t, db, service.RuleSpec{Target: apHolder, Capability: domain.CapRead, Org: orgAP, Where: w})); err != nil {
				t.Fatalf("all-projects all-except-prod rule: %v", err)
			}
			prodScope := domain.Scope{Org: orgAP, Project: p1, Env: domain.EnvID(prod.ID)}
			refused(t, envs.DeleteConfirming(ctx, as, prodScope, nil), apHolder)
			if err := envs.DeleteConfirming(ctx, as, prodScope, []domain.PrincipalID{apHolder}); err != nil {
				t.Fatalf("confirmed delete: %v", err)
			}
			if !reachesProject(t, db, apHolder, project) {
				t.Fatal("the confirmed delete did not widen the all-projects rule")
			}
		})
	})
}

// A definitions apply deleting the excepted environment while renaming
// another to its name only narrows: no confirmation (#1447).
func TestDefinitionsApplyEnvironmentDeleteAndRenameNarrows(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		const reader = domain.PrincipalID("usr_envplan")
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('usr_envplan', 'human', "+ts+")")
		f := seedDefinitionsProject(t, db, "envswap", true)
		execRaw(t, db, fmt.Sprintf("INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_def_envswap_prod', 'org_a', '%s', 'prod', '', %s, 1)", f.project, ts))
		if _, err := (&service.Rules{DB: db}).Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: reader, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{f.project}, EnvMode: domain.AxisAll, EnvNames: []string{"prod"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("all-except-prod rule: %v", err)
		}
		svc := definitionsService(t, db)
		bundle := parseDefinitions(t, exportDefinitions(t, svc, f))
		bundle.Environments = slices.DeleteFunc(bundle.Environments, func(e definitions.Environment) bool { return e.Name == "prod" })
		bundle.Environments[0].Name = "prod"
		plan := planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{AllowDelete: true}); err != nil {
			t.Fatalf("narrowing apply: %v", err)
		}
		if reachesProject(t, db, reader, domain.Scope{Org: orgA, Project: f.project}) || reachesEnv(t, db, reader, f.envScope()) {
			t.Fatal("the renamed prod is not excepted")
		}
		// The apply deleted the first prod and renamed dev, rather than
		// leaving them as they were.
		if got, want := queryStrings(t, db, "SELECT id || '=' || name FROM environments WHERE project_id = '"+string(f.project)+"'"), f.env+"=prod"; got != want {
			t.Fatalf("environments after the apply = %s, want %s", got, want)
		}
	})
}

// A rename that gives a principal other keys of an environment it already
// reaches through another rule widens too (#1447): the census keeps each
// key-narrowed rule's key selector rather than counting the environment once.
func TestEnvironmentRenameWideningKeepsKeySelectors(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		for _, p := range []domain.PrincipalID{envMgr, envExcpt} {
			execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+string(p)+"', 'human', "+ts+")")
		}
		for _, c := range []string{"definitions-edit", "manage-members", "read", "edit", "publish"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_em_"+c+"', 'usr_envmgr', '"+c+"', 'org_a', NULL, NULL, "+ts+")")
		}
		rules := &service.Rules{DB: db}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		edit := func(mode domain.AxisMode, names []string, folder string) {
			t.Helper()
			w := domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: mode, EnvNames: names, KeyMode: domain.AxisOnly,
				Keys: map[domain.ProjectID][]domain.RuleKeyItem{prjA1: {folderItem(folder)}}}
			if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: envExcpt, Capability: domain.CapEdit, Org: orgA, Where: w}); err != nil {
				t.Fatalf("edit rule over %s: %v", folder, err)
			}
		}
		edit(domain.AxisAll, nil, "shared")
		edit(domain.AxisOnly, []string{"qa"}, "restricted")
		dev := scopeEnv(orgA, prjA1, "env_a1")
		var widening *service.EnvWideningError
		_, err := envs.RenameConfirming(ctx, service.LocalPrincipal(envMgr), dev, "qa", nil, nil)
		if !errors.As(err, &widening) || !slices.Equal(widening.Principals, []domain.PrincipalID{envExcpt}) {
			t.Fatalf("renaming dev into the restricted rule's qa = %v, want a refusal naming %s", err, envExcpt)
		}
		// The one gain is edit of dev over the restricted folder: not the whole
		// of dev, and not shared, which every environment holds already.
		if len(widening.Gains) != 1 {
			t.Fatalf("rename gains = %+v, want exactly edit of dev over folder restricted", widening.Gains)
		}
		if g := widening.Gains[0]; g.Principal != envExcpt || g.Capability != domain.CapEdit || !slices.Equal(g.Envs, []domain.EnvID{"env_a1"}) ||
			g.Keys == nil || g.Keys.Project != prjA1 || g.Keys.Mode != domain.AxisOnly || !slices.Equal(g.Keys.Items, []domain.RuleKeyItem{folderItem("restricted")}) {
			t.Fatalf("rename gain = %+v, want edit of dev over folder restricted", g)
		}
		if _, err := envs.RenameConfirming(ctx, service.LocalPrincipal(envMgr), dev, "qa", nil, []domain.PrincipalID{envExcpt}); err != nil {
			t.Fatalf("confirmed rename: %v", err)
		}
		// The same selector held already in every environment gains nothing.
		edit(domain.AxisAll, nil, "restricted")
		if _, err := envs.RenameConfirming(ctx, service.LocalPrincipal(envMgr), dev, "dev", nil, nil); err != nil {
			t.Fatalf("renaming back: %v", err)
		}
		if _, err := envs.RenameConfirming(ctx, service.LocalPrincipal(envMgr), dev, "qa", nil, nil); err != nil {
			t.Fatalf("renaming into qa with the restricted keys held everywhere: %v, want no confirmation", err)
		}
		// Reach over every key in every environment holds any selector.
		if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: envExcpt, Capability: domain.CapEdit, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("every-key edit rule: %v", err)
		}
		edit(domain.AxisOnly, []string{"qa"}, "other")
		if _, err := envs.RenameConfirming(ctx, service.LocalPrincipal(envMgr), dev, "dev", nil, nil); err != nil {
			t.Fatalf("renaming back: %v", err)
		}
		if _, err := envs.RenameConfirming(ctx, service.LocalPrincipal(envMgr), dev, "qa", nil, nil); err != nil {
			t.Fatalf("renaming into qa with every key held everywhere: %v, want no confirmation", err)
		}
	})
}

// Changes of one definitions plan that widen for different principals each
// record only their own gainers, and the refusal names the plan rather than
// one change; so does a plan whose key move and environment rename both widen
// (#1447).
func TestDefinitionsApplyIndependentWidenings(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		const excepting, onlyQA, mover = domain.PrincipalID("usr_envplan"), domain.PrincipalID("usr_envqa"), domain.PrincipalID("usr_envmove")
		for _, p := range []domain.PrincipalID{excepting, onlyQA, mover} {
			execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+string(p)+"', 'human', "+ts+")")
		}
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_alice_mm', 'usr_alice', 'manage-members', 'org_a', NULL, NULL, "+ts+")")
		rules := &service.Rules{DB: db}
		svc := definitionsService(t, db)
		read := func(t *testing.T, target domain.PrincipalID, project domain.ProjectID, mode domain.AxisMode, names ...string) {
			t.Helper()
			if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: target, Capability: domain.CapRead, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{project}, EnvMode: mode, EnvNames: names, KeyMode: domain.AxisAll}}); err != nil {
				t.Fatalf("rule for %s: %v", target, err)
			}
		}
		renamed := func(t *testing.T, f definitionsFixture, moveKey bool) service.PlanView {
			t.Helper()
			bundle := parseDefinitions(t, exportDefinitions(t, svc, f))
			for i := range bundle.Environments {
				bundle.Environments[i].Name = map[string]string{"prod": "production", "dev": "qa"}[bundle.Environments[i].Name]
			}
			if moveKey {
				for i := range bundle.Keys {
					bundle.Keys[i].FolderPath = "moved"
				}
			}
			return planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
		}
		planRefused := func(t *testing.T, f definitionsFixture, plan service.PlanView, want ...domain.PrincipalID) {
			t.Helper()
			var widening *service.EnvWideningError
			if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{AllowDelete: true}); !errors.As(err, &widening) ||
				!widening.Plan || !slices.Equal(widening.Principals, want) {
				t.Fatalf("unconfirmed apply = %v, want a plan-level refusal naming %v", err, want)
			}
			if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{AllowDelete: true, ConfirmWidening: want}); err != nil {
				t.Fatalf("confirmed apply: %v", err)
			}
		}

		// confirmedOnly asserts env has exactly one confirmation, naming exactly want.
		confirmedOnly := func(t *testing.T, env string, want ...domain.PrincipalID) {
			t.Helper()
			q := "FROM audit_tenant_events WHERE type = 'rule.env_widening_confirmed' AND object_id = '" + env + "'"
			if n := queryInt(t, db, "SELECT COUNT(*) "+q); n != 1 {
				t.Fatalf("confirmations on %s = %d, want 1", env, n)
			}
			var payload struct {
				Principals []domain.PrincipalID `json:"principals"`
			}
			if err := json.Unmarshal([]byte(queryString(t, db, "SELECT payload "+q)), &payload); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(payload.Principals, want) {
				t.Fatalf("confirmation on %s names %v, want %v", env, payload.Principals, want)
			}
		}

		t.Run("two_renames", func(t *testing.T) {
			f := seedDefinitionsProject(t, db, "envtwo", true)
			execRaw(t, db, fmt.Sprintf("INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_def_envtwo_prod', 'org_a', '%s', 'prod', '', %s, 1)", f.project, ts))
			read(t, excepting, f.project, domain.AxisAll, "prod")
			read(t, onlyQA, f.project, domain.AxisOnly, "qa")
			planRefused(t, f, renamed(t, f, false), excepting, onlyQA)
			confirmedOnly(t, "env_def_envtwo_prod", excepting)
			confirmedOnly(t, string(f.env), onlyQA)
		})

		// The rename alone gains qa's environment; the project needs the
		// delete too. That project gain is the plan's, recorded on the delete,
		// though the same principal's environment gain is the rename's.
		t.Run("a_project_gain_beside_an_environment_gain", func(t *testing.T) {
			f := seedDefinitionsProject(t, db, "envjoint", true)
			execRaw(t, db, fmt.Sprintf("INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_def_envjoint_prod', 'org_a', '%s', 'prod', '', %s, 1)", f.project, ts))
			read(t, excepting, f.project, domain.AxisAll, "prod", "dev")
			bundle := parseDefinitions(t, exportDefinitions(t, svc, f))
			bundle.Environments = slices.DeleteFunc(bundle.Environments, func(e definitions.Environment) bool { return e.Name == "prod" })
			bundle.Environments[0].Name = "qa"
			plan := planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
			// The refusal shows the manager both scopes: the project gain is
			// not merged into the environment gain of the same capability.
			var widening *service.EnvWideningError
			_, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{AllowDelete: true})
			if !errors.As(err, &widening) {
				t.Fatalf("unconfirmed apply = %v, want a widening refusal", err)
			}
			// Exactly a project gain and a gain on f.env, both read over every key.
			var got []string
			for _, g := range widening.Gains {
				got = append(got, fmt.Sprintf("%s %s %v every-key=%t", g.Principal, g.Capability, g.Envs, g.Keys == nil))
			}
			want := []string{fmt.Sprintf("%s %s [] every-key=true", excepting, domain.CapRead), fmt.Sprintf("%s %s [%s] every-key=true", excepting, domain.CapRead, f.env)}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("unconfirmed apply gains %+v, want for %s exactly a project gain and a gain on %s, read over every key", widening.Gains, excepting, f.env)
			}
			planRefused(t, f, plan, excepting)
			confirmedOnly(t, "env_def_envjoint_prod", excepting)
			confirmedOnly(t, string(f.env), excepting)
		})

		t.Run("a_move_beside_a_rename", func(t *testing.T) {
			f := seedDefinitionsProject(t, db, "envmove", true)
			execRaw(t, db, fmt.Sprintf("INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_def_envmove_prod', 'org_a', '%s', 'prod', '', %s, 1)", f.project, ts))
			read(t, excepting, f.project, domain.AxisAll, "prod")
			if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: mover, Capability: domain.CapEdit, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{f.project}, EnvMode: domain.AxisAll, KeyMode: domain.AxisOnly,
					Keys: map[domain.ProjectID][]domain.RuleKeyItem{f.project: {folderItem("moved")}}}}); err != nil {
				t.Fatalf("moved-folder rule: %v", err)
			}
			plan := renamed(t, f, true)
			// The mover's gains are over the moved key alone, named as such
			// beside the rename's gains over every key.
			var widening *service.EnvWideningError
			if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{}); !errors.As(err, &widening) {
				t.Fatalf("unconfirmed apply = %v, want a plan refusal", err)
			}
			moved := []domain.RuleKeyItem{{KeyID: f.key}}
			movers := 0
			for _, g := range widening.Gains {
				if g.Principal != mover {
					continue
				}
				movers++
				if g.Keys == nil || g.Keys.Mode != domain.AxisOnly || !slices.Equal(g.Keys.Items, moved) {
					t.Fatalf("mover gain %+v, want it over the moved key %s alone", g, f.key)
				}
			}
			// One over the project and one over its environments.
			if movers != 2 {
				t.Fatalf("plan refusal gains %+v: %d for %s, want 2", widening.Gains, movers, mover)
			}
			planRefused(t, f, plan, mover, excepting)
		})
	})
}

// A plan deleting every environment of the project still compares against
// the empty project after it (#1447): deleting prod and staging together
// widens an all-except-both rule though neither delete does alone.
func TestDefinitionsApplyDeletingEveryEnvironmentWidens(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		const reader = domain.PrincipalID("usr_envplan")
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('usr_envplan', 'human', "+ts+")")
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_alice_mm', 'usr_alice', 'manage-members', 'org_a', NULL, NULL, "+ts+")")
		f := seedDefinitionsProject(t, db, "envnone", true)
		execRaw(t, db, fmt.Sprintf("UPDATE environments SET name = 'prod' WHERE id = '%s'", f.env))
		execRaw(t, db, fmt.Sprintf("INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_def_envnone_staging', 'org_a', '%s', 'staging', '', %s, 1)", f.project, ts))
		if _, err := (&service.Rules{DB: db}).Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: reader, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{f.project}, EnvMode: domain.AxisAll, EnvNames: []string{"prod", "staging"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("all-except-prod-and-staging rule: %v", err)
		}
		svc := definitionsService(t, db)
		bundle := parseDefinitions(t, exportDefinitions(t, svc, f))
		bundle.Environments = nil
		plan := planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
		var widening *service.EnvWideningError
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{AllowDelete: true}); !errors.As(err, &widening) ||
			!slices.Equal(widening.Principals, []domain.PrincipalID{reader}) {
			t.Fatalf("unconfirmed apply deleting every environment = %v, want a refusal naming %s", err, reader)
		}
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{AllowDelete: true, ConfirmWidening: []domain.PrincipalID{reader}}); err != nil {
			t.Fatalf("confirmed apply: %v", err)
		}
		// The confirmed plan committed: no environment is left, and the rule
		// now reaches the project.
		if n := queryInt(t, db, "SELECT COUNT(*) FROM environments WHERE project_id = '"+string(f.project)+"'"); n != 0 {
			t.Fatalf("environments left after the confirmed apply = %d, want 0", n)
		}
		if !reachesProject(t, db, reader, domain.Scope{Org: orgA, Project: f.project}) {
			t.Fatal("the reader does not reach the project once every environment is deleted")
		}
	})
}

// A plan whose changes each give the same machine access gates that machine
// once (#1447): its reach before and after the whole plan, one
// reauthentication over the environments it newly reaches and one
// identity.grant_widened record, not one per change.
func TestDefinitionsApplyGatesEachMachineOnce(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		ctx := t.Context()
		execRaw(t, db, `UPDATE projects SET machine_reveal = TRUE WHERE id = 'prj_a1'`)
		for _, c := range []string{"definitions-edit", "edit", "publish"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_idr_"+c+"', 'usr_idrev', '"+c+"', 'org_a', 'prj_a1', NULL, "+ts+")")
		}
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_idr_reveal_prj', 'usr_idrev', 'reveal', 'org_a', 'prj_a1', NULL, "+ts+")")
		sa, err := identitySvc(db).CreateServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), "plan-reader", domain.ClassAutomation)
		if err != nil {
			t.Fatal(err)
		}
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_plan_reveal', '"+string(sa.Principal)+"', 'reveal', 'org_a', 'prj_a1', NULL, "+ts+")")
		if _, err := (&service.Rules{DB: db, Auth: authWithWindow(db)}).Create(ctx, service.LocalPrincipal(identAdmin), service.RuleSpec{
			Target: sa.Principal, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"staging", "qa"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("only-staging-and-qa rule: %v", err)
		}
		svc := definitionsService(t, db)
		svc.Auth = authWithWindow(db)
		f := definitionsFixture{project: prjA1}
		exported := exportDefinitions(t, svc, f)
		windows := service.Bearer(sessionWithWindows(t, db, identRevatr, envA1))
		// A plan creating an environment the machine's rules reach is refused
		// with the standalone create's guidance: no session can hold a window
		// over an environment the refused plan rolls back.
		created := parseDefinitions(t, exported)
		created.Environments = append(created.Environments, definitions.Environment{Name: "qa"})
		var detail interface{ SafeDetail() string }
		if _, err := svc.Apply(ctx, windows, f.scope(), planDefinitions(t, svc, f, encodeDefinitions(t, created)).ID, service.ApplyOptions{ConfirmWidening: []domain.PrincipalID{sa.Principal}}); !errors.Is(err, service.ErrReauthRequired) ||
			!errors.As(err, &detail) || !newEnvGuidance(detail.SafeDetail(), "qa") {
			t.Fatalf("plan creating a machine-reachable environment = %v, want ErrReauthRequired saying to rename", err)
		}
		bundle := parseDefinitions(t, exported)
		for i := range bundle.Environments {
			bundle.Environments[i].Name = map[string]string{"dev": "staging", "prod": "qa"}[bundle.Environments[i].Name]
		}
		plan := planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
		// Both renamed environments become reachable, so both need a window:
		// one is not enough, and a renamed environment persists, so the
		// refusal names it without the create guidance.
		if _, err := svc.Apply(ctx, windows, f.scope(), plan.ID, service.ApplyOptions{ConfirmWidening: []domain.PrincipalID{sa.Principal}}); !errors.Is(err, service.ErrReauthRequired) ||
			!strings.Contains(err.Error(), "env_prod") || !errors.As(err, &detail) || strings.Contains(detail.SafeDetail(), "rename it") {
			t.Fatalf("apply under a window over dev alone = %v, want ErrReauthRequired over env_prod", err)
		}
		// Single-decision windows over both environments, replacing the
		// session's reusable one over dev: a second validation over either
		// would be refused with ErrReauthWindowSpent, so the plan gates once,
		// and an unconsumed window shows an environment the gate skipped.
		openSingleDecisionWindow(t, db, identRevatr, "rw_plan_dev", envA1)
		openSingleDecisionWindow(t, db, identRevatr, "rw_plan_prod", "env_prod")
		if _, err := svc.Apply(ctx, windows, f.scope(), plan.ID, service.ApplyOptions{ConfirmWidening: []domain.PrincipalID{sa.Principal}}); err != nil {
			t.Fatalf("confirmed apply widening a machine twice: %v", err)
		}
		for _, id := range []string{"rw_plan_dev", "rw_plan_prod"} {
			if n := queryInt(t, db, "SELECT COUNT(*) FROM reauth_windows WHERE id = '"+id+"' AND consumed_at IS NOT NULL"); n != 1 {
				t.Fatalf("the plan's decision %s was consumed %d times, want 1", id, n)
			}
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'identity.grant_widened' AND object_id = '"+string(sa.Principal)+"'"); n != 1 {
			t.Fatalf("identity.grant_widened rows for the machine = %d, want 1", n)
		}
	})
}

// A rule the upgrade to environment names disabled (#1447) lists with its
// fault and reaches nothing. Its selector is not evaluable, so a manager
// narrowed by rules cannot show it lies inside their reach: only a manager
// over the whole project may revoke it (the fail-closed cleanup path).
func TestDisabledRuleListsAndRevokes(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		const fault = "Disabled by the upgrade to environment names: it names one environment name twice in a project. It reaches no environment; revoke it and create it again."
		const narrowed = domain.PrincipalID("usr_dismgr")
		for _, p := range []string{"usr_disabled", "usr_active", string(narrowed)} {
			execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+p+"', 'human', "+ts+")")
		}
		// The faulted rule's selector would reach dev: only the fault keeps it
		// from reaching anything. Its active twin, the control, reaches dev.
		for _, r := range []struct{ id, principal, fault string }{{"rul_disabled", "usr_disabled", "'" + fault + "'"}, {"rul_active", "usr_active", "NULL"}} {
			execRaw(t, db, "INSERT INTO rules (id, principal_id, capability, org_id, project_mode, env_mode, key_mode, created_by, created_at, env_fault) VALUES ('"+r.id+"', '"+r.principal+"', 'read', 'org_a', 'only', 'only', 'all', 'usr_orgadmin', "+ts+", "+r.fault+")")
			execRaw(t, db, "INSERT INTO rule_items (id, rule_id, org_id, axis, project_id) VALUES ('"+r.id+"_p', '"+r.id+"', 'org_a', 'project', 'prj_a1')")
			execRaw(t, db, "INSERT INTO rule_items (id, rule_id, org_id, axis, env_name) VALUES ('"+r.id+"_e', '"+r.id+"', 'org_a', 'env', 'dev')")
		}
		if !reachesEnv(t, db, "usr_active", envScope(envA1)) {
			t.Fatal("the active twin of the disabled rule does not reach dev")
		}
		rules := &service.Rules{DB: db}
		listed, err := rules.List(ctx, service.LocalPrincipal(orgAdmin), domain.Scope{Org: orgA, Project: prjA1})
		if err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(listed, func(v service.RuleView) bool { return v.ID == "rul_disabled" }); i < 0 || listed[i].Fault != fault {
			t.Fatalf("listing %+v, want rul_disabled with its fault", listed)
		}
		if reachesEnv(t, db, "usr_disabled", envScope(envA1)) {
			t.Fatal("a disabled rule reaches an environment")
		}
		// Manage access over every environment prj_a1 has today, by name:
		// covering each current environment is still not the project, so the
		// disabled rule stays out of reach.
		if got := queryStrings(t, db, "SELECT name || ' ' FROM environments WHERE project_id = 'prj_a1' ORDER BY name"); strings.Join(strings.Fields(got), ",") != "dev,prod" {
			t.Fatalf("prj_a1 environments = %q, want dev and prod", got)
		}
		for _, c := range []domain.Capability{domain.CapManageMembers, domain.CapRead} {
			if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: narrowed, Capability: c, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"dev", "prod"}, KeyMode: domain.AxisAll}}); err != nil {
				t.Fatalf("narrowed %s rule: %v", c, err)
			}
		}
		// Positive control: the same manager revokes a rule inside its reach.
		dev, err := rules.Create(ctx, service.LocalPrincipal(narrowed), service.RuleSpec{Target: "usr_disabled", Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"dev", "prod"}, KeyMode: domain.AxisAll}})
		if err != nil {
			t.Fatalf("narrowed manager's own rule: %v", err)
		}
		if err := rules.Revoke(ctx, service.LocalPrincipal(narrowed), orgA, dev.ID); err != nil {
			t.Fatalf("narrowed manager revokes a rule inside its reach: %v", err)
		}
		if err := rules.Revoke(ctx, service.LocalPrincipal(narrowed), orgA, "rul_disabled"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("narrowed manager revokes a disabled rule = %v, want not found", err)
		}
		if err := rules.Revoke(ctx, service.LocalPrincipal(prjAdmin), orgA, "rul_disabled"); err != nil {
			t.Fatalf("project manager revokes the disabled rule: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM rules WHERE id = 'rul_disabled'"); n != 0 {
			t.Fatal("the revoked disabled rule is still stored")
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.revoked' AND object_id = 'rul_disabled'"); n != 1 {
			t.Fatalf("rule.revoked for the disabled rule = %d, want 1", n)
		}
	})
}

// Attribution keeps the key selector (#1447): deleting prod alone gains the
// project over folder alpha, but over folder beta only with staging deleted
// too, so no single delete explains the plan and the refusal is the plan's.
func TestDefinitionsApplyAttributionKeepsKeySelectors(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		const editor = domain.PrincipalID("usr_envplan")
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('usr_envplan', 'human', "+ts+")")
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_alice_mm', 'usr_alice', 'manage-members', 'org_a', NULL, NULL, "+ts+")")
		f := seedDefinitionsProject(t, db, "envkeys", true)
		for i, name := range []string{"prod", "staging"} {
			execRaw(t, db, fmt.Sprintf("INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_def_envkeys_%s', 'org_a', '%s', '%s', '', %s, %d)", name, f.project, name, ts, i+1))
		}
		rules := &service.Rules{DB: db}
		for folder, except := range map[string][]string{"alpha": {"prod"}, "beta": {"prod", "staging"}} {
			if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: editor, Capability: domain.CapEdit, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{f.project}, EnvMode: domain.AxisAll, EnvNames: except, KeyMode: domain.AxisOnly,
					Keys: map[domain.ProjectID][]domain.RuleKeyItem{f.project: {folderItem(folder)}}}}); err != nil {
				t.Fatalf("%s rule: %v", folder, err)
			}
		}
		svc := definitionsService(t, db)
		bundle := parseDefinitions(t, exportDefinitions(t, svc, f))
		bundle.Environments = slices.DeleteFunc(bundle.Environments, func(e definitions.Environment) bool { return e.Name != "dev" })
		plan := planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
		var widening *service.EnvWideningError
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{AllowDelete: true}); !errors.As(err, &widening) ||
			!widening.Plan || !slices.Equal(widening.Principals, []domain.PrincipalID{editor}) {
			t.Fatalf("unconfirmed apply = %v, want a plan-level refusal naming %s", err, editor)
		}
	})
}

// openSingleDecisionWindow opens window id over env on p's session from a
// verified WebAuthn ceremony bound to a machine widening's mint decision:
// one decision spends it, and a second is refused with ErrReauthWindowSpent.
func openSingleDecisionWindow(t *testing.T, db *store.DB, p domain.PrincipalID, id string, env domain.EnvID) {
	t.Helper()
	openSingleDecisionWindowOn(t, db, "ses_"+string(p), id, env)
}

func openSingleDecisionWindowOn(t *testing.T, db *store.DB, session, id string, env domain.EnvID) {
	t.Helper()
	now := time.Now().UTC()
	if err := tx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		epoch, err := az.CredentialEpoch(ctx)
		if err != nil {
			return err
		}
		if err := az.CreateWebAuthnCeremony(ctx, authz.NewWebAuthnCeremony{
			ID: id, SessionID: session, EnvironmentID: string(env), Purpose: "reauth",
			ChallengeVerifier: []byte("verified-" + id), SessionData: []byte("{}"),
			OperationBinding: `{"operation":"mint","environment_id":"` + string(env) + `","key_ids":null}`,
			CredentialEpoch:  epoch, ExpiresAt: now.Add(time.Minute), CreatedAt: now,
		}); err != nil {
			return err
		}
		return az.OpenReauthWindow(ctx, authz.NewReauthWindow{
			ID: id, SessionID: session, EnvironmentID: string(env), CeremonyID: id, FactorClass: "webauthn", SingleDecision: true,
			AuthenticatedAt: now, WindowExpiresAt: now.Add(5 * time.Minute), HardExpiresAt: now.Add(10 * time.Minute), CredentialEpoch: epoch, CreatedAt: now,
		})
	}); err != nil {
		t.Fatalf("open a single-decision window over %s on %s: %v", env, session, err)
	}
}

// Two key moves that each widen for another principal are refused with
// plan-level wording naming both, not as the first key's move (#1447).
func TestDefinitionsApplySeveralMovesRefuseAsAPlan(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		df := seedDefinitionsProject(t, db, "twomoves", true)
		execRaw(t, db, fmt.Sprintf("INSERT INTO keys (id, org_id, project_id, name, folder_path, classification, description, deprecated, deprecation_note, declaration, required_mode, forbidden_mode, group_id, created_at) VALUES ('key_def_twomoves_2', 'org_a', '%s', 'OTHER_KEY', '', 'config', '', FALSE, '', '{\"rule\":{\"type\":\"string\"}}', 'none', 'none', NULL, %s)", df.project, ts))
		execRaw(t, db, fmt.Sprintf("INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_alice_mm_twomoves', '%s', 'manage-members', 'org_a', '%s', NULL, %s)", alice, df.project, ts))
		seedOrigins(t, db)
		const first, second = domain.PrincipalID("usr_movea"), domain.PrincipalID("usr_moveb")
		rules := &service.Rules{DB: db}
		for p, folder := range map[domain.PrincipalID]string{first: "a", second: "b"} {
			execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+string(p)+"', 'human', "+ts+")")
			if _, err := rules.Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: p, Capability: domain.CapEdit, Org: orgA,
				Where: domain.Where{Projects: []domain.ProjectID{df.project}, EnvMode: domain.AxisAll, KeyMode: domain.AxisOnly,
					Keys: map[domain.ProjectID][]domain.RuleKeyItem{df.project: {folderItem(folder)}}}}); err != nil {
				t.Fatalf("rule for %s: %v", p, err)
			}
		}
		svc := definitionsService(t, db)
		bundle := parseDefinitions(t, exportDefinitions(t, svc, df))
		for i := range bundle.Keys {
			bundle.Keys[i].FolderPath = map[string]string{"BASE_KEY": "a", "OTHER_KEY": "b"}[bundle.Keys[i].Name]
		}
		plan := planDefinitions(t, svc, df, encodeDefinitions(t, bundle))
		want := []domain.PrincipalID{first, second}
		var widening *service.EnvWideningError
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), df.scope(), plan.ID, service.ApplyOptions{}); !errors.As(err, &widening) ||
			!widening.Plan || !slices.Equal(widening.Principals, want) {
			t.Fatalf("unconfirmed apply of two widening moves = %v, want a plan-level refusal naming %v", err, want)
		}
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), df.scope(), plan.ID, service.ApplyOptions{ConfirmWidening: want}); err != nil {
			t.Fatalf("confirmed apply: %v", err)
		}
	})
}

// A key move into an environment the same plan creates is a move gain
// (ADR D9, #1447): the move census reads the environments after the plan, so
// an all-except-dev rule over folder team gains qa on the moved key and the
// plan needs the confirmation and records it. Creating qa alone gains nothing.
func TestDefinitionsApplyMoveIntoCreatedEnvironmentWidens(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		f := seedDefinitionsProject(t, db, "movecreate", true)
		execRaw(t, db, fmt.Sprintf("INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_alice_mm_movecreate', '%s', 'manage-members', 'org_a', '%s', NULL, %s)", alice, f.project, ts))
		seedOrigins(t, db)
		const mover = domain.PrincipalID("usr_movecreate")
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+string(mover)+"', 'human', "+ts+")")
		if _, err := (&service.Rules{DB: db}).Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: mover, Capability: domain.CapEdit, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{f.project}, EnvMode: domain.AxisAll, EnvNames: []string{"dev"}, KeyMode: domain.AxisOnly,
				Keys: map[domain.ProjectID][]domain.RuleKeyItem{f.project: {folderItem("team")}}}}); err != nil {
			t.Fatalf("team rule: %v", err)
		}
		svc := definitionsService(t, db)
		bundle := parseDefinitions(t, exportDefinitions(t, svc, f))
		bundle.Environments = append(bundle.Environments, definitions.Environment{Name: "qa"})
		bundle.Keys[0].FolderPath = "team"
		plan := planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
		want := []domain.PrincipalID{mover}
		var widening *service.MoveWideningError
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{}); !errors.As(err, &widening) ||
			!slices.Equal(widening.Principals, want) || len(widening.Gains) != 1 || len(widening.Gains[0].Envs) != 1 ||
			widening.Gains[0].EnvNames[widening.Gains[0].Envs[0]] != "qa" {
			t.Fatalf("unconfirmed create and move = %v, want a move refusal naming %v over the created environment qa", err, want)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM environments WHERE project_id = '"+string(f.project)+"' AND name = 'qa'"); n != 0 {
			t.Fatalf("a refused apply wrote %d environments", n)
		}
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), plan.ID, service.ApplyOptions{ConfirmWidening: want}); err != nil {
			t.Fatalf("confirmed apply: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.move_widening_confirmed' AND object_id = '"+f.key+"'"); n != 1 {
			t.Fatalf("move confirmations = %d, want 1", n)
		}

		// Creating an environment beside no move needs no confirmation.
		bundle = parseDefinitions(t, exportDefinitions(t, svc, f))
		bundle.Environments = append(bundle.Environments, definitions.Environment{Name: "uat"})
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), planDefinitions(t, svc, f, encodeDefinitions(t, bundle)).ID, service.ApplyOptions{}); err != nil {
			t.Fatalf("create alone: %v", err)
		}
	})
}

// A key move gives access only in the environments that survive the plan
// (#1447): moving a key into a folder a rule reaches only in dev needs
// confirmation while dev stays, and none when the same plan deletes dev,
// since that access never becomes reachable.
func TestDefinitionsApplyMoveIntoDeletedEnvironmentGainsNothing(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		f := seedDefinitionsProject(t, db, "movedelete", true)
		execRaw(t, db, fmt.Sprintf("INSERT INTO environments (id, org_id, project_id, name, note, created_at, display_order) VALUES ('env_def_movedelete_prod', 'org_a', '%s', 'prod', '', %s, 1)", f.project, ts))
		execRaw(t, db, fmt.Sprintf("INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_alice_mm_movedelete', '%s', 'manage-members', 'org_a', '%s', NULL, %s)", alice, f.project, ts))
		seedOrigins(t, db)
		const mover = domain.PrincipalID("usr_movedelete")
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+string(mover)+"', 'human', "+ts+")")
		if _, err := (&service.Rules{DB: db}).Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: mover, Capability: domain.CapEdit, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{f.project}, EnvMode: domain.AxisOnly, EnvNames: []string{"dev"}, KeyMode: domain.AxisOnly,
				Keys: map[domain.ProjectID][]domain.RuleKeyItem{f.project: {folderItem("team")}}}}); err != nil {
			t.Fatalf("team-in-dev rule: %v", err)
		}
		svc := definitionsService(t, db)
		confirmations := func() int64 {
			return queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type IN ('rule.move_widening_confirmed', 'rule.env_widening_confirmed')")
		}

		bundle := parseDefinitions(t, exportDefinitions(t, svc, f))
		bundle.Keys[0].FolderPath = "team"
		kept := planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
		var widening *service.MoveWideningError
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), kept.ID, service.ApplyOptions{}); !errors.As(err, &widening) ||
			!slices.Equal(widening.Principals, []domain.PrincipalID{mover}) {
			t.Fatalf("move with dev kept = %v, want a move refusal naming %s", err, mover)
		}

		bundle.Environments = slices.DeleteFunc(bundle.Environments, func(e definitions.Environment) bool { return e.Name == "dev" })
		deleted := planDefinitions(t, svc, f, encodeDefinitions(t, bundle))
		if _, err := svc.Apply(ctx, service.LocalPrincipal(alice), f.scope(), deleted.ID, service.ApplyOptions{AllowDelete: true}); err != nil {
			t.Fatalf("move with dev deleted, unconfirmed: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM keys WHERE id = '"+f.key+"' AND folder_path = 'team'"); n != 1 {
			t.Fatal("the applied plan did not move the key")
		}
		if n := confirmations(); n != 0 {
			t.Fatalf("widening confirmations = %d, want 0", n)
		}
	})
}

// Deleting a key or project a disabled rule names (#1447) prunes that item
// and keeps the rule with its fault: the fault is not an emptied selector, so
// the rule is not revoked and its holder's sessions survive. A disabled rule
// left covering no project is revoked: no manager could list it any more.
func TestPruningKeepsDisabledRules(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		const fault = "Disabled by the upgrade to environment names: it names one environment name twice in a project. It reaches no environment; revoke it and create it again."
		execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('usr_disabled', 'human', "+ts+")")
		execRaw(t, db, "INSERT INTO keys (id, org_id, project_id, name, folder_path, classification, description, deprecated, deprecation_note, declaration, required_mode, forbidden_mode, group_id, created_at) VALUES ('key_dis_tmp', 'org_a', 'prj_a1', 'DIS_TMP', '', 'config', '', FALSE, '', '{\"rule\":{\"type\":\"string\"}}', 'none', 'none', NULL, "+ts+")")
		gone, lonely := seedDefinitionsProject(t, db, "disgone", false), seedDefinitionsProject(t, db, "dislonely", false)
		for id, projects := range map[string][]domain.ProjectID{"rul_disabled": {prjA1, prjA2, gone.project}, "rul_lonely": {lonely.project}} {
			execRaw(t, db, "INSERT INTO rules (id, principal_id, capability, org_id, project_mode, env_mode, key_mode, created_by, created_at, env_fault) VALUES ('"+id+"', 'usr_disabled', 'read', 'org_a', 'only', 'only', 'all', 'usr_orgadmin', "+ts+", '"+fault+"')")
			for _, p := range projects {
				execRaw(t, db, "INSERT INTO rule_items (id, rule_id, org_id, axis, project_id) VALUES ('"+id+"_"+string(p)+"', '"+id+"', 'org_a', 'project', '"+string(p)+"')")
			}
			execRaw(t, db, "INSERT INTO rule_items (id, rule_id, org_id, axis, env_name) VALUES ('"+id+"_e', '"+id+"', 'org_a', 'env', 'dev')")
		}
		execRaw(t, db, "INSERT INTO rule_items (id, rule_id, org_id, axis, project_id, key_id) VALUES ('rul_disabled_k', 'rul_disabled', 'org_a', 'key', 'prj_a1', 'key_dis_tmp')")
		generation := queryInt(t, db, "SELECT session_generation FROM principals WHERE id = 'usr_disabled'")
		kept := func(t *testing.T, after string) {
			t.Helper()
			if got := queryString(t, db, "SELECT COALESCE(env_fault, '') FROM rules WHERE id = 'rul_disabled'"); got != fault {
				t.Fatalf("after %s the disabled rule's fault = %q, want it kept", after, got)
			}
			if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.revoked' AND object_id = 'rul_disabled'"); n != 0 {
				t.Fatalf("after %s rule.revoked for the disabled rule = %d, want 0", after, n)
			}
			if got := queryInt(t, db, "SELECT session_generation FROM principals WHERE id = 'usr_disabled'"); got != generation {
				t.Fatalf("after %s the holder's session generation moved %d -> %d", after, generation, got)
			}
		}
		if err := keySvc(t, db).Delete(ctx, service.LocalPrincipal(custodian), scopeProject(orgA, prjA1), "key_dis_tmp"); err != nil {
			t.Fatalf("delete key: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM rule_items WHERE id = 'rul_disabled_k'"); n != 0 {
			t.Fatal("the deleted key's item survived")
		}
		kept(t, "a key deletion")
		projects := &service.Projects{DB: db}
		if err := projects.Delete(ctx, service.LocalPrincipal(alice), gone.scope()); err != nil {
			t.Fatalf("delete project: %v", err)
		}
		kept(t, "a project deletion")
		if err := projects.Delete(ctx, service.LocalPrincipal(alice), lonely.scope()); err != nil {
			t.Fatalf("delete the lonely project: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM rules WHERE id = 'rul_lonely'"); n != 0 {
			t.Fatal("a disabled rule covering no project survived")
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.revoked' AND object_id = 'rul_lonely'"); n != 1 {
			t.Fatalf("rule.revoked for the disabled rule left covering no project = %d, want 1", n)
		}
	})
}

// A Manage access rule's reach is a per-environment gain like Edit's (owner
// decision, #1447): renaming the environment an all-except-prod Manage rule
// excepts gives its holder delegation over that environment, so the rename
// names the holder's manage-members gain and needs confirmation.
func TestEnvironmentRenameConfirmsManageAccessGain(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		const renamer, holder = domain.PrincipalID("usr_mmrenamer"), domain.PrincipalID("usr_mmguard")
		for _, p := range []domain.PrincipalID{renamer, holder} {
			execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+string(p)+"', 'human', "+ts+")")
		}
		for _, c := range []string{"definitions-edit", "manage-members", "read", "edit", "publish"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_mmr_"+c+"', '"+string(renamer)+"', '"+c+"', 'org_a', NULL, NULL, "+ts+")")
		}
		if _, err := (&service.Rules{DB: db}).Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: holder, Capability: domain.CapManageMembers, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisAll, EnvNames: []string{"prod"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("all-except-prod Manage rule: %v", err)
		}
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		prod := envScope(envProd)
		var widening *service.EnvWideningError
		if _, err := envs.RenameConfirming(ctx, service.LocalPrincipal(renamer), prod, "x", nil, nil); !errors.As(err, &widening) ||
			!slices.Equal(widening.Principals, []domain.PrincipalID{holder}) ||
			!slices.ContainsFunc(widening.Gains, func(g service.WideningGain) bool {
				return g.Principal == holder && g.Capability == domain.CapManageMembers && slices.Contains(g.Envs, envProd)
			}) {
			t.Fatalf("unconfirmed rename out of a Manage rule's except = %v, want a refusal naming %s's manage-members gain over prod", err, holder)
		}
		if _, err := envs.RenameConfirming(ctx, service.LocalPrincipal(renamer), prod, "x", nil, []domain.PrincipalID{holder}); err != nil {
			t.Fatalf("confirmed rename: %v", err)
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.env_widening_confirmed' AND object_id = '"+string(envProd)+"'"); n != 1 {
			t.Fatalf("rename confirmations = %d, want 1", n)
		}
	})
}

// stampStepUp starts the instance step-up window of session id now.
func stampStepUp(t *testing.T, db *store.DB, id string) {
	t.Helper()
	if err := tx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		return az.StampSessionStepUp(ctx, id, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
}

// Confirming a widening is a check of the caller's own authority, so an
// instance-scoped manage-members grant counts only in a stepped-up session
// (DEC-24): before the step-up the renamer learns only the count and cannot
// confirm, after it the refusal names the gainer and the confirmation lands.
func TestEnvironmentRenameConfirmNeedsSteppedUpInstanceAuthority(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := localsocket.WithPublic(t.Context(), false)
		setInstanceStepUp(t, db, true)
		const renamer, holder = domain.PrincipalID("usr_surenamer"), domain.PrincipalID("usr_suguard")
		for _, p := range []domain.PrincipalID{renamer, holder} {
			execRaw(t, db, "INSERT INTO principals (id, kind, created_at) VALUES ('"+string(p)+"', 'human', "+ts+")")
		}
		for _, c := range []string{"definitions-edit", "read", "edit", "publish"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_sur_"+c+"', '"+string(renamer)+"', '"+c+"', 'org_a', NULL, NULL, "+ts+")")
		}
		// The renamer's only manage-members is instance-scoped.
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_sur_mm', '"+string(renamer)+"', 'manage-members', NULL, NULL, NULL, "+ts+")")
		if _, err := (&service.Rules{DB: db}).Create(ctx, service.LocalPrincipal(orgAdmin), service.RuleSpec{Target: holder, Capability: domain.CapManageMembers, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisAll, EnvNames: []string{"prod"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("all-except-prod Manage rule: %v", err)
		}
		const session = "ses_surenamer"
		caller := service.Bearer(cliSessionFor(t, db, renamer, session))
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		prod := envScope(envProd)
		confirmations := func() int64 {
			return queryInt(t, db, "SELECT COUNT(*) FROM audit_tenant_events WHERE type = 'rule.env_widening_confirmed' AND object_id = '"+string(envProd)+"'")
		}
		var widening *service.EnvWideningError
		if _, err := envs.RenameConfirming(ctx, caller, prod, "x", nil, nil); !errors.As(err, &widening) || widening.Count != 1 || len(widening.Principals) != 0 || len(widening.Gains) != 0 {
			t.Fatalf("rename before the step-up = %v, want a refusal giving only the count", err)
		}
		if _, err := envs.RenameConfirming(ctx, caller, prod, "x", nil, []domain.PrincipalID{holder}); !errors.As(err, &widening) || widening.Count != 1 || len(widening.Principals) != 0 || len(widening.Gains) != 0 {
			t.Fatalf("confirmed rename before the step-up = %v, want a refusal giving only the count", err)
		}
		if n := confirmations(); n != 0 {
			t.Fatalf("confirmations before the step-up = %d, want 0", n)
		}
		stampStepUp(t, db, session)
		if _, err := envs.RenameConfirming(ctx, caller, prod, "x", nil, nil); !errors.As(err, &widening) || !slices.Equal(widening.Principals, []domain.PrincipalID{holder}) {
			t.Fatalf("rename after the step-up = %v, want a refusal naming %s", err, holder)
		}
		if _, err := envs.RenameConfirming(ctx, caller, prod, "x", nil, []domain.PrincipalID{holder}); err != nil {
			t.Fatalf("confirmed rename after the step-up: %v", err)
		}
		if n := confirmations(); n != 1 {
			t.Fatalf("confirmations after the step-up = %d, want 1", n)
		}
	})
}

// The machine widening gate's manage-identities conjunct is the caller's own
// authority too: an instance-scoped manage-identities grant passes it only in
// a stepped-up session (DEC-24).
func TestEnvironmentNameWideningMachineGateNeedsSteppedUpInstanceAuthority(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		ctx := localsocket.WithPublic(t.Context(), false)
		setInstanceStepUp(t, db, true)
		execRaw(t, db, `UPDATE projects SET machine_reveal = TRUE WHERE id = 'prj_a1'`)
		for _, c := range []string{"definitions-edit", "read", "edit", "publish"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_idr_"+c+"', 'usr_idrev', '"+c+"', 'org_a', 'prj_a1', NULL, "+ts+")")
		}
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_idr_reveal_prj', 'usr_idrev', 'reveal', 'org_a', 'prj_a1', NULL, "+ts+")")
		sa, err := identitySvc(db).CreateServiceAccount(ctx, service.LocalPrincipal(identAdmin), prjScope(), "named-reader", domain.ClassAutomation)
		if err != nil {
			t.Fatal(err)
		}
		execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_named_reveal', '"+string(sa.Principal)+"', 'reveal', 'org_a', 'prj_a1', NULL, "+ts+")")
		if _, err := (&service.Rules{DB: db, Auth: authWithWindow(db)}).Create(ctx, service.LocalPrincipal(identAdmin), service.RuleSpec{
			Target: sa.Principal, Capability: domain.CapRead, Org: orgA,
			Where: domain.Where{Projects: []domain.ProjectID{prjA1}, EnvMode: domain.AxisOnly, EnvNames: []string{"staging"}, KeyMode: domain.AxisAll}}); err != nil {
			t.Fatalf("named rule: %v", err)
		}
		// The renamer's only manage-identities is instance-scoped.
		execRaw(t, db, "UPDATE grants SET org_id = NULL, project_id = NULL WHERE id = 'g_idr_mi'")
		var windowed []domain.EnvID
		for _, id := range strings.Fields(queryStrings(t, db, "SELECT id || ' ' FROM environments WHERE project_id = 'prj_a1' ORDER BY id")) {
			windowed = append(windowed, domain.EnvID(id))
		}
		windows := service.Bearer(sessionWithWindows(t, db, identRevatr, windowed...))
		envs := &service.Environments{DB: db, Keyring: probeKeyring(t, db), Auth: authWithWindow(db)}
		dev, confirm := envScope(envA1), []domain.PrincipalID{sa.Principal}
		if _, err := envs.RenameConfirming(ctx, windows, dev, "staging", nil, confirm); !errors.Is(err, service.ErrDisclosureAuthority) ||
			!strings.Contains(err.Error(), string(domain.CapManageIdentities)) {
			t.Fatalf("rename widening a machine before the step-up = %v, want ErrDisclosureAuthority over manage-identities", err)
		}
		if reachesEnv(t, db, sa.Principal, dev) {
			t.Fatal("a refused rename widened the machine")
		}
		stampStepUp(t, db, "ses_"+string(identRevatr))
		if _, err := envs.RenameConfirming(ctx, windows, dev, "staging", nil, confirm); err != nil {
			t.Fatalf("rename widening a machine after the step-up: %v", err)
		}
		if !reachesEnv(t, db, sa.Principal, dev) {
			t.Fatal("the machine does not reach the renamed environment")
		}
	})
}
