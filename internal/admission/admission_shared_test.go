package admission

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeShared is an in-memory SharedStore for the HA admission tests: two
// limiters pointed at one fakeShared model two nodes hitting one datastore.
type fakeShared struct {
	mu          sync.Mutex
	windows     map[string]int64
	failures    map[string]int64
	lastFailure map[string]time.Time
	err         error
}

func newFakeShared() *fakeShared {
	return &fakeShared{windows: map[string]int64{}, failures: map[string]int64{}, lastFailure: map[string]time.Time{}}
}

func (f *fakeShared) setErr(err error) { f.mu.Lock(); f.err = err; f.mu.Unlock() }

func (f *fakeShared) BumpWindow(_ context.Context, bucket, subject string, window time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	k := bucket + "|" + subject + "|" + window.Format(time.RFC3339)
	f.windows[k]++
	return f.windows[k], nil
}

func (f *fakeShared) AccountFailureState(_ context.Context, subject string) (int64, time.Time, time.Time, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, time.Time{}, time.Time{}, false, f.err
	}
	n, ok := f.failures[subject]
	if !ok {
		return 0, time.Time{}, time.Time{}, false, nil
	}
	// dbNow is the last-failure instant, so a just-recorded failure reads back
	// as a live full-length backoff (the datastore clock in the real store).
	last := f.lastFailure[subject]
	return n, last, last, true, nil
}

func (f *fakeShared) RecordAccountFailure(_ context.Context, subject string, now time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	f.failures[subject]++
	f.lastFailure[subject] = now
	return f.failures[subject], nil
}

func (f *fakeShared) TouchAccountFailure(_ context.Context, subject string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *fakeShared) ClearAccount(_ context.Context, subject string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	delete(f.failures, subject)
	delete(f.lastFailure, subject)
	return nil
}

