package isolation

import (
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

func shareStamp(v time.Time) string {
	return "'" + store.CanonTime(v).Format("2006-01-02T15:04:05.000000Z") + "'"
}

type shareTenant struct{ org, project, env, principal string }

var (
	shareBusy  = shareTenant{"org_a", "prj_a1", "env_a1", "usr_alice"}
	shareOther = shareTenant{"org_b", "prj_b1", "env_b1", "usr_bob"}
)

func (s shareTenant) chain() string { return fmt.Sprintf("'%s','%s','%s'", s.org, s.project, s.env) }

func (s shareTenant) provider(t *testing.T, db *store.DB, now time.Time) {
	t.Helper()
	execRaw(t, db, fmt.Sprintf(`INSERT INTO dynamic_providers (id,org_id,project_id,kind,origin,tls_mode,grant_role,authority_principal_id,state,created_at) VALUES ('dpr_%s','%s','%s','postgres','postgres://share.example/db','verify-full','reader','%s','active',%s)`,
		s.org, s.org, s.project, s.principal, shareStamp(now)))
}

func (s shareTenant) lease(t *testing.T, db *store.DB, id string, now, due time.Time) {
	t.Helper()
	execRaw(t, db, fmt.Sprintf(`INSERT INTO dynamic_leases (id,org_id,project_id,environment_id,provider_id,principal_id,principal_class,provider_handle,state,max_ttl_seconds,last_transition_at,next_attempt_at,created_at) VALUES ('%s',%s,'dpr_%s','%s','human','role-%s','revoking',60,%s,%s,%s)`,
		id, s.chain(), s.org, s.principal, id, shareStamp(now), shareStamp(due), shareStamp(now)))
}

// rotation inserts one active rotation. With run it is not due itself and holds one
// published run that owes the revoke of its superseded role.
func (s shareTenant) rotation(t *testing.T, db *store.DB, id string, now, due time.Time, run bool) {
	t.Helper()
	next := due
	if run {
		next = now.Add(24 * time.Hour)
	}
	execRaw(t, db, fmt.Sprintf(`INSERT INTO rotations (id,org_id,project_id,environment_id,provider_id,key_id,username_key_id,interval_seconds,revocation_delay_seconds,authority_principal_id,created_by,state,next_run_at,created_at,updated_at) VALUES ('%s',%s,'dpr_%s','pw_%s','user_%s',86400,60,'%s','%s','active',%s,%s,%s)`,
		id, s.chain(), s.org, id, id, s.principal, s.principal, shareStamp(next), shareStamp(now), shareStamp(now)))
	if run {
		execRaw(t, db, fmt.Sprintf(`INSERT INTO rotation_runs (id,org_id,project_id,environment_id,rotation_id,generation,run_trigger,phase,candidate_handle,superseded_handle,published_revision,revocation_delay_seconds,started_at,phase_at,next_attempt_at) VALUES ('%s',%s,'%s',1,'schedule','overlap','new-%s','old-%s',1,60,%s,%s,%s)`,
			id, s.chain(), id, id, id, shareStamp(now), shareStamp(now), shareStamp(due)))
	}
}

// With a backlog of older work in one org, another org's single job is claimed
// second, and the busy org still stops at four running jobs.
func TestWorkerClaimsServeTheLeastBusyOrgFirst(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		now := time.Now().UTC().Truncate(time.Second)
		until := now.Add(time.Hour)
		shareBusy.provider(t, db, now)
		shareOther.provider(t, db, now)
		for i := range 6 {
			due := now.Add(time.Duration(i-60) * time.Minute)
			shareBusy.lease(t, db, fmt.Sprintf("busy_%d", i), now, due)
			shareBusy.rotation(t, db, fmt.Sprintf("busy_%d", i), now, due, true)
		}
		shareOther.lease(t, db, "other", now, now)
		shareOther.rotation(t, db, "other", now, now, true)

		leases, rotations := store.NewDynamicRuntime(db), store.NewRotationRuntime(db)
		want := []string{"busy_0", "other", "busy_1", "busy_2", "busy_3"}
		for name, claim := range map[string]func() (string, bool, error){
			"lease": func() (string, bool, error) {
				c, ok, err := leases.ClaimDueLease(t.Context(), "w", now, until)
				return c.ID, ok, err
			},
			"rotation run": func() (string, bool, error) {
				c, ok, err := rotations.ClaimDueRun(t.Context(), "w", now, until, now)
				return c.ID, ok, err
			},
		} {
			var got []string
			for range 8 {
				id, ok, err := claim()
				if err != nil {
					t.Fatalf("%s claim: %v", name, err)
				}
				if ok {
					got = append(got, id)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s claims = %v, want %v", name, got, want)
			}
		}

		// A due start follows the same order: org_a runs two jobs and org_b
		// one, so org_b's rotation starts although org_a's has waited longer.
		execRaw(t, db, `UPDATE rotation_runs SET lease_owner=NULL,lease_expires_at=NULL WHERE id IN ('busy_1','busy_2')`)
		shareBusy.rotation(t, db, "busy_start", now, now.Add(-time.Hour), false)
		shareOther.rotation(t, db, "other_start", now, now, false)
		if due, ok, err := rotations.DueRotation(t.Context(), now); err != nil || !ok || due.ID != "other_start" {
			t.Errorf("due rotation = %q (%v, %v), want other_start", due.ID, ok, err)
		}
	})
}

