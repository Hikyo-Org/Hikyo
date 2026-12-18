---
id: US-OPS-04
title: "Back up, restore into a fresh host, and prove it with a drill"
persona: "instance operator"
priority: P0
status: active
surfaces: [cli]
targets: [dev]
criteria:
  - id: AC1
    text: "A restore on a new host with only the backup file, the backup identity and documented key material brings back all orgs, values and audit."
    mode: known-gap
    issue: 1791
  - id: AC2
    text: "The docs state every custody item a fresh host needs (root key, backup identity, operator pin, installation state) and what is lost without each."
    mode: known-gap
    issue: 1791
  - id: AC3
    text: "A schedule exists (the in-process scheduler) and `doctor` reports its health."
    mode: auto
  - id: AC4
    text: "Restoring into a non-empty target is refused with a named error."
    mode: auto
  - id: AC5
    text: "A drill reports pass/fail with the backup timestamp, without touching production data."
    mode: auto
  - id: AC6
    text: "A corrupted or wrong-key backup fails with a named error, not partial data."
    mode: auto
  - id: AC7
    text: "Restored scheduled rotations come back held and `rotation list` says so."
    mode: manual
    reason: "creating a scheduled rotation needs a dynamic provider reachable over verify-full TLS, which the suite cannot host; also blocked on #1791 (a restored host does not serve)"
  - id: AC8
    text: "`escrow verify` either passes or names the fix; its warning does not persist after a passing verify."
    mode: auto
---
As an operator, I want scheduled encrypted backups and a restore that works on a brand-new host so that losing a disk, or one key, does not lose every secret.

## Assumptions users bring

- A backup is one file I can copy offsite; restore is one command; I can restore after losing the original server entirely.

## Journey

1. `hikyo backup keygen --output-file PATH`, store the age identity offline.
2. Schedule exports in-process: `HIKYO_BACKUP_RECIPIENTS=R` and `HIKYO_BACKUP_DIR` (on a managed install, the directory goes in `HIKYO_NODE_OVERRIDES`), optionally `HIKYO_BACKUP_INTERVAL`. `hikyo backup export --out DIR --recipient R` takes a manual export; it reads neither variable.
3. `hikyo restore drill --from ARCHIVE --identity-file PATH --root-key-file FILE --principal ID --project ORG/PROJECT -o json` against the latest backup, into an empty scratch target of the instance's own engine: `--target-sqlite SCRATCH.db` for SQLite, `--target-postgres-dsn-file FILE` for PostgreSQL (a PostgreSQL archive refuses a SQLite target as an engine mismatch).
4. `hikyo escrow verify --root-key-file FILE --assert-separate-custody`.
5. On a new host: install, `hikyo restore run --from ARCHIVE --identity-file PATH` into an empty target.
6. `hikyo restore reconcile --principal ID` for identities; `hikyo restore status`.
7. Sign in and read a secret.

## Hands-on result (2026-12-12)

