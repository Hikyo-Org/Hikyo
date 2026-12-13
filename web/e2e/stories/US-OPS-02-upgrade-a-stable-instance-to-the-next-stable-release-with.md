---
id: US-OPS-02
title: "Upgrade a stable instance to the next stable release with one command"
persona: "instance operator"
priority: P0
status: draft
surfaces: [cli, install]
criteria:
  - id: AC1
    text: "From every stable release there is a mechanically verified route to the next stable release (#1422)."
    check: known-gap
    issue: 1422
  - id: AC2
    text: "On a single Linux systemd host, `sudo hikyo upgrade` takes a stable install to the next stable release on SQLite and on PostgreSQL."
    check: known-gap
    issue: 1422
  - id: AC3
    text: "On Compose, Kubernetes or any unsupported combination, the command refuses with a named message pointing to the exact procedure for that install type."
    check: todo
  - id: AC4
    text: "Upgrade output names the current phase and progress at default verbosity, with more detail at `-v`/`-vv`."
    check: todo
  - id: AC5
    text: "The upgrader downloads only the artifact for the host platform, checks free disk space first and cleans up its working files."
    check: todo
  - id: AC6
    text: "After success, the installed-release mark records the new version (#1667)."
    check: known-gap
    issue: 1667
  - id: AC7
    text: "A failed migration stops with the exact recovery steps and the previous binary restorable; data intact."
    check: known-gap
    issue: 1814
  - id: AC8
    text: "Upgrading across an unsupported major gap is refused and names the intermediate version."
    check: manual
    reason: "unit and fixture level: no major gap exists between published releases"
---
As an operator on a stable release, I want `hikyo upgrade` (or my package manager) to take me to the next stable release safely, with an automatic backup and rollback, so that upgrading is as boring as `apt upgrade`.

## Assumptions users bring

- Every release can upgrade from the previous one; skipping versions lands on the latest viable one; package managers handle it.

## Journey

1. `hikyo update check` shows the available stable release and release notes grouped by type.
2. `sudo hikyo upgrade` (or `--target VERSION`).
3. See progress per phase: verify signature, backup, migrate, restart; more detail with `-v`/`-vv`.
4. Check `/api/v1/meta` for the new version.
5. On failure, the instance rolls back to the previous binary and data.
6. For a skipped major, see the required intermediate version.
7. On a Compose or Kubernetes install, run the same command and see where to go instead.

## Clash notes

- Users expect one-command upgrades everywhere; docs limit one-command upgrade to nightly + single systemd host + SQLite (upgrades.mdx:120-122). **Decision: (b) for single-host systemd installs on stable, SQLite and PostgreSQL** (the owner asked for exactly this, and for mechanical release edges); **(a) for Compose and Kubernetes**: a named refusal plus the GitOps/manual path (US-OPS-06). Implies product work on #1422 and the stable/PostgreSQL routes.
- Scope: the CLI self-update works today; the server upgrade has no stable or PostgreSQL route yet (#1422).

## Hands-on result (2026-12-12)

- AC1: BROKEN (gap: #1422)
- AC2: MISSING (gap: #1422)
- AC3: NOT-TESTED
- AC4: WORKS (CLI path) / CONFUSING (minor)
- AC5: WORKS (CLI path) / NOT-TESTED (server)
- AC6: MISSING (gap: #1667)
- AC7: MISSING (DECISION) (gap: #1814)
- AC8: NOT-TESTED
