package isolation

import (
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
)

// The grantor bound and the future-project check read the caller's rules
// within the asked project (#1866): a rule held in another organisation costs
// no statement and changes no answer, and no organisation-wide environment
// read remains.
func TestRuleCapabilityChecksReadOnlyTheAskedProject(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedRulesFixture(t, db)
		dev := whereIn(domain.AxisOnly, map[domain.ProjectID][]domain.EnvID{prjA1: {envA1}}, domain.AxisAll)
		dev.EnvNames = []string{"dev"}
		all := whereIn(domain.AxisAll, nil, domain.AxisAll)
		futureDev := domain.Where{AllProjects: true, EnvMode: domain.AxisOnly, EnvNames: []string{"dev"}, KeyMode: domain.AxisAll}
		futureAll := domain.Where{AllProjects: true, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll}
		for _, cap := range []domain.Capability{domain.CapEdit, domain.CapManageMembers} {
			f.create(t, orgAdmin, service.RuleSpec{Target: frank, Capability: cap, Org: orgA, Where: dev})
			f.create(t, orgAdmin, claimAll(t, db, service.RuleSpec{Target: frank, Capability: cap, Org: orgA, Where: futureDev}))
		}
		caller := authz.Identity{Principal: frank, Class: domain.ClassHuman}
		type answer struct{ held, manage, future bool }
		targets := []struct {
			name   string
			rule   domain.Rule
			future bool
			want   answer
		}{
			{"edit dev", domain.Rule{Org: orgA, Capability: domain.CapEdit, Where: dev}, false, answer{held: true}},
			{"edit every environment", domain.Rule{Org: orgA, Capability: domain.CapEdit, Where: all}, false, answer{}},
			{"read dev", domain.Rule{Org: orgA, Capability: domain.CapRead, Where: dev}, false, answer{}},
			{"future edit dev", domain.Rule{Org: orgA, Capability: domain.CapEdit, Where: futureDev}, true, answer{manage: true, future: true}},
			{"future edit every environment", domain.Rule{Org: orgA, Capability: domain.CapEdit, Where: futureAll}, true, answer{}},
			{"future read dev", domain.Rule{Org: orgA, Capability: domain.CapRead, Where: futureDev}, true, answer{manage: true}},
		}
		// run answers every target on a counting transaction and returns the
		// answers with the statements each check issued.
		run := func() (map[string]answer, map[string][]string) {
			answers, seen := map[string]answer{}, map[string][]string{}
			for _, tc := range targets {
				var got answer
				seen[tc.name] = countedStatements(t, t.Context(), db, func(r *authn.Resolver) {
					token := authz.NewTxToken()
					defer token.Invalidate()
					a := authz.NewTxAuthorizer(r, token)
					var err error
					if tc.future {
						got.manage, got.future, err = a.RuleFutureProjectsHeld(t.Context(), caller, tc.rule)
					} else {
						got.held, err = a.RuleCapabilityHeld(t.Context(), caller, tc.rule, prjA1)
					}
					if err != nil {
						t.Errorf("%s: %v", tc.name, err)
					}
				})
				answers[tc.name] = got
			}
			return answers, seen
		}
		before, beforeSeen := run()
		for _, tc := range targets {
			if before[tc.name] != tc.want {
				t.Errorf("%s: answered %+v, want %+v", tc.name, before[tc.name], tc.want)
			}
			if slices.Contains(beforeSeen[tc.name], "ListRuleEnvRefsInOrg") {
				t.Errorf("%s: read the organisation's environments: %v", tc.name, beforeSeen[tc.name])
			}
		}
		// The caller now holds rules in a second organisation, one that names
		// an environment, as another project's would.
		for _, c := range []string{"manage-members", "edit"} {
			execRaw(t, db, "INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('g_frankb1866_"+c+"', '"+string(orgAdmin)+"', '"+c+"', 'org_b', NULL, NULL, "+ts+")")
		}
		for _, cap := range []domain.Capability{domain.CapEdit, domain.CapRead} {
			f.create(t, orgAdmin, service.RuleSpec{Target: frank, Capability: cap, Org: orgB, Where: domain.Where{
				Projects: []domain.ProjectID{prjB1}, EnvMode: domain.AxisOnly, EnvNames: []string{"dev"}, KeyMode: domain.AxisAll}})
		}
		after, afterSeen := run()
		for _, tc := range targets {
			if after[tc.name] != before[tc.name] {
				t.Errorf("%s: answered %+v with a rule in another organisation, want %+v", tc.name, after[tc.name], before[tc.name])
			}
			if !slices.Equal(afterSeen[tc.name], beforeSeen[tc.name]) {
				t.Errorf("%s: statements %v with a rule in another organisation, want %v", tc.name, afterSeen[tc.name], beforeSeen[tc.name])
			}
		}
	})
}
