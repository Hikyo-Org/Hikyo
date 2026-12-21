# Legacy bridges

> **Blocked ([#2006](https://github.com/Hikyo-Org/Hikyo/issues/2006)): do not start
> the owner steps below.** The legacy bridges need a release that pins `recovery-2`,
> and that release refuses every installation whose database records the `recovery-1`
> root, before any bridge is evaluated. An authenticated installation root transition
> has to ship first. See the
> [ceremony runbook](../../docs/operations/recovery-bridge-ceremony.md).

Note (#1561): the statements below are `hikyo.dev/legacy-nightly-bridge/v1`
(no expiry). The runtime loads that form as a verified but always-expired bridge: it
counts in the bridge inventory, so every snapshot and bundle still loads, and it is
never a route, so no legacy-nightly route plans until the owner replaces it. The owner
steps, in order: rotate the trust root to `recovery-2`, ship a release whose binary
embeds that root, rotate the stable policy so it drops these two digests (they are
policy-listed and cannot leave the catalog without a rotation; it comes before any
signing because each `recovery-bridge/v2` statement binds the stable policy digest),
re-sign `legacy-nightly-bridge/v2` statements with a `not_after` offline, signed with
`recovery-2`, sign the `recovery-bridge/v2` statements, and publish a new catalog listing
them together with the recovery-signed bridge revocation list (sequence: the published
list's sequence plus one, or 1 when none was published; `recovery-revocations.json` and
its `.sigstore.json`) as assets of the `trust` release.
The revocation list is re-signed at publication and on revocation, never on a schedule:
an old list is reported `stale` but still applies, and it replaces unusable stored state
on an installation when it is at or above that installation's floor for the trust root,
and, at the floor's sequence, only when its digest is the one the floor records. These steps wait for #2006; they do not block a merge. The full list is in
[the ceremony runbook](../../docs/operations/recovery-bridge-ceremony.md), section
"Owner prerequisite: rotate to recovery-2".

## Catalog sequence 3: legacy schema into nightly 27 (2026-09-07)

The GitHub release object for nightly 26 was deleted after publication, so
its two bridges (`afb19f55...`, `e0a26277...`) point at an unavailable target
and the runtime refuses any route through them. Catalog sequence 3 withdraws
them and authorizes one maintenance bridge per engine from the same reviewed
`legacy/v1` schema through migration 44 directly into
[`v0.0.1-nightly.20260907.27.gb2388a99`](https://github.com/Hikyo-Org/Hikyo/releases/tag/v0.0.1-nightly.20260907.27.gb2388a99),
whose target migrations run through 50.

| Engine | Recovery-signed statement SHA-256 |
| --- | --- |
| SQLite | `0094b5d9ec5bbae50905f4bcf8a4ae6ef23320457c02c4efebdb241d641ab5a1` |
| PostgreSQL | `bc6e5f79252864e2ffb73c0335f17d29f2cdd7cf8b1e57e87f0f5f0cf0c41bfd` |

Both statements pin target manifest
`d7c9b1eb6abff6d1076c7d8cf66a9404583c9164832f8305758f83f6c0e974b3`,
compatibility declaration
`f684207d9946d19ecbdf6b40b083064fb691cc4f12b584ee89e14b3c36485516`,
commit `b2388a992aa9a234dd6735592daf95e4b937f080` and the unchanged nightly
policy. The source genesis, migration inventory and schema digest of each
statement are byte-identical to the catalog 2 statements for the same engine.
The complete 22-asset release was downloaded and verified independently with
`scripts/release/nightly verify` before the proposals were generated.

The same encrypted local recovery key signed both statements and catalog 3
under the approved online/local nightly exception. A bundle assembled from this
trust tree and the verified release planned the SQLite and PostgreSQL routes
as one maintenance bridge each with operator attestation required; a missing
bridge, a different source schema, and rollback to catalog 2 were refused.

## Catalog sequence 2: first signed nightly (2026-09-06, withdrawn)

Catalog sequence 2 authorizes one maintenance bridge per engine from the reviewed
`legacy/v1` schema through migration 44 into
[`v0.0.1-nightly.20260906.26.g52c8b012`](https://github.com/Hikyo-Org/Hikyo/releases/tag/v0.0.1-nightly.20260906.26.g52c8b012),
whose target migrations run through 49. This is an exact source-schema route,
not an assertion that an unsigned source binary was a signed release.

| Engine | Recovery-signed statement SHA-256 |
| --- | --- |
| SQLite | `afb19f55f6e8fc47f7946653b5c9ec558cb4d5215c52edf43653e59fd6920b63` |
| PostgreSQL | `e0a262775b4d9dfccbc81de2d97879b6102f00d7fc4f5a16a835f342d3d65705` |

Both statements pin target manifest
`e54e0bdb3b9298e234070d27ad75680ed0a6abf75c59aff3815a8c1c30e9d0ee`,
compatibility declaration
`61a0216151eb90101433824dd18c095e34ed910a7cc24733e45dc38343380671`,
commit `52c8b012f1fa45634572d7266c6ab7d3a9d5eed8` and the existing nightly policy.
The exact 43 source migration-file hashes for each engine were independently
compared with recovered nightly commit
`907e2f41fccc40bb8287025763b56e38c533eb37`. Source and target schema digests also
match the authenticated published compatibility declaration.

The [release run](https://github.com/Hikyo-Org/Hikyo/actions/runs/34053156703)
verified the complete OIDC-signed inventory and actual packaged production
startup/restart on both engines before immutable publication. The complete
22-asset download was independently verified afterward. This first signed
nightly had no authenticated signed predecessor, so the previous-signed-nightly
upgrade job had no source release to exercise.

The operator's encrypted local recovery key signed these exact statements and
the advancing catalog on 2026-09-06 under the approved online/local nightly
exception documented in [the bootstrap record](BOOTSTRAP.md). Private key
material and passwords remain outside Git and Actions. Stable metadata and the
authorized nightly policy remain unchanged.

The runtime bundle loader verified both signatures and catalog 1 to 2
advancement. Both engine plans require a single maintenance bridge and local
operator attestation. Verification refused missing bridges, different source
schemas and rollback to catalog 1. These checks establish project authorization
of the exact route; the installation must still inspect its own database,
complete its backup/drill and stop every legacy writer before upgrading.

Use the [signed-nightly assembly procedure](../../docs/operations/signed-nightlies.md)
and [manual verified upgrade procedure](../../docs/operations/manual-upgrades.md).
An older binary-only self-updater cannot supply the required runtime bundle and
installation evidence for this first hop.
