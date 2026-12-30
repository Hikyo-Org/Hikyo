package isolation

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/operation"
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
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events AS i JOIN audit_tenant_events AS t ON t.correlation_id = i.correlation_id WHERE i.type='incident.host_rotations_halted' AND i.actor_class='break-glass' AND t.type='rotation.configured'`); n != 1 {
			t.Fatalf("halt records sharing the run's id = %d, want 1", n)
		}
		if _, err := auth.BreakGlassMachineAccess(operation.WithNetwork(ctx), incTarget, true); err == nil {
			t.Fatal("a network context reached the host command")
		}
		if n := events("rotation.configured", "audit_tenant_events"); n != 1 {
			t.Fatalf("halt records = %d, want 1", n)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type='incident.host_machine_access' AND actor_class='break-glass'`); n != 2 {
			t.Fatalf("break-glass records = %d, want 2", n)
		}
		// Delegations outlive the account's grants, and an instance capability
		// holder, which no incident opens, is listed and halted too.
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE principal_id = 'usr_itarget')`)
		execRaw(t, db, `DELETE FROM grants WHERE principal_id = 'usr_itarget'`)
		if got, err := auth.BreakGlassMachineAccess(ctx, incTarget, false); err != nil || len(got.DeveloperCredentials) != 1 {
			t.Fatalf("without grants = %+v, %v", got.DeveloperCredentials, err)
		}
		seedRotation(t, db, "rot_host_local", "org_a", "prj_a1", "env_a1", incHostLocal)
		seedRotation(t, db, "rot_host_held", "org_a", "prj_a1", "env_a1", incHostLocal)
		seedRotation(t, db, "rot_host_done", "org_a", "prj_a1", "env_a1", incHostLocal)
		execRaw(t, db, `UPDATE rotations SET restore_hold = TRUE WHERE id = 'rot_host_held'`)
		// Halted before the restore held it: nothing is passed over.
		execRaw(t, db, `UPDATE rotations SET restore_hold = TRUE, state = 'halted', halt_reason = 'incident_contained', next_run_at = NULL WHERE id = 'rot_host_done'`)
		local, err := auth.BreakGlassMachineAccess(ctx, incHostLocal, true)
		if err != nil || local.Halted != 1 || local.Held != 1 || len(local.Rotations) != 3 {
			t.Fatalf("instance capability holder = %+v, %v", local, err)
		}
		for _, r := range local.Rotations {
			if r.RestoreHeld != (r.ID != "rot_host_local") || (r.State == store.RotationStateHalted) == (r.ID == "rot_host_held") {
				t.Fatalf("rotation %+v", r)
			}
		}
		// A halt past one page covers them all.
		for i := range 101 {
			seedRotation(t, db, fmt.Sprintf("rot_bulk_%03d", i), "org_a", "prj_a1", "env_a1", incLimited)
		}
		pages := events("incident.host_rotations_halted", "audit_instance_events")
		if bulk, err := auth.BreakGlassMachineAccess(ctx, incLimited, true); err != nil || bulk.Halted != 101 || bulk.Partial {
			t.Fatalf("bulk halt = %d partial %v, %v", bulk.Halted, bulk.Partial, err)
		}
		if n := events("incident.host_rotations_halted", "audit_instance_events") - pages; n != 2 {
			t.Fatalf("page records = %d, want one per page", n)
		}
		// A listing that fails after the halt still says and records what was
		// halted.
		seedRotation(t, db, "rot_after_fail", "org_a", "prj_a1", "env_a1", incLimited)
		recorded := events("incident.host_rotations_halted", "audit_instance_events")
		execRaw(t, db, `ALTER TABLE developer_credentials RENAME TO developer_credentials_gone`)
		failed, err := auth.BreakGlassMachineAccess(ctx, incLimited, true)
		execRaw(t, db, `ALTER TABLE developer_credentials_gone RENAME TO developer_credentials`)
		if err == nil || failed.Halted != 1 || events("incident.host_rotations_halted", "audit_instance_events") != recorded+1 {
			t.Fatalf("failed listing after a halt = %+v, %v", failed, err)
		}
		// Past the cap the listing says it is partial.
		for i := range 900 {
			seedRotation(t, db, fmt.Sprintf("rot_cap_%03d", i), "org_a", "prj_a1", "env_a1", incLimited)
		}
		if capped, err := auth.BreakGlassMachineAccess(ctx, incLimited, false); err != nil || !capped.Partial || len(capped.Rotations) != 1000 {
			t.Fatalf("1002 rotations = %d partial %v, %v", len(capped.Rotations), capped.Partial, err)
		}
		// A repeat halts nothing again.
		again, err := auth.BreakGlassMachineAccess(ctx, incTarget, true)
		if err != nil || again.Halted != 0 || events("rotation.configured", "audit_tenant_events") != 104 {
			t.Fatalf("repeat = %+v, %v", again, err)
		}
	})
}
