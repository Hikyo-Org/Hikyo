package benchmark

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPerformancePaths(t *testing.T) {
	for _, test := range []struct {
		path     string
		relevant bool
	}{
		{"internal/service/values.go", true}, {"internal/crypto/crypto_test.go", true},
		{"internal/buildcompat/development.json", true}, {"internal/importer/testdata/k8s-single.yaml", true},
		{"internal/store/queries/items.sql", true}, {"internal/store/migrations/001.sql", true},
		{"go.mod", true}, {"go.sum", true}, {"api/openapi.yaml", true},
		{"web/src/routes/Matrix.tsx", true}, {"web/src/main.css", true},
		{"web/pnpm-lock.yaml", true}, {"web/vite.config.ts", true},
		{"clients/ts/src/generated/client.gen.ts", true}, {"clients/ts/pnpm-lock.yaml", true}, {".nvmrc", true},
		{"web/src/routes/Matrix.stories.tsx", false}, {"web/src/routes/Matrix.test.tsx", false},
		{"web/README.md", false}, {"docs/site/src/index.astro", false},
		{".github/workflows/pr-benchmark.yml", true}, {".github/workflows/ci.yml", false},
		{"scripts/ci/benchmark/budget.go", true}, {"README.md", false},
		{"internal/service/README.md", false}, {"LICENSE", false},
	} {
		t.Run(test.path, func(t *testing.T) {
			if got := pathWorkloads(test.path) != 0; got != test.relevant {
				t.Fatalf("relevant=%t, want %t", got, test.relevant)
			}
		})
	}
}

func TestAutomaticRequestRejectsMismatchedProviderIdentity(t *testing.T) {
	r := benchmarkRun{ID: 10, Head: strings.Repeat("a", 40), Title: "pr-benchmark #7", Event: "pull_request", Status: "completed", Conclusion: "success", Attempt: 1}
	live := r
	live.Head = strings.Repeat("b", 40)
	log := fakeGH(t, map[string]string{"repos/o/r/actions/runs/10": encode(t, live)})
	if _, _, requested, err := automaticRequest("o/r", controlEvent{WorkflowRun: r}); err == nil || requested {
		t.Fatalf("mismatched provider identity: requested=%t error=%v", requested, err)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(calls), "--method POST") {
		t.Fatal("mismatched run must not trigger measurement")
	}
}

const earlierSummary = "An earlier step.\n"

// jobSummary points the job summary at a scratch file and returns a reader for
// what the code under test added, so CI's own summary stays clean.
func jobSummary(t *testing.T) func() string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "summary")
	if err := os.WriteFile(path, []byte(earlierSummary), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_STEP_SUMMARY", path)
	return func() string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		added, kept := strings.CutPrefix(string(raw), earlierSummary)
		if !kept {
			t.Fatalf("the summary of an earlier step was lost: %s", raw)
		}
		return added
	}
}

func TestAutomaticSkipReportsOnTheJobOnly(t *testing.T) {
	summary := jobSummary(t)
	stdout, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdout.Close() })
	original := os.Stdout
	os.Stdout = stdout
	t.Cleanup(func() { os.Stdout = original })
	pr := pull{Number: 7, State: "open"}
	pr.Head.SHA = strings.Repeat("a", 40)
	if err := skipAutomatic(pr, "budget exhausted"); err != nil {
		t.Fatal(err)
	}
	printed, err := os.ReadFile(stdout.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"not run for PR #7", pr.Head.SHA, "budget exhausted"} {
		if added := summary(); !strings.Contains(added, want) || !strings.Contains(string(printed), want) {
			t.Fatalf("summary or log lacks %q: %q, %q", want, added, printed)
		}
	}
}

func TestAutomaticSkipNeedsNoSummaryButReportsAFailedOne(t *testing.T) {
	t.Setenv("GITHUB_STEP_SUMMARY", "")
	if err := skipAutomatic(pull{Number: 7}, "budget exhausted"); err != nil {
		t.Fatalf("a skip outside Actions must succeed: %v", err)
	}
	t.Setenv("GITHUB_STEP_SUMMARY", filepath.Join(t.TempDir(), "missing", "summary"))
	if err := skipAutomatic(pull{Number: 7}, "budget exhausted"); err == nil {
		t.Fatal("a skip whose reason could not be recorded must fail")
	}
}

