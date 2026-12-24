# Isolation tests: schema template, parallel runs and the shard count

Status on 2026-12-24: #2167 (template), #2168 (parallel, stacked on it) and #2189 (a fix for
pods whose `/tmp` is setgid) are on `main` since promotion #2226. The shard count is the last
step: 7 to 3, in the PR that adds this line.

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

## Shard count: 7 to 3

- **Planner.** `isolation-weights` counted every test at full length, although tests that call
  `t.Parallel()` share four slots. It now charges such a test its slot time divided by four.
  Against the real test time of five green runs at seven shards (51278641220, 51470255370,
  51478616879, 51493211630 and 51493578632: 1,317 to 1,432 s), the old model gave 3,652 to
  3,987 s and the new one 1,268 to 1,376 s. The weights come from the run measured below.
- **Count.** About 497 s per shard at three. Two would need about 746 s, over the 660 s budget
  (`isolationShardBudgetSeconds`), which did not change. Neither did the job limit or `race_count`.
- **Where the time goes.** Every isolation shard spends about 170 s on setup and compile before
  its first test. That is what fewer shards save.
- **Transition.** `nightly-promote` refuses to promote while `dev` lacks a CI definition that is
  on `main`, so back-merge `main` into `dev` and wait for a complete `ci-dev` run. The source
  proof expects the shard count of the commit it runs from.

Measured on GitHub with three shards, twice
([run 51506427504](https://github.com/Hikyo-Org/Hikyo/actions/runs/51506427504)): isolation jobs
took 9.8 to 13.1 minutes (433 to 603 s of tests), fuzz jobs 2.3 to 4.8. On quiet runners
([run 51514984096](https://github.com/Hikyo-Org/Hikyo/actions/runs/51514984096)) the isolation jobs
took 7.9 to 8.8 minutes. Isolation and fuzz
together used 43 to 47 runner minutes, against 56 to 59 at seven. Replaying three real runs on the
20 shared job slots with these times makes the whole run 0.4 to 1.1 minutes quicker, which is less
than two equal runs differ. Go back to seven if real queue runs turn out slower.

`TestRotationExecutorRealPostgres` was skipped at seven shards: `ci.yml` started the extra
PostgreSQL target only in the shard that held `TestDynamicRenewalRealPostgresValidity`. The step now
starts it for either test. `TestDynamicRenewalFixtureShardSelection` finds the isolation tests that
name `HIKYO_TEST_DYNAMIC_PG_DSN` and fails if the step does not start the target for one of them.
Every shard also sets `HIKYO_DYNAMIC_PG_REQUIRED`, so either test fails without the target.

To change the count again: `shard_count` and the isolation `max-parallel` in `ci.yml`,
`scripts/ci/testdata/analysis-shards-step-all.sh`, `scripts/ci/coverage_conservation_test.go`,
`scripts/ci/source-proof/inventory.go` with its `main_test.go`, and item 9 of
`docs/development/branching.md`.