- AC1: BROKEN: (1) Fresh host R with its own dev custody: `restore --dev run` printed `publishing data and invalidating previous credentials`, then failed `hikyo restore: backup release trust differs from installation` (rc=1) with the data already written to `hik_b` (155 tables). The trust check runs after publish (`internal/app/backup.go:500-521`, check in `backup_admission.go:43`). (2) After copying P's custody and root key into R: restore rc=0, reconcile OK, then `hikyo server` refuses: `boot: refusing to serve: invalid closed upgrade artifact` (generic decoder error, `internal/backupreceipt/artifacts.go:256`). Booting needs `backup upgrade-export` + `upgrade-drill` with an operator attestation key and `HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY` (`upgrade-export` refused: `HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY must name the separately pinned operator public key`). backup-and-restore.mdx steps 4-5 only say "Use the original root key when starting the restored server". Values never became readable on R. (gap: #1791)
- AC2: BROKEN: "Custody separation" names root key + backup identity only. The later section says "keep the current external installation state and operator pin" (backup-and-restore.mdx:494-503), which a lost host no longer has; no list of that material or what happens without it. (gap: #1791)
- AC3: WORKS: In-process schedule `HIKYO_BACKUP_INTERVAL/RPO/RETAIN_*` (backup-and-restore.mdx:176-190), keys present in the managed config project. Doctor remedy is misleading, see.
- AC4: WORKS: Second drill into the used DB: `restore target is not an empty datastore: PostgreSQL restore requires an empty schema: upgrade: stale or changed operation` (odd trailing clause; the failed drill JSON also says `"rto_met":true`).
- AC5: BROKEN (minor): Drill passed in 5.8 s (`ok:true, values_readable:true, credential:true, rto_met:true`). But `-o json` writes the report to stderr; stdout is empty, so `> report.json` captures nothing (`internal/app/backup.go:810` passes `stderr` to `printDrillReport`). No explicit backup timestamp field (only the archive filename). (gap: #1792)
- AC6: WORKS: Flipped byte and truncated: `container failed to authenticate: ... corrupted or tampered with`; wrong identity: `identity did not match any of the recipients`. No target file created.
- AC7: NOT-TESTED: No rotations configured; doctor's rotation line mentions `held by a restore (release with hikyo rotation release-hold)`.
- AC8: WORKS: `escrow --dev verify --root-key-file <copy> --assert-separate-custody` passed; doctor `root-escrow` flipped from warn to ok; UI banner gone. Without `--dev`: `no datastore configured: set HIKYO_DB ... or pass --dev`.

## Executable result (2026-12-16)

The spec drives the real CLI. AC3 and AC8 run on the story's own `server --dev` (SQLite) with the in-process schedule
(`HIKYO_BACKUP_RECIPIENTS`, `HIKYO_BACKUP_DIR`) and a first administrator made the quick-start way (`admin create`,
socket login, authenticator, step-up), so its scheduler, escrow and doctor state belong to no other story. The restore
criteria use an export of the suite instance (PostgreSQL) restored into empty scratch databases that the suite's
PostgreSQL container makes with its own `psql` (`HIKYO_STORIES_POSTGRES_CONTAINER`); without it they are
`assumption-unmet`, and with a container that cannot answer `psql` they are `blocked`. The damaged-archive restores target throwaway SQLite paths, since they are refused before the engine
is checked. Each scratch database is recorded with the container and DSN host:port that made it; an interrupted run's
databases are dropped only on that same server, else kept on record, and never hold up the checks that need none.

- AC3: the scheduler's startup export is in `HIKYO_BACKUP_DIR` and `doctor -o json` reports `backup-rpo` ok
  (`newest export is ... old (RPO ...)`); nothing exports manually on that host, so the check is not vacuous. The archive
  is published before the scheduler records the success, so doctor is read once `backup-rpo` carries that date.
- AC4: a second `restore run` into the restored database: `restore target is not an empty datastore`. When the first
  copied-custody restore fails, AC4 and AC5's used-target drill say so; the other criteria keep their observations.
- AC5: fixed since the hands-on pass (#1865): `-o json` writes the report to stdout with `backup_created_at`; a drill into a used target reports `ok:false`, `failed_step:"preflight"`, `rto_met:false`; the live project is unchanged.
- AC6: as in the hands-on pass, and no SQLite target is created.
- AC8: refusals name the fix (`escrow root must be a separate custody file`, `root key does not match this datastore`); a passing verify turns doctor's `root-escrow` from warn to ok.
- AC1: the full journey is written: restore on a fresh host, boot, `restore reconcile` and `admin reset-credential` for
  the owner (a restore makes every restored authenticator inert), then read the organisation, the project's values and
  the project's first audit event (by id, captured before the export) through the API. The owner is granted
  `audit-read` on the org before the export, so the restored host has it too. It stops at the first step today: `backup release trust differs from installation` (gap: #1791).
- AC7: manual. `rotation create` needs a dynamic provider that the server probes over verify-full TLS, which the suite
  cannot host; and a host with copies of the custody and root key restores (rc 0) but `hikyo server` then refuses
  `invalid closed upgrade artifact` (#1791), so `rotation list` cannot be asked there.
