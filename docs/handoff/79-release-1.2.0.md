# #79 release 1.2.0 handoff, 2027-01-02

Hikyo 1.2.0 was released from `main`. The desktop app of the same version
was published the same day, without its checks by hand. Refs #79, #1215.

## State

| Item | Value |
| --- | --- |
| `dev` into `main` | [#2489](https://github.com/Hikyo-Org/Hikyo/pull/2489), merge commit `8ce89999d682a4d6333fa5abc3bf9a85db647bba` |
| Tag | `v1.2.0`, signed, on that merge commit |
| Release | [v1.2.0](https://github.com/Hikyo-Org/Hikyo/releases/tag/v1.2.0), published 2027-01-02 03:57 UTC, immutable, Latest, 80 files |
| Release run | [53229485528](https://github.com/Hikyo-Org/Hikyo/actions/runs/53229485528), all jobs green |
| Manifest SHA-256 | `202c489338ee8a9c2752ac31ab1c843331938dbd90456ae03a463a3e44d71754` |
| Release sequence | 1751 (trust metadata 5, catalog 7) |
| Trust on `main` | [#2490](https://github.com/Hikyo-Org/Hikyo/pull/2490), back in `dev` with [#2491](https://github.com/Hikyo-Org/Hikyo/pull/2491) |
| Homebrew | [homebrew-tap#4](https://github.com/Hikyo-Org/homebrew-tap/pull/4), merged |
| Desktop app | [desktop-v1.2.0](https://github.com/Hikyo-Org/Hikyo/releases/tag/desktop-v1.2.0), published 2027-01-02 07:28 UTC, immutable, 4 files, signed and notarized |

## Verification

- The published 1.0.0 and 1.1.0 container images upgraded to the signed 1.2.0 on
  SQLite and restarted, once with the draft files and once with the public ones.
- Between publication and the merge of #2490, 1.2.0 refused to start with
  `stable manifest absent from current release authorization`. In a container test
  the old image started again after that refusal, and the upgrade worked as soon as
  `main` named 1.2.0.
- The `release-security-validation` run
  [53245032263](https://github.com/Hikyo-Org/Hikyo/actions/runs/53245032263) is red, and
  the release itself is not the cause. Attempts 1 and 2 ran against a `main` that did not
  name 1.2.0 yet. Attempt 3 accepted the trust records and then stopped with `require
  exactly one authenticated linux/amd64 archive`. The tool looked for the `platform`
  field, which only nightly manifests have, so it could not pass for any stable release.
  The change that adds this handoff selects the archive by its signed name.
- With that fix, the tool accepted the public 1.2.0 files on a Mac. Its three checks then
  passed: no vulnerability findings in the Linux x86_64 binary, 14 of 14 attack cases on
  SQLite and on PostgreSQL with the Linux arm64 binary, and 3 of 3 browser tests with the
  macOS arm64 binary. The attack and browser tests have not run on the x86_64 binary.
- The floor benchmark of the release run passed. Not run: the automatic pull request
  benchmarks on the last documentation pull requests (no budget left), a review by another
  provider, and a signed upgrade of a PostgreSQL server with the published files.
  PostgreSQL upgrades were rehearsed with test keys only.

## The desktop app was published without its checks by hand

The [desktop ADR](../adr/desktop-app.md#acceptance-before-release) asks for 15 checks
by hand on a signed build. No record of them exists. The owner was told this, and that a
published release can't be replaced, and chose to publish now
([owner decision 7](../adr/desktop-app.md#owner-decisions)). The checks are waived for
1.2.0, not passed. A serious bug needs a new version.

`v1.2.0` was published first with `publish-stable-draft.sh` alone. The app followed from a
clean checkout of `main`:

```sh
scripts/release/publish-desktop-draft.sh Hikyo-Org/Hikyo 1.2.0 release/trust
```

It ended with `desktop-v1.2.0 public downloads verified`. Publication created the
`desktop-v1.2.0` tag on the release commit, and `v1.2.0` is still Latest. The sentence
about the app in the 1.2.0 release notes was corrected afterwards.

## Repository settings changed

The rulesets `desktop release tags are immutable` and `desktop release tags require
admin role` did not exist. They were added from
`release/repository/desktop-tag-immutability.json` and `desktop-tag-creation.json`.
The rest of `configure-repository.sh` was not run.

## Remaining work

1. Run the 15 desktop checks on the published app. The waiver covers 1.2.0 only.
   Until they pass, the next version needs them or a new owner decision.
2. When the fix for the validation is on `main`, use **Re-run all jobs** on run
   53245032263. This runs the newest tests from `main` against 1.2.0 and is the first run
   on the x86_64 binary, so its result is not known yet. GitHub allows a rerun
   until 30 days after the first attempt, so until 2027-02-01.
3. Nightly promotion is still paused with the repository variable
   `NIGHTLY_PROMOTION_PAUSED=true`. End the pause a few days after the release. The
   next promotion also brings the fix to `main`.
4. The site link check does not run in the pre-push hook, so CI finds broken links first.
