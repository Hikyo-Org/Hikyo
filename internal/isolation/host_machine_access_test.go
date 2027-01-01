package isolation

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/operation"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/testutil/reflectx"
)

// The host's emergency view lists one account's machine access and, only when
// asked, halts its rotations. It changes nothing else (#2313).
func TestBreakGlassMachineAccess(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		newIncidentWorld(t, db)
		seedRotation(t, db, "rot_host_mine", "org_a", "prj_a1", "env_a1", incTarget)
		seedRotation(t, db, "rot_host_mine_b", "org_b", "prj_b1", "env_b1", incTarget)
		seedRotation(t, db, "rot_host_other", "org_a", "prj_a1", "env_a1", incResponder)
		execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by) VALUES ('mcr_host', 'sa_it', 'hikyo-token', `+blobLit(db, []byte("verifier-mcr-host"))+`, 'hk_secret_prefix', 'indefinite', (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`, 'usr_itarget')`)
		execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, expires_at, credential_epoch, created_at, created_by) VALUES ('mcr_host_finite', 'sa_it', 'hikyo-token', `+blobLit(db, []byte("verifier-finite"))+`, 'hk_secret_prefix', 'finite', '2099-01-01T00:00:00.000000Z', (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`, 'usr_itarget')`)
		// The first rotation delivered a credential and has an unsettled extend of it.
		execRaw(t, db, `INSERT INTO rotation_runs (id, org_id, project_id, environment_id, rotation_id, generation, run_trigger, phase, candidate_handle, candidate_valid_until, published_revision, revocation_delay_seconds, started_at, phase_at, next_attempt_at) VALUES ('run_host','org_a','prj_a1','env_a1','rot_host_mine',1,'schedule','done','role_host','2099-01-01T00:00:00.000000Z',3,3600,`+ts+`,`+ts+`,`+ts+`)`)
		execRaw(t, db, `INSERT INTO rotation_effects (id, org_id, project_id, environment_id, run_id, kind, intent_audit_id, created_at) VALUES ('rfx_host','org_a','prj_a1','env_a1','run_host','extend','aud_host',`+ts+`)`)
		// Dead or foreign: none of these may be listed.
		for id, end := range map[string][2]string{
			"mcr_host_revoked": {"revoked_at", ts}, "mcr_host_expired": {"expires_at", "'2026-01-01T00:00:01.000000Z'"}, "mcr_host_epoch": {"credential_epoch", "99"},
		} {
			execRaw(t, db, `INSERT INTO machine_credentials (id, service_account_id, kind, verifier, prefix_hint, lifetime, credential_epoch, created_at, created_by) VALUES ('`+id+`', 'sa_it', 'hikyo-token', `+blobLit(db, []byte("verifier-"+id))+`, 'hk_secret_prefix', 'indefinite', (SELECT credential_epoch FROM auth_instance_state WHERE id = 1), `+ts+`, 'usr_itarget')`)
			if end[0] == "expires_at" {
				execRaw(t, db, `UPDATE machine_credentials SET lifetime = 'finite', expires_at = `+end[1]+` WHERE id = '`+id+`'`)
			} else {
				execRaw(t, db, `UPDATE machine_credentials SET `+end[0]+` = `+end[1]+` WHERE id = '`+id+`'`)
			}
		}
		for id, set := range map[string]string{
			"devc_host_revoked": `revoked_at = ` + ts, "devc_host_expired": `expires_at = '2026-01-01T00:00:01.000000Z'`,
			"devc_host_epoch": `credential_epoch = 99`, "devc_host_generation": `authority_generation = 99`,
		} {
			insertDeveloperCredential(t, db, id, "devp_"+id, string(incTarget), "org_a", "prj_a1", "env_a1", "2099-01-01T00:00:00.000000Z")
			execRaw(t, db, `UPDATE developer_credentials SET `+set+` WHERE id = '`+id+`'`)
		}
		insertDeveloperCredential(t, db, "devc_other", "devp_other", string(incResponder), "org_a", "prj_a1", "env_a1", "2099-01-01T00:00:00.000000Z")
		execRaw(t, db, `INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_other', 'machine', 'workload', `+ts+`)`)
		execRaw(t, db, `INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by) VALUES ('sa_other', 'mch_other', 'org_a', 'prj_a1', 'other-sa', 'workload', `+ts+`, '`+string(incResponder)+`')`)
		auth := &service.Auth{DB: db}
		ctx := t.Context()
		untouched := func() string {
			return queryStrings(t, db, `SELECT id || containment_state || CAST(session_generation AS TEXT) || '|' FROM principals ORDER BY id`) +
				queryStrings(t, db, `SELECT id || '|' FROM grants ORDER BY id`) +
				queryStrings(t, db, `SELECT id || '|' FROM sessions ORDER BY id`) +
				queryStrings(t, db, `SELECT id || COALESCE(CAST(revoked_at AS TEXT),'') || '|' FROM machine_credentials ORDER BY id`) +
				queryStrings(t, db, `SELECT id || COALESCE(CAST(revoked_at AS TEXT),'') || '|' FROM developer_credentials ORDER BY id`)
		}
		before, other := untouched(), rotationRow(t, db, "rot_host_other")
		events := func(kind, table string) int64 {
			return queryInt(t, db, `SELECT COUNT(*) FROM `+table+` WHERE type = '`+kind+`'`)
		}

		// payloads returns the payloads of one instance event type, oldest first.
		payloads := func(kind string) []string {
			raw := queryStrings(t, db, `SELECT CAST(payload AS TEXT) || '|' FROM audit_instance_events WHERE type = '`+kind+`' AND object_id = '`+string(incTarget)+`' ORDER BY seq`)
			return strings.Split(strings.TrimSuffix(raw, "|"), "|")
		}
		wantPayload := func(got string, want map[string]any) {
			t.Helper()
			var have map[string]any
			if err := json.Unmarshal([]byte(got), &have); err != nil || !maps.Equal(have, want) {
				t.Fatalf("payload = %s (%v), want %v", got, err, want)
			}
		}

		for _, halt := range []bool{false, true} {
			_, err := auth.BreakGlassMachineAccess(ctx, incGhost, halt)
			if !errors.Is(err, service.ErrHostPrincipalUnknown) || strings.Contains(err.Error(), "run it again") {
				t.Fatalf("a mistyped principal, halt %v = %v", halt, err)
			}
		}
		// A machine identity is no account: its listing would hide its own token.
		for _, halt := range []bool{false, true} {
			if _, err := auth.BreakGlassMachineAccess(ctx, "mch_other", halt); !errors.Is(err, service.ErrHostPrincipalUnknown) || !strings.Contains(err.Error(), "machine identity") {
				t.Fatalf("a machine principal, halt %v = %v", halt, err)
			}
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type LIKE 'incident.host_%'`); n != 0 {
			t.Fatalf("a refused run recorded %d events", n)
		}
		listed, err := auth.BreakGlassMachineAccess(ctx, incTarget, false)
		if err != nil {
			t.Fatal(err)
		}
		envA := domain.Scope{Org: "org_a", Project: "prj_a1", Env: "env_a1"}
		want := service.MachineAccess{
			ServiceAccounts: []service.HostServiceAccount{{ID: "sa_it", Name: "it-sa", Scope: domain.Scope{Org: "org_a", Project: "prj_a1"},
				Credentials: []service.HostCredential{{ID: "mcr_host", Kind: "hikyo-token"}, {ID: "mcr_host_finite", Kind: "hikyo-token", ExpiresAt: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)}}}},
			DeveloperCredentials: []service.HostDeveloperCredential{{ID: "devc_it", Scope: envA, ExpiresAt: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)}},
			Rotations: []service.HostRotation{
				{ID: "rot_host_mine", State: store.RotationStateActive, Scope: envA, CredentialExpiresAt: "2099-01-01T00:00:00Z", CredentialPossiblyUntil: "2099-01-02T00:00:00Z"},
				{ID: "rot_host_mine_b", State: store.RotationStateActive, Scope: domain.Scope{Org: "org_b", Project: "prj_b1", Env: "env_b1"}},
			},
		}
		if !reflectx.Equal(listed, want) {
			t.Fatalf("listing = %+v\nwant      %+v", listed, want)
		}
		counts := map[string]any{"service_accounts": 1.0, "machine_credentials": 2.0, "developer_credentials": 1.0, "rotations": 2.0, "rotations_halted": 0.0, "halt": false, "partial": false}
		wantPayload(payloads("incident.host_machine_access")[0], counts)
		if got := rotationRow(t, db, "rot_host_mine"); got != "active//1" || events("rotation.configured", "audit_tenant_events") != 0 {
			t.Fatalf("a listing changed the rotation: %s", got)
		}

		halted, err := auth.BreakGlassMachineAccess(ctx, incTarget, true)
		if err != nil {
			t.Fatal(err)
		}
		if halted.Halted != 2 || halted.Rotations[0].State != store.RotationStateHalted || halted.Rotations[1].State != store.RotationStateHalted {
			t.Fatalf("halt = %+v", halted)
		}
		counts["halt"], counts["rotations_halted"] = true, 2.0
		wantPayload(payloads("incident.host_machine_access")[1], counts)
		wantPayload(payloads("incident.host_rotations_halted")[0], map[string]any{"rotations_halted": 2.0, "rotations_held": 0.0})
		if got := rotationRow(t, db, "rot_host_mine_b"); got != "halted/incident_contained/2" {
			t.Fatalf("the other organisation's rotation = %s", got)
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
		// Every record of the run is break-glass, from the CLI, under one id, and
		// each tenant event sits in its own rotation's organisation.
		if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events AS i JOIN audit_instance_events AS a ON a.correlation_id = i.correlation_id JOIN audit_tenant_events AS t ON t.correlation_id = i.correlation_id JOIN rotations AS r ON r.id = t.object_id AND r.org_id = t.org_id
			WHERE i.type='incident.host_rotations_halted' AND a.type='incident.host_machine_access' AND t.type='rotation.configured' AND CAST(t.payload AS TEXT) LIKE '%"halted"%' AND CAST(t.payload AS TEXT) LIKE '%"incident_contained"%'
			AND i.actor_class='break-glass' AND a.actor_class='break-glass' AND t.actor_class='break-glass' AND i.origin='cli' AND a.origin='cli' AND t.origin='cli'`); n != 2 {
			t.Fatalf("halt records sharing the run's id = %d, want 2", n)
		}
		// Refused before the halt: this account's rotation is still active.
		if _, err := auth.BreakGlassMachineAccess(operation.WithNetwork(ctx), incResponder, true); err == nil {
			t.Fatal("a network context reached the host command")
		}
		if got := rotationRow(t, db, "rot_host_other"); got != other {
			t.Fatalf("a refused network call moved the rotation: %s", got)
		}
		if n := events("rotation.configured", "audit_tenant_events"); n != 2 {
			t.Fatalf("halt records = %d, want 2", n)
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
		seedRotation(t, db, "rot_host_off", "org_a", "prj_a1", "env_a1", incHostLocal)
		execRaw(t, db, `UPDATE rotations SET state = 'paused', next_run_at = NULL WHERE id = 'rot_host_local'`)
		execRaw(t, db, `UPDATE rotations SET state = 'disabled', next_run_at = NULL WHERE id = 'rot_host_off'`)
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
		wantHeld := func(halted float64) {
			t.Helper()
			raw := queryStrings(t, db, `SELECT CAST(payload AS TEXT) || '|' FROM audit_instance_events WHERE type = 'incident.host_rotations_halted' AND object_id = '`+string(incHostLocal)+`' ORDER BY seq`)
			all := strings.Split(strings.TrimSuffix(raw, "|"), "|")
			wantPayload(all[len(all)-1], map[string]any{"rotations_halted": halted, "rotations_held": 1.0})
		}
		wantHeld(1)
		// A page that only passed rotations over is recorded too.
		if held, err := auth.BreakGlassMachineAccess(ctx, incHostLocal, true); err != nil || held.Halted != 0 || held.Held != 1 {
			t.Fatalf("held only = %+v, %v", held, err)
		}
		wantHeld(0)
		if n := events("incident.host_rotations_halted", "audit_instance_events"); n != 3 {
			t.Fatalf("halt page records = %d, want 3", n)
		}
		// A halt past one page covers them all.
		for i := range 101 {
			seedRotation(t, db, fmt.Sprintf("rot_bulk_%03d", i), "org_a", "prj_a1", "env_a1", incLimited)
		}
		pages := events("incident.host_rotations_halted", "audit_instance_events")
		if bulk, err := auth.BreakGlassMachineAccess(ctx, incLimited, true); err != nil || bulk.Halted != 101 || bulk.Partial() {
			t.Fatalf("bulk halt = %d partial %v, %v", bulk.Halted, bulk.Partial(), err)
		}
		if n := events("incident.host_rotations_halted", "audit_instance_events") - pages; n != 2 {
			t.Fatalf("page records = %d, want one per page", n)
		}
		// Live delegations are capped too, and dead ones do not use up the room.
		for i := range 1_000 {
			id := fmt.Sprintf("devc_bulk_%04d", i)
			insertDeveloperCredential(t, db, id, "devp_"+id, string(incResponder), "org_a", "prj_a1", "env_a1", "2099-01-01T00:00:00.000000Z")
		}
		if many, err := auth.BreakGlassMachineAccess(ctx, incResponder, false); err != nil || len(many.DeveloperCredentials) != 1_000 || !many.MoreDeveloperCredentials || many.MoreRotations {
			t.Fatalf("1001 live delegations = %d partial %v, %v", len(many.DeveloperCredentials), many.Partial(), err)
		}
		execRaw(t, db, `UPDATE developer_credentials SET revoked_at = `+ts+` WHERE id = 'devc_other'`)
		if many, err := auth.BreakGlassMachineAccess(ctx, incResponder, false); err != nil || len(many.DeveloperCredentials) != 1_000 || many.Partial() {
			t.Fatalf("1000 live delegations = %d partial %v, %v", len(many.DeveloperCredentials), many.Partial(), err)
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
		// A second page that fails keeps and reports the first.
		haltedBeforeFailure := int64(100)
		for i := range 101 {
			seedRotation(t, db, fmt.Sprintf("rot_split_%03d", i), "org_a", "prj_a1", "env_a1", incInstance)
		}
		splitCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		pagesStarted := 0
		split := &service.Auth{DB: db, Now: func() time.Time {
			if pagesStarted++; pagesStarted == 2 {
				cancel()
			}
			return time.Now()
		}}
		stopped, err := split.BreakGlassMachineAccess(splitCtx, incInstance, true)
		if err == nil || !strings.Contains(err.Error(), "run it again") || stopped.Halted != 100 || rotationRow(t, db, "rot_split_099") != "halted/incident_contained/2" {
			t.Fatalf("failed second page = %d halted, %v", stopped.Halted, err)
		}
		// Past the cap the listing says it is partial.
		for i := range 900 {
			seedRotation(t, db, fmt.Sprintf("rot_cap_%03d", i), "org_a", "prj_a1", "env_a1", incLimited)
		}
		for i := range 1001 {
			id := fmt.Sprintf("bulk_%04d", i)
			execRaw(t, db, `INSERT INTO principals (id, kind, class, created_at) VALUES ('mch_`+id+`', 'machine', 'workload', `+ts+`)`)
			execRaw(t, db, `INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by) VALUES ('sa_`+id+`', 'mch_`+id+`', 'org_a', 'prj_a1', '`+id+`', 'workload', `+ts+`, '`+string(incLimited)+`')`)
		}
		capped, err := auth.BreakGlassMachineAccess(ctx, incLimited, false)
		if err != nil || !capped.MoreRotations || !capped.MoreServiceAccounts || capped.MoreDeveloperCredentials || len(capped.Rotations) != 1000 || len(capped.ServiceAccounts) != 1000 {
			t.Fatalf("past the cap = %d rotations, %d service accounts, partial %v, %v", len(capped.Rotations), len(capped.ServiceAccounts), capped.Partial(), err)
		}
		// The pages follow each other: no row is listed twice.
		distinct := map[string]bool{}
		for i := range 1000 {
			distinct[capped.Rotations[i].ID], distinct[capped.ServiceAccounts[i].ID] = true, true
		}
		if len(distinct) != 2000 {
			t.Fatalf("the capped listing has %d distinct ids, want 2000", len(distinct))
		}
		if raw := queryStrings(t, db, `SELECT CAST(payload AS TEXT) FROM audit_instance_events WHERE type = 'incident.host_machine_access' ORDER BY seq DESC LIMIT 1`); !strings.Contains(strings.ReplaceAll(raw, " ", ""), `"partial":true`) {
			t.Fatalf("the capped listing recorded %s", raw)
		}
		// A repeat halts nothing again.
		again, err := auth.BreakGlassMachineAccess(ctx, incTarget, true)
		if err != nil || again.Halted != 0 || events("rotation.configured", "audit_tenant_events") != 105+haltedBeforeFailure {
			t.Fatalf("repeat = %+v, %v", again, err)
		}
	})
}

