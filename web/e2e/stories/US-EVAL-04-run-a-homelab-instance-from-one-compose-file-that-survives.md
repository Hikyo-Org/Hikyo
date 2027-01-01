---
id: US-EVAL-04
title: "Run a homelab instance from one Compose file that survives a reboot"
persona: "evaluator / homelab operator"
priority: P0
status: active
surfaces: [compose, install]
targets: [dev]
criteria:
  - id: AC1
    text: "A homelab Compose path lists every required input in one place. `install/compose/server.yaml` (marked \"Manual deployment only\") also requires upgrade-bundle directories and an upgrade operator key: either a homelab file needs only image, origin, datastore and root key, or the docs explain each extra input and where it comes from."
    mode: auto
  - id: AC2
    text: "A missing input fails at `docker compose config`, naming it."
    mode: auto
  - id: AC3
    text: "After a reboot, the instance serves sign-in with no manual unseal or key entry."
    mode: auto
  - id: AC4
    text: "Host-local commands `admin create` and `backup export` run in the distroless container through a documented path (regression check for closed #1112)."
    mode: auto
  - id: AC5
    text: "Setup states how to create the root key, that it must be backed up separately, and what is lost without it; starting without it fails with a named error."
    mode: auto
  - id: AC6
    text: "Works on a Raspberry Pi 4 (arm64, 4 GB, SQLite); optional hardware lane."
    mode: manual
    reason: "needs Raspberry Pi 4 hardware; the suite runs on CI and developer hosts"
  - id: AC7
    text: "First-boot memory and egress requirements are stated."
    mode: auto
  - id: AC8
    text: "Documented commands use the real service and container name."
    mode: auto
  - id: AC9
    text: "After a reboot, a value published before it is still delivered, with no manual unseal or key entry."
    mode: manual
    reason: "needs a published value and a delivery reader on the homelab instance (an organisation, project and machine credential, each behind MFA ceremonies), which the lane does not set up yet; AC3 covers sign-in after the restart"
  - id: AC10
    text: "`restore run` runs in the distroless container through the documented path (`docker compose exec server /usr/local/bin/hikyo restore run`), into an empty target."
    mode: known-gap
    issue: 1633
---
As a homelabber, I want one Docker Compose file that starts Hikyo with persistent storage and comes back by itself after a power cut so that I never have to run an unseal ceremony at 2 a.m. like with Vault.

## Assumptions users bring

- `docker compose up -d` with a `.env` is enough; the image tag `latest` or `stable` works; admin bootstrap can be done with `docker compose exec`.
- The homelab file is `install/compose/server-unattended.yaml`, which accepts image tags by design; the digest-pin requirement belongs to `server.yaml`.

## Journey

1. Generate the root key file with the documented command and copy it somewhere safe.
2. Fill a `.env` with image tag (or digest), origin, datastore, trusted proxy CIDRs and root key path.
3. `docker compose up -d`.
4. Create the first admin through the documented container path (`hikyo admin create --username ...`), then establish the credential.
5. Sign in at the configured origin.
6. Reboot the host.
7. Confirm the instance is back and values are readable without manual steps.
8. Run `hikyo doctor --instance <ref>` from the host CLI.

## Hands-on result (2026-12-12)

- AC1: CONFUSING: the site has no "run Hikyo with Compose" page. The path runs from installation through container-upgrades.mdx and a GitHub runbook to `server-unattended.yaml`, which needs six inputs (image, data dir, upgrade dir, root-key file, HTTPS origin, trusted proxy CIDRs) and a reverse proxy that it does not include. `docker compose config` does name each missing variable.
- AC2: Missing input WORKS; digest pin N/A by design.
- AC3: WORKS (sign-in); delivery after reboot NOT-TESTED.
- AC4: BROKEN on stable 1.1.0; WORKS on nightly; doc command wrong. (gap: #1633)
- AC5: CONFUSING (no command); missing key WORKS.
- AC6: NOT-TESTED (no hardware)
- AC7: BROKEN: at `mem_limit: 256m` the first unattended boot was OOM-killed in a loop (exit 137, no log lines), leaving a partial `.stable-download-*` directory each time (7 directories, 438 MB). At 640m the first boot took about 96 s with no log output during the download and verification. First boot also needs GitHub egress to download the release. (gap: #1789)
- AC8: BROKEN: the documented `docker exec -it hikyo …` fails with `No such container: hikyo`; the Compose service is `server` with no `container_name`, so the real name is `<project>-server-1`. The success hint `run hikyo login <instance-url> --local --as admin` is also wrong in a container, which has no socket. (gap: #1812)

## Executable result (2026-12-16)

The lane boots `server-unattended.yaml` unchanged except for labels, ports and test inputs, with the plaintext loopback
origin `http://localhost:<port>`, which production accepts, so a browser can sign in without a TLS proxy.

- AC1: no page under `docs/site` names every input the homelab file requires; `cloud-nightlies.mdx` comes closest and
  lacks `HIKYO_TRUSTED_PROXY_CIDRS` (gap: #1812).
- AC3: after `compose stop` and `start`, the first administrator signs in with password and authenticator in the browser.
- AC4: `admin create` (the first administrator), `backup keygen` and `backup export` run in the container through
  `docker compose exec server`. Passes on the nightly image; stable 1.1.0 still refuses host-local commands in the
  container (#1633, open for stable releases).
- AC10: `restore run` through the same path, into an empty SQLite target beside the live one, is refused:
  `unattended installation has no readable database: upgrade: control state absent` (gap: #1633).
- AC5: a start without the root key fails naming the missing file; the runbook does not say what is lost without the key (gap: #1812).
- AC7: the runbook states first-boot egress and memory.

## Documentation update (2026-12-26)

"Run Hikyo at home with Docker Compose" (`homelab-compose.mdx`) names every input with a Caddy sidecar (AC1), and both
it and the runbook say what is lost without the root key (AC5). AC8: the page uses `docker compose exec server`.
