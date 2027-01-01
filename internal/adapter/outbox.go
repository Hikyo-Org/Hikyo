package adapter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"
)

const (
	RetryFloor = 30 * time.Second
	RetryCap   = time.Hour
	// AttemptTimeout bounds one claimed attempt, not the lifetime of its job.
	AttemptTimeout = 2 * time.Minute
	// LeaseTime reserves a bounded settlement grace after execution cancels.
	// Reclaim and completion retain their exact owner/effect fences.
	LeaseTime = AttemptTimeout + 5*time.Second
	// NodeAttempts bounds the attempts one node runs at once. It is twice the four an
	// org may have running, so one org's slow syncs leave room for others (#2217). A
	// superseded attempt no longer counts for its org, but it ends at its next Gate.
	NodeAttempts = 8
	// rateWaitStep bounds how long a rate-limited attempt goes without a Gate.
	rateWaitStep = 5 * time.Second
)

var errAttemptDeadline = errors.New("adapter: outbox attempt deadline")

// attemptJournal keeps admission and dispatch on the attempt context. Only a
// completed provider call's OUTCOME may outlive our own deadline, so its known
// or unknown custody is durably recorded before the worker yields. A parent
// shutdown or a separately canceled module context never gains this fallback.
type attemptJournal struct {
	Journal
	parent        context.Context
	attempt       context.Context
	inputRevision int64
}

func (j attemptJournal) Prepare(ctx context.Context, effect Effect, prior LedgerState) error {
	effect.InputRevision = j.inputRevision
	return j.Journal.Prepare(ctx, effect, prior)
}

func (j attemptJournal) Finish(ctx context.Context, effect Effect, completion Completion) error {
	expired := func() bool {
		return errors.Is(context.Cause(j.attempt), errAttemptDeadline) && errors.Is(context.Cause(ctx), errAttemptDeadline) && j.parent.Err() == nil
	}
	// The deadline can also pass while this write waits for the writes of other attempts.
	if !expired() {
		if err := j.Journal.Finish(ctx, effect, completion); err == nil || !expired() {
			return err
		}
	}
	return j.Journal.Finish(j.parent, effect, completion)
}

func JobKinds() []JobKind {
	return []JobKind{Converge, Scrub, Activate}
}

type JobKind string

const (
	Converge JobKind = "converge"
	Scrub    JobKind = "scrub"
	Activate JobKind = "activate"
)

type Job struct {
	ID                 string
	OrgID              string
	ProjectID          string
	EnvironmentID      string
	TargetID           string
	Kind               JobKind
	RouteMoveID        string
	AuthorityPrincipal string
	Generation         int64
	Attempt            int
	LeaseOwner         string
	CreatedAt          time.Time
}

// MovesRoute tells the jobs of an open move from the converge job that follows it.
func (j Job) MovesRoute() bool { return j.RouteMoveID != "" && j.Kind != Converge }

// JobStore is the durable half of the worker. Retry and Fail carry the
// revision the attempt loaded (0 when it never got that far) and the attempt's
// error, so the target records what was last attempted and why it failed.
type JobStore interface {
	ClaimDue(context.Context, string, time.Time, time.Time) (Job, bool, error)
	Journal(Job) Journal
	Retry(ctx context.Context, job Job, due time.Time, revision int64, failed []Change, warnings []string, cause error) error
	Succeed(context.Context, Job, int64, []string, time.Time) error
	Fail(ctx context.Context, job Job, revision int64, at time.Time, cause error) error
}

type LoadedSync struct {
	Module   Module
	Request  SyncRequest
	Revision int64
	Release  func()
}

type LoadedActivation struct {
	Module  Module
	Request ConnectionRequest
	Release func()
}

type ActivationLoader interface {
	LoadActivation(context.Context, Job, Journal) (LoadedActivation, error)
}

type ActivationStore interface {
	Activate(context.Context, Job, Connection, time.Time) error
}

// Loader assembles plaintext only after the job has a durable lease and its
// recorded authority will be rechecked by Journal.Gate before each read/push.
// Release must zero/forget plaintext and credential buffers.
type Loader interface {
	Load(context.Context, Job, Journal) (LoadedSync, error)
}

type Worker struct {
	Store  JobStore
	Loader Loader
	ID     string
	Poll   time.Duration
	Now    func() time.Time
	Log    *slog.Logger
	Jitter func(time.Duration) time.Duration
	Wait   func(context.Context, time.Duration) error
}

func (w *Worker) logger() *slog.Logger {
	if w.Log != nil {
		return w.Log
	}
	return slog.Default()
}

