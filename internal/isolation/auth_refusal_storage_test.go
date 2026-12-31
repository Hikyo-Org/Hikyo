package isolation

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func refusalStorageSample(t *testing.T) audit.RefusalSample {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	return audit.RefusalSample{Stage: audit.RefusalArtifact, SourceIP: "192.0.2.103", RequestID: id.String(), Operation: "whoami"}
}

func expireRefusalWindow(t *testing.T, db *store.DB) {
	t.Helper()
	start := queryInt(t, db, "SELECT window_start FROM auth_refusal_window WHERE id=1")
	if start == 0 {
		t.Fatal("no pending window")
	}
	execRaw(t, db, fmt.Sprintf("UPDATE auth_refusal_window SET window_start=%d WHERE id=1", start-60))
}

// runRefusalAuditLifecycle stages a durable fixture sample and runs the actual
// recovery sealer so registry closure requires a committed refusal event.
func runRefusalAuditLifecycle(t *testing.T, db *store.DB) {
	t.Helper()
	before := sealedRefusalCount(t, db)
	// Registry closure needs one durable fixture sample, then the real sealer.
	stageRefusal(t, db, refusalStorageSample(t))
	expireRefusalWindow(t, db)
	waitForRefusalSeal(t, db, service.NewRefusalSignals(db), before+1)
}

// awaitRefusalWriter returns once the datastore can commit a write to the
// refusal row, and leaves a warm connection in the pool. Every budgeted
// attempt runs after it, so the 100 ms covers the accounting write itself and
// not a connection dial or a stall that began earlier. A timed-out attempt
// destroys the pool's only connection; the next one would then dial inside its
// own budget, and a dial that costs about that budget on a saturated runner
// repeats the miss (#1923). It has no budget of its own: it waits out a stall.
func awaitRefusalWriter(t *testing.T, db *store.DB) {
	t.Helper()
	execRaw(t, db, "UPDATE auth_refusal_window SET state=state WHERE id=1")
}

// refusalDatastoreState says what the datastore was doing around an
// unconfirmed attempt: pool connections, and on PostgreSQL the cumulative
// checkpoint counters, so a stall from checkpoint I/O can be told apart from a
// lock wait or a dial. The writer's own error is discarded by design (#1923).
func refusalDatastoreState(t *testing.T, db *store.DB) string {
	t.Helper()
	if db.Engine() != store.EnginePostgres {
		return "sqlite"
	}
	st := db.PG().Stat()
	state := fmt.Sprintf("pool total=%d idle=%d dialed=%d", st.TotalConns(), st.IdleConns(), st.NewConnsCount())
	var timed, requested int64
	var writeMs, syncMs float64
	if err := db.PG().QueryRow(t.Context(), "SELECT num_timed, num_requested, write_time, sync_time FROM pg_stat_checkpointer").Scan(&timed, &requested, &writeMs, &syncMs); err != nil {
		return state + fmt.Sprintf("; checkpointer unreadable: %v", err)
	}
	return state + fmt.Sprintf("; checkpoints timed=%d requested=%d write=%.0fms sync=%.0fms", timed, requested, writeMs, syncMs)
}

// stageRefusal commits a fixture sample through the canonical writer. Runtime
// Record has an approved 100 ms budget and may return an unconfirmed result,
// so it is not a fixture-construction guarantee on a loaded runner.
func stageRefusal(t *testing.T, db *store.DB, sample audit.RefusalSample) {
	t.Helper()
	if err := tx.Write(t.Context(), db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		_, err := az.UpdateRequestRefusals(ctx, &sample)
		return err
	}); err != nil {
		t.Fatalf("stage refusal fixture: %v", err)
	}
}

