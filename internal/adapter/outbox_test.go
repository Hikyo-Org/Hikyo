package adapter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/netpolicy"
)

func TestRetryCurveIsBoundedAndJittered(t *testing.T) {
	half := func(d time.Duration) time.Duration { return d / 2 }
	tests := []struct {
		attempt int
		want    time.Duration
	}{{1, 15 * time.Second}, {2, 30 * time.Second}, {7, 16 * time.Minute}, {99, 30 * time.Minute}}
	for _, tt := range tests {
		if got := RetryDelay(tt.attempt, half); got != tt.want {
			t.Errorf("attempt %d delay = %s, want %s", tt.attempt, got, tt.want)
		}
	}
}

func TestWorkerProviderAuthIsTerminalButTransportRemainsRetryable(t *testing.T) {
	tests := []struct {
		name      string
		kind      JobKind
		loadErr   error
		moduleErr error
		wantFail  bool
	}{
		{name: "converge revoked before load", kind: Converge, loadErr: ErrProviderAuth, wantFail: true},
		{name: "scrub revoked before load", kind: Scrub, loadErr: ErrProviderAuth, wantFail: true},
		{name: "converge held before load", kind: Converge, loadErr: ErrOperatorReview, wantFail: true},
		{name: "scrub held before load", kind: Scrub, loadErr: ErrOperatorReview, wantFail: true},
		{name: "converge provider rejects credential", kind: Converge, moduleErr: ErrProviderAuth, wantFail: true},
		{name: "scrub provider rejects credential", kind: Scrub, moduleErr: ErrProviderAuth, wantFail: true},
		{name: "converge uncertain write requires review", kind: Converge, moduleErr: ErrOperatorReview, wantFail: true},
		{name: "scrub uncertain write requires review", kind: Scrub, moduleErr: ErrOperatorReview, wantFail: true},
		{name: "converge transport retries", kind: Converge, moduleErr: errors.New("connection reset")},
		{name: "scrub transport retries", kind: Scrub, moduleErr: errors.New("connection reset")},
		{name: "converge indeterminate 5xx retries", kind: Converge, moduleErr: ErrIndeterminate},
		{name: "scrub indeterminate 5xx retries", kind: Scrub, moduleErr: ErrIndeterminate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &workerJobStore{job: Job{ID: "job_1", OrgID: "org_1", ProjectID: "project_1", EnvironmentID: "env_1", TargetID: "target_1", Kind: tt.kind, AuthorityPrincipal: "user_1", Generation: 1, Attempt: 1}}
			worker := Worker{
				Store: store, Loader: workerLoader{loadErr: tt.loadErr, module: workerModule{syncErr: tt.moduleErr}}, ID: "worker_1",
				Now: func() time.Time { return time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC) }, Jitter: func(time.Duration) time.Duration { return time.Second },
			}
			worked, err := worker.RunOnce(t.Context())
			if err != nil || !worked {
				t.Fatalf("RunOnce() = %v, %v", worked, err)
			}
			if store.failed != tt.wantFail || store.retried == tt.wantFail {
				t.Fatalf("terminal=%v retry=%v, want terminal=%v", store.failed, store.retried, tt.wantFail)
			}
		})
	}
}

func TestWorkerActivationRequiresAttentionOnlyForCredentialCollisionOrForgedAck(t *testing.T) {
	tests := []struct {
		name          string
		connectionErr error
		activationErr error
		wantFail      bool
	}{
		{name: "pending credential rejected", connectionErr: ErrProviderAuth, wantFail: true},
		{name: "pending namespace collision", activationErr: ErrConflict, wantFail: true},
		{name: "pending probe acknowledgement forged", connectionErr: ErrAckForged, wantFail: true},
		{name: "pending probe requires review", connectionErr: ErrOperatorReview, wantFail: true},
		{name: "pending route transport retries", connectionErr: errors.New("connection reset")},
		{name: "pending route indeterminate retries", connectionErr: ErrIndeterminate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &workerJobStore{job: Job{ID: "job_activate", OrgID: "org_1", ProjectID: "project_1", EnvironmentID: "env_1", TargetID: "target_1", Kind: Activate, RouteMoveID: "move_1", AuthorityPrincipal: "user_1", Generation: 2, Attempt: 1}, activationErr: tt.activationErr}
			worker := Worker{
				Store: store, Loader: workerActivationLoader{module: workerModule{connectionErr: tt.connectionErr}}, ID: "worker_1",
				Now: func() time.Time { return time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC) }, Jitter: func(time.Duration) time.Duration { return time.Second },
			}
			worked, err := worker.RunOnce(t.Context())
			if err != nil || !worked {
				t.Fatalf("RunOnce() = %v, %v", worked, err)
			}
			if store.failed != tt.wantFail || store.retried == tt.wantFail {
				t.Fatalf("terminal=%v retry=%v, want terminal=%v", store.failed, store.retried, tt.wantFail)
			}
		})
	}
}