// A rotation start does not wait for the due runs of other orgs, however many.
func TestRotationStartSweepDoesNotWaitForDueRuns(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		x := newRotExec(t, db)
		started := x.create(rotPasswordKey, rotUsernameKey)
		x.advance(25 * time.Hour)
		shareOther.provider(t, db, x.now())
		for i := range 3 {
			shareOther.rotation(t, db, fmt.Sprintf("backlog_%d", i), x.now(), x.now().Add(-48*time.Hour), true)
		}
		if worked, err := x.exec.RunRotationStartSweep(tctx(t), x.worker); err != nil || !worked {
			t.Fatalf("start sweep = %v, %v", worked, err)
		}
		if got := x.runPhases(started.ID); got != "overlap," && got != "done," {
			t.Fatalf("the due rotation's run is %q, want one published run", got)
		}
		if n := queryInt(t, db, `SELECT COUNT(*) FROM rotation_runs WHERE org_id='org_b' AND lease_claim_token<>0`); n != 0 {
			t.Fatalf("the start sweep claimed %d of the other org's runs", n)
		}
	})
}

// A deferral or a halt decided on a rotation that another worker has since started
// changes nothing.
func TestRotationStaleVerdictLeavesAStartedRotationAlone(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		x := newRotExec(t, db)
		created := x.create(rotPasswordKey, rotUsernameKey)
		x.advance(25 * time.Hour)
		due, ok, err := x.exec.Runtime.DueRotation(tctx(t), x.now())
		if err != nil || !ok {
			t.Fatalf("due rotation: %v, %v", ok, err)
		}
		x.requireSweep(x.worker, true)
		row := func() string {
			return queryStrings(t, db, "SELECT state || ' ' || next_run_at FROM rotations WHERE id='"+created.ID+"'")
		}
		before := row()
		if err := x.exec.Runtime.DeferRotation(tctx(t), due, x.now().Add(5*time.Minute), x.now()); err != nil {
			t.Fatal(err)
		}
		if halted, err := x.exec.Runtime.HaltRotation(tctx(t), due, "gate_failed", x.now(), store.RotationAudit{}); err != nil || halted {
			t.Fatalf("a stale halt = %v, %v", halted, err)
		}
		if after := row(); after != before {
			t.Fatalf("a stale verdict moved the rotation: %s -> %s", before, after)
		}
	})
}

