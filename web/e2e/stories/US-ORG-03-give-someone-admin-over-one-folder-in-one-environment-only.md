---
id: US-ORG-03
title: "Give someone admin over one folder in one environment only"
persona: "org admin"
priority: P1
status: draft
surfaces: [web, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "The lead can edit and publish in scope and sees no edit actions outside it."
    mode: todo
  - id: AC2
    text: "Who-can answers in the UI and the CLI."
    mode: known-gap
    issue: 1474
  - id: AC3
    text: "Widening into a protected environment asks for reauthentication."
    mode: todo
  - id: AC4
    text: "Refusals outside scope do not reveal whether a project exists."
    mode: todo
  - id: AC5
    text: "Save/Cancel stay visible in the rule editor on small screens."
    mode: todo
---
As an org admin, I want to give a team lead edit and publish rights on one folder in staging and production, and check who can do what, so that I do not have to hand out project-wide admin.

## Assumptions users bring

- RBAC with path-scoped policies (Vault), project roles (Infisical).

## Journey

1. Members page → new rule: where (project, folder, environments) then what (edit, publish, reveal).
2. Confirm widening.
3. Lead signs in and sees edit actions only in that folder/environments.
4. Admin asks "Who can publish production/payments?".
5. `hikyo access who-can` from the CLI.

## Hands-on result (2026-12-12)

- AC1: BROKEN (UI). Fixed by #1803: the matrix editor offers edit, clear and declaration actions only where the server says the caller holds them.
- AC2: BROKEN (UI incomplete) / MISSING (CLI, #1474)
- AC3: NOT-TESTED (no protected env set up; #1541 for machines)
- AC4: WORKS (404)
- AC5: WORKS (375x667, both in viewport)
