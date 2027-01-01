# Automated signed nightlies

Nightlies use GitHub OIDC and Cosign under the recovery-authorized `nightly/v1`
profile. The workflow embeds production trust and compatibility declarations,
signs the complete payload inventory, and verifies it with the runtime verifier
before publication. A missing trust root or signature fails the run before a
tag or release is created. No offline project private key belongs in Actions.

This automation requires the public trust bootstrap below. The repository's
`.example` files are deliberately invalid placeholders; they do not authorize
production releases.

## Request a nightly manually

In GitHub Actions, open **nightly-release-request**, choose **Run workflow**, and
select **main**. From the GitHub CLI, use:

```sh
gh workflow run nightly-manual.yml --repo Hikyo-Org/Hikyo --ref main
```

The request workflow must first be merged into the default branch for GitHub to
offer the manual trigger. It sends an ordinary `nightly-release` repository
dispatch using the built-in workflow token, without checking out code or using
release credentials. The separate **nightly-release** run validates and publishes
the default-branch commit at dispatch time. Follow that run for the release
result; a successful request alone does not mean publication succeeded.

Manual releases run the same full CI, signing, startup and upgrade checks as the
02:23 UTC schedule. When the source commit already has a nightly, they skip
creating another immutable GitHub release. The downstream container job still
runs: it can build or reuse the immutable image and promote its digest to
`:nightly` if that release remains the latest published nightly. Selecting
another branch skips the request job. Manual requests cannot bypass the signed
predecessor requirement.

## One-time public trust authorization

