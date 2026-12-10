package main

import (
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A push to main or dev, or a dispatch for every PR, fans out to every open dev
// PR. The throttled publishers (max-parallel) reconcile them a few at a time, so
// the first pass must already hold each routed head non-success.
func TestDevRevokeBlocksEveryRoutedHeadWithoutThrottledWork(t *testing.T) {
	t.Setenv("GITHUB_REF", "refs/heads/main")
	f := newDevFixture(t)
	f.c.repo = f.pr.Base.Repo
	f.c.repo.DefaultBranch = "main"
	f.api.responses["repos/"+f.c.repoName] = f.c.repo
	var heads []devWork
	var pulls []pull
	for i := 0; i < 5; i++ {
		p := f.pr
		p.Number = 20 + i
		p.Head.SHA = strings.Repeat(string(rune('a'+i)), 40)
		pulls = append(pulls, p)
		heads = append(heads, devWork{PR: p.Number, Head: p.Head.SHA})
	}
	f.api.responses[f.c.endpoint("pulls?state=open&per_page=100&page=1")] = pulls
	// A routed head that moved or left dev is the publisher's work, not this pass's.
	heads = append(heads, devWork{PR: 99, Head: strings.Repeat("9", 40)})
	f.c.verify = func(context.Context, int, string) (policyDecision, error) {
		t.Error("the first pass reached the verifier")
		return policyDecision{}, nil
	}
	if err := f.q.revokeDev(context.Background(), "push", event{Ref: "refs/heads/main", Repository: f.c.repo}, heads); err != nil {
		t.Fatal(err)
	}
	if len(f.api.writes) != 5 {
		t.Fatalf("writes %d, want one blocking record per routed head", len(f.api.writes))
	}
	seen := map[string]bool{}
	for _, w := range f.api.writes {
		if w["method"] != "POST" || w["status"] != "queued" || w["conclusion"] != nil {
			t.Fatalf("revocation wrote %v, not a blocking pending create", w)
		}
		seen[w["head_sha"].(string)] = true
	}
	for _, h := range heads[:5] {
		if !seen[h.Head] {
			t.Fatalf("head %s was not blocked", h.Head)
		}
	}
	// Cost: repository, open PR list and dev tip are read once; each head is one create.
	reads := 0
	for _, n := range f.api.reads {
		reads += n
	}
	if reads != 3 {
		t.Fatalf("first pass read %d times, want 3 (repository, open PRs, dev tip)", reads)
	}
}

func TestDevRevokeRefusesEventsThatDoNotFanOut(t *testing.T) {
	t.Setenv("GITHUB_REF", "refs/heads/main")
	for name, tc := range map[string]struct {
		event string
		e     event
	}{
		"pull request": {"pull_request_target", event{}},
		"sweep":        {"schedule", event{}},
		"foreign push": {"push", event{Ref: "refs/heads/feature"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDevFixture(t)
			f.c.repo = f.pr.Base.Repo
			f.c.repo.DefaultBranch = "main"
			f.api.responses["repos/"+f.c.repoName] = f.c.repo
			tc.e.Repository = f.c.repo
			if err := f.q.revokeDev(context.Background(), tc.event, tc.e, []devWork{{PR: 7, Head: f.pr.Head.SHA}}); err == nil || len(f.api.writes) != 0 {
				t.Fatalf("err %v, writes %d: a non-fan-out event revoked", err, len(f.api.writes))
			}
		})
	}
}

// ownedRecord builds an owned dev check record for the fixture's head.
func ownedRecord(f *queueFixture, id int64, status, conclusion, title string, started time.Time) check {
	v := check{ID: id, Name: devCheckName, HeadSHA: f.pr.Head.SHA, ExternalID: newBinding(f.c.repo.ID, f.pr, nil).externalID(), Status: status, Conclusion: conclusion}
	v.App.ID, v.App.Slug = actionsAppID, "github-actions"
	v.Output.Title = title
	v.StartedAt = started.UTC().Format(time.RFC3339)
	if status == "completed" {
		v.CompletedAt = v.StartedAt
	}
	return v
}

func passFixture(t *testing.T) (*queueFixture, time.Time) {
	t.Helper()
	f := newDevFixture(t)
	f.q.dco = func(context.Context, pull) (int, error) { return 0, nil }
	start := time.Now().Add(-30 * time.Second).Truncate(time.Second)
	f.q.queueDeadline = start.Add(admissionSeconds * time.Second)
	f.c.expectedHead = f.pr.Head.SHA
	return f, start
}

func successPublished(f *queueFixture) bool {
	newest := newestQueueCheck(f.api.checks)
	return newest != nil && newest.Conclusion == "success"
}

// An older pass can still be running when a push revokes its head. Its terminal
// success must not rebind the revocation record: its inputs predate the event.
// The reconcile that follows the revocation starts later and may publish. The
// boundary is the pass start plus revocationSkew: equal is older, one second more is newer.
func TestDevRevocationSticksAgainstAnOlderPassSuccessWrite(t *testing.T) {
	for name, tc := range map[string]struct {
		offset      time.Duration
		unreadable  bool
		wantSuccess bool
		wantStale   bool
	}{
		"revocation long after the pass began":    {offset: 20 * time.Second, wantStale: true},
		"revocation one second past the skew":     {offset: revocationSkew + time.Second, wantStale: true},
		"revocation exactly at the skew boundary": {offset: revocationSkew, wantSuccess: true},
		// Absolute, not relative to the constant: a skew changed to 0 or 10 seconds fails here.
		"absolute: 3 seconds after the pass began": {offset: 3 * time.Second, wantSuccess: true},
		"absolute: 4 seconds after the pass began": {offset: 4 * time.Second, wantStale: true},
		"revocation written before the pass began": {offset: -5 * time.Second, wantSuccess: true},
		"revocation time unreadable":               {unreadable: true},
	} {
		t.Run(name, func(t *testing.T) {
			f, start := passFixture(t)
			f.api.checks = []check{ownedRecord(f, 800, "queued", "", revocationTitle, start.Add(tc.offset))}
			f.api.nextID = 900
			if tc.unreadable {
				f.api.checks[0].StartedAt = ""
			}
			err := f.q.admit(context.Background(), f.pr.Number)
			if successPublished(f) != tc.wantSuccess {
				t.Fatalf("success published = %v, want %v (err %v, checks %+v)", successPublished(f), tc.wantSuccess, err, f.api.checks)
			}
			switch {
			case tc.wantStale && !onlyStaleHeadWork(err):
				t.Fatalf("the superseded pass must end as stale work, got %v", err)
			case tc.unreadable && (err == nil || onlyStaleHeadWork(err)):
				t.Fatalf("an unreadable revocation time must fail the pass so it is retried, got %v", err)
			}
		})
	}
}

// The older pass listed the owned checks while the newest record was a completed
// success, so it creates a record with a higher ID than a revocation written after
// that listing. The pass must notice and put a blocking record back on top.
func TestDevRevocationSurvivesAnOlderPassThatListedACompletedRecord(t *testing.T) {
	f, start := passFixture(t)
	f.api.checks = []check{ownedRecord(f, 5, "completed", "success", "Ready for dev integration", start.Add(-time.Hour))}
	f.api.nextID = 900
	revocation := ownedRecord(f, 6, "queued", "", revocationTitle, start.Add(20*time.Second))
	f.c.api = &afterSuccessAPI{inner: f.api, then: func() { f.api.mu.Lock(); f.api.checks = append(f.api.checks, revocation); f.api.mu.Unlock() }}
	err := f.q.admit(context.Background(), f.pr.Number)
	if !onlyStaleHeadWork(err) {
		t.Fatalf("a pass that lost the race must end as stale work, got %v", err)
	}
	newest := newestQueueCheck(f.api.checks)
	if newest == nil || newest.Status != "queued" || newest.Conclusion != "" || newest.Output.Title != revocationTitle || newest.StartedAt != revocation.StartedAt {
		t.Fatalf("the newest record must block and keep the revocation's start, got %+v", newest)
	}
	// The reconcile queued after the revocation starts later and is not refused by the re-applied record.
	f.q.queueDeadline = start.Add(2 * time.Minute).Add(admissionSeconds * time.Second)
	f.c.api = f.api
	if err := f.q.admit(context.Background(), f.pr.Number); err != nil || !successPublished(f) {
		t.Fatalf("the later reconcile must publish: %v %+v", err, f.api.checks)
	}
}

// A pending or refusal result from an older pass would lose the revocation's title.
func TestDevRevocationIsNeverRewrittenByAnOlderPass(t *testing.T) {
	f, start := passFixture(t)
	f.api.nextID = 900
	revocation := ownedRecord(f, 800, "queued", "", revocationTitle, start.Add(20*time.Second))
	f.api.checks = []check{revocation}
	session := &queueReconciliation{q: f.q}
	b := newBinding(f.c.repo.ID, f.pr, nil)
	for name, result := range map[string]outcome{"pending": pending("older"), "refusal": refused("older"), "success": {Status: "completed", Conclusion: "success", Title: "ok", Summary: "ok"}} {
		if _, err := session.publishRecord(context.Background(), f.pr, b, &revocation, result); !onlyStaleHeadWork(err) {
			t.Fatalf("%s: an older pass rewrote the revocation (%v)", name, err)
		}
	}
	if len(f.api.writes) != 0 {
		t.Fatalf("the revocation record was written to: %v", f.api.writes)
	}
	// A pass that began after the revocation owns the head again.
	f.q.queueDeadline = start.Add(time.Minute).Add(admissionSeconds * time.Second)
	if _, err := session.publishRecord(context.Background(), f.pr, b, &revocation, pending("later")); err != nil {
		t.Fatalf("a later reconcile must be able to rewrite the revocation: %v", err)
	}
}

// failingListAPI reads normally until the first write, then fails every check listing.
type failingListAPI struct {
	mu    sync.Mutex
	inner *fakeAPI
	armed bool
}

func (a *failingListAPI) read(ctx context.Context, path string, result any) error {
	a.mu.Lock()
	armed := a.armed
	a.mu.Unlock()
	if armed && strings.Contains(path, "/check-runs?") {
		return errors.New("listing unavailable")
	}
	return a.inner.read(ctx, path, result)
}

func (a *failingListAPI) write(ctx context.Context, method, path string, payload, result any) error {
	a.mu.Lock()
	a.armed = true
	a.mu.Unlock()
	return a.inner.write(ctx, method, path, payload, result)
}

// The listing after the success write can trail the write. The pass acts only on a listing
// that shows the exact success it wrote: a lagging one is waited out, and one that never
// shows it (absent, or an error) fails closed with a blocking record over the success.
func TestDevPostWriteListingFailsClosedWhenItCannotConfirmTheSuccess(t *testing.T) {
	for name, tc := range map[string]struct {
		lag         int
		listFails   bool
		wantSuccess bool
		wantWaits   int
	}{
		"visible at once":   {wantSuccess: true},
		"lags then appears": {lag: 2, wantSuccess: true, wantWaits: 2},
		"never appears":     {lag: 1 << 20, wantWaits: len(writeConfirmBackoff)},
		"listing fails":     {listFails: true},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := passFixture(t)
			waits := recordReadWaits(t)
			if tc.listFails {
				f.c.api = &failingListAPI{inner: f.api}
			} else {
				f.c.api = &laggingListAPI{inner: f.api, lag: tc.lag}
			}
			err := f.q.admit(context.Background(), f.pr.Number)
			if successPublished(f) != tc.wantSuccess {
				t.Fatalf("newest record is success = %v, want %v (err %v, checks %+v)", successPublished(f), tc.wantSuccess, err, f.api.checks)
			}
			if tc.wantSuccess && err != nil {
				t.Fatalf("a confirmed success failed the pass: %v", err)
			}
			if !tc.wantSuccess {
				newest := newestQueueCheck(f.api.checks)
				if err == nil || newest == nil || newest.Status != "queued" || !blockingQueueCheck(newest) {
					t.Fatalf("an unconfirmed success must leave a blocking record on top and fail the pass: err %v, newest %+v", err, newest)
				}
			}
			if len(*waits) != tc.wantWaits && !tc.listFails {
				t.Fatalf("waits = %v, want %d", *waits, tc.wantWaits)
			}
		})
	}
}

