package isolation

import (
	"fmt"
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
)

// Grant writes call CallerGrantRows once per granted capability, so it must
// not reread the caller's grants when nothing can be withheld. A session on a
// refused public channel, or without a required step-up, still loses its
// instance-scope rows. When step-up is not required, an unstepped session
// keeps them.
func TestCallerGrantRowsReadsWithheldPostureOnlyWhenNeeded(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		principal := seedMatrixPrincipal(t, db, "caller-grant-rows", []domain.Grant{
			{Capability: domain.CapInstanceConfig},
			{Capability: domain.CapRead, Scope: domain.Scope{Org: orgA}},
		})
		local := authz.Identity{Principal: principal, Class: domain.ClassHuman}
		stepped := authz.Identity{Principal: principal, Class: domain.ClassHuman, SessionID: "ses_caller_grant_rows", SteppedUp: true}
		unstepped := authz.Identity{Principal: principal, Class: domain.ClassHuman, SessionID: "ses_caller_grant_rows"}
		for _, tc := range []struct {
			name             string
			stepUpRequired   bool
			refusedChannel   bool
			caller           authz.Identity
			queries, rows    int
			instanceWithheld bool
		}{
			{"no session", true, false, local, 1, 2, false},
			{"stepped-up session", true, false, stepped, 1, 2, false},
			{"unstepped session", true, false, unstepped, 3, 1, true},
			{"stepped-up session on a refused channel", true, true, stepped, 2, 1, true},
			{"unstepped session, step-up not required", false, false, unstepped, 3, 2, false},
		} {
			setInstanceStepUp(t, db, tc.stepUpRequired)
			ctx := localsocket.WithPublic(t.Context(), tc.refusedChannel)
			tok := authz.NewTxToken()
			var rows []authz.GrantRow
			var err error
			n := countedResolver(t, ctx, db, func(r *authn.Resolver) {
				rows, err = authz.NewTxAuthorizer(r, tok).CallerGrantRows(ctx, tc.caller)
			})
			tok.Invalidate()
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if n != tc.queries || len(rows) != tc.rows {
				t.Errorf("%s: queries=%d rows=%d, want queries=%d rows=%d", tc.name, n, len(rows), tc.queries, tc.rows)
			}
			if tc.instanceWithheld {
				for _, row := range rows {
					if row.Grant.Scope == (domain.Scope{}) {
						t.Errorf("%s: instance-scope row %s was not withheld", tc.name, row.ID)
					}
				}
			}
		}
	})
}

