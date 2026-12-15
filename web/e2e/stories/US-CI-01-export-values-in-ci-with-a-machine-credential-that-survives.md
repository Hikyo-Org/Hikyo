---
id: US-CI-01
title: "Export values in CI with a machine credential that survives cert renewals"
persona: "CI pipeline"
priority: P0
status: active
surfaces: [cli]
targets: [dev]
criteria:
  - id: AC1
    text: "With `system-ca` trust, a routine certificate renewal does not break the job."
    mode: manual
    reason: "needs a TLS listener: the story instance serves plain http on loopback, and system-ca trust is the operating system store a test cannot change; the pq-ca re-key was proven by hand (see Hands-on result) and the chain-verification path by `TestTLSConfigSystemCAKeepsChainVerification`"
  - id: AC2
    text: "With SPKI pinning, a re-key fails closed with a message naming how to re-establish trust; it never auto-accepts."
    mode: manual
    reason: "needs a TLS listener the story instance lacks (plain http on loopback), so a certificate cannot be re-keyed under a running CLI; proven by hand (see Hands-on result)"
  - id: AC3
    text: "The CLI says the machine credential was rejected (invalid, expired or revoked) and how to mint a new one."
    mode: known-gap
    issue: 1780
  - id: AC4
    text: "There is no flag that silently skips TLS verification; insecure mode needs an explicit, loud opt-in."
    mode: auto
  - id: AC5
    text: "Secret values are not echoed in CI logs by the CLI."
    mode: auto
  - id: AC6
    text: "Exporting secrets with a credential lacking machine-reveal names the missing setting instead of writing empty values."
    mode: auto
  - id: AC7
    text: "On a fresh runner, `HIKYO_TRUST_BUNDLE` provisions trust for data commands without a TTY, as the trust-store error says."
    mode: known-gap
    issue: 1822
  - id: AC8
    text: "A secret omitted silently is reported by the CLI."
    mode: known-gap
    issue: 1781
  - id: AC9
    text: "A renewed certificate is picked up without manual steps."
    mode: manual
    reason: "needs a TLS listener to renew a certificate under a running server; the story instance serves plain http on loopback"
---
As a CI pipeline, I want to authenticate non-interactively, trust the server's TLS through renewals, and export values for my target environment so that deploys do not break when the proxy re-keys.

## Assumptions users bring

- `HIKYO_TOKEN` env var plus server URL is all; system CA works; values masked in logs; there is an official GitHub Action.

## Journey

1. Create a read-only service account for staging (`hikyo sa create`, `sa credential`, or `/machine-access`).
2. Store the token and trust bundle (`system-ca` or SPKI pin) as CI secrets.
3. In the job: `HIKYO_TOKEN=... hikyo values export --env staging`.
4. Deploy with the exported values.
5. Server certificate rotates; rerun.
6. Token expires; rerun.
7. No surface found for an official GitHub/Forgejo Action.

## Hands-on result (2026-12-12)

- AC1: WORKS for `pq-ca` (hands-on re-key through the proxy). `system-ca` NOT-TESTED hands-on (would need a CA in the macOS keychain); by source it is plain Go chain+hostname verification, no pin: `internal/clienttrust/clienttrust.go:226-229`.
- AC2: WORKS (exit 6, message names interception vs re-key and recommends `system-ca`). Minor CONFUSING: "re-establish the instance deliberately" names no command and no bundle field.
- AC3: BROKEN vs AC: revoked, expired and garbage tokens all print `hikyo: authentication required` (exit 3). (gap: #1780)
- AC4: WORKS: no bypass flag or env exists (`--insecure` → "flag provided but not defined").
- AC5: WORKS: `--reveal` refuses stdout without `--output-file`/`--dangerously-print`; `-vvv` output contains neither token nor canary values.
- AC6: CONFUSING: with `--reveal` it refuses and names "reveal grants and project machine-reveal settings" (good). Without `--reveal` (the Doppler-style default) secrets are silently omitted, exit 0, `count: 2`, no note.
- AC7: BROKEN: `context create --tls-mode … </dev/null` prints the secret-disclosure triad (`--output-file`/`--dangerously-print`) twice plus `open /dev/tty: device not configured`. The trust-store error tells CI to provision with `--trust-file` or `HIKYO_TRUST_BUNDLE`, but data verbs ignore both; only `context create --trust-file` imports a bundle. (gap: #1822)
- AC8: BROKEN: `values export` without `--reveal` requests `projection=config-only` and silently drops the secret keys: exit 0, `count: 2`, and no note that keys were omitted. (gap: #1781)
- AC9: not exercised in the hunt
