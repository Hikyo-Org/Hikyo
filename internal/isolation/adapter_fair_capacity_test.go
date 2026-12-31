package isolation

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/adapter"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// seedSyncOrg gives an org of its own this many targets, each with one due sync.
// Jobs with a lower due time are older.
func seedSyncOrg(t *testing.T, db *store.DB, org string, targets int, due time.Time) {
	t.Helper()
	at := "'" + due.UTC().Format("2006-01-02T15:04:05.000000Z") + "'"
	execRaw(t, db, fmt.Sprintf(`INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ('%[1]s','%[1]s',TRUE,'{}',%[2]s)`, org, ts))
	execRaw(t, db, fmt.Sprintf(`INSERT INTO projects (id,org_id,name,created_at) VALUES ('prj_%[1]s','%[1]s','app',%[2]s)`, org, ts))
	execRaw(t, db, fmt.Sprintf(`INSERT INTO environments (id,org_id,project_id,name,note,created_at,display_order) VALUES ('env_%[1]s','%[1]s','prj_%[1]s','dev','',%[2]s,0)`, org, ts))
	execRaw(t, db, fmt.Sprintf(`INSERT INTO adapters (id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) VALUES ('adp_%[1]s','%[1]s','prj_%[1]s','forgejo','https://%[1]s.example','usr_alice','active',%[2]s)`, org, ts))
	for i := range targets {
		execRaw(t, db, fmt.Sprintf(`INSERT INTO adapter_targets (id,org_id,project_id,environment_id,adapter_id,destination_kind,destination_owner,destination_name,destination_id,name_prefix,generation,state,sync_status,active_job_id,created_at) VALUES ('tgt_%[1]s_%[2]d','%[1]s','prj_%[1]s','env_%[1]s','adp_%[1]s','repository','acme','app%[2]d',%[3]d,'',1,'active','converging','job_%[1]s_%[2]d',%[4]s)`, org, i, 100+i, ts))
		execRaw(t, db, fmt.Sprintf(`INSERT INTO adapter_outbox (id,org_id,project_id,environment_id,target_id,kind,authority_principal_id,generation,dedup_key,next_attempt_at,state,created_at) VALUES ('job_%[1]s_%[2]d','%[1]s','prj_%[1]s','env_%[1]s','tgt_%[1]s_%[2]d','converge','usr_alice',1,'tgt_%[1]s_%[2]d',%[3]s,'queued',%[3]s)`, org, i, at))
	}
}

func fairRuntime(db *store.DB) *store.AdapterRuntime {
	return store.NewAdapterRuntime(db, func(context.Context, adapter.Job, adapter.Effect) error { return nil })
}

// fairLoader runs sync as the provider of every job.
type fairLoader struct {
	sync func(context.Context, adapter.Job, adapter.Journal) error
}

type fairModule struct {
	fanoutModule
	sync func(context.Context, adapter.Journal) error
}

func (l fairLoader) Load(_ context.Context, job adapter.Job, _ adapter.Journal) (adapter.LoadedSync, error) {
	return adapter.LoadedSync{Revision: 1, Module: &fairModule{sync: func(ctx context.Context, journal adapter.Journal) error { return l.sync(ctx, job, journal) }}}, nil
}

func (m *fairModule) Sync(ctx context.Context, _ adapter.SyncRequest, journal adapter.Journal) (adapter.SyncResult, error) {
	return adapter.SyncResult{}, m.sync(ctx, journal)
}

// runSyncNodes runs one adapter worker per database handle, as that many nodes do.
func runSyncNodes(t *testing.T, nodes []*store.DB, loader adapter.Loader) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	for i, db := range nodes {
		worker := &adapter.Worker{Store: fairRuntime(db), Loader: loader, ID: fmt.Sprintf("node_%d", i), Poll: 20 * time.Millisecond}
		wg.Go(func() { worker.Run(ctx) })
	}
	stop = sync.OnceFunc(func() { cancel(); wg.Wait() })
	t.Cleanup(stop)
	return stop
}