func sharedLimiter(t *testing.T, store SharedStore, now *time.Time) *Limiter {
	t.Helper()
	l, err := New(Config{BudgetMiB: DefaultBudgetMiB, ArgonMemoryKiB: 64 * 1024, Now: fixedClock(now)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	l.UseShared(store, testLogger())
	return l
}

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestSharedIPBudgetIsInstanceWideAcrossNodes(t *testing.T) {
	now := time.Date(2026, 9, 1, 12, 0, 30, 0, time.UTC)
	store := newFakeShared()
	nodeA := sharedLimiter(t, store, &now)
	nodeB := sharedLimiter(t, store, &now)

	// The per-IP allowance is installation-wide: split across two nodes it is
	// still one budget. PerIPPerMinute attempts succeed, the next is refused
	// even though it lands on the other node.
	allowed := 0
	for i := 0; i < PerIPPerMinute; i++ {
		l := nodeA
		if i%2 == 1 {
			l = nodeB
		}
		if l.allowIP("1.2.3.4") == 0 {
			allowed++
		}
	}
	if allowed != PerIPPerMinute {
		t.Fatalf("allowed %d of the first %d, want all", allowed, PerIPPerMinute)
	}
	if nodeB.allowIP("1.2.3.4") == 0 {
		t.Fatal("node B admitted an attempt past the shared per-IP budget (node hopping bypassed the limit)")
	}
	// The refusal names the start of the next fixed window, 30 s away.
	if _, err := nodeB.Enter(context.Background(), "1.2.3.4"); err == nil {
		t.Fatal("Enter admitted past the shared per-IP budget")
	} else if limited, ok := errors.AsType[*RateLimitedError](err); !ok || limited.Wait != 30*time.Second {
		t.Fatalf("shared per-IP refusal = %v, want a 30s wait to the next window", err)
	}
	// A different window resets the budget.
	now = now.Add(time.Minute)
	if nodeA.allowIP("1.2.3.4") != 0 {
		t.Fatal("new window did not reset the shared per-IP budget")
	}
}

func TestSharedAccountBackoffIsInstanceWide(t *testing.T) {
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	store := newFakeShared()
	nodeA := sharedLimiter(t, store, &now)
	nodeB := sharedLimiter(t, store, &now)

	// Failures accumulate across nodes; the threshold crossing is reported once.
	crossed := 0
	for i := 0; i < FailuresBeforeBackoff+1; i++ {
		l := nodeA
		if i%2 == 1 {
			l = nodeB
		}
		if l.RecordFailure("alice") {
			crossed++
		}
	}
	if crossed != 1 {
		t.Fatalf("threshold crossed %d times, want exactly 1", crossed)
	}
	// The backoff a node A failure set is visible to node B.
	if d := nodeB.AccountDelay("alice"); d <= 0 {
		t.Fatalf("node B delay = %v, want a live shared backoff", d)
	}
	// A success on either node clears it installation-wide.
	nodeA.RecordSuccess("alice")
	if d := nodeB.AccountDelay("alice"); d != 0 {
		t.Fatalf("node B delay after shared success = %v, want 0", d)
	}
}

func TestSharedCounterErrorsFailClosed(t *testing.T) {
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	store := newFakeShared()
	l := sharedLimiter(t, store, &now)
	var logs bytes.Buffer
	l.UseShared(store, slog.New(slog.NewTextHandler(&logs, nil)))
	store.setErr(errors.New("datastore unreachable with CANARY-HEADER-VALUE"))

	if l.allowIP("1.2.3.4") == 0 {
		t.Fatal("allowIP admitted while the shared counter was unreachable (must fail closed)")
	}
	if l.AllowDiscovery("1.2.3.4") {
		t.Fatal("AllowDiscovery admitted while the shared counter was unreachable")
	}
	if strings.Contains(logs.String(), "CANARY-HEADER-VALUE") {
		t.Fatalf("shared counter error leaked request-derived data: %q", logs.String())
	}
	if l.AllowIssuerRefresh("https://issuer.example") {
		t.Fatal("AllowIssuerRefresh admitted while the shared counter was unreachable")
	}
	if d := l.AccountDelay("alice"); d <= 0 {
		t.Fatalf("AccountDelay = %v while unreachable, want a positive hold-off", d)
	}
}

// A held refusal is a write on the shared store that renews nothing: the count
// and the failure instant stay put, and it never reports a crossing.
func TestRecordHeldFailureDoesNotAdvanceTheHold(t *testing.T) {
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	store := newFakeShared()
	l := sharedLimiter(t, store, &now)
	for range FailuresBeforeBackoff + 1 {
		l.RecordFailure("acct")
	}
	subject := sharedAccountSubject("acct")
	failures, last := store.failures[subject], store.lastFailure[subject]
	l.RecordHeldFailure("acct")
	if store.failures[subject] != failures || !store.lastFailure[subject].Equal(last) {
		t.Fatalf("a held failure moved the hold from (%d, %v) to (%d, %v)", failures, last, store.failures[subject], store.lastFailure[subject])
	}
}

// The poll window is installation-wide like the sign-in one and separate from
// it, and a poll still waits for the same verification slot.
func TestSharedPollBudgetIsSeparateAndInstanceWide(t *testing.T) {
	now := time.Date(2026, 9, 1, 12, 0, 30, 0, time.UTC)
	store := newFakeShared()
	nodeA := sharedLimiter(t, store, &now)
	nodeB := sharedLimiter(t, store, &now)
	for i := range PollPerIPPerMinute {
		node := nodeA
		if i%2 == 1 {
			node = nodeB
		}
		release, err := node.EnterPoll(t.Context(), "source")
		if err != nil {
			t.Fatalf("poll %d: %v", i+1, err)
		}
		release()
	}
	if _, err := nodeB.EnterPoll(t.Context(), "source"); !errors.Is(err, ErrOverloaded) {
		t.Fatalf("poll over the installation allowance: %v", err)
	}
	var held []func()
	for range nodeA.Concurrency() {
		release, err := nodeA.Enter(t.Context(), "source")
		if err != nil {
			t.Fatalf("polls spent the sign-in window: %v", err)
		}
		held = append(held, release)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := nodeA.EnterPoll(cancelled, "another"); !errors.Is(err, ErrOverloaded) {
		t.Fatalf("poll bypassed the concurrency limit: %v", err)
	}
	for _, release := range held {
		release()
	}
}

// Polls have the larger per-address window, so they are also bounded together:
// a burst of them leaves the queue open to sign-ins.
func TestPollBurstLeavesRoomForSignIns(t *testing.T) {
	now := time.Date(2026, 9, 1, 12, 0, 30, 0, time.UTC)
	l, err := New(Config{BudgetMiB: DefaultBudgetMiB, ArgonMemoryKiB: 64 * 1024, Now: fixedClock(&now)})
	if err != nil {
		t.Fatal(err)
	}
	var held []func()
	for range MaxConcurrentPolls {
		if len(held) == l.Concurrency() {
			break
		}
		release, err := l.EnterPoll(t.Context(), "source")
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, release)
	}
	// The rest wait for a slot until every poll position is taken.
	ctx, cancel := context.WithCancel(t.Context())
	var waiters sync.WaitGroup
	for range MaxConcurrentPolls - len(held) {
		waiters.Add(1)
		go func() {
			defer waiters.Done()
			if release, err := l.EnterPoll(ctx, "source"); err == nil {
				release()
			}
		}()
	}
	waitForQueued(t, l, MaxConcurrentPolls-len(held))
	bounded, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if _, err := l.EnterPoll(bounded, "another"); !errors.Is(err, ErrOverloaded) || bounded.Err() != nil {
		t.Fatalf("poll past the concurrent bound waited or passed: %v", err)
	}
	signedIn := make(chan error, 1)
	go func() {
		release, err := l.Enter(t.Context(), "another")
		if err == nil {
			release()
		}
		signedIn <- err
	}()
	// The sign-in is queued behind the burst before the burst ends.
	waitForQueued(t, l, MaxConcurrentPolls-len(held)+1)
	cancel()
	waiters.Wait()
	for _, release := range held {
		release()
	}
	if err := <-signedIn; err != nil {
		t.Fatalf("sign-in during a poll burst: %v", err)
	}
	l.mu.Lock()
	leaked := l.polling
	l.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("%d poll positions were not returned", leaked)
	}
}

func waitForQueued(t *testing.T, l *Limiter, want int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); l.Snapshot().Waiting < want; runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Fatalf("queued = %d, want %d", l.Snapshot().Waiting, want)
		}
	}
}

