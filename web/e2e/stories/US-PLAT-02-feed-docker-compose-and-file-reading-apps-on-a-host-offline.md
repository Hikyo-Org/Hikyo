---
id: US-PLAT-02
title: "Feed Docker Compose and file-reading apps on a host, offline-tolerant"
persona: "platform engineer / homelab operator"
priority: P1
status: draft
surfaces: [cli, compose]
targets: [dev]
criteria:
  - id: AC1
    text: "Rendered env files live on tmpfs and are not world-readable."
    mode: todo
  - id: AC2
    text: "A published change restarts only affected services."
    mode: todo
  - id: AC3
    text: "With the server unreachable, apps start from the last encrypted snapshot, and output says the snapshot age."
    mode: todo
  - id: AC4
    text: "`compose doctor` names misconfiguration with a fix."
    mode: todo
  - id: AC5
    text: "Existing compose `.env` adoption: no `compose adopt` in this build; docs say how to migrate."
    mode: todo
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

- AC1: Permissions WORK (dirs 0700, files 0600). CONFUSING: on macOS `compose render` wrote plaintext to APFS and `compose doctor` reported no findings, because the tmpfs check returns true on non-Linux.
- AC2: WORKS. A `DB_PASSWORD` change recreated `api` only; `side` kept its creation timestamp.
- AC3: WORKS. With the server killed and the runtime dir wiped (reboot simulation), `compose render` and `compose sync` printed `serving stale from 2026-12-12T20:24:24.254805Z, generation v1-...` and started both services. The output gives the issue time, not the age. Records reconciled after restart.
- AC4: WORKS for missing render and label mismatch. BROKEN offline. Minor: `docker_config_failed` says only `exit status 1` and drops the compose stderr (`internal/cli/compose_doctor.go:184-187`).
- AC5: CONFUSING: the migration route exists (`definitions scaffold --from .env`, `values import --from-dotenv`), but `compose.mdx` only says to author the project file by hand and links to neither.