// confirmedRefusal serves a refused request until its runtime accounting
// confirms, and returns that attempt. Record has an approved 100 ms budget and
// may report an unconfirmed result, visible only in health (auth refusal
// signals ADR); TestAuthenticationRefusalWireUnconfirmedAccounting owns that
// outcome. A test that then asserts the retained sample must know the sample
// was staged, so an unconfirmed attempt is logged and served again.
func confirmedRefusal[T any](t *testing.T, db *store.DB, signals *service.RefusalSignals, serve func() T) T {
	t.Helper()
	for attempt := 1; ; attempt++ {
		awaitRefusalWriter(t, db)
		before := signals.RefusalHealth().Failures
		result := serve()
		health := signals.RefusalHealth()
		if health.Failures == before {
			return result
		}
		if attempt == 3 {
			t.Fatalf("refusal accounting stayed unconfirmed: %+v (%s)", health, refusalDatastoreState(t, db))
		}
		t.Logf("refusal accounting attempt %d unconfirmed within its budget; serving again (%s)", attempt, refusalDatastoreState(t, db))
	}
}

// sealRefusals seals expired staging through the runtime writer, which shares
// Record's approved budget: a missed deadline is logged and sealed again, and
// any other error fails at once. A retry after a lost receipt seals nothing.
func sealRefusals(t *testing.T, db *store.DB, signals *service.RefusalSignals) {
	t.Helper()
	for attempt := 1; ; attempt++ {
		awaitRefusalWriter(t, db)
		err := signals.Seal(t.Context())
		if err == nil {
			return
		}
		if !errors.Is(err, context.DeadlineExceeded) || attempt == 3 {
			t.Fatalf("refusal seal failed: %v", err)
		}
		t.Logf("refusal seal attempt %d missed its budget; sealing again", attempt)
	}
}

// stagedRefusalCount is the exact committed count in the pending window. A
// served-again request can stage twice when a Postgres commit landed but its
// receipt was lost, so exact-count checks compare against this, not one.
func stagedRefusalCount(t *testing.T, db *store.DB) int64 {
	t.Helper()
	var window audit.RefusalWindow
	if err := json.Unmarshal([]byte(queryString(t, db, "SELECT state FROM auth_refusal_window WHERE id=1")), &window); err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, count := range window.Counts {
		total += count
	}
	return total
}

// withinOneRefusalWindow runs serve, which must record exactly refusals samples,
// and returns the staging before and after a run that stayed in one window. A
// window ends with its clock minute, however late its first refusal came, and
// the next refusal seals it into durable events and starts another. An exact
// staged count is therefore only defined inside one window. Only a changed
// window start runs serve again, and only when the staged and sealed counts
// still add up; the caller judges every other result, so a lost refusal fails.
func withinOneRefusalWindow(t *testing.T, db *store.DB, refusals int64, serve func()) (audit.RefusalWindow, audit.RefusalWindow) {
	t.Helper()
	windowStart := func() int64 {
		return queryInt(t, db, "SELECT window_start FROM auth_refusal_window WHERE id=1")
	}
	for attempt := 1; ; attempt++ {
		// An empty staging row starts at 0, so its first refusal alone would look
		// like a window change.
		if windowStart() == 0 {
			stageRefusal(t, db, refusalStorageSample(t))
		}
		start := windowStart()
		before, totalBefore := refusalWireAccounting(t, db)
		serve()
		after, totalAfter := refusalWireAccounting(t, db)
		ended := windowStart()
		if ended == start {
			return before, after
		}
		if totalAfter-totalBefore != refusals {
			t.Fatalf("window %d ended in %d with %d refusals staged or sealed, want %d", start, ended, totalAfter-totalBefore, refusals)
		}
		if attempt == 3 {
			t.Fatalf("the refusal window changed in %d consecutive attempts, last from %d to %d", attempt, start, ended)
		}
		t.Logf("refusal window %d ended during attempt %d; serving again", start, attempt)
	}
}