// While another transaction holds a due rotation's row, neither a start nor a halt
// lands. The sweep must report no work, or every loop repeats it without a pause.
func TestRotationSweepReportsNoWorkWhileTheRowIsHeld(t *testing.T) {
	t.Parallel()
	for name, grouped := range map[string]bool{"start": false, "halt": true} {
		t.Run(name, func(t *testing.T) {
			db := seededDB(t, openPostgres)
			x := newRotExec(t, db)
			rot := x.create(rotPasswordKey, rotUsernameKey)
			if grouped {
				x.groupKey(rotUsernameKey) // the gate refuses it, so the sweep halts it
			}
			x.advance(24*time.Hour + time.Minute)
			release := holdRowLock(t, db, "rotations", rot.ID)
			x.requireSweep(x.worker, false)
			release()
			x.requireSweep(x.worker, true)
		})
	}
}

// Two rotations of one org publish one after the other on a node, so the org's other
// publish slots stay free. PostgreSQL only: SQLite has one writer anyway.
func TestRotationPublishesOfOneOrgTakeTurns(t *testing.T) {
	t.Parallel()
	x := newRotExec(t, seededDB(t, openPostgres))
	x.create(rotPasswordKey, rotUsernameKey)
	x.create(rotSecondKey, rotSecondUser)
	x.advance(24*time.Hour + time.Minute)
	var minted, publishing atomic.Int64
	bothMinted, second := make(chan struct{}), make(chan error, 1)
	x.ctl.at = func(point, _ string) {
		if point == "create:after" && minted.Add(1) == 2 {
			close(bothMinted)
		}
	}
	x.exec.Revisions.PublishProbe = &rotPublishProbe{onBefore: func() {
		if publishing.Add(1) != 1 {
			return
		}
		go func() {
			_, err := x.exec.RunRotationStartSweep(tctx(t), "wrk_b")
			second <- err
		}()
		select {
		case <-bothMinted:
			time.Sleep(time.Second) // without a turn the second publish gets here in milliseconds
		case <-time.After(10 * time.Second):
			t.Error("the second rotation did not mint")
		}
		if n := publishing.Load(); n != 1 {
			t.Errorf("%d publishes of one org ran at once", n)
		}
	}}
	x.requireSweep(x.worker, true)
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if n := queryInt(t, x.db, `SELECT COUNT(*) FROM rotation_runs WHERE phase='overlap'`); n != 2 {
		t.Fatalf("%d of 2 rotations published", n)
	}
}

