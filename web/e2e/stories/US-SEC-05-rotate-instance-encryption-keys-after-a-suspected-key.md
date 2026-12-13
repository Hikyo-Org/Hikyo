---
id: US-SEC-05
title: "Rotate instance encryption keys after a suspected key exposure"
persona: "instance operator / security reviewer"
priority: P2
status: draft
surfaces: [cli, web]
targets: [dev]
criteria:
  - id: AC1
    text: "Each DEK, token and master-key rotation phase is resumable after interruption and reports progress."
    mode: todo
  - id: AC2
    text: "Running a phase out of order is refused, naming the expected phase."
    mode: todo
  - id: AC3
    text: "Consumers keep working through rotation with no restart wave."
    mode: todo
  - id: AC4
    text: "Docs state that backups taken before rotation stay decryptable with the old key, and say to re-back up and destroy old ones."
    mode: todo
---
As an operator who fears the root key or a data key leaked, I want to rotate keys and re-encrypt data in resumable steps so that old key material becomes useless without downtime.

## Assumptions users bring

- One "rotate" button; old backups become safe.

## Journey

1. `hikyo rotate-dek --org O --project P --yes`, then `hikyo reencrypt --org O --project P`.
2. `hikyo rotate-root-key --prepare --yes`, interrupt, rerun, `--verify`, `--finalize`.
3. `hikyo rotate-token-key --yes`; consumers continue after one full fetch.
4. Take a fresh backup.

## Clash notes

- Root-key rotation is not usable on an adopted single-binary install (#1779); the criterion is scoped to DEK, token and master rotation until decided.

## Hands-on result (2026-12-12)

- AC1: PARTIAL (reencrypt reports rows moved; root phases not runnable)
- AC2: CONFUSING (`--finalize` explains; `--verify` generic)
- AC3: WORKS (SA fetch after rotate-dek+reencrypt, rotate-token-key, rotate-master-key)
- AC4: MISSING in public docs.
