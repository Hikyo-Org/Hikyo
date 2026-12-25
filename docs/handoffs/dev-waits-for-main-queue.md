# Handoff: dev runs wait for main's merge queue

Part of #1989. Owner decision on 2026-12-25: "start on dev steps aside", after ruling out paid runners.

## Result

A full `ci-dev` or `ci-dev-race` run now waits in its first job while main's merge queue is
testing an entry. The rules, the signal and the way to skip the wait are in
[the CI guide](../development/ci.md#dev-runs-wait-for-mains-queue). The step is
`Let main's merge queue go first` in `.github/workflows/ci.yml`;
`TestDevRunLetsMainQueueGoFirst` runs its script.

## Evidence before the change

- 12 queue runs on 2026-12-24 and 2026-12-25 lasted over ten minutes, and 10 of them overlapped a dev
  run. The two that did not took 30 and 32 minutes (the second one failed). The seven where dev runs
  held three or more runners on average took 41 to 51.
- From 2026-12-20 to 2026-12-25, about two thirds of the shared minutes came from dev runs that
  started during a queue run. Those are what this change can remove. The rest came from dev runs
  that were already running.
- The queue branch matches the run. #2166: branch 06:04:01 to 06:47:53 UTC, run 06:04:03 to 06:46:41.
  #2131, #2250 and #2239 show the same gaps.

## Expected effect

The owner was told that queue runs drop from about 42 to 31 minutes whenever the two overlap. That
holds only when the dev run has not started yet, so expect less on average.

The replay uses the 30 queue runs and 93 dev pushes of 2026-12-20 to 2026-12-25. Its run times (queue
35 minutes alone and 48 beside a dev run, dev 32 and 45) were chosen to come close to what happened.

| Minutes | Observed | Replayed, today | Replayed, with the wait |
|---|---|---|---|
| Queue run, median | 43 | 45 | 35 |
| Queue run, p90 | 57 | 48 | 45 |
| Shared by a queue and a dev run, total | 871 | 797 | 346 |
| Dev push to the result of its own run, median | 39 | 39 | 44 |
| Dev push to the result of its own run, p90 | 64 | 61 | 71 |
| Any dev push to the first result that covers it, median | 46 | 45 | 51 |
| Any dev push to the first result that covers it, p90 | 84 | 69 | 88 |

So queue runs should get about 10 minutes shorter in the median and 4 on average. Dev results come
about 5 minutes later in the median and 20 at the p90. A single push can lose more: 49 minutes in the
replay, and more than 20 for about one push in six. This is a model. It misses the slowest real runs.

## Options not taken

- **Cancel a running dev run and rerun it.** In the replay the average queue run gains 3 more
  minutes and the p90 falls from 45 to 35, but the p90 of any dev push to a covering result rises
  from 88 to 106 minutes or more. It needs `actions: write`, a rerun always runs the full graph, a
  rerun of an older commit can replace the pending run of a newer one, and a lost rerun leaves dev
  without proof without anyone being told.
- **A shared concurrency group.** A pending dev job could replace a pending merge group.
- **Wait until the queue has been quiet for 2 to 5 minutes.** Slower dev results and no gain.
- **A separate waiting job.** Source proof refuses a job it does not know, so older and newer runs
  would need two inventories.

## Rollout

1. `ci.yml` must be identical on main and dev for source proof. Until the automatic back-merge has
   landed and its `ci-dev` run is green, `nightly-promote` (22:17 UTC, often hours later) refuses dev.
   Merge at least three hours before it, or dispatch `nightly-promote` after the green run.
2. The first dev run with the step is the one of that back-merge. Read the step's log there.

## After it lands

Look at ten queue runs. For each, compare its duration with the dev runs beside it, and read the
step's log in those dev runs. Remove the step if queue runs next to a push did not get shorter.
