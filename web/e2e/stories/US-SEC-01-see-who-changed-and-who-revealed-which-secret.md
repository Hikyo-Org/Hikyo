---
id: US-SEC-01
title: "See who changed and who revealed which secret"
persona: "security reviewer / org admin"
priority: P0
status: draft
surfaces: [web, cli, api]
criteria:
  - id: AC1
    text: "A refusal names the exact grant(s) and scope required, including the stricter self-config gate."
    check: todo
  - id: AC2
    text: "After granting `audit-read` and reauthenticating, the audit is visible without further steps."
    check: todo
  - id: AC3
    text: "Filters apply server-side; no empty pages in filtered results."
    check: todo
  - id: AC4
    text: "Reveals, exports and machine fetches of secrets each produce an entry with actor name."
    check: known-gap
    issue: 1828
  - id: AC5
    text: "Browser export over 64 MiB is refused with the CLI command to use instead."
    check: todo
---
As a reviewer, I want to filter the audit trail by key, actor and action (change, reveal, export, machine fetch) and export it so that I can answer "who saw the production DB password last month?".

## Assumptions users bring

- One audit page; admins see it by default; filters are server-side.

## Journey

1. Open the organisation's Audit page; if refused, the message names the grant needed.
2. Grant self `audit-read` on the members page; re-sign in.
3. Filter by key `DB_PASSWORD`, action reveal, last 30 days.
4. Export to file; for large ranges use `hikyo audit export`.
5. Check that reading the audit was itself recorded.

## Hands-on result (2026-12-12)

- AC1: WORKS ("needs the audit-read grant on this organisation with a second factor in this session")
- AC2: WORKS.
- AC3: WORKS (`?operation=identity.disclosure` sent to server); key-name filter MISSING.
- AC4: BROKEN for developer credentials. (gap: #1828)
- AC5: NOT-TESTED (volume)
