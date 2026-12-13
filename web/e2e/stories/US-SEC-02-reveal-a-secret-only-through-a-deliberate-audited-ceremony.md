---
id: US-SEC-02
title: "Reveal a secret only through a deliberate, audited ceremony"
persona: "security reviewer / developer"
priority: P1
status: draft
surfaces: [web, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "Reveal requires a recent reauthentication; within a reveal window, further reveals do not re-prompt until it expires."
    mode: todo
  - id: AC2
    text: "The value re-masks after the stated timeout."
    mode: todo
  - id: AC3
    text: "Each reveal and copy creates an audit entry."
    mode: todo
  - id: AC4
    text: "Write-only replace works without reveal rights."
    mode: todo
  - id: AC5
    text: "Without reveal rights, the reveal action is not shown."
    mode: todo
---
As a developer who needs to see a secret, I want to reauthenticate, see it briefly and have it re-mask, and as a reviewer I want each reveal recorded, so that secrets are not casually exposed on screens.

## Assumptions users bring

- An eye icon; GitHub-style write-only secrets; clipboard auto-clear.

## Journey

1. Click reveal on a secret cell.
2. Reauthenticate (passkey/TOTP).
3. Value shown, then auto-remasks.
4. Copy; clipboard cleared after a timeout if supported.
5. Replace the secret write-only without revealing.
6. In a Sealed org, the reveal action is absent.

## Hands-on result (2026-12-12)

- AC1: WORKS.
- AC2: WORKS ("re-masks in 10 seconds"; remasked at ~10 s)
- AC3: WORKS for reveal; copy NOT-TESTED.
- AC4: WORKS (Erin replaced DB_PASSWORD in staging)
- AC5: WORKS ("No reveal for your role here. Write-only replacement only")
