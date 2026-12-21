package ci_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// reserveConstants parses the reserve and the per-pass costs out of every source that
// states them and fails if two sources disagree, so a change to one place cannot leave the
// others behind: groupReserve and nonGroupCost in pr-gate/reserve.go, reserve=, other_cost=
// and group_cost= in ci-queue-retry.yml (every occurrence), reserve= and cost= in
// discover-dev-prs.sh. The group cost has one source: the retry workflow.
func reserveConstants(t *testing.T) (reserve, nonGroupCost, groupCost int) {
	t.Helper()
	root := repositoryRoot(t)
	read := func(parts ...string) string {
		raw, err := os.ReadFile(filepath.Join(append([]string{root}, parts...)...))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	all := func(source, pattern string) []int {
		var found []int
		for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(source, -1) {
			n, err := strconv.Atoi(m[1])
			if err != nil {
				t.Fatal(err)
			}
			found = append(found, n)
		}
		return found
	}
	agree := func(what string, want int, got []int, atLeast int) {
		t.Helper()
		if len(got) < atLeast {
			t.Fatalf("%s: expected at least %d statements, found %d", what, atLeast, len(got))
		}
		for _, n := range got {
			if n != want {
				t.Fatalf("%s says %d, the Go gate says %d: the sources drifted apart", what, n, want)
			}
		}
	}
	goSource := read("scripts", "ci", "pr-gate", "reserve.go")
	autoretry := read("scripts", "ci", "autoretry", "reserve.go")
	retry := read(".github", "workflows", "ci-queue-retry.yml")
	discover := read("scripts", "ci", "discover-dev-prs.sh")
	one := func(source, pattern string) int {
		got := all(source, pattern)
		if len(got) != 1 {
			t.Fatalf("expected one match for %s, found %d", pattern, len(got))
		}
		return got[0]
	}
	reserve = one(goSource, `(?m)^const groupReserve = (\d+)$`)
	nonGroupCost = one(goSource, `(?m)^const nonGroupCost = (\d+)$`)
	groupCost = one(retry, `(?m)^\s+group_cost=(\d+)$`)
	agree("ci-queue-retry.yml reserve", reserve, all(retry, `(?m)^\s+reserve=(\d+)$`), 2)
	agree("ci-queue-retry.yml other_cost", nonGroupCost, all(retry, `(?m)^\s+other_cost=(\d+)$`), 2)
	agree("discover-dev-prs.sh reserve", reserve, all(discover, `(?m)^reserve=(\d+)$`), 1)
	agree("discover-dev-prs.sh cost", nonGroupCost, all(discover, `(?m)^cost=(\d+)$`), 1)
	agree("autoretry/reserve.go reserve", reserve, all(autoretry, `(?m)^\s+groupReserve\s+= (\d+)$`), 1)
	agree("autoretry/reserve.go cost", nonGroupCost, all(autoretry, `(?m)^\s+jobCost\s+= (\d+)$`), 1)
	return reserve, nonGroupCost, groupCost
}

func TestReserveConstantsAgreeAcrossGoAndShell(t *testing.T) {
	reserve, nonGroupCost, groupCost := reserveConstants(t)
	if reserve != 502 || nonGroupCost != 53 || groupCost != 45 {
		t.Fatalf("the documented figures changed (502, 53, 45), update docs/development/ci.md and the PR derivation: %d %d %d", reserve, nonGroupCost, groupCost)
	}
}

// maxParallelLanes reads max-parallel from the two gated publisher fan-outs (dev publishers
// and queue head workers) so the concurrency margin is derived from the workflows.
func maxParallelLanes(t *testing.T) int {
	t.Helper()
	total := 0
	for _, file := range []string{"ci-dev-gate.yml", "ci-queue-worker.yml"} {
		raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github", "workflows", file))
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`(?m)^\s+max-parallel: (\d+)$`).FindAllStringSubmatch(string(raw), -1)
		if len(m) != 1 {
			t.Fatalf("%s must cap its publisher matrix with exactly one max-parallel, found %d", file, len(m))
		}
		n, err := strconv.Atoi(m[0][1])
		if err != nil {
			t.Fatal(err)
		}
		total += n
	}
	return total
}