// afterSuccessAPI runs then once, right after the first success write lands, and counts the
// check listings that follow it.
type afterSuccessAPI struct {
	mu       sync.Mutex
	inner    api
	then     func()
	done     bool
	listings int
}

func (a *afterSuccessAPI) read(ctx context.Context, path string, result any) error {
	a.mu.Lock()
	if a.done && strings.Contains(path, "/check-runs?") {
		a.listings++
	}
	a.mu.Unlock()
	return a.inner.read(ctx, path, result)
}

func (a *afterSuccessAPI) write(ctx context.Context, method, path string, payload, result any) error {
	err := a.inner.write(ctx, method, path, payload, result)
	a.mu.Lock()
	first := false
	if m, ok := payload.(map[string]any); err == nil && !a.done && ok && m["conclusion"] == "success" {
		a.done, first = true, true
	}
	a.mu.Unlock()
	if first {
		a.then()
	}
	return err
}

// A record found and patched in place keeps the ID it had when listed, so a revocation
// written after it stays on top: no confirmation listing is needed, and the head stays blocked.
func TestDevRevocationWrittenAfterAnInPlaceSuccessStaysOnTopWithoutAListing(t *testing.T) {
	f, start := passFixture(t)
	f.api.checks = []check{ownedRecord(f, 5, "queued", "", "PR validation pending", start.Add(-time.Minute))}
	f.api.nextID = 900
	revocation := ownedRecord(f, 6, "queued", "", revocationTitle, start.Add(20*time.Second))
	probe := &afterSuccessAPI{inner: f.api, then: func() { f.api.mu.Lock(); f.api.checks = append(f.api.checks, revocation); f.api.mu.Unlock() }}
	f.c.api = probe
	if err := f.q.admit(context.Background(), f.pr.Number); err != nil {
		t.Fatal(err)
	}
	if !probe.done || probe.listings != 0 {
		t.Fatalf("success written in place = %v with %d later listings, want true and none", probe.done, probe.listings)
	}
	newest := newestQueueCheck(f.api.checks)
	if newest == nil || newest.ID != 6 || !blockingQueueCheck(newest) || newest.Output.Title != revocationTitle {
		t.Fatalf("the revocation must stay on top and blocking, got %+v", newest)
	}
}

