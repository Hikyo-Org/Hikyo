package isolation

import (
	"errors"
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
)

// A refused developer-credential mint reads the caller's rules unscoped,
// binding names against every organisation they span. A mint on a missing
// environment must issue the same statements, so a caller with rules in two
// organisations cannot tell a refused environment from a missing one (#1447),
// whether a person or a machine asks.
func TestDeveloperCredentialMintRefusalParity(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		seedRulesFixture(t, db)
		rawRule{id: "rul_mint_a", holder: carol, org: orgA, cap: domain.CapRead, projects: []domain.ProjectID{prjA2}, envMode: domain.AxisOnly, envs: []string{"prod"}}.insert(t, db)
		rawRule{id: "rul_mint_b", holder: carol, org: orgB, cap: domain.CapRead, projects: []domain.ProjectID{prjB1}, envMode: domain.AxisOnly, envs: []string{"dev"}}.insert(t, db)
		rawRule{id: "rul_mint_ma", holder: mchA1, org: orgA, cap: domain.CapRead, projects: []domain.ProjectID{prjA2}, envMode: domain.AxisOnly, envs: []string{"prod"}}.insert(t, db)
		rawRule{id: "rul_mint_mb", holder: mchA1, org: orgB, cap: domain.CapRead, projects: []domain.ProjectID{prjB1}, envMode: domain.AxisOnly, envs: []string{"dev"}}.insert(t, db)
		for _, caller := range []authz.Identity{{Principal: carol}, {Principal: mchA1, Class: domain.ClassAutomation}} {
			mint := func(scope domain.Scope) ([]string, error) {
				t.Helper()
				tok := authz.NewTxToken()
				defer tok.Invalidate()
				var err error
				names := countedStatements(t, t.Context(), db, func(r *authn.Resolver) {
					_, err = authz.NewTxAuthorizer(r, tok).Authorize(t.Context(), caller, authz.OpDeveloperCredentialMint, scope)
				})
				return names, err
			}
			refused, err := mint(scopeEnv(orgA, prjA1, envA1))
			if !errors.Is(err, domain.ErrNotFound) || (caller.Class == "" && countOf(refused, "ListRuleEnvRefsInOrg") != 2) {
				t.Fatalf("%s: refused mint: statements %v, err %v; want not found, and for a person both organisations' environments read", caller.Principal, refused, err)
			}
			missing, err := mint(scopeEnv(orgA, "prj_missing", "env_missing"))
			if !errors.Is(err, domain.ErrNotFound) || !slices.Equal(missing, refused) {
				t.Fatalf("%s: mint on a missing environment: statements %v, err %v; want %v and not found", caller.Principal, missing, err, refused)
			}
		}
	})
}
