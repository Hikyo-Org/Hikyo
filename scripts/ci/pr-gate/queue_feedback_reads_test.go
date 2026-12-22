package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestQueueFeedbackWorkflowAndRunListReadsOverlap(t *testing.T) {
	f := newQueueFixture(t)
	release := make(chan struct{})
	a := &delayedReadAPI{api: f.api, started: make(chan string, 4), release: release}
	f.c.api = a
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	type result struct {
		run *run
		err error
	}
	done := make(chan result, 1)
	go func() {
		r, err := f.q.feedback(ctx, f.pr)
		done <- result{r, err}
	}()
	paths := map[string]bool{}
	for range 4 {
		select {
		case path := <-a.started:
			paths[path] = true
		case <-ctx.Done():
			<-done
			t.Fatal("feedback run listing waited for the workflow definition read")
		}
	}
	want := []string{}
	for _, file := range []string{"ci-feedback.yml", "ci-feedback-retarget.yml"} {
		want = append(want, f.c.endpoint("actions/workflows/"+file), f.c.endpoint(fmt.Sprintf("actions/workflows/%s/runs?event=pull_request&head_sha=%s&per_page=100&page=1", file, f.pr.Head.SHA)))
	}
	if len(paths) != 4 || !paths[want[0]] || !paths[want[1]] || !paths[want[2]] || !paths[want[3]] {
		cancel()
		<-done
		t.Fatalf("unexpected independent feedback reads: %v", paths)
	}
	close(release)
	got := <-done
	if got.err != nil || got.run == nil || got.run.ID != f.feedbackRun.ID || got.run.Conclusion != "success" {
		t.Fatalf("feedback identity and job proof failed after overlapping reads: run=%+v err=%v", got.run, got.err)
	}
	// Both sources' definition and run-list reads overlap, then jobs follow.
	if a.count.Load() != 5 || a.maximum.Load() != 4 || a.active.Load() != 0 {
		t.Fatalf("feedback did not join its inputs before checking jobs: reads=%d maximum=%d active=%d", a.count.Load(), a.maximum.Load(), a.active.Load())
	}
}

func TestQueueFeedbackReadFailureCancelsAndJoinsItsSibling(t *testing.T) {
	for _, endpoint := range []string{"actions/workflows/ci-feedback.yml", "runs", "actions/workflows/ci-feedback-retarget.yml", "retarget runs"} {
		t.Run(endpoint, func(t *testing.T) {
			f := newQueueFixture(t)
			path := f.c.endpoint(endpoint)
			switch endpoint {
			case "runs", "retarget runs":
				file := map[string]string{"runs": "ci-feedback.yml", "retarget runs": "ci-feedback-retarget.yml"}[endpoint]
				path = f.c.endpoint(fmt.Sprintf("actions/workflows/%s/runs?event=pull_request&head_sha=%s&per_page=100&page=1", file, f.pr.Head.SHA))
			}
			failure := errors.New("deliberate feedback identity read failure")
			a := &failingPairedReadAPI{api: f.api, failingPath: path, failure: failure, ready: make(chan struct{})}
			f.c.api = a
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			r, err := f.q.feedback(ctx, f.pr)
			// The other three overlapping source reads are each cancelled once.
			if r != nil || !errors.Is(err, failure) || ctx.Err() != nil || a.cancelled.Load() != 3 || a.active.Load() != 0 {
				t.Fatalf("feedback failure did not cancel and join its sibling: run=%+v err=%v parent=%v cancelled=%d active=%d", r, err, ctx.Err(), a.cancelled.Load(), a.active.Load())
			}
			if len(f.api.reads) != 0 || len(f.api.writes) != 0 {
				t.Fatal("failed feedback identity read reached jobs or publication")
			}
		})
	}
}

