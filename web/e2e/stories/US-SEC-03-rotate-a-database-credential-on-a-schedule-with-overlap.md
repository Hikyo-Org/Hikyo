---
id: US-SEC-03
title: "Rotate a database credential on a schedule with overlap"
persona: "security reviewer / platform engineer"
priority: P2
status: draft
surfaces: [cli, web]
targets: [dev]
criteria:
  - id: AC1
    text: "During overlap both credentials work; after it, the old one is revoked."
    mode: todo
  - id: AC2
    text: "Pause, delete and halt report the correct expiry time."
    mode: todo
  - id: AC3
    text: "Halt text says the credential is \"not extended again\"."
    mode: todo
  - id: AC4
    text: "A halt issued during an extension stops that extension."
    mode: todo
  - id: AC5
    text: "Unsupported targets (non-PostgreSQL) are refused with a named message."
    mode: todo
---
As a security owner, I want a PostgreSQL credential rotated on a schedule, with the old one valid for an overlap window, so that rotation never breaks running apps.

## Assumptions users bring

- Works for any database or API key; old credential revoked after overlap.
- Providers are PostgreSQL-only, TLS uses `verify-full`, and the managed egress allowance is set.

## Journey

1. `hikyo rotation create` for a PostgreSQL pair with schedule and overlap.
2. `hikyo rotation run-now` to test.
3. Consumers pick up the new value on next delivery.
4. Pause and resume; release a hold.
5. Inspect `hikyo rotation runs`.

## Clash notes

- Scheduled rotation is refused in environments under an approval policy, so this story and US-ORG-05 exclude each other until #1834 lands.

## Hands-on result (2026-12-12)

- AC1: NOT-TESTED: the provider needs PostgreSQL with TLS `verify-full` and a managed egress allowance, and setup exceeded the time box.
- AC2: NOT-TESTED (#1661)
- AC3: NOT-TESTED (#1660)
- AC4: NOT-TESTED (#1649)
- AC5: CONFUSING: `dynamic-provider create --provider mysql` and a PostgreSQL provider with a disallowed origin both answer `the request does not satisfy the API contract`, naming neither the supported kind nor the egress or TLS cause.
