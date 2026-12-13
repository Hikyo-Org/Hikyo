package isolation

import (
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
)

// A developer credential reaches one environment. Every entry point must refuse
// anything else before it reads, so an existing foreign scope and a missing one
// cost the same query work (#1713).
func TestDeveloperForeignScopeRefusalParity(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		caller := authz.Identity{
			Principal: "dev_parity", Class: domain.ClassDeveloper, CredentialID: "cred_parity",
			AuthorityPrincipal: carol, DeveloperScope: scopeEnv(orgA, prjA1, envA1),
		}
		entries := map[string]func(*authz.TxAuthorizer, domain.Scope) error{
			"Authorize": func(az *authz.TxAuthorizer, scope domain.Scope) error {
				_, err := az.Authorize(t.Context(), caller, authz.OpDeliveryFetch, scope)
				return err
			},
			"AuthorizeKey": func(az *authz.TxAuthorizer, scope domain.Scope) error {
				_, err := az.AuthorizeKey(t.Context(), caller, authz.OpDeliveryFetch, scope, authz.KeyByID("key_parity"))
				return err
			},
			"AuthorizeRule": func(az *authz.TxAuthorizer, scope domain.Scope) error {
				project := domain.Scope{Org: scope.Org, Project: scope.Project}
				_, err := az.AuthorizeRule(t.Context(), caller, authz.OpRuleCreate, project, domain.Rule{
					Org: scope.Org, Capability: domain.CapRead,
					Where: domain.Where{Projects: []domain.ProjectID{scope.Project}, EnvMode: domain.AxisAll, KeyMode: domain.AxisAll},
				})
				return err
			},
		}
		for name, entry := range entries {
			// refuse also checks the audit record of the refusal and returns its
			// payload keys (developer-credentials ADR: refused use is recorded
			// with the developer actor and credential).
			refuse := func(scope domain.Scope) (statements, payloadKeys []string) {
				t.Helper()
				tok := authz.NewTxToken()
				defer tok.Invalidate()
				var err error
				var denials []authz.Denial
				names := countedStatements(t, t.Context(), db, func(r *authn.Resolver) {
					az := authz.NewTxAuthorizer(r, tok)
					err = entry(az, scope)
					denials = az.PendingDenials()
				})
				if !errors.Is(err, domain.ErrNotFound) {
					t.Fatalf("%s %v: err %v, want not found", name, scope, err)
				}
				if len(denials) != 1 {
					t.Fatalf("%s %v: %d denials, want one", name, scope, len(denials))
				}
				d, actor := denials[0], audit.Actor{ID: "dev_parity", CredentialID: "cred_parity"}
				if d.Trail != audit.TrailInstance || d.Event.Type != audit.EventGrantDenied || d.Event.Payload["resolution"] != "unresolvable" ||
					d.Event.Actor != actor || d.Event.AuthorityID != string(carol) {
					t.Fatalf("%s %v: denial %+v on trail %v, want an unresolvable instance denial by the developer credential", name, scope, d.Event, d.Trail)
				}
				return names, slices.Sorted(maps.Keys(d.Event.Payload))
			}
			foreign, foreignKeys := refuse(scopeEnv(orgB, prjB1, envB1))
			missing, missingKeys := refuse(scopeEnv(orgB, "prj_missing", "env_missing"))
			if !slices.Equal(foreignKeys, missingKeys) {
				t.Errorf("%s: foreign denial payload keys %v, missing %v; want the same", name, foreignKeys, missingKeys)
			}
			if !slices.Equal(foreign, missing) || len(foreign) != 0 {
				t.Errorf("%s: foreign scope read %v, missing scope read %v; want no reads for either", name, foreign, missing)
			}
		}

		// The same gate covers another operation on the credential's own
		// environment, and an instance operation.
		for op, call := range map[authz.Operation]func(*authz.TxAuthorizer) error{
			authz.OpValueSet: func(az *authz.TxAuthorizer) error {
				_, err := az.AuthorizeKey(t.Context(), caller, authz.OpValueSet, caller.DeveloperScope, authz.KeyByID("key_parity"))
				return err
			},
			authz.OpRotateDEK: func(az *authz.TxAuthorizer) error {
				_, err := az.Authorize(t.Context(), caller, authz.OpRotateDEK, domain.Scope{})
				return err
			},
		} {
			tok := authz.NewTxToken()
			var err error
			names := countedStatements(t, t.Context(), db, func(r *authn.Resolver) {
				err = call(authz.NewTxAuthorizer(r, tok))
			})
			tok.Invalidate()
			if !errors.Is(err, domain.ErrNotFound) || len(names) != 0 {
				t.Errorf("%s: statements %v, err %v; want not found with no reads", op, names, err)
			}
		}
	})
}
