---
id: US-DEV-06
title: "Keep my personal tokens next to shared team values"
persona: "app developer"
priority: P1
status: draft
surfaces: [cli, web]
targets: [dev]
criteria:
  - id: AC1
    text: "With a `--personal` session, `run` delivers the owner's personal value for those keys and reports which keys came from personal values."
    mode: todo
  - id: AC2
    text: "Without `--personal`, `run` refuses the keys the user holds a personal value for and names `--personal`, rather than silently serving the shared value."
    mode: todo
  - id: AC3
    text: "Admins see who has a value, never the value; deleting another member's value (`personal set --clear --member`) is audited."
    mode: todo
  - id: AC4
    text: "The offboarding report lists the shared keys the person received and the service accounts they created."
    mode: todo
  - id: AC5
    text: "The personal-values page states the precedence rule."
    mode: todo
---
As a developer, I want my own value for a few keys (my GitHub token, my local DB) that only I see and that my CLI uses when I ask for it so that I do not need a separate `.env.local`.

## Assumptions users bring

- Personal override wins over the shared value automatically; admins cannot read it.

## Journey

1. Open `.../environments/development/personal-values`, or `hikyo personal set GITHUB_TOKEN --env development --stdin`.
2. `hikyo dev session --env development --personal`, then `hikyo run -- npm start`.
3. Confirm the personal value is used for that key and shared values for the rest.
4. Revoke the personal session by the ID `hikyo dev session` printed in step 2 (`hikyo dev session revoke --id <id>`; the CLI allows one live session per environment, and `--all` would also end sessions for other environments), mint one without `--personal` and run again.
5. An admin runs `hikyo personal counts --env development` and sees counts, not values.
6. On offboarding, the admin runs `hikyo personal offboarding-report <NAME>`.

## Clash notes

- Resolved by design: precedence is explicit (`--personal`) rather than automatic. **Decision: (a)** test that the explicit rule is visible and the refusal names the flag.

## Hands-on result (2026-12-12)

- AC1: WORKS: `hikyo run: using your personal value for GITHUB_TOKEN`.
- AC2: WORKS, CONFUSING follow-up: Refusal is clear, but its advice "mint a new one with hikyo dev session --personal" fails with `a live developer credential already matches this environment; revoke it before minting another`.
- AC3: WORKS / NOT-TESTED: `personal counts` / `members` show presence only. Delete-another-member needs a second user: NOT-TESTED.
- AC4: WORKS after grant: Without `audit-read` it says `hikyo: not found`. With it: received keys with timestamps and clear limits text.
- AC5: WORKS: "each one replaces the shared value for you only … mint a developer credential with hikyo dev session --personal".
