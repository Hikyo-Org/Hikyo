# CI auto-retry handoff

Opt-in PR comment that replaces an agent watching PRs to rerun failed CI. The
design and bounds are in [Automatic CI retry](ci.md#automatic-ci-retry).

## Result

- `ci-auto-retry.yml` posts one checkbox comment per PR, authorizes the
  toggle (write, maintain or admin) and reruns the failed jobs of failed
  `ci-feedback` and `ci-advisory` PR runs, at most twice. A failed
  `ci-feedback-retarget` run is not rerun (its gate callbacks would be
  unpriced): it needs a human rerun.
- Both gates skip the `ci-feedback.yml` callbacks of a bot rerun
  (`triggering_actor` `github-actions[bot]`, `run_attempt` above 1). When such a
  rerun succeeds, the `admit` job (one repository-wide queue) dispatches
  `ci-dev-gate.yml` with `pr_number` for a dev PR, or `ci-queue-worker.yml` with
  `work=[{"head":<sha>,"kind":"admission"}]` for a main PR. It does not read the
  checkbox: the live run proves auto-retry started it. The dispatch is at least
  once; a failed dispatch is logged without the dedupe text, and a deferral
  below the API reserve fails the job (spending nothing), so re-running the red
  job retries it.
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
2. Create the environment `ci-retry-app` first, with a deployment branch policy
   limited to `main` and `dev`. A job that names a missing environment creates
   it unprotected, and a repository secret is readable by any workflow on any
   branch.
3. Add the repository variable `CI_RETRY_APP_CLIENT_ID` (the app's client ID)
   and, in the `ci-retry-app` environment only, the secret
   `CI_RETRY_APP_PRIVATE_KEY` (a generated private key). If you followed an
   earlier version of these steps, delete any repository-scoped
   `CI_RETRY_APP_PRIVATE_KEY` and rotate the App's private key: a repository
   secret was readable from any branch, so treat that key as exposed. Keep the
   new key only in the `ci-retry-app` environment.
4. If main's ruleset restricts who may merge, allow the app.
5. Run `ci-auto-retry` from the Actions tab with an empty `pr_number` to post
   the comment on every open PR.

## Not yet verified

These triggers run only from the default branch, so nothing ran end to end
before merge. After merge, check on a real PR:

1. Ticking the box records "Enabled by"; an unauthorized tick is reverted.
2. A failed `ci-feedback` run is rerun (attempt 2) and logged in the comment.
3. A `failed_checks` ejection is requeued and a `merge_group` run starts.
   This also confirms the app's permissions and that the timeline shows the
   removal when `dequeued` fires. If it shows "no merge-queue removal as the
   latest queue event yet", the timeline lags the webhook and needs a short retry.
4. On the first hosted bot rerun of a `ci-feedback` run (a failed run with the
   box ticked), read `triggering_actor.login` of attempt 2 (`gh api
   repos/<owner>/<repo>/actions/runs/<id> --jq .triggering_actor.login`): it must
   be `github-actions[bot]`, or the gates will not skip its callbacks.
5. When that rerun succeeds, check that the `admit` job dispatched the gate
   (dev PR: a `workflow_dispatch` run of `gate-dev`; main PR: a
   `ci-queue-worker` run with one admission item) and that it published the
   admission (`ci-dev-required` or `ci-queue-required` green on the head).

## Known limits

- A Dependabot dev PR admitted by the dispatched `gate-dev` run is not
  routine-merged: `ci-routine-bot` handles only `gate-dev` runs started by
  `workflow_run`. Handling the dispatched run would add at least 2 unpriced
  reads per run (about 12 an hour at 6 reruns), and the hourly figures
  (1,512 dev, 1,511 main) must not rise. Merge such a PR by hand.
- A failed `ci-feedback-retarget` run is not rerun by auto-retry; rerun it by
  hand.
- A deferral below the API reserve drops the work (as before), except a
  successful bot rerun's admission, which fails its job so re-running it retries.

- PRs into `dev` get the comment only once `dev` carries the workflow
  (main-to-dev merge-back) or through the manual backfill.
- Ticking the box does not retry a failure that already happened.
- Comment writes re-read before writing, but GitHub has no conditional
  update, so a narrow race between two writers remains.
