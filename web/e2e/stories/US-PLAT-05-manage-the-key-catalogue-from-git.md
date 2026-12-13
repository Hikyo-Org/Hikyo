---
id: US-PLAT-05
title: "Manage the key catalogue from Git"
persona: "platform engineer"
priority: P2
status: draft
surfaces: [cli, web]
criteria:
  - id: AC1
    text: "`check` exits 0 when equal, 1 when different, 2 on error."
    check: todo
  - id: AC2
    text: "The bundle never contains values."
    check: todo
  - id: AC3
    text: "`apply` records commit, ref and actor in the audit."
    check: todo
  - id: AC4
    text: "In Git mode the UI shows a read-only banner and hides declaration edits."
    check: todo
  - id: AC5
    text: "A docs page describes the Git workflow and states plainly that values never live in Git."
    check: known-gap
    issue: 1807
---
As a platform engineer, I want key declarations to live in my repo and change through pull requests so that config structure gets the same review as code.

## Assumptions users bring

- Values live in Git too (SOPS habit).

## Journey

1. `hikyo definitions export --output-file definitions.json`; commit it.
2. Switch the project to Git mode in Project settings.
3. In CI: `hikyo definitions check --file definitions.json` on PRs.
4. On merge: `hikyo definitions plan --file ...`, `hikyo definitions apply --plan ID --commit C --ref R`.
5. Try to edit a declaration in the UI.

## Clash notes

- SOPS users expect values in Git. **Decision: (a)** catalogue in Git, values in Hikyo; say so.

## Hands-on result (2026-12-12)

- AC1: WORKS: equal 0, added key 1, malformed JSON 2, missing file 2
- AC2: WORKS
- AC3: `--ref refs/heads/main --actor ci-bot` WORKS; the audit `definitions.applied` payload carries them
- AC4: WORKS
- AC5: MISSING (gap: #1807)
