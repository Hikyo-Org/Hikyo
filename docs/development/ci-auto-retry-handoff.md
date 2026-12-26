# CI auto-retry handoff

Opt-in PR comment that replaces an agent watching PRs to rerun failed CI. The
design and bounds are in [Automatic CI retry](ci.md#automatic-ci-retry).

## Result

- `ci-auto-retry.yml` posts one checkbox comment per PR, authorizes the
  toggle (write, maintain or admin) and reruns the failed jobs of failed
  `ci-feedback` and `ci-advisory` PR runs, at most twice.
- `ci-auto-requeue.yml` re-enqueues a PR the merge queue removed for
  `failed_checks`, at most twice per enablement, on the same head only.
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

## Known limits

- PRs into `dev` get the comment only once `dev` carries the workflow
  (main-to-dev merge-back) or through the manual backfill.
- Ticking the box does not retry a failure that already happened.
- Comment writes re-read before writing, but GitHub has no conditional
  update, so a narrow race between two writers remains.
- Not taken over from the branch `dunky13/auto-retry-followups-main` (`e6fa17169`), and still open:
  binding a requeue job that is re-run by hand to the removal it first acted on (requeue is
  inactive until the App key exists), a page limit on the comment and PR listings, and a limit of
  10 deleted duplicate comments per run. The rest of that branch repairs the admission dispatch,
  which no longer exists.
