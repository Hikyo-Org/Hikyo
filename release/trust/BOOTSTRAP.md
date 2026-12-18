# Nightly bootstrap record

Created 2026-09-06 for nightly release activation. The operator explicitly
authorized generating the keys on a network-connected Mac and retaining their
encrypted files locally. This is an exception to the offline/removable-media
bootstrap procedure, not evidence that an offline ceremony occurred.

The local encrypted Cosign key files live under
`~/Library/Application Support/hikyo/nightly-bootstrap/` with owner-only access.
Independent randomly generated passphrases live in macOS Keychain under service
`io.hikyo.nightly-bootstrap.cosign`, accounts `primary-1` and `recovery-1`.
They are not included in Git or Actions. FileVault was enabled at generation.
The retained local `tools/key-custody` helper retrieves a passphrase internally
and invokes pinned Cosign without printing the passphrase.

Public identities:

| Document | SHA-256 |
| --- | --- |
| Root JSON | `6ef6ae8d643359bae441c2708fb0950571edc579a8fef7cd7455d20dbcda266e` |
| Recovery public key | `1eb7ad2092668b73621c21a1eeb801ed6391bc794df1909abce8e1d45e03a229` |
| Nightly policy | `afaeb19fc0299f700234a74aa0817f77ce0833853b327a9d9d9d126d25d5b04f` |
| Sigstore trusted root | `6494e21ea73fa7ee769f85f57d5a3e6a08725eae1e38c755fc3517c9e6bc0b66` |

Sigstore roots were fetched through the maintained TUF client using its embedded
public-good root. The current Rekor v1 checkpoint was verified against those
authenticated log keys before pinning its origin in the policy. Repository and
owner numeric IDs were checked against GitHub. Production SCT verification is
enabled. Cosign v3.1.3 was checked against both its upstream checksum asset and
GitHub's release-asset SHA-256.

Recovery-signed metadata sequence 1 and initial catalog sequence 1 authorize the
nightly policy. Catalog sequence 2 additionally authorizes the two exact
[legacy bridges](BRIDGES.md) into the first published signed nightly. There are
no approved stable releases. The metadata's
`pending_release` of `1.0.0` is the schema-required unsigned bootstrap placeholder;
it is not a release approval. This root remains technically capable of
authorizing stable releases. Its online/local custody must be considered before
future stable activation; it must never be described as an offline-generated root.

Local verification passed `nightly preflight` and `verify-bundle.sh --trust-only`.
PRs #687 and #689 activated the public bootstrap and corrected Rekor shard-index
verification. The first actual OIDC-signed nightly,
`v0.0.1-nightly.20260906.26.g52c8b012`, passed independent verification of every
published asset and packaged production startup/restart on both engines.
Its legacy bridge statements and catalog sequence 2 were subsequently signed
with the same encrypted local recovery key under the approved nightly custody
exception. They require separate installation backup/drill evidence and a full
writer stop; signing these public documents does not upgrade a running server.

## Stable workflow activation

On 2026-09-08 the owner selected SOPS-style keyless stable signing with
OpenBao-style review before publication, keeping the laptop online and avoiding
USB custody. The implementation and [operator guide](../../docs/release/online-signing.md)
prepare the recovery-authorized stable policy. Its first activation is the one-time
step; later inventory changes are a reviewed recovery re-signing (see
[signed nightlies](../../docs/operations/signed-nightlies.md#re-authorize-trust-over-workflow-signed-metadata)).
A reviewed public trust change activated the policy on 2026-10-29, and v1.0.0 was
published under it on 2026-11-01. The existing root remains online-generated.

## Rekor shard rotation (2026-12-11)

Public Rekor v1 rotated its active shard from tree `1193050959916656506` to
`4550998590437189948` under the same log key
(`c0d23d6ad406973f9559f3ba2d1ca01f84147d8ffc5b8445c224f98b9591801d`). New
signatures carry the new checkpoint origin, which the pinned policies refused
(`nightly checkpoint identity or tree size differs from pinned evidence`).
Rekor evidence (`https://rekor.sigstore.dev/api/v1/log`, observed 2026-12-13):
tree `1193050959916656506` is frozen at 4225160524 entries and tree
`4550998590437189948` is active. The last old entry (log index 4347064785) was
integrated at 2026-12-11 14:03:40Z with origin `rekor.sigstore.dev -
1193050959916656506`, and the first new one (4347064786, shard index 0) at
14:18:56Z with origin `rekor.sigstore.dev - 4550998590437189948`.

The recovery re-authorization pins `rekor.sigstore.dev - 4550998590437189948` in
the nightly and stable policies and the upgrade bootstrap verifier:

| Document | Change |
| --- | --- |
| Nightly policy | New digest `48d2044a889a27be95398339e00cb3df0a75582b21e0090a72001c1b0e919c73`; the previous `afaeb19f…` stays authorized so earlier nightlies and bridges still verify |
| Stable policy | New origin, both nightly policy digests, recovery re-signed |
| Metadata | Sequence 4, recovery-signed `rotation` event |
| Catalog | Sequence 6, recovery-signed, binds the metadata and stable policy above |

The same change makes the Go verifier and the upgrade bootstrap accept a
checkpoint from any `rekor.sigstore.dev - <tree ID>` shard of the pinned log key,
whose signature the maintained verifier checks against that key. v1.0.0 and
v1.1.0, logged on the old shard, therefore keep verifying against this policy,
and later shard rotations under the same key need no re-signing. Stable
installations still running v1.1.0 or earlier compare the origin exactly against
the current stable policy, so they can no longer authenticate their own release,
and their in-app upgrade refuses. They upgrade once through the manual procedure
(see the [upgrade notes](../../docs/site/src/content/docs/docs/upgrades.mdx#rekor-shard-rotation-upgrade-notes)).
Nightly installations are unaffected: each nightly is checked against the
policy it bundles, and both nightly policies stay authorized.
The next stable release must be published soon: until then `install.sh`
refuses new stable installs with `metadata: trust rollback refused`.