// A window that ends under the refusals is measured again in one window.
func TestWithinOneRefusalWindowRepeatsAfterTheWindowEnds(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		stageRefusal(t, db, refusalStorageSample(t))
		expireRefusalWindow(t, db)
		attempts := 0
		before, after := withinOneRefusalWindow(t, db, 2, func() {
			attempts++
			stageRefusal(t, db, refusalStorageSample(t))
			stageRefusal(t, db, refusalStorageSample(t))
		})
		// The clock can end a second window too, so two attempts are the minimum.
		if attempts < 2 || after.Counts[0]-before.Counts[0] != 2 || len(after.Samples)-len(before.Samples) != 2 {
			t.Fatalf("%d attempts measured %+v after %+v, want two refusals in one window", attempts, after, before)
		}
	})
}

// A database clock that steps back leaves a window that starts in the future.
// It keeps its counts, moves to the current minute, and is published once
// (#2206).
func TestRequestRefusalCountsInAWindowAheadOfTheClock(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		const start = "SELECT window_start FROM auth_refusal_window WHERE id=1"
		stageRefusal(t, db, refusalStorageSample(t))
		stepBack := func() int64 {
			ahead := queryInt(t, db, start) + 365*24*3600
			execRaw(t, db, fmt.Sprintf("UPDATE auth_refusal_window SET window_start=%d WHERE id=1", ahead))
			return ahead
		}
		// The next refusal moves the window back.
		ahead := stepBack()
		stageRefusal(t, db, refusalStorageSample(t))
		if got := queryInt(t, db, start); got >= ahead-3600 {
			t.Errorf("window start = %d, still ahead of the clock", got)
		}
		// With no refusal, the sealer does.
		ahead = stepBack()
		signals := service.NewRefusalSignals(db)
		sealRefusals(t, db, signals)
		if got := signals.RefusalHealth().PendingSince; got == 0 || got >= ahead-3600 {
			t.Errorf("pending since %d, want the current minute", got)
		}
		if got := sealedRefusalCount(t, db); got != 0 {
			t.Errorf("published %d refusals before the window ended", got)
		}
		expireRefusalWindow(t, db)
		waitForRefusalSeal(t, db, service.NewRefusalSignals(db), 2)
	})
}

func assertRetainedRefusalRequest(t *testing.T, db *store.DB, requestID, source string) {
	t.Helper()
	if requestID == "" {
		t.Fatal("no server correlation")
	}
	if sample, ok := retainedRefusalSample(t, db, requestID); !ok || sample.SourceIP != source {
		t.Fatalf("request missing from supported instance reader: %+v found=%v", sample, ok)
	}
}

func TestRequestRefusalRevokedReplayIsRetainedAndCorrelated(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		identityFixtures(t, db)
		auth := authService(t, db)
		signals := service.NewRefusalSignals(db)
		handler := server.New(&server.API{Auth: auth, Refusals: signals}, nil)
		token := refusalSession(t, db, crypto.ArtifactCLISession, "revoked")
		attempts := int64(0)
		w := confirmedRefusal(t, db, signals, func() *httptest.ResponseRecorder {
			attempts++
			r := httptest.NewRequest(http.MethodGet, api.PathPrefix+"/auth/whoami", nil)
			r.RemoteAddr = "192.0.2.103:12345"
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("X-Forwarded-For", "198.51.100.100")
			r.Header.Set(server.RefusalRequestIDHeader, "spoofed-request")
			r.Header.Set("X-Request-ID", "spoofed-request")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			return w
		})
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("replay: %d", w.Code)
		}
		requestID := w.Header().Get(server.RefusalRequestIDHeader)
		if _, err := uuid.Parse(requestID); err != nil || requestID == "spoofed-request" {
			t.Fatal("untrusted correlation")
		}
		// One count per served attempt at most; exactly one when served once.
		staged := stagedRefusalCount(t, db)
		if staged < 1 || staged > attempts {
			t.Fatalf("revoked replay staged %d counts over %d attempts", staged, attempts)
		}
		expireRefusalWindow(t, db)
		// A fresh service object recovers durable pending data without a replay.
		restarted := service.NewRefusalSignals(db)
		sealRefusals(t, db, restarted)
		page, err := (&service.Audits{DB: db}).InstanceQuery(t.Context(), root, store.AuditFilter{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, event := range page.Events {
			if event.Type != audit.EventRequestRefused {
				continue
			}
			var p struct {
				Count   int64 `json:"count"`
				Samples []struct {
					SourceIP  string `json:"source_ip"`
					RequestID string `json:"request_id"`
				} `json:"samples"`
			}
			if err := json.Unmarshal([]byte(event.RawPayload), &p); err != nil {
				t.Fatal(err)
			}
			for _, sample := range p.Samples {
				if sample.RequestID == requestID && sample.SourceIP == "192.0.2.103" && p.Count == staged {
					found = true
				}
			}
		}
		if !found {
			t.Fatal("revoked replay missing from supported instance reader")
		}
	})
}

