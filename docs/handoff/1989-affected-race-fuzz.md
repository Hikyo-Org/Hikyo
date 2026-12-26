# #1989: race only what a `main` pull request can affect

Branch `hotfix/affected-race-fuzz`, PR #2173 to `main`, on top of
[promotions with a proven tree](1989-promotion-tree-proof.md). Decision record:
[cut 8](../adr/ci-coverage-cuts.md). Behaviour:
[CI guide](../development/ci.md#merge-groups-that-race-only-affected-packages).

## What changed

- `scripts/ci/plan-merge-group.sh`: new mode `affected`, tried when the docs rule does not
  apply. Its plan has `race: false`, and it emits `race_packages` next to the plan.
- `ci.yml`: `changes` publishes `race_packages`. The race shards run when the plan has race
  or that list is set, and `analysis_shards` then plans only those packages. `ci-required`
  repeats the decision and compares the list. Both planning jobs restore the Go module cache
  for the selector's `go list`.
- `scripts/ci/analysis-shards-go`: `all --race-packages` plans the named packages in the
  fewest shards that fit the 600 s budget.
- `scripts/ci/check-required-jobs.sh`: new event `merge_group_affected`.
- `scripts/ci/source-proof`: a narrowed queue run proves its commit only together with the
  queue runs of its bases, back to one that raced everything (at most 5 narrowed runs).

## Decisions

- 2026-12-22: the owner approved narrowing race, on condition that every test still runs
  once in that queue run, the daily full race run stays, and promotions still need full race
  results.
- 2026-12-23: parked, because the gain is small. 2026-12-24: resumed by the owner.
- 2026-12-25: the owner accepted a calculated worst hour of 1,657 GitHub API requests, which
  includes the 35 reads of an ordinary release proof. It covers a nightly, before its about
  440 other requests, which no earlier figure counted either.
- 2026-12-25: the owner accepted that a stable release needs a full race run of its own
  commit (`--full-race`), so it never follows a chain. Its calculated worst hour is then 1,814
  requests, before its about 180 other requests, and 18 more for each later daily macOS run of
  the commit without a verdict (42 when it took three attempts). The owner's question did not
  name these figures.
- Fuzzing stays: skipping it was in the first version and was never approved.

## Findings

- The fuzz build caches were gone on 2026-12-22, and the Go dependency change in promotion
  #2143 was the suspected cause. It was not. A manual lint cache
  seed (`cache-seed-lint` run 50981103470, 2026-12-22 05:27 UTC) evicted them to make room
  in the repository cache, seven hours before #2143 landed. Only the weekly `ci-main`
  writes them, so it can happen again.
- The planner does not run `source-proof` on the base: about 35 API reads, twice per merge
  group, for up to half of the hotfixes. It reads the base's runs instead (at most 6
  reads with the pull request) and checks the length of the chain in Git.

## Remaining

- Inactive until this is on `main` and a later merge group has it in its queue base.
- First check: the `changes` summary of a CI-only PR says `Mode: affected`, `test_core` runs
  its pool step, and the next nightly's `validation` job passes on that commit.
- Possible follow-ups, older than this change: `nightly.yml` downloads up to eight earlier
  nightlies twice, about 400 requests of the 1,000 an hour; `security-patch-plan.sh` can pass
  that limit when it has to walk through many commits, and then fails without deciding.
- Replace the simulated saving in cut 8 with the first real queue runs.