func TestQueueFeedbackJoinsAndValidatesBothInputsBeforeJobs(t *testing.T) {
	for _, change := range []string{"workflow identity", "run identity", "run list", "retarget workflow identity", "retarget run identity"} {
		t.Run(change, func(t *testing.T) {
			f := newQueueFixture(t)
			switch change {
			case "workflow identity":
				f.api.responses[f.c.endpoint("actions/workflows/ci-feedback.yml")] = workflow{ID: 99, Path: feedbackWorkflowPath, Name: "ci-feedback"}
			case "run identity":
				f.feedbackRun.WorkflowID = 99
				f.feedbackRefresh()
			case "run list":
				path := f.c.endpoint(fmt.Sprintf("actions/workflows/ci-feedback.yml/runs?event=pull_request&head_sha=%s&per_page=100&page=1", f.pr.Head.SHA))
				f.api.responses[path] = map[string]any{"total_count": 1, "workflow_runs": nil}
			case "retarget workflow identity":
				f.api.responses[f.c.endpoint("actions/workflows/ci-feedback-retarget.yml")] = workflow{ID: 23, Path: feedbackWorkflowPath, Name: "ci-feedback"}
			case "retarget run identity":
				r := retargetRun(f, 105)
				r.WorkflowID = 99
				f.retargetRefresh(r)
			}
			r, err := f.q.feedback(context.Background(), f.pr)
			if r != nil || err == nil {
				t.Fatalf("contradictory feedback identity accepted: run=%+v err=%v", r, err)
			}
			total := 0
			for _, count := range f.api.reads {
				total += count
			}
			// Only the four overlapping source reads ran; no jobs were read.
			if total != 4 || len(f.api.writes) != 0 {
				t.Fatalf("invalid feedback identity reached dependent jobs or publication: reads=%v writes=%v", f.api.reads, f.api.writes)
			}
		})
	}
}

func TestQueueHealthyAdmissionPreservesBudgetSpentOnSetup(t *testing.T) {
	f := newQueueFixture(t)
	snapshotPriorFailure(f)
	started := time.Now().Add(-26 * time.Second)
	budget := admissionBudget{Started: started, Deadline: started.Add(time.Minute)}
	workDeadline := budget.Deadline.Add(-admissionReserve)
	assertWorkDeadline := func(ctx context.Context) {
		t.Helper()
		deadline, ok := ctx.Deadline()
		if !ok || !deadline.Equal(workDeadline) {
			t.Errorf("proof reset the setup-inclusive work deadline: got=%v present=%t want=%v", deadline, ok, workDeadline)
		}
	}
	verifications, dcoChecks := 0, 0
	f.c.verify = func(ctx context.Context, _ int, _ string) (policyDecision, error) {
		assertWorkDeadline(ctx)
		verifications++
		return policyDecision{}, nil
	}
	f.q.dco = func(ctx context.Context, _ pull) (int, error) {
		assertWorkDeadline(ctx)
		dcoChecks++
		return 0, nil
	}
	f.c.api = deadlineAPI{api: f.api, readHook: func(ctx context.Context, _ string) error {
		assertWorkDeadline(ctx)
		return nil
	}}
	e := f.event
	e.Inputs.Work = fmt.Sprintf(`[{"head":%q,"kind":"admission"}]`, f.pr.Head.SHA)
	if err := f.q.withAdmissionBudget(context.Background(), budget, func(ctx context.Context) error {
		return f.q.runHead(ctx, "workflow_dispatch", e, "admission")
	}); err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, count := range f.api.reads {
		total += count
	}
	if total != 33 || verifications != 2 || dcoChecks != 2 || newestQueueCheck(f.api.checks).Conclusion != "success" {
		t.Fatalf("setup-aged admission did not retain its complete proof: reads=%d authority=%d DCO=%d", total, verifications, dcoChecks)
	}
}

// successReads records how many reads a pass had spent when it wrote its success.
type successReads struct {
	countingAPI
	atSuccess int64
}

func (a *successReads) write(ctx context.Context, method, path string, payload, result any) error {
	if p, ok := payload.(map[string]any); ok && p["conclusion"] == "success" {
		a.atSuccess = a.reads.Load()
	}
	return a.countingAPI.write(ctx, method, path, payload, result)
}