func TestAStoppedMoveIsLoggedWithItsCause(t *testing.T) {
	revoked := errors.Join(errors.New("grant revoked"), ErrUnauthorized)
	forged := errors.Join(errors.New("answer altered"), ErrAckForged)
	tests := []struct {
		name          string
		kind          JobKind
		moveID        string
		gate          error
		activationErr error
		loadErr       error
		moduleErr     error
		want          string
	}{
		{name: "activation lost its authority at the gate", kind: Activate, moveID: "move_1", gate: revoked, want: "grant revoked"},
		{name: "activation lost what it needs", kind: Activate, moveID: "move_1", activationErr: ErrSuperseded, want: ErrSuperseded.Error()},
		{name: "activation got a forged answer", kind: Activate, moveID: "move_1", moduleErr: forged, want: "answer altered"},
		{name: "activation with a refused credential", kind: Activate, moveID: "move_1", moduleErr: ErrProviderAuth, want: ErrProviderAuth.Error()},
		{name: "scrub cannot load its old route", kind: Scrub, moveID: "move_1", loadErr: InputError("origin is not configured"), want: "origin is not configured"},
		{name: "scrub got a forged answer", kind: Scrub, moveID: "move_1", moduleErr: forged, want: "answer altered"},
		// The error of a refused connection hides its reason.
		{name: "scrub got a redirect", kind: Scrub, moveID: "move_1", moduleErr: SafeTransportError(ErrRedirectRefused), want: "it answered with a redirect, which is refused"},
		{name: "scrub to a private address", kind: Scrub, moveID: "move_1", moduleErr: SafeTransportError(netpolicy.ErrNonPublic), want: "this server's network policy does not allow its address"},
		// It releases its names and the move goes on.
		{name: "scrub with a dead credential", kind: Scrub, moveID: "move_1", moduleErr: ErrProviderAuth},
		// The move closed before its first push.
		{name: "converge after a move", kind: Converge, moveID: "move_1", moduleErr: forged},
		{name: "scrub of a removal", kind: Scrub, moduleErr: forged},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var log bytes.Buffer
			job := Job{ID: "job_1", TargetID: "target_1", Kind: tt.kind, RouteMoveID: tt.moveID, Generation: 1, Attempt: 1}
			store := &workerJobStore{job: job, journal: gateJournal{err: tt.gate}, activationErr: tt.activationErr}
			worker := Worker{Store: store, Loader: workerLoader{loadErr: tt.loadErr, module: workerModule{syncErr: tt.moduleErr}}, ID: "worker_1", Log: slog.New(slog.NewTextHandler(&log, nil))}
			if tt.kind == Activate {
				worker.Loader = workerActivationLoader{module: workerModule{connectionErr: tt.moduleErr}}
			}
			if worked, err := worker.RunOnce(t.Context()); err != nil || !worked || !store.failed {
				t.Fatalf("RunOnce() = %v, %v, terminal=%v", worked, err, store.failed)
			}
			if tt.want == "" {
				if strings.Contains(log.String(), "adapter move") {
					t.Fatalf("the operator reads %q about a move that did not stop", log.String())
				}
				return
			}
			for _, part := range []string{`msg="adapter move job failed for good" move_id=move_1 target_id=target_1 job_id=job_1 kind=` + string(tt.kind), tt.want} {
				if !strings.Contains(log.String(), part) {
					t.Fatalf("the operator reads %q, want %q in it", log.String(), part)
				}
			}
		})
	}
}

