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
Repeated calls leave the selected release and the state files unchanged. `backup keygen`
and `backup rewrap` read no records and pass no gate: the list below is not for them.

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

`hikyo restore run` and `hikyo restore prove` are an exception to the second point of
the list above, and `restore prove` also to the rule that a command never migrates; the
other points still hold. They run in a one-off container while the server is stopped, and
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
So the source image starts from its own verified release, without a download. A
download would refuse it, because the target's release is already recorded as the
newest accepted one; that record is never lowered. The database decides which image is
the installed one. While an upgrade or the proof of a restore is unfinished, the image
that was recorded before it stays the installed one. If an interruption left an older
record behind, the journal names the installed image instead, except while a rollback
runs or a restore is not proved yet. When the database of this
installation is absent, unreadable or another one, the target stops before it downloads
or records anything, unless the security coordinator is restoring that database. The
bundle of the source stays until the next bundle is assembled.

While an upgrade is unfinished, its journal names the target and the bundle, and that
bundle also stays when another image starts in between. From `write-intent` on, the
target starts again from its own verified release, without a release lookup or a
download, also when that release was revoked in the meantime: the source may not start
any more. Before `write-intent` it asks for the current release trust again, unless it
was aborted and only idles, or the security coordinator staged it. A route with an
intermediate release, or an online revocation check, can still need the network. With
strict release trust and `HIKYO_PQ_EVIDENCE_DIR`, an image that starts in between with a
newer trust list can still block the unfinished target.

In two states the target does not go on after a restart. At `restore-required` it refuses
the upgrade, and an operator has to recover the installation. There is one exception: when
the security coordinator itself started the upgrade on Compose or Kubernetes, it can
[roll back to the source](security-maintenance.md#automatic-rollback-to-the-fenced-snapshot).
That section says when it refuses. At `rolling-back` the target idles until the
coordinator has restored the source.

This holds for a target from after 1.2.0, with any source. Limits:

- With `HIKYO_PQ_EVIDENCE_DIR`, the target raises the recorded trust list. A source
  that checks strict release trust then refuses its own older list.
- A target up to and including 1.2.0 that refused has already named itself in
  `image.json`. The source then stops with `rollback or equivocation refused`. To use
  the source again, start its image with `HIKYO_UPGRADE_UNATTENDED=false`,
  `HIKYO_UPGRADE_BUNDLE` naming a
  [bundle of its own release](manual-upgrades.md#assemble-a-public-stable-bundle-offline)
  and `HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY` naming `unattended/operator.pub`. Remove these
  three again before you start a target.
- A source that was revoked in the meantime starts, as at an ordinary restart.
- After a failure later than that, the source starts only as described next. Once the
  journal is at `write-intent`, also when nothing was written yet, only a restore, or a
  rollback by the security coordinator, lets it start. Release 1.0.0 cannot lift the freeze of a
  failed preparation.

A target that fails before the database is written leaves the source frozen under
`backup-preparing` with the journal at `preparing`: only the control row changed,
at the same generation and schema. The target marks the journal and idles without
serving; after a restart it finds the marker and idles again instead of retrying,
because a retry could pass `write-intent` before the source is back. Starting the
journal's own source image then lifts the freeze, records why in
`unattended/preparation-abandoned.json`, clears the journal and serves. Any other
image, or any journal at `write-intent` or later, still refuses. The security
coordinator on Compose and Kubernetes does this itself on any later run, so you
need not set the image back. A target that never reported (it could not start, or
died before writing its marker) is rolled back there too, once `timeout_seconds` has
passed; setting the previous image back only ends it sooner. ECS and Compose without
the security coordinator (for example `server-unattended.yaml` or the Watchtower
nightly) need you to set the previous image back; until then the target keeps
idling, by design. The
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

With an archive of your own from `hikyo backup export`, there is one more way after a
failed upgrade than the next paragraph names: the image from before it can [restore that
archive](https://hikyo.app/docs/backup-and-restore/#restore-an-unattended-container)
into an empty database, and starts after that, if it has `hikyo restore prove`. For an
older image that guide has the manual steps. You need no copy of the database for this,
also where a section below names such a copy as the only tested way back.

If a schema write fails or its outcome is uncertain, preserve the journal and
backup. Unless the security coordinator rolls back, as described above, use explicit
operator recovery. The service remains fenced and can
show recovery-required status. Never delete the state directory, switch to an
older image or restore the database automatically to make readiness green. The one
older image that may start is the source of a journal still at `preparing`, as
described above.