// Another pass's barrier above a newer revocation must not be turned green by an older pass.
func TestDevRevocationBelowAnotherPassBarrierBlocksAnOlderPassSuccess(t *testing.T) {
	f, start := passFixture(t)
	f.api.checks = []check{
		ownedRecord(f, 6, "queued", "", revocationTitle, start.Add(20*time.Second)),
		ownedRecord(f, 7, "queued", "", "PR validation pending", start.Add(30*time.Second)),
	}
	f.api.nextID = 900
	if err := f.q.admit(context.Background(), f.pr.Number); !onlyStaleHeadWork(err) {
		t.Fatalf("an older pass must end as stale work, got %v", err)
	}
	if successPublished(f) {
		t.Fatalf("the barrier above the revocation was turned green: %+v", f.api.checks)
	}
}

// ctxAPI fails every call made on a cancelled context, as the real client does.
type ctxAPI struct{ inner api }

func (a *ctxAPI) read(ctx context.Context, path string, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.inner.read(ctx, path, result)
}

func (a *ctxAPI) write(ctx context.Context, method, path string, payload, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.inner.write(ctx, method, path, payload, result)
}

// The proof is finished when the success is written, so the work clock may expire right
// after it: the confirmation runs under the write context, the pass succeeds, and nothing
// writes over the proven success (not even the final attempt's refusal).
func TestDevPostWriteConfirmationSurvivesAnExpiredWorkContext(t *testing.T) {
	for _, attempt := range []string{"1", "3"} {
		t.Run("attempt "+attempt, func(t *testing.T) {
			t.Setenv("GITHUB_REF", "refs/heads/main")
			t.Setenv("GITHUB_RUN_ATTEMPT", attempt)
			f := newDevFixture(t)
			f.c.repo = f.pr.Base.Repo
			f.c.repo.DefaultBranch = "main"
			budget := admissionBudget{Started: time.Now(), Deadline: time.Now().Add(time.Minute)}
			err := f.q.withAdmissionBudget(context.Background(), budget, func(work context.Context) error {
				work, cancel := context.WithCancel(work)
				defer cancel()
				f.c.api = &ctxAPI{inner: &afterSuccessAPI{inner: f.api, then: cancel}}
				return f.q.executeDev(work, "workflow_dispatch", event{Repository: f.c.repo}, f.pr.Number)
			})
			if err != nil || !successPublished(f) {
				t.Fatalf("a finished proof whose work clock expired must stay published: err %v, checks %+v", err, f.api.checks)
			}
		})
	}
}