// The reserve lets a job start only if nonGroupCost still fits above it, so a dev pass
// must not spend more than that before its success write (#1612).
func TestDevPreWriteReadsFitNonGroupCost(t *testing.T) {
	t.Setenv("GITHUB_REF", "refs/heads/main")
	for name, tc := range map[string]struct {
		fixture func(*testing.T) *queueFixture
		want    int64
	}{
		"normal": {func(t *testing.T) *queueFixture {
			f := newDevFixture(t)
			f.vouchByLabel()
			f.c.repo = f.pr.Base.Repo
			f.c.repo.DefaultBranch = "main"
			return f
		}, 44},
		"backmerge": {backmergeAdmission, 45},
	} {
		t.Run(name, func(t *testing.T) {
			f := tc.fixture(t)
			counter := &successReads{countingAPI: countingAPI{inner: f.api}}
			f.c.api = counter
			if err := f.q.executeDev(context.Background(), "workflow_dispatch", event{Repository: f.c.repo}, f.pr.Number); err != nil {
				t.Fatal(err)
			}
			if counter.atSuccess != tc.want || counter.atSuccess > nonGroupCost {
				t.Fatalf("reads before the success write = %d, want %d and at most nonGroupCost %d", counter.atSuccess, tc.want, nonGroupCost)
			}
		})
	}
}

// A group pass reads every member's vouch twice (initial and final proof), so a
// label-vouched member (list, label history and labeler permission) costs more
// than a listed one. The retry
// workflow's group_cost is the label-vouched reads, the one batched read more that a
// pass pays when main moved after the group was built, and the writes; the requested callback returns before any member is read.
const (
	groupPassListedReads = 33
	groupPassLabelReads  = 37
	groupPassMovedReads  = 1
	groupPassWrites      = 2
	groupRequestedReads  = 17
	groupRequestedWrites = 1
)

func TestGroupPassReadsArePinnedForTheRetryBudget(t *testing.T) {
	for name, tc := range map[string]struct {
		label     bool
		completed bool
		moved     bool
		reads     int64
		writes    int64
	}{
		"completed, listed author":        {false, true, false, groupPassListedReads, groupPassWrites},
		"completed, label-vouched author": {true, true, false, groupPassLabelReads, groupPassWrites},
		"completed, label, main moved":    {true, true, true, groupPassLabelReads + groupPassMovedReads, groupPassWrites},
		"requested callback, listed":      {false, false, false, groupRequestedReads, groupRequestedWrites},
		"requested callback, label":       {true, false, false, groupRequestedReads, groupRequestedWrites},
	} {
		t.Run(name, func(t *testing.T) {
			f := newQueueFixture(t)
			if tc.moved {
				f.advanceMain("same trusted full validation definition")
			}
			if tc.label {
				f.vouchByLabel()
			}
			if !tc.completed {
				f.groupRun.Status, f.groupRun.Conclusion = "in_progress", ""
				f.groupRefresh()
			}
			counter := &successReads{countingAPI: countingAPI{inner: f.api}}
			f.c.api = counter
			if err := f.group(); err != nil {
				t.Fatal(err)
			}
			if counter.reads.Load() != tc.reads || counter.writes.Load() != tc.writes {
				t.Fatalf("group pass = %d reads and %d writes, want %d and %d: update group_cost in ci-queue-retry.yml and the sizing in docs/development/ci.md", counter.reads.Load(), counter.writes.Load(), tc.reads, tc.writes)
			}
		})
	}
}

// lateRetargetAPI shows a retarget run only from the second listing of that source on.
type lateRetargetAPI struct {
	api
	f      *queueFixture
	listed atomic.Int64
}

func (a *lateRetargetAPI) read(ctx context.Context, path string, result any) error {
	if strings.Contains(path, "ci-feedback-retarget.yml/runs?") && a.listed.Add(1) == 2 {
		// Answer here: other goroutines are reading the fixture's response map.
		r := retargetRun(a.f, 105)
		r.Status, r.Conclusion = "completed", "failure"
		raw, err := json.Marshal(map[string]any{"total_count": 1, "workflow_runs": []run{r}}, stableJSON)
		if err != nil {
			return err
		}
		return decode(raw, result)
	}
	return a.api.read(ctx, path, result)
}

// The final proof lists the retarget source again even when the first listing found no
// retarget run: GitHub can list one late (#1612).
func TestQueueFinalProofListsTheRetargetSourceAgain(t *testing.T) {
	f := newQueueFixture(t)
	a := &lateRetargetAPI{api: f.api, f: f}
	f.c.api = a
	if err := f.admit(); err == nil && newestQueueCheck(f.api.checks).Conclusion == "success" {
		t.Fatal("a retarget run listed after the first read did not block success")
	}
	f.assertNoSuccess(t)
	if a.listed.Load() < 2 {
		t.Fatalf("retarget source listed %d times", a.listed.Load())
	}
}
