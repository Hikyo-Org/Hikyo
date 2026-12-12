---
id: US-CLI-01
title: Sign in to the CLI by approving in the browser
persona: app developer
priority: P0
status: active
surfaces: [cli, web, api]
criteria:
  - id: AC1
    text: "`hikyo login <origin> --device --trust-file F` prints a one-time code to approve in the browser."
    check: auto
  - id: AC2
    text: Approving that code in the developer's own browser, at the CLI approval page, completes the login.
    check: auto
  - id: AC3
    text: "`hikyo whoami -o json` then shows the developer as the signed-in principal."
    check: auto
  - id: AC4
    text: "After `hikyo logout`, the server refuses the session the CLI held."
    check: auto
---
As an app developer, I want to sign in to the CLI by approving a short code in my browser,
so that my terminal acts as me without my password or second factor ever touching it.

## Context

The developer is an enrolled account (password and authenticator) in an organisation. The
CLI trusts the instance through a provisioned trust bundle, which also covers a loopback
`http` origin through the server's local CLI socket. `hikyo login` needs a controlling
terminal by design, so the test gives the CLI a pseudo-terminal (see `cli.ts`).
