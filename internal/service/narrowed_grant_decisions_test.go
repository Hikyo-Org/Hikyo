package service

import (
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// The grant write path decides from narrowed rows (#1691): instance scope plus
// the target's org for holds and mayGrantUnheld, `manage-members` rows for the
// cross-org footprint reach. Over every set of up to three grants, both must
// answer as the full set does. The storage reads are proved to be exactly these
// subsets in the isolation suite.
func TestNarrowedGrantRowsDecideLikeTheFullSet(t *testing.T) {
	scopes := []domain.Scope{
		{},
		{Org: "org_a"}, {Org: "org_a", Project: "prj_a"}, {Org: "org_a", Project: "prj_a", Env: "env_a"},
		{Org: "org_b"}, {Org: "org_b", Project: "prj_b"},
	}
	capabilities := []domain.Capability{domain.CapManageMembers, domain.CapManageIdentities, domain.CapReveal}
	var all []authz.GrantRow
	for _, scope := range scopes {
		for _, capability := range capabilities {
			all = append(all, authz.GrantRow{Grant: domain.Grant{Capability: capability, Scope: scope}})
		}
	}
	keep := func(rows []authz.GrantRow, pred func(domain.Grant) bool) []authz.GrantRow {
		return slices.DeleteFunc(slices.Clone(rows), func(r authz.GrantRow) bool { return !pred(r.Grant) })
	}
	check := func(full []authz.GrantRow) {
		manage := keep(full, func(g domain.Grant) bool { return g.Capability == domain.CapManageMembers })
		if got, want := unheldGrantReach(manage), unheldGrantReach(full); got.Instance != want.Instance || !slices.Equal(got.Orgs, want.Orgs) {
			t.Fatalf("reach %+v, want %+v for %+v", got, want, full)
		}
		for _, target := range scopes {
			inOrg := keep(full, func(g domain.Grant) bool { return g.Scope.Org == "" || g.Scope.Org == target.Org })
			if mayGrantUnheld(inOrg, target) != mayGrantUnheld(full, target) {
				t.Fatalf("mayGrantUnheld(%+v) differs for %+v", target, full)
			}
			for _, capability := range capabilities {
				if holds(inOrg, capability, target) != holds(full, capability, target) {
					t.Fatalf("holds(%s, %+v) differs for %+v", capability, target, full)
				}
			}
		}
	}
	check(nil)
	for i := range all {
		for j := i; j < len(all); j++ {
			for k := j; k < len(all); k++ {
				check([]authz.GrantRow{all[i], all[j], all[k]})
			}
		}
	}
}
