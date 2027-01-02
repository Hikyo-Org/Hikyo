# Online stable release guide

Run `scripts/release/ceremony.sh --help` to inspect the supported commands.
This command needs no key, changes no GitHub state, and does not start a release.

The implementation combines SOPS-style keyless signatures and provenance with
OpenBao-style review of a draft before publication. No SOPS or OpenBao service
is installed. GitHub's short-lived OIDC identity signs the release files. The
existing recovery key authorizes that delegation once, and since the Rekor shard
rotation it also signs the metadata and catalog of every stable release
([stable signing ADR](../adr/stable-workflow-signing.md)).

> **Do not push a stable tag before both of these are true.** A published release
> cannot be repaired.
>
> 1. The [stable signing ADR](../adr/stable-workflow-signing.md) allows a
>    workflow-signed release for that version. Since
>    [#2156](https://github.com/Hikyo-Org/Hikyo/pull/2156) it does so for 1.2.0 and
>    its patch releases. For a later release the ADR requires the primary key until a
>    new decision, and no current tool signs a stable release with it.
> 2. `main` contains `ceremony.sh authorize`. Without it the workflow signs the
>    metadata itself, and v1.0.0 and v1.1.0 then refuse to run their own release.

**The [latest stable release](https://github.com/Hikyo-Org/Hikyo/releases/latest)
is published.** The 1.0.0 [publication record](1.0.0.md) records that release's
identity and remaining closeout.
Public verification and signed trust synchronization follow publication;
confirm the selected checkout's authenticated trust state before verification
or another release. The commands below remain the maintainer procedure.

## One-time setup

1. Use a clean checkout of merged `main`. Install the pinned tools listed in
   `.github/workflows/release.yml`: Go, Cosign, GitHub CLI, jq and Git with
   cryptographic signing enabled. Authenticate `gh` as the release maintainer.
   Configure the [Apple Developer ID and notarization credentials](apple-signing.md#one-time-credential-setup)
   before a stable build. macOS signing is required for both the downloadable
   DMGs and the Homebrew cask; enrollment alone does not configure credentials.
   The repository must retain protected main, immutable version tags and
   immutable public releases. Publication checks immutable-release settings,
   signed tags and exact-commit CI; the build probes tag immutability. These
   checks do not silently change repository controls.
2. Confirm the existing encrypted recovery key and its passphrase are
   recoverable. The default signer is
   `~/Library/Application Support/hikyo/nightly-bootstrap/tools/key-custody`.
   It retrieves the existing Keychain passphrase without printing it. A custom
   `HIKYO_RECOVERY_SIGNER` must implement
   `sign recovery-1 INPUT OUTPUT_BUNDLE`, using the existing recovery key and
   keyed Cosign bundle format. Never put a passphrase in a command argument.
3. Run `scripts/release/ceremony.sh setup`. Inspect the displayed public policy
   before typing its exact authorization phrase. It binds the repository and
   owner numeric IDs, stable workflow, tag namespace, hosted runner, OIDC
   issuer, Fulcio/Rekor roots, SCT requirement, existing primary inventory,
   nightly policy and bridge inventory. The helper recovery-signs the proposal,
   verifies it, and opens a signed, DCO-signed-off public trust PR.
4. Review and merge that PR after green CI. Pull main and run
   `scripts/release/ceremony.sh status`. Success means the stable workflow
   delegation authenticates; it is not evidence of a published stable release.

Activation adds only `stable-policy.json`, `stable-policy.sigstore.json` and
`stable-trusted-root.json` under `release/trust/`. It preserves the deployed
root, nightly policy, bridges and historical release authorization. Ordinary
builds refuse to run until this delegation authenticates.

## Routine releases

Use the actual approved version in place of `VERSION`, without a leading `v`.
Do not run `build 1.0.0` until designs and final-candidate acceptance are done.

Optional pre-check: to learn before tagging whether `VERSION` changes upgrade
compatibility, run the `release-compatibility-check` workflow from main with
that version (`gh workflow run release-compatibility-check.yml --ref main -f version=VERSION`),
after the sync-trust change that records the latest release has merged.
It compares the compatibility declaration generated from main's tip with the one
the highest earlier stable release published, verified through the signed trust.
It must equal that declaration plus exactly one reviewed release-source edge per
engine from that release (see below). Green means that; red means a difference, a
missing or wrong edge, an earlier release that was not signed under the
`github-actions-stable` policy (an edge cannot lead from it, only a recovery bridge
or a route over a nightly can, and the check refuses it with exit 1), an unverifiable earlier release or a failed lookup,
and the log says which. Once a promotion has brought unreleased migrations to main, expect
"differs" until a release carries them. It is read-only and tags nothing. Run it
again if main moves before you tag. The workflow reaches main by promotion from
dev, so it exists to dispatch only after a promotion has landed it.

**Release-source edge (required for a patch as well as a minor).** An upgrade
records the installed release by its identity, and the planner only routes an
installed release to the next one through an edge whose source is that exact
release; the `fresh/v1` and `legacy/v1` genesis edges never match. So each release
needs, per engine in `release/compatibility/sources.json`, an edge whose
`source.release` is the previous stable release's identity (version, sequence,
commit, and the SHA-256 of its published `release-manifest.json` and
`upgrade-compatibility.json`) and whose `migrations` and `schema_sha256` are the
ones that release's own declaration carries. The check prints the identity it
expects. Mode is the reviewer's decision (`maintenance`, or `restart` when the
target keeps the same migrations and schema). No command authors a stable edge:
`scripts/release/nightly sources` verifies nightly directories only. Write it by
hand from the verified earlier release's files and have it reviewed.

**Security patch prompt.** After a Dependabot security update merges to main,
the `security-patch-plan` workflow opens one issue, "Security patch release:
maintainer action needed", with the exact commands for the release: the signed
tag, then review, publish, trust synchronization and the Homebrew update. Use
the commands in the latest version of that issue.

- **Step 0: a person queues each security update.** GitHub's built-in token
  cannot add a pull request to the merge queue, so nothing is merged
  automatically. The issue lists every open Dependabot security pull request into
  main that qualifies (alert-linked, opened by Dependabot, bound by numeric id,
  verified Dependabot commits committed by GitHub, not a draft, admission check
  not failed) with its head SHA; open each one and click **Merge when ready**.
  One the merge queue removed after its newest commit is listed separately and
  needs a person to find out why. The plan job needs only read permissions
  (`pull-requests: read`, `checks: read`) for this.
- **Patch or minor.** The plan first tries the next patch. When the generated
  compatibility declaration differs from the latest stable release's (once a
  promotion brings unreleased migrations, every patch is refused), the issue
  proposes the next minor `X.(Y+1).0` instead and lists a checklist of
  prerequisites that block tagging: read the declaration difference (the issue
  embeds it, cut at 200 lines), review the edge modes against the compatibility
  ADR, accept that everything on the commit ships. The release notes are step 2:
  `publish` refuses the placeholder. A minor ships everything on its commit, not
  only the security fix.
