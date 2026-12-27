---
id: US-OPS-02
title: "Upgrade a stable instance to the next stable release with one command"
persona: "instance operator"
priority: P0
status: draft
surfaces: [cli, install]
targets: [dev]
criteria:
  - id: AC1
    text: "From every stable release there is a mechanically verified route to the next stable release (#1422)."
    mode: known-gap
    issue: 1422
  - id: AC2
    text: "On a single Linux systemd host, `sudo hikyo upgrade` takes a stable install to the next stable release on SQLite and on PostgreSQL."
    mode: known-gap
    issue: 1422
  - id: AC3
    text: "On Compose, Kubernetes or any unsupported combination, the command refuses with a named message pointing to the exact procedure for that install type."
    mode: todo
  - id: AC4
    text: "Server upgrade output names the current phase and progress at default verbosity, with more detail at `-v`/`-vv`."
    mode: todo
  - id: AC5
    text: "The server upgrader downloads only the artifact for the host platform, checks free disk space first and cleans up its working files."
    mode: todo
  - id: AC6
    text: "After success, the installed-release mark records the new version."
    mode: todo
  - id: AC7
    text: "A failed migration keeps the service stopped and rolls nothing back by itself. `hikyo migrate` and server start print the repeat and the way back to the previous release from the pre-upgrade database copy; `sudo hikyo upgrade` and unattended containers name the backup they kept and where to ask for help."
    mode: manual
    reason: "covered by Go tests of both messages; no real systemd host was used"
  - id: AC8
    text: "Upgrading across an unsupported major gap is refused and names the intermediate version."
    mode: manual
    reason: "unit and fixture level: no major gap exists between published releases"
---
As an operator on a stable release, I want `hikyo upgrade` (or my package manager) to take me to the next stable release safely, with a backup taken first and exact recovery steps if a migration fails, so that upgrading is as boring as `apt upgrade`.

## Assumptions users bring

- Every release can upgrade from the previous one; skipping versions lands on the latest viable one; package managers handle it.

## Journey

1. `hikyo update check` shows the available stable release and release notes grouped by type.
2. `sudo hikyo upgrade` (or `--target VERSION`).
3. See progress per phase: verify signature, backup, migrate, restart; more detail with `-v`/`-vv`.
4. Check `/api/v1/meta` for the new version.
5. On failure, the upgrade stops and says how to recover; on the manual route the previous release comes back from the database copy made before the upgrade.
6. For a skipped major, see the required intermediate version.
7. On a Compose or Kubernetes install, run the same command and see where to go instead.

## Clash notes

- Users expect one-command upgrades everywhere; docs limit one-command upgrade to nightly + single systemd host + SQLite (upgrades.mdx:120-122). **Decision: (b) for single-host systemd installs on stable, SQLite and PostgreSQL** (the owner asked for exactly this, and for mechanical release edges); **(a) for Compose and Kubernetes**: a named refusal plus the GitOps/manual path (US-OPS-06). Implies product work on #1422 and the stable/PostgreSQL routes.
- Scope: this story is the server upgrade, which has no stable or PostgreSQL route yet (#1422). The CLI self-update works today and is US-OPS-10.

## Hands-on result (2026-12-12)

- AC1: BROKEN: v1.1.0 `upgrade-compatibility.json` (profile `stable/v1`) declares only `{"genesis":"fresh/v1"}` and `{"genesis":"legacy/v1"}` sources for sqlite and postgres; no `release` source edge from 1.0.0. The latest nightly declares edges only from the previous eight nightlies, none from v1.1.0 or v1.0.0. Files:, `meta100/`, `metaN/`. Matches open #1422 (release:blocker).
- AC2: MISSING: Not runnable on macOS; source read. `selectAutomaticRelease` always selects the newest nightly whatever the host's channel and `--target` only accepts a prerelease (`internal/app/automatic_release.go:26-53`, error `automatic upgrade requires an immutable signed nightly`). `internal/hostupgrade/host.go:236-237` refuses anything but SQLite. Docs admit it (upgrades.mdx:296-301), but README.md:168 and `hikyo --help` advertise `sudo hikyo upgrade [--target VERSION]` as "verified in-place upgrade on a Linux systemd host" with no nightly/SQLite caveat (CONFUSING on top). (gap: #1422)
- AC3: NOT-TESTED: Needs a Linux host. Source: the PostgreSQL refusal text is `automatic systemd upgrade currently supports a local SQLite installation only`; it names no procedure.
- AC4: CONFUSING (source only): the server path prints `1/5 ...` phases. The CLI self-update half of this criterion moved to US-OPS-10.
- AC5: NOT-TESTED: the server path is not runnable on macOS, and the docs say signed inventories still include every platform (upgrades.mdx:124-127). The CLI half moved to US-OPS-10, where it works.
- AC6: MISSING: Docs state `sudo hikyo upgrade writes no such file` (upgrades.mdx:294-297); #1667 open. Fixed since by #1867 (closes #1667); not re-tested here, so the criterion is back to todo.
- AC7: MISSING (DECISION): By design the command leaves the service stopped and requires operator recovery (upgrades.mdx:62-64). (gap: #1814)
- AC8: NOT-TESTED: No major gap exists between published releases.
