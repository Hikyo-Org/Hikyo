# #1989 D3: a promotion reuses dev's proof of the identical tree

Branch `hotfix/promotion-tree-proof`, PR to `main`. Decision record:
[cut 7](../adr/ci-coverage-cuts.md). Behaviour:
[CI guide](../development/ci.md#promotions-with-a-proven-tree).

## What changed

- `scripts/ci/source-proof`: a narrowed promotion queue run proves its landed commit only
  together with the complete `ci-dev` run of the promoted commit. Without this, the nightly
  and stable proofs would refuse the commit.
- `scripts/ci/plan-merge-group.sh`: new mode `promotion`, with its own check of the nightly
  App. It extracts and runs the queue base's `source-proof`.
- `scripts/ci/check-required-jobs.sh`: new event `merge_group_promotion`, which demands race,
  `supply-chain-checks` and `web-go` and refuses any other planned domain.
- `ci.yml`: `changes` and `ci-required` install Go in merge groups for that verifier.

## Findings that differ from the issue

- Race is not the only thing dev leaves unproved: `Verify new module pins against their VCS
  origins` runs only in merge groups. That is why `supply-chain-checks` stays.
- #1953's tree did reach dev, but as a later backmerge whose `ci-dev` run finished 70 minutes
  after the queue run started. Only the promoted commit itself can carry a usable proof.

## Owner decisions (2026-12-23)

- Only the definitions that plan, schedule and check the graph must match (`policyPaths` and
  `ci-dev.yml`), not every `scripts/ci/**` and `ci*.yml` file as the issue asked. With the
  literal rule none of the last four promotions narrowed; now #2143 and #1892 do.
- The `web-go` domain stays, so the shipped `ui` binary is scanned again in the queue. There
  is no age limit on the dev run. The untagged build waits for the daily `reliability` scan.

Added in review: `ci-merge-group.yml` and `source-proof` itself must match too. Otherwise a
promotion could narrow and land, and nightly and stable could then refuse the commit.

On 2026-12-24 the owner asked for the pull request to be merged and was then told about that
added rule. The owner has neither confirmed it separately nor reviewed the pull request on
GitHub.

`scripts/ci/promotion_reuse_test.go` guards the first decision. It is stricter than "pinned
or in a kept job": a base script in a kept job with outputs (`changes`, `analysis_shards`)
must be pinned too, because dev's copy decided what the skipped jobs ran.

## Remaining

- No security review by the owner is recorded. The reviews so far were by independent agents
  and CodeRabbit.
- Inactive until this is on `main` and the next promotion's queue base contains it.
- First check: the `changes` summary of a narrowed promotion says `Mode: promotion`, and the
  following nightly's `validation` job passes on that commit.
- Stage 2 (accept a green `ci-dev-race` run for the same commit) is a proposal in the PR, not
  built.
