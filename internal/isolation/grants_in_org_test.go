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
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
)

// The chokepoint's narrowed grant read must be the matching subset of the full
// read under every gate, and must mark the protected org exactly when the full
// read does (#1691).
func TestGrantsInOrgMatchesTheFullRead(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		principal := seedMatrixPrincipal(t, db, "grants-in-org", []domain.Grant{
			{Capability: domain.CapInstanceConfig},
			{Capability: domain.CapRead, Scope: domain.Scope{Org: orgA}},
			{Capability: domain.CapEdit, Scope: domain.Scope{Org: orgA, Project: prjA1}},
			{Capability: domain.CapRead, Scope: domain.Scope{Org: orgB}},
		})
		elsewhere := seedMatrixPrincipal(t, db, "grants-in-org-elsewhere", []domain.Grant{
			{Capability: domain.CapRead, Scope: domain.Scope{Org: orgB}},
		})
		temporary := seedMatrixPrincipal(t, db, "grants-in-org-temporary", nil)
		none := seedMatrixPrincipal(t, db, "grants-in-org-none", nil)

		const past, future = "'2026-01-02T00:00:00.000000Z'", "'2099-01-01T00:00:00.000000Z'"
		for i, g := range []struct {
			principal         domain.PrincipalID
			org, project, env string
			expires           string
		}{
			{principal, "org_a", "prj_a1", "env_a1", future},
			{temporary, "org_b", "prj_b1", "env_b1", future},
			{none, "org_a", "prj_a1", "env_a1", past},
		} {
			execRaw(t, db, fmt.Sprintf(`INSERT INTO access_requests(id,org_id,project_id,environment_id,policy_id,policy_version,requester_principal_id,capabilities,duration_seconds,reason,state,created_at,review_expires_at,granted_at,expires_at) `+
				`VALUES ('ar_narrow_%d','%s','%s','%s','policy_fixture',1,'%s','["reveal"]',1,'narrowed read fixture','granted',%s,%s,%s,%s)`,
				i, g.org, g.project, g.env, g.principal, ts, g.expires, ts, g.expires))
			execRaw(t, db, fmt.Sprintf(`INSERT INTO access_grants(id,principal_id,capability,org_id,project_id,env_id,request_id,created_at,expires_at) `+
				`VALUES ('ag_narrow_%d','%s','reveal','%s','%s','%s','ar_narrow_%d',%s,%s)`,
				i, g.principal, g.org, g.project, g.env, i, ts, g.expires))
		}
		execRaw(t, db, fmt.Sprintf(`INSERT INTO snapshots
			(id, org_id, project_id, environment_id, revision, schema_revision, published_by, published_at)
			VALUES ('snp_narrow', '%s', '%s', '%s', 1, 1, 'matrix-admin', %s)`, orgA, prjA1, envA1, ts))
		execRaw(t, db, fmt.Sprintf(`INSERT INTO self_config_binding
			(id, owner_instance_id, adoption_key, adopted_by, org_id, project_id, environment_id, schema_version, generation, desired_revision, desired_snapshot_id, incarnation, created_at, updated_at)
			VALUES (1, 'narrow-owner', 'narrow-adoption', 'matrix-admin', '%s', '%s', '%s', 1, 1, 1, 'snp_narrow', 'narrow-incarnation', %s, %s)`,
			orgA, prjA1, envA1, ts, ts))

		compare := func(state string) {
			t.Helper()
			for _, p := range []domain.PrincipalID{principal, elsewhere, temporary, none} {
				for _, org := range []domain.OrgID{"", orgA, orgB, "org_without_rows"} {
					countedResolver(t, t.Context(), db, func(r *authn.Resolver) {
						read := func(grants []domain.Grant, err error) ([]string, bool) {
							t.Helper()
							if err != nil {
								t.Fatalf("%s %s %q: %v", state, p, org, err)
							}
							protected, err := r.IsSelfConfigScope(t.Context(), domain.Scope{Org: orgA})
							if err != nil {
								t.Fatal(err)
							}
							var out []string
							for _, g := range grants {
								if g.Scope.Org == "" || g.Scope.Org == org {
									out = append(out, fmt.Sprintf("%+v", g))
								}
							}
							slices.Sort(out)
							return out, protected
						}
						want, wantProtected := read(r.Grants(t.Context(), p))
						narrowed, err := r.GrantsInOrg(t.Context(), p, org)
						for _, g := range narrowed {
							if g.Scope.Org != "" && g.Scope.Org != org {
								t.Errorf("%s %s %q: read another org's grant %+v", state, p, org, g)
							}
						}
						got, gotProtected := read(narrowed, err)
						if !slices.Equal(got, want) || gotProtected != wantProtected {
							t.Errorf("%s %s %q: grants %v protected %v, want %v protected %v", state, p, org, got, gotProtected, want, wantProtected)
						}
					})
				}
			}
		}
		compare("active")
		ids := fmt.Sprintf("('%s','%s','%s','%s')", principal, elsewhere, temporary, none)
		execRaw(t, db, "UPDATE principals SET privacy_state = 'restricted' WHERE id IN "+ids)
		compare("restricted")
		execRaw(t, db, "UPDATE principals SET privacy_state = 'active', containment_state = 'contained', contained_at = "+ts+", contained_incident_id = 'inc_test' WHERE id IN "+ids)
		compare("contained")
		execRaw(t, db, "UPDATE principals SET containment_state = 'none', contained_at = NULL, contained_incident_id = NULL WHERE id IN "+ids)
		execRaw(t, db, "UPDATE auth_instance_state SET restore_epoch = restore_epoch + 1")
		compare("unreconciled")
	})
}

