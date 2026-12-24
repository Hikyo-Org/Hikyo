package isolation

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
)

// A refused target must cost the same whether it lives in another org or does
// not exist at all (#23, #1611): the statements each actor-driven writer issues
// are otherwise an existence oracle across tenants.
func TestTargetFootprintRefusalWorkHidesExistence(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		const foreign = domain.PrincipalID("usr_work_b")
		const ghost = domain.PrincipalID("usr_work_ghost")
		execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('usr_work_b', 'human', `+ts+`)`)
		execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, created_at) VALUES ('g_work_b', 'usr_work_b', 'read', 'org_b', `+ts+`)`)
		seedOrigins(t, db)
		admin := service.LocalPrincipal(orgAdmin)

		writers := map[string]func(domain.PrincipalID) error{
			"grant": func(target domain.PrincipalID) error {
				_, err := (&service.Grants{DB: db}).Create(t.Context(), admin, service.GrantSpec{Target: target, Capability: domain.CapRead, Scope: orgAScope})
				return err
			},
			"rule": func(target domain.PrincipalID) error {
				_, err := (&service.Rules{DB: db}).Create(t.Context(), admin, service.RuleSpec{Target: target, Capability: domain.CapRead, Org: orgA,
					Where: whereIn(domain.AxisAll, nil, domain.AxisAll)})
				return err
			},
			"roster": func(target domain.PrincipalID) error {
				_, err := (&service.Approvals{DB: db}).CreatePolicy(t.Context(), admin, scopeProject(orgA, prjA1), service.ApprovalPolicyInput{
					MinApprovals: 1, RequestTTLSeconds: 60, Bypassers: []string{string(target)}})
				return err
			},
		}
		for name, write := range writers {
			statements := func(target domain.PrincipalID) []string {
				t.Helper()
				var seen []string
				restore := authn.SetQueryObserver(func(sql string) { seen = append(seen, queryIdentity(sql)) })
				defer restore()
				if err := write(target); !errors.Is(err, service.ErrUnknownPrincipal) {
					t.Fatalf("%s writer, target %s: %v, want ErrUnknownPrincipal", name, target, err)
				}
				return seen
			}
			missing, other := statements(ghost), statements(foreign)
			t.Logf("%s writer: missing target %d statements, foreign target %d", name, len(missing), len(other))
			if !slices.Equal(missing, other) {
				t.Errorf("%s writer: missing target ran %v, foreign target %v", name, missing, other)
			}
		}
	})
}

// A roster write reads the actor's authority once however many new principals
// it names, not once per name.
func TestRosterReadsActorAuthorityOnce(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		var named []string
		for i := range 5 {
			id := fmt.Sprintf("usr_roster_%d", i)
			execRaw(t, db, `INSERT INTO principals (id, kind, created_at) VALUES ('`+id+`', 'human', `+ts+`)`)
			named = append(named, id)
		}
		reads := 0
		restore := authn.SetQueryObserver(func(sql string) {
			if queryIdentity(sql) == "ListGrantRowsForPrincipalByCapability" {
				reads++
			}
		})
		defer restore()
		if _, err := (&service.Approvals{DB: db}).CreatePolicy(t.Context(), service.LocalPrincipal(orgAdmin), scopeProject(orgA, prjA1), service.ApprovalPolicyInput{
			MinApprovals: 1, RequestTTLSeconds: 60, Bypassers: named}); err != nil {
			t.Fatalf("roster of new principals: %v", err)
		}
		if reads != 1 {
			t.Errorf("actor authority reads = %d for %d new principals, want 1", reads, len(named))
		}
	})
}
