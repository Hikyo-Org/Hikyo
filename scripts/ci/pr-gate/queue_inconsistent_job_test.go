package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// GitHub can report a job as in_progress while it carries a conclusion and a
// completion time (#1928). The record is unsettled: pending, never admitted,
// and refused only once it outlasts inconsistentJobLimit.
func TestAdmissionInconsistentJobRecord(t *testing.T) {
	ago := func(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }
	fresh, stale := ago(time.Minute), ago(inconsistentJobLimit+time.Minute)
	// Positions in the dev fixture: three lanes, the selection job, the fixtures job.
	targets := map[string]int{"lane": 0, "supply-chain selection": 3, "supply-chain fixtures": 4}
	serve := func(f *queueFixture, edit func([]job)) {
		r := f.feedbackRun
		jobs := append([]job{}, supplyChainJobs(r, "success", "success")...)
		var lanes []job
		for i, name := range []string{"go", "frontend", "tooling"} {
			lanes = append(lanes, job{ID: int64(201 + i), RunID: r.ID, Attempt: r.Attempt, HeadSHA: r.HeadSHA, Name: "feedback (" + name + ")", Status: "completed", Conclusion: "success"})
		}
		jobs = append(lanes, jobs...)
		edit(jobs)
		f.api.responses[f.c.endpoint(fmt.Sprintf("actions/runs/%d/attempts/%d/jobs?per_page=100&page=1", r.ID, r.Attempt))] = map[string]any{"total_count": len(jobs), "jobs": jobs}
	}
	newest := func(t *testing.T, f *queueFixture) *check {
		t.Helper()
		if err := f.q.admit(context.Background(), f.pr.Number); err != nil {
			t.Fatal(err)
		}
		return newestQueueCheck(f.api.checks)
	}
	for name, i := range targets {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name, conclusion, completed string
				started, status, verdict    string
			}{
				{name: "success is pending", conclusion: "success", completed: fresh, status: "queued"},
				{name: "failure is pending", conclusion: "failure", completed: fresh, status: "queued"},
				{name: "completion time alone is pending", completed: fresh, status: "queued"},
				{name: "past the limit fails", conclusion: "success", completed: stale, status: "completed", verdict: "failure"},
				{name: "recent start time alone dates it", conclusion: "success", started: fresh, status: "queued"},
				{name: "future completion time fails", conclusion: "success", completed: "2099-01-01T00:00:00Z", status: "completed", verdict: "failure"},
				{name: "undatable record fails", conclusion: "success", status: "completed", verdict: "failure"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					f := newDevFixture(t)
					var id int64
					serve(f, func(jobs []job) {
						id = jobs[i].ID
						jobs[i].Status, jobs[i].Conclusion, jobs[i].CompletedAt, jobs[i].StartedAt = "in_progress", tc.conclusion, tc.completed, tc.started
					})
					got := newest(t, f)
					want := fmt.Sprintf("run %d job %d ", f.feedbackRun.ID, id)
					if got == nil || got.Status != tc.status || got.Conclusion != tc.verdict || !strings.Contains(got.Output.Summary, want) {
						t.Fatalf("record = %+v, want %s %q naming %q", got, tc.status, tc.verdict, want)
					}
					if tc.status == "queued" && !strings.Contains(got.Output.Summary, fmt.Sprintf("ci-dev-gate.yml -f pr_number=%d", f.pr.Number)) {
						t.Fatalf("pending summary lacks the manual reassessment: %q", got.Output.Summary)
					}
					if tc.status != "queued" {
						return
					}
					serve(f, func([]job) {})
					if got = newest(t, f); got.Conclusion != "success" {
						t.Fatalf("consistent re-read did not admit: %+v", got)
					}
				})
			}
			if name == "supply-chain fixtures" || name == "lane" {
				t.Run("consistent failure refuses", func(t *testing.T) {
					f := newDevFixture(t)
					serve(f, func(jobs []job) { jobs[i].Conclusion = "failure" })
					if got := newest(t, f); got.Conclusion != "failure" {
						t.Fatalf("record = %+v", got)
					}
				})
			}
		})
	}
	t.Run("consistent failure beside an inconsistent lane refuses", func(t *testing.T) {
		f := newDevFixture(t)
		serve(f, func(jobs []job) {
			jobs[0].Status, jobs[0].CompletedAt = "in_progress", fresh
			jobs[4].Conclusion = "failure"
		})
		got := newest(t, f)
		if got == nil || got.Conclusion != "failure" || !strings.Contains(got.Output.Summary, "fast feedback failed") {
			t.Fatalf("record = %+v", got)
		}
	})
	t.Run("a stale record outranks a fresh one", func(t *testing.T) {
		f := newDevFixture(t)
		var id int64
		serve(f, func(jobs []job) {
			id = jobs[3].ID
			jobs[0].Status, jobs[0].CompletedAt = "in_progress", fresh
			jobs[3].Status, jobs[3].CompletedAt = "in_progress", stale
		})
		got := newest(t, f)
		if got == nil || got.Conclusion != "failure" || !strings.Contains(got.Output.Summary, fmt.Sprintf("job %d ", id)) {
			t.Fatalf("record = %+v, want a refusal naming job %d", got, id)
		}
	})
}

