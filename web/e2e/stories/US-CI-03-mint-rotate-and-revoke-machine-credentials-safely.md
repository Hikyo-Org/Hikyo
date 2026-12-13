---
id: US-CI-03
title: "Mint, rotate and revoke machine credentials safely"
persona: "org admin / CI owner"
priority: P1
status: active
surfaces: [web, cli, api]
targets: [dev]
criteria:
  - id: AC1
    text: "The display-once modal cannot be dismissed by Esc or outside click before the user confirms copy."
    mode: manual
    reason: "covered by the machine-access flow (flows/machine-access.spec.ts)"
  - id: AC2
    text: "A deleted service account does not reappear."
    mode: auto
  - id: AC3
    text: "Two credentials can be active for overlap; each has a visible name/prefix and expiry."
    mode: auto
  - id: AC4
    text: "The revoked credential is refused at the next fetch, while its live sibling keeps working."
    mode: auto
  - id: AC5
    text: "Machine identities are listed apart from human members."
    mode: manual
    reason: "covered by the machine-access flow (flows/machine-access.spec.ts)"
  - id: AC6
    text: "The CLI says the machine credential was rejected (invalid, expired or revoked) and how to mint a new one."
    mode: known-gap
    issue: 1780
---
As the person who owns CI credentials, I want to mint a credential with a lifetime, copy it once, rotate with overlap and revoke the old one so that routine re-minting does not break pipelines.

## Assumptions users bring

- Tokens have names and expiry; multiple active tokens per identity; revocation is immediate.

## Journey

1. `/machine-access` → create service account, mint credential with lifetime.
2. Copy once from the modal.
3. Mint a second credential, install in CI.
4. Revoke the first (`hikyo sa credential` revoke).
5. Next fetch with the old token is refused.
6. Delete the service account.

## Hands-on result (2026-12-12)

- AC1: WORKS: dialog still open after Esc and after an outside click.
- AC2: WORKS in CLI (`sa list` right after and 3 s after delete). Not re-checked in the browser.
- AC3: WORKS (`sa credential list`: `hik_1_wl_…` twice, both live, EXPIRES and STATUS incl. `expiring-soon`/`expired`/`revoked`). No free-text name, prefix only.
- AC4: Refusal WORKS immediately; reason BROKEN vs AC.
- AC5: WORKS (Machine access page).
- AC6: BROKEN: the rejection prints `authentication required` only (gap: #1780)