// failListingsAfterSuccessAPI fails the first n check listings after the success write.
type failListingsAfterSuccessAPI struct {
	mu    sync.Mutex
	inner api
	n     int
	done  bool
}

func (a *failListingsAfterSuccessAPI) read(ctx context.Context, path string, result any) error {
	a.mu.Lock()
	if a.done && a.n > 0 && strings.Contains(path, "/check-runs?") {
		a.n--
		a.mu.Unlock()
		return errors.New("listing unavailable")
	}
	a.mu.Unlock()
	return a.inner.read(ctx, path, result)
}

func (a *failListingsAfterSuccessAPI) write(ctx context.Context, method, path string, payload, result any) error {
	err := a.inner.write(ctx, method, path, payload, result)
	if m, ok := payload.(map[string]any); err == nil && ok && m["conclusion"] == "success" {
		a.mu.Lock()
		a.done = true
		a.mu.Unlock()
	}
	return err
}

// A success whose confirmation fails is not a verdict on the PR: whatever the attempt, the
// pass fails (so it is rerun) and the record stays blocking and pending, never refused.
func TestDevUnconfirmedSuccessStaysPendingOnEveryAttemptIncludingTheLast(t *testing.T) {
	for _, attempt := range []string{"1", "2", "3"} {
		t.Run("attempt "+attempt, func(t *testing.T) {
			t.Setenv("GITHUB_REF", "refs/heads/main")
			t.Setenv("GITHUB_RUN_ATTEMPT", attempt)
			f := newDevFixture(t)
			f.c.repo = f.pr.Base.Repo
			f.c.repo.DefaultBranch = "main"
			f.c.api = &failListingsAfterSuccessAPI{inner: f.api, n: 1}
			budget := admissionBudget{Started: time.Now(), Deadline: time.Now().Add(time.Minute)}
			err := f.q.withAdmissionBudget(context.Background(), budget, func(work context.Context) error {
				return f.q.executeDev(work, "workflow_dispatch", event{Repository: f.c.repo}, f.pr.Number)
			})
			if err == nil {
				t.Fatal("an unconfirmed success must fail the pass so it is rerun")
			}
			newest := newestQueueCheck(f.api.checks)
			if newest == nil || !blockingQueueCheck(newest) || newest.Conclusion == "failure" {
				t.Fatalf("the head must stay blocking and pending, never refused: %+v", newest)
			}
			for _, w := range f.api.writes {
				if w["conclusion"] == "failure" {
					t.Fatalf("a terminal refusal was written for an unconfirmed success: %+v", w)
				}
			}
		})
	}
}