// Every write of a lease, a rotation run and an SSH revocation survives one
// serialization conflict and lands exactly once. The trigger fails the first
// attempt of each write; its sequence is not rolled back, so the second passes.
func TestWorkerWritesRerunAfterASerializationConflict(t *testing.T) {
	t.Parallel()
	db := seededDB(t, openPostgres)
	now := time.Now().UTC().Truncate(time.Second)
	shareBusy.provider(t, db, now)
	shareBusy.lease(t, db, "lease", now, now)
	shareBusy.rotation(t, db, "run", now, now, true)
	shareSSHCertificates(t, db, shareBusy, "crt", 1)
	execRaw(t, db, `CREATE SEQUENCE share_conflict`)
	execRaw(t, db, `CREATE FUNCTION share_conflict() RETURNS trigger AS $$ BEGIN IF nextval('share_conflict') % 2 = 1 THEN RAISE EXCEPTION 'conflict' USING ERRCODE='40001'; END IF; RETURN NEW; END $$ LANGUAGE plpgsql`)
	for _, on := range []string{"UPDATE ON dynamic_leases", "INSERT ON dynamic_effects", "UPDATE ON rotation_runs", "UPDATE ON ssh_certificates"} {
		execRaw(t, db, `CREATE TRIGGER share_conflict BEFORE `+on+` FOR EACH ROW EXECUTE FUNCTION share_conflict()`)
	}
	writes := int64(0)
	step := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		writes++
		if got := queryInt(t, db, `SELECT last_value FROM share_conflict`); got != 2*writes {
			t.Fatalf("%s took %d attempts in total, want %d", name, got, 2*writes)
		}
	}

	leases := store.NewDynamicRuntime(db)
	lease, ok, err := leases.ClaimDueLease(t.Context(), "w", now, now.Add(time.Hour))
	if !ok {
		t.Fatalf("lease claim: %v", err)
	}
	step("lease claim", err)
	step("lease release", leases.Retry(t.Context(), lease, now))
	lease, _, err = leases.ClaimDueLease(t.Context(), "w", now, now.Add(time.Hour))
	step("second lease claim", err)
	if lease.Attempt != 2 || lease.ClaimToken != 2 {
		t.Fatalf("a rerun claim counted twice: %+v", lease)
	}
	effect, err := leases.RecordIntent(t.Context(), lease, "revoke")
	step("lease intent", err)
	step("lease outcome", leases.RecordOutcome(t.Context(), lease, effect, "revoke", "success", "revoked", time.Time{}, time.Time{}))
	if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type LIKE 'dynamic.lease_transition_%'`); n != 2 {
		t.Errorf("lease transition audit rows = %d, want one intent and one outcome", n)
	}

	rotations := store.NewRotationRuntime(db)
	run, ok, err := rotations.ClaimDueRun(t.Context(), "w", now, now.Add(time.Hour), now)
	if !ok {
		t.Fatalf("run claim: %v", err)
	}
	step("run claim", err)
	step("run settle", rotations.Settle(t.Context(), run, store.RotationSettle{Now: now, FromPhases: []string{"overlap"}, Phase: "overlap", NextAttempt: now.Add(time.Hour)}))

	page, err := store.NewSSHRuntime(db).ListLiveCertificates(t.Context(), now, "", 10)
	if err != nil || len(page) != 1 {
		t.Fatalf("live certificates = %d (%v), want 1", len(page), err)
	}
	changed, err := store.NewSSHRuntime(db).RevokeForAuthority(t.Context(), page[0], store.CanonTime(now))
	step("certificate revocation", err)
	if n := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type='ssh.certificate_revoked'`); !changed || n != 1 {
		t.Errorf("certificate revocation changed=%v with %d audit rows, want true and 1", changed, n)
	}
}

// shareSSHCertificates gives the tenant one CA and profile, with its principal as
// the profile's only requester, and n live certificates requested by it.
func shareSSHCertificates(t *testing.T, db *store.DB, s shareTenant, prefix string, n int) {
	t.Helper()
	now := time.Now().UTC()
	at, before := shareStamp(now), shareStamp(now.Add(time.Hour))
	if queryInt(t, db, `SELECT COUNT(*) FROM ssh_cas WHERE id='ca_`+s.org+`'`) == 0 {
		execRaw(t, db, fmt.Sprintf(`INSERT INTO ssh_cas (id,org_id,project_id,environment_id,name,state,authority_principal_id,created_at) VALUES ('ca_%s',%s,'c','active','%s',%s)`, s.org, s.chain(), s.principal, at))
		execRaw(t, db, fmt.Sprintf(`INSERT INTO ssh_ca_keys (id,org_id,project_id,environment_id,ca_id,algorithm,public_key,fingerprint,origin,private_key_ciphertext,state,created_at) VALUES ('k_%s',%s,'ca_%s','ed25519','p','f','generated','x','active',%s)`, s.org, s.chain(), s.org, at))
		execRaw(t, db, fmt.Sprintf(`INSERT INTO ssh_profiles (id,org_id,project_id,environment_id,ca_id,name,principals,source_addresses,extensions,key_algorithms,default_ttl_seconds,max_ttl_seconds,state,created_at,updated_at) VALUES ('p_%s',%s,'ca_%s','p','[]','[]','[]','[]',60,60,'enabled',%s,%s)`, s.org, s.chain(), s.org, at, at))
		execRaw(t, db, fmt.Sprintf(`INSERT INTO ssh_profile_requesters (org_id,project_id,environment_id,profile_id,principal_id,created_at) VALUES (%s,'p_%s','%s',%s)`, s.chain(), s.org, s.principal, at))
	}
	serial := queryInt(t, db, `SELECT COUNT(*) FROM ssh_certificates`)
	for i := range n {
		execRaw(t, db, fmt.Sprintf(`INSERT INTO ssh_certificates (id,org_id,project_id,environment_id,ca_id,ca_key_id,profile_id,serial,key_id,principals,public_key_fingerprint,key_algorithm,key_origin,valid_after,valid_before,requester_principal_id,requester_class,state,created_at) VALUES ('%s_%03d',%s,'ca_%s','k_%s','p_%s',%d,'k','[]','f','ed25519','supplied',%s,%s,'%s','human','issued',%s)`,
			prefix, i, s.chain(), s.org, s.org, s.org, serial+int64(i)+1, at, before, s.principal, at))
	}
}

