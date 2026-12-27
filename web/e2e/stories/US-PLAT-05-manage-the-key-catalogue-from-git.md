---
id: US-PLAT-05
title: "Manage the key catalogue from Git"
persona: "platform engineer"
priority: P2
status: draft
surfaces: [cli, web]
targets: [dev]
criteria:
  - id: AC1
    text: "`check` exits 0 when equal, 1 when different, 2 on error."
    mode: todo
  - id: AC2
    text: "The bundle never contains values."
    mode: todo
  - id: AC3
    text: "`apply` records commit, ref and actor in the audit."
    mode: todo
  - id: AC4
    text: "In Git mode the UI shows a read-only banner and hides declaration edits."
    mode: todo
  - id: AC5
    text: "A docs page describes the Git workflow and states plainly that values never live in Git."
    mode: todo
---
As a platform engineer, I want key declarations to live in my repo and change through pull requests so that config structure gets the same review as code.

## Assumptions users bring

- Values live in Git too (SOPS habit).

## Journey

1. `hikyo definitions export --output-file definitions.json`; commit it.
2. Switch the project to Git mode in Project settings.
3. In CI: `hikyo definitions check --file definitions.json` on PRs. A PR that changes a declaration differs from the live catalogue by design, so that difference is reported for review (an expected diff the reviewer approves), not a required check that blocks the merge; `check` still gates PRs that should not differ.
4. On merge: `hikyo definitions plan --file ...`, `hikyo definitions apply --plan ID --commit C --ref R`. After a non-empty apply, re-export to a new path (`hikyo definitions export --output-file definitions.next.json`; export never overwrites a file), then move it over `definitions.json` and commit it: the apply advances the schema revision the bundle is based on, and the next plan rejects the old base as stale.
5. Try to edit a declaration in the UI.

## Clash notes

- SOPS users expect values in Git. **Decision: (a)** catalogue in Git, values in Hikyo; say so.

## Hands-on result (2026-12-12)

- AC1: WORKS: equal 0, added key 1, malformed JSON 2, missing file 2.
- AC2: WORKS. The exported bundle has no `debug` or `s3cret` strings.
- AC3: `--ref refs/heads/main --actor ci-bot` WORKS; the audit `definitions.applied` payload carries them. `--commit <40-hex SHA>` is BROKEN.
- AC4: WORKS. Banner on the matrix, key detail ("Declarations are read-only") and settings; "New key" hidden; CLI `key create` refused. Cosmetic: the banner shows literal backticks. Minor: Git mode can only be switched in the UI (Project settings, Policy tab); the API exists but there is no CLI verb.
- AC5: was MISSING on 2026-12-12. (Since documented on the "Git-governed definitions" page.)
