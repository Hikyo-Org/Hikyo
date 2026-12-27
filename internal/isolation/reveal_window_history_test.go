package isolation

import (
	"errors"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// #1540: a holder of reveal or reveal-history who has no read may read the
// environment's window and run its ceremony. Nobody else learns it exists, and
// the window discloses nothing by itself.
func TestRevealWindowAdmitsDisclosureHoldersWithoutRead(t *testing.T) {
	for _, tc := range []struct {
		name, keep string
		admitted   bool
	}{
		{"history", "reveal-history", true},
		{"reveal", "reveal", true},
		{"neither", "edit", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEngines(t, func(t *testing.T, db *store.DB) {
				ctx := t.Context()
				ceremony := ceremonyFixture(t, db, "window-"+tc.name)
				auth, token := ceremony.admin.auth, ceremony.admin.token
				principal := string(ceremony.admin.boot.PrincipalID)
				// The fixture grants at org scope; keep only the one under test.
				id := "g_cer_window-" + tc.name + "_"
				for _, cap := range []string{"read", "edit", "publish", "reveal", "project-settings"} {
					if cap != tc.keep {
						execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id='`+id+cap+`'`)
						execRaw(t, db, `DELETE FROM grants WHERE id='`+id+cap+`'`)
					}
				}
				if tc.keep == "reveal-history" {
					execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES ('`+id+`h', '`+principal+`', 'reveal-history', 'org_a', NULL, NULL, `+ts+`)`)
					execRaw(t, db, `INSERT INTO grant_origins (id, grant_id, kind, subject, created_at) VALUES ('gor_`+id+`h', '`+id+`h', 'manual', '`+principal+`', `+ts+`)`)
				}
				scope := scopeEnv(orgA, prjA1, envA1)
				_, windowErr := (&service.Reveal{DB: db, Auth: auth}).Window(ctx, service.Bearer(token), scope)
				_, startErr := auth.ReauthPasskeyStart(ctx, token, disclosureReauthIntent(t, service.PurposeReveal, string(envA1), nil))
				if !tc.admitted {
					_, missing := auth.ReauthPasskeyStart(ctx, token, disclosureReauthIntent(t, service.PurposeReveal, "env_does_not_exist", nil))
					assertUniformNotFound(t, windowErr, missing)
					assertUniformNotFound(t, startErr, missing)
					return
				}
				if windowErr != nil || startErr != nil {
					t.Fatalf("window = %v, ceremony start = %v, want both admitted", windowErr, startErr)
				}
				if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type='auth.reveal_window_read' AND actor_id='`+principal+`'`); n != 1 {
					t.Fatalf("window reads recorded = %d, want 1", n)
				}
				opened := passkeyCeremony(t, auth, ctx, token, service.PurposeReveal, string(envA1), nil, ceremony.device)
				if _, err := ceremony.values.Get(ctx, service.Bearer(opened.SessionToken), scope, ceremonySecretA, true); !errors.Is(err, domain.ErrNotFound) && !errors.Is(err, domain.ErrUnauthorized) {
					t.Fatalf("disclosure without read = %v, want refused", err)
				}
			})
		})
	}
}