// The narrowed grant reads must be exactly the matching subset of the full
// read, under every session posture: that is what keeps the grant-authority
// rule, unheld reach, machine widening and footprint decisions unchanged
// (#1691). The statement names pin that none of them reads the full row set.
func TestNarrowedGrantRowReadsMatchTheFullRead(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		grants := []domain.Grant{
			{Capability: domain.CapInstanceConfig},
			{Capability: domain.CapManageMembers},
			{Capability: domain.CapRead, Scope: domain.Scope{Org: orgA}},
			{Capability: domain.CapManageMembers, Scope: domain.Scope{Org: orgA}},
			{Capability: domain.CapRead, Scope: domain.Scope{Org: orgA, Project: prjA1}},
			{Capability: domain.CapReveal, Scope: domain.Scope{Org: orgA, Project: prjA1, Env: envA1}},
			{Capability: domain.CapRead, Scope: domain.Scope{Org: orgB}},
			{Capability: domain.CapManageMembers, Scope: domain.Scope{Org: orgB, Project: prjB1}},
		}
		principal := seedMatrixPrincipal(t, db, "narrowed-grant-rows", grants)
		local := authz.Identity{Principal: principal, Class: domain.ClassHuman}
		unstepped := authz.Identity{Principal: principal, Class: domain.ClassHuman, SessionID: "ses_narrowed_grant_rows"}
		stepped := unstepped
		stepped.SteppedUp = true
		orgs := []domain.OrgID{"", orgA, orgB, "org_without_rows"}
		exact := append([]domain.Grant{
			{Capability: domain.CapReveal},
			{Capability: domain.CapRead, Scope: domain.Scope{Org: orgA, Project: prjA2}},
			{Capability: domain.CapReveal, Scope: domain.Scope{Org: orgA, Project: prjA1}},
		}, grants...)

		for _, stepUpRequired := range []bool{true, false} {
			setInstanceStepUp(t, db, stepUpRequired)
			for _, refusedChannel := range []bool{true, false} {
				for posture, caller := range map[string]authz.Identity{"local": local, "unstepped": unstepped, "stepped": stepped} {
					name := fmt.Sprintf("%s stepUpRequired=%v refusedChannel=%v", posture, stepUpRequired, refusedChannel)
					ctx := localsocket.WithPublic(t.Context(), refusedChannel)
					tok := authz.NewTxToken()
					countedResolver(t, ctx, db, func(r *authn.Resolver) {
						az := authz.NewTxAuthorizer(r, tok)
						full, err := az.CallerGrantRows(ctx, caller)
						if err != nil {
							t.Fatalf("%s: %v", name, err)
						}
						same := func(what string, got []authz.GrantRow, err error, keep func(domain.Grant) bool) {
							t.Helper()
							if err != nil {
								t.Fatalf("%s %s: %v", name, what, err)
							}
							var want []string
							for _, row := range full {
								if keep(row.Grant) {
									want = append(want, row.ID)
								}
							}
							var ids []string
							for _, row := range got {
								ids = append(ids, row.ID)
							}
							slices.Sort(want)
							slices.Sort(ids)
							if !slices.Equal(ids, want) {
								t.Errorf("%s %s: rows %v, want %v", name, what, ids, want)
							}
						}
						for _, org := range orgs {
							got, err := az.CallerGrantRowsInOrg(ctx, caller, org)
							same("org "+string(org), got, err, func(g domain.Grant) bool { return g.Scope.Org == "" || g.Scope.Org == org })
						}
						for _, capability := range []domain.Capability{domain.CapManageMembers, domain.CapRead, domain.CapPublish} {
							got, err := az.CallerGrantRowsByCapability(ctx, caller, capability)
							same("capability "+string(capability), got, err, func(g domain.Grant) bool { return g.Capability == capability })
						}
						// The dedup read sees every stored row, withheld or not.
						all, err := az.GrantRowsForPrincipal(ctx, principal)
						if err != nil {
							t.Fatalf("%s: %v", name, err)
						}
						for _, g := range exact {
							got, err := az.FindGrantRows(ctx, principal, g)
							if err != nil {
								t.Fatalf("%s find: %v", name, err)
							}
							want := slices.DeleteFunc(slices.Clone(all), func(row authz.GrantRow) bool { return row.Grant != g })
							if !slices.Equal(got, want) {
								t.Errorf("%s find %+v: %v, want %v", name, g, got, want)
							}
						}
					})
					tok.Invalidate()
				}
			}
		}

		// A session that can withhold nothing, and rows without instance scope,
		// cost one narrowed statement and never the full grant set.
		setInstanceStepUp(t, db, true)
		tok := authz.NewTxToken()
		defer tok.Invalidate()
		statements := countedStatements(t, t.Context(), db, func(r *authn.Resolver) {
			az := authz.NewTxAuthorizer(r, tok)
			if _, err := az.CallerGrantRowsInOrg(t.Context(), stepped, orgA); err != nil {
				t.Fatal(err)
			}
			if _, err := az.CallerGrantRowsByCapability(t.Context(), local, domain.CapManageMembers); err != nil {
				t.Fatal(err)
			}
			if _, err := az.CallerGrantRowsByCapability(t.Context(), unstepped, domain.CapRead); err != nil {
				t.Fatal(err)
			}
			if _, err := az.FindGrantRows(t.Context(), principal, grants[0]); err != nil {
				t.Fatal(err)
			}
		})
		want := []string{"ListGrantRowsForPrincipalInOrg", "ListGrantRowsForPrincipalByCapability", "ListGrantRowsForPrincipalByCapability", "FindGrantRows"}
		if !slices.Equal(statements, want) {
			t.Errorf("statements = %v, want %v", statements, want)
		}
	})
}
