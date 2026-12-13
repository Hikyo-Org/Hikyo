---
id: US-DEV-01
title: "Import my existing .env files and tidy them into folders"
persona: "app developer"
priority: P0
status: active
surfaces: [web, cli]
criteria:
  - id: AC1
    text: "Multi-line double-quoted values (a PEM key) import with their newlines intact."
    check: known-gap
    issue: 1794
  - id: AC2
    text: "The review shows every key with its classification, value (masked for secrets) and target folder before anything is written."
    check: known-gap
    issue: 1796
  - id: AC3
    text: "The web wizard says before confirmation that import writes live values, not drafts."
    check: auto
  - id: AC4
    text: "A key that already exists with a different value is named as a conflict and needs `--overwrite KEY` (or the UI equivalent); nothing is overwritten silently."
    check: known-gap
    issue: 1796
  - id: AC5
    text: "On a fresh project before any web import, the CLI refusal for undeclared keys names `hikyo definitions scaffold`."
    check: known-gap
    issue: 1852
  - id: AC6
    text: "Web and CLI agree on the default classification of new keys, or a key left as `TODO: classify` cannot be applied as config without an explicit acknowledgement."
    check: known-gap
    issue: 1797
  - id: AC7
    text: "Cleanup does not strip a prefix when keys have no shared namespace."
    check: auto
  - id: AC8
    text: "After a CLI import, the user is reminded that the source `.env` is still plaintext on disk."
    check: auto
  - id: AC9
    text: "The default import target is one environment."
    check: known-gap
    issue: 1793
  - id: AC10
    text: "Empty values import."
    check: known-gap
    issue: 1793
  - id: AC11
    text: "Quoted values and `export KEY=` lines import with their values intact."
    check: auto
  - id: AC12
    text: "An unquoted value that keeps an inline `# comment` is flagged before the import writes it."
    check: known-gap
    issue: 1795
  - id: AC13
    text: "The CLI says that import writes live values, not drafts."
    check: known-gap
    issue: 1795
  - id: AC14
    text: "An environment under an approval policy refuses the import with a named reason."
    check: known-gap
    issue: 1777
  - id: AC15
    text: "A protected environment asks for the ceremony before an import writes."
    check: manual
    reason: "The ceremony needs a passkey that stories cannot present; the flow suite covers it (matrix.spec.ts)."
  - id: AC16
    text: "After a web import, the user is reminded that the source `.env` is still plaintext on disk."
    check: known-gap
    issue: 1793
  - id: AC17
    text: "The review makes trimming visible: a value stored without its surrounding whitespace says so before the import writes it."
    check: known-gap
    issue: 1796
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

- AC1: BROKEN: `export`, quotes, `=` spacing and quoted `#` work. Multi-line double-quoted values are refused by both parsers. Unquoted inline comments are kept in the value without any notice. (gap: #1794)
- AC2: CONFUSING: Step 3 lists keys + secret checkbox + type; no values, no trimming, no folder.
- AC3: CONFUSING: Web step 4: "Import publishes values immediately" (works). CLI: no confirmation, `values --help` says import "stage[s] a plaintext .env". Approval-covered env refusal is generic. Protected-env ceremony NOT-TESTED (needs a passkey).
- AC4: BROKEN: Changed value is reported as "skipped (already set)" alongside identical ones; `--overwrite` is rejected with `--from-dotenv`. Nothing is overwritten silently (good). (gap: #1796)
- AC5: NOT-TESTED: Keys had been declared by the web import first. Docs and matrix empty state do point to scaffold.
- AC6: BROKEN: Web: all secret. CLI scaffold: all config, `definitions plan` shows no warning. A credential-shaped value imported into a config key only warns and goes live. (gap: #1797)
- AC7: WORKS: Proposed `Aws/`, `Db/`, `Smtp/`, `Stripe/`; no stripping.
- AC8: CONFUSING: CLI prints it (works, also on "imported 0 value(s)"). Web step 5 has no reminder.
- AC9: BROKEN: the web wizard preselects every environment as an import target (all three ticked at step 2), so a user importing one file writes to all of them unless they untick. (gap: #1793)
- AC10: BROKEN: an empty value aborts the whole import after the keys are declared: `Refused: value for "EMPTY_VALUE" is invalid (allow_empty: value is empty and allow_empty is not declared)`. (gap: #1793)