// TestReserveSizingIsPinnedAndDocumented pins the sizing behind the interim exception of
// 2026-11-26 (#1598), including the two trusted list reads per admission.
// R = 502 is below the honest bound, so ungated spend can exceed it in a
// busy hour while a group is in flight and a merge group can then be dequeued and
// re-queued. Every figure is measured (M) or estimated (E); docs/development/ci.md must
// state the same numbers.
func TestReserveSizingIsPinnedAndDocumented(t *testing.T) {
	const limit = 1000
	reserve, nonGroupCost, groupCost := reserveConstants(t)
	// Backmerge pre-write reads include ancestry and both vouch checks on the typical
	// label-vouched path (list, label history and labeler permission: 3 reads each).
	// Keep one request free beyond the confirmed pass when releasing retries.
	const devPassCost = 47 + 3 + 2
	if nonGroupCost != devPassCost+1 {
		t.Fatal("retry budget must cover a confirmed backmerge plus one request")
	}
	margin := maxParallelLanes(t) * devPassCost // E: lanes past the check at once, capped by max-parallel
	const (
		discovery   = 102 // M: 34 event discovers x 3 reads, incident hour 2026-11-23 21:00-22:00 UTC
		retryFirst  = 75  // M: 75 executed retry runs x at least one jobs listing
		requested   = 36  // M: requested passes of two groups, 2 x about 18 (fixtures)
		waitSweeps  = 62  // E: lower bound, 2 sweeps an hour x 31 (6 run listings + 25 jobs listings)
		inRepoOther = 60  // E: about 55 ungated in-repo runs an hour x at least 1 call
		// E: the dev-revoke first pass (pr-gate --dev-revoke): the repository, the open PR list and the dev tip
		// cost 3 once, plus one create per head. 7 gate-dev push runs in the busiest hour of
		// the last 100, 7 open dev PRs on 2026-11-26. Never deferred by the reserve, so it is ungated.
		revokeEvents = 7
		revokeFixed  = 3
		revokeHeads  = 7
		// M: one pass per hour, spent ungated at the final attempt, whose confirmation listing never
		// catches up. Counted on the dev fixture by TestDevAttempt3UnconfirmedPassCostIsPinnedForTheSizing:
		// 96 for the plain pass, 1 for ancestry and 23 for all policy files.
		attempt3 = 120
	)
	revoke := revokeEvents * (revokeFixed + revokeHeads)
	groups := 2 * 3 * groupCost // M: two overlapping groups, three attempts each, a label-vouched member (45 reads)
	measured := discovery + retryFirst + groups + requested + margin
	honest := measured + waitSweeps + attempt3 + inRepoOther + revoke
	if measured != 691 || revoke != 70 || attempt3 != 120 || honest != 1003 {
		t.Fatalf("sizing changed: measured %d (want 691), honest lower bound %d (want 1003: 691 plus 62, 120 (attempt-3 bypass of a backmerge pass with a lagging confirmation whose PR changes all 11 devPolicyPaths files), 60 and the 70 of the revocation first pass)", measured, honest)
	}
	if reserve >= honest {
		t.Fatalf("R=%d now covers the honest bound %d: drop the interim exception from the PR body and docs", reserve, honest)
	}
	gatedBound := limit - (reserve + nonGroupCost) + margin
	worst := gatedBound + (honest - margin)
	if gatedBound != 653 || worst != 1448 {
		t.Fatalf("pinned figures changed: gated bound %d (want 653), worst %d (want 1448)", gatedBound, worst)
	}
	// Derived, not measured: main's attempt-3 pass has one read fewer, the base supply-chain input list that only the dev check pays.
	const baseListRead = 1
	mainWorst := gatedBound + (honest - baseListRead - margin)
	if mainWorst != 1447 {
		t.Fatalf("main's derived worst case %d (want 1447)", mainWorst)
	}
	// Retarget feedback callbacks and the unvouch dispatch (2026-12-18). The passes are gated
	// (held back by the reserve), so only their ungated reads raise the bound. E: 8 retarget
	// runs an hour (the busiest hour of 14 days counted 4 label or rename events on PRs, doubled
	// for body edits the events feed lacks). Both gates drop the completed callback of a run
	// that concluded skipped, so every run pays its requested callback and only a run that did
	// something (a base retarget; 1 of the 8, against 6 of the last 100
	// hosted runs) also pays its completed one. 3 discovery + 1 setup reads per callback;
	// 1 unvouch dispatch an hour (1 write + 3 discovery reads).
	// A successful automatic rerun dispatches the targeted pass (ci-auto-retry.yml): dev's gate is 1 write
	// + 3 discovery reads, as the unvouch dispatch; main's worker is 1 write + at most 2 jobs reads (3, priced at 4). 6 reruns an hour. Owner-accepted 2026-12-19 for
	// prompt admission after an automatic rerun (#2028). The dispatches run through one repository-wide
	// queue (the admit job of ci-auto-retry.yml), which spaces the dispatched passes but does not
	// serialize them; the hourly price covers each pass either way. Retarget feedback runs are not rerun by
	// auto-retry (their callbacks would be unpriced), so only ci-feedback and ci-advisory runs count here.
	const autoAdmission = 6 * (1 + 3)
	const (
		retargetRuns      = 8
		retargetActive    = 1 // runs an hour that did not conclude skipped
		callbackUngated   = 3 + 1
		unvouchDispatches = 1
		unvouchRequests   = 1 + 3
		ceiling           = 1512 // owner-accepted 2026-12-19 for prompt admission after an automatic rerun (#2028); 1,488 on 2026-12-18, 1,470 before the retarget callbacks, 2026-12-17
	)
	callbackSpend := (retargetRuns+retargetActive)*callbackUngated + unvouchDispatches*unvouchRequests
	withCallbacks := honest + callbackSpend
	devWithCallbacks := gatedBound + (withCallbacks - margin)
	mainWithCallbacks := gatedBound + (withCallbacks - baseListRead - margin)
	if callbackSpend != 40 || withCallbacks != 1043 || devWithCallbacks != 1488 || mainWithCallbacks != 1487 {
		t.Fatalf("retarget callback pricing changed: spend %d (want 40), honest %d (want 1043), dev %d (want 1488), main %d (want 1487)", callbackSpend, withCallbacks, devWithCallbacks, mainWithCallbacks)
	}
	if devWithCallbacks+autoAdmission != ceiling {
		t.Fatalf("dev %d differs from the accepted interim ceiling %d: the owner must accept the new figure and docs/development/ci.md must follow", devWithCallbacks+autoAdmission, ceiling)
	}
	// Opt-in auto-retry (ci-auto-retry.yml, ci-auto-requeue.yml). Its own reads are gated: each job
	// reads rate_limit first and defers below the reserve, so they sit inside the gated bound. The
	// rerun it starts makes attempt 2 or 3 of ci-feedback, whose in_progress and completed callbacks
	// both gates drop before any read (workflow_run.triggering_actor is github-actions[bot], attempt > 1,
	// path ci-feedback.yml); the admission that follows a successful rerun is priced as autoAdmission
	// above. So a rerun costs the gates 0 ungated reads in the callbacks, whatever the rerun rate, and
	// the total must stay at the accepted ceiling.
	const (
		autoRerunsPerHour      = 6
		autoCallbacksPerRerun  = 2 // in_progress and completed
		autoUngatedPerCallback = 0 // both gates skip the callback in their job's `if` condition, before any step reads
	)
	autoSpend := autoRerunsPerHour * autoCallbacksPerRerun * autoUngatedPerCallback
	devWithAutoRetry := devWithCallbacks + autoSpend
	mainWithAutoRetry := mainWithCallbacks + autoSpend
	devWithAutoRetry += autoAdmission
	mainWithAutoRetry += autoAdmission
	if autoSpend != 0 || autoAdmission != 24 || devWithAutoRetry != 1512 || mainWithAutoRetry != 1511 {
		t.Fatalf("auto-retry pricing changed: callback spend %d (want 0), admission dispatches %d (want 24), dev %d (want 1512), main %d (want 1511)", autoSpend, autoAdmission, devWithAutoRetry, mainWithAutoRetry)
	}
	if devWithAutoRetry > ceiling {
		t.Fatalf("dev with auto-retry %d exceeds the accepted interim ceiling %d", devWithAutoRetry, ceiling)
	}
	callbackIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "pr-gate", "queue_retarget_callback_cost_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"retargetQueueRequestedReads": 33, "retargetQueueSkippedReads": 40, "retargetQueueLaneReads": 38, "retargetDevRequestedReads": 40, "retargetDevSkippedReads": 51, "retargetDevLaneReads": 49} {
		if !regexp.MustCompile(`(?m)^\s*` + name + `\s+= ` + strconv.Itoa(want) + `$`).Match(callbackIn) {
			t.Fatalf("the callback pass cost %s pinned here (%d) must be the one scripts/ci/pr-gate/queue_retarget_callback_cost_test.go counts", name, want)
		}
	}
	measuredIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "pr-gate", "dev_revoke_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s*attempt3WorstPassRequests\s+= 119$`).Match(measuredIn) {
		t.Fatal("the attempt-3 cost pinned here must be the one scripts/ci/pr-gate/dev_revoke_test.go counts")
	}
	overlapIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "pr-gate", "queue_overlap_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(overlapIn), "if total != 49 {") {
		t.Fatal("the dev admission read count in scripts/ci/pr-gate/queue_overlap_test.go changed, recheck the margin")
	}
	groupReadsIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "pr-gate", "queue_feedback_reads_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s*groupPassLabelReads\s+= ` + strconv.Itoa(groupCost) + `$`).Match(groupReadsIn) {
		t.Fatalf("group_cost %d must equal the label-vouched group pass scripts/ci/pr-gate/queue_feedback_reads_test.go counts", groupCost)
	}
	backmergeIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "pr-gate", "dev_backmerge_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s*attempt3BackmergeWorstPassRequests\s+= 120$`).Match(backmergeIn) || !regexp.MustCompile(`(?m)^\s*backmergePassReads\s+= 50$`).Match(backmergeIn) {
		t.Fatal("the backmerge pass cost pinned here must be the one scripts/ci/pr-gate/dev_backmerge_test.go counts")
	}
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), "docs", "development", "ci.md"))
	if err != nil {
		t.Fatal(err)
	}
	// The figures must sit in the exception's own section: elsewhere in the file they would satisfy the pin by accident.
	const heading = "#### Interim exception to the delay-only rule (2026-11-26, ends when #1598 lands)"
	_, section, found := strings.Cut(string(raw), heading)
	if !found {
		t.Fatalf("docs/development/ci.md must state the interim exception sizing: missing %q", heading)
	}
	if end := regexp.MustCompile(`\n#{1,5} `).FindStringIndex(section); end != nil {
		section = section[:end[0]]
	}
	for _, want := range []string{"https://github.com/Hikyo-Org/Hikyo/issues/1598", "R = 502", "691", "1003", "dequeued and re-queued", "105 at k = 4 (`ci.yml`, `ci-dev.yml`, `ci-job-registry.json`, `plan-merge-group.sh`), 119 at k = 11", "Backmerge path (1 ancestry read more): 97, 100, 106 and 120", "The worst, 120 (115 reads, 5 writes), is the figure the sizing pins", "k = 4 measures 106 on the backmerge path (105 on the plain pass), k = 11 measures 120 (119)", "the true dev worst case is 1,448/h (44.8%), 18 above the ~1,430/h interim ceiling", "one shared per-pass contents memo", "a conservative upper bound, not observed on the real list", "accepted this figure on 2026-11-26", "the owner accepted it on 2026-11-27 as an interim exception, ceiling ~1,430/h; follow-up #1612 reads each feedback workflow definition once per process", "above that 1,420 ceiling", "dev-revoke", "(main: 653 + 794 = about 1,447, 44.7%, an upper bound that includes dev-only reads, derived, not measured)", "Main's figure is an upper bound that includes dev-only reads", "a measured main figure is in #1738's scope", "With " + strconv.Itoa(gatedBound) + " allowed to gated work"} {
		if !strings.Contains(section, want) {
			t.Fatalf("the interim exception section of docs/development/ci.md must state the sizing: missing %q", want)
		}
	}
	for _, want := range []string{"Retarget feedback callbacks (2026-12-18).", "33 on `requested`, 40 on a completed skipped run", "gate-dev 40, 51 (avoided) and 49", "40 on dev and 33 on main, where it cost 91 and 73", "Assumed event rate, an estimate: 8 retarget runs an hour", "36 `labeled` and 7 `renamed` events", "1003 + 36 + 4 = 1043", "653 + (1043 - 208) = 1,488/h (48.8%)", "main's derived figure is about 1,487/h", "the owner accepted 1,488/h dev (about 1,487/h main) as the interim ceiling on 2026-12-18", "within the owner-accepted interim ceiling of 1,488/h"} {
		if strings.Count(section, want) != 1 {
			t.Fatalf("the interim exception section of docs/development/ci.md must state the retarget callback pricing once: %q", want)
		}
	}
	for _, want := range []string{"Opt-in auto-retry callbacks (2026-12-19).", "Both gates skip these callbacks before any read", "6 reruns an hour x 2 callbacks x 0 ungated reads = 0", "1488 + 24 = 1,512/h dev and 1487 + 24 = 1,511/h main", "accepted 1,512/h dev (about 1,511/h main) as the interim ceiling on 2026-12-19 for prompt admission after an automatic rerun (#2028)", "`ci-dev-gate.yml` with `pr_number` for a dev PR, and for a main PR `ci-queue-worker.yml` directly"} {
		if strings.Count(section, want) != 1 {
			t.Fatalf("the interim exception section of docs/development/ci.md must state the auto-retry pricing once: %q", want)
		}
	}
	// Whole sentences for the current figures, each exactly once: a bare number would match anywhere in the section.
	for _, once := range []string{
		"worst case at the lower bound is 653 + (1003 - 208) = 1,448 requests, 44.8% over the window",
		"the true dev worst case is 1,448/h (44.8%), 18 above the ~1,430/h interim ceiling",
		"(main: 653 + 794 = about 1,447, 44.7%, an upper bound that includes dev-only reads, derived, not measured)",
		"within the owner-accepted interim ceiling of 1,470/h",
		"(≤99 files, because a page of exactly 100 makes `pullFiles` read a second one)",
		"Pagination adds 29 requests per pass for a list of up to 30 pages, so the bound is about 1,477/h (653 + (1003 + 29 - 208), 47.7% over the window)",
		"149 at 2,901 to 2,999 files, while at exactly 3,000 files all 30 pages are full, the list is incomplete and the pass refuses",
		"each gated lane pays 2k+1 more per attempt when k policy files change (k ≤ 11), up to +23 per lane, so the bound is about 1,569/h (1,477 + 4 x 23 = 1,569, 56.9% over the window)",
		"Not priced: gated-lane pagination, +29 requests per lane, which could reach about 1,685/h (1,569 + 4 x 29 = 1,685, 68.5% over the window) and is in #1738's scope",
		"The 2026-12-08 acceptance covered the previous figures. The revised estimates need owner review under #1738",
		"The pass costs base + 2k, k <= 11 (`len(devPolicyPaths)`): `devPolicyRefusal` reads every changed `devPolicyPaths` file at main and at head (2 requests per file)",
	} {
		if n := strings.Count(section, once); n != 1 {
			t.Fatalf("the interim exception section of docs/development/ci.md must state %q exactly once, found %d", once, n)
		}
	}
}
