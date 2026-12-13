---
id: US-UI-02
title: "Use a desktop app to manage several hosted instances"
persona: "operator / developer on macOS, Windows or Linux"
priority: P2
status: draft
surfaces: [desktop]
criteria:
  - id: AC1
    text: "The app is downloadable from a documented channel and signed/notarized."
    check: todo
  - id: AC2
    text: "The app connects to a released server that advertises `desktop-app/1`."
    check: todo
  - id: AC3
    text: "The active instance is always visible."
    check: todo
  - id: AC4
    text: "On Windows/Linux, the download page says the app is macOS-only for now."
    check: todo
---
As someone with two Hikyo instances, I want a desktop app that connects to both without installing a server locally so that I can switch between them like accounts.

## Assumptions users bring

- A downloadable signed app; keychain-stored sessions; works on Windows and Linux too.

## Journey

1. Download the `.dmg` from releases.
2. Add instance A and B by origin.
3. Sign in to each (passkey via system browser).
4. Switch instances; see which one is active.
5. Quit and reopen; sessions persist.

## Hands-on result (2026-12-12)

- AC1: MISSING (known)
- AC2: CONFUSING
- AC3: WORKS by source, runtime NOT-TESTED
- AC4: CONFUSING
