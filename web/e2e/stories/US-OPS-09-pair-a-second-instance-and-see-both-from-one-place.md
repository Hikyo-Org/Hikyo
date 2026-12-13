---
id: US-OPS-09
title: "Pair a second instance and see both from one place"
persona: "instance operator"
priority: P2
status: draft
surfaces: [cli, web]
criteria:
  - id: AC1
    text: "Every step names which artifact to paste where; a wrong artifact is refused with the one expected."
    check: todo
  - id: AC2
    text: "Pairing needs no remote-access request over the API."
    check: todo
  - id: AC3
    text: "The remotes list shows whether each remote is paired (#1681)."
    check: known-gap
    issue: 1681
  - id: AC4
    text: "Update notices for remotes the user administers appear in the UI."
    check: todo
---
As someone who runs two instances (say home and a client), I want to pair them with a short out-of-band code and see each one's status and updates so that I do not juggle separate logins blind.

## Assumptions users bring

- Paste one code and it connects.
- The serving instance has an HTTPS origin set at first boot, and the viewer holds the `instance-directory` grant.

## Journey

1. On instance A, `hikyo remote-pairing prepare` (or `/instance/remotes`) and share the request out of band.
2. On instance B, an admin creates an invite bound to it (`hikyo remote-invite create --label A`).
3. On A, `hikyo remote-pairing accept B --request-file ... --invite-file ...`.
4. `hikyo remote list` and `/instance/remotes` show B as paired.
5. B has an update available; A's admin sees it.

## Hands-on result (2026-12-12)

- AC1: CONFUSING
- AC2: WORKS
- AC3: MISSING (gap: #1681)
- AC4: NOT-TESTED
