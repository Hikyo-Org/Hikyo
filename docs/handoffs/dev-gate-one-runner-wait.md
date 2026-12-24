# Handoff: one runner wait for the dev gate

## Result

A PR event or a `ci-feedback` callback now starts `dev-publish-<sha>` directly. Before, it
waited for a runner for `discover` and then again for `dev-publish-<sha>`. The rules for a
`ci-dev-required` success did not change. The design, the table of runner waits per event,
the permission argument and the options not taken are in
[the CI guide](../development/ci.md), section "One runner wait for a PR event or a feedback
callback".

## Evidence before the change

Read from the jobs API for `gate-dev` runs created 2026-12-22 12:50 to 13:19 UTC:

- 17 runs were not skipped. They used 29 runner jobs: 17 `discover`
  and 12 `dev-publish`. Four runs were cancelled because a newer pass replaced theirs. The same
  events now use at most 21 jobs.
- #2147, run 51063207314: `discover` queued 12:57:24 and started 13:11:06; `dev-publish`
  queued 13:11:16 and started 13:18:52. The last lane was green at 12:59:55, the feedback run
  completed at 13:00:46, and `ci-dev-required` succeeded at 13:19:23, 18.6 minutes after the
  run. The job that got a runner at 13:11:06 could already have published.
- From the task brief, not remeasured: over the last 36 merged dev PRs, from the final push, feedback green at a median of 2.5
  minutes (p90 9.7), first successful `ci-dev-required` at 5.8 (p90 24.5).

GitHub hands out runners in no fixed order: `ci-feedback` jobs queued in the same second as
that `discover` job started 12 minutes earlier. One wait can therefore still be long.

## Rollout

1. The publisher contract compares the workflow file on dev and on every PR head with main's.
   From the merge to main until a main-to-dev backmerge lands, the gate refuses every dev PR
   except that backmerge. Open PRs then need dev merged in. Plan the backmerge right after the
   merge.
2. `pull_request_target` and `workflow_run` run the default branch's workflow file, so the
   new paths cannot run on GitHub before the merge. The tests evaluate the expressions, and
   GitHub's own `@actions/expressions` library gave the same result for 16 events.

## After it lands

Compare the feedback-to-required gap on at least 10 dev PRs whose final push is later than the
backmerge. For each merged PR's head SHA:

```sh
gh api "repos/Hikyo-Org/Hikyo/actions/runs?head_sha=$SHA&event=pull_request" \
  --jq '.workflow_runs[] | select(.path == ".github/workflows/ci-feedback.yml") | [.run_attempt, .conclusion, .updated_at] | @tsv'
gh api "repos/Hikyo-Org/Hikyo/commits/$SHA/check-runs?check_name=ci-dev-required&filter=all" \
  --jq '[.check_runs[] | select(.conclusion == "success") | .completed_at] | min'
```

The first query gives the end of the feedback run, which admission waits for. The percentiles
above are per side and use green lanes, so recompute the gap per PR on both sides.

## Open decisions and follow-ups

- Dropping `requested` when the payload shows exactly one dev PR would save about one short job
  per push. It weakens the start-of-attempt revocation on a head that was green before, so it
  was not done.
- A replaced `gate-dev` run ends `cancelled`, and `ci-queue-retry.yml` starts a runner job only to
  find nothing to rerun. #2140 and #2131 both edit that file, so it was left alone.
- A dispatch for one PR (`vouch-sync`, `gate-dev-unvouched`) still waits twice, because it sends
  no head. An optional `head` input would remove that wait.
