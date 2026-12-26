---
id: US-DEV-07
title: "Export values as .env or JSON at any time"
persona: "app developer"
priority: P1
status: draft
surfaces: [cli]
targets: [dev]
criteria:
  - id: AC1
    text: "Export produces valid dotenv with multi-line and special characters round-tripping through `values import --from-dotenv`."
    mode: todo
  - id: AC2
    text: "Exporting secrets requires `--reveal`, the same grant and reauthentication as reveal, and is audited."
    mode: todo
  - id: AC3
    text: "Without reveal rights, export refuses (or exports config only) with a message naming the missing grant, never writing empty strings for secrets."
    mode: todo
  - id: AC4
    text: "Docs state the formats (table, json, dotenv) and say YAML is not offered."
    mode: todo
  - id: AC5
    text: "Docs describe a full-project migration-out procedure (catalogue plus per-environment values)."
    mode: todo
---
As a developer, I want to export an environment as `.env` or JSON so that I can use it with tools that do not know Hikyo and so that I am never locked in.

## Assumptions users bring

- `export --format yaml` exists; secrets included if I can read them; a whole project exports in one go.

## Journey

1. `hikyo values export --env development --format dotenv --reveal --output-file .env` (or UI export).
2. `--format json`.
3. Export the key catalogue with `hikyo definitions export` and every environment's values for migration elsewhere.
4. Try exporting production without reveal rights.

## Hands-on result (2026-12-12)

- AC1: WORKS: dev → `rt.env` → import into `qa` → export: `diff` identical (escaped `\n`, quotes, `#`, JSON). Exported `${DB_HOST}` is unquoted, so Compose/shell loaders would interpolate it.
- AC2: WORKS: Reauth prompt; audit has `disclosure.value_revealed` events.
- AC3: WORKS (with grant): `omitted 1 secret(s); re-run with --reveal to include them`. Missing-grant message NOT-TESTED (needs second user). Non-TTY reveal error lists `--dangerously-print` as a fix even when passed.
- AC4: CONFUSING: Formats stated; YAML not mentioned.
- AC5: was MISSING on 2026-12-12: only `definitions export` in cli-reference. (Since documented under "Move a project out of Hikyo".)
