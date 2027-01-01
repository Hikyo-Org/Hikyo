---
id: US-OPS-05
title: "Monitor health and collect evidence without guessing"
persona: "instance operator"
priority: P1
status: draft
surfaces: [api, cli, web]
targets: [dev]
criteria:
  - id: AC1
    text: "During migrations `/readyz` reports not-ready with a reason while `/healthz` stays live, so probes do not kill the pod."
    mode: todo
  - id: AC2
    text: "`/metrics` is scrapeable without credentials on the operational listener only."
    mode: todo
  - id: AC3
    text: "Every warning shown in UI or CLI names a remedy or a doc link, including \"Unmeasured: PostgreSQL volume capacity\"."
    mode: todo
  - id: AC4
    text: "`doctor --evidence` output contains no secret values."
    mode: todo
  - id: AC5
    text: "`doctor` works for a freshly logged-in operator or names `hikyo account factor step-up`."
    mode: known-gap
    issue: 1780
---
As an operator, I want health, readiness and metrics endpoints plus actionable warnings so that my monitoring catches problems and I know what to do when it does.

## Assumptions users bring

- Prometheus scrape of `/metrics`; Kubernetes probes just work; warnings link to a fix.

## Journey

1. Point Prometheus at `/metrics` and probes at `/healthz` / `/readyz` on the operational listener.
2. Trigger a migration (upgrade) and watch readiness.
3. See a capacity or retention warning in the UI and follow its remedy.
4. Run `hikyo doctor --evidence` and attach the output to an issue.

## Hands-on result (2026-12-12)

- AC1: MISSING: Probe at 50 ms during a fresh PostgreSQL boot: `healthz=down readyz=down` (connection refused) for ~3.6 s, then both 200. The operational listener is bound only after migrations (`internal/app/app.go:446-454`). Chart compensates with a `startupProbe` on `/readyz` of 30x5 s (`chart/hikyo/templates/deployment.yaml:266-279`), so a migration longer than 150 s gets the pod killed. Log. (gap: #1790)
- AC2: WORKS: `:18121/metrics` 200 (475 lines, no auth); `:18120/metrics` 404.
- AC3: CONFUSING: `backup-retention`: `no managed backup retention schedule is configured; retention has not been checked` (no remedy). `backup-rpo`: `set HIKYO_BACKUP_RECIPIENTS and HIKYO_BACKUP_DIR`, but `HIKYO_BACKUP_DIR` is not a key in the managed config project; it lives inside the `HIKYO_NODE_OVERRIDES` JSON (managed-configuration.mdx:140-145) (`internal/cli/doctor.go:326,369`). PostgreSQL volume text names a vague remedy without a link (`internal/service/diagnostics.go:71`). Root-escrow and drill warnings name their command (good).
- AC4: WORKS: Canary secret and config value absent from `doctor --evidence -o json`. `--evidence` alone errors `doctor --evidence requires -o json` although help lists them as independent options (minor).
- AC5: CONFUSING: Password-only CLI session: `hikyo doctor` prints `hikyo: not found` (404 concealment of `/instance/retention-health`, `internal/cli/doctor.go:54`). Device-login session with TOTP: `hikyo: not permitted`. Works only after `hikyo account factor step-up`; no message says so. (gap: #1780)

## Re-probe of AC1 (2026-12-26)

`server --dev` on an empty PostgreSQL 18 (`dev` at `436646b7b`), both endpoints polled every 50 ms on the operational
listener, two fresh databases (0 tables before boot, 158 after):

| Run | Listener up | `/healthz` | `/readyz` |
| --- | --- | --- | --- |
| 1 | 0.55 s | `200 ok` from then on | `503 migrating`, then `200 ready` at 12.0 s |
| 2 | 0.78 s | `200 ok` from then on | `503 migrating`, then `200 ready` at 11.6 s |

Before the listener is up, connections are refused. The chart's `startupProbe` now reads `/healthz`. AC1 passes
(fixed by #2000); the 2026-12-12 result above is history.