Complete the existing [offline trust bootstrap](../release/signing.md#one-time-trust-bootstrap)
for the project recovery and primary keys. Use its protected removable-media
and offline signing procedure. Nightlies do not require a stable release to
exist, but they do require the authenticated trust metadata and primary public key
inventory. Keep stable release counters unchanged when publishing a nightly.

While online and before mounting private key media, use the pinned Cosign
version to retrieve Sigstore's authenticated TUF targets (`cosign initialize`
with its embedded public-good TUF root). Preserve the authenticated
`trusted_root.json` target as `release/trust/nightly/trusted-root.json`.
Its cache location includes the TUF repository name and may include the target
hash; do not substitute an unauthenticated HTTP download. See
[Cosign initialization](https://github.com/sigstore/cosign/blob/v3.1.3/cmd/cosign/cli/initialize/init.go).

Copy `release/trust/nightly/policy.json.example` to `policy.json`. Independently
confirm the repository and owner numeric IDs, and replace its three placeholders
with the SHA-256 of those exact trusted-root bytes, the authorized Rekor v1 log
key ID, and the exact signed checkpoint origin. Retain `require_sct: true`.
Review the Fulcio/CT/Rekor roots and their validity ranges. The workflow explicitly
uses `https://rekor.sigstore.dev`: TSA-only Rekor v2 bundles do not satisfy this
profile. A service/key transition requires a reviewed policy and recovery
authorization; never turn verification off to clear a failed run.

Rekor v1 periodically rotates its active shard under the same log key. Verifiers
accept a checkpoint from any `rekor.sigstore.dev - <tree ID>` shard of the pinned
log key, so a rotation needs no action. Clients older than the
[2026-12-11 rotation](../../release/trust/BOOTSTRAP.md#rekor-shard-rotation-2026-12-11)
compare the policy's origin exactly; pinning a new nightly origin for them follows
that worked example. Keep the stable policy on the shard the supported v1.x
releases were logged on. A changed log key still fails with `nightly checkpoint identity
or tree size differs from pinned evidence`, and a Rekor v2 bundle with `nightly
requires same-entry signed integrated time and inclusion proof/checkpoint`. Both
need a reviewed policy change.

To see a rotation, compare the pinned origin with the live log. Verifiers accept
a pin on a frozen shard, so re-pin through a recovery-signed policy only when a
policy is re-signed anyway, after confirming the log ID and trusted root are
unchanged.

```sh
curl -fsS https://rekor.sigstore.dev/api/v1/log |
  jq '{active: .treeID, frozen: [.inactiveShards[] | {treeID, treeSize}]}'
jq -r .checkpoint_origin release/trust/nightly/policy.json
```

Prepare a directory containing only the reviewed policy JSON and a separate
directory containing the current bridge statement JSONs (empty initially).
Generate the catalog with an advancing catalog sequence:

```sh
scripts/release/create-upgrade-catalog.sh release/trust/metadata.json 1 \
  /review/nightly-policies /review/bridge-statements /review/catalog.json
```

Use the next sequence if a catalog already exists. Offline, recovery-sign the
exact catalog with the [catalog ceremony](upgrade-artifacts.md#offline-trust-snapshot),
unless the current metadata is workflow-signed. Then a recovery-signed catalog is
refused and you must follow
[Re-authorize trust over workflow-signed metadata](#re-authorize-trust-over-workflow-signed-metadata).
Publish only public files at these paths, preserving their signed bytes:

```text
release/trust/root.json
release/trust/<root-named recovery public key>
release/trust/<metadata-named primary public keys>
release/trust/metadata.json
release/trust/metadata.sigstore.json
release/trust/catalog.json
release/trust/catalog.sigstore.json
release/trust/nightly/policy.json
release/trust/nightly/trusted-root.json
```

Run `go run ./scripts/release/nightly preflight` against those files before
merging the public bootstrap. Review/merge is the trust activation boundary.
The existing nightly GitHub App still owns tag/release publication. The workflow
uses `id-token: write` for signing and obtains the App's short-lived write token
only after the verification and startup gates pass.

## What each run proves

The checkout must equal the workflow's OIDC source SHA and have exact-commit
green main CI. Both actual database engines produce the compatibility stamp.
GoReleaser builds all six platform archives and eight native Linux packages with
that stamp and the same production root. A separate macOS job applies Developer
ID signatures and notarizes both Darwin binaries inside disk images, staples and
validates their tickets, and repacks the same signed binaries into the Darwin
archives. Missing Apple credentials or rejected notarization fails publication.
See [Apple signing setup](../release/apple-signing.md) for the required settings.

Publication consumes the finalized artifacts by immutable artifact ID, rechecks
their checksums and source identity, and reauthenticates the exact predecessors
used to build compatibility. The signed manifest binds all twenty-two payloads:
those fourteen archives/packages, two macOS disk images, checksums, binary
provenance, compatibility, policy, Sigstore roots and release notes. The DMGs
use the existing `installer` artifact kind, so previous nightly verifiers can authenticate the expanded inventory and continue to select the
canonical binary archive for self-updates. Historical nightlies with twenty
payloads remain verifiable. Only the manifest and its signature envelope are
excluded from their own inventory.

The runtime verifier checks the full inventory, certificate identity, signed
integrated time, SCT and log inclusion/checkpoint. CI then assembles a runtime
bundle and boots/restarts the packaged Linux binary in production mode on both
engines. After the first signed nightly, it also runs the previous published
binary, populates an encrypted secret, exports and drills a backup, signs local
operator evidence, upgrades with the candidate binary, and checks readiness,
secret readability and restart. Each nightly declares up to eight signed
predecessors as exact-schema upgrade sources, newest first, and the populated
upgrade proof runs from both the newest and the oldest of them, so a route can
skip one revoked or missing release without a bridge ceremony as long as an
older declared predecessor still exists. A run with no signed predecessor release fails
before building, because a missing one usually means that a release was deleted.
Do not delete a bad nightly, and do not revoke it only because it has a bug: an
installation that runs it needs its signed evidence to upgrade. Publish a newer nightly.
Revoke one through the policy when nobody may trust it. Its installations then get no
direct upgrade and can leave it only over a recovery bridge. To restart the chain
deliberately, send the `nightly-chain-restart` repository dispatch with
`client_payload.allow_missing_predecessor=true`.

The declared predecessors are not the only sources. A nightly also upgrades an
older nightly or stable release directly when its migrations continue those of the
installed release, and that release is at least as new as the oldest source in
[`sources.json`](../../release/compatibility/sources.json) ([direct upgrades
amendment](../adr/signed-upgrade-compatibility.md#release-identity-and-trust)). The
program of the new nightly plans that edge from the signed evidence of the installed
release, also across a change of the nightly policy.

A predecessor signed under a superseded nightly policy is never declared as a
source. The first nightly after a recovery-authorized policy change therefore finds
no current predecessor and needs the same chain restart. Keep the superseded policy
authorized in the catalog while any installation may still run one of its nightlies:
without it, that release cannot be authenticated and the installation has no route.
That is longer than the eight-predecessor window. A predecessor that no longer
verifies fails the run instead of being skipped.

The signed `release_sequence` of a nightly is ten times its run number. Stable releases
take the numbers in between, so both are on one line and an upgrade always goes up.
Nightlies from before that line have their run number as sequence and cannot be the
target of a direct upgrade.

## Container images

After the GitHub prerelease is published, a separate job downloads and verifies
its complete signed inventory. It extracts the Linux amd64 and arm64 binaries
and checks them against the signed binary provenance before building
`Dockerfile.release`. The image uses those exact binaries, including the embedded
web UI, with the same non-root distroless runtime as stable releases.

The registry is `ghcr.io/hikyo-org/hikyo`. Each nightly gets its exact version
tag without the leading `v`, such as
`1.0.0-nightly.20261102.103.gb22eb0ad`. The moving `:nightly` tag is promoted only
after the image has passed its container smoke test and its digest signature
has been verified. Stable version tags and `:latest` are not changed.

```sh
docker pull ghcr.io/hikyo-org/hikyo:nightly
docker run --rm ghcr.io/hikyo-org/hikyo:nightly --version
```

Use the digest from the workflow summary for deployment and verification:

```sh
image='ghcr.io/hikyo-org/hikyo@sha256:<image-digest>'
cosign verify \
  --certificate-identity='https://github.com/Hikyo-Org/Hikyo/.github/workflows/nightly.yml@refs/heads/main' \
  --certificate-oidc-issuer='https://token.actions.githubusercontent.com' \
  "$image"
docker pull "$image"
```

Docker and Kubernetes accept the same digest reference. The image signature
authenticates the OCI digest separately from the archive manifest; the image is
not an additional payload in the closed `nightly/v1` archive inventory. Runtime
bundle verification, operator custody, storage and key provisioning still apply.
See [manual verified upgrades](manual-upgrades.md) for Compose and Helm setup,
or [installation documentation](https://hikyo.app/docs/installation/#nightly-container-images)
for image references.

The container job alone has `packages: write`; GitHub tags and release assets
remain owned by the scoped nightly GitHub App. If the release exists but the
image job fails, rerun the failed job. A full workflow rerun also recovers the
existing release identity. Existing version images are checked and reused, never
overwritten. An older release cannot move `:nightly` backward. A registry or
verification failure leaves the moving tag unchanged.

## Nightly Helm charts

The container job also packages `chart/hikyo` after authenticating the canonical
nightly image. This mechanism does not retroactively add charts to old releases.
Use an exact version from a successful chart publication, never infer package
availability from the existence of a GitHub archive release.

The OCI chart is `ghcr.io/hikyo-org/charts/hikyo`. Its version and `appVersion`
match the nightly release; packaged defaults pin the verified image digest and
select the nightly notification channel. Chart metadata records the full source
revision. Chart and image digest signatures use the same main-workflow OIDC
identity and source-commit constraint. Charts remain outside the closed
`nightly/v1` archive inventory and do not replace runtime release admission.

The publisher renders and checks the chart, pushes only after a conclusive
absence result, compares every packaged file on immutable readback, signs the
new digest and verifies its signature. A rerun reuses an already signed chart
only when every file matches the package prepared from the same source and
image. It never overwrites or re-signs a conflicting or unsigned existing chart.
An upload interrupted before signing requires operator investigation; rerunning
does not grant that upload signing authority.

Finally, an isolated client with empty Helm and Docker credential files pulls
the exact version and checks its digest and contents. Both chart and image
signatures must also be retrievable without those credentials. A private
package or unreadable registry fails this step. An organization package owner
must establish the intended public visibility and repository access in package
settings before retrying; this script does not change organization policy or
mistake an authorization failure for an absent version. Nightly versions share
this repository with stable charts, and a readable stable chart says nothing about
a nightly: each version stays unverified until its own publication and clean-client
retrieval succeed.

Copy the exact chart digest, image digest, version and source commit from the
successful workflow summary. Verify the chart with the same flags shown above,
including `--certificate-github-workflow-sha` for the selected full source SHA,
then pull by digest:

```sh
cosign verify \
  --certificate-identity='https://github.com/Hikyo-Org/Hikyo/.github/workflows/nightly.yml@refs/heads/main' \
  --certificate-oidc-issuer='https://token.actions.githubusercontent.com' \
  --certificate-github-workflow-sha="$HIKYO_SOURCE_COMMIT" \
  "ghcr.io/hikyo-org/charts/hikyo@$HIKYO_CHART_DIGEST"
helm pull "oci://ghcr.io/hikyo-org/charts/hikyo@$HIKYO_CHART_DIGEST" \
  --destination "$HIKYO_RELEASE_DIR"
```

The [deployment matrix](deployment-support.md) records support boundaries. The
[fresh singleton Kubernetes runbook](kubernetes-singleton.md) supplies the
Secret, persistent-storage, TLS, administrator and recovery steps. Multi-node
HA still requires the existing manual full-stop migration procedure; this
publisher adds no cluster deployment credential or automatic GitOps updater.

## Revoke one published nightly

Every nightly bundles the policy it was built under, and a GitHub release is
immutable, so a revocation cannot be written into the release itself. Online
verifiers (`hikyo upgrade`, `hikyo update`, the first-use bootstrap and the
release preflight) therefore also fetch the currently published
`release/trust/nightly/policy.json` and refuse any manifest it lists in
`revoked_manifests`, even when the release's own bundled policy is clean.

To revoke a nightly, add its `release-manifest.json` SHA-256 to
`revoked_manifests` in the reviewed policy and regenerate the catalog with the
next sequence while keeping the earlier policy digest listed. Keeping the earlier
digest lets other nightlies from that policy period keep verifying; dropping it
refuses all of them at once. Publish the policy and catalog together.

Who signs depends on the current stable metadata (see
[Re-authorize trust over workflow-signed metadata](#re-authorize-trust-over-workflow-signed-metadata)).
While metadata is recovery-signed, recovery-sign the catalog. Once the stable
workflow has signed metadata, the verifier requires the catalog to carry the same
workflow signature and to list exactly the stable policy's inventories, so a
recovery-signed catalog over that metadata is refused. Note the limit of keeping the earlier digest: the verifier
accepts any catalog-listed policy as current, so a party able to substitute the
published trust files could serve the earlier clean policy and re-enable the
revoked nightly. That holds the revocation against accidental selection, not
against an adversary; when it must hold adversarially, drop the earlier digest
and accept refusing that policy period. The offline server boot gate keeps using the bundled policy;
a revoked release that is already installed remains inspectable and is never
selected again as an upgrade target.

## Re-authorize trust over workflow-signed metadata

Once the stable release workflow has signed `metadata.json`, `VerifySnapshot`
accepts a catalog only if it carries the workflow signature and its
`nightly_policies` and `bridges` equal the inventories in the recovery-signed
`stable-policy.json` (`stable workflow changed nightly or bridge authority`
otherwise). A nightly revocation or a new bridge changes those inventories, so
recovery re-authorizes the snapshot in the legacy shape.
`TestRecoveryReauthorizationOverWorkflowSignedTrust` covers which shapes
`VerifySnapshot` accepts or refuses. It does not run these steps end to end.

1. Write new `metadata.json` with `sequence` plus one,
   `event.signed_by` set to the trust root's `recovery.id` (`recovery-1` today,
   `recovery-2` after the rotation), and `source_commit` and `release_tag`
   removed. Keeping either is refused (`legacy metadata carries delegated
   identity`). Keep every other field. Use an `event.type` the verifier accepts.
2. Copy the new `nightly_policies` and `bridges` into `stable-policy.json` and
   recovery-sign it (step 4) in the same change, so the policy and the catalog
   agree before the next stable release.
3. Write the new `catalog.json` with `sequence` plus one, the new
   `stable_metadata_sha256` and the changed inventories. Set
   `stable_policy_sha256` to the digest of the `stable-policy.json` committed in
   the same change. `scripts/release/create-upgrade-catalog.sh` omits this field,
   so add it before signing. The old digest next to a changed policy is refused by
   every verifier (`catalog does not bind exact stable delegation`).
4. Recovery-sign `metadata.json`, `catalog.json` and, when it changed,
   `stable-policy.json`, each with the key-based form used for bridge statements:

   ```sh
   cosign sign-blob --yes --new-bundle-format=false --tlog-upload=false \
     --use-signing-config=false --key /offline/recovery.key \
     --bundle /review/NAME.sigstore.json /review/NAME.json
   ```

   Commit the signed files with the policy and bridge files, keeping
   `stable-trusted-root.json` in place. An old `stable-policy.sigstore.json` next
   to a changed policy is refused (`stable policy: signature verification failed`),
   so keep it only when the policy did not change. No tool
   re-signs an existing policy: `scripts/release/stable` refuses one that exists
   ("policy rotation requires explicit review"), so this is a manual, reviewed
   recovery-key step. The next workflow-signed catalog must list exactly the
   policy's inventories, and its `stable_policy_sha256` must be the digest of that
   file. With the old policy the workflow release is refused.

Sequences only increase and the verification floor never moves back, so each step
needs a higher sequence than the last published metadata and catalog.

Warning: plan a stable release alongside any re-authorization. The latest stable
release's assets embed the trust sequences current when it was built (for
example, v1.0.0 carries metadata 2 and catalog 4). Once main moves past them,
`install.sh` runs
`stable verify --latest` against that older embedded state and refuses every new
stable install with `metadata: trust rollback refused` until the next stable
release is published with newer trust. Historical verification keeps passing.
`TestRecoveryReauthorizationOverWorkflowSignedTrust` covers only `VerifySnapshot`
acceptance and refusal; it does not exercise `install.sh`, `--latest` or the
bootstrap script.

## Bridge existing unsigned installations once

A pre-ledger database remains `legacy/v1`, identified by its inspected schema
and exact migration inventory. It is never relabeled as a signed source release.
An ordinary nightly declaration cannot admit it. The first hop needs a
recovery-signed `hikyo.dev/legacy-nightly-bridge/v2` statement (with a `not_after`
at most 30 days out; an expiry-free `v1` statement still loads and counts toward the inventory, but is always expired and never routes) for its engine,
exact legacy schema/migrations, signed target identity and target policy digest.
It also needs the installation's fresh backup/drill attestation.
It routes only into a target build whose trust root pins `recovery-2`, signed by
`recovery-2`: under a root that still pins `recovery-1` it verifies but never routes.
Complete the
[owner prerequisite](recovery-bridge-ceremony.md#owner-prerequisite-rotate-to-recovery-2)
first. A pre-ledger database records no trust root, so it needs no
[root transition](../adr/release-root-transition.md). An enrolled installation does, and
no tool authors one for a nightly source yet.

After downloading and verifying the first signed nightly, generate public
proposals from its reviewed legacy schema candidates:

```sh
go run ./scripts/release/nightly legacy-bridges \
  --directory /downloads/first-signed-nightly --not-after 2026-12-20T00:00:00Z \
  --out /review/legacy-bridges
```

`--not-after` is the owner's choice (canonical UTC, in the future, at most 30
days out); the tool refuses anything else. The command creates unsigned
digest-named statements for both engines. Only the owner signs them, offline,
during the recovery ceremony; agents never sign, and a lapsed bridge is replaced
by regenerating, signing and cataloguing a new statement. Sign each exact statement:

```sh
cosign sign-blob --yes --new-bundle-format=false --tlog-upload=false \
  --use-signing-config=false --key /offline/recovery.key \
  --bundle /review/bridge.sigstore.json /review/legacy-bridges/STATEMENT_SHA256.json
```

Place the statement and signature at
`release/trust/bridges/STATEMENT_SHA256/statement.json` and
`statement.sigstore.json`. Add every approved statement digest to a new catalog
signed as described in
[Re-authorize trust over workflow-signed metadata](#re-authorize-trust-over-workflow-signed-metadata).
Include its exact signed target release in the manual
runtime bundle. This is a second offline authorization after the target manifest
exists; subsequent nightlies under the same policy need no project-key ceremony.
Never reuse a signature after reformatting or changing the statement.

## Download and install

For the supported Linux systemd/SQLite deployment, `sudo hikyo upgrade` performs
download, bundle assembly, local encrypted operator custody, backup restoration
to scratch, migration and verified restart. Its first-use bootstrap also covers
older binaries without the command. See the [one-command upgrade instructions](https://hikyo.app/docs/upgrades/).
The remaining steps describe manual preparation for other deployment types.

In clients carrying the new trust stamp, `hikyo update check` on Linux verifies and stages
the complete signed nightly and assembles its runtime bundle in the CLI state
directory. It preserves the installed executable and reports both paths. On
macOS and Windows, which have no supported server host, `hikyo upgrade` and an
accepted `hikyo update check` apply the same verification and then replace the
CLI executable in place, keeping only that release in the cache. Unsigned assets, rollback,
equivocation or missing trust refuse. Older clients cannot safely bootstrap this
trust through their old binary-only self-update flow; perform the first
installation with independently authenticated public trust and downloads.

Assemble all required signed nightly downloads, including the installed source,
every intermediate release and the target:

```sh
scripts/release/assemble-nightly.sh /operator/trust /operator/public/bundle \
  /downloads/source /downloads/target
```

The trust directory uses the public layout above, including every currently
authorized bridge and the current nightly policy in `nightly/policy.json`. The assembler authenticates every payload and bridge,
publishes a new directory durably and refuses an existing output. Use repeatable
`--nightly` together with `--release` and `--nightly-policy` on the underlying
`scripts/release/assemble-upgrade` command for mixed-profile routes.

Follow [manual verified upgrades](manual-upgrades.md) to provision the runtime
operator pin and installation state, stop all writers, export/drill the source,
stage public evidence and run the exact target. Install each verified route hop
explicitly. Preserve the bundle for every boot. A legacy bridge is project
authorization of a route, not a substitute for the instance's backup proof.
