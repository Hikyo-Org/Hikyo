---
id: US-ORG-07
title: "Get back in after losing my second factor, without opening a takeover path"
persona: "member / org admin / instance operator"
priority: P1
status: draft
surfaces: [web, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "A recovery code works once, is audited and prompts regeneration."
    mode: todo
  - id: AC2
    text: "Admin reset needs the admin's own step-up, issues a display-once authority and ends the target's sessions."
    mode: todo
  - id: AC3
    text: "Host reset needs host access and is audited."
    mode: todo
  - id: AC4
    text: "There is no email-only recovery that bypasses the second factor."
    mode: todo
---
As a user who lost my phone, I want a recovery path that gets me back in, and as an admin I want to help a locked-out colleague, so that nobody is locked out and nobody can abuse recovery.

## Assumptions users bring

- "Forgot 2FA" email link.

## Journey

1. Sign in with a recovery code from `/login`.
2. Regenerate recovery codes and enrol a new factor.
3. A colleague with no codes asks an org admin, who runs `hikyo account reset-credential <principal>`.
4. The only instance admin is locked out; on the server host, `hikyo admin reset-credential --principal ID`.

## Hands-on result (2026-12-12)

- AC1: WORKS (username accounts) / BROKEN (email accounts)
- AC2: WORKS after granting `credential-reset`; CONFUSING before.
- AC3: WORKS.
- AC4: WORKS.
