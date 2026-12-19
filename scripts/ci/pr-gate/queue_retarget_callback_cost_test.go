package main

import (
	"context"
	"slices"
	"testing"
)

// Each ci-feedback-retarget run (a label event or a title or body edit) ends in a
// workflow_run callback that gate-queue (main PRs) or gate-dev (dev PRs) handles
// as one admission pass: `requested` while the run starts, `completed` when it
// ends. These constants are the measured requests of such a pass on the
// label-vouched fixture, the typical contributor path. The pass itself is held
// back by the reserve (heldBackByReserve: targeted queue admission and dev
// admission), so it counts as gated work. docs/development/ci.md prices the
// ungated part (discovery and setup reads per callback) and discloses these
// figures; TestReserveSizingIsPinnedAndDocumented pins the sum.
const (
	retargetQueueRequestedReads = 33
	retargetQueueSkippedReads   = 40
	retargetQueueLaneReads      = 38
	retargetDevRequestedReads   = 40
	retargetDevSkippedReads     = 51
	retargetDevLaneReads        = 49
)

func TestRetargetCallbackPassCostsArePinnedForTheHourlyModel(t *testing.T) {
	t.Setenv("GITHUB_REF", "refs/heads/main")
	ok := func(name string) job { return job{Name: name, Status: "completed", Conclusion: "success"} }
	lanes := []job{ok("retarget / feedback (go)"), ok("retarget / feedback (frontend)"), ok("retarget / feedback (tooling)")}
	skipped := []job{{Name: retargetJobName, Status: "completed", Conclusion: "skipped"}}
	for _, tc := range []struct {
		name      string
		dev       bool
		status    string
		conclude  string
		jobs      []job
		wantReads int64
	}{
		{"queue requested", false, "queued", "", nil, retargetQueueRequestedReads},
		{"queue completed, skipped retarget (edit or other label)", false, "completed", "skipped", skipped, retargetQueueSkippedReads},
		{"queue completed, vouched-label lanes", false, "completed", "success", lanes, retargetQueueLaneReads},
		{"dev requested", true, "queued", "", nil, retargetDevRequestedReads},
		{"dev completed, skipped retarget (edit or other label)", true, "completed", "skipped", skipped, retargetDevSkippedReads},
		{"dev completed, vouched-label lanes", true, "completed", "success", lanes, retargetDevLaneReads},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var f *queueFixture
			if tc.dev {
				f = newDevFixture(t)
				f.c.repo = f.pr.Base.Repo
				f.c.repo.DefaultBranch = "main"
			} else {
				f = newQueueFixture(t)
			}
			f.vouchByLabel()
			r := retargetRun(f, 105)
			r.Status, r.Conclusion = tc.status, tc.conclude
			f.retargetRefresh(r)
			jobs := tc.jobs
			if tc.dev && tc.conclude == "success" {
				for _, j := range supplyChainJobs(r, "success", "success") {
					j.Name = retargetJobName + " / " + j.Name
					jobs = append(slices.Clone(jobs), j)
				}
			}
			setJobs(f, r, jobs...)
			counter := &successReads{countingAPI: countingAPI{inner: f.api}}
			f.c.api = counter
			e := f.event
			e.Run = r
			var err error
			if tc.dev {
				e = event{Repository: f.c.repo, Run: r}
				err = f.q.executeDev(context.Background(), "workflow_run", e, f.pr.Number)
			} else {
				f.c.expectedHead = r.HeadSHA
				err = f.q.execute(context.Background(), "workflow_run", e)
			}
			if err != nil {
				t.Fatal(err)
			}
			if counter.reads.Load() != tc.wantReads {
				t.Fatalf("callback pass = %d reads, want %d: update the callback row of the hourly model in docs/development/ci.md", counter.reads.Load(), tc.wantReads)
			}
		})
	}
}

// A retarget run that does nothing (a title or body edit, a label other than
// `vouched`) leaves one skipped `retarget` job. It must be set aside as ignored
// in both gates, even as the newest run by ID and even while its run is still
// in flight, so it never holds admission pending and never replaces the earlier
// success with an older or newer verdict.
func TestSkippedRetargetRunIsIgnoredNotPendingInBothGates(t *testing.T) {
	t.Setenv("GITHUB_REF", "refs/heads/main")
	for _, dev := range []bool{false, true} {
		for _, status := range []string{"completed", "in_progress", "queued"} {
			name := map[bool]string{false: "queue", true: "dev"}[dev] + "/" + status
			t.Run(name, func(t *testing.T) {
				var f *queueFixture
				if dev {
					f = newDevFixture(t)
					f.c.repo = f.pr.Base.Repo
					f.c.repo.DefaultBranch = "main"
				} else {
					f = newQueueFixture(t)
				}
				r := retargetRun(f, 999) // newest by ID, newer than the feedback run
				r.Status, r.Conclusion = status, ""
				if status == "completed" {
					r.Conclusion = "skipped"
				}
				f.retargetRefresh(r)
				setJobs(f, r, job{Name: retargetJobName, Status: "completed", Conclusion: "skipped"})
				var err error
				if dev {
					err = f.q.executeDev(context.Background(), "workflow_run", event{Repository: f.c.repo, Run: r}, f.pr.Number)
				} else {
					f.c.expectedHead = r.HeadSHA
					e := f.event
					e.Run = r
					err = f.q.execute(context.Background(), "workflow_run", e)
				}
				if err != nil {
					t.Fatal(err)
				}
				if len(f.api.checks) == 0 || f.api.checks[len(f.api.checks)-1].Conclusion != "success" || blockingQueueCheck(newestQueueCheck(f.api.checks)) {
					t.Fatalf("a skipped retarget run held admission pending: %+v", f.api.checks)
				}
				if got := boundRun(t, f); got != f.feedbackRun.ID {
					t.Fatalf("admission bound run %d, want the earlier feedback run %d", got, f.feedbackRun.ID)
				}
			})
		}
	}
}

// The one shape the filter cannot settle: a retarget run seen in flight before
// GitHub lists any job. It could still be a base retarget, so admission stays
// pending (never an older success) until a later reassessment; the workflow
// condition drops only the completed callback of a run that concluded skipped.
func TestRetargetRunWithoutJobsYetStaysPending(t *testing.T) {
	f := newQueueFixture(t)
	r := retargetRun(f, 999)
	r.Status, r.Conclusion = "queued", ""
	f.retargetRefresh(r)
	setJobs(f, r)
	f.c.expectedHead = r.HeadSHA
	e := f.event
	e.Run = r
	if err := f.q.execute(context.Background(), "workflow_run", e); err != nil {
		t.Fatal(err)
	}
	f.assertNoSuccess(t)
	if !blockingQueueCheck(newestQueueCheck(f.api.checks)) {
		t.Fatalf("an in-flight retarget run with no jobs must hold admission pending: %+v", f.api.checks)
	}
}
