# #1215: Hikyo desktop app (macOS), handoff

Status: **all plan PRs are merged, and the release lane ran for the first time for 1.2.0. The signed
and notarized `desktop-v1.2.0` is published. Its acceptance by hand was waived, not run**
([1.2.0 handoff](79-release-1.2.0.md)). The owner authorized building the plan on 2026-11-19 ("go ahead, build
everything") and merging the stack in order on 2026-11-20. On 2026-11-20 the owner also chose to release the app from this repository as
`desktop-v<version>` releases instead of a separate `Hikyo-Org/hikyo-app` repository. Decisions come from
the [ADR](../adr/desktop-app.md) (D1 to D15) and the
[plan](../superpowers/plans/2026-11-04-desktop-app.md). Wire contract:
[desktop shell protocol](../spec/desktop-shell-protocol.md). Refs #1215; no PR closes it.

## Pull requests

| PR | Plan | Base | Merge commit |
|---|---|---|---|
| [#1462](https://github.com/Hikyo-Org/Hikyo/pull/1462) | 4 (CI definitions, `hotfix/`) | `main` | `7b8d95dad` |
| [#1454](https://github.com/Hikyo-Org/Hikyo/pull/1454) | 2 (client packages) | `dev` | `1c09434d1` |
| [#1458](https://github.com/Hikyo-Org/Hikyo/pull/1458) | 1 (server and SPA app mode) | `dev` | `5ec2fe30d` |
| [#1466](https://github.com/Hikyo-Org/Hikyo/pull/1466) | `main` to `dev` backmerge | `dev` | `bf4b856d6` |
| [#1459](https://github.com/Hikyo-Org/Hikyo/pull/1459) | 3 (shell) | `dev` | `d6452c260` |
| [#1461](https://github.com/Hikyo-Org/Hikyo/pull/1461) | 4 (macOS CI, strict lint on `desktop/`) | `dev` | `51ecb6e6d` |
| [#1460](https://github.com/Hikyo-Org/Hikyo/pull/1460) | 6 (public docs) | `dev` | `db7b91bd2` |
| [#1497](https://github.com/Hikyo-Org/Hikyo/pull/1497) | 5 (release lane) | `dev` | `88020941d` |

Late fixes folded into the stack from review: each connection's lifecycle has one owner and
moves forward only (removal records a pending wipe first and waits for Wails to drop the window);
a finished WebKit download is published off the main thread, and quitting waits for a download
being saved (`OnShutdown`); the data directory lock is held for the whole run; remote cards offer
"Continue in browser" in the app.

## Amendment banners and tickets

| ADR banner | Operative | Ticket |
|---|---|---|
| api-cli-surface.md | yes (#1458, #1459) | #25 stays open for its other reasons |
| system-architecture.md | yes (#1459) | #22 closed 2026-11-20 |
| human-auth.md | yes (#1459) | #16 closed 2026-11-20 |
| threat-model.md | yes (#1459) | #8 closed 2026-11-20 |
| oss-mechanics.md | yes (#1497) | #33 stays open for its other amendments |

## Evidence

- Local: Go race tests for `desktop/...`, `probe/run.sh`, the driven WKWebView lane
  (`desktop/probes/driven`), vitest and the sensitive-inventory pin, golangci-lint on new code,
  docs-site verify.
- End to end on a packaged `.app`: add with pin, capability refusal, loopback sign-in, reveal,
  TOTP step-up, save-panel download, open-in-browser refusals, removal revoking the session.
- Reviews: spec and security reviews, three fix rounds on the shell. The final reviewer found no
  path where the bearer reaches an origin other than the keychain item's own binding, and no way
  for an item from a different signer, a different build or an any-app access list to be accepted.
  The reviewer did not review the new keychain tests. Cross-provider review was not run and is
  not CLEAN.
- Keychain access check (round 3): items match this app by its code-signing designated
  requirement, not its path. Verified locally with copies of the test binary at another path and
  with a Developer ID signed build (opt-in tests `HIKYO_DESKTOP_KEYCHAIN_TEST=1` and
  `HIKYO_DESKTOP_SIGN_IDENTITY`). CI runs neither. A packaged `.app` was not run from two
  locations.
- Screenshots: captured locally. The owner chose to upload them to #1458, #1459 and #1460; the
  upload waits on a browser signed in to GitHub.
- Not exercised by hand: a second app instance against the data directory lock, and quitting
  during a slow (for example exFAT) download copy.

## Residual risks

1. **Keychain access check and moved apps.** Round 3 confirmed that the path-based check refused
   a moved app's items and replaced it with a code-requirement match. The requirement lookup uses
   `SecTrustedApplicationCopyRequirement`, declared only in a private header and weak-imported, so
   a macOS without it refuses every item rather than failing to launch. An ad-hoc dev build matches
   only its identical binary, so every rebuild asks for sign-in again. Verify on a signed,
   notarized build before any release.
2. Sign-in over a refused item replaces the keychain item but does not revoke the old session; it
   stays live on the server until it expires or is revoked there.
3. Sign-in after a keychain read failure that is not a trust refusal goes to the stored record's
   origin, after a confirmation that names it.
4. WebKit counts a script-dispatched click as a user gesture (no public API to tell them apart);
   downloads use the private `_downloadAttribute`.
5. A crash between the keychain write and the connection record write can leave an orphan
   keychain item. Cleanup of such an item was not tested.
6. The download save panel has a timeout; behaviour at the timeout was not exercised by hand.
7. `key_ids` is capped at 500 per reauth (the owner kept this limit on 2026-11-20); larger units
   are refused by the SPA with "Continue in browser".
8. [#1469](https://github.com/Hikyo-Org/Hikyo/issues/1469): three review findings on `main`'s
   same-name check refusal (PR gate). Fixed in #1484.

## Release lane (plan PR 5)

Owner decisions of 2026-11-21: the desktop jobs run inside the stable tag's `release.yml` push run,
so a desktop failure fails the run and blocks publication of the CLI release until the failed jobs
are rerun. Hand acceptance uses the staged `desktop-v<version>` draft from the first stable tag
before it is published; there is no extra preview or dispatch signing path.

What exists:

- `release.yml`: `build-artifacts` exports the channel from `release-channel.sh`. For stable
  versions only (never 0.x, `-rc` or nightly), `desktop-app` (macOS 15, matrix arm64 and x86_64,
  environment `apple-signing`) builds, signs (hardened runtime), notarizes and staples the app,
  builds and signs the DMG, notarizes and staples it, then verifies it. `desktop-draft` signs
  `desktop-inventory.json` with the stable workflow's keyless identity and stages the
  `desktop-v<version>` draft. `build-signed-draft` depends on neither. GoReleaser's tag is pinned
  with `GORELEASER_CURRENT_TAG`; nightly and CI use `--snapshot`, which needs no pin.
- `scripts/release/`: `build-desktop-app.sh`, `stage-desktop-draft.sh`, `publish-desktop-draft.sh`
  and `check-desktop-rulesets.sh`. `verify-desktop` in `scripts/release/stable` checks the bundle
  against the pinned trust root and exact identity, then the closed file set and each DMG's size
  and SHA-256. `stable-ceremony.sh review`, `authorize` and `publish` run the desktop check
  (`publish-desktop-draft.sh --check-only`) first, and `publish` runs the publisher after
  `publish-stable-draft.sh` for stable versions. The legacy `--offline` path prints
  the follow-up command instead. Artifacts are named by run attempt, and each image's digest is
  a job output that `stage-desktop-draft.sh` re-checks.
- `latest-stable-version.sh` and `security-release.yml` skip `desktop-v*`.
- `release/repository/desktop-tag-creation.json` and `desktop-tag-immutability.json`, upserted and
  read back by `configure-repository.sh`. Both are active since 2027-01-02. They were added on their
  own, without the rest of that script. The publisher refuses to run without them.
- `desktop/build/darwin/entitlements.plist`: an empty dict (hardened runtime, not sandboxed).

Exercised for 1.2.0 in [run 53229485528](https://github.com/Hikyo-Org/Hikyo/actions/runs/53229485528):
the macOS jobs, Apple notarization of the app and the DMG, keyless signing of the inventory, and
creating the draft without a tag. `spctl` and `stapler` accepted both images.

Never exercised: launching the x86_64 app (it is cross-compiled on an arm64 runner), and
the rerun path over an earlier draft. Exercised by the 1.2.0 publication: publishing a draft that
creates the `desktop-v<version>` tag with the creation ruleset active, and the post-publication
latest and tag checks. Exercised locally: the shell fixtures with fake `gh`, `go` and `cosign`, and the Go verifier with real
fixture signatures.

Hand acceptance: not run for 1.2.0, because the owner waived it
([ADR, owner decision 7](../adr/desktop-app.md#owner-decisions)). The checks stay open
until they pass. If they are still open at the next version, do this before `authorize`, because
an authorized release has to be published, with the desktop draft
([desktop app release](../release/online-signing.md#desktop-app-release)): download the
staged draft's DMG, verify it as the
[desktop app page](../site/src/content/docs/docs/desktop-app.mdx) describes, open it as a
quarantined download, and run the plan's acceptance list.

Known defect in the published 1.2.0 app: the refusal of a server without `desktop-app/1` names
1.1.0 as the version it needs. The first stable release with the capability is 1.2.0. The refusal
itself is right. Fixed in the source after the release, so users get it with the next app version.

## Remaining work

1. Owner: decide whether one `apple-signing` approval per matrix job is acceptable.
2. Plan PR 5 merged in #1497, so the desktop app no longer keeps #33 open. Close it only when its
   other amendments are done too.
3. Hand acceptance, on the published `desktop-v1.2.0` or on the next staged draft: first launch
   from Downloads, move to Applications, relaunch, connections still open; plus the plan's acceptance list and the two
   unexercised cases under Evidence.
4. Upload the screenshot sets to #1458, #1459 and #1460.
