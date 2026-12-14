package authz

import (
	"reflect"
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// The chokepoint decides from instance-scope grants and the grants of the
// resolved chain's org (#1691). Over every set of up to three grants and every
// chain, each evaluator authorizeTenant and authorizeInstance hands those
// grants to must answer as it did over the full set. The statement itself is
// proved to return exactly that subset in the isolation suite.
func TestNarrowedGrantsDecideLikeTheFullSet(t *testing.T) {
	scopes := []domain.Scope{
		{},
		{Org: "org_a"}, {Org: "org_a", Project: "prj_a"}, {Org: "org_a", Project: "prj_a", Env: "env_a"},
		{Org: "org_b"}, {Org: "org_b", Project: "prj_a"}, {Org: "org_b", Project: "prj_a", Env: "env_a"},
	}
	capabilities := []domain.Capability{domain.CapRead, domain.CapReveal, domain.CapManageMembers}
	var all []domain.Grant
	for _, scope := range scopes {
		for _, capability := range capabilities {
			all = append(all, domain.Grant{Capability: capability, Scope: scope})
		}
	}
	chains := append(slices.Clone(scopes), domain.Scope{Org: "org_c"})
	refs := []domain.EnvRef{{Project: "prj_a", ID: "env_a", Name: "prod"}}
	target := domain.Where{Projects: []domain.ProjectID{"prj_a"}, EnvMode: domain.AxisOnly, EnvNames: []string{"prod"}, KeyMode: domain.AxisAll}
	a := &TxAuthorizer{}
	// Rules in the chain's org, in another org, and over every project, so the
	// evaluators that join rules to grants are compared with rules in play.
	rule := func(org domain.OrgID, capability domain.Capability, all bool) domain.Rule {
		where := domain.Where{Projects: []domain.ProjectID{"prj_a"}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll}
		if all {
			where.Projects, where.AllProjects = nil, true
		}
		return domain.Rule{Org: org, Capability: capability, Where: where}
	}
	ruleSets := [][]domain.Rule{
		nil,
		{rule("org_a", domain.CapRead, false)},
		{rule("org_a", domain.CapReveal, false), rule("org_b", domain.CapRead, false)},
		{rule("org_a", domain.CapManageMembers, true), rule("org_b", domain.CapReveal, false)},
	}
	for _, rules := range ruleSets {
		for _, r := range rules {
			if err := r.Validate(); err != nil {
				t.Fatalf("fixture rule %+v: %v", r, err)
			}
		}
	}
	check := func(full []domain.Grant, rules []domain.Rule) {
		for _, chain := range chains {
			narrowed := slices.DeleteFunc(slices.Clone(full), func(g domain.Grant) bool {
				return g.Scope.Org != "" && g.Scope.Org != chain.Org
			})
			for _, capability := range capabilities {
				for _, level := range []domain.Level{domain.LevelNone, domain.LevelOrg, domain.LevelProject, domain.LevelEnv} {
					f := Formula{{Cap: capability, At: level}}
					if evaluate(f, chain, narrowed) != evaluate(f, chain, full) ||
						evaluateWithRules(f, chain, narrowed, rules, nil) != evaluateWithRules(f, chain, full, rules, nil) {
						t.Fatalf("%s at level %d on %+v differs for %+v", capability, level, chain, full)
					}
				}
				if chain.Project == "" {
					continue
				}
				selector := func(grants []domain.Grant) bool {
					held, err := a.ruleSelectorHeldResolving(t.Context(), chain, grants, rules, capability, target, nil, nil,
						func() ([]domain.EnvRef, error) { return refs, nil })
					if err != nil {
						t.Fatal(err)
					}
					return held
				}
				if selector(narrowed) != selector(full) {
					t.Fatalf("rule selector for %s on %+v differs for %+v", capability, chain, full)
				}
			}
			if developerEnvironmentAuthority(chain, narrowed, rules) != developerEnvironmentAuthority(chain, full, rules) {
				t.Fatalf("developer authority on %+v differs for %+v", chain, full)
			}
			scope := domain.Scope{Org: chain.Org}
			if got, want := ruleNavigationReach(OpProjectList, scope, rules, narrowed), ruleNavigationReach(OpProjectList, scope, rules, full); !reflect.DeepEqual(got, want) {
				t.Fatalf("navigation on %+v: %+v, want %+v", scope, got, want)
			}
		}
	}
	for _, rules := range ruleSets {
		check(nil, rules)
		for i := range all {
			for j := i; j < len(all); j++ {
				for k := j; k < len(all); k++ {
					check([]domain.Grant{all[i], all[j], all[k]}, rules)
				}
			}
		}
	}
}