// blockedSubject holds one subject's window bump, as a slow datastore does.
type blockedSubject struct {
	SharedStore
	entered chan struct{}
	release chan struct{}
}

func (s blockedSubject) BumpWindow(ctx context.Context, bucket, subject string, window time.Time) (int64, error) {
	if subject == "noisy" {
		s.entered <- struct{}{}
		<-s.release
		return int64(PollPerIPPerMinute + 1), nil
	}
	return s.SharedStore.BumpWindow(ctx, bucket, subject, window)
}

// Polls still being checked against their window hold no poll position, so a
// source over its allowance cannot shut other sources out.
func TestRefusedPollsHoldNoPosition(t *testing.T) {
	now := time.Date(2026, 9, 1, 12, 0, 30, 0, time.UTC)
	store := blockedSubject{SharedStore: newFakeShared(), entered: make(chan struct{}), release: make(chan struct{})}
	l := sharedLimiter(t, store, &now)
	var noisy sync.WaitGroup
	// Also on a failure, so no poll stays blocked for the rest of the package.
	unblock := sync.OnceFunc(func() { close(store.release) })
	defer unblock()
	for range MaxConcurrentPolls {
		noisy.Add(1)
		go func() {
			defer noisy.Done()
			if release, err := l.EnterPoll(context.Background(), "noisy"); err == nil {
				release()
			}
		}()
		select {
		case <-store.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("a noisy poll never reached the store")
		}
	}
	release, err := l.EnterPoll(t.Context(), "honest")
	if err != nil {
		t.Fatalf("poll from another source: %v", err)
	}
	release()
	unblock()
	noisy.Wait()
}
