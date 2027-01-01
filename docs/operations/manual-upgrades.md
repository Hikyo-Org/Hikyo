# Manual verified installation and upgrade

On a Linux systemd host with local SQLite, use `sudo hikyo upgrade`. It selects the
newest nightly; `--target VERSION` selects a stable release. It automates the procedure below, including encrypted local
operator custody, signed legacy bridges, backup restoration to scratch and
service health checks. See the [one-command upgrade instructions](https://hikyo.app/docs/upgrades/).
This manual runbook remains available for other deployment types, for hosts that
were first started with their own operator key, and for recovery.

Every production boot and `hikyo migrate` authenticates its exact build and
offline release bundle. Installing an image or binary alone is insufficient.
Remote apply, the old host helpers and WebUI apply remain disabled. The
Kubernetes secrets delivery operator does not coordinate server upgrades.

## Required public artifacts

The runtime directory has this layout. All members are regular files and all
directory components are real directories; projected Kubernetes Secret or
ConfigMap symlinks cannot be used directly.

```text
public/
  operator.pub
  bundle/
    index.json
    metadata.json
    metadata.sigstore.json
    catalog.json
    catalog.sigstore.json
    keys/<primary-key-id>.pub
    releases/<manifest-sha256>/manifest.json
    releases/<manifest-sha256>/manifest.sigstore.json
    releases/<manifest-sha256>/release-candidate.json
    releases/<manifest-sha256>/upgrade-compatibility.json
    bridges/<statement-sha256>/statement.json          # if authorized
    bridges/<statement-sha256>/statement.sigstore.json # if authorized
  evidence/                     # populated upgrade or restored incarnation
    receipt.json
    attestation.json
    attestation.sigstore.json
  backup.age                    # exact encrypted bytes bound by receipt
```

The closed index names the keys, release manifests and every bridge authorized
by the current signed catalog:

```json
{
  "format": "hikyo.dev/offline-upgrade-bundle/v1",
  "primary_key_ids": ["primary-1"],
  "releases": [{"profile": "stable/v1", "manifest_sha256": "<64 lowercase hex>"}],
  "bridges": []
}
```

The index is a locator, not authority. Preserve exact signed bytes when copying
release `release-manifest.json` and `release-manifest.sigstore.json` to their
fixed bundle names `manifest.json` and `manifest.sigstore.json`. Include the
installed source and every intermediate/target release needed by the route.
Retain separately verified binary/image payloads for all hops before stopping
writers. The stable metadata must authorize those exact manifest digests.

The catalog is produced by `scripts/release/create-upgrade-catalog.sh` and signed
in the offline recovery-key ceremony described in
[upgrade artifacts](upgrade-artifacts.md). Catalog generation and authenticated
offline bundle assembly are available. Publication of authentic production
metadata, catalog signatures and release proofs still requires the real signing
ceremony. The assembler never creates trust keys or signatures. Do not create
synthetic trust or enable development mode to make a production deployment start.

### Assemble a public stable bundle offline

On Linux or macOS, prepare separate directories containing only these regular
files. Copy signed files byte for byte; do not reformat JSON. The input directory
and its members must not be symlinks. Parent directories must be operator-owned
and stable throughout assembly.

```text
snapshot/
  metadata.json
  metadata.sigstore.json
  catalog.json
  catalog.sigstore.json
  stable-policy.json                   # workflow-signed releases only
  stable-policy.sigstore.json          # workflow-signed releases only
  stable-trusted-root.json             # workflow-signed releases only
primary-keys/
  <each public_key filename in metadata.json>
target-proofs/
  release-manifest.json
  release-manifest.sigstore.json
  release-candidate.json
  upgrade-compatibility.json
  build-provenance.json                # workflow-signed releases only
  build-provenance.json.sigstore.json  # workflow-signed releases only
```

A release signed by the stable workflow, such as 1.0.0, needs the marked files. All
of them are release assets.

Copy the catalog producer's `upgrade-catalog.json` to `catalog.json` and its
matching detached signature to `catalog.sigstore.json`, preserving their bytes.
Release assets already use the final names.
From each release download, copy only the named public proof documents to
a separate proof directory. Retain the downloaded binary/chart/image payloads
and their verification results separately. Extra files, including per-artifact
signature sidecars, executable archives and private keys, are refused in these
input directories.

Run from the checked-out Hikyo source with its pinned Go toolchain. Supply the
independently authenticated release root and recovery public key, never a root
discovered inside the downloaded bundle:

```sh
go run ./scripts/release/assemble-upgrade \
  --root /operator/trust/root.json \
  --recovery-key /operator/trust/recovery.pub \
  --snapshot /operator/assembly/snapshot \
  --keys /operator/assembly/primary-keys \
  --release /operator/assembly/target-proofs \
  --out /operator/assembly/bundle
```

Repeat `--release PATH` for the installed source and every intermediate/target
release. For every bridge authorized by the current catalog, pass `--bridge PATH`
to a directory containing exactly `statement.json` and `statement.sigstore.json`.
Omitting an authorized bridge is refused. Optionally pass `--floor PATH` with
the existing `SnapshotFloor` JSON to reject an older or conflicting snapshot;
assembly does not update that floor. Runtime always enforces the installation's
own persisted floor and actual datastore state.

The command verifies the authenticated trust snapshot, authorized primary keys,
stable release signatures and bound compatibility documents. It then runs the
production bundle loader over the exact staged bytes, including bridge proofs.
It publishes a new output directory atomically and refuses an existing path,
including a concurrently created directory. Inputs remain untouched. A reported
post-publication durability error identifies the retained output for inspection;
do not assume that invocation completed successfully.

For `nightly/v1`, pass `--nightly PATH` with the complete signed download,
including every payload, and `--nightly-policy PATH` with the current
[`policy.json`](../../release/trust/nightly/policy.json). A nightly that this policy
revokes is refused. For an upgrade between a nightly and a stable release, give
both the installed release and the target, each with its own flag. See
[signed nightlies](signed-nightlies.md) for trust
bootstrap, bundle assembly and the recovery-signed legacy bridge. The assembler
does not inspect executable archive contents, sign operator evidence, or apply an
upgrade. Continue to verify each executable/image before use. Provision the
completed public bundle with read access for the runtime UID and mount it
read-only alongside the separately pinned `operator.pub` and any required
backup evidence. The assembler's staging/output directories use mode 0700 and
files use mode 0600, so assign runtime ownership during provisioning.

No recovery bridge is published yet: it needs a release that pins `recovery-2`. An
installation recorded under the `recovery-1` root also changes its release root on
that upgrade, see [Moving to a new release root](#moving-to-a-new-release-root). The
rest of this section describes the mechanism.

A recovery bridge (v1.0.0 to the `recovery-2` release, see the
[bridge ceremony](recovery-bridge-ceremony.md)) is time-limited and revocable.
Its statement carries a signed `not_after` at most 30 days out; after it the
route is refused offline ("no authenticated upgrade route") and the bundle must
be rebuilt from a re-signed bridge; an upgrade admitted before `not_after` still
finishes after it, and a security rollback is never blocked by expiry or
revocation. When a plan uses a bridge, the server also
fetches the signed revocation list (default: the `trust` release assets in
`Hikyo-Org/Hikyo`, or the mirror in
`HIKYO_UPGRADE_REVOCATION_URL`) and remembers the highest sequence it saw in
`HIKYO_UPGRADE_STATE_DIR`, which is required for bridge routes. `hikyo upgrade` and native
security maintenance run as root and keep their own list and floor in root's private folder
(the host's state directory, `/var/lib/hikyo-upgrader` by default) whatever that setting
names; before they stop the service they also read the service's list and floor and refuse
if the service's own check would refuse after the stop. The check refuses a folder its own
user does not own, before it creates anything there. An unreachable
endpoint falls back to `not_after` and logs a warning; a reachable but invalid answer
refuses the route. `HIKYO_UPGRADE_REVOCATION_CHECK=off` really turns the check off: it skips the network, the
stored list still applies, and for anything revoked since it is
your explicit decision to rely on `not_after` alone (also logged as a warning). An upgrade source selected through self-configuration keeps this setting and `HIKYO_UPGRADE_REVOCATION_URL`. The list is stored in `HIKYO_UPGRADE_STATE_DIR` as `bridge-revocations-store.json`. If it exists but
does not verify (a damaged file or a list signed by another key), is behind the sequence floor (a removed store, a crash between the two writes) or is bound to another trust root, bridge routes are refused, including
under `off` and when the endpoint is unreachable, because the revocations it held
are lost. If Hikyo has no permission to read the file, bridge routes are refused in every mode, even with a verified list at hand, because it never replaces a file it cannot read: the operator must hand `bridge-revocations-store.json`, `bridge-revocations-floor.json` and `.bridge-revocations.lock` back to the user that runs the check, without following links and without deleting them (that erases the floor): in the service folder, `chown -h hikyo:hikyo` on the three files, which Hikyo writes with mode 0600. Root's own files that a pre-release build left in the service folder are repaired before the stop: native security maintenance does it automatically, a manual `sudo hikyo upgrade` with a terminal asks whether to repair now or print these steps and stop, and without a terminal it prints the steps and stops. Only regular files of root with one link and the content of a list, a floor or an empty lock are repaired; any other file is named for inspection by hand. For the other cases the way out is: restore access so a verified list replaces it, whatever its age (lists are signed only when something
is revoked, so an old list is normal and is only reported `stale`). It must not be below the
trust root's floor in `bridge-revocations-floor.json`, which holds one record per trust root and which only a list stored under that root raises, and at the floor's
sequence it must be the list the floor records. Otherwise, as an explicit operator action, stop the service and remove
`bridge-revocations-store.json` and `bridge-revocations-floor.json`,
accepting that revocations known only to that state are lost and that, without the floor (it holds every trust root's floor), the next check accepts any
validly signed list the endpoint serves, even an older one (an old list is only reported `stale`). A security rollback is never blocked. `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY` from the service environment file reach the upgrade child, so a proxy-only host can reach the endpoint. `hikyo upgrade` and a native security upgrade take the proxy for this check from that file only, and use none when the file names none. The environment of the caller has no effect on it. Ordinary upgrades never
contact the endpoint.

Fresh installation pins the configured operator public key before database
mutation and binds the generated instance identity at bootstrap. An existing
datastore with missing external installation custody refuses. Keep its private
signing key, age identity and backup root escrow off the server and deployment
controller. The existing runtime root key remains separate, with its current
owner-only access rules. Public artifacts may be read by UID 65532; the encrypted
backup is not plaintext custody.

Keep a separate persistent installation directory for
`HIKYO_UPGRADE_STATE_DIR`. It contains the operator pin/rotation journal, not
tenant data. Never populate it from a database backup or replace it when
restoring an older database. For a host that is lost, `hikyo backup custody-export`
packs its public part and `hikyo restore run --custody` puts that in a new
directory. Provision it mode 0700 for the runtime UID. Every
HA replica and local operator command against the same database must use the
same installation authority, with working shared locks and file/directory
durability. An ephemeral volume or unrelated per-pod directory is unsuitable.

## Release trust gate

Every production boot, `hikyo migrate` and `sudo hikyo upgrade` also applies the
operator's release trust (DEC-14 amended). The default `compat` changes nothing
except a startup warning. Settings, from the managed server environment:

```sh
# Digest gate: no PQ signer needed.
HIKYO_RELEASE_TRUST=strict
HIKYO_RELEASE_APPROVED_SHA256=<manifest SHA-256 of each release in the route, comma separated>

# Pinned PQ root (implies strict). Root and its three public keys in one directory.
HIKYO_PQ_ROOT_FILE=/etc/hikyo/pq/root.json
HIKYO_PQ_ROOT_SHA256=<SHA-256 of the whole root.json>
HIKYO_PQ_EVIDENCE_DIR=/etc/hikyo/pq/evidence
```

The evidence directory layout is:

```text
keyset.json
keyset.sigset.json
keys/<release public key file>
snapshots/<metadata.json SHA-256>/metadata.sigset.json
snapshots/<metadata.json SHA-256>/catalog.sigset.json
snapshots/<metadata.json SHA-256>/stable-policy.sigset.json    # if the bundle has one
snapshots/<metadata.json SHA-256>/nightly-policy.sigset.json   # if the bundle has one
releases/<release-manifest.json SHA-256>.sigset.json
```

Before enabling `strict` on a running server, approve the digest of the release
it runs now and keep it listed until you have upgraded past it; startup checks
the running release, so the next restart is otherwise refused.

Provide every file from your own copy. A release with a file under `releases/`
must verify completely; a digest never overrides a failed verification. Digest
approval is kept for releases without a PQ signature set (nightlies, keyed
releases, and the shell installers, which cannot verify PQ signatures). On either
path the sequence may never go down. A configured evidence directory that does not
exist stops startup. Confirm the
fingerprint and digests in person, by voice with a known maintainer, on printed
media, or over an existing PQ-authenticated channel. Online channels alone do not
authenticate them (E-11).

The persisted PQ floor and the installed-release mark sit beside
`release-trust.json` in the installation state directory. Do not delete or lower
them. There is no supported way to move to a lower sequence under strict trust, except
to start the release that is still installed, see
[below](#recover-from-a-refused-release); database restore keeps following
[failure and restore](#failure-and-restore).

### Recover from a refused release

A refusal for a release without a PQ signature set prints the SHA-256 of its
`release-manifest.json`. You have two ways forward.

1. Approve it. Confirm that SHA-256 through a second channel (DEC-14: in person,
   by voice with a known maintainer, on printed media, or over an existing
   PQ-authenticated channel). Do not trust the value only because the refusal
   printed it. Append it to `HIKYO_RELEASE_APPROVED_SHA256` in the environment
   the refusing process reads, then repeat the command or restart the service.
2. Return to `compat`. Remove `HIKYO_RELEASE_TRUST` (or set it to `compat`) and
   remove all of `HIKYO_PQ_ROOT_FILE`, `HIKYO_PQ_ROOT_SHA256`,
   `HIKYO_PQ_EVIDENCE_DIR` and `HIKYO_RELEASE_APPROVED_SHA256`; a partial removal
   is refused at startup. On an ECS or host-run Kubernetes coordinator, keep
   `HIKYO_RELEASE_TRUST=compat` stated.

Returning to `compat` means every release is accepted on classical signatures
only, with no PQ check, no approved digest and no sequence bound from these
settings. A quantum-capable attacker who can forge those signatures can then ship
you a release. The remembered PQ floor and installed-release mark stay on disk, so
if you return to `strict` after installing under `compat`, they still bound it.

A refusal that says a release is below, or differs at the sequence of, the
installed or PQ-verified release is a rollback. Approving a digest does not clear
it. If it refuses a digest at the PQ-verified sequence for the release you
verified before, restore that release's PQ signature set in the evidence
directory.

The release that is still installed can get this refusal too, after an upgrade to a
target with a PQ signature set that did not finish or was rolled back. The sequence of
that target is remembered once its startup check accepted it:

- in an unattended container, when it begins to prepare;
- with `sudo hikyo upgrade`, only when it begins to migrate;
- in a manual upgrade, as soon as you run its `hikyo migrate` or start its server, also
  when that then refuses, for example without backup evidence.

If the target can still finish, start it again and change nothing. A container image up
to and including 1.2.0 instead stops with `stable rollback or equivocation refused`,
when another image recorded a newer release and trust list. In a container, the steps
below do not help when a target up to and including 1.2.0 recorded itself in
`unattended/image.json`: follow the
[limits for containers](unattended-container-upgrades.md#interruption-and-browser-behavior)
instead.

To start the installed release after one of these refusals, remove `HIKYO_PQ_ROOT_FILE`,
`HIKYO_PQ_ROOT_SHA256` and `HIKYO_PQ_EVIDENCE_DIR`, set `HIKYO_RELEASE_TRUST=strict` and
approve the digest of that release as in step 1. If the security coordinator rolled the
upgrade back, a restart alone is not enough: see
[automatic rollback](security-maintenance.md#automatic-rollback-to-the-fenced-snapshot).
Put the three settings back in the step that starts the next target, not earlier: with
them the installed release is refused again at its next start. With the security
coordinator, do that only when the next update is installed.

## Fresh native installation

This is the manual procedure: the operator key stays on separate custody and updates
are manual. A new host that should receive automatic security updates follows the
[Native recipe](security-maintenance.md#native) instead, which keeps a root-wrapped
local vault. A host installed this way is not adopted by that recipe later, because
its pinned key is held elsewhere: it stays on this procedure.

Set actual paths and the already configured production datastore. These
variables contain public paths; the DSN remains in the operator's protected
environment configuration.

```sh
export HIKYO_UPGRADE_BUNDLE=/srv/hikyo-public/bundle
export HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY=/srv/hikyo-public/operator.pub
export HIKYO_UPGRADE_STATE_DIR=/var/lib/hikyo-installation
hikyo migrate
hikyo server --auto-migrate=false --root-key-file=/run/hikyo-root/root-key
```

A genuinely empty database requires no source-data receipt. `migrate` is
DDL-only: it leaves durable maintenance at `schema-applied`. Only the exact
target boot completes candidate configuration and hierarchy checks, marks
healthy and admits serving. Keep the public bundle and installation state
available for every subsequent boot and operator command. Same-release healthy
restarts require no new backup proof.

## Populated upgrade

First obtain all signed route artifacts and verify each executable/image using
the release installation procedure. Stop every pre-gate writer before the first
legacy export; the new binary cannot retroactively fence an old process. For
gated HA, full stop remains the default before migration. Suspend any external
reconciler that could restart an old deployment and wait for its actual processes
to exit. A heartbeat observation is insufficient.

Run the exact target preparation binary with the instance's public bundle and
operator pin. For multiple hops, set `HIKYO_UPGRADE_TARGET_MANIFEST` to the exact
final manifest SHA-256 on every command; execute each intermediate target in
the verified route order.

```sh
hikyo backup upgrade-export --out /srv/upgrade-export --recipient "$AGE_RECIPIENT"
```

`AGE_RECIPIENT` may be an X25519 recipient or, once every host that may restore
runs a release that reads them, age's hybrid post-quantum recipient (`age1pq1...`,
set `--recipient` once per recipient; all hybrid or all X25519, at most 32
hybrid). With a hybrid `HIKYO_BACKUP_RECIPIENTS`, `sudo hikyo upgrade` and the
container upgrade refuse before any backup because their custody identity is
X25519; this manual route is the supported one. A hybrid export writes a
`backup-receipt/v2` receipt. See
[Hybrid post-quantum recipients](https://hikyo.app/docs/backup-and-restore/#hybrid-post-quantum-recipients-opt-in).

On the operator custody host, use the reported ciphertext and receipt paths, the same
public trust and an independently empty scratch target. The host needs `cosign` and `jq`, and
these settings for the drill:

```sh
UPGRADE_ARCHIVE=/custody/the-reported-ciphertext.age
UPGRADE_RECEIPT=/custody/the-reported-receipt.json
RECOVERY_PRINCIPAL=the-principal-id
RECOVERY_PROJECT=ORG_ID/PROJECT_ID
export HIKYO_DB=sqlite:/scratch/unused.db
export HIKYO_UPGRADE_BUNDLE=/custody/bundle
export HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY=/custody/operator.pub
export HIKYO_UPGRADE_STATE_DIR=/custody/state
export HIKYO_UPGRADE_OPERATOR_INSTANCE="$(jq -er .snapshot.instance_id "$UPGRADE_RECEIPT")"
```

`HIKYO_DB` names a SQLite file that does not exist, in a directory that does, also when the
installation uses PostgreSQL. The bundle is the same as on the server.
`HIKYO_UPGRADE_STATE_DIR` is a private directory (mode 0700) with a current copy of the
installation's `operator-custody.json` (mode 0600), and the drill only reads it. The instance
id must be the one that you recorded for this installation: compare it before you run the
drill, and do not only trust the receipt. When the signing key has a password, set
`COSIGN_PASSWORD`: the drill does not ask for it. Remove the instance override for live export.

`RECOVERY_PRINCIPAL` is a person who may manage machine identities in the project
`RECOVERY_PROJECT`, written as `ORG_ID/PROJECT_ID`. When the server does not run, read both
from its database. Run this as the user that owns the SQLite file, here `hikyo`: as root it
can leave files that the server cannot open. For a container, use `sudo -u '#65532'` and the
file in the data directory.

```sh
sudo -u hikyo sqlite3 -readonly /var/lib/hikyo/hikyo.db \
  "SELECT principal_id, username FROM accounts; SELECT org_id || '/' || id, name FROM projects;"
```

With PostgreSQL:

```sh
psql "$DSN" -c "SELECT principal_id, username FROM accounts" \
  -c "SELECT org_id || '/' || id, name FROM projects"
```

Then run the drill:

```sh
hikyo backup upgrade-drill \
  --from "$UPGRADE_ARCHIVE" --receipt "$UPGRADE_RECEIPT" \
  --identity-file /custody/age-identity \
  --root-key-file /separate-escrow/root-key \
  --signing-key /operator-custody/attestation.key \
  --target-sqlite /scratch/unique-upgrade-drill.db \
  --principal "$RECOVERY_PRINCIPAL" --project "$RECOVERY_PROJECT" \
  --out /srv/upgrade-attestations
```

Up to and including 1.2.0, the drill needs both `--principal` and `--project` as soon as a
user exists. Without an organization, make one with a project on the running server before
you export, or make a later release the target: then export, drill, migrate and start with
that release, because the evidence counts only for the release it was made for. Its release
notes must list your release as a supported source.

From the release after 1.2.0, leave out both when no organization exists besides the
protected instance configuration. Nobody can hold a machine credential then, and the
drill reports `credential: authoritatively-no-credential-scope`, or
`authoritatively-no-unreconciled-principal` when no user exists either. With any other
organization it refuses without them. If that organization has no project, make one on
the running server before you export. A backup that you already restored on a new host
without one cannot pass this drill.

For PostgreSQL replace `--target-sqlite` with
`--target-postgres-dsn-file /custody/empty-scratch-dsn`. The drill must use the
source engine.

Only clean scratch resources owned by this run; retain failures for inspection.

Copy the reported public statement and signature to `evidence/attestation.json`
and `evidence/attestation.sigstore.json`, the receipt to `evidence/receipt.json`,
and the exact ciphertext to `backup.age`. Leave private custody on the drill
host. Then, with all writers stopped:

```sh
export HIKYO_UPGRADE_EVIDENCE=/srv/hikyo-public/evidence
export HIKYO_UPGRADE_BACKUP=/srv/hikyo-public/backup.age
# Set only for a verified legacy first hop, after every old writer has exited.
export HIKYO_UPGRADE_LEGACY_WRITERS_STOPPED=true
hikyo migrate
hikyo server --auto-migrate=false --root-key-file=/run/hikyo-root/root-key
```

The gate rechecks source identity, schema, epoch, incarnation, generation,
ciphertext and signatures under exclusion. A populated upgrade without fresh
readable-restore proof refuses. Attestations expire within 24 hours and their
nonces are consumed atomically. If the exact intermediate target finishes but
requests the next binary, retain maintenance and switch to that verified binary;
do not expose tenant traffic between hops. After the final healthy boot, remove
the evidence/backup/legacy-stop environment settings for ordinary restarts.

## Moving to a new release root

An installation records which release root (Hikyo's offline signing authority) it
trusts. A release that pins another root accepts the installation only with a
recovery-signed root transition for the exact installed release, database engine and
recorded root ([design](../adr/release-root-transition.md)). It is always a manual
upgrade: `sudo hikyo upgrade` and other unattended upgrades refuse it.

1. Finish any pending upgrade on the current release and let it start healthy. An
   installation in maintenance cannot change its root.
2. Get the new release root's SHA-256 through a channel you trust, separate from the
   download. Verify the new binary against that root. The transition is checked by the
   new binary, so it cannot protect you from a false one.
3. Assemble the bundle with the new root and recovery key, the installed release, the
   target release and every catalogued bridge (`--bridge`).
4. Stop all writers and keep them stopped until step 6. Then take an ordinary backup with
   the **old** binary (`hikyo backup export`) and keep both. This is the backup to go back
   with: an older release may not read a backup made by a newer one, for example v1.0.0
   cannot open one for a post-quantum recipient. Going back loses everything written after
   this backup.
5. With the **new** binary, run the export and drill from
   [Populated upgrade](#populated-upgrade). That backup authorizes the upgrade.
6. Run `hikyo migrate` with the new binary, then start it.

The new root is recorded in one transaction, before the first schema change. Until
then the old binary still starts. From then on:

- Only the new binary can finish the upgrade. An interrupted run resumes with it, also
  after the transition expired.
- The old binary refuses the database. To go back, restore the backup from step 4 into
  an empty target with the old binary.
- A backup from before the transition needs the old binary for a restore. The new binary
  cannot run it, and may only say so after it has written the data: discard that target.
  Run the transition again after the restore.

`the installation records another release root, and no recovery-signed root transition
authorizes this exact upgrade` means that the bundle has no usable statement: it is
missing, expired, revoked, or for another release, engine or root. Each installed
release needs its own statement; an ordinary upgrade path does not count here. Nothing was changed.
Get a current bundle and repeat the export and drill.

## Compose and Kubernetes

This section retains manual defaults. New installations choosing unattended
upgrades use the separate [container deployment runbook](unattended-container-upgrades.md).
Controller-owned installations use the [Flux/Argo runbook](kubernetes-gitops.md),
which preserves the same full-stop and verified manual migration requirements.

`install/compose/server.yaml` provides a rootless manual server deployment.
Supply its required environment variables in a protected local environment file;
`HIKYO_SERVER_IMAGE` must be the verified repository plus `@sha256:` digest.
Provision the bind paths before running it. The public directory mounts read-only,
the installation directory mounts persistently writable, and no private drill
custody or Docker socket is mounted. For SQLite set
`HIKYO_DB=sqlite:/var/lib/hikyo/hikyo.db`. This example expects a separately owned
HTTPS reverse proxy; choose its exact trusted CIDRs.

```sh
docker compose --env-file /etc/hikyo/compose.env -f install/compose/server.yaml config --quiet
docker compose --env-file /etc/hikyo/compose.env -f install/compose/server.yaml stop server
docker compose --env-file /etc/hikyo/compose.env -f install/compose/server.yaml run --rm --no-deps server migrate
docker compose --env-file /etc/hikyo/compose.env -f install/compose/server.yaml up -d server
```

For populated Compose upgrades set the evidence paths to the container paths
`/run/hikyo-upgrade/evidence` and `/run/hikyo-upgrade/backup.age`. This is a manual
sequence; never configure automatic old-image rollback after possible SQL writes.
The security-maintenance coordinator is the one exception on Compose,
Kubernetes and native: it restores its own fenced backup, and nothing else (see
[security maintenance](security-maintenance.md)).

For Helm, prepopulate separate PVCs with the public directory and installation
state. Provision the state PVC root with group 65532 and mode **2770**, including
setgid. Inside it create `operator-custody`, owned by UID 65532 with mode **0700**.
The chart sets `HIKYO_UPGRADE_STATE_DIR=/var/lib/hikyo-upgrade/operator-custody`.
This root layout satisfies Kubernetes `fsGroupChangePolicy: OnRootMismatch`
without recursive permission changes that would invalidate the private journal.
A 0700 volume root, or a 0770 root without setgid, does not satisfy that check.
Use a storage driver that preserves the private child's ownership and modes on
remount; validate this before admission. Local migration/rotation commands must
point at that same child directory. HA requires storage accessible consistently
by all replicas. Add these
values to the existing database/root-key/TLS configuration:

```yaml
upgrade:
  existingClaim: hikyo-upgrade-public
  stateExistingClaim: hikyo-installation
  evidence: false
  targetManifestSHA256: ""
  legacyWritersStopped: false
```

Set `evidence: true` during a populated upgrade and the legacy assertion only
for its first pre-gate hop. The chart uses `Recreate`, which prevents ordinary
rolling replacement but does not prove external writers stopped. Explicitly
scale to zero and confirm pod/process termination before changing artifacts.
Run exactly one verified `hikyo migrate` from the operator host against the
same PostgreSQL datastore and installation state, then install the exact target
chart/image and start replicas. On PostgreSQL the command first waits for open
transactions of servers that still run; `hikyo -v migrate` reports each wait. Do
not use Helm `--atomic` or a GitOps rollback
to reinstall an old binary after a failed post-write candidate boot.

## Operator-key rotation

Use the `hikyo` binary of the installed release: on PostgreSQL an older one does not
wait for the open transactions of a newer server, so stop the server first if you
must use it. Run the first and the last command as the user the server runs as, with
the server's settings. The first one writes the exact statement for the current
installation. It takes public keys only and changes nothing:

```sh
hikyo upgrade operator statement --new-public-key /operator/new-operator.pub \
  --out /operator/rotation.json
```

Copy that file to the machine that holds the prior operator key. Check there that
`new_key_id` is the ID of the key that you want:
`openssl pkey -pubin -in new-operator.pub -outform DER | sha256sum` prints it. Then sign:

```sh
cosign sign-blob --yes --new-bundle-format=false --tlog-upload=false \
  --use-signing-config=false --key operator.key \
  --bundle rotation.sigstore.json rotation.json
```

Then stop the server and apply the statement locally:

```sh
hikyo upgrade operator rotate --statement /operator/rotation.json \
  --signature /operator/rotation.sigstore.json \
  --new-public-key /operator/new-operator.pub
```

When the prior key is lost, use break glass: give `statement` the option
`--local-break-glass`, sign with the **new** key, and give `rotate` the options
`--local-break-glass --root-key-file PATH`, with the root key that the installation uses
now. The statement looks like this:

```json
{
  "format": "operator-key-rotation/v1",
  "mode": "local-break-glass",
  "instance_id": "ins_0123456789abcdef0123456789abcdef",
  "recovery_incarnation": "<64 characters>",
  "restore_epoch": 2,
  "max_known_credential_epoch": 2,
  "next_epoch": 3,
  "current_key_id": "<64 characters>",
  "new_key_id": "<64 characters>",
  "issued_at": "2026-12-30T12:00:00Z"
}
```

The mode is `prior-key` when the prior key signs. A statement is valid only for the
state that it names. When `rotate` answers `operator transition does not match current
authority`, make a new one, with another `--out` file, and sign that one.

Releases up to and including 1.2.0 have `rotate` but not `statement`: write the JSON yourself there.
`instance_id`, `restore_epoch` and `recovery_incarnation` (the column `incarnation`) are
in the table `upgrade_control`. The `openssl` command above also prints
`current_key_id`, for the current `operator.pub`. `max_known_credential_epoch` is the
highest of `credential_epoch` in `auth_instance_state` and `epoch_floor` in
`operator-custody.json`, `next_epoch` is one more, and `issued_at` is UTC in whole
seconds.

If `restore run` ended with `the data is restored, do not restore it again`, or in 1.2.0 and
older with only `predates the durable operator epoch floor`, the data is there. Make a new
operator key pair, rotate with break glass and the root key that was in use when the backup
was made, and go on with that database.

The durable journal coordinates the installation pin and database
epoch transition across crashes. Rotation retains maintenance and invalidates
pending proof. After success update the separately mounted `operator.pub` to the
new public key and prepare fresh export/drill evidence before reactivation.
Like a restore, the rotation ends every password, session and machine credential and
blocks every principal: [reconcile them](https://hikyo.app/docs/backup-and-restore/#5-reconcile-identities)
and give your administrator a new password.
Never overwrite the installation journal or restore an old copy as a rotation
shortcut.

## Failure and restore

Keep the stopped deployment and its public evidence when migration or candidate
health fails. Only the exact target/generation may resume an interrupted hop.
After possible schema writes, recovery is an explicit authenticated restore into
an empty target, never reverse SQL or an automatic old-container restart.
Preserve the external installation state and current operator key. Restore
advances credential authority and creates a new recovery incarnation; historical
attestations cannot reactivate it. Export and drill again for that current
incarnation before boot admission, then reconcile principals individually. The
restored server refuses tenant data until an administrator confirms the restored
credentials with an Apply of the managed configuration.
Use [backup and restore](https://hikyo.app/docs/backup-and-restore/) for the recovery commands.
