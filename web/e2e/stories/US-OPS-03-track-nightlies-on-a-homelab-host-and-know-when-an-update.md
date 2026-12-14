---
id: US-OPS-03
title: "Track nightlies on a homelab host and know when an update exists"
persona: "instance operator (dogfooding)"
priority: P1
status: draft
surfaces: [cli, install, web]
targets: [dev]
criteria:
  - id: AC1
    text: "A nightly is published for each green main/dev commit within a stated window, or the channel page explains why not."
    mode: known-gap
    issue: 1813
  - id: AC2
    text: "Instance operators see the update notice; other members do not; after dismissal a persistent indicator remains until the update is applied."
    mode: todo
  - id: AC3
    text: "Switching from `1.1.0-nightly` to stable `1.1.0` either works or is refused with a clear explanation."
    mode: todo
  - id: AC4
    text: "The web UI either offers the upgrade to instance admins only, or says upgrades are CLI-only and shows the command for this installation: `sudo hikyo upgrade` for a supported native systemd install, the documented manual upgrade procedure for a Compose install."
    mode: known-gap
    issue: 1814
  - id: AC5
    text: "During the upgrade lock the UI shows a maintenance notice instead of generic errors."
    mode: todo
---
As an operator running a nightly in a production-like homelab, I want to switch channel, be told when an update exists, and see a maintenance notice while it applies so that I can run nightlies without fear.

## Assumptions users bring

- A nightly channel means a fresh build per green main commit; the UI tells admins about updates; the UI can trigger the upgrade.

## Journey

1. `hikyo update channel nightly`.
2. Web UI shows an update notice to instance operators; after dismissal an indicator stays on the profile icon.
3. `hikyo update check`.
4. Upgrade by the procedure for this installation: `sudo hikyo upgrade` on a supported native systemd nightly (phases as in US-OPS-02); on a Compose nightly, the documented manual upgrade procedure.
5. Open the UI during the upgrade lock and see a maintenance notice.
6. `hikyo update channel stable` when the nightly matches a stable release.

## Clash notes

- The owner asked for a web update button, but remote apply in `hikyo updater` / `POST /instance/update` is hard-disabled (`ErrRemoteApplyDisabled`). **Decision: (a)** test that the UI states CLI-only and shows the command, until the owner reopens remote apply; this is an open owner decision, not a story assertion.

## Hands-on result (2026-12-12)

- AC1: BROKEN: Last nightly `v1.1.0-nightly.20261208.144`; main merged 7 PRs on 2026-12-09/10. `nightly-release` runs 12-09..12-12 all `failure`: `promotion-health: Require a recent successful promotion run` fails every run, and on 12-12 `publish` was skipped after `apple-acceptance (arm64)` was cancelled (run 49000884920). 12-07/12-08 also show `failure` but published. No page or channel tells users why nothing new appears. (gap: #1813)
- AC2: NOT-TESTED: Source build has update checks off (`update-status` returns `available:false`, `current_version:"dev"`). Code: toast `FleetUpdateNotice` and `ProfileUpdateBadge` (`web/src/routes/Shell.tsx:1091-1135`); `update-status` requires `instance-config` + second factor (api comment, apigen.gen.go:10347).
- AC3: NOT-TESTED: Not runnable; docs explain the rule (upgrades.mdx:140-141).
- AC4: MISSING: Toast text is `Hikyo X is available on the <channel> channel.` with a `View release` link (`Shell.tsx:1104-1113`). `update-status.apply_error`: `Remote apply is disabled ... Use the manual signed-bundle upgrade procedure at https://hikyo.app/docs/upgrades/.` Neither shows the installation-specific upgrade command (`sudo hikyo upgrade` for native systemd, the manual procedure for Compose). (gap: #1814)
- AC5: NOT-TESTED: Needs a running upgrade. Code exists: `web/src/app/RuntimeMaintenanceBoundary.tsx` ("Hikyo is upgrading", per-phase text).
