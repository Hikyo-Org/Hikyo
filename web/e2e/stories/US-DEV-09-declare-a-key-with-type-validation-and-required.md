---
id: US-DEV-09
title: "Declare a key with type, validation and required environments without writing JSON Schema by hand"
persona: "app developer / org admin"
priority: P0
status: active
surfaces: [web, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "The UI suggests a schema from the example value and lets the user edit or replace it."
    mode: auto
  - id: AC2
    text: "The CLI help or docs give a minimal declaration for common types (string, integer, URL, JSON object)."
    mode: auto
  - id: AC3
    text: "An invalid value is refused at save with the rule shown."
    mode: known-gap
    issue: 1799
  - id: AC4
    text: "Publishing an environment where a required key is absent is refused, naming key and environment."
    mode: auto
  - id: AC5
    text: "Reclassifying to secret states the tighten advisory (#1571)."
    mode: auto
  - id: AC6
    text: "A near-miss key name gets a warning."
    mode: auto
  - id: AC7
    text: "A member without `definitions-edit` does not see \"+ New key\"."
    mode: auto
  - id: AC8
    text: "A key's classification changes only through the reclassification ceremony (`key reclassify`); an ordinary `key update` cannot change it."
    mode: auto
  - id: AC9
    text: "Reclassifying a key from secret to config needs current reveal on that key; tightening to secret does not."
    mode: manual
    reason: "an administrator's stepped-up session already holds reveal, so a refusal needs a persona with definitions-edit but no reveal, which the stories do not provision; the flow suite covers the ceremony (matrix.spec.ts, scanning.spec.ts)"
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

- AC1: MISSING (New key): New key form kept Type=string for `42`, `true`, a URL and `{"a":1}`. Fixed by #1804 for all but the URL: the form preselects boolean, integer and JSON.
- AC2: MISSING: `key --help` has none; docs had one URL example. The values guide now gives a declaration per type.
- AC3: WORKS (New key) / BROKEN (cell edit, CLI): New key: "Enter a base-10 integer." and not declared. Cell editor and `values set` stage it.
- AC4: WORKS: Env given as ID. Declaring `--required-in all` where a value is absent is also refused, naming key and env.
- AC5: WORKS: Advisory printed on tighten.
- AC6: WORKS: "Similar to existing key DATABASE_URL. Continue if this is intentional."
- AC7: NOT-TESTED: Single user.