// staleStatusAPI lists the written success with its old status for n listings: the ID is
// there, the status is not the one written, so it is not a confirmation.
type staleStatusAPI struct {
	mu    sync.Mutex // serializes the wrapper: the swap below is not atomic
	inner *fakeAPI
	n     int
	done  bool
}

func (a *staleStatusAPI) read(ctx context.Context, path string, result any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.done && a.n > 0 && strings.Contains(path, "/check-runs?") {
		a.n--
		a.inner.mu.Lock()
		live := a.inner.checks
		stale := make([]check, len(live))
		copy(stale, live)
		for i := range stale {
			if stale[i].Conclusion == "success" {
				stale[i].Status, stale[i].Conclusion, stale[i].CompletedAt = "queued", "", ""
			}
		}
		a.inner.checks = stale
		a.inner.mu.Unlock()
		defer func() {
			a.inner.mu.Lock()
			a.inner.checks = live
			a.inner.mu.Unlock()
		}()
	}
	return a.inner.read(ctx, path, result)
}

func (a *staleStatusAPI) write(ctx context.Context, method, path string, payload, result any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	err := a.inner.write(ctx, method, path, payload, result)
	if m, ok := payload.(map[string]any); err == nil && ok && m["conclusion"] == "success" {
		a.done = true
	}
	return err
}