func TestFailedManualRerunReleasesOnlyItsOwnClaim(t *testing.T) {
	head := strings.Repeat("a", 40)
	for name, test := range map[string]struct {
		since string // jq edit of the comment after the rerun was refused.
		want  string
	}{
		"unchanged":              {`.`, "run=0 attempt=0"},
		"ticked since":           {`.[0][0].body |= sub("- \\[ \\] Run benchmark"; "- [x] Run benchmark")`, "run=10 attempt=2"},
		"claimed by another run": {`.[0][0].body |= sub("run=10 "; "run=11 ")`, "run=10 attempt=2"},
		"unreadable since":       {`error("unreadable")`, "run=10 attempt=2"},
	} {
		t.Run(name, func(t *testing.T) {
			c := testComment(t, head, request{head: head})
			before := c.Body
			c.Body = strings.Replace(c.Body, "- [ ] Run benchmark", checkbox, 1)
			r := benchmarkRun{ID: 10, Head: head, Title: "pr-benchmark #7", Event: "pull_request", Status: "completed", Conclusion: "success", Attempt: 1}
			responses := map[string]string{
				"repos/o/r/collaborators/maintainer/permission": `{"permission":"write"}`,
				"repos/o/r/pulls/7":                             `{"number":7,"state":"open","changed_files":1,"head":{"sha":"` + head + `"}}`,
				"repos/o/r/pulls/7/files?per_page=100":          `[[{"filename":"web/src/routes/Matrix.tsx"}]]`,
				"repos/o/r/issues/7/comments?per_page=100":      encode(t, [][]comment{{c}}),
				"repos/o/r/issues/comments/20":                  `{}`,
				"repos/o/r/actions/workflows/pr-benchmark.yml/runs?event=pull_request&head_sha=" + head + "&per_page=100": encode(t, []map[string][]benchmarkRun{{"workflow_runs": {r}}}),
			}
			for _, workflow := range []string{"pr-benchmark.yml", "matrix-performance.yml"} {
				for _, ref := range []string{"main", head} {
					responses["repos/o/r/contents/.github/workflows/"+workflow+"?ref="+ref] = `{"sha":"trusted"}`
				}
			}
			log := fakeGH(t, responses)
			gh, latest := filepath.Join(filepath.Dir(log), "gh"), filepath.Join(filepath.Dir(log), "latest-body")
			script := recorded(t, gh)
			after := fmt.Sprintf("respond() {\n if [ \"$method\" = GET ] && [ \"$endpoint\" = 'repos/o/r/issues/7/comments?per_page=100' ] && grep -q 'runs/10/rerun' '%s'; then jq --rawfile body '%s' '.[0][0].body=$body | %s' \"$1\"; return; fi\n", log, latest, test.since)
			if err := os.WriteFile(gh, []byte(strings.Replace(script, "respond() {\n", after, 1)), 0700); err != nil {
				t.Fatal(err)
			}
			var e controlEvent
			event := fmt.Sprintf(`{"action":"edited","issue":{"number":7,"pull_request":{}},"comment":%s,"changes":{"body":{"from":%s}},"sender":{"login":"maintainer"}}`, encode(t, c), encode(t, before))
			if err := json.Unmarshal([]byte(event), &e); err != nil {
				t.Fatal(err)
			}
			if err := requestBenchmark("o/r", e); err == nil || !strings.Contains(recorded(t, log), "runs/10/rerun") {
				t.Fatalf("the refused rerun must fail the request: %v", err)
			}
			if body := recorded(t, latest); !strings.Contains(body, test.want) || (test.want == "run=0 attempt=0") != strings.Contains(body, declined) {
				t.Fatalf("the last write must hold %q:\n%s", test.want, body)
			}
		})
	}
}

func TestPerformanceChangesChecksAllPagesAndBothRenamePaths(t *testing.T) {
	fakeGH(t, map[string]string{
		"repos/o/r/pulls/7/files?per_page=100": `[[{"filename":"README.md"}],[{"filename":"docs/removed.txt","previous_filename":"internal/service/values.go"}]]`,
	})
	if got, err := performanceChanges("o/r", pull{Number: 7, ChangedFiles: 2}); err != nil || !got {
		t.Fatalf("relevant=%t error=%v", got, err)
	}
	if _, err := performanceChanges("o/r", pull{Number: 7, ChangedFiles: 3}); err == nil {
		t.Fatal("truncated files must fail closed")
	}
	if _, err := performanceChanges("o/r", pull{Number: 7, ChangedFiles: 3001}); err == nil {
		t.Fatal("provider file cap must fail closed")
	}
}