// No account incident opens on a contained, restricted or erased account, so this is
// the one listing of all it left behind. Admission refuses its delegations; everything else is listed.
func TestBreakGlassMachineAccessOfAStoppedAccount(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		newIncidentWorld(t, db)
		seedRotation(t, db, "rot_stopped", "org_a", "prj_a1", "env_a1", incTarget)
		auth := &service.Auth{DB: db}
		records := int64(0)
		check := func(state string, delegations int) {
			t.Helper()
			for _, halt := range []bool{false, true} {
				execRaw(t, db, `UPDATE rotations SET state = 'active', halt_reason = NULL, next_run_at = `+ts+` WHERE id = 'rot_stopped'`)
				got, err := auth.BreakGlassMachineAccess(t.Context(), incTarget, halt)
				if err != nil {
					t.Fatalf("%s, halt %v: %v", state, halt, err)
				}
				records++
				if len(got.DeveloperCredentials) != delegations || len(got.ServiceAccounts) != 1 || len(got.Rotations) != 1 || (got.Halted == 1) != halt || got.Partial() {
					t.Errorf("%s, halt %v = %+v", state, halt, got)
				}
				if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_instance_events WHERE type = 'incident.host_machine_access' AND object_id = '`+string(incTarget)+`'`); n != records {
					t.Errorf("%s, halt %v: %d records, want %d", state, halt, n, records)
				}
			}
		}
		check("active", 1)
		for _, state := range []string{
			`containment_state = 'contained', contained_at = ` + ts + `, contained_incident_id = 'inc_test'`,
			`containment_state = 'none', contained_at = NULL, contained_incident_id = NULL, privacy_state = 'restricted'`,
			`privacy_state = 'erased'`,
		} {
			execRaw(t, db, `UPDATE principals SET `+state+` WHERE id = '`+string(incTarget)+`'`)
			check(state, 0)
		}
	})
}
