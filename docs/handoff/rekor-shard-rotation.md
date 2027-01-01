# Rekor shard rotation hotfix

## Result

Nightly publication failed after the 2026-12-11 rotation with `nightly checkpoint identity or
tree size differs from pinned evidence`. Public Rekor v1 had rotated its active
shard from `rekor.sigstore.dev - 1193050959916656506` to
`rekor.sigstore.dev - 4550998590437189948` under the unchanged log key
`c0d23d6ad406973f9559f3ba2d1ca01f84147d8ffc5b8445c224f98b9591801d`.

This hotfix (owner decision: option 3, keep v1.x on the frozen shard):

- re-pins only the nightly policy to the new shard, keeping the previous
  nightly policy authorized, through a recovery re-authorization (metadata 4,
  catalog 6, re-signed stable policy listing both nightly policies);
- keeps the stable policy on the frozen shard, because v1.0.0 and v1.1.0
  binaries compare it exactly, also for their own release;
- makes the Go verifier and `install/upgrade-nightly.sh` accept any
  `<pinned host> - <tree ID>` shard of the pinned log key, so later same-key
  rotations need no re-signing; the bootstrap pins the nightly and stable
  origins separately;
- freezes the last workflow-signed trust (v1.1.0) as the bootstrap test fixture,
  and adds the real v1.0.0/v1.1.0 manifest proofs with a test that the committed
  stable policy keeps verifying them under v1.x's exact-origin rule.

See the [trust record](../../release/trust/BOOTSTRAP.md#rekor-shard-rotation-2026-12-11)
and the [ADR amendment](../adr/stable-workflow-signing.md).

This bundle also carries the intent of two earlier drafts. #1873 (pin the new
nightly shard) and #1882 (a compiled list of frozen shards) are superseded by
the any-shard check; their Rekor evidence, handoff note and real v1.0.0 and
v1.1.0 manifest tests are kept. A compiled shard list is not used: it would
need a code change for every rotation and contradicts the any-shard check.

## Evidence

- v1.0.0's and v1.1.0's own `VerifySnapshot` and `VerifyStable`, run from their
  tags with this exact stable policy and the real published release proofs (the
  root, recovery key, metadata and catalog were fixture-signed stand-ins with
  the same sequences and inventories), accept the snapshot and verify both
  releases. With a stable policy re-pinned to the new shard, both refuse their
  own release with `nightly checkpoint identity or tree size differs from pinned
  evidence`. Independent review separately ran v1.0.0's and v1.1.0's root,
  metadata, recovery-signature and nightly-policy checks over the real
  committed trust; all pass.
- `TestCommittedTrustSignaturesStayOnTheStablePolicyShard` fails when
  workflow-signed metadata and catalog come from another shard than the stable
  policy pins.
- `TestPublishedStableBundlesSurviveRotation` fails for both releases with that re-pinned policy.
- `nightly preflight`, `stable preflight --trust release/trust`, the bootstrap
  tests and the affected Go packages pass once the owner's signatures land.

## v1.2.0 ceremony requirements

