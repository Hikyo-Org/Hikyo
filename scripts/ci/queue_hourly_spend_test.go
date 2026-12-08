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
	return reserve, nonGroupCost, groupCost
}

func TestReserveConstantsAgreeAcrossGoAndShell(t *testing.T) {
	reserve, nonGroupCost, groupCost := reserveConstants(t)
	if reserve != 480 || nonGroupCost != 42 || groupCost != 41 {
		t.Fatalf("the documented figures changed (480, 42, 41), update docs/development/ci.md and the PR derivation: %d %d %d", reserve, nonGroupCost, groupCost)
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
// 2026-11-26 (#1598). The pinned worst case on dev is 1,430 requests an hour (43.0% over
// the window, above the 25% of Q2; main's is about 1,406, 40.6%, derived, not measured), 5 more than the 1,425 the owner accepted: a
// skipped supply-chain fixtures job reads the base input list, and a pass whose PR edits ci.yml reads it 4 more times
// (owner-accepted 2026-12-08 at the ~1,430 ceiling with 0 headroom; #1738 restores headroom). Marc accepted 1,396 (39.6%) for the #1598 interim; on 2026-11-26
// the coordinator accepted figures up to a ceiling of about 1,420 an hour (42%), and on 2026-11-27 the owner accepted
// dev's figure as an interim exception with a ceiling of about 1,430 an hour. The exception ends when #1598 lands.
// R = 480 is below the honest bound, so ungated spend can exceed it in a
// busy hour while a group is in flight and a merge group can then be dequeued and
// re-queued. Every figure is measured (M) or estimated (E); docs/development/ci.md must
// state the same numbers.
func TestReserveSizingIsPinnedAndDocumented(t *testing.T) {
	const limit = 1000
	reserve, nonGroupCost, groupCost := reserveConstants(t)
	// E: a dev pass that creates its record lists the head's checks again after its success write
	// (suite-aware listing, 3 reads), so a dev pass costs the gate's 42 plus 3. It runs inside the pass,
	// after enforceReserve, so it is gated spend and belongs in the margin, not in the ungated rows.
	const postWriteReads = 3
	// E: the one ancestry read (compare main...head) of the backmerge exception in devPublisherContract,
	// spent only where dev's copy of the publisher differs from main's. A pass that takes it costs 42 + 3 + 1.
	const backmergeReads = 1
	// E: dev lists a second feedback source (ci-feedback-retarget), 4 more reads per pass than main.
	// The owner accepted ~1,425/h (42.5%) on dev on 2026-11-27 as an interim exception, ceiling ~1,430/h;
	// the extra 4 reads per pass come from dev's retarget feedback source; follow-up #1612; removed by #1598.
	const retargetFeedbackReads = 4
	devPassCost := nonGroupCost + postWriteReads + backmergeReads + retargetFeedbackReads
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
		// 96 requests, 91 reads and 5 writes on dev (88 and 83 on main) = the pass 43 + 2 (39 + 2 on main, each including the base supply-chain list read of a skipped fixtures job), the confirmation listing 12, the
		// fail-closed POST with its fail-safe re-list and re-POST 6 + 2, and the admission-reserve
		// refusal phase (withAdmissionBudget, refuseAdmission) 30 + 1 (26 + 1 on main). The 8 extra reads are the
		// ci-feedback-retarget listings: 2 reads (run list, workflow) in each of the 4 feedback listings. It costs this on every
		// attempt; attempts 1 and 2 are gated by the reserve like any pass. A created-record
		// pass that confirms costs 45 + 2 (41 + 2 on main), within the 49 of the margin (45 on main). A pass that takes the backmerge
		// exception reads the head's ancestry once more: 97 on dev (89 on main). A pass whose PR edits ci.yml
		// (supply-chain job block unchanged) reads ci.yml 4 more times (devPolicyRefusal at main and head,
		// supplyChainRefusal at base and head): 100, and 101 on the backmerge path (about 93 on main, derived),
		// counted by the CI-edit pass tests in pr-gate; 101 is the figure pinned here.
		attempt3 = 101
	)
	revoke := revokeEvents * (revokeFixed + revokeHeads)
	groups := 2 * 3 * groupCost // M: two overlapping groups, three attempts each
	measured := discovery + retryFirst + groups + requested + margin
	honest := measured + waitSweeps + attempt3 + inRepoOther + revoke
	if measured != 659 || revoke != 70 || attempt3 != 101 || honest != 952 {
		t.Fatalf("sizing changed: measured %d (want 659), honest lower bound %d (want 952: 659 plus 62, 101 (attempt-3 bypass of a backmerge pass with a lagging confirmation whose PR edits ci.yml), 60 and the 70 of the revocation first pass)", measured, honest)
	}
	if reserve >= honest {
		t.Fatalf("R=%d now covers the honest bound %d: drop the interim exception from the PR body and docs", reserve, honest)
	}
	gatedBound := limit - (reserve + nonGroupCost) + margin
	worst := gatedBound + (honest - margin)
	if gatedBound != 678 || worst != 1430 {
		t.Fatalf("pinned figures changed: gated bound %d (want 678), worst %d (want 1430)", gatedBound, worst)
	}
	measuredIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "pr-gate", "dev_revoke_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`\battempt3PassRequests\s+= 100\n`).Match(measuredIn) {
		t.Fatal("the attempt-3 cost pinned here must be the one scripts/ci/pr-gate/dev_revoke_test.go counts")
	}
	overlapIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "pr-gate", "queue_overlap_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	// Main's dev admission spends 41 reads; dev's is 41 plus the retarget feedback reads per pass.
	if !strings.Contains(string(overlapIn), fmt.Sprintf("if total != %d {", 41+retargetFeedbackReads)) {
		t.Fatalf("retargetFeedbackReads = %d must match the dev admission read count in scripts/ci/pr-gate/queue_overlap_test.go (41 on main plus these)", retargetFeedbackReads)
	}
	backmergeIn, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "ci", "pr-gate", "dev_backmerge_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`\battempt3BackmergePassRequests\s+= 101\n`).Match(backmergeIn) || !regexp.MustCompile(`\bbackmergePassReads\s+= 46\n`).Match(backmergeIn) {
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
	if end := regexp.MustCompile(`\n#{1,4} `).FindStringIndex(section); end != nil {
		section = section[:end[0]]
	}
	for _, want := range []string{"https://github.com/Hikyo-Org/Hikyo/issues/1598", "R = 480", "659", "952", "dequeued and re-queued", "1,430", "43.0%", "#1738", "accepted this figure on 2026-11-26", "the owner accepted it on 2026-11-27 as an interim exception, ceiling ~1,430/h; the extra 4 reads per pass come from dev's retarget feedback source; follow-up #1612; removed by #1598", "Dev's ~1,425/h (42.5%) exceeds that 1,420 ceiling", "dev-revoke", "With " + strconv.Itoa(gatedBound) + " allowed to gated work"} {
		if !strings.Contains(section, want) {
			t.Fatalf("the interim exception section of docs/development/ci.md must state the sizing: missing %q", want)
		}
	}
}
