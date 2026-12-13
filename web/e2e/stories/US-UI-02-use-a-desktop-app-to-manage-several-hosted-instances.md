---
id: US-UI-02
title: "Use a desktop app to manage several hosted instances"
persona: "operator / developer on macOS, Windows or Linux"
priority: P2
status: draft
surfaces: [desktop]
targets: [dev]
criteria:
  - id: AC1
    text: "The app is downloadable from a documented channel and signed/notarized."
    mode: todo
  - id: AC2
    text: "The app connects to a released server that advertises `desktop-app/1`."
    mode: todo
  - id: AC3
    text: "The active instance is always visible."
    mode: todo
  - id: AC4
    text: "On Windows/Linux, the download page says the app is macOS-only for now."
    mode: todo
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

- AC1: MISSING (known): desktop-app.mdx: "Download location: not published yet"; verification steps documented. Known #1215.
- AC2: CONFUSING: Needs `desktop-app/1` in `/api/v1/meta`. Docs call #1458 "planned … not released yet"; #1458 is merged and this `dev` server advertises `desktop-app/1`. No released version confirmed (gh release list has no desktop entry).
- AC3: WORKS by source, runtime NOT-TESTED: One window per connection titled `"Hikyo: "+name` (desktop/internal/shell/manager.go:223); connections list in store.go:56. Several instances are supported by design.
- AC4: CONFUSING: Stated only at the end of desktop-app.mdx ("Windows and Linux are not supported"); installation.mdx:20 table row does not say macOS-only.
