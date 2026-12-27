---
id: US-DEV-03
title: "Define shared values once and keep related values in sync without inheritance"
persona: "app developer"
priority: P1
status: active
surfaces: [web, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "One `values declare` sets a value in several environments in a single action."
    mode: auto
  - id: AC2
    text: "An environment under an approval policy refuses bulk set or copy with a named reason (they cannot be reviewed)."
    mode: manual
    reason: "no automated check yet: it needs an environment under an approval policy, and the 2026-12-12 hunt found the refusal reason generic"
  - id: AC3
    text: "Copy between environments does not reveal secrets to the actor beyond their grants."
    mode: manual
    reason: "not covered yet: the 2026-12-12 hunt copied as an admin, so a persona without reveal rights is unverified"
  - id: AC4
    text: "An absent value is shown as absent, not as an empty string, and delivery never substitutes one."
    mode: auto
  - id: AC5
    text: "The docs and UI explain \"absent means absent, no fallback, no references\" where users look for inheritance (empty cell, key detail, a docs page findable by \"inheritance\")."
    mode: manual
    reason: "documentation wording, reviewed by hand"
  - id: AC6
    text: "A value containing `${...}` is delivered literally, and saving it shows a non-blocking hint that references are not resolved (small product change)."
    mode: auto
  - id: AC7
    text: "Enhancement, owner decision: the matrix flags keys whose values are identical across all environments."
    mode: manual
    reason: "enhancement awaiting an owner decision; nothing to verify yet"
  - id: AC8
    text: "Environments are addressed by name where the docs use names, for example `values list --env <name>`."
    mode: auto
---
As a developer with five environments, I want to set `LOG_LEVEL` and `API_HOST` in all of them in one action, and keep `DATABASE_URL` in step with `DB_HOST`, so that I am not retyping the same value five times.

## Assumptions users bring

- A base environment flows down; a missing key falls back to the base; `${env.KEY}` references resolve at fetch.
- Environment names were refused until #1776 was fixed; AC8 now checks them, and the other criteria keep using IDs.

## Journey

1. `hikyo values declare LOG_LEVEL --envs <env-id>,<env-id>,<env-id> --value-file level.txt` (or the matrix multi-environment set).
2. `hikyo values copy --from <env-id> --to <env-id>,<env-id> --keys API_HOST`.
3. `hikyo values diff --left staging --right production`.
4. Leave a key absent in production and look at how the matrix shows it.
5. Start the app against production and see what happens for the absent key.
6. Save a value containing `${DB_HOST}` and run the app.

## Clash notes

- Strongest clash (inheritance) plus references. **Decision: (a)** for both. "No hidden inheritance" is the owner's own product summary and a PRODUCT.md principle; references are an indirection of the same kind. Bulk set and copy already exist (`values declare --envs`, `values copy`). Do not assert a base environment or `${}` resolution.

## Hands-on result (2026-12-12)

- AC1: CONFUSING: `values declare LOG_LEVEL --envs <id>,<id>,<id>` works, output is 3 rows `LOG_LEVEL config set` with no environment column and blank VALUE; nothing says live. With names: `the request does not satisfy the API contract (0)`.
- AC2: CONFUSING: Refused, but as `hikyo: the current state of this resource refuses the request`.
- AC3: WORKS (admin only): Copying a secret required a reauthentication window on the source. Non-granted member NOT-TESTED.
- AC4: WORKS: Matrix `· absent`; `values diff` `absent`; staging export omits keys only set in dev.
- AC5: CONFUSING: core-concepts.mdx "Values do not inherit" is findable. Nothing explains `${…}`.
- AC6: MISSING (hint): Delivered literally (`DATABASE_URL=postgres://shop@${DB_HOST}:5432/shop`), no hint. Fixed by #1804: the New key form and the cell editor say so while the value is typed.
- AC7: NOT-TESTED: Enhancement, not present.
- AC8: BROKEN: names are refused by `values list`, `diff`, `copy` and `declare` (gap: #1776)