// TestConfirmedRefusalServesAgainAfterUnconfirmedAccounting holds the staging
// writer past every attempt's budget from the first one on, as a stalled
// datastore can. The helper must see that attempt unconfirmed and return the next one,
// whose sample the reader then retains.
func TestConfirmedRefusalServesAgainAfterUnconfirmedAccounting(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		signals := service.NewRefusalSignals(db)
		h := server.New(&server.API{Auth: authService(t, db), Workspace: &service.Workspace{DB: db}, Refusals: signals}, nil)
		token, _, err := crypto.NewArtifact(crypto.ArtifactWorkspaceSession)
		if err != nil {
			t.Fatal(err)
		}
		attempts := 0
		w := confirmedRefusal(t, db, signals, func() *httptest.ResponseRecorder {
			attempts++
			if attempts == 1 {
				// The stall outlives all three budgets, so an immediate
				// re-serve would spend every attempt inside it (#1923).
				// The deferred call starts the release timer once the request is served.
				defer time.AfterFunc(5*service.RefusalDeadline, holdRefusalWriter(t, db))
			}
			r := httptest.NewRequest(http.MethodGet, api.PathPrefix+"/auth/whoami", nil)
			r.RemoteAddr = "192.0.2.103:1234"
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w
		})
		// Only the first attempt is certain to miss; a later one may too on a loaded runner.
		if w.Code != http.StatusUnauthorized || attempts < 2 || signals.RefusalHealth().Failures != uint64(attempts-1) {
			t.Fatalf("unconfirmed attempt not served again: %d attempts=%d %+v", w.Code, attempts, signals.RefusalHealth())
		}
		// A confirmed attempt is returned at once, never served again. This
		// serve records nothing, so health cannot change and the check is exact.
		served := 0
		confirmedRefusal(t, db, signals, func() int { served++; return served })
		if served != 1 {
			t.Fatalf("confirmed attempt served %d times", served)
		}
		expireRefusalWindow(t, db)
		sealRefusals(t, db, signals)
		assertRetainedRefusalRequest(t, db, w.Header().Get(server.RefusalRequestIDHeader), "192.0.2.103")
	})
}

func TestRequestRefusalFailedDedicatedCommitDoesNotSuppressFallback(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		auth := authService(t, db)
		signals := service.NewRefusalSignals(db)
		h := server.New(&server.API{Auth: auth, Settings: &service.ProjectSettings{DB: db, Auth: auth}, Refusals: signals}, nil)
		token, _, err := crypto.NewArtifact(crypto.ArtifactDeveloper)
		if err != nil {
			t.Fatal(err)
		}
		fail := authn.SetMutationFailureObserver(func(q string) error {
			if strings.Contains(q, "InsertInstanceAuditEvent") {
				return errors.New("synthetic dedicated commit failure")
			}
			return nil
		})
		path := api.PathPrefix + "/orgs/org_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fee/projects/prj_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fdd/environments/env_0193f0b4-1f2a-7c31-9c1e-2a4b6d8e0fcc/settings"
		w := confirmedRefusal(t, db, signals, func() *httptest.ResponseRecorder {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.RemoteAddr = "192.0.2.103:1234"
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w
		})
		fail()
		// The dedicated owner still fails closed. A tentative capture cannot
		// suppress the independently durable generic fallback on that response.
		if w.Code != http.StatusInternalServerError || signals.RefusalHealth().PendingSince == 0 {
			t.Fatalf("failed dedicated write suppressed fallback: %d %+v", w.Code, signals.RefusalHealth())
		}
		if got := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type='auth.artifact_class_refused'"); got != 0 {
			t.Fatalf("failed dedicated event appeared committed: %d", got)
		}
		expireRefusalWindow(t, db)
		sealRefusals(t, db, signals)
		assertRetainedRefusalRequest(t, db, w.Header().Get(server.RefusalRequestIDHeader), "192.0.2.103")
	})
}

