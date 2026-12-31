# CI auto-retry handoff

Opt-in PR comment that replaces an agent watching PRs to rerun failed CI. The
design and bounds are in [Automatic CI retry](ci.md#automatic-ci-retry).

## Result

- `ci-auto-retry.yml` posts one checkbox comment per PR, authorizes the
  toggle (write, maintain or admin) and reruns the failed jobs of failed
  `ci-feedback` and `ci-advisory` PR runs, at most twice. Its `locate` job finds
  the opted-in PR first (for a fork by head owner and branch, then checked on
  repository ID and SHA), so the `rerun` job holds the same concurrency group as
  the toggle and requeue jobs of that PR.
- `ci-auto-requeue.yml` re-enqueues a PR the merge queue removed for
  `failed_checks`, at most twice per enablement, on the same head only. The
  comment logs the removal and run it acted on, and a re-run of that job acts on
  no other removal.
- Logic: `scripts/ci/autoretry/`, entry point `scripts/ci/ci-auto-retry/`.

## Owner setup (required for requeue)

`GITHUB_TOKEN` cannot start merge-queue CI for an entry it enqueues, so the
requeue needs a dedicated GitHub App. Until it exists, PR reruns work and a
requeue writes "no merge-queue app token" into the PR comment.

1. Create a GitHub App owned by the organization: no webhook, repository
   permissions Contents read and write and Pull requests read and write.
   Install it on this repository only.
2. The environment `ci-retry-app` exists since 2026-12-26, limited to `main` and
   `dev`. Keep that limit: a job that names a missing environment creates it
   unprotected.
3. Add the repository variable `CI_RETRY_APP_CLIENT_ID` (the app's client ID)
   and, in the `ci-retry-app` environment only, the secret
   `CI_RETRY_APP_PRIVATE_KEY` (a generated private key). Never store it as a
   repository secret: any workflow on any branch can read those. If a copy ever
   existed there, delete it, revoke that key and generate a new one. None did on
   2026-12-26.
4. If main's ruleset restricts who may merge, allow the app.
5. Run `ci-auto-retry` from the Actions tab with an empty `pr_number` to post
   the comment on every open PR.

## Not yet verified

These triggers run only from the default branch, so nothing ran end to end
before merge. After merge, check on a real PR:

1. Ticking the box records "Enabled by"; an unauthorized tick is reverted.
2. A failed `ci-feedback` run is rerun (attempt 2) and logged in the comment, and `gate-dev` or
   `gate-queue` runs again when that attempt completes. GitHub starts no workflow for most events
   of `GITHUB_TOKEN`; a rerun of `gate-dev` by that token did start its follower.
3. A `failed_checks` ejection is requeued and a `merge_group` run starts.
   This also confirms the app's permissions and that the timeline shows the
   removal when `dequeued` fires. If it shows "no merge-queue removal as the
   latest queue event yet", the timeline lags the webhook and needs a short retry.
4. A failed run of an opted-in fork PR is rerun. Before 2026-12-30 the lookup used
   `commits/{sha}/pulls`, which lists no open fork PR, so none was.

## Known limits

- PRs into `dev` get the comment only once `dev` carries the workflow
  (main-to-dev merge-back) or through the manual backfill.
- Ticking the box does not retry a failure that already happened.
- The approval belongs to the PR, not to one head: it stays on when the author pushes
  again, for fork PRs too, until someone unticks the box. A rerun has the same
  rights as the original run, and the merge queue tests the PR again before it lands.
- Comment writes re-read before writing, but GitHub has no conditional update, so a
  person's edit between that read and the write can be overwritten. The jobs that
  write the comment run one at a time per PR, and the toggle job that follows a
  checkbox edit applies the edit again.
- A requeue job that is re-run by hand does nothing when its first attempt logged no
  removal (it failed or deferred earlier, or five newer actions pushed the entry out).
  Queue the PR by hand then.
- A job reads at most 1,000 comments of a PR and the backfill at most 1,000 open PRs.
  When the control comment is not among those comments the job fails and writes, reruns
  and requeues nothing. The backfill handles the PRs it listed and then fails. One run
  deletes at most 10 duplicate comments; a later run takes the rest.