// One requester's certificates share one authority decision, but only within a
// pass and one org, and never past the profile's requester list.
func TestSSHSweepReusesOnlyALiveAuthorityWithinOnePass(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		svc := &service.SSH{DB: db, Runtime: store.NewSSHRuntime(db)}
		sweep := func(want int) {
			t.Helper()
			if n, err := svc.RunSweep(t.Context()); err != nil || n != want {
				t.Fatalf("sweep revoked %d (%v), want %d", n, err, want)
			}
		}
		// The same requester has no authority in the other org.
		nobody := shareOther
		nobody.principal = shareBusy.principal
		shareSSHCertificates(t, db, shareBusy, "a", 3)
		shareSSHCertificates(t, db, nobody, "b", 3)
		sweep(3)
		if n := queryInt(t, db, `SELECT COUNT(*) FROM ssh_certificates WHERE state='revoked' AND org_id='org_b'`); n != 3 {
			t.Fatalf("revoked %d of the certificates the requester has no authority for, want 3", n)
		}
		// Off the requester list of one profile, still authorized through another.
		execRaw(t, db, `INSERT INTO ssh_profiles (id,org_id,project_id,environment_id,ca_id,name,principals,source_addresses,extensions,key_algorithms,default_ttl_seconds,max_ttl_seconds,state,created_at,updated_at) SELECT 'p_unlisted',org_id,project_id,environment_id,ca_id,'unlisted',principals,source_addresses,extensions,key_algorithms,default_ttl_seconds,max_ttl_seconds,state,created_at,updated_at FROM ssh_profiles WHERE id='p_org_a'`)
		execRaw(t, db, `UPDATE ssh_certificates SET profile_id='p_unlisted' WHERE id='a_002'`)
		sweep(1)
		if n := queryInt(t, db, `SELECT COUNT(*) FROM ssh_certificates WHERE state='revoked' AND id='a_002'`); n != 1 {
			t.Fatal("an authorized requester's other certificates shielded one it is no longer listed for")
		}
		execRaw(t, db, `DELETE FROM grant_origins WHERE grant_id IN (SELECT id FROM grants WHERE principal_id='usr_alice')`)
		execRaw(t, db, `DELETE FROM grants WHERE principal_id='usr_alice'`)
		sweep(2)
	})
}

func TestSSHSweepCostFollowsRequestersNotCertificates(t *testing.T) {
	counter := &statementCounter{names: map[string]int{}}
	db := openObservedPostgres(t, counter)
	svc := &service.SSH{DB: db, Runtime: store.NewSSHRuntime(db)}
	sweep := func() error {
		n, err := svc.RunSweep(t.Context())
		if err == nil && n != 0 {
			err = fmt.Errorf("revoked %d certificates of an authorized requester", n)
		}
		return err
	}
	shareSSHCertificates(t, db, shareBusy, "few", 2)
	few := counter.during(t, sweep)
	shareSSHCertificates(t, db, shareBusy, "many", 20)
	assertFixedStatements(t, few, counter.during(t, sweep))
}
