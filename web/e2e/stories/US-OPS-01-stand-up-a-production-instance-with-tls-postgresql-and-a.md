---
id: US-OPS-01
title: "Stand up a production instance with TLS, PostgreSQL and a reverse proxy"
persona: "instance operator"
priority: P0
status: active
surfaces: [install, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "PostgreSQL 17 or older gets a named refusal stating the 18+ minimum before any migration runs."
    mode: auto
  - id: AC2
    text: "An IP-address origin is refused with a message saying a hostname is required and why (WebAuthn)."
    mode: auto
  - id: AC3
    text: "Client IPs in the audit trail are the real client addresses when the proxy is in the trusted CIDRs, and the proxy address when it is not."
    mode: known-gap
    issue: 1787
  - id: AC4
    text: "A missing root key or TLS pair fails startup with a named error, never a silent fallback."
    mode: auto
  - id: AC5
    text: "README and self-hosting docs agree on the PostgreSQL floor."
    mode: auto
  - id: AC6
    text: "The README production command works, or names every boot input (release bundle, operator key, installation state)."
    mode: auto
---
As an operator, I want to run Hikyo in production on PostgreSQL behind my existing reverse proxy with a real hostname so that it fits my infrastructure like any other self-hosted service.

## Assumptions users bring

- Any supported PostgreSQL (15/16/17) works; TLS can terminate at the proxy; an IP origin is fine for an internal service.
- Test the missing TLS pair only after the bundle inputs are present.

## Journey

1. Provision PostgreSQL and set `HIKYO_DB` to its DSN.
2. Set `HIKYO_EXTERNAL_ORIGIN` to the HTTPS hostname and configure trusted proxy CIDRs.
3. Provide the TLS pair (or proxy termination) and the root key file.
4. `hikyo migrate`, then `hikyo server` (systemd unit from `install/systemd`).
5. `hikyo admin create` and sign in through the proxy.
6. Check `/healthz`, `/readyz` on the operational listener.

## Hands-on result (2026-12-12)

- AC1: WORKS.
- AC2: WORKS: an IP origin is refused with the WebAuthn reason. CONFUSING: in a container the refusal is wrapped as `unattended upgrade failed` on a fresh install. (The message now reads `unattended startup failed`.)
- AC3: NOT-TESTED (inconclusive): the audit kept the proxy IP after the trusted CIDRs were narrowed, and the environment change was possibly ignored silently.
- AC4: Root key WORKS; TLS NOT-TESTED (earlier gate)
- AC5: MISSING. (gap: #1809)
- AC6: BROKEN: the README production command is refused with `HIKYO_UPGRADE_BUNDLE must name the authenticated offline release bundle`, and the README names none of the boot inputs (release bundle, operator key, installation state). (gap: #1809)

## Executable result (2026-12-16)

- AC3: the inconclusive hands-on result has a source-level cause. Creating the first administrator adopts the
  configuration (`admin config status` then reports `managed: true`); from then on boot uses the managed node values
  (`internal/app/app.go`, `cfg = effective`) and only `HIKYO_TLS_PROFILE` gets a warning when the environment differs. A
  restart with `HIKYO_TRUSTED_PROXY_CIDRS` narrowed in the environment therefore keeps the adopted CIDRs and says nothing,
  which is #1787 (open, names this criterion). The spec reproduces that restart on its own `server --dev` and fails until
  the boot names the superseded variable; the audit-address check is added before this criterion becomes `auto`.