// A listing that holds the written ID with a stale status is behind the write: it is waited
// out when it catches up, and fails closed when it never does.
func TestDevPostWriteListingWithOurIDAtAStaleStatusIsNotAConfirmation(t *testing.T) {
	for name, tc := range map[string]struct {
		stale       int
		wantSuccess bool
		wantWaits   int
	}{
		"catches up after two listings": {stale: 2, wantSuccess: true, wantWaits: 2},
		"never catches up":              {stale: 1 << 20, wantWaits: len(writeConfirmBackoff)},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := passFixture(t)
			waits := recordReadWaits(t)
			f.c.api = &staleStatusAPI{inner: f.api, n: tc.stale}
			err := f.q.admit(context.Background(), f.pr.Number)
			if len(*waits) != tc.wantWaits {
				t.Fatalf("waits = %v, want %d", *waits, tc.wantWaits)
			}
			if tc.wantSuccess && (err != nil || !successPublished(f)) {
				t.Fatalf("a catching-up listing must confirm: %v %+v", err, f.api.checks)
			}
			if !tc.wantSuccess && (err == nil || successPublished(f) || !errors.As(err, new(*unconfirmedSuccess))) {
				t.Fatalf("a stale status must fail closed as an unconfirmed success: %v %+v", err, f.api.checks)
			}
		})
	}
}

// Dry run writes nothing and returns no record; the pass must neither panic nor confirm anything.
func TestDevDryRunPassWithNoChecksDoesNotDereferenceAMissingRecord(t *testing.T) {
	f, _ := passFixture(t)
	f.c.dryRun = true
	f.c.output = io.Discard
	if err := f.q.admit(context.Background(), f.pr.Number); err != nil {
		t.Fatal(err)
	}
	if len(f.api.writes) != 0 {
		t.Fatalf("a dry run wrote: %v", f.api.writes)
	}
}

// The confirmation's backoff may not eat the write grace: with 2 s of the write context left (less
// than the 3 s of the full backoff), the fail-closed write still has time, so the unconfirmed
// success is replaced by a blocking record.
func TestDevConfirmationLeavesRoomForTheFailClosedWriteAtTheEndOfTheWorkClock(t *testing.T) {
	f, start := passFixture(t)
	success := ownedRecord(f, 900, "completed", "success", "Ready for dev integration", start)
	older := ownedRecord(f, 5, "completed", "success", "Ready for dev integration", start.Add(-time.Hour))
	f.api.checks = []check{older, success}
	f.api.nextID = 901
	f.c.api = &ctxAPI{inner: &laggingListAPI{inner: f.api, lag: 1 << 20, armed: true, stale: []check{older}}}
	// The package stubs the waits out; this test is about the real ones against a real deadline.
	old := readRetryWait
	readRetryWait = waitForReadRetry
	t.Cleanup(func() { readRetryWait = old })
	write, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	session := &queueReconciliation{q: f.q}
	err := session.reapplyRevocation(write, f.pr, newBinding(f.c.repo.ID, f.pr, nil), &success)
	if !errors.As(err, new(*unconfirmedSuccess)) {
		t.Fatalf("an unconfirmable success must fail as unconfirmed: %v", err)
	}
	if newest := newestQueueCheck(f.api.checks); newest == nil || !blockingQueueCheck(newest) {
		t.Fatalf("the fail-closed write must still land inside the grace: %+v", f.api.checks)
	}
}

// countingAPI counts every request of a pass.
// A pass reads from several goroutines (parallel reads, the policy read, settle), so the counters are atomic.
type countingAPI struct {
	inner         api
	reads, writes atomic.Int64
}

func (a *countingAPI) read(ctx context.Context, path string, result any) error {
	a.reads.Add(1)
	return a.inner.read(ctx, path, result)
}

func (a *countingAPI) write(ctx context.Context, method, path string, payload, result any) error {
	a.writes.Add(1)
	return a.inner.write(ctx, method, path, payload, result)
}

