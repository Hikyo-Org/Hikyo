package isolation

import (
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