// The settled move is the store's word. A job that it could not settle stopped nothing.
func TestAnUnsettledFailureOfAMoveIsNotLogged(t *testing.T) {
	var log bytes.Buffer
	store := &workerJobStore{job: Job{ID: "job_1", Kind: Scrub, RouteMoveID: "move_1", Attempt: 1}, failErr: ErrSuperseded}
	worker := Worker{Store: store, Loader: workerLoader{module: workerModule{syncErr: ErrAckForged}}, ID: "worker_1", Log: slog.New(slog.NewTextHandler(&log, nil))}
	if _, err := worker.RunOnce(t.Context()); !errors.Is(err, ErrSuperseded) || log.Len() != 0 {
		t.Fatalf("RunOnce() = %v with the log %q", err, log.String())
	}
}

func TestAnActivationWithoutItsPartsStopsTheMove(t *testing.T) {
	for want, wire := range map[string]func(*Worker){
		"activation loader is not configured": func(w *Worker) { w.Loader = workerLoader{} },
		"activation store is not configured":  func(w *Worker) { w.Store = struct{ JobStore }{w.Store} },
	} {
		var log bytes.Buffer
		store := &workerJobStore{job: Job{ID: "job_1", Kind: Activate, RouteMoveID: "move_1", Attempt: 1}}
		worker := Worker{Store: store, Loader: workerActivationLoader{module: workerModule{}}, ID: "worker_1", Log: slog.New(slog.NewTextHandler(&log, nil))}
		wire(&worker)
		if _, err := worker.RunOnce(t.Context()); err != nil || !store.failed || !strings.Contains(log.String(), want) {
			t.Fatalf("RunOnce() = %v, terminal=%v, the operator reads %q, want %q", err, store.failed, log.String(), want)
		}
	}
}

// A move that retries cannot be canceled. A removal or a push goes on once the cause is gone.
func TestOnlyAMoveStopsForACauseThatOthersWaitOut(t *testing.T) {
	jobs := map[string]Job{
		"activate": {Kind: Activate, RouteMoveID: "move_1"},
		"scrub":    {Kind: Scrub, RouteMoveID: "move_1"},
		"removal":  {Kind: Scrub},
		"converge": {Kind: Converge, RouteMoveID: "move_1"},
	}
	for _, tt := range []struct {
		err   error
		final []string
	}{
		{ErrUnauthorized, []string{"activate", "scrub", "removal", "converge"}},
		{ErrSuperseded, []string{"activate", "scrub", "removal", "converge"}},
		{ErrProviderAuth, []string{"activate", "scrub", "removal", "converge"}},
		{ErrRecipientProof, []string{"activate", "scrub", "removal", "converge"}},
		{ErrOperatorReview, []string{"activate", "scrub", "removal", "converge"}},
		{ErrConflict, []string{"activate", "scrub"}},
		{ErrDestinationID, []string{"activate", "scrub"}},
		{ErrCredentialUnsuitable, []string{"activate", "scrub"}},
		{ErrVersionFloor, []string{"activate", "scrub"}},
		{InputError("never accepted"), []string{"activate", "scrub"}},
		{ErrRejected, []string{"activate", "scrub"}},
		{statusError(400), []string{"activate", "scrub"}},
		{statusError(404), []string{"activate", "scrub"}},
		{statusError(302), []string{"activate", "scrub"}},
		{SafeTransportError(ErrRedirectRefused), []string{"activate", "scrub"}},
		{SafeTransportError(netpolicy.ErrNonPublic), []string{"activate", "scrub"}},
		// One refused name among others.
		{errors.Join(ErrIndeterminate, ErrConflict), []string{"activate", "scrub"}},
		{ErrIndeterminate, nil},
		{ErrRateLimited, nil},
		{errors.Join(ErrRateLimited, statusError(403)), nil},
		{statusError(408), nil},
		{statusError(412), nil},
		{statusError(429), nil},
		{statusError(500), nil},
		{context.DeadlineExceeded, nil},
	} {
		for name, job := range jobs {
			if got, want := finalFailure(job, fmt.Errorf("attempt: %w", tt.err), false), slices.Contains(tt.final, name); got != want {
				t.Errorf("%s with %v: final = %v, want %v", name, tt.err, got, want)
			}
		}
	}
}

