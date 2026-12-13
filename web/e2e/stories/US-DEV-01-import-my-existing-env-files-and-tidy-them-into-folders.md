---
id: US-DEV-01
title: "Import my existing .env files and tidy them into folders"
persona: "app developer"
priority: P0
status: draft
surfaces: [web, cli]
criteria:
  - id: AC1
    text: "Quoted, multi-line and `export KEY=` lines import with values intact; trimming is visible."
    check: known-gap
    issue: 1794
  - id: AC2
    text: "The review shows every key, classification and target folder before any value leaves the browser or is written."
    check: todo
  - id: AC3
    text: "The UI and CLI say before confirmation that import writes live values (not drafts); a protected environment asks for the ceremony; an environment under an approval policy refuses the import with a named reason."
    check: todo
  - id: AC4
    text: "A key that already exists with a different value is named as a conflict and needs `--overwrite KEY` (or the UI equivalent); nothing is overwritten silently."
    check: known-gap
    issue: 1796
  - id: AC5
    text: "On a fresh project before any web import, the CLI refusal for undeclared keys names `hikyo definitions scaffold`."
    check: todo
  - id: AC6
    text: "Web and CLI agree on the default classification of new keys, or a key left as `TODO: classify` cannot be applied as config without an explicit acknowledgement."
    check: known-gap
    issue: 1797
  - id: AC7
    text: "Cleanup does not strip a prefix when keys have no shared namespace."
    check: todo
  - id: AC8
    text: "After import, the user is reminded that the source `.env` is still plaintext on disk."
    check: todo
  - id: AC9
    text: "The default import target is one environment."
    check: todo
  - id: AC10
    text: "Empty values import."
    check: todo
---
As a developer moving off `.env` files, I want to paste or upload my `.env.development` and `.env.production` and get them into the matching environments, grouped sensibly, so that migrating takes minutes.

## Assumptions users bring

- Drag-and-drop a file; keys are created automatically; comments and quotes handled like dotenv; import lands as drafts I can review.

## Journey

1. Open the matrix and start the import wizard; paste `.env.development`, pick environment development.
2. Review: new keys (secret by default), classifications, warnings, target folders.
3. Use folder cleanup to propose folders from prefixes; adjust.
4. Confirm; the import writes and publishes (ceremony in a protected environment).
5. CLI for production: `hikyo values import --from-dotenv .env.production` is refused for undeclared keys; follow the hint to `hikyo definitions scaffold --from .env.production`, fix the classifications, `hikyo definitions plan --file`, `hikyo definitions apply --plan`, then import again.
6. Coming from Infisical: `hikyo import --from infisical --project P --environment E --file F`, apply the bundle, `hikyo values import --manifest run-manifest.json`.

## Clash notes

- Users expect keys to be created by importing values; Hikyo requires declared keys first (closed schema) and writes imports live. **Decision: (a)** keep declare-before-set and live import; test that the CLI refusal points to `definitions scaffold`, that the web wizard declares keys inline, and that the live write is stated before confirming. Inconsistency to fix: web defaults new keys to secret, CLI scaffold defaults every key to config with a TODO.

## Hands-on result (2026-12-12)

- AC1: BROKEN (gap: #1794)
- AC2: CONFUSING
- AC3: CONFUSING
- AC4: BROKEN (gap: #1796)
- AC5: NOT-TESTED
- AC6: BROKEN (gap: #1797)
- AC7: WORKS
- AC8: CONFUSING
- AC9: not exercised in the hunt
- AC10: not exercised in the hunt
