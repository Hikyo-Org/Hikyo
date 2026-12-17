---
id: US-EVAL-02
title: "Install a released build and reach a signed-in UI in ten minutes"
persona: "evaluator / first-time self-hoster"
priority: P0
status: active
surfaces: [install, cli, web]
targets: [dev]
criteria:
  - id: AC1
    text: "Install and verify with `install.sh` or Homebrew plus documented cosign or verifier commands; no source build."
    mode: manual
    reason: "needs a disposable run of a documented install path (install.sh downloads about 900 MB) and its Cosign or verifier check; the suite checks only that installation.mdx documents them (install-docs.test.ts)"
  - id: AC2
    text: "Startup output names the URL to open and the next command to run."
    mode: known-gap
    issue: 1811
  - id: AC3
    text: "The first-admin step is discoverable from the startup output or the login page; a user who skips it gets a message telling them how to create the first admin, not a bare login form."
    mode: known-gap
    issue: 1811
  - id: AC4
    text: "The released binary serves the web UI (built with `-tags ui`); if a build lacks the UI, `/` says so instead of 404."
    mode: known-gap
    issue: 1907
  - id: AC5
    text: "Opening the URL by IP (`http://127.0.0.1:8080`) still allows sign-in, or explains that passkeys need `localhost`."
    mode: auto
  - id: AC6
    text: "Homebrew install works from the documented tap."
    mode: manual
    reason: "installs into the host's Homebrew prefix; a person checks it per release"
---
As a self-hoster trying Hikyo on my laptop or a spare VM, I want to install a signed release with one command or package and sign in to the web UI so that I can evaluate it without installing Go, Node and pnpm.

## Assumptions users bring

- `brew install`, `curl | sh` or `docker run` gets a working server; the first admin is created by a setup screen in the browser (Infisical, Vaultwarden); the release binary includes the UI.

## Journey

1. Install with the curl installer (`install/install.sh`), `brew install`, a `.deb`, or `docker run ghcr.io/hikyo-org/hikyo`.
2. Start `hikyo server --dev` (loopback) and see a clear startup message: what started, URL, where data lives.
3. Create the first admin with `hikyo admin --dev create`, then `hikyo account establish-credential` or browser `/establish`.
4. Open `http://localhost:8080/login` and sign in.
5. Enrol TOTP or a passkey at `/settings`.
6. Land on `/` and get pointed to creating a first project.

## Hands-on result (2026-12-12)

- AC1: BROKEN. (gap: #1809)
- AC2: MISSING. (gap: #1811)
- AC3: MISSING. (gap: #1811)
- AC4: WORKS.
- AC5: WORKS for password+TOTP; CONFUSING for passkey and the CLI device flow.
- AC6: NOT-TESTED (install writes to `/opt/homebrew`); cask content verified.

## Executable result (2026-12-16)

- AC1: manual: the suite does not run the 900 MB install, so documentation alone cannot pass it. A unit test
  (`install-docs.test.ts`) guards the documentation half: `installation.mdx` names `install.sh` with its prerequisites
  (curl, jq, cosign) and download size, a Cosign command with the release workflow's signer identity and the standalone
  verifier binaries, and no unpublished `hikyo@nightly` cask, which is what #1809 found missing for this criterion.
  #1809 stays open for its other parts (README production inputs, PostgreSQL floor, chart notes).
- AC2: the startup output names the URL (setup) but not `hikyo admin --dev create` (gap: #1811).
- AC3: the login page renders (setup) without a pointer to the first-admin step (gap: #1811).
- AC4: the released image serves the web UI (setup); a build without `-tags ui` answers a bare 404 at `/` (gap: #1907).
- AC5: password and authenticator sign-in at `http://127.0.0.1:<port>` stays on the IP address.
