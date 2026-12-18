---
id: US-OPS-10
title: "Update the hikyo command-line tool to the latest release"
persona: "developer or operator using the CLI"
priority: P2
status: draft
surfaces: [cli]
targets: [dev]
criteria:
  - id: AC1
    text: "`hikyo update check` shows the installed version, the latest version for the channel and a link to the release."
    mode: todo
  - id: AC2
    text: "`hikyo upgrade` on a workstation verifies the signed release and updates the binary in place."
    mode: todo
  - id: AC3
    text: "The update downloads only the artifact for the host platform and leaves no working files behind."
    mode: todo
  - id: AC4
    text: "At `-vv` the update prints each phase and the artifact sizes that the docs promise."
    mode: todo
---
As someone who runs the hikyo CLI on a workstation, I want one command to move it to the latest verified release, so that my client does not fall behind the server.

## Assumptions users bring

- The CLI updates itself like other developer tools, and the update is verified.

## Journey

1. `hikyo update check` shows the installed and the latest version.
2. `hikyo upgrade` downloads the artifact for this platform, verifies it and replaces the binary.
3. `hikyo --version` shows the new version.

## Clash notes

- Split out of US-OPS-02, which is the server upgrade. This path works today; the criteria stay `todo` until a spec pins them.

## Hands-on result (2026-12-12)

- AC1: CONFUSING: `update check` prints only Installed, Latest, Channel and a release URL, with no release notes grouped by type.
- AC2: WORKS: `hikyo upgrade` on macOS from a downloaded 1.0.0 printed `Hikyo 1.1.0 is verified and updated in place` in 35 s.
- AC3: WORKS: the state directory held 712 KB afterwards, with no leftovers.
- AC4: CONFUSING: `-vv` printed phases and HTTP lines but no artifact sizes, which upgrades.mdx promises for `-vv`.
