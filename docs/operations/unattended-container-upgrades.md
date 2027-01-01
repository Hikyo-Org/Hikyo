# Unattended container deployment

Introduced by [PR #737](https://github.com/Hikyo-Org/Hikyo/pull/737). Use a signed
release built after that PR merged; older published images do not support these
settings. Docker and singleton Kubernetes deployment acceptance passed. The
[design and acceptance record](../design/unattended-container-upgrades.md)
distinguishes the approved custody exception from completed runtime evidence.
The [published docs entry](https://hikyo.app/docs/container-upgrades/) summarizes
this runbook; [manual upgrades](manual-upgrades.md) remain the default.
For a step-by-step homelab setup with a Caddy sidecar, see
[Run Hikyo at home with Docker Compose](https://hikyo.app/docs/homelab-compose/).

## Enrollment and authority

Choose `HIKYO_UPGRADE_UNATTENDED=true` at the first deployment of an empty
installation. Preserve the choice and the same persistent state on replacement.
Do not adopt an existing manually managed database by adding the flag. In
particular, it cannot assert that legacy writers stopped or replace a previous
operator pin.

Enrollment gives the container local recovery and attestation authority. The
vault is encrypted with a secret derived from the persistent root key; a process
that controls the runtime and root key can unlock it. Keep the encrypted vault,
root key and encrypted backup through your disaster-recovery process. Local
custody is not an off-host backup.

Each new image is the exact target. Hikyo verifies that release and its allowed
route, excludes writers before backup, performs a real scratch restore, migrates
and checks health before serving. It does not independently switch to a newer
`latest` release. No manual public bundle or operator key mount is needed in
this mode. Network access to the release and trust endpoints remains necessary.

## Before you start a newer image

**Make your own copy of the stopped database first.** Unless [security
maintenance](security-maintenance.md) runs the upgrade and rolls it back, nothing undoes a failed
database change by itself. The container makes an encrypted backup before it changes the database,
but it encrypts it for a key in its own vault, and no command opens it for an operator. The
[way back](#after-a-failed-database-change) needs your own copy, or an archive from
`hikyo backup export`.

1. Stop the container.
2. Copy the database to a new, private directory outside the data and upgrade directories. With
   SQLite, take every `hikyo.db*` file, because `-wal` and `-shm` belong to the same copy:

   ```sh
   sudo mkdir -m 0700 /srv/hikyo-before-upgrade
   sudo sh -c 'cp -a /srv/hikyo/data/hikyo.db* /srv/hikyo-before-upgrade/'
   ```

   If `mkdir` says that the directory exists, move the old one away first, for example with `sudo
   mv /srv/hikyo-before-upgrade /srv/hikyo-before-upgrade-$(date +%Y%m%d-%H%M%S)`. Never put two
   copies in one directory. With PostgreSQL, copy the database with your own tools.
3. Write down the digest of the image that ran until now.
   [Upgrade to 1.2.0](https://hikyo.app/docs/upgrade-to-1-2/) has the command. Then start the new
   image.

Watchtower and other updaters replace the container without this copy. If you use one, you can
only go back to the last copy that you made yourself, and everything after it is lost.

## Docker with SQLite

Use [server-unattended.yaml](../../install/compose/server-unattended.yaml) for a
new single-container SQLite installation. It runs as UID/GID 65532 with a
read-only container filesystem and without a Docker socket.

Provision separate persistent data and upgrade directories, owned by UID/GID
65532 with mode 0700. The upgrade filesystem must support private modes, durable
file operations and execution of verified intermediate binaries. Generate the
root key once (`openssl rand -hex 32` prints 64 hexadecimal characters), store it
in a file readable only by UID 65532, and retain that file through every image
change. Never regenerate it during restart.
Keep a copy away from the database backups: without the root key, the values in
the database and in every backup cannot be decrypted, and there is no recovery
through Hikyo.

Create a protected environment file naming existing paths and nonsecret
deployment inputs:

```dotenv
HIKYO_SERVER_IMAGE=ghcr.io/hikyo-org/hikyo:<chosen-signed-release-or-channel>
HIKYO_SERVER_DATA_DIR=/srv/hikyo/data
HIKYO_UPGRADE_INSTALLATION_DIR=/srv/hikyo/upgrade
HIKYO_SERVER_ROOT_KEY_FILE=/srv/hikyo/root-key
HIKYO_EXTERNAL_ORIGIN=https://hikyo.example.com
HIKYO_TRUSTED_PROXY_CIDRS=<exact-reverse-proxy-CIDRs>
```

The example binds browser and operational ports on host loopback. Configure
your existing HTTPS reverse proxy for port 8080. Validate and start:

```sh
docker compose --env-file /etc/hikyo/compose.env -f install/compose/server-unattended.yaml config --quiet
docker compose --env-file /etc/hikyo/compose.env -f install/compose/server-unattended.yaml up -d
```

Give the container at least 512 MiB of memory. With the default sign-in budget
the server refuses to serve below 250 MiB; see
[memory sizing](deployment-support.md#memory-sizing). The first start downloads
and verifies the signed release of its own image before port 8080 or 8081
answers. The log names each step. If a start is interrupted, the next one that
downloads or unpacks a release removes the partial download.

Watchtower or another external updater may replace the chosen image tag while
retaining these mounts and settings. The runtime authenticates the actual new
image's release and refuses an unsupported route. Do not run a second writer
against the SQLite file or configure automatic old-image rollback. A restart
policy can restart the same image; it is not permission to restore a database.

Installations enrolled in [security maintenance](security-maintenance.md) are
different on Compose and Kubernetes: its coordinator, not an external updater, rolls
an unfinished replacement back to the encrypted backup it took first. A target that
may have passed the final gate, or whose rollback is refused, stays pinned until a
person decides; see [automatic rollback](security-maintenance.md#automatic-rollback-to-the-fenced-snapshot).

## Kubernetes with PostgreSQL

The first supported topology is non-HA with one replica. The chart renders
`strategy: Recreate`, rejects multiple replicas and HA, and rejects simultaneous
configuration rollout authority. Hikyo receives no Kubernetes deployment token.

Provision an empty production PostgreSQL database and a separate empty scratch
database. The scratch DSN must target the same engine and must not alias the
production database. Store DSNs in existing Secrets; never place their values
in Helm values or shell command arguments. The runtime verifies the actual
database identities and pins the scratch identity for subsequent owned drills.
Do not share the scratch database with another application.

Provision a persistent upgrade PVC whose volume root is owned by UID 0, group
65532 and mode 3770, with an `operator-custody` child owned by UID/GID 65532 and
mode 0700. The root-owned sticky parent prevents other group members from
replacing private custody; setgid satisfies kubelet's root permission check.
The storage driver must preserve these modes on remount so
`fsGroupChangePolicy: OnRootMismatch` does not recursively broaden private file
permissions. Data, custody and journal must survive pod replacement; `emptyDir`
does not satisfy this requirement. The upgrade volume must allow execution of
verified intermediate binaries. The existing persistent root-key Secret is
staged into an owner-only runtime volume by the chart.

```yaml
replicaCount: 1
ha:
  enabled: false
rollout:
  enabled: false
database:
  existingSecret: hikyo-database # key: HIKYO_DB
rootKey:
  existingSecret: hikyo-root-key
upgrade:
  stateExistingClaim: hikyo-upgrade-state
  unattended:
    enabled: true
    scratchDatabaseExistingSecret: hikyo-upgrade-scratch
    scratchDatabaseKey: HIKYO_UPGRADE_SCRATCH_POSTGRES_DSN
```

Also configure the signed `image.digest`, external HTTPS origin and TLS or
trusted proxy settings required by the existing chart. Omit `upgrade.existingClaim`,
manual evidence, legacy-writer and target-manifest overrides. The chart injects
the scratch DSN through `secretKeyRef`. It cannot inspect the secret's DSN at
render time; runtime engine and database-alias checks remain mandatory.

Readiness uses `/readyz` and stays false throughout maintenance. In unattended
mode startup and liveness use `/healthz`, which remains available during the
upgrade. Before that listener opens, signed artifact preflight has a configurable
startup budget: `upgrade.unattended.startupFailureThreshold` defaults to 180
five-second probes, or 15 minutes. Tune this preflight allowance for the expected
download environment; it does not authorize incomplete backup or migration work.

One case has no `/healthz`: a restart during the migration of an installation that
never saved a managed configuration. Creating the first administrator saves it; an
older installation may not have one, which `hikyo instance-config status` shows.
The upgrade continues without that listener, so the startup budget must cover the
rest of it. If the budget runs out, Kubernetes stops the container, and a migration
stopped halfway needs recovery. If the migration can take longer, raise
`startupFailureThreshold` before you upgrade.

## Local operator commands

Host-only commands (`hikyo admin`, `hikyo backup` and `hikyo restore`) run inside
the already admitted container with the environment the server already has. Nothing
is exported or mounted by hand: no bundle, operator key or target-manifest setting,
and no shell in the image.

```sh
# Docker Compose (the service is `server`; the container is `<project>-server-1`).
# A terminal is required for terminal disclosure; do not redirect it.
docker compose --env-file /etc/hikyo/compose.env -f install/compose/server-unattended.yaml \
  exec server /usr/local/bin/hikyo admin create --username admin
# A container you started yourself with `docker run --name hikyo`:
# docker exec -it hikyo /usr/local/bin/hikyo admin create --username admin
# Kubernetes (singleton chart).
kubectl --namespace hikyo exec -it deployment/hikyo-hikyo -c server -- \
  /usr/local/bin/hikyo admin create --username admin
```

The server records the exact release it admitted, its authenticated bundle and the
enrolled operator pin under `unattended/` in the upgrade state directory. A command
started later reads those records back and passes the same signed-release, build,
migration and custody gate as the server. It does not enroll, download, select or
replace a release, take the coordinator lock, migrate, or start an updater. It
asserts no backup evidence or legacy-writer claim and exposes no private key.
Repeated calls leave the selected release and the state files unchanged.

The command refuses, with a distinct message and no change to state, when:

- the installation was never enrolled, or its first start has not finished (commands
  never enroll; start the server on a fresh installation instead);
- an upgrade is unfinished or recovery is required, so the journal is not `complete`;
- the image record is missing, malformed or names another release or executable;
- the enrolled operator pin or the database instance differs from the installed one;
- the schema, floor or custody gate would need a migration or otherwise refuses; or
- `HIKYO_UPGRADE_BUNDLE`, `HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY`,
  `HIKYO_UPGRADE_TARGET_MANIFEST`, `HIKYO_UPGRADE_EVIDENCE`, `HIKYO_UPGRADE_BACKUP`
  or `HIKYO_UPGRADE_LEGACY_WRITERS_STOPPED=true` is also set, because an unattended installation has one source for them.

From the release after 1.2.0, `hikyo backup keygen` and `hikyo backup rewrap` are the
exception. They use only the files that you name, so none of this stops them. In 1.2.0
they pass the same checks as the other commands. This read-back and its refusals came
with 1.2.0: 1.0.0 and 1.1.0 do not have them, and have no `hikyo backup rewrap`.

The Compose example sets `HIKYO_ROOT_KEY_FILE` in the container environment, and the
chart already does, so `docker exec` and `kubectl exec` find the root key. The image
has no shell, `cat` or `tar`, so `kubectl cp` and `docker exec cat` do not work. Move
values this way instead:

- Disclosed values (an authority, a backup identity) go to the terminal by default
  (`-it`, and answer the prompt). `--output-file` creates an owner-only file inside the
  container for a later command to read in place, for example `restore drill
  --identity-file`. The image has no `rm` or shell, so that file persists. Its parent
  directory must be owned by the runtime user: prefer a dedicated volume, never the
  server-owned `unattended/` subdirectory, and move the value off the host and delete
  the file outside the container. The disposable CI fixtures write to the state
  directory root only because their cluster and volumes are discarded.
- Input files (a drill target DSN, a backup passphrase) are mounted before the pod or
  container starts: a Secret or ConfigMap volume on Kubernetes, a bind mount or
  prepared volume on Docker. `docker cp` can also copy a file out of or into a Docker
  container without a tool inside it.

From the release after 1.2.0, `hikyo restore run` and `hikyo restore prove` are an exception
to the second point of the list above. `restore prove` also signs backup evidence, can
migrate, and removes the journal of the failed upgrade; the backup of that upgrade stays.
The other points still hold. They run in a one-off container while the server is stopped, and
take the coordinator lock. `restore run` needs an empty database, `restore prove` a
restored one. Both accept an unfinished upgrade: the restore ends it. Only a rollback by
the security coordinator still blocks them. `restore prove` uses the operator key in the
vault, and migrates a backup of the release before the installed one. It refuses a database that
does not wait for a proof after a restore, and an installation whose operator key was
rotated. See
[Restore an unattended container](https://hikyo.app/docs/backup-and-restore/#restore-an-unattended-container).

Manual installations (`HIKYO_UPGRADE_UNATTENDED` unset) are unchanged and keep the
manual inputs. The earlier recipe that set `HIKYO_UPGRADE_BUNDLE` and
`HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY` for `admin create` in an unattended container now
exits with the refusal above; remove those variables.

## Interruption and browser behavior

An already loaded browser automatically shows confirmed maintenance phases and
reconnects after readiness and session revalidation. Ordinary drafts and the URL
are retained; secret disclosures follow existing retirement rules. No form is
submitted automatically. A disconnected proxy response is called reconnecting,
not claimed as evidence of an upgrade.

With no ready Kubernetes backend, a fresh navigation may receive an ingress
unavailable page before the application loads. The browser maintenance screen
does not replace an external ingress error page.

A target that refuses before it writes its journal leaves the installation as it was:
an unsupported route, custody that differs from the backup policy, a published
configuration revision that awaits Apply. `unattended/image.json` keeps naming the
installed image, and its bundle stays, until the database is admitted for the target.
So the source image starts from its own verified release, without a download. The target's
release is already recorded as the newest accepted one, and that record is never lowered:
an older image that needs a download is refused, except the installed one, the target of
an unfinished upgrade, and the image of a first start that already enrolled the
installation. An installed image up to and including 1.2.0 is refused too. The database
decides which image is the installed one. While an upgrade or the proof of a restore is
unfinished, the image that was recorded before it stays the installed one. If an
interruption left an older record behind, the journal names the installed image instead,
except while a rollback runs or a restore is not proved yet. When the database of this
installation is absent, unreadable or another one, the target stops before it downloads or records
anything, unless the security coordinator is restoring that database. The bundle of the
source stays until the next bundle is assembled.

While an upgrade is unfinished, its journal names the target and the bundle, and that
bundle also stays when another image starts in between. From `write-intent` on, the
target starts again from its own verified release, without a release lookup or a
download, also when that release was revoked in the meantime: the source may not start
any more. Before `write-intent` it asks for the current release trust again, unless it
was aborted and only idles, or the security coordinator staged it. A route with an
intermediate release, or an online revocation check, can still need the network.

With strict release trust and `HIKYO_PQ_EVIDENCE_DIR`, an image that starts in between can
record a newer trust list. If the target has a PQ signature set, the older list in its
kept bundle is then refused. The target downloads its own release again and checks it
under the current list. The same happens when the security coordinator staged the target
and an intermediate release in its route has a PQ signature set. That needs the release
source and the evidence for that list, and a release that was revoked in the meantime
stays refused.

If such a target cannot go on after `write-intent`, first restore the release source or
add the missing evidence. When that is not possible, remove the three PQ settings and
approve the digest of each release in its route, as in
[Recover from a refused release](manual-upgrades.md#recover-from-a-refused-release). The
target then starts from its kept bundle with the older list, so first check yourself that
no newer list revokes these releases. The source may not start any more: without the
target, only a rollback by the security coordinator or a recovery by an operator is left.

In two states the target does not go on after a restart. At `restore-required` it refuses
the upgrade, and an operator has to recover the installation. There is one exception: when
the security coordinator itself started the upgrade on Compose or Kubernetes, it can
[roll back to the source](security-maintenance.md#automatic-rollback-to-the-fenced-snapshot).
That section says when it refuses. At `rolling-back` the target idles until the
coordinator has restored the source.

This holds for a target from after 1.2.0, with any source. Limits:

- With strict release trust and `HIKYO_PQ_EVIDENCE_DIR`, the source can be refused in two
  ways. When a newer image recorded a newer trust list and the source has a PQ signature
  set, a source up to and including 1.2.0 refuses its own older list; a later one
  downloads its own release again, with the same needs as the target above. And when a
  target that has a PQ signature set began to prepare the upgrade, no older release starts
  under the pinned PQ root any more.
  [Recover from a refused release](manual-upgrades.md#recover-from-a-refused-release) says
  how to start the source then.
- A target up to and including 1.2.0 that refused has already named itself in
  `image.json`. The source then stops with `rollback or equivocation refused`. To use
  the source again, start its image with `HIKYO_UPGRADE_UNATTENDED=false`,
  `HIKYO_UPGRADE_BUNDLE` naming a
  [bundle of its own release](manual-upgrades.md#assemble-a-public-stable-bundle-offline)
  and `HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY` naming `unattended/operator.pub`. Remove these
  three again before you start a target. This works only while
  the database is not frozen for a target: `unattended/operation.json` does not exist or says
  `"phase":"complete"`, and you did not move a `preparing` file away. At `preparing`
  the database can already be frozen for the target. The source then refuses with
  `upgrade route requires its next exact binary; maintenance retained`: go on with the
  target, as [when neither image starts](#when-neither-image-starts) says. See
  [after a failed database change](#after-a-failed-database-change) for the way back with
  your own copy of the database.
- A 1.2.0 source that stopped after its own upgrade, before its final image record, can
  lose the bundle that it starts from when a target downloads its release. It then stops
  with `rollback or equivocation refused`. Start it as in the previous item, with the same
  condition on the phase.
- A source that was revoked in the meantime starts, as at an ordinary restart, unless it
  has to download its release again.
- After a failure later than that, the source starts only as described next. Once the
  journal is at `write-intent`, also when nothing was written yet, only a restore, or a
  rollback by the security coordinator, lets it start. Release 1.0.0 cannot lift the freeze of a
  failed preparation.

A target that fails before the database is written leaves the source frozen under
`backup-preparing` with the journal at `preparing`: only the control row changed,
at the same generation and schema. The target marks the journal and idles without
serving; after a restart it finds the marker and idles again instead of retrying,
because a retry could pass `write-intent` before the source is back.

The security coordinator on Compose and Kubernetes can put the source image back, because it
prepares the target in a cache of its own. The source image, which must be 1.1.0 or later, then
lifts the freeze, records why in `unattended/preparation-abandoned.json`, clears the journal and
serves. Any other image, or any journal at `write-intent` or later, still refuses. The
coordinator does this itself on any later run, so you need not set the image back. A target that
never reported (it could not start, or died before writing its marker) is rolled back there too,
once `timeout_seconds` has passed; setting the previous image back only ends it sooner. On ECS,
and on Compose without the security coordinator (for example `server-unattended.yaml` or the
Watchtower nightly), the target keeps idling until you follow the steps below. The
[security maintenance runbook](security-maintenance.md#target-stopped-before-writing-the-database)
lists each case. The failed attempt's encrypted backup, its pinned copy and its
restore scratch are removed, and any left by an attempt that was killed are removed
when the next preparation starts, so repeated failures do not fill the state volume.
The backup of the last completed upgrade stays, recorded in
`unattended/retained-backup.json`, through failed and abandoned attempts. It is
removed only once a new attempt has written its replacement and journaled it at
`write-intent`, because the new backup describes the installation as it is now. At
that point the volume briefly holds two encrypted backups; no capacity check runs
beforehand, and a full volume fails the attempt, which then removes only its own
copies.

If a schema write fails or its outcome is uncertain, preserve the journal and
backup. Unless the security coordinator rolls back, as described above, use explicit
operator recovery. The service remains fenced and can
show recovery-required status. Never delete the state directory, switch to an
older image or restore the database automatically to make readiness green. An older image may
start in three cases only: the security coordinator puts back the source of a journal still at
`preparing`, as described above; you go back by hand with your own copy of the database, as
described [after a failed database change](#after-a-failed-database-change); or you [restore your
own archive](https://hikyo.app/docs/backup-and-restore/#restore-an-unattended-container) into an
empty database.

### When neither image starts

Stop the container and read the phase of the upgrade:

```sh
sudo grep -o '"phase":"[a-z-]*"' /srv/hikyo/upgrade/unattended/operation.json
```

With another setup, use the file in your own state directory. Then:

- **The file does not exist, or says `"phase":"complete"`:** no upgrade is unfinished. The new
  image refused before it changed anything, or its upgrade finished and it stopped after that.
  Remove the cause that its log names, and start the new image again. When you moved a
  `preparing` file away earlier, the database can still be frozen for the new image: start that
  one again, not the old one.
- **Exactly `"phase":"preparing"`:** the database is unchanged. Remove the cause that the log
  names. Move `unattended/operation.json` out of the state directory, and keep it. Start the new
  image again: it makes and proves a new backup, then upgrades.
- **`"phase":"restore-required"`:** the database was migrated, and the new image refused it. It
  does not try again. If 1.0.0 had an unapplied configuration, follow
  [its own section](#way-back-for-a-100-container-with-an-unapplied-configuration).
  Otherwise use explicit operator recovery, for example the [restore of your own
  archive](https://hikyo.app/docs/backup-and-restore/#restore-an-unattended-container) into an
  empty database. Everything that was written after the archive is lost.
- **`write-intent` or any other phase:** leave the file where it is, and start the same new image
  once more. It goes on if the interruption came before or after the database change. If it stops
  again with `migration failed; service remains stopped`, the database change itself failed, and
  more restarts do not help. Never start the old image on this database. Follow the next
  section.

### After a failed database change

The log says `migration failed; service remains stopped`, and later starts stop as well. The
database is partly changed: neither image can use it. Stop the container, and keep the state
directory, the volume and the log.

**You need [your own copy of the database](#before-you-start-a-newer-image)** from before the new
image started, and the steps below. Without one, [restore your own
archive](https://hikyo.app/docs/backup-and-restore/#restore-an-unattended-container) from `hikyo
backup export` instead. With neither there is no tested way back: change nothing, and ask for help
in a [GitHub issue](https://github.com/Hikyo-Org/Hikyo/issues), without any key or secret.
Everything that was written after the copy or the archive is lost.

**What you revoked, removed or erased after the copy is back,** for example credentials, sessions,
members and the personal data of erased people. If Hikyo ran after you made the copy, keep users
out before you start any image: at your reverse proxy or firewall, allow only your own address.
Then follow
[after you put a database copy back](https://hikyo.app/docs/backup-and-restore/#after-you-put-a-database-copy-back).

**`migration-error.log` can contain private details,** such as settings and stored values. Read it
before you put any part of it in an issue.

These steps were tested in Docker, on SQLite and on PostgreSQL 18, not on Kubernetes. The tests
used 1.0.0, 1.1.0 and a build of 1.2.0 before its release, all built from source with test keys:

1. Move the failed database aside, and put the copy in its place. Leave the state directory as it
   is. With SQLite (if `mkdir` says that the directory exists, move the old one away first):

   ```sh
   sudo mkdir -m 0700 /srv/hikyo-failed
   sudo sh -c 'mv /srv/hikyo/data/hikyo.db* /srv/hikyo-failed/'
   sudo sh -c 'cp -a /srv/hikyo-before-upgrade/hikyo.db* /srv/hikyo/data/'
   ```

   The files must belong to UID 65532. With PostgreSQL, keep the failed database under another
   name and restore the copy under the old name, with the same owner.
2. Then choose one:
   - **Upgrade again.** First read why the change failed, and remove the cause, for example a full
     disk. The reason is in `unattended/migration-error.log` in the state directory:

     ```sh
     sudo cat /srv/hikyo/upgrade/unattended/migration-error.log
     ```

     **Read only its end,** after `follow what it printed instead:`. There is the reason, for example
     `database or disk is full`. The numbered steps before it are for upgrades by hand: do not
     follow them for a container.

     If that file does not exist or does not help, go back instead. Then start the same new image.
     It upgrades the copy.

     The failed try made and proved a backup before its database change. That proof is valid for
     24 hours. After that the new image stops with `upgrade attestation binding or validity
     refused`. If the failed try started more than 24 hours ago, stop the container, move
     `unattended/operation.json` out of the state directory and keep it. Then start the same new
     image: it makes and proves a new backup of the copy.
   - **Go back to the old release.** Follow steps 2 and 3 of the next section, with the release
     that ran before instead of 1.0.0. With its old settings the old image refuses to start, with
     `stable rollback or equivocation refused`.
3. To upgrade later from the old release: remove the cause, stop the container, and make a new copy
   of the database. Move `unattended/operation.json` out of the state directory and keep it. Set
   `HIKYO_UPGRADE_UNATTENDED=true` again, remove the two other settings, and start the new image.

### Way back for a 1.0.0 container with an unapplied configuration

On 1.0.0, apply the newest published revision of the instance configuration **before** the 1.2.0
image starts. A container finds a missing Apply only after the migration. Its log then says
`managed configuration has a published revision awaiting Apply`, and the phase is
`restore-required`.

**You need [your own copy of the database](#before-you-start-a-newer-image)** from before the 1.2.0
image started. An archive from `hikyo backup export` helps only with a release after 1.2.0, because
1.2.0 [refuses such a backup](https://hikyo.app/docs/backup-and-restore/#backups-with-a-pending-configuration-change).
Without a copy, and without such an archive and a later release, there is no tested way back. Keep the state directory and the volume, and ask for help in a
[GitHub issue](https://github.com/Hikyo-Org/Hikyo/issues), without any key or secret.

Everything that was written after the copy is lost. 1.2.0 served nothing before it refused, so
nothing is lost if you made the copy when you stopped 1.0.0.

**What you revoked, removed or erased after the copy is back,** for example credentials, sessions,
members and the personal data of erased people. If Hikyo ran after you made the copy, keep users
out before you start any image: at your reverse proxy or firewall, allow only your own address.
Then follow
[after you put a database copy back](https://hikyo.app/docs/backup-and-restore/#after-you-put-a-database-copy-back).

These steps were tested with 1.0.0, built from source with test keys, on SQLite, not on Kubernetes or with
PostgreSQL:

1. Stop the container. Move the migrated database aside, including its `-wal` and `-shm` files,
   and put the copy in its place, owned by UID 65532. Leave the state directory as it is.
2. Assemble a bundle that contains only 1.0.0. Follow step 2 of
   [Upgrade to 1.2.0](https://hikyo.app/docs/upgrade-to-1-2/#2-get-120-and-check-it), but give
   `--release` once, for 1.0.0. Put the bundle in the state directory, readable for UID 65532.
3. Start the 1.0.0 image with `HIKYO_UPGRADE_UNATTENDED=false`, `HIKYO_UPGRADE_BUNDLE` set to
   that bundle and `HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY` set to `unattended/operator.pub` in the
   state directory. Keep all other settings. Use exactly the 1.0.0 image that ran before, by its
   digest: this mode does not compare it with the release that the container recorded.
4. Apply the newest revision. If you do not want it, publish a revision that undoes it and apply
   that one.
5. **Only if you put the database copy back in step 1:** stop the container, move
   `unattended/operation.json` out of the state directory, and keep it. With the migrated
   database still in place, leave the file where it is.
6. Set `HIKYO_UPGRADE_UNATTENDED=true` again, remove the two other settings, and start the 1.2.0
   image. It makes a new backup and upgrades.
