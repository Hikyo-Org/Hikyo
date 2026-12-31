---
id: US-SEC-04
title: "Contain a suspected compromise of an account or project"
persona: "security reviewer / org admin"
priority: P1
status: draft
surfaces: [web, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "`incident open` ends nothing and lists every item; `resume` is refused, spending nothing, if the items changed since the listing."
    mode: todo
  - id: AC2
    text: "A contained account's sessions and tokens are refused at the next request."
    mode: todo
  - id: AC3
    text: "Emergency access is time-boxed, notifies other admins and appears in audit."
    mode: todo
  - id: AC4
    text: "A session without multi-factor sign-in gets the same answer as for a missing incident; the UI and docs tell the user to step up first."
    mode: todo
  - id: AC5
    text: "A deleted org or project mid-flight does not keep leases or adapter targets running (#1714)."
    mode: todo
  - id: AC7
    text: "While an account, organisation or project incident is open, new grants, access rules, credentials and some settings in its area need an incident responder; `resume` stops, spending nothing, and `close` leaves the incident open, when a new credential, invitation or lease of a kind the incident lists appeared; a trusted responder's replacement machine credential stops only `close`."
    mode: todo
  - id: AC6
    text: "Where safe automatic repair is impossible, Hikyo refuses and prints steps."
    mode: todo
---
As an org admin who suspects a leak, I want to contain the affected account, project or adapter, get emergency access if the normal approver is away, and work through a list of what still needs rotating so that I contain the incident in minutes.

## Assumptions users bring

- A "revoke all sessions/tokens" button; break-glass account; rotation runbook.

## Journey

1. With a multi-factor session, open the organisation's Incidents page or `hikyo incident open --scope account --account <principal>` and review the listed items (nothing is ended yet, and new access is held).
2. `hikyo incident resume <id> --yes`, confirm with TOTP; items run once.
3. `hikyo access request emergency --env production --capability C --reason R`.
4. Rotate the secrets the incident items list; `hikyo incident attest` items handled outside Hikyo.
5. `hikyo incident release` the account once it has a fresh credential; `hikyo incident close`.
6. For an instance-wide event, `hikyo admin revoke-sessions --confirm` on the server host.
7. Review the incident in the audit trail.

## Clash notes

- None with peers. Note: the glossary's org **cut off** is a hosted-service design; it has no self-hosted surface here and is not tested.

## Hands-on result (2026-12-12)

- AC1: PARTIAL: account containment lists the items and `resume` runs them. Project containment snapshots the listed items only: a credential minted after `open` kept fetching production secrets after `resume`.
- AC2: WORKS: the contained account's session stayed valid until `resume --yes` plus TOTP, then `whoami` answered 401 and sign-in was refused.
- AC3: NOT-TESTED.
- AC4: WORKS (UI text and docs). CONFUSING for authority: `incident open --scope account --account <erin>` answers `not found` with an MFA session because Erin is in two organisations and needs instance-scope `credential-reset`.
- AC5: NOT-TESTED.
- AC6: CONFUSING: out_of_scope items show only a reason code; no item lists the secrets to rotate, and `delivered_plaintext` is out_of_scope with no key list.