// syncNodes opens more handles on a PostgreSQL database, each with a pool of its own.
func syncNodes(t *testing.T, db *store.DB, count int) []*store.DB {
	t.Helper()
	nodes := []*store.DB{db}
	for len(nodes) < count {
		peer, err := store.Open(t.Context(), store.Config{Engine: store.EnginePostgres, DSN: db.PG().Config().ConnString()}, isolationAdmission(t, db))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = peer.Close() })
		nodes = append(nodes, peer)
	}
	return nodes
}

func waitForSyncs(t *testing.T, db *store.DB, what, where string, want int64) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		got := queryInt(t, db, `SELECT COUNT(*) FROM adapter_outbox WHERE `+where)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %d jobs, want %d", what, got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// One org whose every sync hangs keeps its four, and another org's syncs still run.
func TestAdapterSlowOrgDoesNotHoldUpAnother(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		for _, count := range []int{1, 3} {
			if count > 1 && db.Engine() != store.EnginePostgres {
				continue
			}
			t.Run(fmt.Sprintf("%d nodes", count), func(t *testing.T) {
				slow, quick := fmt.Sprintf("slow%d", count), fmt.Sprintf("quick%d", count)
				now := time.Now()
				seedSyncOrg(t, db, slow, 6, now.Add(-time.Hour))
				stop := runSyncNodes(t, syncNodes(t, db, count), fairLoader{sync: func(ctx context.Context, job adapter.Job, _ adapter.Journal) error {
					if job.OrgID == slow {
						<-ctx.Done()
					}
					return ctx.Err()
				}})
				waitForSyncs(t, db, "slow org running", `state='running' AND org_id='`+slow+`'`, 4)
				seedSyncOrg(t, db, quick, 3, now)
				waitForSyncs(t, db, "other org finished", `state='succeeded' AND attempt_count=1 AND org_id='`+quick+`'`, 3)
				waitForSyncs(t, db, "slow org still waiting", `state='queued' AND org_id='`+slow+`'`, 2)
				stop()
			})
		}
	})
}

// With more slow orgs than there is room for, every org gets its turn before another
// has a second one, whatever the age of the others' backlogs.
func TestAdapterClaimsTakeTurnsBetweenOrgs(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		start := time.Now()
		orgs := []string{"old1", "old2", "old3", "late"}
		for i, org := range orgs {
			seedSyncOrg(t, db, org, 5, start.Add(time.Duration(i-len(orgs))*time.Minute))
		}
		runtime := fairRuntime(db)
		var running []adapter.Job
		turns := map[string]int{}
		// Two places in all. The oldest running sync ends before each next claim.
		for step := range 3 * len(orgs) {
			if len(running) == 2 {
				// A sync ends in one of three ways, and none may win its org another turn.
				var err error
				switch step % 3 {
				case 0:
					err = runtime.Succeed(t.Context(), running[0], 1, nil, time.Now())
				case 1:
					err = runtime.Retry(t.Context(), running[0], start.Add(time.Hour), 1, nil, nil, context.DeadlineExceeded)
				case 2:
					execRaw(t, db, `UPDATE adapter_outbox SET state='superseded',lease_owner=NULL,lease_expires_at=NULL WHERE id='`+running[0].ID+`'`)
				}
				if err != nil {
					t.Fatal(err)
				}
				running = running[1:]
			}
			now := time.Now()
			job, ok, err := runtime.ClaimDue(t.Context(), "node", now, now.Add(adapter.LeaseTime))
			if err != nil || !ok {
				t.Fatalf("claim %d: ok=%v err=%v", step, ok, err)
			}
			running = append(running, job)
			turns[job.OrgID]++
			if round := step/len(orgs) + 1; turns[job.OrgID] > round {
				t.Fatalf("round %d: %s got another turn before the others: %v", round, job.OrgID, turns)
			}
		}
	})
}

