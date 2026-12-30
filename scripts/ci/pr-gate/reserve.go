package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
)

// groupReserve is the share of the shared token's hourly API window kept for the
// merge-queue group jobs (#1553). Merge CI takes 36 to 73 minutes, so at most two groups
// finish in one window, and each may run three attempts of about 45 reads (a label-vouched member): 2 x 3 x 45 =
// 270, plus the 232 requests an hour that nothing defers (event discovery, retry listings,
// other workflows): 502. Since 2026-12-22 (#1598) the pass costs 34 requests (31 reads, 1 more
// when main moved after the group was built, 2 writes), so that derivation would give 2 x 3 x 34 = 204, 66 under its 270; the owner-set reserve stays 502. That is the original derivation, which assumed
// nothing else spends; the honest bound, which exceeds 502, is the sizing table of the
// interim exception in docs/development/ci.md. Every job that does not gate a merge-queue head checks
// the free rate_limit endpoint first and defers instead of spending below it. Keep it in
// step with `reserve=502` in .github/workflows/ci-queue-retry.yml, the sweep in
// scripts/ci/discover-dev-prs.sh, and the changes job of .github/workflows/ci.yml and the rescue
// job of .github/workflows/ci-blacksmith-watchdog.yml, and scripts/ci/autoretry/reserve.go.
const groupReserve = 502

// A confirmed backmerge on the typical label-vouched path spends 39 reads through
// admission (including two live vouch checks of one GraphQL read each), 3 confirmation reads and
// 2 writes (#1598). Allow one extra request above the full pass before releasing work in the
// gate, retry workflow and dev sweep.
const nonGroupCost = 45

// heldBackByReserve reports the roles that must leave the reserve alone: dev admission,
// retirement, targeted queue admission and the admission and ambiguous head workers. A
// group job (plain --queue, --head-worker group), the group repair and the worker
// dispatch gate a merge-queue head and may spend it.
func heldBackByReserve(dev, discoverRetirement, retire, targeted bool, headWorker string) bool {
	return dev || discoverRetirement || retire || targeted || headWorker == "admission" || headWorker == "ambiguous"
}

// enforceReserve is the one decision main calls before any work starts (only the PR list
// read that routes a dev callback comes earlier): a role that
// heldBackByReserve names defers below the reserve, every other role runs.
func enforceReserve(ctx context.Context, a api, dev, discoverRetirement, retire, targeted bool, headWorker string) error {
	if !heldBackByReserve(dev, discoverRetirement, retire, targeted, headWorker) {
		return nil
	}
	return deferForGroupReserve(ctx, a)
}

// deferForGroupReserve fails a job that is not a group job when either bucket it may
// draw on (each judged by its absolute remaining, like the retry workflows) would be left
// with fewer than groupReserve requests after this job's own cost. The job writes nothing, so the
// check is left as it is; the failed Reconcile step makes ci-queue-retry.yml rerun it
// after the reset, group jobs first. A rate_limit read that fails does not block the
// job: the read is free and a broken one says nothing about the window.
func deferForGroupReserve(ctx context.Context, a api) error {
	// The retry workflow reruns nothing after the last attempt, so a deferral there would
	// leave the check with no completer. The last attempt spends instead; if the window is
	// truly spent it ends as the rate-limited final attempt, which stays pending.
	if attempt, err := strconv.Atoi(os.Getenv("GITHUB_RUN_ATTEMPT")); err == nil && attempt >= admissionMaxAttempts {
		return nil
	}
	var limits struct {
		Resources map[string]struct {
			Remaining *int `json:"remaining"`
		} `json:"resources"`
	}
	if a.read(ctx, "rate_limit", &limits) != nil {
		return nil
	}
	for _, name := range []string{"core", "graphql"} {
		if b, ok := limits.Resources[name]; ok && b.Remaining != nil && *b.Remaining-nonGroupCost < groupReserve {
			return fmt.Errorf("deferred: the %s rate limit has %d requests left, too few to leave the %d kept for merge-group jobs after this job's own %d; this job wrote nothing and is rerun after the reset", name, *b.Remaining, groupReserve, nonGroupCost)
		}
	}
	return nil
}