// failingStep fails one step of an attempt: the first gate, the load or the request.
type failingStep struct {
	workerJournal
	step string
	fail func() error
}

func (f failingStep) at(step string) error {
	if f.step != step {
		return nil
	}
	return f.fail()
}
func (f failingStep) Gate(context.Context, Effect) error { return f.at("gate") }
func (f failingStep) Load(context.Context, Job, Journal) (LoadedSync, error) {
	return LoadedSync{Module: failingModule{step: f}}, f.at("load")
}
func (f failingStep) LoadActivation(context.Context, Job, Journal) (LoadedActivation, error) {
	return LoadedActivation{Module: failingModule{step: f}}, f.at("load")
}

type failingModule struct {
	workerModule
	step failingStep
}

func (m failingModule) TestConnection(context.Context, ConnectionRequest) (Connection, error) {
	return Connection{}, m.step.at("request")
}
func (m failingModule) Sync(context.Context, SyncRequest, Journal) (SyncResult, error) {
	return SyncResult{}, m.step.at("request")
}

// Each step of a move stops for a refusal. A clock that jumps past the lease refuses the job
// too, although nobody replaced it, so the move tries that again.
func TestEveryStepOfAMoveStopsOrGoesOn(t *testing.T) {
	outage := errors.New("connection reset by peer")
	for _, tt := range []struct {
		err     error
		jump    bool
		retried []JobKind
	}{
		{ErrDestinationID, false, []JobKind{Converge}},
		{ErrDestinationID, true, []JobKind{Converge}},
		{ErrSuperseded, false, nil},
		{ErrSuperseded, true, []JobKind{Activate, Scrub}},
		{outage, false, []JobKind{Activate, Scrub, Converge}},
		{outage, true, []JobKind{Activate, Scrub, Converge}},
	} {
		for _, step := range []string{"gate", "load", "request"} {
			for _, kind := range []JobKind{Activate, Scrub, Converge} {
				start := time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC)
				clock := start
				failing := failingStep{step: step, fail: func() error {
					if tt.jump {
						clock = start.Add(LeaseTime)
					}
					return tt.err
				}}
				store := &workerJobStore{job: Job{ID: "job_1", Kind: kind, RouteMoveID: "move_1", Attempt: 1}, journal: failing}
				worker := Worker{Store: store, Loader: failing, ID: "worker_1", Now: func() time.Time { return clock }, Jitter: func(time.Duration) time.Duration { return time.Second }, Log: slog.New(slog.DiscardHandler)}
				want := slices.Contains(tt.retried, kind)
				if _, err := worker.RunOnce(t.Context()); err != nil || store.retried != want || store.failed == want {
					t.Errorf("%s %s: %v with a jump %v: RunOnce() = %v, retried=%v terminal=%v, want retried=%v", kind, step, tt.err, tt.jump, err, store.retried, store.failed, want)
				}
			}
		}
	}
}

// gateJournal refuses every write with its error.
type gateJournal struct {
	workerJournal
	err error
}

func (j gateJournal) Gate(context.Context, Effect) error { return j.err }

type workerJobStore struct {
	job                        Job
	journal                    Journal
	failed, retried, succeeded bool
	activationErr, failErr     error
	retryFailures              []Change
	retryDue                   time.Time
	warnings                   []string
}

type cursorModule struct {
	now       time.Time
	calls     int
	completed []Change
}

func (*cursorModule) ValidateConfig(Config) error { return nil }
func (*cursorModule) TestConnection(context.Context, ConnectionRequest) (Connection, error) {
	return Connection{}, nil
}
func (*cursorModule) Plan(context.Context, PlanRequest) (Plan, error) { return Plan{}, nil }
func (m *cursorModule) Sync(_ context.Context, request SyncRequest, _ Journal) (SyncResult, error) {
	m.calls++
	if m.calls == 1 {
		return SyncResult{Changes: []Change{{Surface: Secret, EffectiveName: "DONE", Disposition: Update}}}, retryAtTestError{at: m.now.Add(time.Second)}
	}
	m.completed = append([]Change(nil), request.Completed...)
	return SyncResult{Warnings: []string{"provider delivery cap is near"}}, nil
}

