---
id: US-ORG-06
title: "Offboard a teammate without SCIM"
persona: "org admin"
priority: P1
status: draft
surfaces: [web, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "Removal ends the person's access and this organisation's developer credentials at the next request, and their sessions unless they also belong to an organisation the admin does not administer or hold an instance-wide grant the admin does not manage."
    mode: todo
  - id: AC2
    text: "The report lists shared keys they received and service accounts they created, by name."
    mode: todo
  - id: AC3
    text: "Their personal values are removed or listed for removal, never shown."
    mode: todo
  - id: AC4
    text: "Service accounts they created keep working, and the report and members page flag them."
    mode: todo
  - id: AC5
    text: "The members page shows names, not IDs."
    mode: todo
---
As an org admin of a small team without an identity provider, I want to remove a leaving developer and get a list of what they could see so that their access ends today and I know what to rotate.

## Assumptions users bring

- Removing a member revokes everything at once.

## Journey

1. Run `hikyo personal offboarding-report <NAME>` (or open `/offboarding-report`).
2. Remove the member on the organisation's Members page or `hikyo access member remove --principal <id>`.
3. Rotate the shared secrets the report lists.
4. Decide about service accounts they created.

## Hands-on result (2026-12-12)

- AC1: WORKS (CLI)
- AC2: WORKS (CLI); UI shows project ID.
- AC3: BROKEN. (gap: #1832, closed since: removal lists them by name and place)
- AC4: PARTIAL: work + report yes; members page MISSING.
- AC5: WORKS (web); CLI `member list` shows raw scope IDs.
