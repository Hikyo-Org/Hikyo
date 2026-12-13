---
id: US-DEV-09
title: "Declare a key with type, validation and required environments without writing JSON Schema by hand"
persona: "app developer / org admin"
priority: P0
status: draft
surfaces: [web, cli]
criteria:
  - id: AC1
    text: "The UI suggests a schema from the example value and lets the user edit or replace it."
    check: known-gap
    issue: 1804
  - id: AC2
    text: "The CLI help or docs give a minimal declaration for common types (string, integer, URL, JSON object)."
    check: known-gap
    issue: 1804
  - id: AC3
    text: "An invalid value is refused at save with the rule shown."
    check: todo
  - id: AC4
    text: "Publishing an environment where a required key is absent is refused, naming key and environment."
    check: todo
  - id: AC5
    text: "Reclassifying to secret needs the ceremony and states the tighten advisory (#1571)."
    check: todo
  - id: AC6
    text: "A near-miss key name gets a warning."
    check: todo
  - id: AC7
    text: "A member without `definitions-edit` does not see \"+ New key\"."
    check: todo
---
As a developer adding a new setting, I want to declare it as secret or config, give an example value, and mark where it is required so that bad values and missing production keys are caught before deploy, without writing JSON Schema myself.

## Assumptions users bring

- Keys are just names; validation is optional and later.

## Journey

1. In the matrix, "+ New key": name, secret/config, folder, example value.
2. Accept or edit the suggested schema; mark required in production.
3. Set an invalid value in staging.
4. Publish production without the key.
5. Reclassify a config key to secret.
6. CLI: `hikyo key create --name PORT --classification config --declaration '<json>' --required-in all`.

## Hands-on result (2026-12-12)

- AC1: MISSING (New key) (gap: #1804)
- AC2: MISSING (gap: #1804)
- AC3: WORKS (New key) / BROKEN (cell edit, CLI)
- AC4: WORKS
- AC5: WORKS
- AC6: WORKS
- AC7: NOT-TESTED