type cursorLoader struct {
	module   Module
	loads    int
	releases int
}

func (l *cursorLoader) Load(context.Context, Job, Journal) (LoadedSync, error) {
	l.loads++
	return LoadedSync{Module: l.module, Release: func() { l.releases++ }}, nil
}

func TestWorkerRateWaitReleasesPlaintextAndResumesAfterCompletedName(t *testing.T) {
	now := time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC)
	module := &cursorModule{now: now}
	loader := &cursorLoader{module: module}
	store := &workerJobStore{job: Job{ID: "job_cursor", Kind: Converge, Attempt: 1}}
	waits := 0
	worker := Worker{
		Store: store, Loader: loader, ID: "worker_1", Now: func() time.Time { return now },
		Wait: func(_ context.Context, delay time.Duration) error {
			waits++
			if loader.releases != 1 || delay != time.Second {
				t.Fatalf("wait started with releases=%d delay=%s", loader.releases, delay)
			}
			return nil
		},
	}
	if worked, err := worker.RunOnce(t.Context()); err != nil || !worked {
		t.Fatalf("RunOnce() = %v, %v", worked, err)
	}
	if waits != 1 || loader.loads != 2 || loader.releases != 2 || !store.succeeded || store.retried {
		t.Fatalf("waits=%d loads=%d releases=%d succeeded=%v retried=%v", waits, loader.loads, loader.releases, store.succeeded, store.retried)
	}
	if len(module.completed) != 1 || module.completed[0].EffectiveName != "DONE" {
		t.Fatalf("resume cursor = %+v", module.completed)
	}
	if len(store.warnings) != 1 || store.warnings[0] != "provider delivery cap is near" {
		t.Fatalf("persisted warnings = %v", store.warnings)
	}
}

func (s *workerJobStore) ClaimDue(context.Context, string, time.Time, time.Time) (Job, bool, error) {
	return s.job, true, nil
}
func (s *workerJobStore) Journal(Job) Journal {
	if s.journal != nil {
		return s.journal
	}
	return workerJournal{}
}
func (s *workerJobStore) Retry(_ context.Context, _ Job, due time.Time, _ int64, failed []Change, warnings []string, _ error) error {
	s.retried = true
	s.retryDue = due
	s.retryFailures = append([]Change{}, failed...)
	s.warnings = append([]string(nil), warnings...)
	return nil
}

type retryAtTestError struct{ at time.Time }

func (e retryAtTestError) Error() string      { return "rate limited" }
func (e retryAtTestError) RetryAt() time.Time { return e.at }

func TestWorkerHonorsProviderRetryDeadline(t *testing.T) {
	now := time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC)
	want := now.Add(3 * time.Minute)
	store := &workerJobStore{job: Job{ID: "job_rate", Kind: Converge, Attempt: 1}}
	worker := Worker{
		Store: store, Loader: workerLoader{module: workerModule{syncErr: retryAtTestError{at: want}}}, ID: "worker_1",
		Now: func() time.Time { return now }, Jitter: func(time.Duration) time.Duration { return time.Second },
	}
	if worked, err := worker.RunOnce(t.Context()); err != nil || !worked {
		t.Fatalf("RunOnce() = %v, %v", worked, err)
	}
	if !store.retried || !store.retryDue.Equal(want) {
		t.Fatalf("retry due = %s, retried=%v; want %s", store.retryDue, store.retried, want)
	}
}

type slowLeaseJournal struct {
	now      *time.Time
	leaseEnd time.Time
	calls    int
}

func (j *slowLeaseJournal) Gate(context.Context, Effect) error {
	j.calls++
	if j.calls == 1 {
		*j.now = j.now.Add(LeaseTime - 10*time.Second)
		return nil
	}
	if !j.now.Before(j.leaseEnd) {
		return ErrSuperseded
	}
	return nil
}
func (*slowLeaseJournal) Reserve(context.Context, Effect) (LedgerState, error) { return Reserved, nil }
func (*slowLeaseJournal) Prepare(context.Context, Effect, LedgerState) error   { return nil }
func (*slowLeaseJournal) Finish(context.Context, Effect, Completion) error     { return nil }
func (*slowLeaseJournal) Refuse(context.Context, Effect) error                 { return nil }
func (*slowLeaseJournal) ReleaseReservation(context.Context, Effect) error     { return nil }

