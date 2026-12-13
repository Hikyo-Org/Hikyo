---
id: US-OPS-05
title: "Monitor health and collect evidence without guessing"
persona: "instance operator"
priority: P1
status: draft
surfaces: [api, cli, web]
criteria:
  - id: AC1
    text: "During migrations `/readyz` reports not-ready with a reason while `/healthz` stays live, so probes do not kill the pod."
    check: known-gap
    issue: 1790
  - id: AC2
    text: "`/metrics` is scrapeable without credentials on the operational listener only."
    check: todo
  - id: AC3
    text: "Every warning shown in UI or CLI names a remedy or a doc link, including \"Unmeasured: PostgreSQL volume capacity\"."
    check: todo
  - id: AC4
    text: "`doctor --evidence` output contains no secret values."
    check: todo
  - id: AC5
    text: "`doctor` works for a freshly logged-in operator or names `hikyo account factor step-up`."
    check: todo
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

- AC1: MISSING (gap: #1790)
- AC2: WORKS
- AC3: CONFUSING
- AC4: WORKS
- AC5: not exercised in the hunt