> Partly replaced by the amendment of 2026-12-22 in the
> [stable signing ADR](../adr/stable-workflow-signing.md#accepted-limitations-and-alternatives):
> 1.2.0 and its patch releases are workflow-signed. Item 1 does not apply to them, and
> item 2 does. Of item 3 only the recovery-signed metadata path is needed, not the
> keyed one. Item 4 describes a primary-signed release: a workflow-signed one has an
> ordinary route in the manual procedure.

A v1.x binary selects the manifest's verification by `signing_key_id`:

- `github-actions-stable` (keyless) verifies against main's stable policy with
  exact origin equality. A workflow signature logged on the new shard is refused.
- A primary key listed in metadata verifies a key-based signature with no Rekor
  evidence (v1.1.0 `internal/releasetrust/release.go:135-149`).

Metadata and catalog signed by the workflow are keyless too, so v1.x refuses them.
While v1.x is supported, each stable release therefore needs:

1. A manifest with `signing_key_id` `primary-1` and a candidate with `key_id`
   `primary-1` and `public_key` `primary-1.pub` (both must match the metadata's
   primary entry), and the manifest and every artifact signed with the offline
   primary key in the key-based Cosign format.
2. `metadata.json` (next sequence) listing the release, and `catalog.json` (next
   sequence) binding it and the unchanged stable policy, both recovery-signed.
3. Tooling: the legacy keyed ceremony (`scripts/release/ceremony.sh --offline`,
   `docs/release/legacy-offline-signing.md`) is the starting point, but
   `release.yml` no longer builds unsigned drafts and `scripts/release/stable`
   accepts only keyless manifests (`main.go:286`); both need a keyed path before
   the release. Check also how v1.x verifies OCI image and chart signatures in
   that work.
4. An upgrade route. v1.x gives a primary-signed release the root digest as its
   policy and a workflow-signed one the stable policy digest (v1.1.0
   `internal/releasetrust/release.go:165-168`, `snapshot.go:232-237`), and its
   planner skips an ordinary edge whose policy digests differ ("trust-policy
   transitions require a recovery bridge", v1.1.0
   `internal/upgradecompat/plan.go:191-193`). So v1.0.0 and v1.1.0 get no
   in-app route to a primary-signed release without a recovery bridge from each
   of them to it. The manual procedure runs the same gate and planner, so it
   is no way around this. The owner decided recovery-1 signs no routable
   bridge, so the bridge first needs the owner's recovery-2 rotation
   ([recovery bridge ceremony](../operations/recovery-bridge-ceremony.md#owner-prerequisite-rotate-to-recovery-2)).
   Until then v1.x installations keep verifying and running but cannot upgrade
   to that release, and the release notes must say so.
5. The same holds for nightlies. A nightly release's policy is its bundled
   nightly policy (`internal/releasetrust/nightly.go:66`), so installed
   nightlies on policy `afaeb19f…` get no route to nightlies on `48d2044a…`
   until a recovery bridge across that change exists. Re-pinning was still
   needed: pre-change binaries compare the origin exactly, so under the old
   policy they would refuse every new-shard nightly, which no bridge can fix.
   Unverified: whether v1.1.0's own bridge verifier, which predates the
   recovery-1 refusal, would route a recovery-1 bridge; using one would
   contradict that decision.

## Remaining work

1. Done: `docs.yml` deployed the merged script, and `hikyo.app/upgrade-nightly.sh`
   pins both origins. To re-check, this prints `1`:

   ```sh
   curl -fsS "https://hikyo.app/upgrade-nightly.sh?$(date +%s)" | grep -c 'rekor.sigstore.dev - 4550998590437189948'
   ```

2. The first nightly after merge (run 50417286011) built, signed and notarized,
   then failed the populated upgrade proof with `no authenticated upgrade route`:
   every predecessor was signed under policy `afaeb19f…`. Nightly preparation now
   skips predecessors under a superseded nightly policy
   (`scripts/release/nightly policy-status`). The owner chose to restart the chain:
   once that change is on main, send the restart event, which needs
   `contents: write`:

   ```sh
   gh api --method POST repos/Hikyo-Org/Hikyo/dispatches \
     -f event_type=nightly-chain-restart -F 'client_payload[allow_missing_predecessor]=true'
   ```

   Later nightlies chain from the restarted one normally. Until a new-shard
   nightly exists, the upgrade bootstrap refuses the latest (old-shard) nightly.
   Populated pre-change installations have no route, and no bridge gives them
   one yet. The restart release pins recovery-1, so it admits no routable bridge
   (`internal/releasetrust/bridge.go`). A release pinning a recovery-2 root
   refuses them too: the gate requires the persisted release root digest to
   equal its own (`internal/upgradegate/gate.go`, `internal/store/upgrade/acceptance.go`),
   and nothing re-roots an installation. The recovery-2 bridge plan in
   `docs/operations/recovery-bridge-ceremony.md` needs that root transition first.
3. Build the recovery-signed metadata path (since 2026-12-22 not the keyed
   signing path, see the note under "v1.2.0 ceremony requirements"), meet the other
   "Conditions before the tag" in the
   [signing ADR](../adr/stable-workflow-signing.md#accepted-limitations-and-alternatives), then publish
   the next stable release soon: until then `install.sh` refuses fresh stable
   installs with `metadata: trust rollback refused`.
4. Plan the Rekor v2 migration separately. It needs a TSA in the policy and
   changes the integrated-time contract in this profile.
