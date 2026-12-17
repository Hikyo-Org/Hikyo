---
id: US-CLI-01
title: Sign in to the CLI by approving in the browser
persona: app developer
priority: P0
status: active
surfaces: [cli, web, api]
targets: [dev]
criteria:
  - id: AC1
    text: "`hikyo login <origin> --device --trust-file F` prints a one-time code to approve in the browser."
    mode: auto
  - id: AC2
    text: Approving that code in the developer's own browser, at the CLI approval page, completes the login.
    mode: auto
  - id: AC3
    text: "`hikyo whoami -o json` then shows the developer as the signed-in principal."
    mode: auto
  - id: AC4
    text: "After `hikyo logout`, the server refuses the session the CLI held."
    mode: auto
  - id: AC5
    text: "Errors after sign-in name the next step (step-up, re-login)."
    mode: manual
    reason: "needs a human session whose instance authority is withheld pending step-up (a two-hour-old TOTP verification); every session the harness can create has just verified a factor, so the step-up hint of #1780 cannot be reproduced here"
---
As an app developer, I want to sign in to the CLI by approving a short code in my browser,
so that my terminal acts as me without my password or second factor ever touching it.

## Context

The developer is an enrolled account (password and authenticator) in an organisation. The
CLI trusts the instance through a provisioned trust bundle, which also covers a loopback
`http` origin through the server's local CLI socket. `hikyo login` needs a controlling
terminal by design, so the test gives the CLI a pseudo-terminal (see `cli.ts`).

## Hands-on result (2026-12-12)

- AC1: WORKS: trust ceremony, then "On another device, visit …/login/cli?device=1 Enter code: J5XMS3CA". Without TTY: clean refusal, exit 4.
- AC2: WORKS through the real web UI: code entry → "Authorize sign-in" page naming client, instance, purpose, code → "Sign-in approved"; CLI prints `logged in … as Dev Admin`. Approval from a password-only browser session is refused with a clear `cli_login_factor_required` message.
- AC3: CONFUSING: table shows `PRINCIPAL usr_01a26… human cli local-password password,totp`; no display name or username; name only in `-o json`.
- AC4: WORKS: the stored bearer answered 200 before and 401 after `hikyo logout`, over TCP and the CLI socket.
- AC5: BROKEN: right after device login `hikyo org list` answers `hikyo: not permitted` with no hint that `hikyo account factor step-up` is needed. After `org create`, every verb answers `authentication required` with no hint that the grant change ended the session. After logout, the printed `hikyo login <url> --local --as <user>` fails on a remote instance with TOTP. (gap: #1780)