type leaseCheckingLoader struct {
	module Module
	loads  int
}

func (l *leaseCheckingLoader) Load(ctx context.Context, _ Job, journal Journal) (LoadedSync, error) {
	l.loads++
	if err := journal.Gate(ctx, Effect{Surface: Secret, EffectiveName: "*", Disposition: Update}); err != nil {
		return LoadedSync{}, err
	}
	return LoadedSync{Module: l.module}, nil
}
func (l *leaseCheckingLoader) LoadActivation(ctx context.Context, _ Job, journal Journal) (LoadedActivation, error) {
	l.loads++
	if err := journal.Gate(ctx, Effect{Surface: Secret, EffectiveName: "*", Disposition: Update}); err != nil {
		return LoadedActivation{}, err
	}
	return LoadedActivation{Module: l.module, Request: ConnectionRequest{Gate: func(context.Context) error { return nil }}}, nil
}

func TestWorkerSlowInitialGateCannotWaitPastOriginalDurableLease(t *testing.T) {
	for _, kind := range []JobKind{Converge, Activate} {
		t.Run(string(kind), func(t *testing.T) {
			claimedAt := time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC)
			now := claimedAt
			retryAt := claimedAt.Add(LeaseTime + 5*time.Second)
			journal := &slowLeaseJournal{now: &now, leaseEnd: claimedAt.Add(LeaseTime)}
			module := workerModule{syncErr: retryAtTestError{at: retryAt}, connectionErr: retryAtTestError{at: retryAt}}
			loader := &leaseCheckingLoader{module: module}
			store := &workerJobStore{job: Job{ID: "job_slow_gate", Kind: kind, RouteMoveID: "move_slow_gate", Attempt: 1}, journal: journal}
			waits := 0
			worker := Worker{
				Store: store, Loader: loader, ID: "worker_slow_gate", Now: func() time.Time { return now },
				Wait: func(_ context.Context, delay time.Duration) error {
					waits++
					now = now.Add(delay)
					return nil
				},
			}
			if worked, err := worker.RunOnce(t.Context()); err != nil || !worked {
				t.Fatalf("RunOnce() = %v, %v", worked, err)
			}
			if waits != 0 || loader.loads != 1 || !store.retried || store.failed {
				t.Fatalf("waits=%d loads=%d retried=%v failed=%v, want direct nonterminal retry", waits, loader.loads, store.retried, store.failed)
			}
			if !store.retryDue.Equal(retryAt) {
				t.Fatalf("retry due=%s, want provider deadline %s", store.retryDue, retryAt)
			}
		})
	}
}
func (s *workerJobStore) Succeed(_ context.Context, _ Job, _ int64, warnings []string, _ time.Time) error {
	s.succeeded = true
	s.warnings = append([]string(nil), warnings...)
	return nil
}
func (s *workerJobStore) Fail(context.Context, Job, int64, time.Time, error) error {
	s.failed = true
	return s.failErr
}
func (s *workerJobStore) Activate(context.Context, Job, Connection, time.Time) error {
	return s.activationErr
}

type workerLoader struct {
	loadErr error
	module  Module
}

func (l workerLoader) Load(context.Context, Job, Journal) (LoadedSync, error) {
	return LoadedSync{Module: l.module}, l.loadErr
}

type workerModule struct {
	syncErr, connectionErr error
	result                 SyncResult
}

func (workerModule) ValidateConfig(Config) error { return nil }
func (m workerModule) TestConnection(context.Context, ConnectionRequest) (Connection, error) {
	return Connection{Version: "1.21.0", DestinationID: 42}, m.connectionErr
}

type workerActivationLoader struct{ module Module }

