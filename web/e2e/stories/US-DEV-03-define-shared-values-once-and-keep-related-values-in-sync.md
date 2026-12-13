---
id: US-DEV-03
title: "Define shared values once and keep related values in sync without inheritance"
persona: "app developer"
priority: P1
status: active
surfaces: [web, cli]
criteria:
  - id: AC1
    text: "One `values declare` sets a value in several environments in a single action."
    check: auto
  - id: AC2
    text: "An environment under an approval policy refuses bulk set or copy with a named reason (they cannot be reviewed)."
    check: manual
    reason: "needs an approval-policy fixture; observed by hand in the 2026-12-12 hunt"
  - id: AC3
    text: "Copy between environments does not reveal secrets to the actor beyond their grants."
    check: manual
    reason: "needs a persona without reveal rights; observed by hand in the 2026-12-12 hunt"
  - id: AC4
    text: "An absent value is shown as absent, not as an empty string, and delivery never substitutes one."
    check: auto
  - id: AC5
    text: "The docs and UI explain \"absent means absent, no fallback, no references\" where users look for inheritance (empty cell, key detail, a docs page findable by \"inheritance\")."
    check: manual
    reason: "documentation wording, reviewed by hand"
  - id: AC6
    text: "A value containing `${...}` is delivered literally, and saving it shows a non-blocking hint that references are not resolved (small product change)."
    check: manual
    reason: "the web hint on save is tracked by #1804 and not yet asserted"
  - id: AC7
    text: "Enhancement, owner decision: the matrix flags keys whose values are identical across all environments."
    check: manual
    reason: "enhancement awaiting an owner decision"
  - id: AC8
    text: "Environments are addressed by name where the docs use names, for example `values list --env <name>`."
    check: known-gap
    issue: 1776
---
As a developer with five environments, I want to set `LOG_LEVEL` and `API_HOST` in all of them in one action, and keep `DATABASE_URL` in step with `DB_HOST`, so that I am not retyping the same value five times.

## Assumptions users bring

- A base environment flows down; a missing key falls back to the base; `${env.KEY}` references resolve at fetch.
- Environment names are refused where IDs work today (#1776), so the executable criteria use IDs.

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

- AC1: CONFUSING
- AC2: CONFUSING
- AC3: WORKS (admin only)
- AC4: WORKS
- AC5: CONFUSING
- AC6: MISSING (hint)
- AC7: NOT-TESTED
- AC8: BROKEN: names are refused by `values list`, `diff`, `copy` and `declare` (gap: #1776)
