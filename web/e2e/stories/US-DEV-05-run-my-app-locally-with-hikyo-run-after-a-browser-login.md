---
id: US-DEV-05
title: "Run my app locally with `hikyo run` after a browser login"
persona: "app developer"
priority: P0
status: active
surfaces: [cli, web]
targets: [dev]
criteria:
  - id: AC1
    text: "After login, a `.hikyo.json` and one `dev session`, `hikyo run -- cmd` in that directory injects config and the secrets the developer may read, with no plaintext written to disk."
    mode: auto
  - id: AC2
    text: "`run` without a developer credential refuses and names `hikyo dev session` (and the `--use-human-session` exception) as the next step."
    mode: auto
  - id: AC3
    text: "When no target resolves, the refusal mentions `.hikyo.json` as an option."
    mode: auto
  - id: AC4
    text: "If a secret value is withheld because the developer holds a personal value for it, `run` says which keys were withheld and why, instead of starting the app with them missing."
    mode: auto
  - id: AC5
    text: "A second repo bound to another project uses its own `.hikyo.json` without flags."
    mode: auto
  - id: AC6
    text: "A developer session that has expired, or that the server ended after a change to the developer's access, gives a message naming the command to renew."
    mode: auto
  - id: AC7
    text: "A user who signs in only through an identity provider is told to add a passkey or authenticator under Settings > Security before minting."
    mode: manual
    reason: "needs an external identity provider (OIDC) and an IdP-only account, which the story instance does not have"
---
As a developer, I want to `hikyo login`, bind my repo directory to a project and environment once, and then `hikyo run -- npm start` so that secrets are injected without ever touching disk.

## Assumptions users bring

- My login is enough to run; a setup command writes the directory binding (`doppler.yaml`, `.infisical.json`); secrets are injected by default.
- `.hikyo.json` pins the organisation, project and environment by name, as the docs write it (names resolve since #1776;
  the developer-session renewal hint covers name-pinned directories since #1938). The executable story pins by name.

## Journey

1. `hikyo login https://hikyo.example` (browser `/login/cli`).
2. Commit a `.hikyo.json` naming instance reference, org, project and env (no CLI command writes it).
3. `hikyo dev session --env development` (terminal, reauthentication).
4. `hikyo run -- npm start`.
5. Check that secrets arrived, not only config.
6. `hikyo run --allow-override LOG_LEVEL -- npm start` with a local `.env` override.
7. In a second repo with its own `.hikyo.json`, run without flags.
8. Without a dev session, try `hikyo run --use-human-session -- npm start`.

## Clash notes

- Users expect human login alone to be enough for `run` and a setup command that writes the binding. The binding exists (`.hikyo.json`, walked up from the working directory), and human login is deliberately gated (`--use-human-session`, TTY, confirmation). **Decision: (a)** test that the refusals name the path. A `hikyo init` that writes `.hikyo.json` is an optional small product change, not asserted.

## Hands-on result (2026-12-12)

- AC1: WORKS (with IDs): `run -- env` had STRIPE_SECRET_KEY, JWT_PRIVATE_KEY etc. With the documented name-based pin: `developer credential organisation must be an immutable org ID`.
- AC2: BROKEN: `hikyo run accepts only a machine credential (--token-file or HIKYO_TOKEN); pass --use-human-session …`. (gap: #1781)
- AC3: WORKS: `no org resolved. Looked at, in order: --org, HIKYO_ORG, the .hikyo.json pin file, and the named context`.
- AC4: NOT-TESTED: Needs a member without reveal. Personal-value refusal (US-DEV-06) does name keys.
- AC5: WORKS: a second checkout with its own `.hikyo.json` bound to project `billing` ran without flags.
- AC6: BROKEN: After a grant change silently invalidated the credential: `run` → `hikyo: authentication required`; `dev session list` still shows it; minting refuses until you revoke. (gap: #1780)
- AC7: NOT-TESTED: No IdP in `--dev`.