// The attempt-3 pass is base + 2k: k is the number of changed devPolicyPaths files, k <= len(devPolicyPaths),
// because devPolicyRefusal reads each one at main and at head. When ci.yml is among them
// supplyChainRefusal also reads it at base and head (2 more). Every figure is counted by the tests below.
// attempt3PlainPassRequests is k = 0; attempt3PassRequests is k = 1 (ci.yml only); attempt3PolicyFilesPassRequests
// is k = 4 (ci.yml, ci-dev.yml, ci-job-registry.json, plan-merge-group.sh); attempt3WorstPassRequests is
// k = attempt3PolicyFileCount, every devPolicyPaths file changed: the figure the hourly sizing pins for the plain pass.
const (
	attempt3PlainPassRequests       = 90
	attempt3PassRequests            = 93
	attempt3PerPolicyFileRequests   = 2
	attempt3CIFileExtraRequests     = 1 // ci.yml among the changed files: supplyChainRefusal reads it at base, and shares the head read with devPolicyRefusal
	attempt3PolicyFilesPassRequests = 99
	attempt3PolicyFileCount         = 11
	attempt3WorstPassRequests       = 113
)

// attempt3FourPolicyFiles is the k = 4 overlay a reviewer probed.
var attempt3FourPolicyFiles = []string{".github/workflows/ci.yml", ".github/workflows/ci-dev.yml", "scripts/ci/ci-job-registry.json", "scripts/ci/plan-merge-group.sh"}

// The worst pass a final-attempt bypass can spend: the confirmation never catches up. The dearest one changes all
// 11 devPolicyPaths files (k = 11, base + 2k): 114 on dev, measured by
// TestDevAttempt3PolicyFilePassCostIsPinnedForTheSizing. Editing only ci.yml with the supply-chain-checks block
// unchanged adds 4 reads (devPolicyRefusal at main and head, supplyChainRefusal at base and head): 94 on dev
// (89 reads, 5 writes), measured by TestDevAttempt3CIEditPassCostIsPinnedForTheSizing. Without any edit it costs 90 on
// every attempt (85 reads, 5 writes on dev; main's derived upper bound is 89, one read fewer): the pass 41 reads + 2 writes
// (40 + 2 on main, a derived upper bound that includes the base supply-chain list read, which only the dev check pays; each
// feedback workflow definition is read once per process, #1612), the
// confirmation listing 12 reads, the fail-closed POST with the fail-safe re-list and re-POST
// (queue_refresh.go) 6 + 2, and the admission-reserve refusal phase (withAdmissionBudget,
// refuseAdmission) 26 reads + 1 write.
func TestDevAttempt3UnconfirmedPassCostIsPinnedForTheSizing(t *testing.T) {
	attempt3Env(t)
	f := newDevFixture(t)
	f.c.repo = f.pr.Base.Repo
	f.c.repo.DefaultBranch = "main"
	reads, writes := attempt3Pass(t, f)
	if got := reads + writes; got != attempt3PlainPassRequests {
		t.Fatalf("a pass with a lagging confirmation, refused on the final attempt, spends %d requests (%d reads, %d writes), the sizing pins %d", got, reads, writes, attempt3PlainPassRequests)
	}
}

// The dearest pass: the PR also edits ci.yml with the supply-chain-checks block unchanged, so
// devPolicyRefusal reads ci.yml at main and head and supplyChainRefusal at base and head.
func TestDevAttempt3CIEditPassCostIsPinnedForTheSizing(t *testing.T) {
	attempt3Env(t)
	f := newDevFixture(t)
	f.c.repo = f.pr.Base.Repo
	f.c.repo.DefaultBranch = "main"
	editCIKeepingTheSupplyChainJob(f)
	reads, writes := attempt3Pass(t, f)
	if got := reads + writes; got != attempt3PassRequests {
		t.Fatalf("a ci.yml-editing pass spends %d requests (%d reads, %d writes), the sizing pins %d", got, reads, writes, attempt3PassRequests)
	}
}

