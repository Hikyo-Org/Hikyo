# #813: fork pull requests through trusted CI

## Problem

`trusted-ci` runs on `pull_request_target` and checks out the PR head. Since
`actions/checkout` v7 it refuses a fork's head there. So every fork PR failed
`validation / changes`, and no external contribution could merge (first seen on
#812). The refusal is correct. Under `pull_request_target`, fork code gets the
runtime token, which can write the base branch's Actions cache.

## Design

| Piece | Runs as | Decides |
| --- | --- | --- |
| `.github/workflows/ci-fork.yml` (`fork-ci`) | `pull_request`, fork PRs only. Read-only token, no secrets, PR-scoped cache | `vouch` job, then the full `ci.yml` validation graph. It is not a merge gate. |
| `ci-control.yml` `ci-required` | `pull_request_target`, base YAML. Never checks out PR code | Same-repo PR: unchanged (`validation` result). Fork PR: vouched author, then `scripts/ci/check-fork-validation.sh`. |
| `.github/VOUCHED.td` | Read by [vouch](https://github.com/mitchellh/vouch) `check-user` from the default branch through the API | Which fork authors get CI. Collaborators with write access and bots pass automatically. |

`check-fork-validation.sh` accepts a fork PR only when all of these hold:

1. The head is still the event's SHA.
2. The PR changes nothing under `.github/`, renames included. The fork run then
   executed base-identical workflow YAML. A truncated file list fails closed.
3. `fork-ci`'s latest run for that SHA completed, and its
   `validation / ci-required` job succeeded.

The script waits up to 90 minutes. The job timeout is 100.

Invariants pinned in `check-trusted-ci-scripts_test.sh`:

- `fork-ci` triggers on `pull_request` only.
- `fork-ci` has no job named `ci-required`, because a skipped job would satisfy
  the required check.
- No workflow sets `allow-unsafe-pr-checkout`.
- Both workflows run the vouch check without `allow-fail`.
- `ci-required` calls the fork gate.

`check-fork-validation_test.sh` drives the gate against a stub `gh`.

## No secrets on fork runs

GitHub withholds repository secrets from `pull_request` runs of fork PRs, and
the token is read-only. The YAML keeps it that way. `check-trusted-ci-scripts_test.sh`
fails in any of these cases:

- `ci-fork.yml` references `secrets.`, uses `secrets:` (including
  `secrets: inherit`), or mentions `id-token`;
- `ci.yml` references a secret or requests `id-token: write`;
- `ci-fork.yml` holds an issue or PR write permission.

Cache writes from a fork run are scoped to the PR ref, so they cannot seed
`main`. The only third-party code that sees a token on the fork path is the
vouch action, pinned by SHA, and that token is the read-only `GITHUB_TOKEN`.

## DCO failure comment

`dco-report.yml` (`pull_request_target`, `pull-requests: write`) explains a
missing sign-off on the PR. It checks out the base SHA and fetches the PR's
commits as git data only. Then it runs the base branch's `report-dco.sh`, which
calls `check-dco.sh` with the same Dependabot exemption as `ci.yml`. While
commits lack a sign-off, the script posts one marker comment and updates it on
later pushes. It deletes the comment once every commit is signed off.

The comment lists commits by SHA only. Subjects and author strings are
attacker-controlled and never reach the comment body. The gate stays in
`ci.yml`'s preflight; this workflow is not required. `report-dco_test.sh`
covers post, update, delete, and the no-subject rule. The fixture test pins
the single base-SHA checkout.

CodeQL's `actions/untrusted-checkout` rule flags the head-SHA fetch as
critical (alert 53). I dismissed it as a false positive: the step fetches
objects only, never checks out the PR tree, and persists no credentials, and
every executed script comes from the base checkout. If this workflow ever
checks out or runs a file from the fetched commits, the alert becomes real.

## Comparison

- **Ghostty** runs CI on plain `pull_request` (forks get no secrets). Its vouch
  `check-pr` auto-closes unvouched PRs, and maintainers vouch with `!vouch`
  comments through a GitHub App.
- **t3code** runs CI on plain `pull_request` and only labels PRs by vouch
  status. Anything that needs secrets (signed previews) runs in a
  `workflow_run` trusted half that never executes PR code and checks vouch
  itself.
- **Hikyo** keeps unvouched PRs open, like t3code, but withholds CI from them.
  Every fork run needs maintainer approval, and the merge decision stays in
  base-controlled YAML (`trusted-ci`) rather than the fork's merge-ref YAML.
  Vouching is a one-line PR; `!vouch` comment management would need a GitHub
  App (to push to a protected `main`), and we don't run one.

## Operating it

- **Vouch a contributor:** merge a change that adds `github:<login>` to
  `.github/VOUCHED.td`. A PR cannot vouch for itself, because both checks read
  the default branch. Then re-run the fork PR's `fork-ci` and `trusted-ci`.
- **Vouch with a label:** a maintainer with write access adds the `vouched`
  label to the contributor's PR (create the label once in the repository).
  `pr-gate` (`currentVouch`) then admits that PR when the author is not listed:
  the label must be on the PR now, and the latest `vouched` label event must be
  a label added by an actor whose current permission is `admin` or `write`. An
  unlabel, a label by anyone else, or a denouncement in `VOUCHED.td` refuses.
  The label is per PR; it never vouches for the author's other PRs.
- **`vouch-sync`** (`.github/workflows/vouch-sync.yml`, `scripts/ci/vouch-sync.sh`)
  makes label grants durable. It runs every ten minutes and on
  `gh workflow run vouch-sync`. A `labeled` or `unlabeled` event of `vouched`
  runs only a `relay` job that starts the workflow on the default branch,
  because `pull_request_target` runs on the PR's base ref and the
  `nightly-release` environment (holding the App key) admits only `main`.
  The read-only `plan` job lists every PR (open or closed) carrying the label,
  applies the same labeler rule, skips authors already in `VOUCHED.td` (vouched
  or denounced), self-applied labels, bots and same-repo branches (a fork
  author with write access is persisted: writers have no exemption), and compares the result by content with the branch and PR. Only when
  something differs does `sync` run: it takes the environment, mints the App
  token (so an idle run creates no deployment) and keeps one branch per
  author, `automation/vouch/<login>`, as a main revision plus one App-created
  commit that adds that author in sorted order, force-resetting it to main's
  head only when it is not exactly that commit, its PR conflicts or it has no
  open PR, then opens
  or updates exactly one PR per author from that branch to main. It never auto-merges, and closes the PR
  and deletes the branch once the author is listed on main or no longer
  vouched; it also retired the earlier combined `automation/vouched` branch.
  Every branch under `automation/vouch/` is machine-owned: vouch-sync closes,
  deletes or force-resets them by name, so do not push work there. Reverting to
  the combined flow does not clean up per-author branches and PRs; close them
  by hand after a revert. The commit is created through the API as the nightly
  release App, so GitHub signs it, and its `Signed-off-by` is the App's bot
  identity, which equals the commit author as `scripts/ci/check-dco.sh`
  requires. `dispatch` starts `gate-queue` or `gate-dev` for open labeled PRs
  of new authors, so admission does not wait for the gates' own schedules.
  Review and merge the sync PR like any change to main.
- **#1697:** `pull_request_target` runs end in `startup_failure` until an org
  admin fixes it, so `labeled` does not trigger anything yet. The label still
  takes effect at the next ten-minute `vouch-sync` run or the gates' schedules,
  or at once with `gh workflow run vouch-sync`.
- **Approving fork runs:** every fork push needs a maintainer to approve its
  `fork-ci` run (`all_external_contributors`). Check the diff for `.github/`
  changes first. The gate treats a run awaiting approval
  (`completed/action_required`, no jobs) as pending. It waits 90 minutes in
  total, and validation takes about 20, so approve within about 70 minutes.
  Otherwise `ci-required` fails, and you re-run `trusted-ci` once `fork-ci`
  finishes.
- **A fork PR that touches `.github/`** fails closed by design. Land it from a
  branch in this repository.

## Known limits

- **Retargeted PRs → merge queue.** `trusted-ci` does not run on `edited`. It
  must not: a title edit would publish a *skipped* `ci-required`, and a skipped
  check counts as passing. So a base change used to leave the old result in
  place. Strict status checks closed that only partly (a head that already
  contains `main`'s tip needed no update). `main` now requires the **merge
  queue**. `trusted-ci` also runs on `merge_group` and validates the exact
  merge result against the real base with the full suite. Like a PR, a merge
  group loads every planning and checking script from the base
  (`merge_group.base_sha`), never from the candidate. The classifier's `--all`
  plan is used, and the DCO step is skipped. A retarget or a stale head therefore
  cannot land on an old pass. Strict checks are off because the queue
  supersedes them. The spec gained the `merge_queue` rule and the live
  `required_signatures` rule it lacked. (Codex gpt-6-astra review, rounds 1–2.)
- **Residual after retarget (Codex round 3, left for the maintainer).** In the
  queue, workflow YAML comes from the candidate, so nothing enforceable there
  can re-check the fork `.github/` rule or DCO. Suppose a fork PR passed
  against a maintainer-created branch whose `.github/` differs from `main`,
  then was retargeted to `main`. Its stale PR-level pass admits it to the
  queue, where candidate YAML runs and the commit range is not re-checked for
  sign-offs. Only `main` is protected, a retarget is visible in the PR, and a
  maintainer queues every PR. Treat a retargeted fork PR as needing a fresh
  push before queueing.
- **Fork code in the queue.** A queued fork PR's merge commit runs in the base
  repository context, like the `push` run it becomes seconds later. `ci.yml`
  references no secrets, and a maintainer has already approved the PR by
  queueing it. A fork workflow with `on: merge_group` would run there too, but
  the fork gate refuses any PR that touches `.github/`, so such a PR cannot
  reach the queue on a fresh PR-level pass. The exception is the retarget case
  above: a stale pass from another base can admit it, so give a retargeted
  fork PR a fresh push before queueing.
- **Same-name check spoofing (pre-existing).** A fork PR can add an
  `on: pull_request` workflow with a job named `ci-required`. GitHub would
  publish a green check under the required name, and branch protection matches
  checks by name only. Closed by a repository setting rather than YAML: fork
  workflow approval is `all_external_contributors` (set 2026-09-26). No fork
  workflow runs until a maintainer approves it after seeing the diff, so a
  `.github/` change is visible before anything runs. Unvouched PRs are *not*
  auto-closed (a deliberate choice for a small repository that wants drive-by
  contributions); they simply get no CI. Pinning the requirement to the
  workflow file would need an org-level ruleset.
- **Org Actions allowlist.** `mitchellh/vouch/action/check-user@*` (the sub-path;
  `mitchellh/vouch@*` does not match it) and `hustcer/setup-nu@*` must
  be allowed at org level (Settings → Actions → General). Without them,
  `trusted-ci` hits `startup_failure` on every PR, because the allowlist is
  enforced at parse time, before any `if:`. `setup-nu` installs the latest
  nushell at run time (vouch's upstream choice).

- The trusted gate is only exercised after merge, because `pull_request_target`
  runs `main`'s YAML. The first real fork PR (#812) is the end-to-end test.
- **vouch caveats.** `check-user` passes any login ending in `[bot]` and any
  account with write access without reading `VOUCHED.td`. It runs
  `hustcer/setup-nu` with nushell `version: "*"`, so a breaking or compromised
  nushell release affects the gate job. That job holds only a read-only token,
  but a nushell break turns every fork PR's `ci-required` red until vouch is
  updated. If this bites, replace it with a short shell check over the same
  file format.
- While a fork run is pending or validating (up to 100 minutes), the trusted
  `ci-required` job keeps one runner busy per fork PR. Concurrency cancels
  superseded pushes.
- `fuzz-report.yml` listens to `trusted-ci` and `ci` runs. It does not report
  fuzz findings from `fork-ci` runs; the failure still shows in the PR checks.
- Changing only `VOUCHED.td` is an unclassified path, so the classifier falls
  back to the full plan.
- An org-level "require workflows to pass" ruleset could replace the hand-rolled
  gate. It needs org-admin configuration that this change does not assume.