func TestRequestRefusalFailedSealRetainsPendingAndSinkFailurePreservesWire(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		s := service.NewRefusalSignals(db)
		stageRefusal(t, db, refusalStorageSample(t))
		expireRefusalWindow(t, db)
		before := queryString(t, db, "SELECT state FROM auth_refusal_window WHERE id=1")
		start := queryInt(t, db, "SELECT window_start FROM auth_refusal_window WHERE id=1")
		fail := authn.SetMutationFailureObserver(func(q string) error {
			if strings.Contains(q, "InsertInstanceAuditEvent") {
				return errors.New("synthetic seal failure")
			}
			return nil
		})
		err := s.Record(t.Context(), refusalStorageSample(t))
		fail()
		if err == nil || s.RefusalHealth().Healthy || s.RefusalHealth().Failures != 1 {
			t.Fatal("failed seal claimed healthy accounting")
		}
		if before != queryString(t, db, "SELECT state FROM auth_refusal_window WHERE id=1") || start != queryInt(t, db, "SELECT window_start FROM auth_refusal_window WHERE id=1") {
			t.Fatal("failed seal overwrote pending evidence")
		}
		sealRefusals(t, db, s)
		// A seal that missed its budget and then succeeded is already counted.
		sealed := s.RefusalHealth().Failures
		if got := queryInt(t, db, "SELECT COUNT(*) FROM audit_instance_events WHERE type='auth.request_refused'"); got != 1 {
			t.Fatalf("seal lost or duplicated: %d", got)
		}
		auth := authService(t, db)
		handler := server.New(&server.API{Auth: auth, Refusals: s}, nil)
		fail = authn.SetMutationFailureObserver(func(q string) error {
			if strings.Contains(q, "SaveAuthRefusalWindow") {
				return errors.New("synthetic sink failure")
			}
			return nil
		})
		r := httptest.NewRequest(http.MethodGet, api.PathPrefix+"/auth/whoami", nil)
		r.RemoteAddr = "192.0.2.103:12345"
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		fail()
		if w.Code != http.StatusUnauthorized || s.RefusalHealth().Healthy || s.RefusalHealth().Failures != sealed+1 {
			t.Fatalf("sink failure changed refusal or hid failure: %d %+v", w.Code, s.RefusalHealth())
		}
	})
}

