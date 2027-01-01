# Recovery bridge ceremony: v1.x to the recovery-2 release

Owner runbook for [#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422) and
[#1560](https://github.com/Hikyo-Org/Hikyo/issues/1560). It authorizes one
recovery-signed upgrade route per engine (SQLite and PostgreSQL) for the existing
installations of one source release. Run it once for **every** stable release that is
still in use under `recovery-1`: v1.0.0, v1.1.0 and any later one. v1.0.0 has no
ordinary edge to v1.1.0, and an ordinary edge never crosses to another release root, so
v1.1.0 needs its own statements too. A release without them stays refused. The route
goes to the **target release**: the first stable release whose binary embeds a
trust root that pins `recovery-2`. No published release does yet (2026-12-03):
v1.0.0 and v1.1.0 both pin `recovery-1`, so neither can be the target.
The accepted design is in the [stable workflow signing ADR](../adr/stable-workflow-signing.md#recovery-bridges-1422).

> **Do not run this ceremony before its prerequisites are met.** An installation
> records the release root it trusts. A target that pins `recovery-2` accepts an
> installation recorded under `recovery-1` only through a **root transition**: a
> `hikyo.dev/recovery-bridge/v3` statement that also names both roots
> ([release root transition ADR](../adr/release-root-transition.md),
> [#2006](https://github.com/Hikyo-Org/Hikyo/issues/2006)). The target release must
> contain that code. A `recovery-bridge/v2` statement never moves an installation to
> another root.

`scripts/release/recovery-bridge-rehearsal.sh` rehearses the authoring, signing,
verification and revocation commands below end to end with a throwaway key and a test
root. It uses v1.1.0 as a stand-in for the target release. The rehearsal never
reads production key material; this ceremony is the only step that does.

## Engineering prerequisite: the target contains the root transition

0. Confirm that the release that will pin `recovery-2` contains the root transition
   (`hikyo.dev/recovery-bridge/v3`). The target binary evaluates the statement, so the
   installed release needs no change first. Without it, step 1 strands every
   installation under the old root. Check the commit you will release:

   ```sh
   git grep -q 'hikyo.dev/recovery-bridge/v3' <commit> -- internal/releasetrust/bridge.go && echo present
   ```

## Owner prerequisite: rotate to recovery-2

Before any bridge can be used, and after the engineering check above passes. The owner
does all the signing. A second person, who holds no signing key, publishes the trust
asset in step 4 and merges the trust pull request (see [Roles and custody](#roles-and-custody)).
It is not a merge blocker, and agents do none of it.

The code enforces the order: while the trust root a binary embeds still pins
`recovery-1`, every routable bridge (`recovery-bridge/v2`, `recovery-bridge/v3` and `legacy-nightly-bridge/v2`)
still verifies and counts in the inventory, so every bundle loads and a security rollback
works, but it never routes a new admission and never resumes one (the journal is an
unauthenticated file). The refusal says "the trust root pins recovery-1,
and recovery bridges need the rotated recovery-2 root" and points here. The expiry-free
`legacy-nightly-bridge/v1` statements stay inert either way.

**Do not start step 1 with a release that lacks the root transition.** That release
strands every enrolled installation, and signing cannot repair it.

1. Rotate the trust root to `recovery-2` (new offline or hardware key, new root, new
   metadata and catalog). The second person merges that change. Then ship a release whose
   binary embeds that root. Installations
   keep their trust floor across the change. The metadata and catalog sequences must
   therefore be **higher** than the last ones published under `recovery-1`, and
   `highest_release_sequence` may not go down. Restarting at 1, or reusing a number,
   makes every installation refuse with `trust rollback refused` or `conflicting trust
   bytes at known sequence`. The new metadata must also keep listing every source release
   still in use. Step 6 under "Steps" refuses a source release that it does not list.
   In the same change that rotates `release/trust/root.json`, update the recovery key
   pinned in `install/upgrade-nightly.sh`: the key id, the public key file name and
   its SHA-256. The installer never downloads `root.json`, and
   `TestNightlyInstallerPinsTheTrustRootRecoveryKey` fails until the two agree.
   The installer's own fixtures in `install/upgrade-nightly_test.sh` name the key
   and its hash too, and its unknown-signer case uses `recovery-2`, so give that
   case another id.
2. Rotate the stable policy so it no longer lists the expiry-free
   `legacy-nightly-bridge/v1` digests (they leave the catalog with it). Do this before
   step 3: each `recovery-bridge` statement binds the stable policy digest of its
   workflow-signed releases, so a rotation after signing makes them no route and the
   ceremony has to run again.
3. Sign the `legacy-nightly-bridge/v2` statements and the `recovery-bridge/v3` statements
   with `recovery-2` (the steps below, with `RECOVERY_KEY` set to `recovery-2`).
4. The second person publishes the trust asset: the recovery-signed catalog, the bridge directories, and the
   recovery-signed bridge revocation list (sequence `SEQUENCE`: the published list's
   sequence plus one, or 1 when none was published; `recovery-revocations.json` and its
   `.sigstore.json`) as assets of the `trust` release. Until it is published the check
   gets a 404 and every bridge is bounded only by its signed `not_after`.

## Read first: constraints the rehearsal exposed

1. **`recovery-2` signs (R2, owner decision on #1422).** A verifier accepts a
   bridge only if it is signed by the recovery key pinned in its own binary. Rotate
   `recovery-2` in first, ship a release that pins it, and bridge into that
   release. `recovery-1` never signs the bridge. `RECOVERY_KEY` below is
   `recovery-2`.
2. **The stable policy is not re-signed during the bridge ceremony** (after the
   prerequisite rotation, step 2, which comes first). Statements of workflow-signed releases bind
   the stable policy digest. A policy that listed the statements would change that digest, so the
   bridges live only in a recovery-signed catalog and the policy file and its
   signature stay byte-identical. Metadata and catalog are re-signed as
   recovery-shaped files (next sequences, no `source_commit` or `release_tag`).
3. **A bridge stays in the catalog over the next stable release** while the recovery
   key signs the release metadata: `stable prepare` keeps the catalog's bridges
   exactly as they are. Its `not_after` still ends the route.
   Between the ceremony and that release, `install.sh` can refuse new stable
   installs with "trust rollback refused" (see
   [signed nightlies](signed-nightlies.md)). Run this ceremony close to the next
   release.
4. **Every bridge expires and can be revoked.** Statements are v3 with a signed
   `not_after`, at most 30 days after signing (author's default is 29 days 23
   hours). An expired bridge stops planning offline. A signed revocation list
   (below) withdraws a bridge earlier on instances that can reach the endpoint;
   unreachable falls back to the expiry, a bad answer refuses. Choose the window
   at the ceremony and log it. A lapsed bridge is re-signed with the steps under
   "Re-signing an expired bridge".
5. **Each end binds its own policy digest.** A release whose
   `release-manifest.json` has the `signing_key_id` `github-actions-stable` binds
   the SHA-256 of `stable-policy.json`; a legacy-signed release binds the SHA-256
   of `root.json`, in a root transition that of the target root. Both classes can
   be bridged while the runtime still accepts each release's signer.

Also required: no other stable-policy or release/trust change is pending
(`gh pr list -L 500 --state open` and `git log HEAD..origin/dev -- release/trust internal/releasetrust`
are clean), so the sequences below are exact.

## Roles and custody

- The owner holds the recovery key alone, offline or on hardware.
- Two-person custody split before the first use of `recovery-2`. The rotation to
  `recovery-2` and every ceremony that uses it need two people: the key holder signs
  offline and does not publish the trust asset or merge the trust pull request, and a
  second person publishes and merges but holds no signing key. This split is the
  [ADR's](../adr/stable-workflow-signing.md#recovery-bridges-1422) condition for ending
  solo custody. Nothing technical enforces it.
- A witness watches the signing steps and countersigns the ceremony log.
- **Online machine** (steps 0 to 3 and 6 to 8): network, `gh`, `go`, `jq`, `cosign`.
  It holds no key. **Offline signing machine** (steps 4 and 5): the key, `cosign`,
  `jq`, a checkout of the same commit and the public working files carried
  over on removable media. Nothing returns from the offline machine except public
  files (statements, signatures, metadata, catalog).
- **Hardware keys.** `sign`, `reauthorize` and `revoke` pass `RECOVERY_KEY` to
  `cosign sign-blob --key`, so a PIV or PKCS#11 hardware key works in place of a
  file path. That needs the separate Linux cosign build with the
  `pivkey`/`pkcs11key` tags, a `pkcs11:` key URI and a module path (the URI's
  `module-path` or `COSIGN_PKCS11_MODULE_PATH`); cosign handles the PIN prompt.
  KMS URIs are out of scope because they contradict offline custody. The authoring and verifier steps need only the public key.

## Steps

**Stop** if the prerequisites above are not met. Every check below can pass and the
signed bridge still cannot route an enrolled installation.

Set once (the private key is never copied, printed or placed in the repository):

```sh
export REPO=/path/to/reviewed/checkout        # clean checkout, commit recorded in the log
export RECOVERY_KEY=/path/to/offline/recovery.key   # or a cosign key URI (hardware)
export WORK=$(mktemp -d)                      # public working files only
export TARGET=                                # fill in: the target release's version, without the v
export SOURCE=1.0.0                           # the installed release to move; repeat the ceremony per release
cd "$REPO" && git rev-parse HEAD && git status --short   # expect the commit, no changes
cosign version | grep GitVersion              # record it; the pinned CI tool is cosign v3.1.3
```

0. (Online) Confirm nothing else is pending (expect no PRs and no commits listed):

   ```sh
   # --json files lists only each PR's first 100 files; also scan the PR titles by eye.
   gh pr list -R Hikyo-Org/Hikyo -L 500 --state open --json number,files --jq '.[] | select(any(.files[]?; .path | test("release/trust|stable-policy|internal/releasetrust"))) | .number'
   git fetch origin dev
   git log --oneline "$(git rev-parse HEAD)"..origin/dev -- release/trust internal/releasetrust
   ```

1. (Online) Confirm that the target release pins `recovery-2`, and that its trust
   root is the one in this checkout. The release build embeds that file. Expect
   `true` and no other output; anything else means stop:

   ```sh
   git fetch origin "refs/tags/v${TARGET}:refs/tags/v${TARGET}"
   git show "v${TARGET}:release/trust/root.json" | jq -e '.recovery.id == "recovery-2"'
   git show "v${TARGET}:release/trust/root.json" | cmp - release/trust/root.json
   ```

   Take the root that v$SOURCE installations record. It must hash to a different value
   than the root in this checkout. Record both digests in the ceremony log:

   ```sh
   git fetch origin "refs/tags/v${SOURCE}:refs/tags/v${SOURCE}"
   git show "v${SOURCE}:release/trust/root.json" > "$WORK/previous-root.json"
   jq -e '.recovery.id == "recovery-1"' "$WORK/previous-root.json"      # expect true
   export PREVIOUS_ROOT_SHA256=$(shasum -a 256 "$WORK/previous-root.json" | cut -d' ' -f1)
   echo "from $PREVIOUS_ROOT_SHA256"; shasum -a 256 release/trust/root.json
   ```

   An installation's control row holds the same digest as `release_root_digest`.

   Then download the published evidence for both releases. Steps 2 and 7
   authenticate it against the pinned root and the releases' own
   signatures (Sigstore, or the primary key for a legacy-signed release), and refuse
   anything unverified:

   ```sh
   for v in "$SOURCE" "$TARGET"; do
     mkdir -p "$WORK/rel-$v" && gh release download "v$v" -R Hikyo-Org/Hikyo -D "$WORK/rel-$v" \
       -p release-manifest.json -p release-manifest.sigstore.json -p release-candidate.json \
       -p upgrade-compatibility.json -p build-provenance.json -p build-provenance.json.sigstore.json
   done
   ```

2. (Online) Derive the unsigned statements from the published declarations.
   Expect two lines, `postgres <digest>` and `sqlite <digest>`; record both digests:

   ```sh
   scripts/release/recovery-bridge.sh author release/trust "$WORK/rel-$SOURCE" "$WORK/rel-$TARGET" "$WORK/statements" "" "$WORK/previous-root.json"
   ```

   The fifth argument is `NOT_AFTER`; the last one makes the statements root transitions
   (v3). Without it the command writes v2 statements, which cannot move an
   installation to another root.

   `NOT_AFTER` is a canonical UTC RFC 3339 time (for example `2026-12-24T00:00:00Z`)
   at most 30 days away; leave it empty (`""`) for 29 days 23 hours from now. It is signed into
   both statements. Record the chosen window in the ceremony log. The verifier
   refuses a `not_after` that is past or more than 30 days from the verification
   time, so verify close to signing.

3. (Online, and again on the offline machine) Run the independent verifier on the
   **unsigned** statements before anything is signed. jq re-derives every field
   from the two published declarations and compares each statement, normalized
   with `jq -S`. Expect `All checks passed.` Any `FAIL` means stop and keep the log:

   ```sh
   scripts/release/verify-recovery-bridge.sh unsigned release/trust "$WORK/statements" "$WORK/rel-$SOURCE" "$WORK/rel-$TARGET" "$PREVIOUS_ROOT_SHA256"
   ```

   With the previous root's digest the verifier demands v3 statements that name exactly
   that root and the pinned one. Without it, it demands v2.

   Also review the statements by eye (version, sequence, commit, schema digests,
   both root digests, `"mode": "maintenance"`). Do not sign anything the review does not explain.

4. (Offline) Sign each statement (prompts for the key password or PIN; expect
   `signed <digest>` twice):

   ```sh
   scripts/release/recovery-bridge.sh sign "$RECOVERY_KEY" "$WORK/statements"
   ```

5. (Offline) Produce the recovery-shaped trust tree (new sequences, bridges listed,
   policy untouched). It is built in a new `new-trust.partial.XXXXXX` folder and
   renamed only when both signatures succeed. Nothing else beside `new-trust` is
   touched; a killed run's staging folder stays for you to remove. The run refuses a
   trust tree that holds a symlink, a `new-trust` inside the trust tree and a `..` in
   either path. Run one
   ceremony at a time on a workspace nobody else writes to: `sh` has no portable
   rename that refuses an existing target, so the run rechecks `new-trust` just before
   renaming and fails loudly if another process created it, but cannot close that last
   gap. Expect `new trust tree: ...`:

   ```sh
   scripts/release/recovery-bridge.sh reauthorize "$RECOVERY_KEY" release/trust "$WORK/statements" "$WORK/new-trust"
   # A re-sign appends the lapsed digests, so they leave the catalog with the new statements:
   # reauthorize ... "$WORK/new-trust" <lapsed-digest>...
   ```

6. (Online) Run the full independent verifier on the signed proposal. Besides the
   step 3 derivation it checks the signatures, digests, sequences, that only
   metadata, catalog, their signatures and `bridges/` changed, and that the policy
   is byte-identical. Expect `All checks passed.` and exit 0:

   ```sh
   scripts/release/verify-recovery-bridge.sh proposal release/trust "$WORK/new-trust" "$WORK/rel-$SOURCE" "$WORK/rel-$TARGET" "$PREVIOUS_ROOT_SHA256"
   ```

7. (Online) Prove an operator can consume it (expect `releases` 2 and `bridges` equal to the base catalog's bridges plus the two new ones):

   ```sh
   scripts/release/recovery-bridge.sh assemble "$WORK/new-trust" "$WORK/bundle" "$WORK/rel-$SOURCE" "$WORK/rel-$TARGET"
   jq -c '{releases: (.releases|length), bridges: (.bridges|length)}' "$WORK/bundle/index.json"
   ```

8. (Online) Hand over only public files: copy `metadata.json`,
   `metadata.sigstore.json`, `catalog.json`, `catalog.sigstore.json` and `bridges/`
   from `$WORK/new-trust` into a branch of `release/trust/` and open a pull
   request. A second person first runs step 1 (their own download of the proofs and their own previous root digest), then re-runs step 6 against that branch, using the
   pre-ceremony tree from the base branch as the base and the step 1 proofs
   (`$WORK/rel-$SOURCE`, `$WORK/rel-$TARGET`, downloaded again independently):

   ```sh
   git fetch origin dev <proposal-branch>
   base=$(git merge-base origin/dev origin/<proposal-branch>)
   git worktree add "$WORK/base" "$base"
   git diff --quiet "$base" origin/dev -- release/trust   # nonzero: dev changed the trust tree, rebase the proposal and stop
   git checkout --detach origin/<proposal-branch>
   # Only release/trust may change; the verifier is the base's own, never the proposal's.
   test -z "$(git diff --name-only "$base" HEAD | grep -v '^release/trust/')" || { echo 'proposal touches files outside release/trust'; false; }
   "$WORK/base/scripts/release/verify-recovery-bridge.sh" proposal "$WORK/base/release/trust" release/trust "$WORK/rel-$SOURCE" "$WORK/rel-$TARGET" "$PREVIOUS_ROOT_SHA256"
   ```

   The base is the proposal's merge base with `dev`, not the moving tip of `dev`,
   so the check stays valid after `dev` advances, provided the `git diff --quiet` line above
   shows that `dev` has not changed `release/trust` since that base. The verifier is the merge gate
   for that pull request; it refuses any file outside the four metadata and
   catalog files and the new bridge directories (two files each), any symlink,
   unreadable or empty directory, unusual file name or duplicate JSON key. Do not
   add `BRIDGES.md` or any other file to the trust pull request; if a record there
   must change, do it in a separate pull request after the trust one merges.

For every other source release, repeat steps 0 to 8 of this section with a new `$WORK`
and the next `SOURCE`:

- Start after the previous trust pull request has merged, because each run raises the
  sequences by one. The new catalog keeps the earlier statements.
- First check out the `dev` commit that contains that merge in `$REPO`. Otherwise step 0
  lists it as pending and the run stops.
- After each merge, publish the `trust` release asset again (step 4 of the owner
  prerequisite). Until then operators of that source release cannot download their
  statements.

## Ceremony log (one per source release; fill in; attach the public part to #1560, or commit it in a separate docs-only pull request, never in the trust pull request)

```text
date/time (UTC):            location:
owner:                      witness:
checkout commit:            cosign version:
open trust PRs / commits:   none pending (step 0 output pasted)
recovery key id and public-key sha256:
target version:             step 1 target check: true (pasted)
previous root sha256:       pinned root sha256:
source version:             source manifest sha256:     target manifest sha256:
statement digests:          sqlite=...   postgres=...
step 3 verifier output:     All checks passed. (pasted, before signing)
metadata sequence:          before      after      (before + 1)
catalog sequence:           before      after      (before + 1)
step 6 verifier output:     All checks passed. (pasted)
key returned to custody at (time):
owner signature:            witness signature:
```

## Revocation

Revocation is a new recovery-signed snapshot that drops the bridge. It accepts
only recovery-only bridges (a digest the stable policy lists needs a policy
rotation and is refused), and its output is checked by the verifier:

```sh
scripts/release/recovery-bridge.sh revoke "$RECOVERY_KEY" "$WORK/new-trust" "$WORK/revoked" <digest>...
scripts/release/verify-recovery-bridge.sh revocation "$WORK/new-trust" "$WORK/revoked" <digest>...
```

It bumps both sequences, removes the digests from the catalog and deletes their
files. Like step 5, it builds in a new `revoked.partial.XXXXXX` folder and renames it
only when both signatures succeed, leaves a killed run's folder for you to remove,
refuses the same paths and needs the same one-operator workspace. This binds instances and bundles that use the new snapshot, not an older
bundle already in an operator's hands: use the revocation list for those. Keep a revoked
digest in every later list: dropping it before its bridge expires reauthorizes the bridge
(see the verifier's `--reauthorize` below).

## Revocation list (apply-time)

Sign and publish the list with the recovery key, then verify it. `SEQUENCE` is the
published list's sequence plus one (1 for the first), `PRIOR` the published
sequence (0 if none). Publish `recovery-revocations.json` and
`recovery-revocations.sigstore.json` as assets of the fixed `trust` release in
`Hikyo-Org/Hikyo`, which is the default endpoint
(`https://github.com/Hikyo-Org/Hikyo/releases/download/trust/recovery-revocations`
plus `.json` and `.sigstore.json`; operators may mirror it with
`HIKYO_UPGRADE_REVOCATION_URL`). The owner signs the list
offline, and the second person uploads or replaces those assets; agents never publish them. Clients follow GitHub's
redirect to its asset hosts only. Publish the first list (sequence 1) with the
bridge so a revocation can later reach hosts that fetch it. Until the assets exist
the endpoint answers 404, which counts as no answer (like an unreachable endpoint):
a route through an unexpired bridge plans with a logged warning and the signed
`not_after` is the only limit. A list that is present but invalid (bad signature,
malformed, wrong root, signature missing or not retrievable for any reason) still
refuses, and so does a reply that began but is unusable, such as a malformed header; a
timeout still counts as no answer. A server that refuses the TLS handshake or presents a
certificate that does not verify has answered, and the route is refused. A reset, EOF or timeout
during the handshake counts as unreachable. A mirror URL must be an https URL with an asset path
that does not end in `/`, without credentials, a query or a fragment. Every bridge, the legacy
nightly one included, carries a `not_after`:

```sh
gh release download trust -R Hikyo-Org/Hikyo -p recovery-revocations.json -p recovery-revocations.sigstore.json -D "$WORK/published-list"   # skip for the first list
scripts/release/recovery-bridge.sh revocation-list "$RECOVERY_KEY" "$WORK/new-trust" <SEQUENCE> "$WORK/list" <digest>...
scripts/release/verify-recovery-bridge.sh revocation-list "$WORK/new-trust" "$WORK/list" <PRIOR> "$(shasum -a 256 release/trust/root.json | cut -d' ' -f1)" "$(shasum -a 256 release/trust/$(jq -r .recovery.public_key release/trust/root.json) | cut -d' ' -f1)" "$WORK/published-list" [--reauthorize <digest>]... [--prior-root <sha256> --prior-root-file <file> --prior-recovery-key <file>]   # none instead of "$WORK/published-list" for the first list; the pin only after a root rotation
scripts/release/recovery-bridge.sh check-revocations "$WORK/new-trust" "$WORK/state" "$WORK/list" <digest>...
```

The verifier always takes the published list folder. Pass `none` in its place only for the
first list (`PRIOR` 0); with any other `PRIOR` it refuses `none`. It checks the published
list has the same fields as a new list, a sequence of `PRIOR`, a `trust_root_sha256` of 64
lowercase hex and revoked digests of 64 lowercase hex. Without a pin it must be bound to the
pinned root and its recovery signature must verify with the pinned key. A list published
before a root rotation is bound to the old root and refused unless you pin that root with
`--prior-root`, `--prior-root-file` and `--prior-recovery-key`. `$REV` is the last commit
whose `release/trust/root.json` hashes to the published list's `trust_root_sha256`; take
both files from it:

```sh
PRIOR_ROOT=$(jq -r .trust_root_sha256 "$WORK/published-list/recovery-revocations.json")
REV=$(git log --format=%H -- release/trust/root.json | while read -r c; do [ "$(git show "${c}:release/trust/root.json" | shasum -a 256 | cut -d' ' -f1)" = "$PRIOR_ROOT" ] && { echo "$c"; break; }; done)
git show "${REV:?no commit carries the trust_root_sha256 of the published list}:release/trust/root.json" >"$WORK/prior-root.json"
git show "${REV:?no commit carries the trust_root_sha256 of the published list}:release/trust/$(jq -r .recovery.public_key "$WORK/prior-root.json")" >"$WORK/prior-recovery.pub"
# then pass: --prior-root "$PRIOR_ROOT" --prior-root-file "$WORK/prior-root.json" --prior-recovery-key "$WORK/prior-recovery.pub"
```

The file must hash to `--prior-root` and the key to the file's `recovery.sha256`, so a key
the old root does not name is refused; the list must be bound to that root and its signature
must verify with that key. The pin is refused for a list under the pinned root, with `none`,
and when any of the three is missing. The pin trusts the commit you pick: after a rotation
caused by a compromised recovery key, the old key's signature proves nothing, so also compare
the published list with the history of the `trust` release asset before you pass the pin.

A new list that drops a digest whose bridge has not expired reauthorizes that bridge, so the verifier
refuses it unless `--reauthorize <digest>` names it, which needs owner approval; a
`--reauthorize` that names a digest the new list does not drop is refused too. A digest
counts as not expired when it has no catalogued statement, when its statement's bytes do not
hash to it, or when the statement has no `not_after`.

The list is signed by the pinned recovery key and bound to the root, so a host
compromise can withhold it but not forge or redirect it. The last two verifier
arguments pin the committed root and recovery key (take them from the committed
tree, not from a proposal). An instance that has stored a list under a trust root refuses
a lower sequence and a different list at the same sequence under that root. An instance
that has stored nothing under the root (a v1.0.0 install applying the bridge) cannot tell
a replay by sequence,
so the list carries a signed `issued_at`: anything older than 7 days is stale and
behaves like an unreachable endpoint (the bridge's own `not_after` decides; the
list's entries still apply). Sign a list when a bridge is published and again
whenever something is revoked, never on a schedule: freshness buys no security,
because whoever controls the endpoint can already force the unreachable path and
fall back to `not_after`, and a stale list's revocations still apply, so a stale
list only makes the recorded outcome (`stale-fell-back-to-expiry`) honest. The
verifier refuses a list dated in the future and a list older than the newest
catalogued bridge it covers (that bridge's `not_after` minus 30 days), and has no
other age limit. Residual: a host can replay an older validly signed list to such
an instance, delaying a newer revocation until the bridge's `not_after`. Two binaries
pinning different roots on one state directory do not widen that residual: each root keeps
its own floor record, so a run under root A that stores its list leaves root B's floor as
it was, and B then refuses (off, unreachable, or a list below B's floor) until it fetches a
list at or above its own floor. `check-revocations`
runs the real checker against a local list directory (`-` for the unreachable case).

Operator recovery for stored state: an installation keeps the last accepted list in
`HIKYO_UPGRADE_STATE_DIR/bridge-revocations-store.json` (one file, fsynced and replaced by one
rename); `hikyo upgrade` and native security maintenance, which run as root, keep theirs in
root's private folder (`/var/lib/hikyo-upgrader` by default) instead. Stored state that exists but does not verify refuses bridge routes under `off`, with an
unreachable endpoint (a security rollback is never blocked); a verified list, whatever its age, not below this trust root's sequence floor (`bridge-revocations-floor.json`, one record per trust root, raised only by a list stored under that root; an unreadable file refuses), replaces it; at the floor's sequence it must be the list the floor records. Lists are signed only at publication and on
revocation, so the list the endpoint serves is often old: it still replaces the state and is reported `stale`. The floor is enforced whenever it exists: a removed store, or a store behind the floor, is unusable too. When the
endpoint is unreachable, reach it again so the list it serves replaces the state. Otherwise stop the service and
remove that file and the floor record as an explicit operator action, accepting that revocations known only to
that state are lost and that, without the floor (it holds every trust root's floor), the next check accepts any validly signed list the endpoint
serves, even an older one (an old list is only reported `stale`). A list bound to another (older) trust root is unusable too until a verified
list for this root replaces it. The fetcher honors `HTTPS_PROXY` and `NO_PROXY` (`hikyo upgrade` and the native security path read them
only from the host's `hikyo.env`); the signature, not the path, is the authority.

Expiry and revocation govern admission, not an upgrade already admitted. An
upgrade admitted before `not_after` can resume and finish after it: a resume
checks that the journaled route digest belongs to a valid path in the
authenticated graph, ignoring expiry (it does not re-run the route search, which
could pick another route once other bridges have lapsed or been revoked). A bridge
revoked since the admission still refuses the forward resume. A security rollback
checks the journaled route the same way and is never blocked by expiry or
revocation: it returns to the journaled source whatever the bridge's state.
Re-sign an expired bridge only for installations that have not been admitted yet.

## Legacy nightly bridge

A pre-ledger database records no trust root, so it needs no root transition. The
bridge still needs the rotated `recovery-2` root, so it waits for the same prerequisite.

The legacy nightly bridge (`hikyo.dev/legacy-nightly-bridge/v2`) expires like every
other bridge, so a signing ceremony for it includes choosing its `not_after`: the
owner picks a canonical UTC instant at most 30 days after signing and passes it as
`scripts/release/nightly legacy-bridges --not-after ...`; the tool refuses a missing,
past, non-canonical or longer-than-30-day value. The owner's offline steps: author
the unsigned statements with that command, move each into its own directory (below),
sign each with `recovery-bridge.sh sign`
(with `RECOVERY_KEY` set to `recovery-2`, after the rotation; a build whose root still pins
`recovery-1` refuses every routable bridge, legacy `v2` included, and the recovery key never
leaves the signing machine), catalogue the digests with
`recovery-bridge.sh reauthorize`, and sign the first revocation list with them. The second
person publishes them. A
lapsed legacy bridge is re-authored with a new `--not-after` and re-signed the same
way; the new statement is a new digest on the same pair, and the old one is dropped
from the catalog in the same step (a revoked or lapsed statement and its replacement
may share a pair only while the revocation list names the old one). The committed `v1`
digests are policy-listed, so they cannot be dropped without a policy rotation. Rotating
the policy is an owner step (a tidy-up, not a merge or release blocker), done before any
`recovery-bridge` statement is signed (prerequisite step 2): until then the runtime
loads the `v1` statements as verified but always expired, so they count in the inventory,
every bundle still loads, and no legacy-nightly route plans through them. The rehearsal does
not yet cover this path with a legacy statement; the generator and the verifier's age
selector do. Agents never sign or publish; repository fixtures use throwaway keys. The
expiry-free `legacy-nightly-bridge/v1` statements in the committed catalog stay unusable
until the owner rotates the policy and then re-signs `v2` statements. The revocation-list verifier counts these
statements' `not_after` toward its freshness bound, but it does not re-derive them
(the generator and the signer's review do).

The generator writes flat files named `<digest>.json`, where the digest is the file's
SHA-256. `sign` and `reauthorize` read `<digest>/statement.json` instead and stop at
the flat layout (`no statement.json`). Copy the bytes unchanged: `reauthorize` refuses a
directory whose name is not the statement's digest.

```sh
go run ./scripts/release/nightly legacy-bridges --trust release/trust \
  --directory <signed nightly download> --not-after <NOT_AFTER> --out "$WORK/legacy"
for f in "$WORK"/legacy/*.json; do
  d="$WORK/legacy-statements/$(basename "$f" .json)"
  mkdir -p "$d" && cp "$f" "$d/statement.json"
done
scripts/release/recovery-bridge.sh sign "$RECOVERY_KEY" "$WORK/legacy-statements"
```

## Re-signing an expired bridge

When `not_after` is near or has passed, repeat steps 1 to 6 against the same
published proofs with a fresh window (the `NOT_AFTER` argument of `author`), signed with
`recovery-2`, and pass the lapsed digests to step 5 so `reauthorize` removes
them from the catalog and the tree. The new statement has a new digest, so it is
a new catalog entry; leaving the old one beside it puts two bridges on one pair
and the verifier refuses that tree. A bundle that already holds the lapsed bridge
keeps planning other routes: an expired or revoked bridge is skipped, not fatal. It still
controls its pair, though: the ordinary edge it overrode does not come back, so that pair has no
route until the re-signed bridge is in the catalog.

## Using the bridge (operators)

Operators follow [manual upgrades](manual-upgrades.md): assemble the bundle
(step 7) for `HIKYO_UPGRADE_BUNDLE`, take the pre-upgrade backup, and provide the
operator attestation. A bridge always requires maintenance mode and the
attestation; it is never applied automatically. A root transition has more rules for the
operator: see [moving to a new release root](manual-upgrades.md#moving-to-a-new-release-root).

## Rehearsal

```sh
scripts/release/recovery-bridge-rehearsal.sh [PROOFS_DIR]
```

v1.1.0 is a stand-in for the target release here: it cannot be the real target, because it
pins `recovery-1`. The rehearsal does not run the step 1 target check or the legacy
layout conversion.

It generates a throwaway key and re-roots a copy of the committed trust tree
under it, runs steps 2 to 7 plus the root transition form and revocation against the real published
v1.0.0 and v1.1.0 proofs (authenticated by their own Sigstore signatures, never
re-signed), and checks that the verifier refuses each tampering by the check that targets
it: statements edited, mis-derived, missing, unsigned or signed by another key;
a policy edited to list a bridge; validly signed metadata or catalog edits, skipped
sequences, dropped base files, swapped recovery keys; symlinks, extra files or empty
directories, unusual file names, unreadable directories, duplicate JSON keys; and a
properly signed and catalogued statement with one wrong field (caught by the
re-derivation alone); expired, missing, malformed, impossible, offset and over-30-day
`not_after` values and a v1 downgrade; and the revocation list (bad signature, older
sequence, another root, unsorted, edited after signing, a list under an old root without a
pin or with a wrong, partial or mismatched root file and key) plus the real checker's
unreachable fallback, revocation, offline memory, rollback refusal and bad-signature
refusal. The rehearsal also covers the production shape (two legacy
bridges plus two new). It also checks that revoking a policy-listed bridge is
refused.