func (l workerActivationLoader) Load(context.Context, Job, Journal) (LoadedSync, error) {
	return LoadedSync{}, errors.New("unexpected ordinary load")
}
func (l workerActivationLoader) LoadActivation(context.Context, Job, Journal) (LoadedActivation, error) {
	return LoadedActivation{Module: l.module, Request: ConnectionRequest{Gate: func(context.Context) error { return nil }}}, nil
}
func (workerModule) Plan(context.Context, PlanRequest) (Plan, error) { return Plan{}, nil }
func (m workerModule) Sync(context.Context, SyncRequest, Journal) (SyncResult, error) {
	return m.result, m.syncErr
}

func TestWorkerRetryFailureNamesIncludeFailedAndConflicts(t *testing.T) {
	failed := Change{Surface: Secret, EffectiveName: "BROKEN"}
	conflict := Change{Surface: Variable, EffectiveName: "CLAIMED"}
	store := &workerJobStore{job: Job{ID: "job_1", Kind: Converge, Attempt: 1}}
	worker := Worker{
		Store: store, Loader: workerLoader{module: workerModule{syncErr: errors.New("retry"), result: SyncResult{Failed: []Change{failed}, Conflicts: []Change{conflict}, Warnings: []string{"provider cap is near"}}}}, ID: "worker_1",
		Now: func() time.Time { return time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC) }, Jitter: func(time.Duration) time.Duration { return time.Second },
	}
	if worked, err := worker.RunOnce(t.Context()); err != nil || !worked {
		t.Fatalf("RunOnce() = %v, %v", worked, err)
	}
	if len(store.retryFailures) != 2 || store.retryFailures[0] != failed || store.retryFailures[1] != conflict {
		t.Fatalf("retry failures = %+v, want failed then conflict", store.retryFailures)
	}
	if len(store.warnings) != 1 || store.warnings[0] != "provider cap is near" {
		t.Fatalf("retry warnings = %v", store.warnings)
	}
}

func TestWorkerDefiniteProviderAbsenceSchedulesFreshConvergeAttempt(t *testing.T) {
	change := Change{Surface: Variable, EffectiveName: "LOG_LEVEL", Disposition: Update}
	store := &workerJobStore{job: Job{ID: "job_1", Kind: Converge, Attempt: 1}}
	worker := Worker{
		Store: store, Loader: workerLoader{module: workerModule{syncErr: errors.New("provider PUT returned 404"), result: SyncResult{Failed: []Change{change}}}}, ID: "worker_1",
		Now: func() time.Time { return time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC) }, Jitter: func(time.Duration) time.Duration { return time.Second },
	}
	if worked, err := worker.RunOnce(t.Context()); err != nil || !worked {
		t.Fatalf("RunOnce() = %v, %v", worked, err)
	}
	if !store.retried || store.failed || len(store.retryFailures) != 1 || store.retryFailures[0] != change {
		t.Fatalf("retried=%v failed=%v failures=%+v", store.retried, store.failed, store.retryFailures)
	}
}

type workerJournal struct{}

func (workerJournal) Gate(context.Context, Effect) error { return nil }
func (workerJournal) Reserve(context.Context, Effect) (LedgerState, error) {
	return Reserved, nil
}
func (workerJournal) Prepare(context.Context, Effect, LedgerState) error { return nil }
func (workerJournal) Finish(context.Context, Effect, Completion) error   { return nil }
func (workerJournal) Refuse(context.Context, Effect) error               { return nil }
func (workerJournal) ReleaseReservation(context.Context, Effect) error   { return nil }

func TestRetryDueCapsProviderDeadline(t *testing.T) {
	now := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct{ at, want time.Time }{
		"within cap": {now.Add(10 * time.Minute), now.Add(10 * time.Minute)},
		"beyond cap": {now.Add(72 * time.Hour), now.Add(RetryCap)},
	} {
		if got := retryDue(now, 1, nil, testRetryAtError{at: tc.at}); !got.Equal(tc.want) {
			t.Errorf("%s: retryDue = %s, want %s", name, got, tc.want)
		}
	}
}

type testRetryAtError struct{ at time.Time }

func (e testRetryAtError) Error() string      { return ErrRateLimited.Error() }
func (e testRetryAtError) Unwrap() error      { return ErrRateLimited }
func (e testRetryAtError) RetryAt() time.Time { return e.at }
