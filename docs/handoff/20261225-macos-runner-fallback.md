# Handoff: retry macOS jobs that got no runner, then fall back to Blacksmith (2026-12-25)

Branch `hotfix/macos-runner-fallback`, into `main`. The design, cost and limits are in
[Missing Macs](../development/ci.md#missing-macs); the owner decision is in
[coverage cuts](../adr/ci-coverage-cuts.md), cut 5.

## Result

- `ci-macos-retry.yml` reruns the failed jobs of `macos-scan`, `nightly-desktop`, `ci-advisory` and
  `nightly-release` runs when a macOS job was cancelled without ever getting a runner.
- The three test workflows use Blacksmith on attempt 3 only. `nightly-release` always stays
  on GitHub and gets up to six attempts there.
- `check-cache-policy_test.sh` accepts only those exact runner expressions in those workflows.

## Evidence

- Probe run [51808750723](https://github.com/Hikyo-Org/Hikyo/actions/runs/51808750723) on a
  throwaway branch, with the runner expressions testing `> 2` instead of `== 3`, and Linux in place of the GitHub Mac: attempts
  1 and 2 ran on GitHub, and a failed-jobs rerun moved attempt 3 to Blacksmith. Both Macs started
  within 40 seconds. The desktop tests, the driven WKWebView lane, the scanner and the file
  synchronization tests passed in about 2 minutes a job.
- Reruns with the workflow token send `workflow_run` when a schedule or a person started the run:
  nightly run 43833684430 went through 12 attempts that way.
- `go test ./scripts/ci`, `check-cache-policy_test.sh` and `actionlint` pass.
- Not proven before the merge: `ci-macos-retry.yml` itself on GitHub, since `workflow_run` and
  schedules use only main's copy.

## After the merge

1. The retry works from main at once. `macos-scan`'s dev run and the desktop lint of dev pull
   requests take their workflow from dev, so they use Blacksmith only after the main-to-dev backmerge.
2. Changing `macos-scan.yml` makes earlier macOS evidence stale: a stable release needs a new run
   for its commit (`gh workflow run macos-scan.yml --ref main -f revision=FULL_SHA`).
3. Check the first real retry: a `ci-macos-retry` job log that says "Rerunning run ID", and a
   higher attempt number on that run. A green retry job alone may have found nothing to rerun.
