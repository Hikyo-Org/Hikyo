# CI coverage cuts (2026-11-25)

Status: **owner-approved on 2026-11-25.** Cut 1 is implemented by the
`hotfix/desktop-to-nightly` pull request, cut 2 by `hotfix/drop-duplicate-nonrace-tests`,
cut 3 by `hotfix/floor-bench-off-queue`. Each lands in its own pull request. These are deliberate
reductions of what blocks dev and the merge queue. They are not fixes, and each
names the coverage given up.

Evidence: the CI speed investigation of 2026-11-25 (dev and queue timings for the
last two weeks). The figures below were measured on real runs unless marked.

## Owner decisions

All three decided on 2026-11-25.

1. **Desktop validation moves to nightly (implemented).** The `desktop` job
   leaves `ci.yml`, so it is no longer a `ci-dev` or merge-queue gate, and the
   `desktop` registry domain and plan key go with it. `nightly-desktop.yml` runs the
   same steps on macOS against the dev and main heads. A failure turns that run red and
   opens or updates one tracking issue, `ci: nightly desktop validation failing`; the
   next green night closes it. A desktop-only PR now gets an empty plan. Main's leg runs
   on Linux and covers only the boundary check until promotion brings the module to
   main. Until the main to dev backmerge let both branches drop `desktop` from the job
   registry, a shim in `ci-required` tolerated the missing job; it has since been
   removed (#1595). The nightly reported when it was dead in its own tracking issue,
   apart from the desktop one.
   - *Why:* the `macos-15` job was never acquired in 5 of 21 `ci-dev` attempts (24%).
     GitHub cancelled each after 15 to 46 minutes. Run 45653285809 needed a third
     attempt, so dev stayed red. When a runner was acquired it started within 8
     minutes. The merge queue's 17 `macos-latest` `scan-xplat` jobs had no failure.
   - *Coverage given up:* a desktop regression is found at the next nightly, not
     before a merge. The module boundary check (`check-desktop-deps.sh`) also moves
     there. Its classifier-coverage step no longer has a `desktop` domain to classify,
     so it now checks that `feedback-plan.sh` selects `desktop-compile` for every root
     package the shell compiles, and still runs nightly. Root changes that desktop imports no longer select any `ci.yml` job
     for desktop.
   - *Kept:* the `desktop-compile` fast-feedback check (Ubuntu, per PR head, only
     where `desktop/go.mod` exists) and the advisory `ci-advisory-golangci-desktop`
     lint. Neither is on the dev or queue path.
   - *Not changed:* promotion. `nightly-promote` and `nightly-release` read none of
     the nightly desktop results, so a red night does not block either. See
     [CI guide](../development/ci.md#desktop-shell-macos).

2. **Drop the duplicate non-race `internal/app` and `test_core` runs (implemented
   by `hotfix/drop-duplicate-nonrace-tests`).**
   `test_core_serial` and the non-race test step of `test_core` rerun packages that
   the race shards already cover (about 17 and 13 runner-minutes; the serial step's
   maximum was 33 minutes). *Coverage given up:* the non-race build and its timing
   signal.
   - *As implemented (2026-12-19):* only a merge group that plans race drops them:
     `test_core` skips its package pool step, and `test_core_serial` runs only its
     `lint` lane. Dev pushes have planned no race since #1999, so there these runs
     are the only package tests and stay, as do the weekly `ci-main` and other full
     runs. `internal/lint` keeps its non-race lane because the race shards exclude
     it (`raceExcluded`, golang/go#81122). The package selection fixture moved to
     its own unconditional step. Source proof accepts a queue run in either shape.
   - *Measured saving:* about 27 job-minutes per full queue run (pool step 12.9,
     `app` lane 8.1, `packaged` lane 5.7, averages over the last successful queue
     runs), and `test_core` drops from about 21 to about 8 minutes.

3. **Move floor-bench off the merge queue (implemented by
   `hotfix/floor-bench-off-queue`).** It becomes a post-merge or
   nightly check. The queue still requires benchmark smoke. *Coverage given up:* a
   floor regression is found after merge.
   - *As implemented (2026-12-19):* the registry gate `planned-off-queue` makes the
     checker require `floor-bench` wherever it is planned except in merge groups,
     where it must be skipped. No new workflow was needed for the post-merge check:
     dev pushes run it while `CI_QUEUE_FIRST` is not `true` (a main hotfix reaches
     dev through the backmerge; with `CI_QUEUE_FIRST=true`, `ci-dev` skips its
     whole validation job), and so do the weekly `ci-main` and the release
     workflow, which measures the exact tag.
     Nightly releases are no longer floor-gated per commit, and a change to
     `floor-bench.yml` or `scripts/bench/floor.sh` has no pre-merge execution.
     Source proof accepts a queue run with or without it, including the skipped
     caller record GitHub lists for the reusable workflow. A shim in `ci-required` lets a base that still
     gates it as `planned` accept only a skipped merge-group result; it switches
     itself off once the base registry carries the new gate. Follow-up: delete
     the shim and its predates-off-queue test cases once main and dev both carry
     the new gate.
   - *Measured saving:* about 12 job-minutes per full queue run (11.9-minute
     average over the last successful queue runs).

## Landing order

CI policy files must match between main and dev for source proof, so each cut lands
on main first (`hotfix/` branch) and reaches dev through the main-to-dev backmerge.
Until that backmerge merges, dev's policy bytes differ from main's and dev source
proof, and with it `nightly-promote`, cannot pass. The removal shim `ci-required`
carried for cut 1 was deleted once neither branch registered `desktop` (#1595).

## Review record

Cross-provider review: not run. This records owner decisions on measured evidence;
the implementation pull request carries its own review.
