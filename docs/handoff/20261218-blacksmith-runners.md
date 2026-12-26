# Handoff: Blacksmith runners with GitHub-hosted fallback (2026-12-18)

## Result

The six slowest `ci.yml` jobs (`race_shard`, `test_core`, `isolation_shard`, `k8s-e2e`,
`release-snapshot`, `web`) take their runner from a new last step of the `changes` job:
`blacksmith-4vcpu-ubuntu-2404` when Blacksmith is available, otherwise `ubuntu-latest`. The new `ci-blacksmith-watchdog.yml` checks
the Blacksmith spend limits. Since 2026-12-21 it does so whenever a full CI run starts and every 11
minutes while one is active, because GitHub ran the ten-minute schedule hours apart. It also cancels
and reruns CI runs whose Blacksmith jobs stay queued for over ten minutes, and pauses Blacksmith for
24 hours. Reruns stay on GitHub-hosted runners. The design, setup and
expected effects are in [Blacksmith runners](../development/ci.md#blacksmith-runners).

Owner decisions on 2026-12-18:

- Fallback: kill switch plus spend-limit check plus queue watchdog.
- Scope: the six slowest jobs.
- Override the all-GitHub-hosted recommendation of
  [CI cache and runner strategy](../research/ci-cache-runner-strategy.md).
- Enable right after merge, without a measurement gate.

## Evidence

- `check-cache-policy_test.sh` passes. It refuses each of these mutations:
  - a literal label printed by the `changes` job;
  - a direct Blacksmith `runs-on` in `ci.yml`;
  - a renamed `Blacksmith available` step;
  - a `pull_request` trigger on the watchdog.
- Blacksmith in any other workflow is still refused.
- The pinned actionlint passes on both workflows.
- The jq filters were exercised on sample payloads:
  - the fresh, stale and empty watchdog run lookup;
  - limits with one under 90 percent, blocked, 95 percent used, no limit and a null percentage;
  - stuck-job selection by label and age.
- Queue-time evidence: GitHub runner waits of up to about 20 minutes in `ci-main` run 49212430134
  and about 9 minutes in run 38074450244.

## Not verified

- The real JSON shape of `blacksmith usage limits`. It needs an org token. The filter fails closed
  (GitHub-hosted) on any shape without a numeric `percent_used`.
- That a rerun merge group survives in GitHub's merge queue after its cancellation.
- Blacksmith runtime for the moved jobs, cold caches included.
- That Blacksmith runner names start with `blacksmith-` (other projects match on it; Blacksmith's
  docs do not state it). If not, the Go cache disk and Docker mirror steps fail on Blacksmith; the
  first `ci-main` run in the steps below shows it.

## Next steps

Before step 3, confirm that the artifact upload in `.github/workflows/floor-bench.yml` on main
sets `overwrite: true`. Until it does, a rescued run that is rerun in full fails `floor-bench`,
because that job uploads its artifact name a second time.

1. An org admin runs `blacksmith org-token create --label hikyo-ci-watchdog` and stores the token
   with `gh secret set BLACKSMITH_TOKEN --repo Hikyo-Org/Hikyo`.
2. Set a spend limit on the Blacksmith dashboard. Without one the watchdog never reports available.
   On the same dashboard, confirm cross-branch cache sharing is off.
3. Run `gh variable set CI_BLACKSMITH --repo Hikyo-Org/Hikyo --body on`.
4. Run `gh workflow run ci-blacksmith-watchdog.yml --ref main`. Confirm that its `limits` job
   reports available and that the `rescue` job's `Blacksmith available` step succeeds. When the
   next full CI run starts, also confirm that a `workflow_run` tick starts with it, that its `next`
   job dispatches another tick after 11 minutes, and that the ticks stop once no full run is active.
5. Run `gh workflow run ci-main.yml --ref main`. Confirm the `changes` job logs
   `Slow jobs run on blacksmith-4vcpu-ubuntu-2404`, then compare job and queue times with run
   49212430134.
6. Regenerate the race shard weights from a Blacksmith run.