- **The release-source edge.** For a patch as well as a minor, the plan checks
  (before generating anything) that the target's `release/compatibility/sources.json`
  carries a sound edge from the latest stable release per engine. When it does not,
  the state is `blocked` and the issue names the missing edge and how to write it.
  No supported command authors a stable edge today (`scripts/release/nightly
  sources` reads verified nightly directories only); this is a known gap. The
  recheck enforces the same check against the commit you tag, and it also runs the
  fallback-channel gate that `release.yml` asserts.
- **The macOS run.** The plan offers a tag only for a commit whose latest
  `macos-scan` run on main passed, and `recheck` checks it again. A later daily run
  without a verdict does not undo a pass, as described under Routine releases. Until then the
  issue is blocked and prints the dispatch command; the next hourly plan after the
  run passes offers the tag.
- **The full race run.** The plan also skips a commit whose own run raced only some
  packages, which happens after a pull request that changed only scripts, CI files and docs.
  It then offers the newest older commit that qualifies. If the release tools differ between
  that commit and the tip, or no commit qualifies, the issue is blocked and prints what the
  tip lacks. It then also prints what an older commit lacks if that may be faster: the tip
  needs a full run, or no new macOS run can help it, and the older commit has the same release
  tools and misses only a macOS pass. Dispatch that macOS run only if its reason asks for a new
  run, or there is none yet. If the older commit that the plan chose lacks the release-source
  edge or a recent fallback record, the issue also prints what the tip lacks, because the tip
  may already have them. Any other refusal is printed alone.
