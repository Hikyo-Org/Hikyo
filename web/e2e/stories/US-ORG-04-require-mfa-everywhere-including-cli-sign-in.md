---
id: US-ORG-04
title: "Require MFA everywhere, including CLI sign-in"
persona: "org admin / instance operator"
priority: P1
status: draft
surfaces: [web, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "A user with MFA enrolled cannot complete CLI login without it."
    mode: todo
  - id: AC2
    text: "While enrolment is required, a session without a factor can only enrol, view recovery codes, `whoami` and sign out."
    mode: todo
  - id: AC3
    text: "TOTP enrolment shows a QR code and a manual key."
    mode: todo
  - id: AC4
    text: "Passkey sign-in failure shows a passkey error, not a TOTP error."
    mode: todo
  - id: AC5
    text: "Browser approval of a CLI action is bound to that action, single-use and expires in 5 minutes."
    mode: todo
  - id: AC6
    text: "A machine credential cannot satisfy a presence approval."
    mode: todo
---
As an admin, I want MFA (TOTP or passkeys) enforced for every human sign-in, including the CLI, with recovery that cannot be abused, so that one leaked password cannot take over an account.

## Assumptions users bring

- An org policy toggle "require 2FA" like GitHub; the CLI device flow inherits browser MFA.

## Journey

1. User enrols TOTP at `/settings` (QR shown) and a passkey.
2. `hikyo login` → browser `/login/cli` asks for the second factor.
3. A CLI sensitive action asks for an authenticator code, or opens `/reauth/cli` when a passkey is required.
4. User loses phone and uses a recovery code (full recovery journey in US-ORG-07).
5. With factor enrolment required, a new user signs in and is confined to enrolment until a factor is added.

## Hands-on result (2026-12-12)

- AC1: WORKS.
- AC2: WORKS.
- AC3: WORKS.
- AC4: NOT-TESTED (no virtual authenticator run)
- AC5: NOT-TESTED (no reauth prompt triggered within the fresh window)
- AC6: WORKS.