func (w *Worker) wait(ctx context.Context, delay time.Duration) error {
	if w.Wait != nil {
		return w.Wait(ctx, delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// waitForProvider waits out a rate limit in steps, and stops once the attempt has lost its
// job or its authority: a superseded one would keep a place on the node for nothing.
func (w *Worker) waitForProvider(ctx context.Context, journal Journal, delay time.Duration) error {
	for ; delay > rateWaitStep; delay -= rateWaitStep {
		if err := w.wait(ctx, rateWaitStep); err != nil {
			return err
		}
		if err := journal.Gate(ctx, Effect{Surface: Secret, EffectiveName: "*", Disposition: Update}); errors.Is(err, ErrSuperseded) || errors.Is(err, ErrUnauthorized) {
			return err
		}
	}
	return w.wait(ctx, delay)
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

func RetryDelay(attempt int, jitter func(time.Duration) time.Duration) time.Duration {
	delay := RetryFloor
	for i := 1; i < attempt && delay < RetryCap; i++ {
		delay *= 2
		if delay > RetryCap {
			delay = RetryCap
		}
	}
	if jitter == nil {
		return delay/2 + time.Duration(rand.Int64N(int64(delay/2)))
	}
	return jitter(delay)
}

// retryDue uses a future provider retry deadline, capped at now plus RetryCap.
// Missing or elapsed deadlines fall back to the attempt's jittered RetryDelay.
func retryDue(now time.Time, attempt int, jitter func(time.Duration) time.Duration, err error) time.Time {
	if at, ok := ProviderRetryAt(err); ok && at.After(now) {
		// A provider-supplied deadline is honoured only up to the retry cap,
		// so a hostile or garbled Retry-After cannot park the job for days.
		if ceiling := now.Add(RetryCap); at.After(ceiling) {
			return ceiling
		}
		return at
	}
	return now.Add(RetryDelay(attempt, jitter))
}

// RunOnce claims one due job and runs its attempt to the end.
func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	run, err := w.claim(ctx)
	if run == nil {
		return false, err
	}
	return true, run()
}

// claim leases one due job and returns its attempt, or nil when none is due. The
// attempt's deadlines count from before the claim, and only running it frees them.
func (w *Worker) claim(ctx context.Context) (func() error, error) {
	if w.Store == nil || w.Loader == nil || w.ID == "" {
		return nil, errors.New("adapter: worker requires store, loader, and id")
	}
	attemptCtx, cancel := context.WithTimeoutCause(ctx, AttemptTimeout, errAttemptDeadline)
	executionDeadline, _ := attemptCtx.Deadline()
	// Only durable settlement uses this bounded parent. All admission,
	// plaintext loading, provider execution and waits retain attemptCtx.
	settlementCtx, cancelSettlement := context.WithDeadline(ctx, executionDeadline.Add(5*time.Second))
	release := func() { cancelSettlement(); cancel() }
	now := w.now()
	leaseDeadline := now.Add(LeaseTime)
	// Every claim has an owner of its own. When the clock jumps past a lease, this node can
	// claim a job that its first attempt still runs, and only the owner tells them apart.
	owner := fmt.Sprintf("%s-%016x", w.ID, rand.Uint64())
	job, ok, err := w.Store.ClaimDue(attemptCtx, owner, now, leaseDeadline)
	if err != nil || !ok {
		release()
		return nil, err
	}
	return func() error {
		defer release()
		return w.attempt(settlementCtx, attemptCtx, job, leaseDeadline.Add(-5*time.Second))
	}, nil
}

// attempt runs one claimed job on attemptCtx and settles it on ctx.
func (w *Worker) attempt(ctx, attemptCtx context.Context, job Job, leaseSafeDeadline time.Time) error {
	journal := attemptJournal{Journal: w.Store.Journal(job), parent: ctx, attempt: attemptCtx}
	final := func(err error) bool { return finalFailure(job, err, w.now().After(leaseSafeDeadline)) }
	if err := journal.Gate(attemptCtx, Effect{Surface: Secret, EffectiveName: "*", Disposition: Update}); err != nil {
		if final(err) {
			return w.fail(ctx, job, 0, err)
		}
		due := retryDue(w.now(), job.Attempt, w.Jitter, err)
		return w.Store.Retry(ctx, job, due, 0, nil, nil, err)
	}
	if job.Kind == Activate {
		loader, ok := w.Loader.(ActivationLoader)
		if !ok {
			return w.fail(ctx, job, 0, errors.New("adapter: activation loader is not configured"))
		}
		activationStore, ok := w.Store.(ActivationStore)
		if !ok {
			return w.fail(ctx, job, 0, errors.New("adapter: activation store is not configured"))
		}
		var err error
		for {
			loaded, loadErr := loader.LoadActivation(attemptCtx, job, journal)
			err = loadErr
			if err == nil {
				var connection Connection
				connection, err = loaded.Module.TestConnection(attemptCtx, loaded.Request)
				if loaded.Release != nil {
					loaded.Release()
				}
				if err == nil {
					err = activationStore.Activate(ctx, job, connection, w.now())
					if err == nil {
						return nil
					}
				}
			}
			retryAt, rateLimited := ProviderRetryAt(err)
			if !rateLimited || !retryAt.After(w.now()) || retryAt.After(leaseSafeDeadline) {
				break
			}
			if waitErr := w.waitForProvider(attemptCtx, journal, retryAt.Sub(w.now())); waitErr != nil {
				err = waitErr
				break
			}
		}
		if final(err) {
			return w.fail(ctx, job, 0, err)
		}
		due := retryDue(w.now(), job.Attempt, w.Jitter, err)
		return w.Store.Retry(ctx, job, due, 0, nil, nil, err)
	}
	completed := []Change{}
	var result SyncResult
	var revision int64
	var err error
	for {
		loaded, loadErr := w.Loader.Load(attemptCtx, job, journal)
		if loadErr != nil {
			err = loadErr
			if final(err) {
				return w.fail(ctx, job, revision, err)
			}
			due := retryDue(w.now(), job.Attempt, w.Jitter, err)
			return w.Store.Retry(ctx, job, due, revision, nil, nil, err)
		}
		if revision != loaded.Revision {
			// A rate wait can span a new source revision. Only acknowledgements
			// for the newly admitted source may suppress provider writes.
			completed = nil
		}
		revision = loaded.Revision
		journal.inputRevision = revision
		loaded.Request.Teardown = job.Kind == Scrub
		loaded.Request.JobID = job.ID
		loaded.Request.Completed = append(append([]Change(nil), loaded.Request.Completed...), completed...)
		// Module execution is synchronous: cancellation must return through the
		// module before buffers are released or the leased job is settled.
		result, err = loaded.Module.Sync(attemptCtx, loaded.Request, journal)
		if loaded.Release != nil {
			loaded.Release()
		}
		if err == nil {
			return w.Store.Succeed(ctx, job, revision, result.Warnings, w.now())
		}
		retryAt, rateLimited := ProviderRetryAt(err)
		if !rateLimited || !retryAt.After(w.now()) || retryAt.After(leaseSafeDeadline) {
			break
		}
		for _, change := range result.Changes {
			found := false
			for _, prior := range completed {
				if prior.Surface == change.Surface && prior.EffectiveName == change.EffectiveName {
					found = true
					break
				}
			}
			if !found {
				completed = append(completed, change)
			}
		}
		if waitErr := w.waitForProvider(attemptCtx, journal, retryAt.Sub(w.now())); waitErr != nil {
			err = waitErr
			break
		}
	}
	if final(err) {
		return w.fail(ctx, job, revision, err)
	}
	due := retryDue(w.now(), job.Attempt, w.Jitter, err)
	if !job.CreatedAt.IsZero() && w.now().Sub(job.CreatedAt) > time.Hour {
		w.logger().Error("adapter target has failed for more than one hour", "target_id", job.TargetID, "job_id", job.ID)
	}
	failures := append(append([]Change{}, result.Failed...), result.Conflicts...)
	return w.Store.Retry(ctx, job, due, revision, failures, result.Warnings, err)
}

// finalFailure reports whether no retry can help the job. A move cannot be canceled while
// it retries, so its jobs also stop for every definite refusal. Other jobs go on by
// themselves once the operator or the administrator has removed the cause.
func finalFailure(job Job, err error, leaseOver bool) bool {
	switch {
	case errors.Is(err, ErrSuperseded):
		// After a jump of the clock the job of a move can still be ours. Its next try has a new lease.
		return !leaseOver || !job.MovesRoute()
	case errors.Is(err, ErrUnauthorized), errors.Is(err, ErrProviderAuth), errors.Is(err, ErrAckForged), errors.Is(err, ErrOperatorReview):
		return true
	}
	return job.MovesRoute() && refused(err)
}

// fail settles a job that no retry can help. An open move stops with it, except that a
// scrub with a dead credential releases its names and goes on. The move shows only a
// class, so the operator needs the cause, as for a connection test.
func (w *Worker) fail(ctx context.Context, job Job, revision int64, cause error) error {
	if err := w.Store.Fail(ctx, job, revision, w.now(), cause); err != nil {
		return err
	}
	if job.MovesRoute() && (job.Kind != Scrub || !errors.Is(cause, ErrProviderAuth)) {
		text := cause.Error()
		if blocked(cause) { // The text of a transport error does not name this.
			text, _ = ConnectionDiagnosis(unreachableError{cause: cause})
		}
		w.logger().Warn("adapter move job failed for good", "move_id", job.RouteMoveID, "target_id", job.TargetID, "job_id", job.ID, "kind", string(job.Kind), "cause", text)
	}
	return nil
}

// Run claims due jobs one at a time and runs up to NodeAttempts of them at once.
// It returns after every attempt it started has ended. One that a shutdown cuts off is
// not settled: its lease expires and the job is claimed again.
func (w *Worker) Run(ctx context.Context) {
	poll := w.Poll
	if poll <= 0 || poll >= RetryFloor {
		poll = time.Second
	}
	log := w.logger()
	running := 0
	finished := make(chan struct{}, NodeAttempts)
	defer func() {
		for ; running > 0; running-- {
			<-finished
		}
	}()
	for {
		if running < NodeAttempts {
			run, err := w.claim(ctx)
			if err != nil {
				log.Error("adapter outbox worker failed", "err", err)
			}
			if run != nil {
				running++
				go func() {
					defer func() { finished <- struct{}{} }()
					if err := run(); err != nil {
						log.Error("adapter outbox worker failed", "err", err)
					}
				}()
				continue
			}
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-finished:
			// A finished attempt can free its org's share, not only a slot.
			timer.Stop()
			running--
		case <-timer.C:
		}
	}
}
