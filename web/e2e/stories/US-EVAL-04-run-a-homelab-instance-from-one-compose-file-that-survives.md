---
id: US-EVAL-04
title: "Run a homelab instance from one Compose file that survives a reboot"
persona: "evaluator / homelab operator"
priority: P0
status: draft
surfaces: [compose, install]
criteria:
  - id: AC1
    text: "A homelab Compose path lists every required input in one place. `install/compose/server.yaml` (marked \"Manual deployment only\") also requires upgrade-bundle directories and an upgrade operator key: either a homelab file needs only image, origin, datastore and root key, or the docs explain each extra input and where it comes from."
    check: todo
  - id: AC2
    text: "A missing input fails at `docker compose config`, naming it."
    check: todo
  - id: AC3
    text: "After a reboot, the instance serves sign-in and delivery with no manual unseal or key entry."
    check: todo
  - id: AC4
    text: "Host-local commands (`admin create`, `backup export`, `restore`) run in the distroless container through a documented path (regression check for closed #1112)."
    check: known-gap
    issue: 1633
  - id: AC5
    text: "Setup states how to create the root key, that it must be backed up separately, and what is lost without it; starting without it fails with a named error."
    check: todo
  - id: AC6
    text: "Works on a Raspberry Pi 4 (arm64, 4 GB, SQLite); optional hardware lane."
    check: todo
  - id: AC7
    text: "First-boot memory and egress requirements are stated."
    check: todo
  - id: AC8
    text: "Documented commands use the real service and container name."
    check: todo
---
As a homelabber, I want one Docker Compose file that starts Hikyo with persistent storage and comes back by itself after a power cut so that I never have to run an unseal ceremony at 2 a.m. like with Vault.

## Assumptions users bring

- `docker compose up -d` with a `.env` is enough; the image tag `latest` or `stable` works; admin bootstrap can be done with `docker compose exec`.
- The homelab file is `install/compose/server-unattended.yaml`, which accepts image tags by design; the digest-pin requirement belongs to `server.yaml`.

## Journey

1. Generate the root key file with the documented command and copy it somewhere safe.
2. Fill a `.env` with image digest, origin, datastore, trusted proxy CIDRs and root key path.
3. `docker compose up -d`.
4. Create the first admin through the documented container path (`hikyo admin create --username ...`), then establish the credential.
5. Sign in at the configured origin.
6. Reboot the host.
7. Confirm the instance is back and values are readable without manual steps.
8. Run `hikyo doctor --instance <ref>` from the host CLI.

## Hands-on result (2026-12-12)

- AC1: CONFUSING
- AC2: Missing input WORKS; digest pin N/A by design
- AC3: WORKS (sign-in); delivery after reboot NOT-TESTED
- AC4: BROKEN on stable 1.1.0; WORKS on nightly; doc command wrong (gap: #1633)
- AC5: CONFUSING (no command); missing key WORKS
- AC6: NOT-TESTED (no hardware)
- AC7: not exercised in the hunt
- AC8: not exercised in the hunt