func TestInconsistentMetadataOnlyJobIsPending(t *testing.T) {
	// A metadata-only run skips its ignored lanes and both supply-chain jobs, so
	// each skip is expected and must not outrank the inconsistent record.
	for _, name := range []string{"metadata (ignored) (go)", supplyChainSelectName, supplyChainFixturesName} {
		f := newQueueFixture(t)
		r := f.feedbackRun
		jobs := []job{
			{ID: 201, RunID: r.ID, Attempt: r.Attempt, Name: "metadata (ignored) (go)", Status: "completed", Conclusion: "skipped"},
			{ID: 202, RunID: r.ID, Attempt: r.Attempt, Name: "metadata (ignored) (frontend)", Status: "completed", Conclusion: "skipped"},
			{ID: 204, RunID: r.ID, Attempt: r.Attempt, Name: supplyChainSelectName, Status: "completed", Conclusion: "skipped"},
			{ID: 205, RunID: r.ID, Attempt: r.Attempt, Name: supplyChainFixturesName, Status: "completed", Conclusion: "skipped"},
		}
		for i := range jobs {
			if jobs[i].Name == name {
				jobs[i].Status, jobs[i].CompletedAt = "in_progress", time.Now().UTC().Format(time.RFC3339)
			}
		}
		f.api.responses[f.c.endpoint(fmt.Sprintf("actions/runs/%d/attempts/%d/jobs?per_page=100&page=1", r.ID, r.Attempt))] = map[string]any{"total_count": len(jobs), "jobs": jobs}
		if err := f.admit(); err != nil {
			t.Fatal(err)
		}
		if got := newestQueueCheck(f.api.checks); got == nil || got.Status != "queued" || !strings.Contains(got.Output.Summary, "inconsistent") {
			t.Fatalf("%s: record = %+v", name, got)
		}
	}
}

// ci-queue-required never judges the supply-chain jobs of a useful run.
func TestMainAdmissionIgnoresInconsistentSupplyChainJob(t *testing.T) {
	f := newQueueFixture(t)
	r := f.feedbackRun
	jobs := supplyChainJobs(r, "success", "success")
	jobs[0].Status = "in_progress"
	for i, name := range []string{"feedback (go)", "feedback (frontend)"} {
		jobs = append(jobs, job{ID: int64(201 + i), RunID: r.ID, Attempt: r.Attempt, HeadSHA: r.HeadSHA, Name: name, Status: "completed", Conclusion: "success"})
	}
	f.api.responses[f.c.endpoint(fmt.Sprintf("actions/runs/%d/attempts/%d/jobs?per_page=100&page=1", r.ID, r.Attempt))] = map[string]any{"total_count": len(jobs), "jobs": jobs}
	if err := f.admit(); err != nil {
		t.Fatal(err)
	}
	if got := newestQueueCheck(f.api.checks); got == nil || got.Conclusion != "success" {
		t.Fatalf("record = %+v", got)
	}
}

func TestGroupProofInconsistentJobIsUnsettled(t *testing.T) {
	r := run{ID: 100, HeadSHA: strings.Repeat("a", 40), Conclusion: "success"}
	s := summarizeProofJobs([]job{
		{ID: 203, Name: "validation / ci-required", HeadSHA: r.HeadSHA, Status: "completed", Conclusion: "success"},
		{ID: 204, Name: "merge-group-proof", HeadSHA: r.HeadSHA, Status: "in_progress", Conclusion: "success"},
	}, r)
	if s.ok || len(s.unsettled) != 1 || !strings.Contains(s.unsettled[0], "run 100 job 204") {
		t.Fatalf("summary = %+v", s)
	}
}
