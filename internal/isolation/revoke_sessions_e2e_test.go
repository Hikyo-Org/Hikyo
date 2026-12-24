package isolation

import (
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// DEC-22: the host-local instance-wide revocation ends every session and
// developer delegation, changes no sign-in credential, and is attributed to
// local host authority.
func TestBreakGlassRevokeAllSessions(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		f := ceremonyFixture(t, db, "revoke-all")
		mintDeveloperWithPasskey(t, db, &f, time.Hour)
		developers := &service.DeveloperCredentials{DB: db}
		other := sessionWithWindows(t, db, root)
		if _, _, err := developers.List(ctx, service.Bearer(other), domain.Scope{}); err != nil {
			t.Fatal(err)
		}

		result, err := f.admin.auth.BreakGlassRevokeAllSessions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if result.Sessions < 2 || result.Principals < 2 || result.DeveloperCredentials != 1 {
			t.Fatalf("result = %+v", result)
		}
		for _, token := range []string{f.admin.token, other} {
			if _, _, err := developers.List(ctx, service.Bearer(token), domain.Scope{}); err == nil {
				t.Fatal("a session survived instance-wide revocation")
			}
		}
		rows, _, err := developers.List(ctx, service.Bearer(sessionWithWindows(t, db, f.admin.boot.PrincipalID)), domain.Scope{})
		if err != nil || len(rows) != 1 || rows[0].RevokedAt.IsZero() {
			t.Fatalf("developer delegation not durably revoked: %+v, %v", rows, err)
		}
		// Not a lockdown: the existing sign-in method still works.
		if _, err := discoverableLogin(t, f.admin.auth, ctx, f.device); err != nil {
			t.Fatalf("sign-in after revocation: %v", err)
		}
		for _, typ := range []audit.EventType{audit.EventAuthInstanceSessionsRevoked, audit.EventDeveloperCredentialRevoked} {
			trail, err := (&service.Audits{DB: db}).InstanceQuery(ctx, root, service.AuditFilter{Type: string(typ), Limit: 10})
			if err != nil || len(trail.Events) != 1 || trail.Events[0].Actor.Class != audit.ActorBreakGlass {
				t.Fatalf("%s audit = %+v, %v", typ, trail, err)
			}
		}
		// A second run with nothing left is safe and still recorded.
		if _, err := f.admin.auth.BreakGlassRevokeAllSessions(ctx); err != nil {
			t.Fatal(err)
		}
	})
}