- **The recheck.** The first command, `security-patch-plan.sh recheck KIND
  VERSION COMMIT`, is run with your own login on a clean checkout. It refuses,
  tagging nothing, when the checkout is dirty or not at the planned commit,
  when `main` moved (green tip), when the version is not the kind's successor of
  the latest stable release, when trust is not synchronized, when a newer
  security merge exists, when a security merge cannot be placed in main's history
  or a fixed alert has no linked merge, when the release tools its commands run
  differ between the commit and the main tip, when the release-source edge or the
  fallback-channel record fails, or when a patch would carry a migration or a
  compatibility change other than the release-source edge. It does not regenerate the compatibility
  declaration (the plan did, for the planned commit; that needs scratch
  PostgreSQL) and it cannot see what happens between the recheck and the tag push:
  that window is seconds to minutes, and a merge that lands in it is caught only by
  the ceremony's own build checks. It is a guard on stale instructions, not a lock.
- **When the tip of main is not green**, the issue offers a signed tag of the
  newest green commit that holds every pending security merge (after the signature
  check) instead of `ceremony.sh build`, because `build` can only tag the tip.
- **A failed tag build.** A pushed tag is never moved or recreated. If
  `release-build` fails, inspect the run first:

  - **`build-signed-draft` succeeded:** keep the draft, and re-run only the failed
    (desktop) jobs.
  - **Any other job failed, `build-signed-draft` included:** re-run the failed jobs. The
    image and the chart get their version only after publication, so a failed build alone does
    not use the version up. What it pushed stays in the registry by digest, without a version.
  - **`build-signed-draft` left a draft:** its re-run refuses to build a second one and prints
    the address of the first. Delete that draft as described below, then re-run the failed jobs.
  - **The failed jobs lost their inputs** (the inputs of `apple-sign` are kept for one day):
    use **Re-run all jobs**. That is safe only while `apple-notarize` has never run; after
    that it loses the version. It also builds the desktop draft again: if only that part
    fails, re-run the failed jobs.
  - **No re-run can finish it:** the version is burned. That is so when the cause is in the
    tagged commit, because every re-run builds the same commit; when the build says that the
    version `already exists` in the registry, which a tag from before the late
    [version tags](#version-tags) can leave; and when the run is older than 30 days, because
    GitHub does not re-run it.

  A burned version is replaced by a new one; the issue repeats this and names the failed
  run. Delete the draft that a burned version may have left, because an outstanding stable
  draft stops the trust synchronization check.

  **Delete a draft only when `build-signed-draft` failed or its version is burned.** Every
  other draft is complete. **Never delete a draft that holds
  `metadata.json`:** it is authorized and counts as released. First run
  `gh release view vX.Y.Z --repo Hikyo-Org/Hikyo --json isDraft,assets -q '.isDraft, (.assets[].name | select(. == "metadata.json"))'`.
  Only if it prints `true` and nothing else, delete the draft with
  `gh release delete vX.Y.Z --repo Hikyo-Org/Hikyo --yes` (the issue prints both for the
  exact version). Never pass `--cleanup-tag`, which deletes the tag.

  When every `release-build` run of a tag has failed and no
  published release exists for it (a draft does not count: the plan cannot list
  drafts, `recheck` can, and both must pick the same version), the plan skips that
  version (a patch or a minor, each noted on its own) and plans the next one. A
  burned minor tag does not force a minor release: the patch is still planned
  unless the compatibility declaration differs. If a re-run then succeeds, the skip
  clears. A tag whose run succeeded is shown as staged, and a tag with an
  unfinished run, or none, is shown with the run link and the way out.
- **An unlinked fixed alert.** A Dependabot alert fixed after the latest stable
  release without a linked merged pull request on main (a promotion that bumped
  the dependency, or a fix by hand) raises a standing alarm, the plan offers no tag
  command and `recheck` refuses. A linked pull request counts only when it passes
  the same filter as the listing (Dependabot's numeric id, base `main`, a
  `dependabot/` branch). Decide by hand whether the fix is released; to clear it,
  publish the fix in a stable release through the ordinary ceremony (`ceremony.sh
  build VERSION`),
  because the alarm counts only alerts fixed after the latest stable release was
  published.
- **After the release.** The issue closes itself once the security merges are
  released and trust records the latest release. The Homebrew tap update stays a
  manual step (`ceremony.sh homebrew VERSION`), by owner decision of 2026-11-16,
  which replaces the earlier "Homebrew follows the latest release automatically"
  decision for now; no tap credential exists.

The workflow tags and publishes nothing. It reaches main by promotion from dev and
runs from main only, so no issue appears before a promotion has landed it.

**The macOS run.** Besides step 0, a release needs a passed macOS run of its commit:
`gh workflow run macos-scan.yml --repo Hikyo-Org/Hikyo --ref main -f revision=$(git rev-parse HEAD)`.
Wait for it to pass before step 1, unless the daily run already passed on this commit.
`build`, `release-build`, `review`, `authorize`, `publish` and the security patch
`recheck` refuse a commit whose latest macOS run is missing, unfinished, cancelled or red.
When GitHub had no Mac, the test job is cancelled and the run fails. It is then rerun
automatically up to attempt 3
([Missing Macs](https://github.com/Hikyo-Org/Hikyo/blob/main/docs/development/ci.md#missing-macs)).

The run that started last decides, with one exception: a later daily run does not undo a
pass while it waits for a Mac, when it never got one, or when its tests passed and only
another job failed or was cancelled. A later run that somebody dispatched and that did not
pass does undo it: after a pass, do not dispatch again for the same commit, unless a point
below says so. The daily run is scheduled for 05:11 UTC, but GitHub often starts it many hours
later, and it can then wait for a Mac.

Two kinds of run of the commit refuse whenever they started, daily or dispatched: one that
works on a Mac, and one whose tests failed, or were cancelled on a Mac, unless the pass that
decides ended after that.

If the check refuses, the line that contains `green main:` gives the reason, and the number
of the macOS run if there is one. `review` and `authorize` print one more line after it. Look
there before you dispatch anything:

- **It names `ci-main.yml`.** This is not about macOS: see "The full race run" below.
- **"is testing this commit".** Wait until that run is finished, then start the step again. The
  test job stops after 30 minutes at the latest, and the run ends a few minutes later.
- **"does not say when".** No new run helps. Release a newer commit.
- **"did not pass"** without that. If the run was cancelled before it listed any job, dispatch
  a new one. If its test job got no Mac, wait for the automatic rerun. After attempt 3, or if
  nothing has happened after half an hour, re-run its failed jobs yourself: a rerun that was
  deferred comes hours later, and never for a run you dispatched. Otherwise find the cause. If
  it is in the commit, fix it on main and release a newer commit. If it is not, dispatch a new
  run and wait for it to pass: it ends after the failure and decides.
- **"has not tested it and there is no other".** Your commit has only a daily run without a
  verdict. If that run still waits for a Mac, wait until it has passed. Otherwise dispatch a run
  and wait for it to pass.
- **"does not prove main's current tests"** or **"there is no macOS run".** Dispatch a run and
  wait for it to pass. The first means that `macos-scan.yml` changed on main after the pass.
- **"is not finished".** The newest run waits, or it lists no jobs because an older one still
  waits for a Mac or works, and holds it back. Cancel the older one if it has not started on a
  Mac, otherwise let it finish. Then wait for the newest one.
- **"changed while it was being read"** or any other reason. Repeat the command after a minute.

If a job of the release run refused for one of these reasons, re-run only its failed jobs once
the check passes, never all jobs.

**Before `authorize` and before `publish`, no run of the commit may wait for a Mac.** The check
allows a waiting run, and it can get a Mac right after the check. If its tests then fail, the
release may already be signed or public. Cancel the waiting run first. A cancelled run is not
rerun automatically.

**Before `authorize`, the newest run of the commit may not be a failed one whose test job got no
Mac, unless it is at attempt 3 or higher.** The automatic rerun can start it again after you
signed. Dispatch a new run and wait for it to pass: only the newest run of a commit is rerun.
Then publish directly after `authorize`, and dispatch nothing in between.

**The full race run.** A release also needs a run of its commit that raced every package.
A commit from a pull request that changed only scripts, CI files and docs may not have one
([CI guide](https://github.com/Hikyo-Org/Hikyo/blob/main/docs/development/ci.md#merge-groups-that-race-only-affected-packages)).
Check first with `scripts/release/require-green-main.sh Hikyo-Org/Hikyo $(git rev-parse HEAD)`.
If it names `ci-main.yml`, first look for a `ci-main` run of this commit. One also starts by
itself every Sunday.

- **One still runs.** Wait for it.
- **The newest one failed.** Find the cause. If it is in the commit, fix it on main and release a
  newer commit. If it is not, choose "Re-run all jobs" on that run and wait for it to pass.
- **The newest one passed.** Repeat the check after a minute. If it still refuses, a later run of
  the commit decides, such as a rerun of its queue run. Wait for that one if it still runs.
  Otherwise choose "Re-run all jobs" on the `ci-main` run.
- **There is none, or the newest one was cancelled.** If the commit is the tip of main, run
  `gh workflow run ci-main.yml --repo Hikyo-Org/Hikyo --ref main` and wait for it to pass (about
  40 minutes). It can run beside the macOS run and the rehearsal. If it is not the tip, see below.

A new `ci-main` run always tests the tip of main, and `build` tags only the tip. If main moves
before `build`, begin again on the new tip. If main has moved and the commit is already tagged, or
the security patch issue tags it below the tip, choose "Re-run all jobs" on its `ci-main` run. If
it has none, do that on its queue run, which helps only if that run raced every package. GitHub
allows reruns for 30 days. The newest run of the commit decides: after a pass, do not start
`ci-main` again and do not rerun the commit's queue run.

The check names one missing run at a time, the macOS run last, so start that one now if the
commit has none. `build`, `release-build`, `review`, `authorize`, `publish` and the security patch
`recheck` refuse a commit without a full race run.

0. **Rehearse the commit:** run
   `gh workflow run config-rollout-rehearsal.yml --repo Hikyo-Org/Hikyo --ref main -f revision=$(git rev-parse HEAD)`
   and wait for it to pass. `build` and `release-build` refuse a commit whose
   latest strict config-rollout rehearsal is missing, unfinished or red.
1. **Build the draft:** first fetch the reference that the push hook compares with:

   ```sh
   git fetch https://github.com/Hikyo-Org/Hikyo.git refs/heads/main:refs/remotes/hikyo-upstream/main
   ```

   Without it, `build` signs the tag and then cannot push it. Then, from clean
   current main, run `scripts/release/ceremony.sh build VERSION`. The helper requires green CI
   for the exact commit and synchronized published trust. Review the commit
   and confirm the signed tag push. If the push fails, usually nothing is on GitHub yet,
   but the tag exists in your checkout and `build` refuses to run again. Check that
   `git ls-remote --tags origin refs/tags/vVERSION` prints nothing, delete only the
   local tag with `git tag -d vVERSION`, correct the problem and run `build` again.
   Never do this for a tag that is on GitHub. The release workflow builds and signs a
   draft, including image/chart signatures and provenance, but without
   `metadata.json` and `catalog.json`. Wait for `release-build` to succeed. A
   draft is not official publication.
2. **Review:** run `scripts/release/ceremony.sh review VERSION`. It downloads the
   draft and refuses it unless its commit is on `main`, its tag is signed on that
   commit and its release run succeeded. It then verifies everything that
   publication verifies, except the trust metadata that does not exist yet: every
   signature, the closed inventory, the provenance and the actual OCI signatures. It
   prints the local directory and manifest SHA-256. Replace the draft's placeholder text with the release
   notes on GitHub; publish refuses the placeholder or empty notes. Inspect the notes,
   acceptance evidence and source changes. Keep that exact hash.
   For a stable version, also verify the desktop draft and finish its
   [open checks by hand](#desktop-app-release) now, before you authorize.
3. **Authorize:** run
   `scripts/release/ceremony.sh authorize VERSION REVIEWED_MANIFEST_SHA256`. It
   repeats all checks of `review`, and refuses if a public release is missing from
   the trust on `main` or if another stable draft exists. It generates `metadata.json` and `catalog.json` on this
   computer from the trust on `main` and the reviewed manifest, and prints exactly
   what changes. **Compare that before you confirm.** Expected is one added
   release with the reviewed manifest SHA-256, the new highest release, the
   metadata and catalog sequences one higher, the recovery key as signer, and the
   new metadata digest in the catalog.

   `highest_release_sequence` does not simply go up by one. Nightlies and stable
   releases share one sequence line: a nightly takes ten times its run number. It
   should be one above the larger of the last stable sequence and ten times the
   newest nightly run in the history of the release commit, so it jumps, for
   example from 2 to 1751 after nightly run 175. `authorize` prints the expected
   number. A lower one is right only if that nightly was tagged after the draft
   was built; `authorize` then warns that installations of that nightly cannot go
   to this release.

   Stop if a key, policy, bridge or earlier release changes. The
   recovery key may change all of those, so never sign metadata that came from the
   workflow or the draft.

   After your confirmation it checks the tag and the draft once more, and only then
   uses the recovery key. A check that cannot run stops it. After the signature it
   verifies the complete release again, adds the four files to the draft, downloads
   the draft again and compares. A repeated run reuses the first signatures. It
   refuses a draft that already holds trust metadata from somewhere else.

   **An authorized draft counts as released.** Everybody with write access can copy
   its signed files, and they are valid without publication. So publish it, and
   correct a mistake with a newer version. Do not delete it to start again.

   Authorize only on the one computer that holds the recovery key, and with the same
   state directory every time. The protection against a second authorization is a
   folder on that computer.
4. **Publish:** run
   `scripts/release/ceremony.sh publish VERSION REVIEWED_MANIFEST_SHA256`.
   The helper downloads and verifies again, rejects a changed hash, and asks
   for confirmation of the exact version and hash. The local publication helper
   from clean current main checks the tag, CI, draft, OCI subjects, asset
   inventory and release notes immediately before publishing. It uses your existing administrator
   `gh` login to read immutable-release settings; GitHub's standard workflow
   token cannot read that administration endpoint. It requires immutable
   releases, then redownloads and verifies the public result. Publication starts the
   `release-oci-tags` workflow, which gives the image and the chart their version tag. The
   command waits up to 15 minutes until everybody can read both tags. Wait for the
   command to pass. If the tags do not come, see [Version tags](#version-tags).
   For stable versions it then publishes the staged `desktop-v<version>` draft
   (see [Desktop app](#desktop-app-release)); it is never marked Latest.
5. **Record published trust:** run
   `scripts/release/ceremony.sh sync-trust VERSION`. It re-verifies the public
   release and opens a PR containing its signed metadata and catalog, the same
   bytes as in the release. On that
   PR's branch, update `CAP-PUBLIC-RELEASE` in `docs/status/ledger.json` to
   name the new version and cite its release URL. Run
   `pnpm --dir docs/site install --frozen-lockfile` (the checker needs the
   site's Node dependencies), then
   `node scripts/ci/check-doc-status.mjs --write`, and push the result as a
   signed commit. Docs CI refuses the trust PR until the ledger names the
   release. Rerunning `sync-trust` keeps that ledger commit and refuses any
   other change on the branch. Review
   and merge it promptly after green CI, then pull main. Merging redeploys
   hikyo.app: the landing page and docs name the new version, and the demo
   is rebuilt with them. That deployment fails unless the live landing page
   links the new version. The next build
   refuses to start until this synchronization is complete, and it checks the
   same landing page link.

   **Do this directly after `publish`.** By default, servers read the list of valid
   releases from `main`. Until the pull request is merged, they refuse the new version with
   `stable manifest absent from current release authorization`, and the
   `release-security-validation` run of the release fails for the same reason. After
   the merge, use **Re-run all jobs** on that validation run. Rerunning only the failed
   job keeps the old commit of `main` and fails again. This is not the release run,
   where **Re-run all jobs** is forbidden.

There is one human review/publication boundary. With one maintainer it does not
provide independent two-person approval. GitHub account security, protected
workflow changes and careful source review remain part of release security.

## Verification and retries

Public downloads and proposals are retained under
`~/Library/Application Support/hikyo/stable-releases`, overridable with
`HIKYO_RELEASE_STATE_DIR`. These contain public evidence only. Rollback state
is separate from per-version download directories at
`${XDG_STATE_HOME:-~/Library/Application Support}/hikyo/release-trust.json`,
overridable with `HIKYO_RELEASE_TRUST_STATE`; do not delete it to make an old
release pass. The verifier's `--state PATH` option selects an explicit persistent
file.

`review` and `authorize` may be repeated for the same authenticated bytes. They do
not advance the rollback state, because nothing is public yet. The signed trust
files of a draft are kept in `VERSION-MANIFEST_SHA256-trust` in the state
directory, and the folder exists before the first signature. Never delete it, unless
`authorize` says that it holds no signature. While `main` does not list its release,
it stops `authorize` for every other draft, because two signed documents with the same
sequence number split the installations into two groups that refuse each other.
If an authorized draft really cannot be published, stop: no tool handles that,
and the next release then needs higher sequence numbers. `publish` may be retried
after a network interruption: an already public immutable release is verified against the reviewed hash
without modifying it. A differing manifest, changed assets, invalid identity,
revocation or rollback is a failure, not permission to regenerate evidence.

Setup and trust-sync PR retries reuse matching verified trust proposals and
existing PRs. Divergent branch content is refused for manual inspection. Do
not force-push or reset a release branch to bypass that refusal.

An outstanding stable draft blocks a second candidate, preventing two routine
builds from reusing the same release sequence. Publish and synchronize the
existing draft before starting another version.

An existing version tag is never recreated. If a build fails before all OCI
and draft assets exist, inspect the original run and follow "A failed tag build" under
[Routine releases](#routine-releases). The build
refuses a version that the registry already has, because that version already
names other bytes. If the original byte set cannot
be completed safely, use a new version. Publication never rebuilds artifacts.

### Version tags

`release-build` pushes the image and the chart by digest only and signs those digests. When
the release becomes public, the `release-oci-tags` workflow runs from the released tag. It
verifies the public release again and adds the version tag to exactly the signed digests. So
nobody can pull a version before its release exists. It never moves a tag: a version that
already holds the released bytes is left alone, and one that holds other bytes is refused.

Its job may read the repository and write packages, nothing else. It has no OIDC token, so it
cannot sign, and it cannot change a release.

If `publish` cannot confirm the tags, look at the error above its last message and at the
`release-oci-tags` run of the release:

- **No line starts with `release OCI:`:** this computer could not build the check,
  for example because it could not download a Go module. Solve that, then repeat `publish`.
- **A tag holds other bytes:** stop. Someone else wrote that version. Treat it as an incident
  and do not delete the tag before you know who wrote it.
- **The run is not finished:** wait for it, then repeat `publish`. That changes nothing that is
  already public.
- **The run passed:** it finished after the wait, or the registry did not answer this computer.
  Repeat `publish`.
- **The run failed:** re-run its failed job, then repeat `publish`.
- **There is no run, its re-run fails again, or it is older than 30 days:** add the tags from
  this computer. `publish` has verified the release by then. Log in with a token that may write
  packages, run this from the repository root, and log out again:

  ```sh
  docker login ghcr.io
  gh release download vX.Y.Z --repo Hikyo-Org/Hikyo --pattern release-manifest.json --dir /tmp/hikyo-X.Y.Z
  go run ./scripts/release/oci publish-tags /tmp/hikyo-X.Y.Z/release-manifest.json
  docker logout ghcr.io
  ```

Old binaries without stable-workflow policy support cannot validate this new
profile. Update the verifier/runtime through an already authenticated path;
never treat a signature failure as permission to disable verification. The
new verifier retains explicit historical keyed verification and current
revocation checks.

Homebrew remains a downstream convenience channel. After public verification,
run `scripts/release/ceremony.sh homebrew VERSION`, confirm the proposed tap
PR, and review its protected PR separately. The online ceremony does not automatically merge the tap PR.
The cask consumes the same signed, notarized, stapled DMGs as direct downloads.

## Custody and recovery

The existing root was generated on an online Mac, with encrypted local Cosign
keys and separate Keychain passphrases. Do not describe it as an offline or
hardware-isolated root. The recovery key signs the metadata and catalog of every
stable release, policy changes and revocations. `HIKYO_RECOVERY_SIGNER` selects
another local signer program. No current tool signs with the primary key.

Vaultwarden can hold an encrypted recovery-key attachment and the recovery
information. Putting ciphertext and its passphrase in the same vault accepts
that a compromise of the unlocked vault can expose both. This is the selected
convenience tradeoff, not independent custody. There is no USB requirement.

Keep an independent encrypted backup outside the same Vaultwarden instance and
failure domain. Include attachment files as well as a consistent database
backup, configuration and the information needed to decrypt and restore it.
Do not make recovering the only vault backup depend on a password stored only
inside that unavailable vault. Test restore and a harmless sign/verify drill
annually and after changing custody. This implementation has not inspected or
changed the running Vaultwarden instance or its backups.

For a compromised GitHub account or workflow, first stop release authority and
revoke affected GitHub credentials. Audit source, workflow changes, tags and
published subjects; do not assume keyless signing makes malicious releases safe.

To withdraw an affected stable release, change the trust files in one explicitly
reviewed, recovery-signed update. It is not another ordinary release signature.

1. Stop the workflow from signing first. Newer verifiers also accept workflow-signed
   metadata, and they would accept such a copy with a higher `sequence` than yours.
2. Start from the metadata published with the newest release if `main` is behind it.
   Remove the withdrawn release from `releases` in `metadata.json`. Keep
   `highest_release_sequence`, even if you withdraw the newest release: a verifier
   that has seen it refuses a lower one. In that case set `highest_release` to an
   older public release. Never reuse the withdrawn version.
3. Sign the metadata and a matching catalog with the recovery key, as in the
   [re-authorization steps](../operations/signed-nightlies.md#re-authorize-trust-over-workflow-signed-metadata).
   They also say which fields to remove from workflow-signed metadata. Use the
   `event.type` `revocation`. Skip step 2 there, and keep `stable-policy.json` and its
   signature. Give each file a higher `sequence` than any published, drafted or
   workflow-signed copy. `hikyo update` refuses one file without the other.

Leave the stable policy as it is. Adding the release to its `revoked_manifests` changes
the policy digest, and v1.0.0 and v1.1.0 depend on it
([signing decision](../adr/stable-workflow-signing.md#accepted-limitations-and-alternatives)).
Nightlies have their own policy, where `revoked_manifests`
[still applies](../operations/signed-nightlies.md).

Plan a fixed release together with the withdrawal:

- From 1.2.0, any withdrawal stops `hikyo update` until a newer stable release. Hosts
  that run the withdrawn release then still have no documented way to upgrade. They need
  a recovery bridge, which needs the `recovery-2` rotation and a
  `scripts/release/verify-recovery-bridge.sh` that accepts a withdrawn source. Do not
  authorize the withdrawn release again to get around this.
- New stable installs can fail until the next stable release, as the warning in the
  re-authorization steps explains.
- The release workflow refuses the next release while the withdrawn one is still public
  on GitHub, or while `highest_release` names a release that is not public
  (`scripts/release/require-synced-trust.sh`). The owner decides how to resolve that.

A root change remains an out-of-band rebootstrap for already installed verifiers.

Loss of recovery custody requires out-of-band recovery-root replacement.
Workstation compromise can also expose local recovery custody; assess it as a
possible root compromise. Updated revocations protect verifiers only after
they receive authenticated new trust. A permanently disconnected verifier
cannot learn that an old release was revoked.

The provenance is a signed first-party statement from the build workflow. It
binds source, producer and artifact hashes, but is not an independently isolated
builder, reproducible-build proof or a certified SLSA level. See the
[design decision](../adr/stable-workflow-signing.md) and
[primary-source comparison](../research/release-signing-ceremonies.md).

## Desktop app release

Every stable tag run also stages a `desktop-v<version>` draft (see
[Apple signing](apple-signing.md#desktop-app)). A desktop job failure fails the
run and blocks CLI publication until the failed jobs are rerun. If a check says the
draft is not ready, first make sure the run has finished, then rerun the failed
jobs. Never use GitHub's **Re-run all jobs** for this: Apple notarization refuses to run
again for new bytes, so the version would be burned. Do not delete the `vX.Y.Z` draft: it is
complete, and a new one would need a new review. The one exception is a burned version, for
example when the desktop job fails because of the tagged commit: then follow "A failed tag
build" under [Routine releases](#routine-releases).

The `desktop-v*` tag creation and immutability rulesets are active since
2027-01-02. The desktop publisher refuses to run without them. An administrator
can restore them with `scripts/release/configure-repository.sh Hikyo-Org/Hikyo`,
which also applies the other repository settings.

`review`, `authorize` and `publish` all check the staged draft first
(`publish-desktop-draft.sh --check-only`: the draft targets the same commit as
the `v<version>` manifest, its inventory signature verifies, and the images match
it). Each command refuses while that fails, and `publish` does so before
anything is public.

Before `authorize`, download the staged draft's DMG and verify it as the
[desktop app page](https://hikyo.app/docs/desktop-app/#verify-the-download)
describes. The desktop ADR lists
[checks by hand](https://github.com/Hikyo-Org/Hikyo/blob/main/docs/adr/desktop-app.md#acceptance-before-release).
Until each of them has passed once on a signed build, also run the open ones on this draft
and record the results in that section. Only the owner can waive them. Do not wait until after
`authorize`: an authorized release has to be published, and `publish` then also
publishes the desktop draft.

`publish` retries are safe: if `v<version>` is already public it
still publishes the desktop draft, and an already published matching desktop
release is verified and left unchanged.

Accepted residual risk: GitHub has no lock on a draft release, so an account
with repository write access could replace a draft image in the single API
round trip between the publisher's last draft re-check and the publish call.
The CLI publisher accepts the same window. Such a swap is not silent:
the publisher re-downloads the public release, runs `verify-desktop` again and
fails, and the user verification step refuses an image that differs from the
signed inventory. The release is already public and immutable by then, so treat
that failure as an incident: do not announce the release, find the writer, and
ship the app in the next version.

The legacy `ceremony.sh --offline` publication runs the same check before
`v<version>` can become public, but it does not publish the desktop draft. For a
stable version it prints the follow-up (also when resuming an already published
release), which you must run after it
reports success, from the repository root:

```sh
scripts/release/publish-desktop-draft.sh Hikyo-Org/Hikyo VERSION release/trust
```