// An org with a sync running waits for one with none, although that one was served later.
func TestAdapterClaimPrefersTheOrgWithFewestRunning(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		start := time.Now()
		seedSyncOrg(t, db, "busy", 2, start.Add(-2*time.Minute))
		seedSyncOrg(t, db, "idle", 2, start.Add(-time.Minute))
		runtime := fairRuntime(db)
		for step, want := range []string{"busy", "idle", "idle"} {
			now := time.Now()
			job, ok, err := runtime.ClaimDue(t.Context(), "node", now, now.Add(adapter.LeaseTime))
			if err != nil || !ok || job.OrgID != want {
				t.Fatalf("claim %d: org %q ok=%v err=%v, want %s", step, job.OrgID, ok, err, want)
			}
			if job.OrgID == "idle" {
				if err := runtime.Succeed(t.Context(), job, 1, nil, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}

// The targets of one GitHub adapter share a credential that allows one change per second.
// Side by side, large syncs would only run into their deadlines.
func TestAdapterClaimRunsOneSyncPerGitHubAdapter(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		now := time.Now()
		seedSyncOrg(t, db, "github", 3, now.Add(-2*time.Minute))
		seedSyncOrg(t, db, "forgejo", 2, now.Add(-time.Minute))
		execRaw(t, db, `UPDATE adapters SET provider='github-actions',origin='https://api.github.com' WHERE id='adp_github'`)
		// The third target belongs to a second GitHub adapter, which has a limit of its own.
		execRaw(t, db, `INSERT INTO adapters (id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) SELECT 'adp_ghes',org_id,project_id,provider,'https://ghe.example/api/v3',authority_principal_id,state,created_at FROM adapters WHERE id='adp_github'`)
		execRaw(t, db, `UPDATE adapter_targets SET adapter_id='adp_ghes' WHERE id='tgt_github_2'`)
		runtime := fairRuntime(db)
		claim := func() (job adapter.Job, ok bool) {
			t.Helper()
			at := time.Now()
			job, ok, err := runtime.ClaimDue(t.Context(), "node", at, at.Add(adapter.LeaseTime))
			if err != nil {
				t.Fatal(err)
			}
			return job, ok
		}
		var github adapter.Job
		for step, want := range []string{"job_github_0", "job_forgejo_0", "job_github_2", "job_forgejo_1"} {
			job, ok := claim()
			if !ok || job.ID != want {
				t.Fatalf("claim %d: ok=%v job %q, want %s", step, ok, job.ID, want)
			}
			if step == 0 {
				github = job
			}
		}
		if job, ok := claim(); ok {
			t.Fatalf("claimed %s beside another sync of the same GitHub adapter", job.ID)
		}
		if err := runtime.Succeed(t.Context(), github, 1, nil, time.Now()); err != nil {
			t.Fatal(err)
		}
		if job, ok := claim(); !ok || job.ID != "job_github_1" {
			t.Fatalf("after the first GitHub sync: ok=%v job %q", ok, job.ID)
		}
		// Two syncs that a crashed node of an older version left do not block each other.
		seedSyncOrg(t, db, "crashed", 2, now)
		execRaw(t, db, `UPDATE adapters SET provider='github-actions' WHERE id='adp_crashed'`)
		execRaw(t, db, `UPDATE adapter_outbox SET state='running',lease_owner='gone',lease_expires_at='2000-01-01T00:00:00.000000Z' WHERE org_id='crashed'`)
		if job, ok := claim(); !ok || job.OrgID != "crashed" {
			t.Fatalf("after a crash: ok=%v job %q", ok, job.ID)
		}
	})
}

// A publish supersedes a running sync at once, but the provider may still handle its last
// write. The new sync starts when that write has its outcome, not beside it.
func TestAdapterClaimWaitsForASupersededProviderWrite(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		publishProgressFixture(t, db)
		runtime := generatedAdapterRuntime(db)
		claim := func() (adapter.Job, bool) {
			t.Helper()
			at := time.Now()
			job, ok, err := runtime.ClaimDue(t.Context(), "node", at, at.Add(adapter.LeaseTime))
			if err != nil {
				t.Fatal(err)
			}
			return job, ok
		}
		old, ok := claim()
		if !ok {
			t.Fatal("no due sync")
		}
		journal := runtime.Journal(old)
		effect := adapter.Effect{Surface: adapter.Secret, EffectiveName: "OPEN_WRITE", Disposition: adapter.Create}
		state, err := journal.Reserve(t.Context(), effect)
		if err != nil {
			t.Fatal(err)
		}
		if err := journal.Prepare(t.Context(), effect, state); err != nil {
			t.Fatal(err)
		}
		staged, err := valueSvc(t, db).Set(t.Context(), service.LocalPrincipal(custodian), scopeEnv(orgA, prjA1, envA1), "SHARED_KEY", "published-during-a-write", nil)
		if err != nil {
			t.Fatal(err)
		}
		revisions := service.Revisions{DB: db, Keyring: probeKeyring(t, db)}
		if _, err := revisions.PublishPlanned(t.Context(), service.LocalPrincipal(custodian), scopeEnv(orgA, prjA1, envA1), service.PublishRequest{VersionIDs: []string{staged.VersionID}}); err != nil {
			t.Fatal(err)
		}
		if queryInt(t, db, `SELECT COUNT(*) FROM adapter_outbox WHERE id='`+old.ID+`' AND state='superseded'`) != 1 || queryInt(t, db, `SELECT COUNT(*) FROM adapter_outbox WHERE target_id='`+old.TargetID+`' AND state='queued'`) != 1 {
			t.Fatal("the publish did not replace the running sync")
		}
		for {
			job, ok := claim()
			if !ok {
				break
			}
			if job.TargetID == old.TargetID {
				t.Fatal("the new sync started beside an open provider write")
			}
		}
		if err := journal.Finish(t.Context(), effect, adapter.Completion{Outcome: adapter.OutcomeSuccess, State: adapter.Owned}); err != nil {
			t.Fatal(err)
		}
		if job, ok := claim(); !ok || job.TargetID != old.TargetID || job.ID == old.ID {
			t.Fatalf("after the write ended: ok=%v job %q", ok, job.ID)
		}
	})
}

