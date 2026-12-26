package ci_test

import (
	"fmt"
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
	if reserve != 502 || nonGroupCost != 45 || groupCost != 34 {
		t.Fatalf("the documented figures changed (502, 45, 34), update docs/development/ci.md and the PR derivation: %d %d %d", reserve, nonGroupCost, groupCost)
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
	// label-vouched path (list, label history and collaborators: one GraphQL read each).
	// Keep one request free beyond the confirmed pass when releasing retries.
	const devPassCost = 39 + 3 + 2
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
		// 86 for the plain pass, 1 for ancestry and 2 for all policy files (one batched read, ci.yml at the base).
		attempt3 = 89
	)
	revoke := revokeEvents * (revokeFixed + revokeHeads)
	groups := 2 * 3 * groupCost // M: two overlapping groups, three attempts each, a label-vouched member (31 reads, 1 more when main moved, 2 writes)
	measured := discovery + retryFirst + groups + requested + margin
	honest := measured + waitSweeps + attempt3 + inRepoOther + revoke
	if measured != 593 || revoke != 70 || attempt3 != 89 || honest != 874 {
		t.Fatalf("sizing changed: measured %d (want 593), honest lower bound %d (want 874: 593 plus 62, 89 (attempt-3 bypass of a backmerge pass with a lagging confirmation whose PR changes all 11 devPolicyPaths files), 60 and the 70 of the revocation first pass)", measured, honest)
	}
	if reserve >= honest {
		t.Fatalf("R=%d now covers the honest bound %d: drop the interim exception from the PR body and docs", reserve, honest)
	}
	gatedBound := limit - (reserve + nonGroupCost) + margin
	worst := gatedBound + (honest - margin)
	if gatedBound != 629 || worst != 1327 {
		t.Fatalf("pinned figures changed: gated bound %d (want 629), worst %d (want 1327)", gatedBound, worst)
	}
	// Derived, not measured: main's attempt-3 pass has one read fewer, the base supply-chain input list that only the dev check pays.
	const baseListRead = 1
	mainWorst := gatedBound + (honest - baseListRead - margin)
	if mainWorst != 1326 {
		t.Fatalf("main's derived worst case %d (want 1326)", mainWorst)
	}
	// Retarget feedback callbacks and the unvouch dispatch (2026-12-18). The passes are gated
	// (held back by the reserve), so only their ungated reads raise the bound. E: 8 retarget
	// runs an hour (the busiest hour of 14 days counted 4 label or rename events on PRs, doubled
	// for body edits the events feed lacks). Both gates drop the completed callback of a run
	// that concluded skipped, so every run pays its requested callback and only a run that did
	// something (a base retarget; 1 of the 8, against 6 of the last 100
	// hosted runs) also pays its completed one. 3 discovery + 1 setup reads per callback;
	// 1 unvouch dispatch an hour (1 write + 3 discovery reads).
	const (
		retargetRuns      = 8
		retargetActive    = 1 // runs an hour that did not conclude skipped
		callbackUngated   = 3 + 1
		unvouchDispatches = 1
		unvouchRequests   = 1 + 3
		ceiling           = 1488 // owner-accepted interim ceiling, 2026-12-18 (1,470 before the retarget callbacks, 2026-12-17)
	)
	callbackSpend := (retargetRuns+retargetActive)*callbackUngated + unvouchDispatches*unvouchRequests
	withCallbacks := honest + callbackSpend
	devWithCallbacks := gatedBound + (withCallbacks - margin)
	mainWithCallbacks := gatedBound + (withCallbacks - baseListRead - margin)
	if callbackSpend != 40 || withCallbacks != 914 || devWithCallbacks != 1367 || mainWithCallbacks != 1366 {
		t.Fatalf("retarget callback pricing changed: spend %d (want 40), honest %d (want 914), dev %d (want 1367), main %d (want 1366)", callbackSpend, withCallbacks, devWithCallbacks, mainWithCallbacks)
	}
	if devWithCallbacks > ceiling {
		t.Fatalf("dev %d exceeds the accepted interim ceiling %d: the owner must accept the new figure and docs/development/ci.md must follow", devWithCallbacks, ceiling)
	}
	// Opt-in auto-retry. E: 6 reruns an hour, each with an in_progress and a completed callback of 3 ungated
	// reads (2 in gate-dev, 1 in gate-queue). Since 2026-12-22 two figures above count 12 too many: each of the 9
	// retarget callbacks costs 3, not callbackUngated, and the 3 PR events (M: pushes, two publisher jobs each)
	// among the 34 discoveries cost 2, not 3.
	const autoRetry = 6*2*3 - (retargetRuns+retargetActive)*(callbackUngated-3) - 3*(3-2)
	devWithRetry, mainWithRetry := devWithCallbacks+autoRetry, mainWithCallbacks+autoRetry
	if devWithRetry != 1391 || mainWithRetry != 1390 {
		t.Fatalf("auto-retry pricing changed: dev %d (want 1391), main %d (want 1390)", devWithRetry, mainWithRetry)
	}
	if devWithRetry > ceiling {
		t.Fatalf("dev %d with auto-retry exceeds the accepted interim ceiling %d: the owner must accept the new figure and docs/development/ci.md must follow", devWithRetry, ceiling)
	}
	// Cut 8 (docs/adr/ci-coverage-cuts.md), on main only: two narrowed groups with three attempts, each
	// planned twice, and a nightly's one release proof of the longest chain, ending at a narrowed promotion.
	const (
		narrowedGroups   = 2 * 3 * 2 * narrowedPlanReads
		longestProof     = 181 + (103 - 65) // TestReleaseProofReadsArePinned, TestNarrowedRaceOnANarrowedPromotion
		narrowedAccepted = 1681             // owner, 2026-12-26, with auto-retry (1,657 before it, 2026-12-25); the ceiling above still holds without cut 8
	)
	if worst := mainWithRetry + narrowedGroups + longestProof; worst > narrowedAccepted {
		t.Fatalf("main's worst hour with narrowed race runs is %d, over the accepted %d: the owner must accept the new figure and docs/development/ci.md must follow", worst, narrowedAccepted)
	}
	proofIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "source-proof", "main_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Authority: testSource}, 65},", "Authority: testSource}, 181},", "if reads != 103 {",
		"Authority: testSource}, 73},", `macOS(), options{Mode: "macos", Commit: testSource}, 28},`, `macOS(501), options{Mode: "macos", Commit: testSource}, 34},`, `retried(macOS(501)), options{Mode: "macos", Commit: testSource}, 46},`} {
		if strings.Count(string(proofIn), want) != 1 {
			t.Fatalf("the proof reads pinned here must be the ones scripts/ci/source-proof/main_test.go counts: %q", want)
		}
	}
	callbackIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "pr-gate", "queue_retarget_callback_cost_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"retargetQueueRequestedReads": 29, "retargetQueueSkippedReads": 34, "retargetQueueLaneReads": 32, "retargetDevRequestedReads": 34, "retargetDevSkippedReads": 43, "retargetDevLaneReads": 41} {
		if !regexp.MustCompile(`(?m)^\s*` + name + `\s+= ` + strconv.Itoa(want) + `$`).Match(callbackIn) {
			t.Fatalf("the callback pass cost %s pinned here (%d) must be the one scripts/ci/pr-gate/queue_retarget_callback_cost_test.go counts", name, want)
		}
	}
	measuredIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "pr-gate", "dev_revoke_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s*attempt3WorstPassRequests\s+= 88$`).Match(measuredIn) {
		t.Fatal("the attempt-3 cost pinned here must be the one scripts/ci/pr-gate/dev_revoke_test.go counts")
	}
	overlapIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "pr-gate", "queue_overlap_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(overlapIn), "if total != 41 {") {
		t.Fatal("the dev admission read count in scripts/ci/pr-gate/queue_overlap_test.go changed, recheck the margin")
	}
	groupReadsIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "pr-gate", "queue_feedback_reads_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	groupPass := 0
	for _, name := range []string{"groupPassReads", "groupPassMovedReads", "groupPassWrites"} {
		m := regexp.MustCompile(`(?m)^\s*` + name + `\s+= (\d+)$`).FindSubmatch(groupReadsIn)
		if m == nil {
			t.Fatalf("scripts/ci/pr-gate/queue_feedback_reads_test.go must pin %s", name)
		}
		n, err := strconv.Atoi(string(m[1]))
		if err != nil {
			t.Fatal(err)
		}
		groupPass += n
	}
	if groupCost != groupPass {
		t.Fatalf("group_cost %d must equal the %d reads and writes of the dearest group pass scripts/ci/pr-gate/queue_feedback_reads_test.go counts", groupCost, groupPass)
	}
	backmergeIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "pr-gate", "dev_backmerge_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s*attempt3BackmergeWorstPassRequests\s+= 89$`).Match(backmergeIn) || !regexp.MustCompile(`(?m)^\s*backmergePassReads\s+= 42$`).Match(backmergeIn) {
		t.Fatal("the backmerge pass cost pinned here must be the one scripts/ci/pr-gate/dev_backmerge_test.go counts")
	}
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), "docs", "development", "ci.md"))
	if err != nil {
		t.Fatal(err)
	}
	// A stable release never follows a chain. Each gate below makes a main and a macOS proof, the last one only a main proof.
	releaseIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for proof, want := range map[string]int{"scripts/release/require-green-main.sh": 1, "scripts/release/require-signed-tag.sh": 2, "scripts/ci/source-proof": 1} {
		if got := strings.Count(string(releaseIn), proof); got != want {
			t.Fatalf("release.yml names %s %d times, want %d: recount the proofs of a stable release here and in docs/development/ci.md", proof, got, want)
		}
	}
	full := mainWithRetry + narrowedGroups + 181
	if want := fmt.Sprintf("| 5, the most | %d,%03d | %d,%03d |", full/1000, full%1000, (full+38)/1000, (full+38)%1000); !strings.Contains(string(raw), want) {
		t.Fatalf("docs/development/ci.md must state the worst hour with narrowed race runs: missing %q", want)
	}
	for _, macOSReads := range []int{28, 34, 46} {
		reads := 4*73 + 3*macOSReads
		worst := mainWithRetry + narrowedGroups + reads
		chained := worst + 4*(longestProof-73)
		if want := fmt.Sprintf("| 4 x 73 + 3 x %d = %d | %d,%03d | %d,%03d |", macOSReads, reads, worst/1000, worst%1000, chained/1000, chained%1000); !strings.Contains(string(raw), want) {
			t.Fatalf("docs/development/ci.md must state the worst hour of a stable release: missing %q", want)
		}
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
	for _, want := range []string{"https://github.com/Hikyo-Org/Hikyo/issues/1598", "R = 502", "691", "1003", "dequeued and re-queued", "backmerge path 87 and 89. The worst, 89, is the figure the sizing pins", "The worst is 84 reads and 5 writes; at most about 88 on main", "Without any policy-file reads it is 82 reads and 5 writes", "k = 4 measures 106 on the backmerge path (105 on the plain pass), k = 11 measures 120 (119)", "the true dev worst case is 1,448/h (44.8%), 18 above the ~1,430/h interim ceiling", "one shared per-pass contents memo", "a conservative upper bound, not observed on the real list", "accepted this figure on 2026-11-26", "the owner accepted it on 2026-11-27 as an interim exception, ceiling ~1,430/h; follow-up #1612 reads each feedback workflow definition once per process", "above that 1,420 ceiling", "dev-revoke", "(main: 653 + 794 = about 1,447, 44.7%, an upper bound that includes dev-only reads, derived, not measured)", "Main's figure is an upper bound that includes dev-only reads", "a measured main figure is in #1738's scope", "With " + strconv.Itoa(gatedBound) + " allowed to gated work"} {
		if !strings.Contains(section, want) {
			t.Fatalf("the interim exception section of docs/development/ci.md must state the sizing: missing %q", want)
		}
	}
	for _, want := range []string{"Retarget feedback callbacks (2026-12-18).", "29 on `requested`, 34 on a completed skipped run", "gate-dev 40, 51 (avoided) and 49", "34 on dev and 29 on main, where it cost 91 and 73", "Assumed event rate, an estimate: 8 retarget runs an hour", "36 `labeled` and 7 `renamed` events", "1003 + 36 + 4 = 1043", "653 + (1043 - 208) = 1,488/h (48.8%)", "main's derived figure is about 1,487/h", "the owner accepted 1,488/h dev (about 1,487/h main) as the interim ceiling on 2026-12-18", "within the owner-accepted interim ceiling of 1,488/h"} {
		if strings.Count(section, want) != 1 {
			t.Fatalf("the interim exception section of docs/development/ci.md must state the retarget callback pricing once: %q", want)
		}
	}
	if want := "6 x 2 x 3 = 36, less 12 counted too high above, so 24 more: 1,391/h dev and 1,390/h main"; strings.Count(section, want) != 1 {
		t.Fatalf("the interim exception section of docs/development/ci.md must state the auto-retry pricing once: %q", want)
	}
	// Whole sentences for the current figures, each exactly once: a bare number would match anywhere in the section.
	for _, once := range []string{
		"the pinned\nworst case at the lower bound is 629 + (874 - 176) = 1,327 requests, 32.7% over the window (main: 629 + 697 = about 1,326, 32.6%, derived); with the retarget callbacks below, the honest bound is 914, dev 1,367/h (36.7%) and main about 1,366/h, 121 under the owner-accepted 1,488/h ceiling",
		"Current pagination and gated-lane bound (derived): 29 more for the attempt-3 pass gives 1,396/h, 2 more in each of 4 lanes whose PR changes policy files gives 1,404/h, and gated-lane pagination, 4 x 29, gives 1,520/h, 32 above that ceiling",
		"so the pass costs base + 1 at any k >= 1 (when the batch succeeds; a failed batch falls back to one read per file, and a revision of a file over 512,000 bytes adds one REST read, though the largest is about 223 KB): plain pass 86 at k = 0, 88 at k = 1, 4 and 11",
		"gate-dev 40, 51 (avoided) and 49 (34, 43 and 41 since 2026-12-22",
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
	} {
		if n := strings.Count(section, once); n != 1 {
			t.Fatalf("the interim exception section of docs/development/ci.md must state %q exactly once, found %d", once, n)
		}
	}
}
