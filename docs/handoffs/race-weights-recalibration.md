# Race shard weights: recalibration evaluated and not done (2026-12-23)

Cut 4 of [CI coverage cuts](../adr/ci-coverage-cuts.md) left `race_count` (19) and the
planner weights in `scripts/ci/analysis-shards-go/main.go` unchanged until the new test
shape was measured. It is now measured, and recalibrating does not make the merge queue
faster. The weights, the split-suite targets (`raceTargetSeconds`) and `race_count` stay
as they are. The separate question of a smaller shard count for merge groups is covered
by `docs/handoffs/race-queue-shard-count.md` in
[PR #2131](https://github.com/Hikyo-Org/Hikyo/pull/2131), which was still open on 2026-12-23.

[PR #2195](https://github.com/Hikyo-Org/Hikyo/pull/2195), open to main on 2026-12-23, does
regenerate the weight tables, from `ci-dev-race` run 51202492474. That is required
maintenance, not a recalibration for speed: the tests added by #2069 had no weight, so
`check-race-timings` failed on that run. Weights inside `raceTargetSeconds` change, but the
set of split suites and `race_count` stay the same.

## Measurements

All runs are `trusted-merge-ci` merge groups in which all 19 race shards passed. "Step"
is the race detector step, including the plain SQLite pass.

| Run | Race cache | Step sum | Longest | Mean | `internal/upgradegate` | Last to finish |
| --- | --- | --- | --- | --- | --- | --- |
| 50968619745 | exact | 6,028 s | 587 s | 317 s | 1,571 s | web |
| 50975204822 | exact | 6,586 s | 672 s | 347 s | 1,713 s | web |
| 51057828121 | stale | 9,377 s | 762 s | 494 s | 1,784 s | race |
| 51131859089 | exact in 17 of 19 | 7,294 s | 646 s | 384 s | 1,783 s | web |
| 51175806229 | exact | 7,287 s | 727 s | 384 s | 1,910 s | web |
| 51227310432, with #2142 | exact | 6,918 s | 537 s | 364 s | 607 s | source-artifact-security, then web |

Only the last run contains #2142. It failed in isolation shard 1
(`TestPreauthenticationRefusalsAreBoundedAndSecretFree`), and 51175806229 failed because
its macOS job was cancelled. The race timings of both are complete. #2142 cut the hosted package time of `internal/upgradegate` by about 65%, and
the shards became more even as a side effect: the longest is 1.47 times the mean, against
1.54 to 1.94 before.

## Why recalibration does not pay

The run is limited by runner capacity, so its wall time follows total runner-seconds.
Better balance moves race work between shards without removing any.

Each run was replayed with its real job durations, and again with every race shard set to
the mean. That is perfect balance, although start-order effects can still make it slower
than the real plan. Change in wall time with the flat
plan (minus is faster):

| Run | 16 runners | 18 runners | 20 runners |
| --- | --- | --- | --- |
| 50968619745 | -15 s | +88 s | +34 s |
| 50975204822 | +5 s | +57 s | +5 s |
| 51057828121 | -26 s | -32 s | -159 s |
| 51131859089 | +47 s | -32 s | -11 s |
| 51175806229 | -84 s | -1 s | +51 s |
| 51227310432, with #2142 | +31 s | +70 s | +21 s |

- The sign changes between runs and caps. The same replays differ by more than 700 s
  from run to run at 18 runners.
- The one run that gains at every cap had a stale race cache, which is a separate problem
  with a better fix (below).
- The replay is a simulation, not a hosted before and after. It starts jobs in their
  observed order on a fixed number of Linux runners and leaves out the closing gate jobs.
  It ends 114 to 1,356 s earlier than the real runs did, probably because other workflows
  held runners, so only the differences are used. With 12 and 14 runners the difference is
  -85 to +46 s, again with mixed signs.

## Queue timings cannot feed the shared tables

Merge groups and the full race runs (`ci-dev-race`, `ci-main`) use the same weight tables,
but merge groups skip the SQLite tests routed through `SkipSQLiteUnderRace` under race. Other
SQLite tests still race there.

- `race-weights` on queue run 51057828121 drops those tests from the tables.
  `check-race-timings` then fails on `ci-dev-race` run 50986954856, with up to 376 s of
  untimed work in one `internal/app` invocation. The modelled longest full-run shard also
  grows, by 11% to 32% depending on the model.
- Weights taken from that full run pass the check for both runs and lower its modelled
  longest shard by 16% to 20%. This was tested only on the run the weights came from,
  and it would only help the daily run.

Regenerate from a full race run when `check-race-timings` fails, as its message says.

## The larger cost: stale caches after a dependency change

`go-race-v2` and `go-test-v2` are keyed on `go.mod` and `go.sum` (`go-test-v2` also on
`scripts/ci/go-tool-modules.txt`). After a change lands on
main, race shards restore the previous entry and recompile until the next seed.

- **Race cache.** The change in c42e2cd69 landed at 13:38 UTC on 2026-12-22, after that
  day's seed. Race steps took 9,377 s in the queue run that landed it (51057828121) and
  9,226 s in a later one (51121223305). After a
  manual `cache-seed-race` (run 51132792818) they took 7,294 s and 7,287 s, so a stale race
  cache costs about 2,000 runner-seconds per queue run.
- **Plain SQLite pass.** It uses `go-test-v2`, which only the weekly `ci-main` refreshes.
  The pass took 1,056 s and 1,156 s with an exact entry (495 tests) and 2,169 s to 2,278 s
  without (623 to 670 tests), about 1,070 s more per queue run. Most of that is compile
  time, not the extra tests. This lasts until the Sunday run. Dispatching `ci-main` for it
  is not worth a full run.

### Proposal, not approved: seed when the module files change

- **Change:** add a `push` trigger to `ci-race-cache.yml` for main, limited to `go.mod` and
  `go.sum`, and accept `push` in its five event conditions.
- **Needs approval:** `scripts/ci/race_cache_workflow_test.go` rejects any push trigger. The
  rule would have to allow exactly this branch and these paths, and the seed job's
  condition that the test pins would change with it.
- **Saving:** main had six such changes from 1 to 22 December. Seven of the 71 merge-group
  runs since 3 December started between a change and the next seed. That is at most about
  14,000 runner-seconds in three weeks: a run can start before the seed finishes, and one
  of the seven still picked up the new entry in 17 shards.
- **Cost:** close to none. The seed job takes about 5 to 7 minutes and replaces the compile of the
  next daily run.
- **Not covered:** the queue run that lands the change, and `go-test-v2`.

Until then, dispatch `cache-seed-race` by hand after a module change lands on main.

## When to look again

Redo the replay if the race shards become the last jobs to finish with an exact race
cache, or if the organization gets more concurrent runners.
