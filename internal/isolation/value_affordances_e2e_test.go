package isolation

import (
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// A value listing says which cells and declarations the caller may act on, so a
// client offers only those (#1803). The writes still authorize on their own.
func TestValueListAffordances(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		f := seedRulesFixture(t, db)
		dev := scopeEnv(orgA, prjA1, envA1)
		mode, envs := onlyEnvs(envA1)
		f.create(t, orgAdmin, service.RuleSpec{Target: carol, Capability: domain.CapRead, Org: orgA, Where: whereIn(mode, envs, domain.AxisAll)})
		f.create(t, orgAdmin, service.RuleSpec{Target: carol, Capability: domain.CapEdit, Org: orgA, Where: whereIn(mode, envs, domain.AxisOnly, folderItem("db"))})

		check := func(who domain.PrincipalID, want map[string][2]bool) {
			t.Helper()
			cells, err := f.values.List(t.Context(), service.LocalPrincipal(who), dev, false)
			if err != nil {
				t.Fatalf("list as %s: %v", who, err)
			}
			seen := 0
			for _, cell := range cells {
				expected, ok := want[cell.Name]
				if !ok {
					continue
				}
				seen++
				if cell.CanEdit == nil || cell.CanEditDeclaration == nil {
					t.Fatalf("%s: %s carries no affordances", who, cell.Name)
				}
				if got := [2]bool{*cell.CanEdit, *cell.CanEditDeclaration}; got != expected {
					t.Errorf("%s on %s: edit/declaration = %v, want %v", who, cell.Name, got, expected)
				}
			}
			if seen != len(want) {
				t.Fatalf("%s: listing held %d of %d expected keys", who, seen, len(want))
			}
		}

		check(carol, map[string][2]bool{"DB_PASSWORD": {true, false}, "STRIPE_KEY": {false, false}})
		f.create(t, orgAdmin, service.RuleSpec{Target: carol, Capability: domain.CapDefinitionsEdit, Org: orgA, Where: whereIn(domain.AxisAll, nil, domain.AxisOnly, folderItem("db"))})
		check(carol, map[string][2]bool{"DB_PASSWORD": {true, true}, "STRIPE_KEY": {false, false}})
		check(alice, map[string][2]bool{"DB_PASSWORD": {true, true}, "STRIPE_KEY": {true, true}})
	})
}
