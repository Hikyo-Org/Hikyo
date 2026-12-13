---
id: US-ORG-01
title: "Invite a teammate by email and have them productive in one sitting"
persona: "org admin"
priority: P0
status: active
surfaces: [web, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "The email-invitation dialog says up front that it reaches only an account that already signed up with a verified email."
    mode: auto
  - id: AC2
    text: "Without mail configured, an email invitation is refused saying mail is not set up and naming Invite instead, and Members, Invite offers a copyable one-time setup authority (not a link) with the establish page and the CLI command."
    mode: auto
  - id: AC3
    text: "Self-registration stays closed by default on self-hosted instances; invitations still work."
    mode: auto
  - id: AC4
    text: "The members page shows display names and roles, never raw IDs, and the permission banner matches the admin's real rights."
    mode: auto
  - id: AC5
    text: "An expired or revoked invitation shows a clear message."
    mode: known-gap
    issue: 1829
  - id: AC6
    text: "An invitee who follows the hand-over (establish a password, enrol a second factor) lands in the organisation with the invited role."
    mode: auto
  - id: AC7
    text: "With mail configured, an email invitation is delivered to the account it names."
    mode: manual
    reason: "needs real SMTP delivery and an account with a verified email; the stories instance has no mail sink and the mail settings need a TLS-trusted server"
---
As an org admin, I want to invite a colleague by email with a role, have them accept with Google or a password, and land in our project with the right access so that onboarding takes minutes.

## Assumptions users bring

- Email invitation works out of the box; roles like Admin/Developer/Viewer; invitee picks sign-in method.

## Journey

1. Configure mail (`/instance/mail`, test send).
2. Open the organisation's Members page and invite with role Developer (a setup authority to hand over), or point the colleague at open registration.
3. The invitee follows the hand-over (the setup authority at `/establish`, or the signup mail).
4. Signs in with Google (if configured) or sets a password, enrols MFA.
5. Lands in the project matrix with Developer access.
6. Admin sees the new member by name.

## Clash notes

- Email invitations reach only existing verified accounts today; the journey uses Members, Invite (setup authority) or open registration, pending the widening in #1238.

## Hands-on result (2026-12-12)

- AC1: CONFUSING: the email invite dialog says it invites a person who already has an account here. A new address gets a `202` and a pending row but no mail is sent, so an admin coming from Doppler or Infisical will think the colleague was invited.
- AC2: WORKS (source + story; not exercised live)
- AC3: WORKS.
- AC4: WORKS.
- AC5: CONFUSING: a revoked invitation opened by the right account says `This invitation is not valid for this account or has expired`, never revoked or replaced, so the invitee blames their account.

## Activation notes (2026-12-13)

- AC1 and AC2 were reworded to what the product does: with no mail server, an email invitation is refused in words that say so and name Invite, and Members, Invite hands over a copyable one-time authority (a string, not a link).
- AC6 adds the journey itself (establish a password, pass the enrolment gate, land in the organisation with the invited role). AC7 keeps email delivery as manual: it needs a TLS SMTP server the stories instance does not have, and an account with a verified email.
- AC5 opens the accept page with a token the server never issued. The server answers every unusable token alike (uniform refusal), so the page shows the same sentence a revoked token would. The gap flips when the copy names revoked and replaced invitations (#1829).