func TestRequestRefusalSharedNodesCountEveryCommittedUpdate(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		nodes := []*service.RefusalSignals{service.NewRefusalSignals(db), service.NewRefusalSignals(db)}
		var wg sync.WaitGroup
		results := make(chan error, 64)
		for i := 0; i < 64; i++ {
			sample := refusalStorageSample(t)
			wg.Add(1)
			go func() { defer wg.Done(); results <- nodes[i%2].Record(context.Background(), sample) }()
		}
		wg.Wait()
		close(results)
		var accepted int64
		for err := range results {
			if err == nil {
				accepted++
			}
		}
		// On an overloaded machine every contended write can miss its budget
		// (#2383). One quiet write outside that budget guarantees progress and
		// counts in every total below.
		awaitRefusalWriter(t, db)
		stageRefusal(t, db, refusalStorageSample(t))
		committed := assertRefusalCommittedAccounting(t, db, accepted+1, 65)
		if uint64(64-accepted) != nodes[0].RefusalHealth().Failures+nodes[1].RefusalHealth().Failures {
			t.Fatal("unaccounted failures")
		}
		expireRefusalWindow(t, db)
		seals := make(chan error, 2)
		wg.Add(2)
		for _, node := range nodes {
			go func() { defer wg.Done(); seals <- node.Seal(t.Context()) }()
		}
		wg.Wait()
		close(seals)
		var failedSeals uint64
		for err := range seals {
			if err != nil {
				failedSeals++
			}
		}
		// Contending transactions can exhaust the approved 100 ms budget.
		// Those calls must be visible as unconfirmed accounting, while a quiet
		// worker recovers the same pending window without losing or resealing it.
		if got := nodes[0].RefusalHealth().Failures + nodes[1].RefusalHealth().Failures; got != uint64(64-accepted)+failedSeals {
			t.Fatalf("concurrent seal failure accounting: %d want %d", got, uint64(64-accepted)+failedSeals)
		}
		waitForRefusalSeal(t, db, service.NewRefusalSignals(db), committed)
		if got := sealedRefusalCount(t, db); got != committed {
			t.Fatalf("shared seal lost or duplicated committed counts: %d want %d", got, committed)
		}
	})
}

func assertRefusalCommittedAccounting(t *testing.T, db *store.DB, accepted, attempts int64) int64 {
	t.Helper()
	window, sealed := refusalAccountingSnapshot(t, db)
	committed := window.Counts[0] + sealed
	// A failed COMMIT acknowledgement is unconfirmed accounting, not proof
	// of rollback. Aggregate committed counts must cover acknowledged updates
	// without exceeding the attempted count. Sealing preserves that exact total.
	if committed < accepted || committed > attempts || len(window.Samples) > 32 {
		t.Fatalf("shared count %d accepted %d attempts %d samples %d", committed, accepted, attempts, len(window.Samples))
	}
	return committed
}

// refusalAccountingSnapshot owns engine dispatch, commit-settlement fencing
// and validation; each caller applies its own stage or aggregate bounds.
func refusalAccountingSnapshot(t *testing.T, db *store.DB) (audit.RefusalWindow, int64) {
	t.Helper()
	var window audit.RefusalWindow
	var state string
	var sealed int64
	if db.Engine() == store.EnginePostgres {
		var err error
		state, sealed, err = readPostgresRefusalAccounting(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		state = queryString(t, db, "SELECT state FROM auth_refusal_window WHERE id=1")
		sealed = sealedRefusalCount(t, db)
	}
	if err := json.Unmarshal([]byte(state), &window); err != nil {
		t.Fatal(err)
	}
	if err := window.Validate(); err != nil {
		t.Fatal(err)
	}
	return window, sealed
}

func readPostgresRefusalAccounting(ctx context.Context, db *store.DB) (string, int64, error) {
	// Caller completion does not join an unacknowledged server-side COMMIT.
	// The producer's singleton writer lock fences that settlement, and keeps
	// staging and sealed counts coherent while the baseline is captured.
	tx, err := db.PG().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return "", 0, err
	}
	defer tx.Rollback(ctx)
	var state string
	if err := tx.QueryRow(ctx, "SELECT state FROM auth_refusal_window WHERE id=1 FOR UPDATE").Scan(&state); err != nil {
		return "", 0, err
	}
	var sealed int64
	if err := tx.QueryRow(ctx, "SELECT COALESCE(SUM((payload::jsonb->>'count')::bigint),0) FROM audit_instance_events WHERE type='auth.request_refused'").Scan(&sealed); err != nil {
		return "", 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", 0, err
	}
	return state, sealed, nil
}

