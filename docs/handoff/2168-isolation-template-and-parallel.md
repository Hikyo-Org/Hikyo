# Isolation tests: schema template, parallel runs and the shard count

Status on 2026-12-22: #2167 (template) and #2168 (parallel, stacked on it) are open against
`dev`. The shard count on `main` is unchanged and is the remaining step.

## Result

One hosted run, three jobs, each running every version on the same 4-vCPU runner
([run 51158223384](https://github.com/Hikyo-Org/Hikyo/actions/runs/51158223384)). All
versions reported the same 8,217 test and subtest names with the same results.

| All 1,380 tests | Original | #2167 | #2168 |
|---|---|---|---|
| Wall time | 60.1 min | 32.4 min | 19.4 min |
| CPU, tests and PostgreSQL | 3,565 s | 1,856 s | 2,465 s |
| Wall time per job, 3 shards, old weights | 24.4, 18.3, 17.4 min | 13.0, 10.5, 8.8 min | 8.0, 6.3, 5.2 min |

## Rules for new isolation tests

- `openSQLite`, `openPostgres` and `forEngines` give a copy of the shared template, at most
  one per test.
- Use `openDistinct` for a second instance and `forDistinctEngines` for a test that restores.
  `freshPostgres` gives an empty database for a first boot or a partial migration.
- `docs/development/ci.md` says which tests must call `forEnginesSequential`.

## Remaining: fewer isolation shards

A separate PR to `main` from a `hotfix/` branch, only after #2167 and #2168 have been
promoted. With the old test speed, three shards would exceed the 20-minute job limit.

1. After the `dev` merge, record the seven isolation shard times of the `ci-dev` run and
   compare them with run 51133016986, the last one at the old speed (10 to 18.5 minutes per job).
2. Fix how the planner models parallel tests before regenerating `isolationTestSeconds`.
   `isolation-weights` adds up each test's elapsed time, and tests that overlap each count in
   full: the parallel logs add up to 3,039 s for 1,164 s of wall time. With those weights the
   660 s budget (`isolationShardBudgetSeconds`) would demand five shards.
3. Choose the lowest count whose longest shard stays within 660 s and clearly below the
   longest other job (`release-snapshot` and `web`, about 16 minutes). The table above suggests
   three. Two would average about 582 s of test time before any imbalance.
4. `shard_count` in `ci.yml` also sets the number of fuzz shards. Check that they stay short.
5. Update the isolation `max-parallel` for dev, the ADR and the CI guide where they name the
   count. Leave `race_count` at 19 and do not raise the budget or the job limit.
6. Compare hosted runs before and after, including the time jobs waited for a runner. If the
   whole run is not faster, or equal with fewer jobs, keep seven and report the numbers.
7. Stop at a reviewed PR and ask Marc before queueing it.
