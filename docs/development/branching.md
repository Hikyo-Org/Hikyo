# Development integration and release promotion

Feature pull requests target `dev`. `main` remains the default, trusted release
branch. This flow deliberately permits a temporarily broken integration branch;
only commits that passed the full merge queue may reach `main`.

## Admission and promotion modes

Every PR, including same-repository work, requires an entry in
`.github/VOUCHED.td` on main or the `vouched` label applied by another
current writer or administrator. Keep the trust list sorted. Remove an entry
and its label to revoke both grants. Denouncements take precedence over a
label. GitHub fork execution approval remains a separate safeguard.

Deploy trusted policy code to main before the workflows that invoke it.
List approved automation explicitly. Back-merge the approved CI definitions
to dev before switching modes. Keep both repository variables unset until
the corresponding hosted checks have passed.

- `CI_QUEUE_FIRST=true` selects the live dev tip on a dev push after checking
  its CI definitions against the approved main commit. The candidate check
  cannot produce a successful validation receipt. The protected merge group
  runs the release checks against the actual candidate, including separate
  app, packaged CLI, lint, operator, chart and replacement legs. A healthy
  in-flight promotion finishes before its successor. An armed same-repository
  hotfix takes precedence over opening a new promotion, until it is three
  hours old or its queue check is refused, when promotion reports it stuck and
  fails. An unarmed promotion (a failed merge group disarms it) is replaced. Scheduled promotion
  remains available for reconciliation. Publication stays on the nightly clock.
- `CI_ROUTINE_BOTS=true` enables protected merge for a single verified
  Dependabot commit in the Go minor-and-patch group targeting dev. The
  classifier checks root and desktop Go manifests, rejects sensitive module
  names and ambiguous changes, and requires a current successful dev check.
  Other dependency changes retain normal oversight. Existing promotion and
  back-merge automation retain their own protections.
- To roll back queue-first promotion, unset its variable, allow active work
  to settle and confirm a dev push after it has complete source proof (a docs-only
  push never does) before
  using scheduled promotion. Disabling bot merging is independent. Neither
  switch disables the vouch requirement.

The scheduled mode described below remains the default. Measure workflow
elapsed time separately from merge wait. Run `python3 scripts/ci/ci_timings.py
YYYY-MM-DD..YYYY-MM-DD` in an authenticated checkout for each comparison
window. Split the window into smaller ranges if the API truncates results.
The report covers completed runs created in the window and their attempts.
It cannot measure unrelated repositories sharing the same runner allowance.

## Required behavior

1. Feature PRs require bounded feedback, resolved review threads, cryptographic
   commit signatures, matching DCO sign-offs, author vouching on every PR, and
   trusted workflow authority. They do not enter the full merge queue.
