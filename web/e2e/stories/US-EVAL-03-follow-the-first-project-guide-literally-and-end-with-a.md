---
id: US-EVAL-03
title: "Follow the first-project guide literally and end with a published value"
persona: "evaluator"
priority: P0
status: draft
surfaces: [cli, web]
criteria:
  - id: AC1
    text: "Every command in README and getting-started succeeds in order on a fresh instance; any required extra step (TOTP, step-up, re-login, key declaration) is in the doc where it is needed."
    check: known-gap
    issue: 1784
  - id: AC2
    text: "For an account without an enrolled factor, `org create` names `hikyo account factor enrol-totp`."
    check: todo
  - id: AC3
    text: "When the session ends after org creation, the CLI says why and how to continue."
    check: known-gap
    issue: 1780
  - id: AC4
    text: "The guide gives a copy-paste minimal declaration for a plain string key; a malformed declaration is refused with the failing JSON location."
    check: todo
  - id: AC5
    text: "After `values set` without publish, `values get` and the matrix both show the value as a draft, and the `values set` output names the version id and the exact `values publish --versions` command."
    check: known-gap
    issue: 1801
  - id: AC6
    text: "The CLI reference documents the `login` / `context create` trust flags used in the guide (#1677)."
    check: known-gap
    issue: 1677
---
As an evaluator, I want to copy the README / getting-started commands top to bottom and end with a value that `hikyo values get` and the UI both show as live so that I trust the docs and understand the model.

## Assumptions users bring

- Quick-start commands run as written; `set` means saved and live; creating an org does not log me out; a key is created by setting it.

## Journey

1. `hikyo login http://localhost:8080` (browser handoff via `/login/cli`).
2. `hikyo account factor enrol-totp`, `hikyo account factor confirm-totp`, `hikyo account factor step-up`.
3. `hikyo org create --name acme` (session ends; log in again).
4. `hikyo project create --name web`, then `hikyo env create --name development` and `--name production`.
5. `hikyo context create dev --instance <ref> --org acme --project web --env development`.
6. `hikyo key create --name LOG_LEVEL --classification config --declaration '<minimal declaration from the guide>'`.
7. `hikyo values set LOG_LEVEL --value-file level.txt`, `hikyo values pending`, `hikyo values publish --versions <id>`.
8. `hikyo values diff --left development --right production` shows LOG_LEVEL set in development and absent in production.
9. Open the project's matrix from the organisation list and see the same state.

## Hands-on result (2026-12-12)

- AC1: BROKEN (gap: #1784)
- AC2: NOT-TESTED: could not get an MFA-less session once TOTP was enrolled, because local login refuses it
- AC3: BROKEN (gap: #1780)
- AC4: WORKS (syntax); CONFUSING (semantic)
- AC5: `set` CONFUSING; `get` BROKEN; matrix WORKS (gap: #1801)
- AC6: MISSING (#1677 open) (gap: #1677)
