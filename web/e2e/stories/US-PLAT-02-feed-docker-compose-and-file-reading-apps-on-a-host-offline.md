---
id: US-PLAT-02
title: "Feed Docker Compose and file-reading apps on a host, offline-tolerant"
persona: "platform engineer / homelab operator"
priority: P1
status: draft
surfaces: [cli, compose]
criteria:
  - id: AC1
    text: "Rendered env files live on tmpfs and are not world-readable."
    check: todo
  - id: AC2
    text: "A published change restarts only affected services."
    check: todo
  - id: AC3
    text: "With the server unreachable, apps start from the last encrypted snapshot, and output says the snapshot age."
    check: todo
  - id: AC4
    text: "`compose doctor` names misconfiguration with a fix."
    check: todo
  - id: AC5
    text: "Existing compose `.env` adoption: no `compose adopt` in this build; docs say how to migrate."
    check: todo
---
As someone running apps with Docker Compose, I want Hikyo to render env files or config files on the host and keep apps starting if Hikyo is briefly down so that my stack does not depend on the secrets server's uptime.

## Assumptions users bring

- `run -- docker compose up` works; cached fallback on outage; templates for config files.
- Use the literal `runtime_dir` path; Hikyo never sets a `${HIKYO_RUNTIME_DIR}` placeholder.

## Journey

1. Create a service account and store its credential with systemd-creds.
2. Write `hikyo-compose.yaml`; `hikyo compose render`.
3. `docker compose up -d`.
4. Enable the compose-sync timer; publish a change; service restarts.
5. Render a config file with `hikyo file-sync render`.
6. Stop the Hikyo server and restart the host.
7. `hikyo compose doctor`.

## Hands-on result (2026-12-12)

- AC1: Permissions WORK (dirs 0700, files 0600)
- AC2: WORKS
- AC3: WORKS
- AC4: WORKS for missing render and label mismatch
- AC5: CONFUSING