// The attempt-3 cost follows the number of changed policy files: base + 2k. The worst fixture is built FROM
// devPolicyPaths, so adding an entry moves the measured figure and breaks the pin until the sizing is redone.
func TestDevAttempt3PolicyFilePassCostIsPinnedForTheSizing(t *testing.T) {
	if got := len(devPolicyPaths); got != attempt3PolicyFileCount {
		t.Fatalf("devPolicyPaths has %d entries, the worst-case pin was measured at %d: re-measure, then update attempt3WorstPassRequests, the hourly sizing and docs/development/ci.md", got, attempt3PolicyFileCount)
	}
	for _, tc := range []struct {
		name  string
		paths []string
		want  int64
	}{
		{"k=4", attempt3FourPolicyFiles, attempt3PolicyFilesPassRequests},
		{"k=max", sortedDevPolicyPaths(), attempt3WorstPassRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if formula := int64(attempt3PlainPassRequests + attempt3CIFileExtraRequests + attempt3PerPolicyFileRequests*len(tc.paths)); tc.want != formula {
				t.Fatalf("the pin %d is not base + 2k = %d for k = %d", tc.want, formula, len(tc.paths))
			}
			attempt3Env(t)
			f := newDevFixture(t)
			f.c.repo = f.pr.Base.Repo
			f.c.repo.DefaultBranch = "main"
			editPolicyFilesKeepingTheSupplyChainJob(f, tc.paths)
			reads, writes := attempt3Pass(t, f)
			if got := reads + writes; got != tc.want {
				t.Fatalf("a pass changing %d policy files spends %d requests (%d reads, %d writes), the sizing pins %d", len(tc.paths), got, reads, writes, tc.want)
			}
		})
	}
}

func attempt3Env(t *testing.T) {
	t.Helper()
	t.Setenv("GITHUB_REF", "refs/heads/main")
	t.Setenv("GITHUB_RUN_ATTEMPT", "3")
	recordReadWaits(t)
}

// editCIKeepingTheSupplyChainJob makes the PR change .github/workflows/ci.yml outside the job block.
func editCIKeepingTheSupplyChainJob(f *queueFixture) {
	editPolicyFilesKeepingTheSupplyChainJob(f, []string{".github/workflows/ci.yml"})
}

// sortedDevPolicyPaths is every devPolicyPaths entry in a stable order, so a fixture built from it follows the list.
func sortedDevPolicyPaths() []string {
	paths := make([]string, 0, len(devPolicyPaths))
	for path := range devPolicyPaths {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

// editPolicyFilesKeepingTheSupplyChainJob makes the PR change the given devPolicyPaths files with identical bytes
// at main and head (so devPolicyRefusal reads both and finds no difference); ci.yml keeps its supply-chain-checks block.
func editPolicyFilesKeepingTheSupplyChainJob(f *queueFixture, paths []string) {
	const ci = ".github/workflows/ci.yml"
	workflow := "jobs:\n  other:\n    steps:\n      - run: other\n  supply-chain-checks:\n    steps:\n      - run: a\n"
	files := make([]map[string]string, 0, len(paths))
	for _, path := range paths {
		files = append(files, map[string]string{"filename": path, "status": "modified"})
		data := "unchanged\n"
		if path == ci {
			data = workflow
		}
		for _, ref := range []string{f.pr.Base.SHA, f.pr.Head.SHA, strings.Repeat("e", 40)} {
			f.api.responses[f.c.endpoint("contents/"+path+"?ref="+ref)] = encodedFile(path, data)
		}
	}
	f.api.responses[f.c.endpoint(devFilesPage(f, 1))] = files
}

// attempt3Pass runs the final-attempt pass whose confirmation never catches up and counts its requests.
func attempt3Pass(t *testing.T, f *queueFixture) (reads, writes int64) {
	t.Helper()
	// The fixtures were skipped, so the gate also reads the base list.
	setSupplyChainBase(f, testSupplyChainList)
	setDevJobs(f, supplyChainJobs(f.feedbackRun, "success", "skipped"))
	counter := &countingAPI{inner: &laggingListAPI{inner: f.api, lag: 1 << 20}}
	f.c.api = counter
	budget := admissionBudget{Started: time.Now(), Deadline: time.Now().Add(time.Minute)}
	err := f.q.withAdmissionBudget(context.Background(), budget, func(work context.Context) error {
		return f.q.executeDev(work, "workflow_dispatch", event{Repository: f.c.repo}, f.pr.Number)
	})
	if err == nil {
		t.Fatal("the pass must fail")
	}
	return counter.reads.Load(), counter.writes.Load()
}