// authorize() reads only the narrowed statement, at both depths, and a missing
// chain runs the statement a refused one does.
func TestAuthorizeReadsNarrowedGrants(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		principal := seedMatrixPrincipal(t, db, "authorize-narrowed", []domain.Grant{
			{Capability: domain.CapRead, Scope: domain.Scope{Org: orgB}},
		})
		caller := authz.Identity{Principal: principal, Class: domain.ClassHuman}
		// grantKey is the principal and org the last narrowed grant read bound.
		var grantKey string
		observe := func(q string, args []any) {
			if queryIdentity(q) == "ListGrantsForPrincipalInOrg" {
				grantKey = fmt.Sprint(args[:2])
			}
		}
		statements := func(op authz.Operation, scope domain.Scope) []string {
			t.Helper()
			tok := authz.NewTxToken()
			defer tok.Invalidate()
			return observedStatements(t, context.Background(), db, observe, func(r *authn.Resolver) {
				_, err := authz.NewTxAuthorizer(r, tok).Authorize(t.Context(), caller, op, scope)
				if !errors.Is(err, domain.ErrNotFound) && !errors.Is(err, domain.ErrUnauthorized) {
					t.Fatalf("%s %+v: %v, want a refusal", op, scope, err)
				}
			})
		}
		refused := statements(authz.OpOrgGet, domain.Scope{Org: orgA})
		missing := statements(authz.OpOrgGet, domain.Scope{Org: "org_missing"})
		for name, got := range map[string][]string{
			"refused": refused, "missing": missing, "instance": statements(authz.OpOrgCreate, domain.Scope{}),
		} {
			if !slices.Contains(got, "ListGrantsForPrincipalInOrg") || slices.Contains(got, "ListGrantsForPrincipal") {
				t.Errorf("%s statements = %v, want the narrowed grant read only", name, got)
			}
		}
		if !slices.Equal(refused, missing) {
			t.Errorf("missing chain statements %v, refused %v", missing, refused)
		}
		// The caller holds grants in the asserted org and only the project is
		// missing: the decoy reads those same grants.
		refused = statements(authz.OpProjectRename, domain.Scope{Org: orgB, Project: prjB1})
		refusedKey := grantKey
		missing = statements(authz.OpProjectRename, domain.Scope{Org: orgB, Project: "prj_missing"})
		if grantKey != refusedKey || !strings.Contains(grantKey, string(orgB)) {
			t.Errorf("missing project read grants keyed %s, refused %s; want both keyed by %s", grantKey, refusedKey, orgB)
		}
		if !slices.Equal(refused, missing) {
			t.Errorf("missing project statements %v, refused %v", missing, refused)
		}
	})
}

// A developer credential decides from its authority principal's grants in the
// credential's own org; that principal's grants elsewhere change nothing.
func TestDeveloperDeliveryReadsTheAuthoritysOrgGrants(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		env := scopeEnv(orgA, prjA1, envA1)
		other := []domain.Grant{
			{Capability: domain.CapRead, Scope: domain.Scope{Org: orgB}},
			{Capability: domain.CapReveal, Scope: domain.Scope{Org: orgB}},
		}
		holder := seedMatrixPrincipal(t, db, "developer-authority", append([]domain.Grant{
			{Capability: domain.CapRead, Scope: env}, {Capability: domain.CapReveal, Scope: env},
		}, other...))
		elsewhere := seedMatrixPrincipal(t, db, "developer-authority-elsewhere", other)
		for authority, want := range map[domain.PrincipalID]error{holder: nil, elsewhere: domain.ErrNotFound} {
			caller := authz.Identity{Principal: "devp_narrowed", Class: domain.ClassDeveloper, AuthorityPrincipal: authority, DeveloperScope: env}
			tok := authz.NewTxToken()
			var err error
			statements := countedStatements(t, t.Context(), db, func(r *authn.Resolver) {
				_, err = authz.NewTxAuthorizer(r, tok).Authorize(t.Context(), caller, authz.OpDeliveryFetch, env)
			})
			tok.Invalidate()
			if !errors.Is(err, want) {
				t.Errorf("authority %s: %v, want %v", authority, err, want)
			}
			if !slices.Contains(statements, "ListGrantsForPrincipalInOrg") || slices.Contains(statements, "ListGrantsForPrincipal") {
				t.Errorf("authority %s statements = %v, want the narrowed grant read only", authority, statements)
			}
		}
	})
}