// A publish locks a target and then its job. A claim must take neither while the publish
// runs, or it waits with the write lock of every other org, or the two deadlock.
func TestAdapterClaimPassesByATargetThatAnotherWriteHolds(t *testing.T) {
	t.Parallel()
	db := seededDB(t, openPostgres)
	now := time.Now()
	seedSyncOrg(t, db, "publishing", 1, now.Add(-2*time.Minute))
	seedSyncOrg(t, db, "other", 1, now.Add(-time.Minute))
	publish, err := db.PG().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = publish.Rollback(context.Background()) }()
	if _, err := publish.Exec(t.Context(), `SELECT id FROM adapter_targets WHERE id='tgt_publishing_0' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	runtime := fairRuntime(db)
	if job, ok, err := runtime.ClaimDue(ctx, "node", now, now.Add(adapter.LeaseTime)); err != nil || !ok || job.OrgID != "other" {
		t.Fatalf("claim beside a publish: org %q ok=%v err=%v", job.OrgID, ok, err)
	}
	if err := publish.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if job, ok, err := runtime.ClaimDue(ctx, "node", now, now.Add(adapter.LeaseTime)); err != nil || !ok || job.OrgID != "publishing" {
		t.Fatalf("claim after the publish: org %q ok=%v err=%v", job.OrgID, ok, err)
	}
}

// A write that hangs on a row somebody else holds must not keep a finished provider write
// from being recorded, neither on its own node nor on another.
func TestAdapterOutcomeIsRecordedBesideAHangingWrite(t *testing.T) {
	t.Parallel()
	db := seededDB(t, openPostgres)
	now := time.Now()
	node := fairRuntime(db)
	runtimes := map[string]*store.AdapterRuntime{"stuck": node, "same": node, "other": fairRuntime(db)}
	for org := range runtimes {
		seedSyncOrg(t, db, org, 1, now.Add(-time.Minute))
	}
	effect := adapter.Effect{Surface: adapter.Secret, EffectiveName: "NAME", Disposition: adapter.Create}
	journals, states := map[string]adapter.Journal{}, map[string]adapter.LedgerState{}
	for range runtimes {
		job, ok, err := node.ClaimDue(t.Context(), "node", now, now.Add(adapter.LeaseTime))
		if err != nil || !ok {
			t.Fatalf("claim: ok=%v err=%v", ok, err)
		}
		journal := runtimes[job.OrgID].Journal(job)
		state, err := journal.Reserve(t.Context(), effect)
		if err == nil && job.OrgID != "stuck" {
			err = journal.Prepare(t.Context(), effect, state)
		}
		if err != nil {
			t.Fatal(err)
		}
		journals[job.OrgID], states[job.OrgID] = journal, state
	}
	holder, err := db.PG().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), `SELECT id FROM adapter_targets WHERE id='tgt_stuck_0' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	hanging := make(chan error, 1)
	go func() { hanging <- journals["stuck"].Prepare(t.Context(), effect, states["stuck"]) }()
	for deadline := time.Now().Add(30 * time.Second); queryInt(t, db, `SELECT COUNT(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the write does not wait for the held row")
		}
	}
	// The outcome of "same" also fails to serialize three times, so only the last try records it.
	execRaw(t, db, `CREATE SEQUENCE outcome_tries`)
	execRaw(t, db, `CREATE FUNCTION refuse_outcome() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF nextval('outcome_tries') <= 3 THEN RAISE EXCEPTION 'try again' USING ERRCODE = '40001'; END IF;
		RETURN NEW;
	END $$`)
	execRaw(t, db, `CREATE TRIGGER refuse_outcome BEFORE INSERT ON audit_tenant_events FOR EACH ROW
		WHEN (NEW.type = 'adapter.push_outcome' AND NEW.org_id = 'same') EXECUTE FUNCTION refuse_outcome()`)
	for _, org := range []string{"same", "other"} {
		// The write hangs until the end of the test, so this limit only ends a failure.
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		err := journals[org].Finish(ctx, effect, adapter.Completion{Outcome: adapter.OutcomeSuccess, State: adapter.Owned})
		cancel()
		if err != nil {
			t.Fatalf("outcome of %s beside a hanging write: %v", org, err)
		}
		if got := queryInt(t, db, `SELECT COUNT(*) FROM audit_tenant_events WHERE type='adapter.push_outcome' AND org_id='`+org+`'`); got != 1 {
			t.Fatalf("recorded outcomes of %s = %d, want 1", org, got)
		}
	}
	if tries := queryInt(t, db, `SELECT last_value FROM outcome_tries`); tries != 4 {
		t.Fatalf("the outcome of same took %d tries, want 4", tries)
	}
	if len(hanging) != 0 {
		t.Fatal("the hanging write ended before the outcomes were recorded")
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-hanging; err != nil {
		t.Fatalf("the write after the row was free: %v", err)
	}
}

// Claims that race on several nodes never exceed one sync per target and four per org,
// also when a node hangs with the write lock and the others go on without it.
func TestAdapterClaimLimitsHoldWhenNodesRace(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		race := func(t *testing.T, prefix string) {
			now := time.Now().UTC()
			seedSyncOrg(t, db, prefix+"1", 9, now.Add(-time.Minute))
			seedSyncOrg(t, db, prefix+"2", 9, now.Add(-time.Minute))
			var wg sync.WaitGroup
			var mu sync.Mutex
			targets, orgs := map[string]int{}, map[string]int{}
			for i := range 12 {
				wg.Go(func() {
					runtime := fairRuntime(db)
					for {
						job, ok, err := runtime.ClaimDue(t.Context(), fmt.Sprintf("node_%d", i), now, now.Add(adapter.LeaseTime))
						if store.IsPostgresSerializationFailure(err) {
							continue
						}
						if err != nil {
							t.Error(err)
						}
						if !ok {
							return
						}
						mu.Lock()
						targets[job.TargetID]++
						orgs[job.OrgID]++
						mu.Unlock()
					}
				})
			}
			wg.Wait()
			if orgs[prefix+"1"] != 4 || orgs[prefix+"2"] != 4 || len(targets) != 8 {
				t.Fatalf("claims per org %v, per target %v", orgs, targets)
			}
		}
		race(t, "free")
		if db.Engine() != store.EnginePostgres {
			return
		}
		stuck, err := db.PG().Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer stuck.Release()
		if _, err := stuck.Exec(t.Context(), `SELECT pg_advisory_lock(x'41445054'::int, 0)`); err != nil {
			t.Fatal(err)
		}
		race(t, "stuck")
	})
}

// pushNames records this many provider writes, as a sync does.
func pushNames(ctx context.Context, journal adapter.Journal, count int) error {
	for i := range count {
		effect := adapter.Effect{Surface: adapter.Secret, EffectiveName: fmt.Sprintf("NAME_%d", i), Disposition: adapter.Create}
		state, err := journal.Reserve(ctx, effect)
		if err == nil {
			err = journal.Prepare(ctx, effect, state)
		}
		if err == nil {
			err = journal.Finish(ctx, effect, adapter.Completion{Outcome: adapter.OutcomeSuccess, State: adapter.Owned})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// A write that PostgreSQL aborts once with 40001 is replayed within the sync, so it
// neither spends an attempt nor records its outcome twice.
func TestAdapterWriteIsReplayedAfterASerializationFailure(t *testing.T) {
	t.Parallel()
	db := seededDB(t, openPostgres)
	seedSyncOrg(t, db, "replay", 1, time.Now().Add(-time.Minute))
	// nextval survives the rollback, so only the first update fails.
	execRaw(t, db, `CREATE SEQUENCE outcome_attempts`)
	execRaw(t, db, `CREATE FUNCTION fail_first_outcome() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF nextval('outcome_attempts')=1 THEN RAISE EXCEPTION 'injected conflict' USING ERRCODE='40001'; END IF; RETURN NEW; END $$`)
	execRaw(t, db, `CREATE TRIGGER fail_first_outcome BEFORE UPDATE ON adapter_effects FOR EACH ROW EXECUTE FUNCTION fail_first_outcome()`)
	worker := adapter.Worker{Store: fairRuntime(db), ID: "node", Loader: fairLoader{sync: func(ctx context.Context, _ adapter.Job, journal adapter.Journal) error {
		return pushNames(ctx, journal, 1)
	}}}
	if worked, err := worker.RunOnce(t.Context()); !worked || err != nil {
		t.Fatalf("sync = %v, %v", worked, err)
	}
	for query, want := range map[string]int64{
		`SELECT last_value FROM outcome_attempts`: 2,
		`SELECT COUNT(*) FROM adapter_outbox WHERE id='job_replay_0' AND state='succeeded' AND attempt_count=1`: 1,
		`SELECT COUNT(*) FROM audit_tenant_events WHERE type='adapter.push_outcome' AND org_id='replay'`:        1,
	} {
		if got := queryInt(t, db, query); got != want {
			t.Errorf("%s = %d, want %d", query, got, want)
		}
	}
}

// Syncs that write at the same time must not push each other into the retry curve. It
// runs alone: a stall of the shared server is not the conflict that this test is about.
func TestAdapterConcurrentSyncsSettleOnTheFirstAttempt(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		for i := range 8 {
			seedSyncOrg(t, db, fmt.Sprintf("org%d", i), 5, time.Now().Add(-time.Minute))
		}
		count := 1
		if db.Engine() == store.EnginePostgres {
			count = 3
		}
		stop := runSyncNodes(t, syncNodes(t, db, count), fairLoader{sync: func(ctx context.Context, _ adapter.Job, journal adapter.Journal) error {
			return pushNames(ctx, journal, 6)
		}})
		waitForSyncs(t, db, "unfinished or retried", `state='succeeded' AND attempt_count=1`, 40)
		stop()
	})
}