2. In scheduled mode every merge to `dev` requests the complete validation graph against its exact
   merged SHA, or only the docs checks when
   [nothing but docs changed](ci.md#docs-only-dev-pushes) since the last complete green
   run. One active run finishes; only the newest pending run is kept.
   Opening or updating an unrelated feature PR does not cancel integration proof.
3. A release candidate is a fixed branch created from a selected `dev` commit.
   Further movement of `dev` cannot mutate that branch or cancel its validation.
   Its PR to `main` enters the existing mandatory single-entry queue, which runs
   the full graph on the exact current-main integration result, or a
   [reduced graph](ci.md#promotions-with-a-proven-tree) for a nightly promotion. A
   [CI-only pull request](ci.md#merge-groups-that-race-only-affected-packages) runs every
   test but races only the packages it can affect.
4. A complete, authenticated full validation for the identical landed commit may
   satisfy the source-validation requirement of main and stable-tag consumers.
   Docs-only or selective proof, missing jobs, failed or cancelled attempts,
   changed workflow authority and ambiguous provenance cannot qualify. Two narrowed queue
   runs qualify, each only together with the runs that proved the rest: a
   [promotion with a proven tree](ci.md#promotions-with-a-proven-tree) with the complete
   `ci-dev` run of the identical tree, and a
   [CI-only pull request](ci.md#merge-groups-that-race-only-affected-packages) with the
   queue runs of its bases, back to one that raced everything, and with what that one
   needs. The CI-only run counts for `main` and nightlies only: a stable tag needs a run of
   its own commit that raced every package. A newer failed qualifying attempt cannot hide behind an older success.
5. Release-shaped builds, final-artifact vulnerability scans, upgrade compatibility,
   native installation, signing, notarization and publication retain their own
   acceptance requirements. Reused source proof does not establish those results.
6. The implementation operates within the existing GitHub storage limit. It does
   not add persistent Go compiler-cache buckets or paid cache capacity. Evidence
   receipts remain small; existing compiler-cache ownership is preserved.
7. Main hotfixes use a `hotfix/` branch, follow the full promotion gate and are
   merged back into `dev` before the next release is prepared.
8. PRs merge into `dev` with merge commits only. Squash and rebase rewrite
   signed-off commits, which promotion's DCO range check would refuse with no way
   to repair protected history.
9. Dev runs cap their widest matrices: web at 6 and isolation at 3. The isolation
   suite has 3 shards, so its cap runs every shard at once and only the web
   matrix is held back. A dev push does not run the race detector: a complete run plans every
   domain but `race`, and `ci-required` accepts a skipped `race_shard` only for dev
   pushes, docs-only merge groups and CI-only ones that affect no Go package. Race runs daily on the dev tip (`ci-dev-race.yml`, cron 19:30 UTC)
   under the dev cap of 7, and in every full merge-queue run (a docs-only queue
   run skips it, a CI-only one races only affected packages; promotions on `release/` branches always run race).
   The queue run protects main on its own. A red daily run opens one issue, separate from "Dev
   integration is red". Dev source proof no longer includes race, so a race
   regression on dev holds promotion until it is fixed or reverted: the nightly
   promoter picks the newest dev commit with a complete green `ci-dev` run, replacing an
   older promotion that is still open, the queue rejects it on race, and the
   nightly fails on each run while the dev race issue names the commit.
   Merge-queue and main runs stay uncapped. Wall times and
   runner use under these caps are to be measured on the first dev runs; the
   earlier replay figures (race 7, isolation 2, web 4) are superseded.

10. Once `dev` exists, `ci-queue-required` refuses a PR to main and asks to retarget
    it to dev, unless it is a same-repository `release/` or `hotfix/` branch, a
    vouch-sync's same-repository `automation/vouch/` branches, a Dependabot PR (security updates ignore `target-branch`) or a change dev admission
    would refuse, such as a CI definition. This only routes work: anything let through
    still runs the queue, so a branch name grants no authority.

## Rollout

Land the workflow, checker and protection tooling on `main` before enabling the
new `dev` policy. Activation must prove the exact installed workflow bytes and
read back the resulting branch protection. It must preserve main's queue,
signatures, DCO, fork and workflow-approval boundaries. Existing default-branch
release workflows keep their privileged execution on trusted code.

Signed nightlies are unchanged for users: they are built and signed from `main`,
with the same manifest format, signing identity (`nightly.yml@refs/heads/main`)
and trust policy. [Nightlies](#nightlies) describes how dev reaches main for them.

Repository changes are delivered through a signed PR. Live branch-policy
activation follows the landed trusted implementation; creating this document or
a PR does not itself prove hosted CI, activation, release or publication.

## Feature work

Keep main as the repository default so privileged workflow definitions and policy
authority stay on the trusted branch. Select dev explicitly for feature PRs:

```sh
git fetch hikyo-upstream main dev
git switch -c feat/example-change hikyo-upstream/dev
# Make and validate the change; commit with git commit -S -s.
git push --set-upstream origin HEAD
gh pr create --repo Hikyo-Org/Hikyo --base dev
```

The required `ci-dev-required` check verifies all three feedback lanes, canonical
DCO, signatures, fork admission and current workflow authority. Main's queue is
not part of this path. Fix or revert red integration before promoting a release.
CI/publisher definitions land through main first, then a main-to-dev backmerge
supplies those approved definitions to integration: the automatic one from
`nightly-promote` (see Nightlies), or a manual one when that cannot (see Manual
back-merge). Dev admission refuses a PR that changes them otherwise. Dev proof stays
unavailable between that main landing and a green run of the backmerge, so backmerge
promptly. Do not force-reset
branches to synchronize them.

A red dev run opens one `Dev integration is red` issue listing the failed jobs
and the PRs merged since the last green commit. Later red runs update it, and the
first green run containing that commit closes it.

## Freeze and promote

Create a separate fixed branch from a verified dev commit. This example uses
`release/1.1.0`; select the actual version first. Run the proof from a clean
checkout of current `hikyo-upstream/main`, whose job inventory matches the
approved definitions dev runs. Keep the receipt temporary:

```sh
promotion_work=$(mktemp -d)
trap 'rm -rf "$promotion_work"' EXIT HUP INT TERM
go run ./scripts/ci/source-proof --repository Hikyo-Org/Hikyo \
  --mode dev --latest --output "$promotion_work/source.json"
promotion_commit=$(jq -er '.commit' "$promotion_work/source.json")
git fetch hikyo-upstream "$promotion_commit"
git switch -c release/1.1.0 "$promotion_commit"
git push --set-upstream hikyo-upstream HEAD
gh pr create --repo Hikyo-Org/Hikyo --base main --head release/1.1.0
rm -rf "$promotion_work"
trap - EXIT HUP INT TERM
```

Promote regularly. Main-scoped compile caches follow main, so dev runs and PR
feedback recompile more as dev drifts from it. A promotion is one queue run, and
it does not have to be a tagged release. [Nightlies](#nightlies) promote green dev
commits daily.

Feedback lanes select nothing on a same-repository `release/` PR to main, because
its whole diff cannot fit their budget and the full queue graph runs next. They
do the same on a `main` to `dev` backmerge. Admission still checks DCO on both,
exempting only Dependabot's commits that are already on `main` or `dev` (or that
Dependabot's own PR brings in). That holds because both rulesets require PRs and
status checks, block non-fast-forward pushes and have no bypass actors; adding a
bypass actor or loosening either ruleset breaks it.

If `main` conflicts with `dev` while `ci-dev-gate.yml` differs, dev admission
accepts only an exact `main` head, so a conflict-fixing branch is refused. Promote
first, cutting the release branch from a green `ci-dev` commit, which resolves the
conflict on main. Then backmerge.

New dev pushes do not move that release branch. Branches under `release/` always
select the full main queue graph, including docs-only promotions, except a nightly
promotion [with a proven tree](ci.md#promotions-with-a-proven-tree). A changed
candidate or base needs fresh integration proof. Main retains its single-entry
queue and protected merge requirements. Backmerge main hotfixes before the next
promotion.

## Activate dev protection

After the implementation lands on main, from an authenticated administrator
checkout containing the landed code, run:

```sh
scripts/release/configure-dev.sh Hikyo-Org/Hikyo
```

The helper verifies installed immutable main definitions and complete source
proof, initializes missing dev history only at verified main, installs distinct
fast-admission rules and checks final live rules/ref readback. It preserves
stronger review/App bindings and refuses unprotected divergent dev history.
Main and tag protection remain intact. The admission controller refuses
unfinished bootstrap state.

## Nightlies

`nightly-promote.yml` lands the last completely validated green dev commit on main through the
existing merge queue. `nightly.yml` then builds and signs that main commit exactly
as it did before. There is no bridge, no second trust policy and no recovery
signing, and installed clients need no change.

Promotion runs daily at 22:17 UTC, well before the 02:23 UTC nightly, and on demand:

```sh
gh workflow run nightly-promote.yml --repo Hikyo-Org/Hikyo --ref main
```

**To pause it,** for example to keep `main` at the commit that was rehearsed for a stable
release, an administrator sets a variable on the repository, not on an environment or the
organisation. `dev` stays open, and `main` is still merged back into `dev`:

```sh
gh variable set NIGHTLY_PROMOTION_PAUSED --body true --repo Hikyo-Org/Hikyo
# Repeat until this prints nothing: a run that had already started does not see the variable.
# It reads every page, because an old run that somebody re-runs keeps its old place in the list.
gh api --paginate 'repos/Hikyo-Org/Hikyo/actions/workflows/nightly-promote.yml/runs?per_page=100' --jq '.workflow_runs[] | select(.status != "completed") | "\(.status) \(.html_url)"'
# Must print nothing. Close each one: gh pr close NUMBER --delete-branch --repo Hikyo-Org/Hikyo
gh pr list --repo Hikyo-Org/Hikyo --base main --search 'head:release/nightly-'
# Must print the commit that main is held at.
gh api repos/Hikyo-Org/Hikyo/commits/main --jq .sha
```

To resume, remove it with `gh variable delete NIGHTLY_PROMOTION_PAUSED --repo Hikyo-Org/Hikyo`.

While it is paused, each run says so and succeeds, and the nightly shows a warning. A run
still fails when the back-merge fails, when a promotion is open or lands, or when the variable
has another value than `true`. Start a run only with `gh workflow run`: re-running one from
before this switch existed uses its old script, which promotes. The pause stops only this workflow, not
another pull request to `main`.

Unless it is paused, it does the following:

1. Exits quietly while `dev` does not exist. The App token is minted before this
   check, so a missing App permission fails the run even then.
2. Selects the last dev commit with complete verified source proof. This fails the
   run if a CI definition on main has not been backmerged into dev yet. It passes over
   green docs-only runs, so docs merged after that commit wait for the next complete
   dev run. To promote them sooner, [re-run all jobs](ci.md#docs-only-dev-pushes) of the
   newest `ci-dev` run first.
3. Exits when main already contains that commit, or when the commit adds only merge
   commits to main, such as a backmerge: the queue's DCO check skips merges and
   refuses an empty range. Main has merge commits dev lacks, so the histories
   ordinarily diverge and this is a real check.
4. Closes an open `release/nightly-*` PR for an older commit and deletes its branch.
   A PR for the same commit is queued again instead, which retries a failed queue run.
   It then fails the run, printing the PR link and the check's title and summary in
   the job log, if that PR's `ci-queue-required` check was refused or failed, or if it
   has not landed after 3 hours. A younger PR, such as one from a manual run, stays green.
5. Creates `release/nightly-<date>-<short commit>` at that commit, opens a PR to
   main as the nightly App and queues it. The queue runs the full graph on the exact
   current-base result, or a [reduced graph](ci.md#promotions-with-a-proven-tree) when
   the tree is identical.

When the promotion merges, a second job in the same workflow starts the nightly at
once and deletes the branch. The 02:23 run covers any miss. `nightly.yml` verifies
the complete proof of its own main commit instead of running the graph a
second time, and its existing identity step skips a commit that is already
published, so a day without a newer main commit publishes nothing.

What this means for main:

- Main moves whenever a newer green dev commit exists. A stable release is a tag on a
  main commit whose own run raced every package. After a CI-only pull request, a release may
  need a full `ci-main` run first ([release guide](../release/online-signing.md)).
- A failed promotion leaves main unchanged, so no new dev code reaches a nightly. The
  scheduled nightly still publishes main's tip if that has none yet. A failed queue run shows as a red `trusted-merge-ci` run on the promotion PR, which stays
  open. The next promotion queues it again for the same commit, or replaces it.
- A manual promotion takes about one queue run plus the nightly itself.
- `nightly-manual.yml` still publishes main's tip now without promoting anything.
- If the tip of main is a docs-only landing, the queue produced only selective
  proof for it and the nightly's validation fails until the next promotion lands or a
  full `ci-main` run covers it. Obtain full proof with
  `gh workflow run ci-main.yml --repo Hikyo-Org/Hikyo --ref main`, then request the
  nightly with `nightly-manual.yml`.

A promotion that changes `.github/` needs no second approval when its head is the
merge result of a PR merged into protected dev, because that PR passed the same check
at dev admission. The exemption applies only to the `hikyo-nightly-release[bot]` user,
a `release/nightly-*` head into main that a ruleset lets only the release app write,
dev still carrying its protection, and that merged PR. If any condition fails, one
independent maintainer must approve the PR's exact head, as for any workflow edit.
This relies on the app key staying in the `nightly-release` environment, and on no
dev history existing before dev was protected.

A promotion that cannot land fails the `nightly-promote` run: a refused admission, or
a PR over three hours old, even when the run also re-arms or replaces it.

Dev must contain main before promotion can pass: the source proof refuses a dev whose
CI definitions differ from main's, and hotfixes land on main directly. `nightly-promote`
therefore back-merges main into dev automatically, first thing each run and right after
every merged PR into main whose head is a branch of this repository not named
`release/nightly-*`. A merged fork PR starts no immediate back-merge; the next scheduled
or manual run picks it up. It works from main's live tip, so a re-run of an older run
acts on current main. When main has real commits dev lacks, it creates
`backmerge/auto-<yyyymmdd>-<main sha7>` at dev, merges main into it through the merges
API, opens a `chore(release): back-merge main into dev` PR from that branch, and queues
auto-merge on the exact head. The head is always its own merge commit, never `main`
(#1373: check runs attach to the SHA, so a head at main's SHA would carry main's checks).
A later run keeps the open PR only while its head is still one merge of dev's tip and
main's tip, and re-queues it if disarmed. Otherwise it closes the PR, deletes its branch
and opens a fresh one from dev's tip: merging a newer main into the old branch would give
the head a first parent that is not on dev, which the gate below cannot prove (#1998).
Only a PR opened by the release App counts as automatic; the same branch name from anyone
else is ignored. Each run deletes every `backmerge/auto-*` branch that no open PR uses.
The run does nothing when dev already contains main or main leads only by merge commits,
and a `backmerge/*` PR opened by hand takes precedence: no automatic one is opened beside
it. Dev's ruleset has `require_extra_approval_for_unattributed_changes` with 0 required
approvals; its effect on the App PR is confirmed on the first run, and a blocked PR shows
up through the six-hour rule.

An automatic back-merge that changes `.github/` needs no second approval when the gate
can prove its whole `.github/` tree from dev and main (#1931). `backmerge/*` branches
have no ruleset, so the gate trusts neither the branch name, the author nor the PR's
file list alone. The PR must come from `hikyo-nightly-release[bot]` on a
`backmerge/auto-<yyyymmdd>-<sha7>` branch of this repository into dev. Its head must be
a two-parent merge whose first parent is on dev and whose second is on main, and
dev's current tip must hold exactly the first parent's `.github/` files. Every file
under `.github/` at the head, either parent or main's current tip must then either
keep the first parent's mode and blob, or take the second parent's, which main's tip
still has, where the first parent kept the merge base's copy. When the gate runs, the
head therefore matches dev's current `.github/` except for copies main's tip holds
and dev has not changed. It cannot revert or delete dev's own changes, add its own
files, or bring a main copy other than main's tip's. It does carry main's reviewed
changes, deletions included: a file dev left at the merge base's copy and main
removed is removed. A fork PR that changes `.github/` is refused outright. Any other
case, or any failed read, needs one independent maintainer's exact-head approval, or
a PR by the pinned BDFL who still has maintainer permission.

The proof holds when the gate runs. A later dev push that changes `.github/` routes
every open PR into dev by `hikyo-nightly-release[bot]` through gate-dev's revocation
and reassessment, so a waiver dev has outgrown turns pending and is re-proved or
refused. Dev has no merge queue or up-to-date requirement, so a back-merge can still
merge in the minutes between that push and its revocation.

The back-merge fails the `nightly-promote` run when it is stuck: main conflicts with dev,
or the PR has not landed six hours after it was opened (for instance because dev's
required-signatures rule rejects the API-created merge commit). A run that rebuilds an
overdue PR still opens the fresh one and reports it stuck. Promotion still runs.

### Manual back-merge

Resolve a conflicting or stuck automatic back-merge by hand on a
`backmerge/main-into-dev-<yyyymmdd>` branch, as in #1550: merge main into a branch from
dev, fix the conflicts, sign the merge commit, and open a reviewed PR into `dev`. Close
the automatic PR first; the manual PR then takes precedence. Never force-push either
branch. Back-merge only when main has real commits dev lacks, such as CI definitions or
a hotfix; a back-merge after a clean promotion adds only a merge commit and cannot pass
admission. The pre-push hook asks for a local review score. The changes from main were
reviewed there, so review only your conflict resolutions, then push with
`HIKYO_PREPUSH_REVIEW=skip`.

Known limit: the dev gate lets dev's `.github/workflows/ci-dev-gate.yml` differ from
main's only when the PR head is main's exact SHA (`devPublisherContract`). A hotfix that
changes `ci-dev-gate.yml` therefore cannot flow through the automatic back-merge: the
gate refuses it and, after six hours, the run reports it stuck. That case needs a manual
back-merge whose head is main's exact SHA: push `backmerge/main-into-dev-<yyyymmdd>` at
main's tip, with no merge commit of its own, and open its PR into `dev`. The automatic
back-merge treats it as manual and stands aside. If that exact-main head also conflicts
with dev, there is no self-service route: resolving the conflict changes the head's SHA,
which the gate then refuses. Escalate to a maintainer, who decides whether to change the
dev side first or adjust the gate.

A weekly `ci-main` run on main, scheduled clear of nightly's start, keeps the main-scoped compile caches
written, because nightlies reuse proof instead of running the full graph. It
is qualifying evidence: a green run can prove main's tip, while a failed one, or one
still running, refuses proof for that commit until a newer run passes or it completes.

Stable tags consume complete proof for the identical landed main commit and
revalidate it during construction. Fresh tag-bound floor/docs checks and actual
artifact acceptance remain required. Missing or stale source proof blocks
publication; full manual `ci-main` is the recovery route on selected main.
Source proof does not establish signing, publication or native acceptance.
