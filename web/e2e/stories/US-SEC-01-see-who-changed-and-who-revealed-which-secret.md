---
id: US-SEC-01
title: "See who changed and who revealed which secret"
persona: "security reviewer / org admin"
priority: P0
status: active
surfaces: [web, cli, api]
targets: [dev]
criteria:
  - id: AC1
    text: "A refusal names the grant and scope required (audit-read on this organisation) and the second factor the session needs."
    mode: auto
  - id: AC2
    text: "After granting `audit-read` and reauthenticating, the audit is visible without further steps."
    mode: auto
  - id: AC3
    text: "Filters apply server-side; no empty pages in filtered results."
    mode: auto
  - id: AC4
    text: "A developer-credential delivery of values produces an entry that names the person, not only a credential id."
    mode: auto
  - id: AC5
    text: "Browser export over 64 MiB is refused with the CLI command to use instead."
    mode: manual
    reason: "needs a trail larger than 64 MiB, which the stories instance does not hold"
  - id: AC6
    text: "A person's reveal of a secret, a person's export with reveal, and a machine credential's fetch of secrets each produce an entry with the actor's name."
    mode: auto
  - id: AC7
    text: "Reading the audit is itself recorded, with the reader's name."
    mode: auto
  - id: AC8
    text: "Holding audit-read on the organisation does not open the instance audit, and its refusal names the stricter gate: the audit-read grant on the instance."
    mode: auto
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

## Activation notes (2026-12-13)

- AC1 checks the organisation trail's refusal (audit-read on this organisation, and the second factor). "The stricter self-config gate" the owner hit is AC8: the instance trail needs an instance-scope audit-read grant, which an organisation grant does not reach.
- AC4 is narrowed to the broken case, a developer credential minted with `hikyo dev session` and used by `hikyo run`: its delivery entry carries `actor_class machine` and no actor name (#1828, which also asks for a key-name filter). AC6 covers the working cases: a person's reveal, a person's export with reveal, and a machine credential's fetch of secrets (the project's machine-reveal opt-in on, a reveal grant, `--reveal --output-file`) name the actor.
- AC7 adds step 5 of the journey: reading the audit is recorded under the reader's name.
- AC3 filters by operation, which the server applies. A filter by key name does not exist; it is part of #1828.
- #1828 (2026-12-30): AC4 is covered; the entry reads "Name (developer credential devp_...)". The audit page and `hikyo audit` also filter by key id or name and can list newest first.
