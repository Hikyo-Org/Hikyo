# Handoff: a paid Mac for `scan-xplat`, behind a switch that is off (2026-12-23)

## Result

The macOS leg of `scan-xplat` can run on `blacksmith-6vcpu-macos-26` while the repository variable
`CI_BLACKSMITH_MACOS` is `on`. The variable does not exist yet, so merging changes no runner and costs
nothing. How it works, what the third-party machine can reach, what happens when no machine comes, the
cost and the steps to turn it on and off are in
[The macOS leg of `scan-xplat`](../development/ci.md#the-macos-leg-of-scan-xplat).

It also narrows runs on GitHub's own machines: the job gets a 30-minute timeout, a token that only
reads contents, and no Actions cache access, and `ci-dev` can no longer save a cache. It never did:
every cache save in `ci.yml` is guarded to main. The pinned actionlint does not know `cache-mode` yet, so
`scripts/ci/workflow-lint` checks its value first, as it does for two other newer keys.

## Not verified

- A run on a Blacksmith Mac: that it starts, that every step passes there, and how long it takes.
- That Blacksmith's runners may take jobs of a public repository in this organization (runner group
  setting), and that the Blacksmith account is active.
- That a rerun merge group survives in GitHub's merge queue after a rescue cancelled it. This was
  already open for the Linux jobs.
- How Blacksmith bills a part of a minute. Its docs do not say.

## Next steps

1. The owner reviews the security part and decides on merging, then on turning the switch on.
2. After the merge to main, dev needs its back-merge: `ci.yml` and `ci-dev.yml` must be the same
   on both before a promotion can run.
3. After the first paid runs, replace the cost estimate in the CI guide with measured minutes.
