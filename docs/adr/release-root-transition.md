# Release root transition: move an installation to a new release root (ADR, proposed 2026-12-22)

> **Status: Proposed.** Originating issue:
> [#2006](https://github.com/Hikyo-Org/Hikyo/issues/2006). The code needs maintainer
> security review before it merges, and a release that ships it before any root
> rotation. This file edits no locked ADR; the text it proposes for them is under
> [proposed amendments](#proposed-amendments-to-locked-adrs).

## Problem

An installation records the SHA-256 of the release root it trusts
(`release_root_digest` in its upgrade control row). Every upgrade required that
value to equal the root embedded in the target binary, and nothing could change it.
A release that pins the rotated `recovery-2` root would therefore refuse every
existing installation before it looked at any recovery bridge.

## Two different rotations

These are separate cases with separate mechanisms.

| | Hikyo's release root | Sigstore's keys |
|---|---|---|
| What it is | The offline recovery key and primary key that authorize Hikyo releases | The Fulcio, Rekor and checkpoint keys that verify workflow signatures |
| Who changes it | Hikyo's owner, deliberately | Sigstore, as routine maintenance |
| How often | Rare: planned rotation, loss or compromise | Seven changes between February 2023 and September 2025 |
| How it is authorized | A recovery-signed statement per release pair and engine | Should follow Sigstore's own signed metadata |
| Where it is decided | This ADR, sections below up to [Alternatives](#alternatives) | [Sigstore key rotation](#sigstore-key-rotation), built separately in [#2062](https://github.com/Hikyo-Org/Hikyo/issues/2062) |

## Decision

A binary that pins another root than the installation records may upgrade it only
with a **root transition statement**: the existing recovery bridge with two more
fields, in the schema `hikyo.dev/recovery-bridge/v3`.

- `source_root_sha256`: the root the installation must record.
- `target_root_sha256`: the root the running binary must pin.

Everything a v2 bridge binds stays bound: the exact source and target release, both
policy digests, schemas and migrations, the engine, maintenance mode and
`not_after`. The signature, catalog entry, revocation list, authoring tool and
independent verifier are the existing ones. There is no new cryptography.

The statement is signed by the recovery key of the **new** root, the one pinned in
the binary that evaluates it.

### Rules

1. The statement is refused unless both roots are present, they differ, and the
   target root is the pinned one. A statement of any other schema may not name roots.
2. A route that starts under another root has exactly one possible first step: a
   root transition from the recorded root and the exact installed release. The
   ordinary edges and v2 bridges that leave that release are removed.
3. A root transition is only ever a first step. All later steps stay under the new
   root. An installation already under the new root ignores it, and its ordinary edges
   keep working.
4. Only a normal start (`Boot`) or migration (`Migrate`) of a completed release
   outside maintenance may cross. Preparation, maintenance, restore, recovery and
   resume keep the recorded root. Unattended upgrades never cross: the target refuses
   while it looks for a route, before it writes to the database. On a native host that is
   before the service stops. Where a container runtime swapped the image first, the
   service is already down, and the old image can start again.
5. The statement does not replace the operator's evidence. The fresh backup, its
   drill and the operator attestation stay required, and the attestation binds the
   route digest, which binds the statement digest.
6. The new root digest, trust floor, consumed attestation and pending operation are
   written in one transaction, before the first migration runs. The operation records
   the root it left in `previous_root_digest`.
7. The trust floor carries over. The new root's metadata and catalog are different
   documents, so their sequences must be higher than the ones the installation has
   accepted. The highest release sequence may not go down.

SQLite and PostgreSQL use the same code path and the same stored row. A statement
names one engine, so each engine needs its own.

### Order of work

1. Ship this code in the first release that pins the new root, or earlier. The
   evaluating binary is the target, so older installations need no change first.
2. Rotate the root, continuing the metadata and catalog sequences. Sign one statement per
   engine for every source release still in use, also for releases that had an ordinary edge
   ([ceremony](../operations/recovery-bridge-ceremony.md)).
3. When a root is retired, add its recovery key to `bridgeDeniedSigners` in the same
   release that pins the new one.

## Threat model

**What the statement can and cannot do.** The check runs inside the target binary. It
stops an honest binary from adopting an installation whose root, release or schema
nobody approved. It cannot stop a malicious binary, which could ignore it. The
operator's defence against that is verifying the binary before running it, as today.
For a new root that verification needs the new root's fingerprint from a channel the
operator trusts.

| Threat | Result |
|---|---|
| Forged statement | Refused: it needs the new recovery key's signature and an entry in the recovery-authorized catalog. |
| Statement replayed on another installation | It authorizes every installation on that exact release, engine and root, by design. Each still needs its own attestation, bound to its instance, generation and a single-use nonce. |
| Statement replayed later | Refused after `not_after` (at most 30 days) or once revoked. After the transition the recorded root no longer matches. The expiry uses the host's clock, so a host set back in time extends it. That needs control of the host. |
| Statement used for another release, schema or root | Refused: exact match on every field. |
| Statement omitted or replaced in the bundle | Refused: every catalogued bridge must be present, and its digest is signed. |
| Rollback to an older root | Refused in three ways: `recovery-1` may not sign a routable bridge, edges only move to a higher release sequence, and the trust floor may not go down. A later retired key needs the denial in "Order of work" step 3. |
| Compromised old root | It cannot re-root an installation, because the new root signs. Until an installation moves, the old root still controls it, as today. It could also publish very high sequence numbers. An installation that accepted those refuses the new root's metadata. The remedy is restoring a backup from before that, or signing the new root's metadata above them. |
| Compromised new root | Full compromise, as with any pinned root today. |
| Lost old key | No effect: it signs nothing here. |
| Crash before the transaction commits | Nothing changed. The old binary still runs. |
| Crash after it commits | The installation is under the new root with a pending operation. Only the new root's binary can finish it, also after the statement expired. A revoked statement still blocks the resume, as for other bridges. |
| Going back after the transaction | Restore a backup made by the old binary, and run the old binary. |
| Old binary against a moved installation | Refused: the root differs, and a row with `previous_root_digest` reads as corrupt. |
| Disaster restore of an old-root backup under a new-root binary | Never runs under the new root. The refusal can come after the data was written to the empty target, because the root is compared with the restored row. Discard that target, restore with the old binary, then run the transition. |
| Offline drill | It cannot read the live row, so it plans from the statement's source root. The drill then fails unless the archive's own row records that root. |

**Scope and expiry.** One statement covers one release pair, one engine and one pair of
roots, for at most 30 days. A release that is not named needs its own statement.
Statements for a path of several releases under the old root are not possible:
finish that path first, then cross.

**Pre-ledger databases** record no root, so a legacy nightly bridge does not involve
a transition.

## Alternatives

| Option | Verdict |
|---|---|
| **A. Extend the recovery bridge (v3), signed by the new root** | **Recommended and implemented.** It reuses the format, expiry, revocation, tools and evidence that exist. |
| B. Require the old root's signature too, or only that one | Rejected. It blocks every installation when the old key is lost. When the old key is stolen, its signature proves nothing. A malicious binary would skip the check anyway. It also needs `recovery-1` to sign, which the owner decision R2 on [#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422) excludes. The benefit it would have, continuity from the old root, belongs to authenticating the new binary. |
| C. One general "old root to new root" statement for all releases | Rejected. It is wider than any single upgrade needs, has no schema or release binding, and adds a second signed format to verify and revoke. |
| D. Compile a list of accepted earlier roots into the binary | Rejected. It has no expiry and cannot be revoked without another release. |
| E. An operator flag or manual database edit | Rejected. It has no signature, and it is easy to talk an operator into. |

The cost of A is a statement for every source release and engine that should cross. A
rotation is rare and bridges already need this, so the cost is acceptable.

## Sigstore key rotation

### Today

The recovery-signed policy pins the SHA-256 of the exact `trusted_root.json` file. A
new Rekor shard under the same log key needs no new pin, because `sameRekorV1Log`
accepts any shard under the pinned key. A new log key, log or certificate
authority does need one: a person refreshes the file and signs a new policy
with the offline key.

### How often Sigstore rotates

There is no fixed schedule, and it is not monthly. In
[sigstore/root-signing](https://github.com/sigstore/root-signing),
`trusted_root.json` changed on 2023-02-08, 02-14, 02-20 and 04-04, 2025-01-21,
2025-07-07 and 2025-09-22. The file keeps retired keys with an end date. Hikyo's pinned
file is the current one on 2026-12-22.

The rate may rise. For Rekor v2, Sigstore
[announces](https://blog.sigstore.dev/rekor-v2-ga/) periodic log rotation, tells
clients to take log addresses from its TUF metadata instead of hard-coding them, and
promises a year's notice before it freezes Rekor v1.

Sigstore signs that metadata with [TUF](https://theupdateframework.io/). Its root
file expires and is replaced a few times a year. Its timestamp file expires within
about a week.

### Options

| | A. Exact pin (today) | B. Sigstore's client on each installation | C. TUF chain in the release bundle | D. Accept only added keys |
|---|---|---|---|---|
| Routine rotation | Recovery signature and a Hikyo release | Automatic | Automatic with the next release | Recovery signature or an unauthenticated addition |
| Offline and air-gapped | Works | Fails: `sigstore-go` fetches when its cache expires | Works: verified from the bundle | Works |
| Rollback | Policy sequence | Client cache | Persisted version floor, plus a minimum in the policy | Policy sequence |
| Freeze (old metadata held back) | Not applicable | Detected by expiry | Reported, not refused; the floor holds | Not applicable |
| Expired metadata | Not applicable | Refuses | Reported; expected for a stored bundle | Not applicable |
| Old releases | Verify while the pin keeps old keys | Same, Sigstore keeps retired keys | Same | Same |
| Compromise at Sigstore | Limited by the pin until a person refreshes it | Accepts what a threshold of Sigstore's root keys signs | Same as B, plus a recovery-signed override | Same as A |
| v1.0.0 and v1.1.0 | Unchanged | Cannot be changed | Cannot be changed | Cannot be changed |

### Recommendation: option C

The release process puts Sigstore's signed TUF chain in the offline bundle. The
installation verifies it, without network access, from a Sigstore TUF root that
Hikyo's recovery-signed policy pins. `go-tuf` is already a dependency and does the
verification. The installation persists the TUF versions it has accepted and refuses
lower ones.

- Hikyo's identity checks (issuer, repository, workflow, ref, runner) stay pinned and
  recovery-signed. Sigstore's metadata supplies keys, never identities.
- A key that the chain does not authenticate is refused, and a missing or broken chain
  is a refusal. Verification is never skipped.
- Expiry is only a freshness signal, because a stored bundle outlives a timestamp of
  about a week. The release's own transparency entry must not supply the reference
  time, since those keys are what verify it.
- The trade: a threshold compromise of Sigstore's root keys would be followed
  automatically, where the exact pin waits for a person. The pinned identities do not help
  against it, because such an attacker can certify any identity. An optional
  recovery-signed override lets Hikyo withdraw a key first. This risk buys not
  depending on a ceremony for each rotation, and avoids a rushed one.

**How often a person acts under C:** never for a routine rotation. Only when Sigstore
resets its TUF root without a chain from the pinned one, when the proof format changes
(Rekor v2 proofs need their own code either way), or for an emergency withdrawal.

**v1.0.0 and v1.1.0** keep the frozen pin in their binaries. The arrangement in the
[stable workflow signing ADR](./stable-workflow-signing.md) for them does not change.

If C does not pass its own review, keep A and let the recovery key delegate the pin
update to a separate, short-lived key. That still needs a person for each rotation.

The design, open points and acceptance criteria are in
[#2062](https://github.com/Hikyo-Org/Hikyo/issues/2062). It is not part of this change.

### What this change keeps open for it

- Sigstore material is in neither the release root digest nor the transition
  statement, so a Sigstore rotation never needs a root transition.
- The control row can gain a TUF version floor beside the trust floor.
- Nothing here depends on Rekor v1 or its proof format.

One coupling already exists: bridges and routes bind the policy digest. Option C must
therefore keep that digest unchanged when Sigstore rotates.

## Proposed amendments to locked ADRs

These are proposals. They take effect only through the amendment procedure in
[GOVERNANCE.md](../../GOVERNANCE.md#amendment-procedure).

**[stable-workflow-signing.md](./stable-workflow-signing.md), "Recovery bridges
(#1422)", R2.** Add after the sentence that lists the routable bridges:

> An installation that records another release root than the target pins needs
> `recovery-bridge/v3`, which also names both roots
> ([release root transition](./release-root-transition.md)). `recovery-bridge/v2`
> routes only between releases under one root. The `recovery-1` denial applies to v3
> as well.

**The same ADR, the v1.x paragraph on Rekor shard rotation.** Replace "only through a
recovery bridge, which needs the owner's recovery-2 rotation first" with:

> only through a recovery bridge that is also a root transition
> (`recovery-bridge/v3`), which needs the owner's recovery-2 rotation first

**[signed-upgrade-compatibility.md](./signed-upgrade-compatibility.md), the paragraph
on edge authority.** Add:

> The recorded release root changes only with an upgrade whose first step is a
> recovery-signed root transition naming both roots. It is written in the same
> transaction as the pending operation.

**Both ADRs, the pinned Fulcio and Rekor material.** Only if
[#2062](https://github.com/Hikyo-Org/Hikyo/issues/2062) is accepted and implemented,
replace the exact pin with:

> The policy pins a Sigstore TUF root. Fulcio, Rekor and checkpoint keys come from the
> TUF chain in the offline bundle, verified from that root without network access,
> with a persisted version floor. Issuer, repository, workflow, ref and runner stay
> pinned in the recovery-signed policy.

## Consequences

- The rotation to `recovery-2` can reach existing installations. It still needs the
  owner's ceremony, which nothing here performs.
- A transition is always a manual upgrade with a maintenance window.
- An installation that misses the 30-day window needs a newly signed statement.
- Automatic upgrades refuse across a rotation and tell the operator to use the manual
  procedure.
- No tool authors a non-legacy recovery bridge for a nightly source. An enrolled
  nightly installation needs that tool before it can cross.
