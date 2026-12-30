package isolation

import (
	"errors"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// The host's emergency view lists one account's machine access and, only when
// asked, halts its rotations. It changes nothing else (#2313).
func TestBreakGlassMachineAccess(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		newIncidentWorld(t, db)
		seedRotation(t, db, "rot_host_mine", "org_a", "prj_a1", "env_a1", incTarget)
		seedRotation(t, db, "rot_host_other", "org_a", "prj_a1", "env_a1", incResponder)
		execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by) VALUES ('mcr_host', 'sa_it', 'hikyo-token', `+blobLit(db, []byte("verifier-mcr-host"))+`, 'hk_secret_prefix', 'indefinite', (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`, 'usr_itarget')`)
		auth := &service.Auth{DB: db}
		ctx := t.Context()
		untouched := func() string {
			return queryStrings(t, db, `SELECT id || containment_state || '|' FROM principals ORDER BY id`) +
				queryStrings(t, db, `SELECT id || '|' FROM sessions ORDER BY id`) +
				queryStrings(t, db, `SELECT id || COALESCE(CAST(revoked_at AS TEXT),'') || '|' FROM machine_credentials ORDER BY id`) +
				queryStrings(t, db, `SELECT id || COALESCE(CAST(revoked_at AS TEXT),'') || '|' FROM developer_credentials ORDER BY id`)
		}
		before, other := untouched(), rotationRow(t, db, "rot_host_other")
		events := func(kind, table string) int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM `+table+` WHERE type = '`+kind+`'`)
		}

		if _, err := auth.BreakGlassMachineAccess(ctx, incGhost, true); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("a mistyped principal = %v, want not found", err)
		}
		listed, err := auth.BreakGlassMachineAccess(ctx, incTarget, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(listed.ServiceAccounts) != 1 || listed.ServiceAccounts[0].ID != "sa_it" || len(listed.ServiceAccounts[0].Credentials) != 1 ||
			len(listed.DeveloperCredentials) != 1 || len(listed.Rotations) != 1 || listed.Rotations[0].State != store.RotationStateActive || listed.Halted != 0 {
			t.Fatalf("listing = %+v", listed)
		}
		if got := rotationRow(t, db, "rot_host_mine"); got != "active//1" || events("rotation.configured", "audit_tenant_events") != 0 {
			t.Fatalf("a listing changed the rotation: %s", got)
		}

		halted, err := auth.BreakGlassMachineAccess(ctx, incTarget, true)
		if err != nil {
			t.Fatal(err)
		}
		if halted.Halted != 1 || halted.Rotations[0].State != store.RotationStateHalted {
			t.Fatalf("halt = %+v", halted)
		}
		if got := rotationRow(t, db, "rot_host_mine"); got != "halted/incident_contained/2" {
			t.Fatalf("rotation = %s", got)
		}
		if got := rotationRow(t, db, "rot_host_other"); got != other {
			t.Fatalf("another account's rotation moved: %s", got)
		}
		if after := untouched(); after != before {
			t.Fatalf("the command changed something else:\n before %s\n after  %s", before, after)
		}
		if n := events("incident.host_machine_access", "audit_instance_events"); n != 2 {
			t.Fatalf("host access records = %d, want 2", n)
		}
		if n := events("rotation.configured", "audit_tenant_events"); n != 1 {
			t.Fatalf("halt records = %d, want 1", n)
		}
		// A repeat halts nothing again.
		again, err := auth.BreakGlassMachineAccess(ctx, incTarget, true)
		if err != nil || again.Halted != 0 || events("rotation.configured", "audit_tenant_events") != 1 {
			t.Fatalf("repeat = %+v, %v", again, err)
		}
	})
}