func TestRequestRefusalUnavailableDatabaseKeepsEarlyRefusal(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		s := service.NewRefusalSignals(db)
		h := server.New(&server.API{Refusals: s}, nil)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodGet, api.PathPrefix+"/auth/whoami", nil)
		r.RemoteAddr = "192.0.2.103:1234"
		r.Header.Set("Authorization", "Bearer CANARY-BEARER")
		r.AddCookie(&http.Cookie{Name: "__Host-hikyo", Value: "CANARY-COOKIE"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized || s.RefusalHealth().Healthy || s.RefusalHealth().Failures != 1 {
			t.Fatalf("sink outage changed refusal or hid accounting uncertainty: %d %+v", w.Code, s.RefusalHealth())
		}
	})
}

// holdRefusalWriter holds the real engine writer until explicit release or
// test cleanup; both release paths share exactly one rollback owner.
func holdRefusalWriter(t *testing.T, db *store.DB) func() {
	t.Helper()
	var rollback func()
	if db.Engine() == store.EngineSQLite {
		held, err := db.BeginSQLite(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		rollback = func() { _ = held.Rollback() }
	} else {
		held, err := db.BeginPostgres(t.Context(), pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := held.Exec(t.Context(), "SELECT id FROM auth_refusal_window WHERE id=1 FOR UPDATE"); err != nil {
			_ = held.Rollback(t.Context())
			t.Fatal(err)
		}
		rollback = func() { _ = held.Rollback(t.Context()) }
	}
	release := sync.OnceFunc(rollback)
	t.Cleanup(release)
	return release
}

func TestRequestRefusalBlockedDatastoreHonorsDeadline(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		release := holdRefusalWriter(t, db)
		signals := service.NewRefusalSignals(db)
		start := time.Now()
		err := signals.Record(t.Context(), refusalStorageSample(t))
		elapsed := time.Since(start)
		release()
		if err == nil || elapsed > time.Second || signals.RefusalHealth().Failures != 1 || signals.RefusalHealth().InFlight != 0 {
			t.Fatalf("blocked sink escaped deadline/ownership: elapsed=%s err=%v health=%+v", elapsed, err, signals.RefusalHealth())
		}
		if state := queryString(t, db, "SELECT state FROM auth_refusal_window WHERE id=1"); state != `{"counts":[0,0,0,0,0],"samples":[]}` {
			t.Fatal("timed-out blocked update committed after returning")
		}
	})
}

// serverOnlyDeadline reports a deadline but never cancels, so the client cannot
// abandon the transaction: only the server-side bound can stop it.
type serverOnlyDeadline struct {
	context.Context
	at time.Time
}

func (c serverOnlyDeadline) Deadline() (time.Time, bool) { return c.at, true }
func (serverOnlyDeadline) Done() <-chan struct{}         { return nil }
func (serverOnlyDeadline) Err() error                    { return nil }

// A client that gives up cannot be what frees the refusal row: the server must
// abort the lock wait itself, leave no waiter behind, and not block later
// refusals. lock_timeout, statement_timeout and transaction_timeout share the bound,
// so any may fire. SQLite has no server to outlive the client, so only postgres runs.
func TestRequestRefusalPostgresAbortsLockedAttemptServerSide(t *testing.T) {
	db := seededDB(t, openPostgres)
	release := holdRefusalWriter(t, db)
	sample := refusalStorageSample(t)
	// One second leaves time for the polling positive control below to see the waiter.
	ctx := serverOnlyDeadline{Context: t.Context(), at: time.Now().Add(time.Second)}
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		done <- tx.Write(ctx, db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
			_, err := az.UpdateRequestRefusals(ctx, &sample)
			return err
		})
	}()
	// Row-lock waiters wait on a transactionid lock, so look for blocked backends.
	// Scoped to this database: other tests share the server and block deliberately.
	const blocked = "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND cardinality(pg_blocking_pids(pid))>0"
	for seen := false; !seen; {
		select {
		case err := <-done:
			t.Fatalf("attempt finished without ever blocking behind the held writer: %v", err)
		case <-time.After(10 * time.Millisecond):
			seen = queryInt(t, db, blocked) > 0
		}
	}
	var err error
	select {
	case err = <-done:
	case <-time.After(3 * time.Second):
		release() // unblock the writer so the goroutine and database can be torn down
		t.Logf("released writer; attempt ended with: %v", <-done)
		t.Fatal("server never aborted the lock-blocked attempt: no server-side bound")
	}
	var timedOut *pgconn.PgError
	if !errors.As(err, &timedOut) || (timedOut.Code != "55P03" && timedOut.Code != "57014" && timedOut.Code != "25P04") || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("server did not abort the lock wait as a deadline error: %v after %s", err, time.Since(start))
	}
	if waiting := queryInt(t, db, blocked); waiting != 0 {
		t.Fatalf("aborted attempt left %d blocked backends", waiting)
	}
	release()
	signals := service.NewRefusalSignals(db)
	signals.Deadline = 5 * time.Second
	if err := signals.Record(t.Context(), sample); err != nil {
		t.Fatalf("later refusal was blocked: %v", err)
	}
	if state := queryString(t, db, "SELECT state FROM auth_refusal_window WHERE id=1"); strings.Count(state, sample.RequestID) != 1 {
		t.Fatalf("expected exactly the later sample in the window: %s", state)
	}
}

