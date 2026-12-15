---
id: US-DEV-08
title: "Roll back a bad change from history"
persona: "app developer"
priority: P1
status: draft
surfaces: [web, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "History shows actor display names, not IDs."
    mode: todo
  - id: AC2
    text: "Restore makes clear that it creates a draft that must be published (or offers restore-and-publish)."
    mode: todo
  - id: AC3
    text: "Whole-environment rollback restores all keys to the chosen revision atomically."
    mode: todo
  - id: AC4
    text: "A consumer pinned to an old revision without `reveal-history` gets a named refusal."
    mode: todo
---
As a developer who published a broken value, I want to see the history and restore the previous version of one key or the whole environment in one action so that I can recover in seconds.

## Assumptions users bring

- Rollback is immediate (Doppler one-click); per-secret history.

## Journey

1. Open the history drawer on a key or `/matrix/history`.
2. See who changed what and when, values masked.
3. Restore a previous version (stages a draft).
4. Publish.
5. Or `hikyo revision rollback <rev>` for a whole environment.
6. Pin a consumer to a revision while investigating.

## Clash notes

- Restore-stages-draft (Hikyo) vs one-click restore (Doppler).

## Hands-on result (2026-12-12)

- AC1: WORKS: "Published by admin".
- AC2: WORKS: "Stages drafts reproducing r28 … history is never rewritten", then "Staged 1 draft from r28. Nothing is published yet." with a "Publish this restore" button.
- AC3: WORKS: `hikyo revision rollback 29` printed versions + `--preview-token`; publish produced one revision (r32, 2 changes).
- AC4: NOT-TESTED: Needs a machine principal.
