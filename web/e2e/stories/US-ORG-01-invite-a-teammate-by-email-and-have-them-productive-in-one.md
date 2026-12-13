---
id: US-ORG-01
title: "Invite a teammate by email and have them productive in one sitting"
persona: "org admin"
priority: P0
status: draft
surfaces: [web, cli]
criteria:
  - id: AC1
    text: "An invitation can be sent to any email without that account having verified email first, or the refusal explains the prerequisite."
    check: todo
  - id: AC2
    text: "Without mail configured, the UI offers a copyable invite link and says mail is not set up."
    check: todo
  - id: AC3
    text: "Self-registration stays closed by default on self-hosted instances; invitations still work."
    check: todo
  - id: AC4
    text: "The members page shows display names and roles, never raw IDs, and the permission banner matches the admin's real rights."
    check: todo
  - id: AC5
    text: "An expired or revoked invitation shows a clear message."
    check: todo
---
As an org admin, I want to invite a colleague by email with a role, have them accept with Google or a password, and land in our project with the right access so that onboarding takes minutes.

## Assumptions users bring

- Email invitation works out of the box; roles like Admin/Developer/Viewer; invitee picks sign-in method.

## Journey

1. Configure mail (`/instance/mail`, test send).
2. `/orgs/acme/members` → invite by email with role Developer.
3. Invitee opens the link at `/invitations/accept`.
4. Signs in with Google (if configured) or sets a password, enrols MFA.
5. Lands in the project matrix with Developer access.
6. Admin sees the new member by name.

## Clash notes

- Email invitations reach only existing verified accounts today; the journey uses Members, Invite (setup authority) or open registration, pending the widening in #1238.

## Hands-on result (2026-12-12)

- AC1: CONFUSING
- AC2: WORKS (source + story; not exercised live)
- AC3: WORKS
- AC4: WORKS
- AC5: CONFUSING
