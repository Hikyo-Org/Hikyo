---
id: US-OPS-03
title: "Track nightlies on a homelab host and know when an update exists"
persona: "instance operator (dogfooding)"
priority: P1
status: draft
surfaces: [cli, install, web]
criteria:
  - id: AC1
    text: "A nightly is published for each green main/dev commit within a stated window, or the channel page explains why not."
    check: known-gap
    issue: 1813
  - id: AC2
    text: "Instance operators see the update notice; other members do not; after dismissal a persistent indicator remains until the update is applied."
    check: todo
  - id: AC3
    text: "Switching from `1.1.0-nightly` to stable `1.1.0` either works or is refused with a clear explanation."
    check: todo
  - id: AC4
    text: "The web UI either offers the upgrade to instance admins only, or says upgrades are CLI-only and shows the exact command."
    check: known-gap
    issue: 1814
  - id: AC5
    text: "During the upgrade lock the UI shows a maintenance notice instead of generic errors."
    check: todo
---
As an operator running a nightly in a production-like homelab, I want to switch channel, be told when an update exists, and see a maintenance notice while it applies so that I can run nightlies without fear.

## Assumptions users bring

- A nightly channel means a fresh build per green main commit; the UI tells admins about updates; the UI can trigger the upgrade.

## Journey

1. `hikyo update channel nightly`.
2. Web UI shows an update notice to instance operators; after dismissal an indicator stays on the profile icon.
3. `hikyo update check`.
4. `sudo hikyo upgrade` (phases as in US-OPS-02).
5. Open the UI during the upgrade lock and see a maintenance notice.
6. `hikyo update channel stable` when the nightly matches a stable release.

## Clash notes

- The owner asked for a web update button, but remote apply in `hikyo updater` / `POST /instance/update` is hard-disabled (`ErrRemoteApplyDisabled`). **Decision: (a)** test that the UI states CLI-only and shows the command, until the owner reopens remote apply; this is an open owner decision, not a story assertion.

## Hands-on result (2026-12-12)

- AC1: BROKEN (gap: #1813)
- AC2: NOT-TESTED
- AC3: NOT-TESTED
- AC4: MISSING (gap: #1814)
- AC5: NOT-TESTED