// A client that takes the refusal row and then goes idle inside its transaction runs
// no statement and waits on no lock, so only transaction_timeout can free the row.
func TestRequestRefusalPostgresAbortsIdleTransactionServerSide(t *testing.T) {
	db := seededDB(t, openPostgres)
	sample := refusalStorageSample(t)
	ctx := serverOnlyDeadline{Context: t.Context(), at: time.Now().Add(time.Second)}
	err := tx.Write(ctx, db, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		if _, err := az.UpdateRequestRefusals(ctx, &sample); err != nil {
			return err
		}
		time.Sleep(1500 * time.Millisecond) // idle past the deadline, holding the row lock
		_, err := az.UpdateRequestRefusals(ctx, &sample)
		return err
	})
	var timedOut *pgconn.PgError
	if !errors.As(err, &timedOut) || timedOut.Code != "25P04" || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("idle transaction was not ended by transaction_timeout: %v", err)
	}
	if held := queryInt(t, db, "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND state LIKE 'idle in transaction%'"); held != 0 {
		t.Fatalf("aborted transaction left %d idle-in-transaction backends", held)
	}
	signals := service.NewRefusalSignals(db)
	signals.Deadline = 5 * time.Second
	if err := signals.Record(t.Context(), sample); err != nil {
		t.Fatalf("row lock was not released: %v", err)
	}
}

func sealedRefusalCount(t *testing.T, db *store.DB) int64 {
	t.Helper()
	if db.Engine() == store.EnginePostgres {
		return queryInt(t, db, "SELECT COALESCE(SUM((payload::jsonb->>'count')::bigint),0) FROM audit_instance_events WHERE type='auth.request_refused'")
	}
	return queryInt(t, db, "SELECT COALESCE(SUM(json_extract(payload,'$.count')),0) FROM audit_instance_events WHERE type='auth.request_refused'")
}

func TestRequestRefusalWorkerRecoversQuietPendingWindow(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		stageRefusal(t, db, refusalStorageSample(t))
		expireRefusalWindow(t, db)
		waitForRefusalSeal(t, db, service.NewRefusalSignals(db), 1)
	})
}

// waitForRefusalSeal exercises startup and timer recovery through the real worker.
// Every individual attempt retains its production deadline; the worker is joined.
func waitForRefusalSeal(t *testing.T, db *store.DB, restarted *service.RefusalSignals, want int64) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); restarted.Run(ctx) }()
	defer func() { cancel(); <-done }()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		health := restarted.RefusalHealth()
		if health.Healthy && health.PendingSince == 0 {
			if got := sealedRefusalCount(t, db); got != want {
				t.Fatalf("quiet worker lost or duplicated evidence: %d want %d", got, want)
			}
			return
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("startup sealer did not recover pending evidence: %+v", health)
		}
	}
}
