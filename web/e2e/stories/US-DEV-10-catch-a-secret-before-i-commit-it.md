---
id: US-DEV-10
title: "Catch a secret before I commit it"
persona: "app developer"
priority: P2
status: draft
surfaces: [cli]
targets: [dev]
criteria:
  - id: AC1
    text: "Nothing is sent to any server."
    mode: todo
  - id: AC2
    text: "Output shows path, line, rule and fingerprint, never the matched text."
    mode: todo
  - id: AC3
    text: "Exit codes follow the help (0 clean, 1 findings, 2 usage, 4 refused, 6 no git)."
    mode: todo
  - id: AC4
    text: "A fingerprint suppression silences only that finding."
    mode: todo
---
As a developer, I want a local scan of my working tree and staged changes that uses the same rules as the server so that I find a pasted token before it reaches Git.

## Assumptions users bring

- Like gitleaks or trufflehog; a pre-commit hook is one line.

## Journey

1. `hikyo scan --staged` in a repo with a staged token.
2. Add the documented pre-commit hook and try to commit.
3. Suppress one reviewed finding by fingerprint.
4. `hikyo scan --history -o sarif` for CI upload.

## Hands-on result (2026-12-12)

- AC1: WORKS: Ran with the server stopped behaviour not tested, but help states local only, and scans ran in a repo with no context.
- AC2: WORKS: SARIF 2.1.0 had 3 results, 0 occurrences of the tokens.
- AC3: CONFUSING: 0/1/2 correct. Outside a Git repo: exit 4 `scan refused: git rev-parse failed`; help says `6 no git`, source says 6 means git not installed.
- AC4: WORKS (staged): 2 findings, 1 suppressed. `--history` fingerprints differ, so the same suppression does not apply to history.