func TestAutomaticBudgetProjection(t *testing.T) {
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name    string
		u       usage
		f       forecast
		allowed bool
	}{
		{"cold start reserves full daily jobs", usage{}, forecast{now: now, observedSince: now}, true},
		{"measured daily and recent PR pace fits", usage{automatic: 100, manual: 57}, forecast{now: now, observedSince: now.Add(-7 * 24 * time.Hour), dailyMinutes: 100, dailyJobs: 10, recentRequestedMinutes: 57}, true},
		{"projected pace exceeds allowance", usage{automatic: 100, manual: 58}, forecast{now: now, observedSince: now.Add(-7 * 24 * time.Hour), dailyMinutes: 100, dailyJobs: 10, recentRequestedMinutes: 58}, false},
		{"low projection cannot hide exhausted actual budget", usage{manual: 585}, forecast{now: now, observedSince: now}, false},
		{"complete reservation fits exact cap", usage{manual: 584}, forecast{now: now, observedSince: now}, true},
		{"early burst uses short observation period", usage{manual: 20}, forecast{now: now, observedSince: now.Add(-time.Hour), dailyMinutes: 5, dailyJobs: 1, recentRequestedMinutes: 20}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, reason := admitAutomatic(test.u, test.f)
			if got != test.allowed {
				t.Fatalf("allowed=%t want=%t: %s", got, test.allowed, reason)
			}
		})
	}
}

func TestForecastCountsFailedAttemptsAndExcludesOldRequestedPace(t *testing.T) {
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	start := now.Add(-3 * time.Minute)
	f := forecast{now: now, observedSince: now}
	f.add(job{StartedAt: &start, CompletedAt: &now, Conclusion: "failure"}, 4, true)
	f.add(job{StartedAt: &start, CompletedAt: &now, Conclusion: "cancelled"}, 4, false)
	oldStart, oldEnd := now.Add(-8*24*time.Hour-time.Minute), now.Add(-8*24*time.Hour)
	f.add(job{StartedAt: &oldStart, CompletedAt: &oldEnd}, 2, false)
	// Four minutes daily for 32 days, recent requests of four minutes per
	// seven days, plus the next full 16-minute reservation: ceil(146.29)+16.
	if got := f.projectedMinutes(); got != 163 {
		t.Fatalf("projected=%d, want 163", got)
	}
}

