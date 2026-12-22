# #1989 D3: a promotion reuses dev's proof of the identical tree

Branch `hotfix/promotion-tree-proof`, PR to `main`, on top of
[docs-only dev pushes](dev-docs-only-plan.md). Decision record:
[cut 6](../adr/ci-coverage-cuts.md). Behaviour:
[CI guide](../development/ci.md#promotions-with-a-proven-tree).

## What changed

- `scripts/ci/source-proof`: a narrowed promotion queue run proves its landed commit only
  together with the complete `ci-dev` run of the promoted commit. Without this, the nightly
  and stable proofs would refuse the commit.
- `scripts/ci/plan-merge-group.sh`: new mode `promotion`, with its own check of the nightly
  App. It extracts and runs the queue base's `source-proof`.
- `scripts/ci/check-required-jobs.sh`: new event `merge_group_promotion`, which demands race
  and `supply-chain-checks` and refuses any other planned domain.
- `ci.yml`: `changes` and `ci-required` install Go in merge groups for that verifier.

## Findings that differ from the issue

- Race is not the only thing dev leaves unproved: `Verify new module pins against their VCS
  origins` runs only in merge groups. That is why `supply-chain-checks` stays.
- #1953's tree did reach dev, but as a later backmerge whose `ci-dev` run finished 70 minutes
  after the queue run started. Only the promoted commit itself can carry a usable proof.

## Open decision for the owner

D3 asks for `scripts/ci/**` and `ci*.yml` byte-identical to the queue base. Under that rule
none of the last four promotions narrows, because most promotions carry a CI test or script
change. `source-proof` already compares the definitions a full queue run would load from the
base (`policyPaths`). The queue runs every other `scripts/ci` file from the candidate, whose
tree is the dev commit's. Dropping the extra comparison is one `git diff` block in
`plan-merge-group.sh`; #2143 and #1892 would then narrow.

That is safe only while no other script does less on a dev push than in the queue. On
2026-12-22 the only `scripts/ci` files `ci.yml` runs that read the event, the ref or
`DEVELOPMENT` were in `policyPaths` or in the kept `supply-chain-checks` job. A change that drops the comparison should add a test for
that, and one that every script `ci.yml` loads from the base is in `policyPaths` or
belongs to a job the promotion keeps.

## Open decision: vulnerability scan

A narrowed promotion relies on the dev run's two `govulncheck` scans, under either rule
above. Recommended: also keep the `web-go` domain, which rescans the shipped `ui` binary in
the queue for about 17 job-minutes and no extra wall time. That closes the gap for the
shipped binary; an age limit on the dev run would only bound it.

## Remaining

- Inactive until this is on `main` and the next promotion's queue base contains it.
- First check: the `changes` summary of a narrowed promotion says `Mode: promotion`, and the
  following nightly's `validation` job passes on that commit.
- Stage 2 (accept a green `ci-dev-race` run for the same commit) is a proposal in the PR, not
  built.
