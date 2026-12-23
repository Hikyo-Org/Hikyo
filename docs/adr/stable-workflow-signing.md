# Stable workflow signing and reviewed publication

Decision date: 2026-09-08. Owner authorized implementation of the combined
SOPS/OpenBao release model while delaying 1.0 for design work. This amendment
becomes operative with the implementation merge and explicit recovery-signed
policy activation. Implementation alone does not activate trust or release 1.0.

This amends the stable-signing custody and ceremony portions of
[OSS mechanics](oss-mechanics.md), [system architecture](system-architecture.md)
and [signed upgrade compatibility](signed-upgrade-compatibility.md). Other
artifact, compatibility, recovery-root and fail-closed requirements remain.

## Decision

> **Owner-locked declared amendment (2026-11-02, [#1124](https://github.com/Hikyo-Org/Hikyo/issues/1124), decisions DEC-14 and DEC-15 in the [post-quantum migration ADR](./post-quantum-migration.md#decision-register); originating record: [PR #714](https://github.com/Hikyo-Org/Hikyo/pull/714), merged, and the owner's 2026-09-08 decision; this ADR has no grilling issue, so no ticket is reopened; operative only when the pull request implementing [#1132](https://github.com/Hikyo-Org/Hikyo/issues/1132) ([#1192](https://github.com/Hikyo-Org/Hikyo/pull/1192)) merges). Independent adversarial review is required; cross-provider review is SKIPPED by explicit owner instruction (2026-11-02) and is not CLEAN.** Trust documents (root, metadata, catalog, stable policy, nightly policies, bridges) gain a PQ-capable form valid only when the pinned required signature set verifies; progression is sequence-only; a PQ authenticity claim is made only after a persisted verification that required every algorithm. How PQ keys first reach existing installs is unsolved and is a #1132 feasibility question: the claim stays HOLD until #1132 closes or registers every binary-replacement path, and the nightly track and image replacement have no PQ signer. Stable ML-DSA signatures would come from a maintainer-held key at the local publish step, not from keyless CI; keyless signing is unchanged and stays a classical exception. Backup custody landed as the 2026-11-02 banner on that ADR's custody section.
>
> **Implementation note ([#1132](https://github.com/Hikyo-Org/Hikyo/issues/1132), not owner-locked, neutral on outcome):** the implementing pull request adds readers, verifiers and nonproduction test fixtures only. It activates no signer, root, key or trust file and makes no shipping path require a PQ signature. Its design choices are not part of this amendment and are open to the reviewer and the owner: a recovery-signed keyset of release keys, separate recovery and release signer roles, and a PQ verification record kept apart from the classical floor (persisting it on a host is not built). The last sentence of the amendment text refers to the custody section of signed upgrade compatibility. See the [#1132 handoff](../handoff/1132-release-verifiers.md).

> **Weakening amendment (2026-12-23, limited exception to the end of solo custody; ticket [#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422), where the owner made the original decision on 2026-11-24, custody task [#1559](https://github.com/Hikyo-Org/Hikyo/issues/1559); operative when its pull request merges, which must not happen before its 14-day [public notice](https://github.com/Hikyo-Org/Hikyo/blob/dev/docs/governance-notices.md) closes, every objection is answered, and [#2057](https://github.com/Hikyo-Org/Hikyo/pull/2057) and the [amendment that has the 1.2 releases signed by the workflow](#accepted-limitations-and-alternatives) are in force).** Author `claude-opus-5-6`, independent review by `claude-opus-5-5`, a different model of the same provider. Cross-provider review was SKIPPED and is not CLEAN. The owner accepted the weakening and this scope on 2026-12-23 at about 08:44 UTC, with the text of commit `b973b9429`. This is the owner's second acceptance. It replaces the first one, given earlier on 2026-12-23 (Amsterdam time), before a rehearsal showed what containers with unattended upgrades do, and before this text said that servers with automatic security updates install urgent 1.2.x fixes by themselves. See [the exception](#one-person-releases-until-31-march-2027). [The honest statement](./hosted-service.md#the-honest-statement-documentation-requirement) changes with it.

> **Weakening amendment (2026-12-22, the 1.2 release line is workflow-signed; ticket [#33](https://github.com/Hikyo-Org/Hikyo/issues/33), reopened: the originating ticket of the OSS mechanics signing rules that this ADR amends, because this ADR has no ticket of its own; operative when its pull request merges, which must not happen before its 14-day [public notice](https://github.com/Hikyo-Org/Hikyo/blob/dev/docs/governance-notices.md) closes, or before the governance amendment [#2057](https://github.com/Hikyo-Org/Hikyo/pull/2057) is in force).** It covers 1.2.0, which is the next stable release, and its patch releases (1.2.x). For them it replaces the primary-key signing of the 2026-12-17 amendment below. The release workflow signs these releases, as this ADR decides, and they keep the `recovery-1` root. The rest of the 2026-12-17 amendment stays in force for the v1.0/v1.1 trust-compatibility period. See [the paragraph on the 1.2 release line](#accepted-limitations-and-alternatives).
>
> *What gets weaker:* operators of v1.0.0 and v1.1.0 lose the automatic check of each of these releases against a key that is kept outside GitHub. Their own verifier refuses the release, and the newer verifier that installs it does not require the recovery signature. They can still check by hand that the manifest is the one listed in the metadata that `recovery-1` signed, and that the binary they start is the one that manifest lists. Without that step, a compromised release workflow alone is enough to get a forged release onto an installation that follows the manual upgrade. A container with unattended upgrades leaves no time for that check: it upgrades by itself as soon as it starts with such an image. Its operator loses the check by hand as well, unless they pin the image to a digest.
>
> *Review record:* author `claude-opus-5-6`. Independent adversarial reviews by `claude-opus-5-5`, a different model of the same provider: three of the one-release text, then one of the wider scope. The first classified the amendment as not weakening, the second and third as weakening. It is treated as weakening. Cross-provider review was SKIPPED (owner policy 2026-11-02) and is not CLEAN. [The honest statement](./hosted-service.md#the-honest-statement-documentation-requirement) changes with it. The owner accepted the weakening and this scope on 2026-12-23 at about 08:44 UTC, with the text of commit `87f39cd1b`. That includes that a release is available at once, and that containers with unattended upgrades install it by themselves. This is the owner's second acceptance. It replaces the first one, given earlier on 2026-12-23 (Amsterdam time), before it was known what those containers do.

> **Owner-locked amendment (2026-12-17, option 3, Rekor shard rotation; its primary-key signing is replaced for the 1.2 release line by the amendment above; [PR #1945](https://github.com/Hikyo-Org/Hikyo/pull/1945)). Independent adversarial review was done; cross-provider review was SKIPPED (owner policy 2026-11-02) and is not CLEAN.** While v1.0.0 and v1.1.0 are supported, the stable policy stays on the frozen Rekor shard, stable releases are signed with the primary key instead of keyless, and main's metadata and catalog are recovery-signed. See [the shard rotation paragraph](#accepted-limitations-and-alternatives) under accepted limitations.

Use GitHub OIDC and Cosign keyless signatures for ordinary stable releases.
Build a complete signed draft under the exact immutable tag and source commit.
Publish through a separate local helper from clean current main only after the maintainer
reviews the draft and supplies its exact manifest SHA-256. Verify public bytes
again after publication. Record the release's signed metadata/catalog on main
before building the next version.

The existing recovery root authorizes a stable policy once. That policy pins
the repository and owner numeric identities, OIDC issuer, workflow path, stable
tag pattern, hosted runner identity, Fulcio/Rekor trust material and checkpoint
origin, SCT requirement and minimum release sequence. It binds the primary-key,
nightly-policy and bridge inventories. Routine workflow identity cannot grant
itself recovery authority, replace those inventories or authorize a new policy.

Keep the existing pinned root and online encrypted local recovery custody.
The previous offline/removable-media requirement is superseded for this flow.
Vaultwarden and an independently recoverable encrypted backup replace the need
for multiple USB copies. Custody has not been migrated or backed up by this
implementation; the operator must verify recovery before activation.

## Signed evidence and authority

The stable candidate names `github-actions-stable` and `stable-policy.json`.
Its canonical bytes and exact source commit enter the signed manifest. All
artifacts receive authenticated hashes and signatures. The manifest includes
the recovery-signed policy, its trusted root and the signed build-provenance
statement. Metadata and catalog are separate signed envelopes to avoid a
circular manifest hash. The catalog binds the exact stable policy digest.

Verifiers authenticate recovery delegation before accepting workflow signatures.
Certificates and transparency evidence must match the pinned identity and exact
tag/commit. Metadata and catalog sequence floors detect rollback and same-height
equivocation. Newly published metadata may advance a canonical baseline before
the trust-promotion PR merges, but cannot lower locally remembered floors.
Historical verification uses current authorization and revocation, rather than
letting old envelopes restore withdrawn authority.

Nightly signing keeps its distinct constrained policy. Historical keyed releases
retain their primary-key range/revocation semantics. Installers authenticate
standalone verifier bytes before execution. Runtime update, bundle assembly and
the release CLI share stable trust rules and rollback-state encoding/locking.
Older binaries that do not implement the new policy require an authenticated
verifier/runtime update before they can consume these releases.

The chart's optional keyless admission policy pins issuer, workflow/tag identity
and Rekor verification. It does not independently enforce every numeric identity,
SCT and checkpoint constraint of Hikyo's Go verifier. Full release verification
and the production bundle boundary remain required.

## Publication boundary

Build runs in GitHub Actions; publication runs on the maintainer's online Mac
using the existing administrator `gh` login. Build requires a cryptographically
verified signed tag on main history and green exact-commit main CI. The
operator helper additionally requires the current main tip when creating a tag. Publication accepts
only an exact reviewed manifest hash, rechecks tag/CI, verifies the full draft and
actual OCI signatures, and compares the asset inventory again immediately before
publishing. GitHub immutable releases lock the result. Post-publication download
verification must succeed. Retrying an already public immutable release verifies
the same bytes without modifying them.

The release workflow has GitHub publication permissions to stage drafts. The
human gate is enforced by reviewed workflow behavior, not cryptographic
two-person separation or a build token incapable of publishing. One maintainer may
approve their own source changes. From release 1.2 on, the project's rule is that a
second person without the key publishes, see the
[custody split](#recovery-bridges-1422) and its one exception. Nothing technical
enforces it. Protected workflow changes and GitHub account security
are essential; compromise of that authority is an accepted material risk.

The immutable-release settings endpoint requires repository Administration:read,
which GitHub's built-in workflow token cannot receive. Running publication with
the existing operator login avoids a new stored PAT or a second GitHub App. The
helper checks the live setting before mutation and verifies the public release's
immutable status afterward; it does not alter repository settings.

## Recovery bridges (#1422)

> The bridge from v1.0.0 to v1.1.0 below is replaced by a direct edge from v1.0.0 to 1.2.0
> (2026-12-22, see [accepted limitations](#accepted-limitations-and-alternatives)). The rules for bridges stay.

**Owner decisions 2026-11-24 on #1422.** Existing v1.0.0 installations have no
ordinary edge to v1.1.0, so the owner chose a recovery-signed bridge per engine
(option B), signed with a rotated `recovery-2` (R2), with signed expiry and an
apply-time revocation list (options (a) and (c) on
[#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422)). Custody and review:

- **R2:** a new offline or hardware key `recovery-2` is rotated in first and a
  release that pins it ships. The bridge target is that release, and only
  `recovery-2` signs the bridge. The `recovery-1` exception is not extended to
  bridges, and the verifier enforces it: under a root that pins `recovery-1` every routable
  bridge (`recovery-bridge/v2` and `legacy-nightly-bridge/v2`) verifies and counts, so
  bundles load and a security rollback is unaffected, but it never routes a new
  admission or resumes one, and the refusal names the owner prerequisite in the runbook (rotate to
  `recovery-2`, sign with it, publish). The inert expiry-free
  `legacy-nightly-bridge/v1` statements load, always expired. The owner holds the key alone and every signing is witnessed and logged
  ([ceremony runbook](../operations/recovery-bridge-ceremony.md), #1560).
  Solo custody ends before 1.2: signing (the key holder, offline) and publishing
  the trust asset and merging the trust pull request (a second person without the
  key) must be separate people by then. The only exception is
  [One-person releases until 31 March 2027](#one-person-releases-until-31-march-2027).
- An independent verifier (`scripts/release/verify-recovery-bridge.sh`, jq,
  cosign and sha256 only, no shared code with the authoring tool) re-derives every
  statement field from the published declarations and compares bytes and digests.
  It is the merge gate for the trust pull request.
- **Signed expiry (a).** A bridge statement is
  `hikyo.dev/recovery-bridge/v2` with a required canonical-UTC `not_after`, at most
  30 days after signing. The gate compares it with the host clock at plan time,
  offline and without a grace period. An expired bridge drops out of route
  planning, not out of snapshot loading, so ordinary routes and the complete
  bridge inventory check are unaffected. The runtime never routes an
  expiry-free statement: the recovery v1 form is refused, and the legacy nightly bridge v1
  form verifies as an always-expired bridge (see the legacy nightly bridge decision below).
  Admission also rejects a `not_after` more than 30 days plus one hour of clock skew
  ahead of the host clock, so the bound holds at runtime and not only where it is signed. A lapsed bridge is replaced by authoring
  and signing a new statement with `recovery-2` and removing the old digest from
  the catalog in the same step (the re-sign path in the runbook; the verifier
  refuses a new bridge whose engine, source and target pair is still catalogued).
- **Revocation list (c).** Before a plan that uses a bridge is applied, the gate
  fetches the list (schema `hikyo.dev/recovery-revocations/v1`): a sequenced list of revoked
  statement digests, signed by the pinned recovery key and bound to the pinned
  root, so the endpoint is only a transport. Once an installation has stored a list, its persisted
  sequence floor refuses a lower sequence and a different list at the same
  sequence. On an installation that has stored nothing (every v1.0.0 install
  at its first bridge apply) the floor cannot tell a replay, so each list also
  carries a signed `issued_at`: a list older than 7 days is `stale`, never
  `checked`, and falls back to the signed expiry like an unreachable endpoint
  (its entries still apply). The list is signed when a bridge is published and
  whenever something is revoked, never on a schedule: the offline recovery key
  is not exercised weekly because freshness buys no security (an endpoint
  controller can force the unreachable path anyway, and stale entries still
  apply). The residual is an endpoint that replays an older validly signed list
  to such an installation, delaying a newer revocation until `not_after`. The
  verifier refuses a future-dated list and one older than the newest bridge it
  covers. If the endpoint is unreachable (DNS, dial or timeout, HTTP
  502, 503 or 504), the check falls back to the signed expiry and the last
  verified list, and records that locally. A reachable but invalid answer (other
  status, a body cut short, oversized body, bad signature, wrong root, older
  sequence, a redirect, certificate error) fails closed. So does a reply that began but is
  unusable (not HTTP, a malformed header, cut off in the headers), unless it timed out. A
  reset or EOF before any response is no
  answer (unreachable) unless it is a TLS or certificate failure; each redirect starts over,
  and a proxy that refuses CONNECT is no answer. `HIKYO_UPGRADE_REVOCATION_CHECK=off` is the explicit
  operator opt-out, and `HIKYO_UPGRADE_REVOCATION_URL` points at a mirror (https with an asset path not ending in `/`, without credentials, a query or a fragment).
  The default endpoint is the two assets `recovery-revocations.json` and
  `recovery-revocations.sigstore.json` of the fixed `trust` release in
  `Hikyo-Org/Hikyo` (a stable GitHub release download URL). Publishing or
  replacing those assets is part of the owner's signing step; agents never
  publish them. GitHub serves release assets by redirect, so the fetcher follows
  at most two redirects, each to https on `github.com`,
  `objects.githubusercontent.com` or `release-assets.githubusercontent.com`; any
  other redirect is a reachable but invalid answer. A 404 for the list asset
  (nothing published yet) is no answer, like an unreachable endpoint: the route plans, a
  warning is logged, and the signed `not_after` is the limit; a 404 at the end of a
  redirect is judged the same way. A list that is
  present without its signature (a 404, any other error or no answer for the
  `.sigstore.json` asset), badly signed, malformed or bound to another root fails closed. Once a list is stored, an absent
  list falls back to the stored list and its sequence floor. The signature, not the
  host, is the authority. A 429 or any other unlisted status stays a reachable but
  invalid answer and fails closed.
  The fetcher honors the proxy environment (`HTTPS_PROXY`, `NO_PROXY`): unlike the
  fleet clients, which use only an explicit proxy setting, it sends no credentials,
  a proxy-only host would otherwise see the endpoint as unreachable and fall back
  to `not_after`, and whatever a proxy returns is still verified against the pinned
  recovery key. `hikyo upgrade` and a native security upgrade take the proxy from the
  host's `hikyo.env` only, or use none (owner decision 2026-12-03, replacing the earlier
  rule that the command line uses its own process's proxy), so the caller's environment
  can neither redirect nor block their check. Programs without a host file keep their own
  process's proxy, as before: the gate, the startup check, the evidence commands, the
  unattended container upgrade and container image staging (owner decision 2026-12-04,
  R1 option A).
  **Stored state.** The accepted list and its signature are stored as one file
  (`bridge-revocations-store.json`, written by fsync, one rename and a directory
  fsync), so a crash cannot leave a list beside
  another list's signature. Losing known
  revocations must never widen admission, so stored state that exists but does not
  verify (a damaged file, a list signed by another
  key) is unusable: bridge routes refuse under `off` and when the endpoint is unreachable,
  with a message naming the files and the way out. **Owner decision 2026-11-27 on #1561
  (option A):** a verified list fetched online replaces unusable state whatever its age,
  provided its sequence is at or above a readable floor and, at the floor's sequence, its
  digest is the floor's. Lists are signed only at publication and on revocation, so the endpoint
  routinely serves an old list; refusing it would leave the operator a wait with no bound.
  A list that replaces the state may still be reported `stale`, and its revocations apply.
  Every other refusal stands: a bad signature, another root, an unreadable floor, a list
  below the floor and another digest at the floor's sequence. The decision is made under
  the persistence lock, from the state read there. Accepting a list of any age is safe only
  because each trust root keeps its own floor. Two binaries pinning different roots can
  share one state directory (a security rollback across a root rotation, then a bridge
  upgrade): a root-A run stores its own list over root B's, and with one shared floor it
  also rebound the floor to A, so B then treated the state as a first run and accepted an
  old B list that drops a revocation B had stored (review of 255cbbd18). With a floor per
  root, the A run raises only A's record; B's record stays, so B refuses (off, unreachable,
  or a list below B's floor) until it fetches a list at or above its own floor. The operator
  may instead remove both files, losing the revocations only they held and every root's
  floor. The replacing list's sequence must be at or above
  the high-water floor (`bridge-revocations-floor.json`: one record per trust root, each the
  highest sequence and its digest, raised only when a list is stored under that root, under
  the lock, never lowered and kept apart from the outcome log; a different list at the
  floor's sequence is equivocation). A root with no floor record is on its first run under
  that root, and an unreadable or malformed file refuses. A list that is
  correctly signed by the current recovery key but bound to another (older) root was never
  issued for this root, so it is unusable too (neither its revocations nor their absence can
  be applied) until a verified list for this root replaces it. This root's floor is enforced
  whenever it exists: a removed store, a store behind the floor (a crash
  between the two writes) and a list that differs from the floor at its sequence are
  unusable. The persistence lock is an operating system file lock, not a lock file.
  Replacement is automatic: the next online check whose endpoint serves a verified list at
  or above this root's floor replaces the state. Operator action is needed only when the
  check is off, the endpoint is unreachable or the floor is unreadable: turn the check on,
  restore access, or stop the service and remove the named files (including the floor
  record), accepting that revocations known only to that list and every root's floor are
  lost. A security rollback is never blocked.
  **Root's own folder (owner decision 2026-12-04, Q10 answers 1, 2 and 4).** `hikyo upgrade`
  runs as root and its child programs as the service user, so one shared folder either
  leaves root's files unreadable to the children after the service has stopped, or lets
  the service user plant links and pipes and delete the floor that root relies on. Root
  therefore always keeps its revocation state in its private folder, the host's state
  directory, in both halves of a native upgrade; the check has its own folder setting
  and leaves the general `HIKYO_UPGRADE_STATE_DIR` alone. The children and the server
  keep theirs in the service folder. A bridge must pass both checks, and no floor is
  copied from one to the other. Root starts fresh there: no list or floor is imported.
  Before the stop root reads the service's store and floor and refuses if the service's
  own check would refuse after it. That read can only refuse: it never makes root accept
  and never changes root's floor. It follows no link, never waits on a pipe, takes only
  regular files owned by the service user within a size limit, and checks each list's
  signature and trust root. The revocation code refuses a folder its own user does not
  own, before creating anything. First runs behave as before (answer 4).
  Root's files that a pre-release build left in the service folder are repaired as the
  owner's answer 3 decides: "Both: if unattended upgrades are active, repair automatically;
  otherwise ask the user whether they want automatic repair or a step-by-step guide to
  repair." The owner chose option A for which path is unattended: native security
  maintenance (`--maintenance-source`) repairs automatically, a manual `hikyo upgrade` with
  a terminal asks whether to repair now or print the steps and stop, and without a terminal
  it prints the steps and stops. It never repairs silently. The repair runs at the same point
  before the stop, follows no link, hands files only to the service user with mode 0600,
  deletes and lowers no floor, and logs the files it changed; the check before the stop then
  runs on the repaired files. No answer at the question (end of input, a read error) counts as
  no.
  A file the repair may not touch, because it is not root's own state, is refused and named
  with read-only steps only, as the owner decided on 2026-12-05 ("Read-only steps"): inspection
  commands for that exact path, quoted for the shell (`ls -lnd` and `stat`), and what a correct
  Hikyo file looks like (a regular file with one link, owned by the service user, mode 0600).
  No command that changes or removes it is printed. The same read-only steps refuse, before
  the stop, a service list or floor whose owner cannot read and write it, a service lock
  whose owner cannot read it (0640 and 0440 pass), anything but a regular file at the check
  record path (stricter than the service on purpose: only a folder there fails its save), and a service folder whose owner cannot read, write and search it (a correct folder is the service user's,
  such as mode 0700).

  > **Implementation note ([#1561](https://github.com/Hikyo-Org/Hikyo/pull/1561), not
  > owner-locked):** these choices are the implementer's, open to the reviewer and the owner.
  > Only root's own state is repaired: a regular file of root with one link whose content is
  > an empty lock or a store or floor that parses strictly, checked and changed through one
  > open descriptor, because the service user names the files in its folder. The folder is
  > opened once without following a link and every file is opened relative to it, so a folder
  > swapped for a link is not followed either. The printed steps give only `chown -h` (no
  > `chmod`, which follows links), so a file keeps the mode root gave it; root writes its store
  > and floor with mode 0600. A file of root whose mode the service cannot use gets no
  > command; the steps point at the question, which sets owner and mode together. The empty lock may keep mode 0640, which the service can use;
  > answering `y` at the question sets 0600.
- **Admission time (F3).** A bridge's `not_after` and its revocation limit what
  may be *admitted*, not what an admitted upgrade may finish. Every site that
  holds the route digest of an admitted upgrade (gate resume, recovery resume,
  maintenance configuration, automatic resume, and the startup check for the
  evidence the upgrade was admitted with) does not plan again. Admission also saves
  the ordered steps in an unauthenticated file. The site follows those steps over
  the authenticated graph and accepts them only if their route digest equals the
  digest in the control row, the journal or the signed attestation. The file only
  says which path to try. A missing or wrong file falls back to the bounded search
  for a path with that digest. Expiry is ignored; a revoked, retired or `v1` bridge
  refuses a forward resume. A security rollback follows the route the same way, with
  none of these checks. The control row and the journal keep their formats, because
  older programs read them strictly.
  When the file cannot be written, the coordinator refuses before anything changes.
  The gate warns and continues: the service has already stopped, and the search
  remains. A file that cannot be used is a warning, and then the search.
  New admissions (backup preparation, bootstrap, export, drill, automatic route
  discovery, and the startup check for evidence that is not the admitted one) check
  expiry and revocation. If a revoked bridge and its re-signed replacement share a
  pair, the list picks the live one (without the list that pair is a catalog error).
  The startup check is wider than before in one way: it does not ask again whether
  the bridge had expired when the evidence was issued (owner, 2026-12-03, Q6). The
  gate accepted that evidence at admission. One exception: for a healthy upgrade, not under
  maintenance, of another build than the one starting, the gate plans afresh, so the
  startup check plans afresh too and checks expiry; it refuses once the bridge has expired.
  Expiry is ignored only by startup checks that follow the admitted route.
- **Legacy nightly bridge (owner decision, #1561).** The legacy nightly bridge carries
  a signed `not_after` like every other bridge, at most 30 days after signing, so
  expiry bounds it. Its schema is `hikyo.dev/legacy-nightly-bridge/v2`, which
  requires a canonical UTC `not_after`; the expiry-free `.../v1` form verifies as an
  always-expired bridge, because the catalog and every bundle list it and must load.
  Migration path: the two `v1` statements in the committed catalog stay
  until the owner re-signs `v2` statements offline at the ceremony and replaces
  their digests in a new catalog; until then the runtime plans no legacy-nightly
  route through them. The owner chooses `not_after` when signing
  (`scripts/release/nightly legacy-bridges --not-after`); agents never sign or
  publish one, and repository fixtures use throwaway keys only. With expiry in
  place the revocation check treats a missing list (404) as no answer: the route
  plans with a warning and expiry is the limit. An expired bridge is refused whatever
  the list says, a present but invalid list refuses, and a revoked entry blocks a
  forward resume while a security rollback is never blocked.
  `HIKYO_UPGRADE_REVOCATION_CHECK=off` stays as the explicit operator opt-out; a
  usable stored list still applies. Repository fixtures do not use it: they point
  `HIKYO_UPGRADE_REVOCATION_URL` at an unresolvable host, so the unreachable path is
  what they exercise. The native security maintenance service reads the policy from
  the host's `hikyo.env` (it loads no `EnvironmentFile`), so `off` or a mirror URL
  set there is honored at discovery too.
  The two committed `v1` digests are policy-listed, so they cannot leave the catalog
  without a policy rotation, an owner tidy-up and not a merge blocker; the runtime loads
  `v1` as expired, so they stay inert and cannot admit a route, whatever they once allowed.
  Ordinary upgrades never contact the endpoint. The snapshot revocation
  (`recovery-bridge.sh revoke`, which drops the bridge from the catalog and never
  re-signs the policy) remains and binds instances whose floor advanced.
  A rehearsal with a throwaway key and a test root precedes the real ceremony,
  and no other stable-policy change may be pending.

**Constraints found while building it.**

- Verifiers accept a recovery signature only from the key pinned in the running
  binary's root. The shipped v1.1.0 pins `recovery-1`, so a `recovery-2` bridge
  into it is refused. Hence R2: rotate first, ship the pinning release, and
  bridge into that release.
- Residual limits, accepted by the owner: an instance that never reaches the
  endpoint is bounded by the 30-day expiry, not recalled sooner; the check record
  is local and unsigned; the list endpoint is a GitHub release asset that only the
  owner publishes; revocation does not recall bundles already distributed, but a
  distributed bundle's bridge stops planning at `not_after` and when listed.
- Each statement binds the stable policy digest. Listing the statements in the
  policy changes that digest, so the policy is never re-signed. The bridges are
  authorized by a recovery-shaped metadata and catalog (next sequences, no
  workflow identity). The fixed policy is therefore an input of the statements.
- A workflow-signed catalog must equal the policy's bridge list, so
  `stable prepare` withdraws recovery-only bridges: the route lasts until the next
  stable release. It refuses when the policy lists a bridge the catalog dropped
  (restoring it would undo a revocation), and `revoke` refuses policy-listed
  digests: both need a policy rotation. Until it ships, `install.sh` can report "trust rollback
  refused" for new stable installs.

## One-person releases until 31 March 2027

From release 1.2 on, the rule is that two people make a release: one signs, another publishes. This is the only
exception. One person may do both for these releases:

1. **1.2.0.** If its tag was pushed and it is then given up without being published, the exception moves, once,
   to the one 1.2 version that replaces it. That is recorded on [#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422).
2. **After that, patch releases of the same minor version (1.2.x)** that contain only an urgent security fix and
   the changes without which it cannot be built, tested or released. Urgent means rated critical or high in a
   GitHub security advisory under [SECURITY.md](../../SECURITY.md).

For such a release, one person may sign the metadata and catalog with `recovery-1`, publish the release that the
workflow signed, and merge its trust pull request. The metadata only adds that release, raises its own sequence and
names it as the highest release. The catalog only raises its own sequence and names the new metadata. Publishing
includes the desktop draft that the `publish` step publishes with the release. The Homebrew pull request is not part of
the rule.

The same person may also **withdraw** a release that was made under this exception, before the exception ends: sign
metadata that no longer lists it and a catalog that names that metadata, publish both and merge the trust pull
request. Apart from the release list, the metadata's own sequence number and its event, nothing else in the metadata
changes, and the catalog only raises its own sequence and names that metadata.
The fields that name the highest release stay as they are, also when they name the withdrawn release, because
installations refuse metadata whose highest release sequence goes down. The version and sequence of the withdrawn
release are never used again.

- Withdrawing stops upgrades to the release for installations that accept the new documents.
- If it was the highest release, the installer and the self-update, which take only the highest release, install
  nothing until another release replaces it.
- A server that already runs the release keeps running and restarting with the trust documents it has. With the new
  documents it refuses to start, and it has no ordinary upgrade, because they no longer list its release. Moving it off
  the release needs the backup or database copy made before it was installed, or a recovery bridge, which needs
  `recovery-2` and two people.

So withdrawing is for a harmful release. For an ordinary mistake a fixed release is better.

The exception ends by itself on **1 April 2027 at 00:00 UTC** (the end of 31 March), also when it was not
used. Signing, publishing and merging are all finished before that time, or they need two people. It covers no other
release, no other change of trust documents, no new or changed key or policy, no recovery bridge and no use of
`recovery-2`.

Each use, also a withdrawal, is recorded on #1422 before it is published: the version, the manifest SHA-256, who
signed and published, and the reason. For a fix that is not public yet, the record says so, and the reason follows at the
latest with the advisory. The person who uses the exception also decides whether a fix is urgent.

**Conflict of interest, disclosed under [GOVERNANCE.md](../../GOVERNANCE.md):** that person is the owner, who also
decides this exception.

**What this means.** For these releases nobody else has to agree. If that person makes a mistake, is deceived or
pressured, or somebody takes over their computer and accounts, no second person stands in the way. Some
servers install such a release by themselves, and then the operator does not have to agree either: a server with
automatic security updates installs an urgent 1.2.x fix, and a container with unattended upgrades installs a release
as soon as it starts with the new image.

**Which limits hold against that person?** They hold the recovery key and `primary-1`, and they are the
only administrator of the GitHub project. The exception does not allow everything in this table. It shows what the technology would stop:

| Limit | Does it hold against them? |
| --- | --- |
| A public record in Sigstore's log | **No.** Workflow signatures are in that log and cannot be removed. But they also hold `primary-1`, which is still authorised, and the recovery key can authorise more keys or another workflow. A release signed with such a key needs no entry in that log and no build record. A new installation accepts it, and so does the manual upgrade from 1.0.0 or 1.1.0, where the new release checks itself. Only the in-app upgrade refuses it, from 1.2 and also from 1.0.0 and 1.1.0, because it falls under another policy |
| Verifiers check the repository, workflow, tag, commit and build record | **No.** A release signed with `primary-1` or another authorised key skips these checks. They can also change the workflow and the source |
| Installations refuse other bytes under a number that they already accepted, and lower numbers | **Partly.** Other bytes under a higher number are accepted, and a new installation has nothing to compare with |
| The upgrade needs a restorable backup, signed with the operator's key | **Partly.** A backup that the operator made before lets them go back. The new release does this check itself, so a harmful one can skip it. It says nothing about whether a release is genuine |
| Required checks on `main`, and the second build that must give the same bytes | **No.** Both are defined in this repository, and no approval from somebody else is needed |
| Protected release tags, and published releases that cannot change | **No.** They are settings of the GitHub project |
| The signed release tag | **No.** Any signing key on the same GitHub account is accepted |
| Container images that installations use by tag | **No.** The registry is under the same control, also for the image behind an existing tag, and a new image checks itself. Only an image pinned to a digest stays the same |
| The public record of each use on #1422 | **No.** It is a rule. They can leave it out, and as administrator edit or delete it |

So nothing technical stops one person from making a bad release. Traces remain only where others have copies: in
the stored trust state of installations, in mirrors, and in Sigstore's log for workflow signatures. Nobody is
assigned to look for them.

**After it ends**, the rule needs a second person for every stable release, also for an urgent security fix.
Nothing technical enforces that rule while one person holds the signing key and is the only administrator.

## Accepted limitations and alternatives

Keyless signing removes recurring custody of a long-lived release signing key.
It moves routine release authority to GitHub identity and protected workflow
execution. It does not protect against an authorized malicious build. Provenance
is a signed first-party in-toto/SLSA statement binding inputs, producer and
artifact hashes, not an isolated builder, reproducible-build comparison or a
certified SLSA level. Independent builds remain a possible future control.

An offline primary would reduce key-exfiltration exposure but still sign bytes
built by CI and impose the operator burden the owner rejected. Hardware-backed
or threshold recovery can strengthen custody later but is not required now.
Replacing this with TUF would change the deployed trust model and add a separate
migration; this amendment preserves recovery-only policy authority and release
revocation semantics. SOPS/OpenBao are reference project practices, not new
runtime dependencies or hosted secret services.

Recovery custody remains security-critical. A compromised unlocked Vaultwarden
holding both ciphertext and passphrase may expose both. A compromised Mac can
also expose the locally available recovery key. Loss or compromise of that root
requires out-of-band rebootstrap. Revocations reach only verifiers that fetch
authenticated updates. No offline-generated-root or independent-human claim is
made.

**Pre-tag compatibility check (owner decision 2026-11-15, option B; the human tag ceremony stays).**
`release-compatibility-check` is an optional, read-only, dispatch-only workflow. Before tagging,
a maintainer can ask whether a release of a given `X.Y.Z` built from main's tip leaves upgrade
compatibility unchanged. It generates the candidate's `upgrade-compatibility.json` with the release
generator on scratch PostgreSQL and compares it, minus version, sequence and commit, with
the declaration of the highest plain stable version below it in authenticated trust. Compatibility
counts as unchanged only when the candidate equals that declaration plus exactly one reviewed
release-source edge per engine whose source is the baseline release's identity, carrying the
migrations and schema digest the baseline published (owner decision 2026-11-16): the upgrade
planner follows an edge only when its source matches the installed release's identity, and
genesis edges never do, so without it an installed release has no route to the next, for a patch as for a minor.
No supported command authors a stable edge; it is written by hand and reviewed. That baseline is
fetched and verified through `stable verify --historical --published` (as the public verifier
does: an older release embeds older trust) and its declaration is bound to the signed
manifest; neither GitHub's "latest" flag nor a prerelease decides. A baseline not signed under the
`github-actions-stable` policy is refused outright: the planner skips an edge across a trust-policy
change, so only a recovery bridge can route an upgrade from it. A difference, a missing or
unverifiable baseline, or a malformed declaration is reported and left to a maintainer. The check
creates no tag, release or trust change and is not part of the build; `release-build` and the
signing and publication path are unchanged. Fully unattended tagging stays deferred to a later App phase.
The workflow lands on `dev` and reaches `main` by promotion; a dispatch-only workflow runs only from the
default branch, so it goes live then.

**Security patch tag prompt (owner decision 2026-11-15, option B; the human tag ceremony stays).**
`security-patch-plan` runs on every push to main and hourly. When a merged Dependabot security
update (an alert-linked pull request authored by Dependabot, bound by numeric id) is missing from
the latest stable release, it picks the target, checks what the ceremony would check, and
writes one issue with exact commands for the signed tag and the existing release ceremony. The target
is the newest of the last 60 first-parent commits of main that holds every pending security merge,
records the latest stable release in trust, and has complete green source proof; a red tip falls back
to the last green commit, never below the newest pending merge. The workflow tags nothing, publishes
nothing and holds no tag or release authority: its plan job is read-only, only its second job writes
the one issue, which it recognizes by title, marker and its own bot as author (numeric id and type),
and that job also runs after a failed or timed-out plan to say so in the issue. A workflow GitHub rejects
at parse time runs no job, so that case is repaired only by the next successful run.
The issue's command starts with `security-patch-plan.sh recheck`, run by the maintainer with their own
login, which refuses when the checkout is dirty, when a newer pending security merge exists, or when the
version, the trust record, the tag checks, the fallback-channel gate or the release-source edge no
longer hold. It does not close the window between the recheck and the tag push, and it does not
regenerate the compatibility declaration; it guards stale instructions, it is not a lock. For a patch
as well as a minor, the plan requires the reviewed release-source edge from the latest stable release in
`release/compatibility/sources.json` (validated against that release's verified declaration), because
an installed release is routed only through an edge whose source is its exact identity. No supported
command authors that edge yet (a tooling gap); the issue says so. Fully unattended tagging stays deferred to a later
App phase. The workflow lands on `dev` and reaches `main` by promotion; its triggers run only from
`main`, so it goes live then.

**No auto-merge (owner decision 2026-11-16).** The workflow token cannot add a pull request to the merge
queue, so security updates are never merged by automation. Step 0 of the issue lists every open
qualifying Dependabot security pull request into main with its head SHA, and a maintainer clicks "Merge
when ready"; one the merge queue removed after its newest commit is marked as needing a person. This
needs only read permissions (`pull-requests: read`, `checks: read`) and replaces the separate
auto-merge workflow proposal (#1404, closed).

**A minor release when compatibility blocks a patch (owner decision 2026-11-16).** Once a promotion
brings unreleased migrations, the compatibility check refuses every patch. The issue then proposes the
next minor `X.(Y+1).0` (a minor ships everything on its commit, not only the security fix) and lists the
prerequisites a person must confirm before tagging: the declaration difference is only the unreleased
migrations, the edge modes follow the compatibility ADR, everything since the latest stable release may
ship, and the release notes are written. `recheck` verifies the kind it was given against the current
state.

**Homebrew stays manual (owner decision 2026-11-16).** `ceremony.sh homebrew VERSION` remains the last
step of the release issue and no tap credential is added. This replaces, for now, the earlier decision
that Homebrew follows the latest release automatically.

**Rekor shard rotation keeps v1.x on the frozen shard (owner decision 2026-12-17, option 3).** Public
Rekor v1 moved its active shard from `rekor.sigstore.dev - 1193050959916656506` to
`rekor.sigstore.dev - 4550998590437189948` under the same log key. Verifiers from this change accept
any `<pinned host> - <tree ID>` shard of the pinned log key, and the nightly policy pins the new shard.
v1.0.0 and v1.1.0 binaries compare the origin exactly against main's stable policy, including for their
own release on unattended start, image swap and rollback. So while v1.x is supported the stable policy
stays on the frozen shard, and `TestPublishedStableBundlesSurviveRotation`
guards it. Consequently a workflow (keyless) signature from the new shard cannot reach v1.x: until
v1.x support ends, each stable release is signed with the primary key (`signing_key_id` `primary-1`,
manifest and artifacts), and main's metadata and catalog are recovery-signed;
`TestCommittedTrustSignaturesStayOnTheStablePolicyShard` refuses workflow-signed trust from another
shard. v1.x binds a primary-signed release to a different policy digest than its own workflow-signed
release, so it routes an in-app upgrade to one only through a recovery bridge, which needs the
owner's recovery-2 rotation first; until then v1.x cannot upgrade to it, in-app or manually. This temporarily overrides this section's rejection of an offline primary:
the owner accepts that operator burden for v1.x. The legacy keyed ceremony (`ceremony.sh --offline`,
[legacy offline signing](../release/legacy-offline-signing.md)) is the starting point, but `release.yml`
no longer builds unsigned drafts and `scripts/release/stable` accepts only keyless manifests, so both
need a keyed path before the next stable release. Rejected: re-pinning the stable policy to the new
shard (option b), which strands every unattended v1.x installation that misses its cache.

**The 1.2 release line is workflow-signed and keeps the recovery-1 root (2026-12-22, amends option 3).**
The line is 1.2.0, the next stable release, and its patch releases (1.2.x). It has no fixed length. It ends
with the next minor release, which needs a new decision (see the conditions before the tag), or earlier when
the owner ends the trust-compatibility period. Option 3 assumed that v1.0.0 and v1.1.0 ("v1.x" above) could not reach a
workflow-signed release at all. That holds for their own verifier, which still refuses it. It does not hold
for the [manual procedure](../operations/manual-upgrades.md), in which the *target* binary verifies the
release, plans the route and migrates. The target accepts the new shard of the pinned log key, and it
verifies a workflow-signed release under the same stable policy as v1.0.0 and v1.1.0, so the route is an
ordinary edge. A primary-signed release falls under another policy digest and has no route without a
recovery bridge. The route was rehearsed on SQLite and PostgreSQL 18. The rehearsal used the published
binaries with their embedded trust root replaced by a throwaway one.

*What changes, for 1.2.0 and its patch releases only:*

- The release workflow signs the manifest, the artifacts, the image and the chart of each release (`signing_key_id`
  `github-actions-stable`). `primary-1` signs nothing.
- Each pins the `recovery-1` root and needs no recovery bridge, no `recovery-2` and no root transition.
- The compatibility declaration of 1.2.0 carries an edge from v1.0.0 and one from v1.1.0, per engine. v1.1.0 has no
  edge from v1.0.0, so v1.0.0 cannot go through it. This replaces the recovery bridge from v1.0.0 to v1.1.0
  chosen on 2026-11-23, and is option C on [#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422). The
  release must therefore be a minor: the patch planner refuses a patch with the extra edge, and the pre-tag
  check reports it as a difference that a maintainer confirms. The rules for edges of patch releases do not
  change.
- v1.0.0 and v1.1.0 cannot verify these releases themselves. Their verifier refuses with `nightly checkpoint
  identity or tree size differs from pinned evidence`, for example in v1.1.0's automatic security
  maintenance and in its `sudo hikyo upgrade --release-identity`. `sudo hikyo upgrade --target` takes only nightlies
  and refuses with `automatic upgrade requires an immutable signed nightly`. For these installations the supported way is the manual procedure with the
  target binary, and they stay on their release until somebody acts. The release notes say so.
- **A container with unattended upgrades is different.** There the new image is the target and checks itself.
  So a container of v1.0.0 or v1.1.0 upgrades by itself as soon as it starts with a 1.2.x image (rehearsed on
  2026-12-23 with SQLite; Kubernetes uses the same mechanism and was not rehearsed). Stable releases have no
  moving image tag, but an image updater that raises the version is enough. Nobody can do the check by hand
  first, unless the image is pinned to a digest. Under option 3 a genuine 1.2.x release would have had no route
  for such a container. A forged image is another matter: whoever controls the registry, such as a compromised
  workflow, can put it under an existing tag, it needs no route and no signature, and option 3 did not prevent
  that either.
- v1.1.0's automatic security maintenance verifies a release with its own software before it changes an image
  or binary, on every platform. When the updater itself is updated to 1.2.x, it can move the installation by itself.

*The v1.0/v1.1 trust-compatibility period.* It keeps installed v1.0.0 and v1.1.0 able to verify and run
their own release and to reach the next one. It is not a support window: `SUPPORT.md` is unchanged, and only
the latest release gets fixes. It ends only when the owner records that, not because a newer release
exists. In the paragraph above, "while v1.x is supported" and "until v1.x support ends" mean this period.
During it, for every stable release:

- The stable policy stays on the frozen shard.
- `recovery-1` signs `metadata.json` and `catalog.json`. As soon as `main` carries either with a workflow
  signature from another shard, v1.0.0 and v1.1.0 refuse trust from `main`, also for their own release.
- The release assets and `main` carry the same metadata and catalog bytes, because different bytes under one
  sequence are refused as equivocation. They are therefore signed in the draft, before publication.
- `recovery-1` signs no routable recovery bridge.

*What the maintainer checks before signing with `recovery-1`.* The stable policy does not bound
recovery-signed metadata: it may change the primary keys and the nightly and bridge lists, and no minimum
release sequence applies to it. So the maintainer never signs bytes that the workflow or the draft supplied.
The local tool first verifies the workflow's signature on the reviewed manifest and on every artifact, for
the exact tag and commit. It then regenerates both documents from the trust on `main` and signs only that:

- metadata: the next sequence, event `release` signed by `recovery-1`, no workflow identity and no pending
  release. It adds exactly one release: the reviewed version, greater than the highest one, the next release
  sequence and the reviewed manifest SHA-256. The highest release is that one. Primary keys, recovery key and
  earlier releases are unchanged.
- catalog: the next sequence and the digest of that metadata. The stable policy digest, the nightly policies
  and the bridges are unchanged.

*Conditions before the tag.* No stable release is tagged before the tooling for this path and the
[operator guide](../release/online-signing.md) are merged, a rehearsal of the complete path with throwaway
keys is recorded, and the public upgrade notes describe the route and the
check by hand of the manifest and the binary against the metadata that `recovery-1` signed. How the releases after the 1.2 line are
signed is not decided here. Without a new decision option 3 applies to them, and a primary-signed release has
no ordinary route from a workflow-signed one either, so no stable release after the 1.2 line is tagged before
that decision.

*The trade-off, compared with option 3:*

| | Workflow-signed (this decision) | Primary-signed (option 3) |
| --- | --- | --- |
| What a genuine release's signature depends on | GitHub (the workflow, its OIDC tokens and a release tag) and Sigstore (Fulcio and Rekor) | The `primary-1` key. The bytes are still built on GitHub |
| Evidence that a verifier checks, next to the metadata | The exact repository, workflow, tag and commit, a public log entry, and signed build provenance | One signature by `primary-1` |
| Long-lived key that signs artifacts | None is used. `primary-1` stays authorized, without an end sequence | `primary-1`, for every artifact |
| Route from v1.0.0 and v1.1.0 | Manual, now. Containers with unattended upgrades move by themselves | None before a `recovery-2` rotation, a root transition ([#2006](https://github.com/Hikyo-Org/Hikyo/issues/2006)) and a bridge |

*What gets worse, and is accepted:*

- No verifier that installs the release requires a signature that is independent of GitHub and Sigstore. The
  `recovery-1` signature on the metadata binds the manifest digest, but newer verifiers also accept
  metadata that the workflow signed. So it protects only operators who check it by hand, as the upgrade
  notes of each release must describe (see the conditions before the tag). It does not help if the workflow was already compromised when it built the release that the
  maintainer reviewed. A `primary-1` signature would not have helped then either.
- v1.0.0 and v1.1.0 cannot authenticate these releases with the verifier they already have. Under option 3 their
  operators could, and only a holder of the recovery key could make that verifier accept a forged release. Now
  a newer verifier from the same source as the release decides, unless they do the check by hand. Without it,
  a compromised release workflow is enough.
- Each 1.2.x release means the same loss again for an installation that is still on v1.0.0 or v1.1.0. An
  installation on 1.2.0 loses nothing with a later 1.2.x release: its verifier already accepts the workflow's
  signature. Patch releases are included so that a fix that can ship as a patch does not wait for a new
  decision with its own 14-day notice, longer than the target for critical fixes in
  [SECURITY.md](../../SECURITY.md). A fix that needs a minor release, for example because `main` carries
  unreleased migrations, still waits for that decision.
- A stable release after the 1.2 line waits for a new decision on how it is signed, which can need its own
  14-day notice.
- Signing needs GitHub and public Rekor v1. An outage delays a release and does not affect verification,
  which is offline. If Sigstore retires Rekor v1 or replaces the pinned trust material during the period, no
  further release can be workflow-signed without cutting off v1.0.0 and v1.1.0.
- `recovery-1` stays the root for the whole 1.2 line, because these releases need no rotation. During the period it signs the
  metadata and catalog of every release, as under option 3. That goes beyond the "exactly one thing" of the
  [OSS mechanics ADR](./oss-mechanics.md#signing--custody-ceremony-rotation-compromise). Its loss or theft has
  no in-band repair until a release with the [root transition](./release-root-transition.md) is installed.

*What does not change:*

- **Who can forge a release that newer verifiers accept.** The stable policy delegates the manifest, the
  artifacts, the metadata and the catalog to the release workflow, and option 3 left that in place. Verifiers
  newer than v1.1.0 accept a complete release from a compromised release workflow under either form, also with
  metadata that the workflow signed itself. The recovery signature is not a second barrier for them. That stays
  the risk accepted under [Publication boundary](#publication-boundary).
- **What v1.0.0 and v1.1.0 accept by themselves.** They keep refusing new workflow signatures.
- **Withdrawing a bad release.** Recovery-signed metadata drops it. The policy's `revoked_manifests` is not
  used, because that changes the policy digest.
- **Post-quantum commitments.** Keyless signing stays the classical exception E-03. The signature sets of the
  amended DEC-02 are for offline-signed manifests. These releases have none, and no tool signs one today.

*Rejected:* keeping option 3 for this line. It adds the signing of every artifact with a long-lived
key, a keyed build and publication path, a root rotation and a bridge ceremony, and leaves v1.0.0 and
v1.1.0 without any route until all of that is done.

Operational entry point: [online signing](../release/online-signing.md).
Primary-source evidence: [release ceremony research](../research/release-signing-ceremonies.md).