func TestAutomaticRequestRunsOnlyRelevantCurrentHeads(t *testing.T) {
	for _, test := range []struct {
		name, file                                                                string
		draft, stale, claimed, budgetExceeded                                     bool
		pendingManual, lateManual, fork, missingRepository                        bool
		absentComment, staleComment, unusedOldComment, lostUpdate, lateIrrelevant bool
		lookupFailure, lookupFailureMoved, lookupPullFails                        bool
		lookupFailureClosed, movedAfterClaim, closedAfterClaim                    bool
		closedMovedAfterClaim, lookupFailureClosedMoved                           bool
		lowerSurvivor, garbledSurvivor, claimedPullFails, movedResetFails         bool
		superseded, rerunFails, wantSkip                                          string
		wantRun                                                                   bool
	}{
		{name: "runtime change", file: "internal/service/values.go", wantRun: true},
		{name: "web change", file: "web/src/routes/Matrix.tsx", wantRun: true},
		{name: "browser does not consume exhausted Macro allowance", file: "web/src/routes/Matrix.tsx", budgetExceeded: true, wantRun: true},
		{name: "docs only", file: "README.md", wantSkip: "no performance-relevant changes"},
		{name: "draft", file: "go.mod", draft: true},
		{name: "superseded head", file: "go.mod", stale: true},
		{name: "already requested", file: "go.mod", claimed: true},
		{name: "changes stop being relevant during admission", file: "go.mod", lateIrrelevant: true, wantSkip: "no performance-relevant changes"},
		{name: "projected usage exceeded", file: "go.mod", budgetExceeded: true, wantSkip: "projected 32-day usage is"},
		{name: "pending manual claim", file: "go.mod", pendingManual: true},
		{name: "manual claim during budget collection", file: "go.mod", lateManual: true},
		{name: "fork requires manual maintainer admission", file: "go.mod", fork: true},
		{name: "missing head repository", file: "go.mod", missingRepository: true},
		{name: "newer completed discovery", file: "go.mod", superseded: "completed"},
		{name: "newer running discovery", file: "go.mod", superseded: "in_progress"},
		{name: "automatic creates absent comment", file: "go.mod", absentComment: true, wantRun: true},
		{name: "claim replaced by a concurrent writer does not rerun", file: "go.mod", lostUpdate: true},
		{name: "failed post-claim lookup releases the claim", file: "go.mod", lookupFailure: true},
		{name: "failed post-claim lookup resets a moved head's comment to the live head", file: "go.mod", lookupFailure: true, lookupFailureMoved: true},
		{name: "failed post-claim lookup on a closed and moved PR does not rewrite the comment", file: "go.mod", lookupFailure: true, lookupFailureClosedMoved: true},
		{name: "claim on a closed and moved PR does not rerun or rewrite the comment", file: "go.mod", closedMovedAfterClaim: true},
		{name: "failed post-claim lookup on a PR closed at the same head still releases", file: "go.mod", lookupFailure: true, lookupFailureClosed: true},
		{name: "failed reset after the PR moved off the claimed head reports a wrapped error", file: "go.mod", movedResetFails: true},
		{name: "failed PR read after a matching re-read releases the claim and fails", file: "go.mod", claimedPullFails: true},
		{name: "claim over a newer head's reset comment does not rerun and resets to the live head", file: "go.mod", movedAfterClaim: true},
		{name: "claim on a PR closed at the same head after the claim releases without a rerun", file: "go.mod", closedAfterClaim: true},
		{name: "re-read returning a lower-id survivor does not rerun", file: "go.mod", lowerSurvivor: true},
		{name: "re-read returning an unparseable survivor does not rerun", file: "go.mod", garbledSurvivor: true},
		{name: "failed post-claim lookup with a failed PR read still releases", file: "go.mod", lookupFailure: true, lookupPullFails: true},
		{name: "automatic refreshes stale comment", file: "go.mod", staleComment: true, wantRun: true},
		{name: "automatic claims an unused comment left on an older head", file: "go.mod", unusedOldComment: true, wantRun: true},
		{name: "failed rerun releases the automatic claim", file: "go.mod", rerunFails: "unchanged", wantRun: true},
		{name: "failed rerun leaves the comment alone when it cannot be read", file: "go.mod", rerunFails: "comment unreadable", wantRun: true},
		{name: "failed rerun releases the claim when the PR cannot be read", file: "go.mod", rerunFails: "PR unreadable", wantRun: true},
		{name: "failed rerun releases the claim of a PR closed meanwhile", file: "go.mod", rerunFails: "closed", wantRun: true},
		{name: "failed rerun resets a moved PR to the live head", file: "go.mod", rerunFails: "moved", wantRun: true},
		{name: "failed rerun keeps a tick made since the claim", file: "go.mod", rerunFails: "ticked", wantRun: true},
		{name: "failed rerun keeps a tick made since the claim when the PR cannot be read", file: "go.mod", rerunFails: "PR unreadable, ticked", wantRun: true},
		{name: "failed rerun keeps another claim made since", file: "go.mod", rerunFails: "claimed by another run", wantRun: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			head := strings.Repeat("a", 40)
			pr := pull{Number: 7, State: "open", Draft: test.draft, ChangedFiles: 1}
			pr.Head.SHA = head
			pr.Head.Repo.FullName = "o/r"
			if test.fork {
				pr.Head.Repo.FullName = "outside/r"
			}
			if test.missingRepository {
				pr.Head.Repo.FullName = ""
			}
			if test.stale {
				pr.Head.SHA = strings.Repeat("b", 40)
			}
			identity := request{head: head}
			if test.claimed {
				identity.run, identity.attempt = 10, 2
			}
			c := testComment(t, head, identity)
			if test.pendingManual {
				c.Body = strings.Replace(c.Body, "- [ ] Run benchmark", checkbox, 1)
			}
			if test.staleComment {
				oldHead := strings.Repeat("b", 40)
				c = testComment(t, oldHead, request{head: oldHead, run: 8, attempt: 2})
			}
			if test.unusedOldComment {
				oldHead := strings.Repeat("b", 40)
				c = testComment(t, oldHead, request{head: oldHead})
			}
			r := benchmarkRun{ID: 10, Head: head, Title: "pr-benchmark #7", Event: "pull_request", Status: "completed", Conclusion: "success", Attempt: 1}
			now := time.Now().UTC()
			start := now.Add(-time.Minute)
			measured := job{ID: 12, Labels: []string{macroLabel}, Status: "completed", Conclusion: "success", RunnerName: "macro", StartedAt: &start, CompletedAt: &now}
			responses := map[string]string{
				"repos/o/r/actions/runs/10":                                                                               encode(t, r),
				"repos/o/r/pulls/7":                                                                                       encode(t, pr),
				"repos/o/r/pulls/7/files?per_page=100":                                                                    encode(t, [][]changedFile{{{Filename: test.file}}}),
				"repos/o/r/issues/7/comments?per_page=100":                                                                encode(t, [][]comment{{c}}),
				"repos/o/r/issues/comments/20":                                                                            `{}`,
				"repos/o/r/contents/.github/workflows/pr-benchmark.yml?ref=main":                                          `{"sha":"trusted"}`,
				"repos/o/r/contents/.github/workflows/pr-benchmark.yml?ref=" + head:                                       `{"sha":"trusted"}`,
				"repos/o/r/contents/.github/workflows/matrix-performance.yml?ref=main":                                    `{"sha":"trusted"}`,
				"repos/o/r/contents/.github/workflows/matrix-performance.yml?ref=" + head:                                 `{"sha":"trusted"}`,
				"repos/o/r/actions/workflows/pr-benchmark.yml/runs?event=pull_request&head_sha=" + head + "&per_page=100": encode(t, []map[string][]benchmarkRun{{"workflow_runs": {r}}}),
				"repos/o/r/actions/workflows/codspeed.yml/runs?per_page=100":                                              `[{"workflow_runs":[]}]`,
				"repos/o/r/actions/workflows/pr-benchmark.yml/runs?per_page=100":                                          fmt.Sprintf(`[{"workflow_runs":[{"id":10,"run_attempt":1,"event":"pull_request","status":"completed","updated_at":%q}]}]`, now.Format(time.RFC3339)),
				"repos/o/r/actions/runs/10/rerun":                                                                         `{}`,
				"repos/o/r/actions/runs/10/attempts/2/jobs?per_page=100":                                                  encode(t, []map[string][]job{{"jobs": {measured, {ID: 13, Name: "Requested PR browser performance / Large matrix browser performance", Status: "completed", Conclusion: "success", RunnerName: "hosted"}}}}),
			}
			if test.rerunFails != "" {
				delete(responses, "repos/o/r/actions/runs/10/rerun")
			}
			if test.budgetExceeded {
				responses["repos/o/r/actions/workflows/pr-benchmark.yml/runs?per_page=100"] = fmt.Sprintf(`[{"workflow_runs":[{"id":2,"run_attempt":2,"event":"pull_request","status":"completed","updated_at":%q}]}]`, now.Format(time.RFC3339))
				// With no daily calibration, reserve 512 daily minutes. A
				// three-minute request extrapolated over one day adds 96.
				measuredStart := now.Add(-2 * time.Minute)
				paid := measured
				paid.StartedAt = &measuredStart
				responses["repos/o/r/actions/runs/2/jobs?filter=all&per_page=100"] = encode(t, []map[string][]job{{"jobs": {paid}}})
			}
			if test.superseded != "" {
				newer := r
				newer.ID, newer.Status = 11, test.superseded
				responses["repos/o/r/actions/workflows/pr-benchmark.yml/runs?event=pull_request&head_sha="+head+"&per_page=100"] = encode(t, []map[string][]benchmarkRun{{"workflow_runs": {r, newer}}})
			}
			if test.absentComment {
				responses["repos/o/r/issues/7/comments?per_page=100"] = `[[]]`
				responses["repos/o/r/issues/7/comments"] = `{}`
			}
			log := fakeGH(t, responses)
			// The fake provider advances the run only after the controller writes
			// its authorized attempt. This exercises discovery -> paid rerun -> report.
			gh := filepath.Join(filepath.Dir(log), "gh")
			script, err := os.ReadFile(gh)
			if err != nil {
				t.Fatal(err)
			}
			transition := fmt.Sprintf("respond() {\n if [ \"$method\" = GET ] && [ \"$endpoint\" = 'repos/o/r/actions/runs/10' ] && [ -f '%s' ] && grep -q 'run=10 attempt=2' '%s'; then jq '.run_attempt=2' \"$1\"; return; fi\n", filepath.Join(filepath.Dir(log), "latest-body"), filepath.Join(filepath.Dir(log), "latest-body"))
			if test.lateManual {
				transition += fmt.Sprintf(" if [ \"$endpoint\" = 'repos/o/r/issues/7/comments?per_page=100' ] && grep -q 'workflows/codspeed.yml/runs' '%s'; then jq '.[0][0].body |= sub(\"- \\\\[ \\\\] Run benchmark\"; \"- [x] Run benchmark\")' \"$1\"; return; fi\n", log)
			}
			if test.lostUpdate {
				// After the claim PATCH, a stale comment job restores the unclaimed body.
				transition += fmt.Sprintf(" if [ \"$endpoint\" = 'repos/o/r/issues/7/comments?per_page=100' ] && [ -f '%s' ] && grep -q 'run=10 attempt=2' '%s'; then cat \"$1\"; return; fi\n", filepath.Join(filepath.Dir(log), "latest-body"), filepath.Join(filepath.Dir(log), "latest-body"))
			}
			if test.lookupFailure {
				// The comment listing fails only once the claim is written.
				// Only the first listing fails, so a reset through prepare can list.
				transition += fmt.Sprintf(" if [ \"$endpoint\" = 'repos/o/r/issues/7/comments?per_page=100' ] && [ -f '%s' ] && grep -q 'run=10 attempt=2' '%s' && [ ! -f '%s.listfail' ]; then : >'%s.listfail'; echo 'gh: Server Error (HTTP 502)' >&2; exit 1; fi\n", filepath.Join(filepath.Dir(log), "latest-body"), filepath.Join(filepath.Dir(log), "latest-body"), log, log)
			}
			if test.lookupPullFails || test.claimedPullFails {
				// Once claimed, the PR read fails too.
				transition += fmt.Sprintf(" if [ \"$endpoint\" = 'repos/o/r/pulls/7' ] && [ -f '%s' ] && grep -q 'run=10 attempt=2' '%s'; then echo 'gh: Server Error (HTTP 502)' >&2; exit 1; fi\n", filepath.Join(filepath.Dir(log), "latest-body"), filepath.Join(filepath.Dir(log), "latest-body"))
			}
			if test.lookupFailureMoved {
				// Once claimed, the PR reads as a newer head.
				transition += fmt.Sprintf(" if [ \"$endpoint\" = 'repos/o/r/pulls/7' ] && [ -f '%s' ] && grep -q 'run=10 attempt=2' '%s'; then jq '.head.sha=\"%s\"' \"$1\"; return; fi\n", filepath.Join(filepath.Dir(log), "latest-body"), filepath.Join(filepath.Dir(log), "latest-body"), strings.Repeat("c", 40))
			}
			claimedGate := fmt.Sprintf("[ -f '%s' ] && grep -q 'run=10 attempt=2' '%s'", filepath.Join(filepath.Dir(log), "latest-body"), filepath.Join(filepath.Dir(log), "latest-body"))
			if test.lookupFailureClosed {
				transition += " if [ \"$endpoint\" = 'repos/o/r/pulls/7' ] && " + claimedGate + "; then jq '.state=\"closed\"' \"$1\"; return; fi\n"
			}
			if test.movedAfterClaim || test.movedResetFails {
				// The PR moves on only after the claim PATCH; prepare then reads the same live head.
				transition += " if [ \"$endpoint\" = 'repos/o/r/pulls/7' ] && " + claimedGate + "; then jq '.head.sha=\"" + strings.Repeat("c", 40) + "\"' \"$1\"; return; fi\n"
			}
			if test.movedResetFails {
				transition += " if [ \"$method\" = PATCH ] && printf '%s' \"$body\" | grep -q 'head=" + strings.Repeat("c", 40) + "'; then echo 'gh: Server Error (HTTP 502)' >&2; exit 1; fi\n"
			}
			if test.closedMovedAfterClaim || test.lookupFailureClosedMoved {
				transition += " if [ \"$endpoint\" = 'repos/o/r/pulls/7' ] && " + claimedGate + "; then jq '.state=\"closed\" | .head.sha=\"" + strings.Repeat("c", 40) + "\"' \"$1\"; return; fi\n"
			}
			// What the provider answers once the rerun was refused.
			refused := fmt.Sprintf("grep -q 'runs/10/rerun' '%s'", log)
			listing := " if [ \"$method\" = GET ] && [ \"$endpoint\" = 'repos/o/r/issues/7/comments?per_page=100' ] && " + refused
			pullRead := " if [ \"$endpoint\" = 'repos/o/r/pulls/7' ] && " + refused
			written := "--arg body \"$(cat '" + filepath.Join(filepath.Dir(log), "latest-body") + "')\""
			switch test.rerunFails {
			case "comment unreadable":
				transition += listing + "; then echo 'gh: Server Error (HTTP 502)' >&2; exit 1; fi\n"
			case "PR unreadable":
				transition += pullRead + "; then echo 'gh: Server Error (HTTP 502)' >&2; exit 1; fi\n"
			case "closed":
				transition += pullRead + "; then jq '.state=\"closed\"' \"$1\"; return; fi\n"
			case "moved":
				transition += pullRead + "; then jq '.head.sha=\"" + strings.Repeat("c", 40) + "\"' \"$1\"; return; fi\n"
			case "ticked", "PR unreadable, ticked":
				if test.rerunFails != "ticked" {
					transition += pullRead + "; then echo 'gh: Server Error (HTTP 502)' >&2; exit 1; fi\n"
				}
				transition += listing + "; then jq " + written + " '.[0][0].body=($body | sub(\"- \\\\[ \\\\] Run benchmark\"; \"- [x] Run benchmark\"))' \"$1\"; return; fi\n"
			case "claimed by another run":
				transition += listing + "; then jq " + written + " '.[0][0].body=($body | sub(\"run=10 \"; \"run=11 \"))' \"$1\"; return; fi\n"
			}
			if test.lateIrrelevant {
				transition += fmt.Sprintf(" if [ \"$endpoint\" = 'repos/o/r/pulls/7/files?per_page=100' ] && grep -q 'contents/.github/workflows' '%s'; then echo '[[{\"filename\":\"README.md\"}]]'; return; fi\n", log)
			}
			if test.closedAfterClaim {
				transition += " if [ \"$endpoint\" = 'repos/o/r/pulls/7' ] && " + claimedGate + "; then jq '.state=\"closed\"' \"$1\"; return; fi\n"
			}
			if test.lowerSurvivor {
				// The re-read returns the claim body under a lower id.
				transition += " if [ \"$endpoint\" = 'repos/o/r/issues/7/comments?per_page=100' ] && " + claimedGate + "; then jq --arg body \"$(cat '" + filepath.Join(filepath.Dir(log), "latest-body") + "')\" '.[0][0].id=19 | .[0][0].body=$body' \"$1\"; return; fi\n"
			}
			if test.garbledSurvivor {
				transition += " if [ \"$endpoint\" = 'repos/o/r/issues/7/comments?per_page=100' ] && " + claimedGate + "; then jq '.[0][0].body=\"<!-- hikyo-benchmark garbled -->\"' \"$1\"; return; fi\n"
			}
			if test.absentComment {
				bodyFile := filepath.Join(filepath.Dir(log), "latest-body")
				transition += fmt.Sprintf(" if [ \"$method\" = POST ] && [ \"$endpoint\" = 'repos/o/r/issues/7/comments' ]; then printf '%%s' \"$body\" >'%s'; fi\n if [ \"$method\" = GET ] && [ \"$endpoint\" = 'repos/o/r/issues/7/comments?per_page=100' ] && [ -f '%s' ]; then jq -n --rawfile body '%s' '[[{id:20,user:{id:41898282},body:$body}]]'; return; fi\n", bodyFile, bodyFile, bodyFile)
			}
			if err := os.WriteFile(gh, []byte(strings.Replace(string(script), "respond() {\n", transition, 1)), 0700); err != nil {
				t.Fatal(err)
			}
			summary := jobSummary(t)
			err = runBenchmark("o/r", controlEvent{WorkflowRun: r}, true)
			wantError := test.lookupFailure || test.lookupFailureClosedMoved || test.claimedPullFails || test.movedResetFails || test.rerunFails != ""
			if (err != nil) != wantError {
				t.Fatalf("err=%v want error=%t", err, wantError)
			}
			if added := summary(); (added != "") != (test.wantSkip != "") || !strings.Contains(added, test.wantSkip) {
				t.Fatalf("job summary=%q, want the skip reason %q", added, test.wantSkip)
			}
			if test.lookupPullFails && (!strings.Contains(err.Error(), "read GitHub usage") || !strings.Contains(err.Error(), "GitHub read repos/o/r/pulls/7")) {
				t.Fatalf("the error must carry both failed reads: %v", err)
			}
			if test.lookupFailure {
				latest, err := os.ReadFile(filepath.Join(filepath.Dir(log), "latest-body"))
				want := "run=0 attempt=0"
				if test.lookupFailureMoved {
					want = "head=" + strings.Repeat("c", 40) + " run=0 attempt=0" // Reset to the live head.
				}
				if test.lookupFailureClosedMoved {
					want = "run=10 attempt=2" // A closed PR's comment is left for its reopen to reset.
				}
				if err != nil || !strings.Contains(string(latest), want) {
					t.Fatalf("a failed post-claim lookup must leave an unclaimed comment, got %q (%v)", latest, err)
				}
				if want == "run=0 attempt=0" && !strings.Contains(string(latest), declined) {
					t.Fatalf("a claim released at its own head must read as a refusal, got %q", latest)
				}
			}
			if test.movedResetFails && !strings.Contains(err.Error(), "reset benchmark comment after the PR moved off "+head[:12]) {
				t.Fatalf("the reset error must be wrapped: %v", err)
			}
			if test.closedMovedAfterClaim {
				latest, err := os.ReadFile(filepath.Join(filepath.Dir(log), "latest-body"))
				if err != nil || !strings.Contains(string(latest), "run=10 attempt=2") {
					t.Fatalf("a closed and moved PR's comment must not be rewritten, got %q (%v)", latest, err)
				}
			}
			if test.claimedPullFails || test.closedAfterClaim {
				latest, err := os.ReadFile(filepath.Join(filepath.Dir(log), "latest-body"))
				if err != nil || !strings.Contains(string(latest), "run=0 attempt=0") || !strings.Contains(string(latest), declined) {
					t.Fatalf("the claim must be released as a refusal, got %q (%v)", latest, err)
				}
			}
			if test.rerunFails != "" {
				wants := []string{"head=" + head + " run=0 attempt=0", declined, "runs/10/rerun"}
				switch test.rerunFails {
				case "moved":
					wants = []string{"head=" + strings.Repeat("c", 40) + " run=0 attempt=0"}
				case "comment unreadable", "ticked", "PR unreadable, ticked", "claimed by another run":
					wants = []string{"run=10 attempt=2"} // Our claim stays the last write.
				}
				latest, err := os.ReadFile(filepath.Join(filepath.Dir(log), "latest-body"))
				for _, want := range wants {
					if err != nil || !strings.Contains(string(latest), want) {
						t.Fatalf("after a failed rerun the comment lacks %q, got %q (%v)", want, latest, err)
					}
				}
			}
			if test.movedAfterClaim {
				latest, err := os.ReadFile(filepath.Join(filepath.Dir(log), "latest-body"))
				if err != nil || !strings.Contains(string(latest), "head="+strings.Repeat("c", 40)+" run=0 attempt=0") {
					t.Fatalf("the comment must be reset to the live head, got %q (%v)", latest, err)
				}
			}
			calls, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			gotRun := strings.Contains(string(calls), "--method POST repos/o/r/actions/runs/10/rerun")
			if gotRun != test.wantRun {
				t.Fatalf("ran=%t want=%t\n%s", gotRun, test.wantRun, calls)
			}
			if gotRun && test.rerunFails == "" && !strings.Contains(string(calls), "Benchmark **success**") {
				t.Fatal("missing completed measurement report")
			}
			if gotRun && test.file == "web/src/routes/Matrix.tsx" {
				if !strings.Contains(string(calls), "workloads=16") || strings.Contains(string(calls), "workflows/codspeed.yml/runs") {
					t.Fatal("browser-only admission must bind browser scope without collecting paid-run usage")
				}
			}
			if test.lostUpdate && !strings.Contains(string(calls), "--method PATCH") {
				t.Fatal("expected the claim PATCH before the lost update")
			}
			if !test.wantRun && strings.Contains(string(calls), "--method POST") {
				t.Fatal("ineligible PR must not trigger a run")
			}
			if (test.pendingManual || test.lateManual || test.superseded != "" || test.wantSkip != "") && strings.Contains(string(calls), "--method PATCH") {
				t.Fatal("pending manual claims, superseded discovery and skips must not change the comment")
			}
			if test.absentComment && strings.Count(string(calls), "--method POST repos/o/r/issues/7/comments ") != 1 {
				t.Fatal("automatic preparation and its recheck must create exactly one comment")
			}
		})
	}
}
