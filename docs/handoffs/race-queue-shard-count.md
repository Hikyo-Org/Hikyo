# Merge-queue race shard count: evaluated and dropped (2026-12-22)

Proposal: give merge groups their own race shard count (12 instead of 19) with
queue-mode planner weights, and keep 19 shards for the full race runs (`ci-main`,
`ci-dev-race`). The overnight manager dropped it on 2026-12-22. Don't redo it
unless the inputs below change.

## Measurements

Source: queue run 50968619745 (trusted-merge-ci, main 18e7c404c plus #2067, the
first run with the plain-pass cache restore), compared with 50961455539.

- The run is limited by runner capacity. The 19 race, 7 isolation and 7 fuzz shard
  jobs were created at the same moment, 14 s before the 8 web jobs. The web jobs
  are the critical path at 12 to 13 minutes each, and they waited about 17 minutes
  for a runner. Race shards waited up to 930 s. The run itself peaked at 19 Ubuntu
  jobs, and other workflows held the rest of the org's runners. Wall time therefore
  tracks total runner-seconds divided by capacity.
- Ubuntu runner-seconds: 26,446 in total. Race shards 7,676 (19 jobs), web 5,340
  (8), isolation 5,261 (7), k8s-e2e 2,162 (3), release-snapshot 1,344. Setup and
  teardown across all 64 jobs: 2,036.
- Queue-mode race work: about 4,970 s under race plus 1,056 s for the plain SQLite
  pass. Each race shard job also costs about 87 s of fixed overhead (setup, two
  PostgreSQL starts, cache restores).

## Why it was dropped

- Twelve balanced shards save about 7 x 87 = 610 runner-seconds per queue run,
  which is 2.3% of the run.
- A capacity-limited replay of runs 50968619745 and 50961455539 with caps of 16 to
  20 runners puts the wall-time change between +35 and -100 s, which is within
  run-to-run variance. Ten shards were no better.
- The cost: a second pair of weight tables (about 600 lines) regenerated from
  merge-group runs, a new trusted-planner capability with a bootstrap fallback
  (the PR's own queue run uses the base planner), and source proof,
  `scripts/ci/qualification/plans.go`, the trusted-script pin and
  `testdata/analysis-shards-step-all.sh` all accepting two shard counts.
- Correction: an earlier estimate said 12 shards would add about 2 minutes of
  wall time. That assumed unlimited runners and is wrong. Under the real capacity
  limit, the change neither helps nor hurts wall time measurably.

## Also checked: the PostgreSQL 17 refusal fixture in race shards

- Only `TestOpenPostgresRefusesOldServer` (internal/store),
  `TestLockRefusesOldPostgres` (internal/store/upgrade) and
  `TestRunRefusesOldPostgresWithoutWriting` (internal/store/migrate) read
  `HIKYO_TEST_POSTGRES_OLD_DSN`, and all three fail under CI without it. In run
  50968619745 they ran in race shards 0 and 16; `test_core` runs them too.
- The step takes 5 to 10 s per shard, about 140 s per queue run. Starting it only
  in the shards that need it saves at most about 120 runner-seconds (0.45%), and
  doing that without planner changes means matching test names in the plan
  filters. It is not worth doing for now. The PostgreSQL 18 datastore start
  (`start-ci-postgres.sh`, about 20 s) serves every Postgres test and stays.

## Possible follow-ups

- Total runner-seconds are the lever for queue wall time. The largest groups are
  listed above. Per-job setup and teardown (2,036 s over 64 jobs) is one candidate;
  nobody has checked yet whether any of it can safely be cut.
