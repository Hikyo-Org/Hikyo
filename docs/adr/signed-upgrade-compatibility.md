# Signed upgrade compatibility and platform orchestration

> **Terminology amendment (2026-11-27, [#1334](https://github.com/Hikyo-Org/Hikyo/issues/1334)):** wording aligned to [GLOSSARY.md](../../GLOSSARY.md) ("installation" to instance, "root key file" to root key); no decision changed. Owner-authorized in place of the cross-model review in GOVERNANCE.md; see the governance ticket.

> **Partial supersession by the [hosted-service ADR](./hosted-service.md) (locked 2026-11-06; not operative until the matching implementation PR merges):** "default is full stop on PostgreSQL HA" and the absence of an N-1 window, for all PostgreSQL HA deployments. The maintenance procedure remains the declared fallback. See its supersession register.

> **Approved container custody exception (2026-09-13):** The owner explicitly
> selected encrypted local custody for deployments enrolled in unattended
> container upgrades, after disclosure that this grants the opted-in container
> recovery authority. The exception below supersedes operator/server custody
> separation only for this mode. Its execution design and acceptance criteria
> are [recorded separately](../design/unattended-container-upgrades.md); this
> approval does not claim that container automation has shipped or that its
> broader implementation has passed the existing safety gates.

> **Automatic security maintenance amendment (proposed 2026-11-04, #1068):** The
> [security-maintenance ADR](./security-maintenance.md) applies the proven
> pre-schema-write abort below to a failure before write intent: the journal's own source
> image may lift the backup fence and serve, and its coordinator may restore that image.
> It also lets an automatic scratch drill record that no credential scope exists when
> nothing can hold one. Operative only when its reviewed PR merges.
>
> **Owner decision, 2026-11-04 (operative with the same PR):** a failed security-maintenance
> update rolls back automatically to its proven pre-update snapshot while durable maintenance
> proves no tenant write could have committed since. This supersedes, for that window only, the
> statements below that a restore after possible schema writes is operator-held and that there
> is no automatic database or old-image rollback. It restores the exact pre-update state,
> keeping the restore epoch and incarnation, so it does not use the recovery semantics of
> `restore run`, which stay required
> for any older backup. After the final gate has opened writes, nothing here applies.

> **Client nightly self-update amendment (2026-09-26, owner requested):** On
> platforms without a supported server host (macOS and Windows), `hikyo upgrade`,
> `hikyo update check` and the pre-command update prompt install a verified
> nightly over the running CLI executable. Verification is unchanged: complete
> signed inventory, current policy, rollback floor and the authenticated native
> archive. Linux keeps staging only, because its CLI binary may be a systemd
> server's executable that only `sudo hikyo upgrade` may replace after backup and
> scratch-restore proof. A replaced client binary still meets the production
> boot gate before serving. A privileged process refuses to replace a
> user-owned executable. See [the handoff](../handoff/client-nightly-upgrade.md).

> **Platform-download amendment (2026-09-11, owner requested):** Automatic
> upgrades fetch only the native OS/architecture binary archive and required
> metadata. The complete signed manifest remains unchanged; v2 runtime bundles
> verify a closed platform selection. Complete v1 offline bundles remain
> supported. Historical intermediate executables without v2 support are refused
> before service fencing or migration. See [artifact verification](../operations/upgrade-artifacts.md#nightly-profile).

> **Declared stable-signing amendment (2026-09-08):** The owner selected online keyless stable signing with reviewed draft publication. [Stable workflow signing](stable-workflow-signing.md) supersedes the historical offline stable ceremony after implementation merge and explicit recovery-signed policy activation. The existing root remains; activation and 1.0 publication are pending.

Status: locked upon merge of the #638 governance and legacy-retirement PR, 2026-09-05.
Native Codex high-effort review completed in three rounds, final verdict SOUND.
The accompanying retirement code satisfies the prerequisite to make this decision operative.
Implementation of the compatibility foundations remains a mandatory 1.0 gate.

## Decision and release boundary

Use a signed, directed release-compatibility graph. An edge is permission to
upgrade from one exact release identity and schema set to one exact target.
Direct skips are allowed only when the target declares that edge safe, by name or
with its oldest declared source (direct upgrades amendment below). Otherwise
choose the shortest verified route; deterministic ascending release sequence
breaks ties. Never infer compatibility from SemVer, a higher schema number,
GitHub's latest release, or the presence of migration files.

Before 1.0, implement compatibility metadata, signed release binding, the
applied-release ledger, an explicit legacy genesis edge and a migration gate on
SQLite and PostgreSQL. Automated platform application is disabled until its
backup, drain, health, rollback and restart-recovery acceptance passes. Manual
deployment remains supported, subject to the same target-binary migration gate.

The current remote updater is unsafe legacy: its rollback can restore a database
after schema writes and its Flux script uses ambient Git authority. The governance PR must
hard-disable remote application in configuration,
service admission and the standalone helper, including previously queued jobs.
Retire the existing Compose, systemd and host-helper Flux apply/rollback paths.
Preserve metadata, update checks and verified manual downloads. Replacement
platform orchestration is a separate implementation, not a flag that re-enables
those scripts.

## Release identity and trust

> **Owner-locked declared amendment (2026-11-02, [#1124](https://github.com/Hikyo-Org/Hikyo/issues/1124), decisions DEC-14 and DEC-15 in the [post-quantum migration ADR](./post-quantum-migration.md#decision-register); originating ticket [#638](https://github.com/Hikyo-Org/Hikyo/issues/638) reopened; this amendment covers only this section; operative only when the pull request implementing [#1132](https://github.com/Hikyo-Org/Hikyo/issues/1132) ([#1192](https://github.com/Hikyo-Org/Hikyo/pull/1192)) merges). Independent adversarial review is required; cross-provider review is SKIPPED by explicit owner instruction (2026-11-02) and is not CLEAN.** Trust documents (root, metadata, catalog, stable policy, nightly policies, bridges) gain a PQ-capable form valid only when the pinned required signature set verifies; progression is sequence-only; a PQ authenticity claim is made only after a persisted verification that required every algorithm. How PQ keys first reach existing installs is unsolved and is a #1132 feasibility question: the claim stays HOLD until #1132 closes or registers every binary-replacement path, and the nightly track and image replacement have no PQ signer. Stable ML-DSA signatures would come from a maintainer-held key at the local publish step, not from keyless CI; keyless signing is unchanged and stays a classical exception. Backup custody landed as the 2026-11-02 banner on that ADR's custody section.
>
> **Implementation note ([#1132](https://github.com/Hikyo-Org/Hikyo/issues/1132), not owner-locked, neutral on outcome):** the implementing pull request adds readers, verifiers and nonproduction test fixtures only. It activates no signer, root, key or trust file and makes no shipping path require a PQ signature. Its design choices are not part of this amendment and are open to the reviewer and the owner: a recovery-signed keyset of release keys, separate recovery and release signer roles, and a PQ verification record kept apart from the classical floor (persisting it on a host is not built). See the [#1132 handoff](../handoff/1132-release-verifiers.md).

A stable release identity includes the version, monotonically increasing release
sequence, source commit, compatibility artifact digest and release manifest
digest. The existing offline-root-authorized release manifest binds the exact
compatibility artifact bytes alongside binary provenance, image and chart
digests. The compatibility artifact cannot contain its own or its containing
manifest's digest; those identities come from the verified enclosing manifest.
The binary embeds the source-owned declaration and its digest, avoiding a
self-referential binary/manifest hash. Runtime callers pass the verified release
envelope separately; the target verifies it against the pinned release trust.

Each target declaration is a closed, versioned schema naming the target version,
sequence, exact source release identities, exact source and target ordered
migration manifests (version plus SHA-256 of every migration), supported engines,
and edge mode: `restart` or `maintenance`. Unknown schema versions, fields,
engines, modes, duplicate or inconsistent nodes, missing source proof, cycles,
and descending sequences refuse. Maximum graph: 256 releases, 1024 edges,
32 hops; oversize graphs refuse without truncation. Same-release restarts require
identical release and migration digests and are not upgrade edges.

> **Direct upgrades amendment (requested by the owner, 2027-01-01; originating ticket [#638](https://github.com/Hikyo-Org/Hikyo/issues/638)). It is in force only when the owner merges the pull request that adds it.** It weakens this record. The list below names each point. Review: see the [review record](#review-record).
>
> Problem: an installation could only follow edges that name its exact release. A nightly names at most eight predecessors, and none from before a change of the nightly signing policy. A stable release and a nightly never name each other. Installations of nightly 144 and older had no route at all. No nightly could ever reach a stable release, because its sequence was higher than every stable sequence.
>
> Decision:
>
> - **The installed release may take a direct edge that no declaration names.** The target's signed declaration still decides: its exact migration list must start with the exact migrations of the installed release, and the installed release must be at least as new as the oldest database that the target declares as a source, the *floor*. Today that is `legacy/v1`, which is older than every published release. Both releases must be authenticated by the current recovery-signed catalog, and the measured database must equal what the installed release signed.
> - **Directions.** From stable to nightly and from nightly to nightly: to a higher sequence. From nightly to stable: also only to a higher major, minor or patch, as below. From stable to stable: unchanged, only a declared edge.
> - **What gets weaker.**
>   - A target no longer names each release that may upgrade to it. The check of the migrations and the floor replaces that review of each pair, also without a change of policy.
>   - A change of trust profile or signing policy no longer needs a recovery-signed bridge for the exact pair. The recovery key still decides which policies count, because it signs the catalog that lists them.
>   - A revoked or expired bridge closes only its own pair of releases. The same installed release can still go directly to a later target. To block that, revoke the target or remove the policy from the catalog.
>   - From stable to stable still needs a declared edge, but two upgrades can go around it: first to a nightly, then to the stable release.
>   - A stable installation now accepts a release that only the keyless nightly workflow signed. So a takeover of that workflow can reach stable installations under the default `compat` release trust, and there is no way back to the stable release with the same number. `sudo hikyo upgrade` asks before this step. In a container with unattended upgrades, the choice of the image is the decision, and an image updater that follows a moving tag makes it without a person. `HIKYO_RELEASE_TRUST=strict` blocks it: each release then needs an approved digest or a post-quantum signature.
> - **What stays.** Each upgrade needs the encrypted backup, the restore drill and the attestation that the operator's key signs for this installation. Bridges stay for an exit from a revoked release and for a change of the release root. Route discovery with the current nightly policy refuses a revoked nightly, so it gets no direct edge, as source or as target. The manual assembler requires a nightly policy file for the same reason, and the operator must pass the current one. A bundle that was assembled before the revocation still verifies.
> - **One sequence line.** A nightly takes ten times its run number. A stable release takes one more than the highest of two numbers: the last stable sequence, and ten times the highest nightly run in its history. The line starts at 1751. A direct edge never leads to a release below it, because those programs do not know this rule.
>
> Duties that follow:
>
> - Migrations are append-only. A published migration never changes, and a new one always comes after all published ones.
> - To raise the floor, replace the `legacy/v1` entry in `release/compatibility/sources.json` with an entry at the new floor. Never delete it: then the oldest source that is left becomes the floor. Installations below the new floor first upgrade to the last release with the old floor. Keep that release published and name it in the release notes, because a route finds it alone only while later releases under the same policy still refer to it.
> - Keep a replaced nightly policy in the catalog, and keep its releases published, as long as installations can run them. Without the signed evidence of the installed release there is no direct edge.
>
> Limit: a published release cannot gain this. `1.0.0`, `1.1.0` and every nightly with a sequence below 1751 cannot be the target of a direct edge. Their installations go to a later release.

Every traversed node must be authenticated by its target's verified manifest.
Ordinary edges require that target-manifest authorization, by name or as a direct
edge of the amendment above; a recovery-root-signed
bridge is the sole exceptional edge authority and may authorize an otherwise
absent edge after compromise. It never substitutes for normal independent
authentication of the target artifact and exact migration identity. A discovery response is only a locator; downloaded metadata is verified
before planning. Cache trust is revalidated on use against current authorized
revocations. Revoked, withdrawn or unavailable bridge artifacts refuse the route;
no substitution with a similarly named version. An installed revoked source is
not executed or downloaded as a route hop: emergency exit is allowed only through
a recovery-root-signed bridge declaration naming its exact stored source identity
and an independently trusted target. Revoked artifacts are never reinstalled.
Plans pin all manifests and
artifacts before the first stop, and revalidate immediately before application.

Nightly uses a separate, explicitly weaker `nightly/v1` keyless trust profile.
Its versioned policy pins the Fulcio trust roots, Rekor public keys/checkpoint
identity, OIDC issuer, canonical repository identity, exact workflow path and
protected main ref. A Sigstore bundle binds the compatibility declaration and
the exact version, tag, source commit and a closed inventory of every published
asset (name, type, platform and SHA-256 digest), including all archives, native
packages, compatibility declaration, binary provenance, checksums and metadata.
When OCI artifacts exist it binds their exact repository and manifest/index
digests too. Missing, extra, duplicate or substituted assets refuse; publication
cannot add an unbound executable later. The bundle also binds certificate
identity and validity, signed integrated time,
and verified log inclusion proof/checkpoint. Verification is offline from the
complete bundle and pinned policy, without trusting local wall time as evidence
that an expired certificate was valid at signing. Missing material, wrong issuer,
workflow/ref/repository, invalid inclusion, or a changed digest refuses. Policy
rotation is recovery-root-authorized. Use the existing maintained Cosign/Sigstore
verification tools; no new cryptographic verifier. Unsigned current nightlies
cannot claim this profile. The gated server refuses an unsigned nightly upgrade
of a populated database until a valid profile and bridge exist.

> **Declared amendment, nightly numbering (decided by the owner, 2026-12-31, [#1813](https://github.com/Hikyo-Org/Hikyo/issues/1813); originating ticket [#638](https://github.com/Hikyo-Org/Hikyo/issues/638)).** It does not weaken this record. An independent adversarial review ran on 2026-12-31, in separate sessions, by the provider of the model that also wrote the change. The owner removed the mandatory cross-model review for this repository on 2026-10-29.
>
> A nightly now gets the next patch version after the latest stable release: after `1.1.0` it is `1.1.1-nightly...`. This replaces the choice of [#727](https://github.com/Hikyo-Org/Hikyo/pull/727), which kept the number of that stable release. Every SemVer tool now sorts a nightly after the stable release that it follows. The rule below does not change. Its effect on the new numbers: `1.1.1-nightly...` cannot transition to `1.1.1`, although SemVer sorts `1.1.1` higher, because the nightly can hold migrations that `1.1.1` lacks. In the other direction, the update check no longer offers `1.1.1-nightly...` to an installed `1.1.1`, because that nightly got its number before `1.1.1` was published. Signed routes from stable to nightly compare sequences, not versions. Published nightlies keep their number.

Nightly-to-stable transitions require a stable version strictly greater than the
nightly's major/minor/patch number, even when the target release sequence is newer.
For example, `1.1.0-nightly...` cannot transition to `1.1.0`; `1.1.1` or higher
is eligible only with the normal forward compatibility proofs. In the same
way, `1.1.1-nightly...` cannot transition to `1.1.1`, only to `1.1.2` or higher.

Nightly never authorizes a stable edge or stable identity. Nightly application
is explicit CLI only; no nightly WebUI apply. An exit
from a revoked stable source requires two proofs: a recovery-root-signed bridge
statement authorizes the exact source/target release identities and trust-policy
digests; an operator attestation binds that bridge digest to the instance,
restore epoch, generation, backup receipt and one-use nonce. The target verifies
both and consumes the nonce with its pending-operation transaction. This avoids
requiring the project release signer to sign each customer's instance while
preventing instance-local replay. Neither proof relaxes the target's normal
stable signature checks. A revoked source remains inspectable as installed
state, never executable as an intermediate bridge. No silent stable-to-nightly
fallback exists.

## Applied-release and migration state

Keep one instance-wide durable applied-release record outside tenant resources.
It stores release identity, migration-set digest, instance identity, restore
epoch and one monotonically increasing upgrade generation. It is not an audit
replacement. A pending operation stores the immutable source/target, route and
hop, generation, maintenance state, pre-upgrade backup identity and phase.
The phases are `prepared`, `schema-write-started`, `schema-applied`, `healthy`
and `restore-required`. Record the pending operation durably before any schema
write. Record `schema-write-started` durably before handing control to goose.
If a crash makes the write boundary ambiguous, assume schema writes happened.

Migration, server startup and explicit `hikyo migrate` share one gate. Its lock
covers state inspection, pending-state commit, migration, exact schema
verification and applied-state commit, with the existing SQLite host lock or
PostgreSQL advisory lock. The gate checks release proof and source identity
independently of discovery and any helper/controller. A client-supplied flag,
environment variable, manifest path or claimed previous version is not authority.
The exact source schema and identity must match the durable database state.
Only the same verified target and upgrade generation may resume an interrupted
operation; a different target, lower version, unknown applied migration or
changed migration digest refuses serving and migration.

The bootstrap operation must be atomic and fail closed even before the ledger
table exists. While holding the migration lock, inspect the full existing schema
and goose applied set read-only, validate the explicit genesis declaration, then
create the control tables and durable pending row in one database transaction
before ordinary schema migrations. The control-table transaction's crash
outcomes are either absent or complete. Fresh empty installs have a distinct
genesis identity. A populated pre-ledger database is accepted only when its exact
schema fingerprint and migration manifest match a documented legacy genesis;
never label an arbitrary old database as the current release.

Legacy binaries cannot enforce a new gate. The first hop therefore requires
operator-enforced full stop of every pre-gate writer and a verified backup before
installing the first gated binary. This limit is documented, tested as an
operational precondition, and never presented as retroactive protection against
an old binary or an administrator with direct datastore access.

## Maintenance and HA

Any schema-changing, bridge or rolling-incompatible route uses durable
maintenance across the complete route. Public tenant operations and all
background writers refuse while maintenance is active; operational health and
local recovery inspection remain available without secrets. Gates check the
maintenance generation inside each write transaction. Fences invalidate old
singleton leases. In-flight work is drained before migration, and already
admitted writes must finish or abort before the gate obtains exclusive authority.

Default is full stop on PostgreSQL HA. A rolling `restart` edge is permitted
only for an unchanged exact schema and an explicitly tested binary-skew pair;
it grants no general major-version or N-1 window. The helper/controller verifies
all server writers have stopped for maintenance, then runs one target migrator.
The maintenance marker survives process, pod, controller and host restarts.
Loss of coordination, observation or proof leaves maintenance enabled.

> **Admission fence amendment (proposed 2026-12-22, accepted by the owner on 2026-12-24, [#2086](https://github.com/Hikyo-Org/Hikyo/issues/2086), requirement LT12 in [#1620](https://github.com/Hikyo-Org/Hikyo/issues/1620); originating ticket [#638](https://github.com/Hikyo-Org/Hikyo/issues/638); operative when [#2175](https://github.com/Hikyo-Org/Hikyo/pull/2175) merges).** Independent Standards and Spec reviews ran, by the model that also wrote the change (`claude-opus-5-6`), in separate sessions. [GOVERNANCE.md](../../GOVERNANCE.md#amendment-procedure) also asks to reopen the originating ticket and for a cross-model review. Neither happened. The owner accepted the amendment and ordered the merge of #2175 on 2026-12-24 with both steps open. The cross-model review has not run and is not CLEAN.
>
> This amendment replaces the lock mechanism described below the banner, on PostgreSQL only. Which transactions are checked, what is compared and when a process is refused do not change.
>
> - A transaction takes `LOCK TABLE upgrade_control IN ROW SHARE MODE` together with `BEGIN`, then reads the control row, instance identity and credential epochs in one statement. A backup export and a host recovery take the lock in a later statement, and PostgreSQL refuses it there once a snapshot exists. The lock takes no snapshot, so that read sees whatever a fence committed while the transaction waited. It replaces the shared row lock, which gave every read a transaction ID, a WAL record and an fsync.
> - Every maintenance update of the control row, except the trust refresh below and a restore, which locks every table `ACCESS EXCLUSIVE`, first takes `LOCK TABLE upgrade_control IN EXCLUSIVE MODE`. It waits for admitted transactions to finish, and later ones queue behind it instead of starving it. One attempt waits at most 1 second, then steps aside for 250 ms, doubling to at most 4 seconds, and tries again. Nothing cancels a transaction that keeps it waiting: LT12's 60 second bound stays with #2086.
> - Maintenance also keeps the exclusive row lock. It still waits for a release from before this change, whose `FOR SHARE` conflicts with both locks.
> - A healthy restart that only refreshes the trust floors takes the row lock but not the table lock, because runtime admission compares neither floor.
> - A standby is still refused. Previously the write-mode transaction failed there; now the check asks `pg_is_in_recovery()`.
> - Limit: maintenance run by a binary from before this change does not wait for transactions of a newer runtime. New transactions are still refused, but ones already open can commit after it. Route checks refuse an older binary as an upgrade target. What remains is `hikyo upgrade operator rotate` from an old binary, and a signed nightly-to-stable bridge to a release built from older code. Both need the server stopped first.

> **Database binding amendment (decided by the owner, 2026-12-30, [#2072](https://github.com/Hikyo-Org/Hikyo/issues/2072); originating ticket [#638](https://github.com/Hikyo-Org/Hikyo/issues/638)).** It adds a refusal and removes none, so it does not weaken this record. An independent adversarial review ran on 2026-12-30, in a separate session, by the model that also wrote the change (`claude-opus-5-6`). The owner removed the mandatory cross-model review for this repository on 2026-10-29. An independent adversarial review stays required, and it ran, with the same provider.
>
> SQLite is unchanged: its admission already binds the path and the file.
>
> - On PostgreSQL, boot admission also records which database it checked: the database OID and the system identifier of the server (`pg_control_system()`). Every transaction of a running server compares both, in the statement that already reads the control row. Backup preparation and recovery compare the whole control row, without these two. A `CREATE DATABASE ... TEMPLATE` clone or a restored copy repeats the installation identity, the schema and the generation, but not these two, and is refused.
> - The binding lives in the memory of the process and is never stored. Every start checks the database it finds in full and binds to that one, so an existing installation, a `TEMPLATE` clone and a database that `pg_upgrade` moved need a restart and nothing else. A `pg_dump` copy numbers its columns differently, so the start refuses it on its schema, as it did before. After `hikyo restore run` the start also needs new evidence, as before. There is no migration.
> - Limit: a byte copy of a whole server (`pg_basebackup`, a disk snapshot) repeats both values. A promoted standby is such a copy and must keep working. Two running copies of one server are therefore not told apart by this check. The live source proof of a rollout still tells them apart, because it takes locks that only the same running server can see.
> - The database role must be able to run `pg_control_system()`, which PostgreSQL grants to every role by default. A start without that right is refused, and the message names the function.

The structural fence is one upgrade-control row. Each process is admitted with
an exact release identity and generation at boot. Every domain transaction,
including reads which can acquire a write path, holds a shared row lock and
compares both identities before accessing tenant state. Direct adapter, dynamic,
crypto, retention, backup and scheduler writer transactions carry the same
check; migrations alone use the exclusive gate. Maintenance activation obtains
an exclusive row lock, which waits for already-admitted transactions to finish,
and increments the generation atomically. No new domain transaction is admitted
while maintenance is active. On SQLite BEGIN IMMEDIATE serializes writers; the
same persisted identity check still applies. Clearing maintenance does not renew
old process identities: every stale or partitioned process must restart and pass
boot admission. HA heartbeat observations alone never count as exclusion. Tests
cover a paused transaction, an old process returning after completion, direct
runtime writers, and crashes after each phase and each migration commit.

## Backup and restore custody

> **Declared amendment, derived from the owner's register decisions ([DEC-07, 11 and 14](./post-quantum-migration.md#decision-register)) and narrowed in review; not owner-locked (2026-11-02, [#1124](https://github.com/Hikyo-Org/Hikyo/issues/1124), decisions in the [post-quantum migration ADR](./post-quantum-migration.md#decision-register); originating ticket [#638](https://github.com/Hikyo-Org/Hikyo/issues/638) reopened; operative when the [#1126](https://github.com/Hikyo-Org/Hikyo/issues/1126) implementation merges; cross-provider review SKIPPED by explicit owner instruction, not CLEAN; independent adversarial review is recorded on the amendment PR):** receipts gain an algorithm-bearing recipient namespace as `backup-receipt/v2`, and `backup-receipt/v1` keeps its meaning. A receipt is an unsigned public marker, so provenance needs a signed binding. The operator P-256 attestation key is unchanged; #1132 may add a PQ signature alongside it. Unmet part, registered as E-19 in the migration policy: only upgrade exports emit a receipt today, so "every export path emits a receipt" is not met, receipts are unsigned, and `restore run` and `restore drill` do not accept one. Strict backups stay on HOLD until every export path emits a signed receipt that both accept. This amendment covers only this section; release identity and trust stay as locked.

> **Note on the banner above (not owner-locked; added in review, 2026-11-04).** Relation to the text below: the description of `backup-receipt/v1` in this section stays correct for v1 and is superseded only within this section's receipt namespace. Release identity and trust, and every other section, are unchanged. Historical text below is preserved.

> **Lost host amendment (decided by the owner, 2026-12-30, [#1791](https://github.com/Hikyo-Org/Hikyo/issues/1791); originating ticket [#638](https://github.com/Hikyo-Org/Hikyo/issues/638)).** It does not weaken this record. Until now the only way to restore on a new host was to put back a copy of the whole state directory, which nothing checked. An independent adversarial review ran on 2026-12-30, in a separate session, by the model that also wrote the change (`claude-opus-5-6`). The owner removed the mandatory cross-model review for this repository on 2026-10-29. An independent adversarial review stays required, and it ran, with the same provider.
>
> - `hikyo backup custody-export` writes one file with the public part of the state directory: the operator pin with its epoch floor, the release trust that was seen, and the revoked bridges. A fixed list of names says what goes in. The root key, the backup identity, the operator signing key and the encrypted vault of an unattended installation never do.
> - `hikyo restore run --custody FILE` puts that custody in a new state directory, after the archive has been authenticated and its release trust checked, and before any data is written. The archive names the installation, its restore epoch and its generation. A bundle of another installation is refused, and so is one with a lower epoch, or with the same epoch and a lower generation: an upgrade, a rotation, a restore, or the first start after one of these happened after it. That start raises the generation again, so the export refuses until the installation is healthy. The operator's own copy of the public key must match the pin in the bundle, so a bundle alone never says which operator key is valid.
> - A bundle never replaces the state of an installation that exists: a state directory that holds anything but lock files or this same custody is refused.
> - Every production `restore run` of an archive with an upgrade ledger, with or without a bundle, now compares the installation in the host's custody with the one in the archive before it writes. Until now that happened after the data had been published.
> - Limit, age: nothing tells that a rotation, an upgrade or a revocation happened after both the bundle and the archive were made, or that a bridge was revoked between two upgrades. A restore sets the epoch to one more than the highest credential epoch in its archive, so after an older archive was restored the epoch can be lower than in an earlier bundle. Two restores of the same archive can also give the same epoch: a current bundle can then be refused for an archive of the abandoned history that has a higher generation. A copied state directory has the same limits. The guide therefore asks for a new bundle after every upgrade, restore and rotation, and for the old one to be destroyed.
> - Limit, origin: the bundle is not signed. Someone who can write to it can take out revocations and trust floors, or raise its epoch. The operator key stays safe, because it is compared with the operator's own copy. The export and the restore print the SHA-256 and the content, and the guide asks to keep the file where nobody else can write.
> - An unattended installation has its operator key only in the vault of the lost host. It is restored as a manual installation, and the existing local break-glass rotation puts the operator's own key in place.
> - Afterwards the new host needs the same as any restored installation: fresh evidence signed with the operator key, and a confirmed Apply.

### Approved local custody for opted-in containers (2026-09-13)

Unattended container upgrades require an explicit, default-off enrollment chosen
by the operator from initial deployment. Manual deployments keep their existing
custody and evidence requirements. Enrollment grants permission to automate the
verified upgrade procedure; a flag is still not proof of release compatibility,
source identity, backup recoverability or writer exclusion.

For this mode only, the opted-in container may hold a persistent encrypted local
vault containing the backup identity, attestation private key and root escrow.
The vault is wrapped with a secret derived from the instance root key, using
the existing custody implementation. The container can unlock it without human
input. Whoever controls that runtime and root key therefore obtains recovery
and attestation authority. Its attestation is local operational evidence, not
independent evidence against a compromised runtime. This is the expressly
approved change to the custody boundary; it does not provide an off-host
disaster-recovery copy.

Persist the encrypted vault, instance identity, upgrade journal and encrypted
backup across container replacement. Keep private material out of command
arguments, environment values, logs and public evidence. Existing manual and
systemd separation requirements remain unchanged. No Docker socket, deployment
controller credentials, Kubernetes workload-control credentials or Git authority
are granted to the server by this exception.

The candidate is the exact running signed image release, never a separately
discovered latest release. Preserve authenticated route and target checks,
verified encrypted backup plus same-engine scratch restore, durable writer
exclusion before backup, fail-closed admission and explicit recovery after
uncertain writes. There is no automatic database or old-image rollback.

The initial implementation covers Docker with SQLite and non-HA,
single-replica Kubernetes with PostgreSQL and an operator-provisioned empty
same-engine scratch database. Execution, fencing compatibility and restart
acceptance must be demonstrated before claiming support. The design
does not relax the platform-automation acceptance gate or authorize HA rolling
migrations. See [the design and acceptance criteria](../design/unattended-container-upgrades.md).

> **Restore proof amendment (proposed 2026-12-30, decided by the owner 2026-12-31, [#2394](https://github.com/Hikyo-Org/Hikyo/issues/2394); originating ticket [#638](https://github.com/Hikyo-Org/Hikyo/issues/638), reopened).** Until now the vault's attestation key signed only for an automatic upgrade, so after a restore an installation could not start as an unattended one.
>
> - One explicit command, `hikyo restore prove`, may also sign with that key: for a database of this installation that a restore left without valid evidence. It needs the same authority as the key itself, the runtime and the root key.
> - It makes the same evidence as an upgrade: a new encrypted backup of the restored database, a scratch restore of it with the credential proof, and a signed attestation. The gate checks it as before.
> - The server never signs for a restore. Without that command a restored database stays refused, unless the operator goes on as a manual installation and signs the evidence.
> - A restore ends an upgrade that failed: the command removes its journal. The backup of that upgrade stays. A rollback by the security coordinator still blocks both commands.
> - The attestation stays local operational evidence, as described above.
> - An independent adversarial review ran on 2026-12-30, by the model that also wrote the change (`claude-opus-5-6`). It judged that this drops no check and does not weaken the record. The owner removed the mandatory cross-model review for this repository on 2026-10-29. An independent adversarial review stays required, and it ran, with the same provider. No review by another provider ran.

### Operator-approved local custody for nightly CLI upgrades (2026-09-06)

The operator explicitly approved running a single `sudo hikyo upgrade` command
on the server, with encrypted operator-only recovery keys stored locally. For
this nightly CLI flow, the operator process may hold an encrypted age identity,
an independent attestation key and root-key escrow in a root-owned directory
outside the runtime user's writable paths. Private material is decrypted only
in operator-process memory and is never placed in server environment
variables, command arguments, public evidence directories or the database.
The unprivileged server and host adapter receive public evidence only. This
explicit exception supersedes the off-host custody requirement below for this
flow; it does not establish an off-host disaster-recovery copy.

Amended 2026-09-07, operator decision: the vault is wrapped with a secret
derived from the instance's root key file instead of an interactive
passphrase. Everything the vault protects is already reachable by whoever can
read that root-owned file, so a second human-held secret added a prompt without
adding a boundary, and it prevented unattended upgrades. The vault stays
encrypted at rest and unlocks only for a process that can read the root key.
A vault created under the passphrase design is rewrapped once, asking for the
passphrase a last time, so the backup identity that decrypts earlier upgrade
backups is preserved. The attestation key therefore attests root-level
authority on the host, which is what the earlier passphrase also amounted to.

The CLI automates authenticated release discovery, complete bundle assembly,
encrypted export, real scratch restore and credential proof, installation,
migration and bounded health checks. Build trust pins and migration policy are
embedded. The final release signature remains detached because its signed
manifest covers the final executable bytes; the CLI fetches and verifies it.
No manual evidence assembly is required. Existing unsigned instances enter
through their exact recovery-signed bridge. Intermediate hops remain in
maintenance, and every executable independently enforces the runtime gate.

The operator CLI owns a durable host journal and persistent systemd startup
fence. Before invoking migration it records an uncertain-write boundary. A
failed or interrupted post-boundary operation never automatically restarts an
older binary or restores a database. A later invocation reconciles the journal
with authenticated database state before continuing. The retired remote apply
protocol remains disabled; this exception grants no service-control privilege
to the Hikyo server, browser or remote client.

Populated-database upgrades require a verified pre-upgrade backup; this
explicitly supersedes the existing loud no-recipient skip as a successful
upgrade outcome. A fresh empty database needs no source-data backup. Ordinary
same-release restarts with no pending schema change are not backup-triggering
upgrades.

The encrypted backup manifest and a public `backup-receipt/v1` bind backup ID,
SHA-256 ciphertext digest, instance ID, exact source release and migration-set
identity, restore epoch, route generation and recipient fingerprints. Before
stopping workloads, an operator-controlled drill process verifies decryption,
root-key escrow and restore against a scratch target; it issues an
`upgrade-attestation/v1` naming the receipt digest, verified bridge/route digest,
instance, epoch, generation, target, issue/expiry times and one-use nonce.
Attestations expire after 24 hours and are consumed with pending-state creation.
The signing key is an instance-local operator recovery/attestation key held
outside the server and deployment controller. Its public key is pinned during
local installation; rotation requires the prior key or local break-glass custody
and increments the epoch, invalidating pending attestations. Use the configured
standard signature tooling, not custom cryptographic signing code.

Helpers and target binaries verify these public receipts and signatures without
receiving age identities, root-key escrow secrets or attestation private keys.
They compare the ciphertext digest against the existing encrypted backup and
match all receipt fields to live source state. An unsigned filename, timestamp,
successful upload, stale drill or bare claim of backup success is insufficient.
The public receipt contains no account, tenant, secret or bearer data. This is
operator attestation of a drill, not a claim that a helper can prove decryptability
without custody. A malicious operator with datastore/root authority remains the
existing threat-model residual.

Automatic binary rollback is allowed only on a proven pre-schema-write abort.
Once `schema-write-started` is durable, or the outcome is uncertain, restoration
is an explicit operator-held recovery flow, not a reverse migration or automatic
old-container restart. Restore preserves Hikyo's recovery-mode semantics:
credential epochs change, restored bearer authority is inert and grants require
reconciliation. Upgrade-control state is reconciled against the restored instance
and epoch; restoring an older backup cannot silently resume a newer pending hop.
Applied identity advances only after exact migration verification and bounded
health checks. A failed post-write health check leaves `restore-required`.

## Platform ownership

Bare systemd and Compose use a separately installed host helper with a fixed
deployment identity, root-owned configuration, authenticated local IPC and a
bounded operation vocabulary. It receives no arbitrary command, path, image,
Compose project or unit from the browser. It verifies the pinned plan and release
proof itself, retains a durable journal, drains the configured deployment,
applies digest-pinned artifacts, checks health and reconciles restart state.
The server receives no Docker socket or systemd control authority.

A failed platform candidate health check first retains the service fence and
records a terminal host `restore-required` journal; automatic retries are refused.
If the exact runtime operation is still `schema-applied`, the coordinator also
advances that database operation to `restore-required` through its existing CAS.
If runtime-local health already established `healthy` before platform readiness
failed, its applied identity remains intact behind the terminal host fence;
operator recovery is required without rewriting successful database history.

Flux uses a separate pull-based upgrade controller with narrowly scoped access
to one declared deployment and Git path. Credentials can update only a dedicated single-application repository and protected ref. Ordinary Git
credentials are not treated as path-scoped. A shared repository is permitted only
with a tested server-side pre-receive policy restricting the exact object/path
and diff; client-side checks do not qualify. Credentials cannot force-push,
delete refs, create tags or write another branch. Flux uses a namespace-scoped
service account with fixed object-kind/name admission and signed-image policy,
so compromising Git credentials cannot submit arbitrary cluster objects.
Every repository layout additionally requires server-side pre-receive or cluster
admission enforcement of the exact permitted patch shape: only the verified
approved image digest and controller-owned upgrade-generation fields may change.
All other fields are immutable to this credential, including service accounts,
secret/config mounts, commands, arguments, init containers, security context,
RBAC and labels/annotations affecting admission. Object-name restrictions and
signed images alone do not satisfy this requirement. Configuration changes use
separate operator custody and review. Adversarial fixtures attempt each forbidden
pod-spec/RBAC change through a compromised repository credential. The controller does not accept a server-
supplied remote URL, branch, path, shell command or arbitrary Kubernetes object.
It coordinates suspension and full stop of writers, a single migration job,
digest-pinned deployment, health and resume under a durable generation. It must
prove Flux cannot race the maintenance sequence or roll the deployment back
automatically after schema writes. Server pods have no Git, Flux, Helm or
Kubernetes deployment credentials. Direct Helm application is a future adapter;
the documented manual maintenance procedure remains available.

WebUI application, when enabled, is stable-only and instance-admin-only with
fresh existing proof. It displays the exact route, bridge stops, maintenance and
backup identity, and creates a bounded request for external orchestration.
Ordinary account, org-admin, service-account and MCP credentials cannot trigger
it. No auto-apply endpoint or button is enabled by the compatibility foundation.

## Review record

Native Codex R1 identified five blockers: legacy rollback, structural writer
fencing, backup proof/custody, nightly/recovery trust and Flux credential scope.
The revisions above address each as explicit requirements. Runtime legacy
retirement is an independent prerequisite to making amendment banners operative.
R2 verified legacy retirement, writer fencing and backup custody, and requested
explicit recovery-edge precedence, a closed nightly asset inventory and exact
Flux patch admission. Those three requirements are now explicit above.
No implementation ticket claims a completed foundation from this proposal alone.

Direct upgrades amendment, 2027-01-01. Author: `claude-opus-5-6`, for the owner. Independent
reviewers: four fresh sessions of `claude-opus-5-6` (same-model), one each for the planner, the tests,
the release tooling and this text. They found no error in the upgrade rule. They asked for a
complete list of what gets weaker, for the revocation check in the manual assembler, and for a
bootstrap script that accepts the new nightly sequence. All of it is in the amendment or the code. A
session of `claude-sonnet-5-6` (same-provider) checked the fixes.

## Acceptance and implementation decomposition

1. Compatibility artifact and trust binding: positive direct and bridge routes;
   forged/unknown/duplicate/revoked/oversize/cyclic inputs; unavailable bridges;
   deterministic route; stable/nightly separation; tampered release artifacts.
2. Both-engine ledger and migration gate: fresh and supported legacy genesis;
   wrong schema; unknown migration digest; concurrent migrators; crash before
   and after each durable phase; explicit migrate and boot take the same gate;
   interrupted target resume and downgrade refusal.
3. Release acceptance: maintenance prevents all writers, source backups bind
   correctly, restore cannot resurrect upgrade authority, full-stop HA and
   unmodified-schema restart skew fixtures pass. Core foundations gate 1.0.
4. Host helper and Flux controller: separate implementation tickets only after
   this ADR locks; each remains disabled until independent backup, health,
   rollback-boundary and crash/restart tests pass on the real platform.

Owning amendment scopes: threat-model (#8) trust/custody; Compose (#18) external
helper; Kubernetes (#19) separate controller; architecture (#22) gate/ledger;
MVP (#26) pre-1.0 foundations; operations (#32) maintenance/restore; mechanics
(#33) compatibility manifest binding. Existing API freeze, tenant authorization,
cryptographic algorithms and no-enterprise-tier commitments are unchanged.
