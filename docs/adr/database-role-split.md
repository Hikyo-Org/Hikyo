# Database role split: the server does not own its schema (ADR, proposed 2026-12-22)

> **Status: Proposed. No owner decision yet, and no product code in this change.**
> It asks the owner for [four decisions](#decisions-for-the-owner). It edits no locked
> ADR; the text it proposes for them is under
> [proposed amendments](#proposed-amendments-to-locked-adrs).

## Problem

Hikyo has one PostgreSQL credential, `HIKYO_DB`. It owns every table and the running
server uses it. If a hosted server is compromised, or has an SQL injection, the attacker
can drop constraints, disable triggers, change the schema and rewrite the audit trail
of every customer. Today only a CI check on our query files stops audit rows from being
changed, and that check does nothing against someone who sends their own SQL.

A server that connects as a role with fewer rights cannot do those things.

## What the split does not stop

A compromised server can still:

- read every row, and change or delete every ordinary row, including members, grants
  and credentials;
- add false audit rows, because it must be able to insert;
- prune audit rows that are older than the minimum age in [decision 2](#2-how-does-audit-pruning-delete-rows);
- block the service, for example by locking a table.

So the [audit-model ADR](./audit-model.md) is still right that "a datastore writer is
operator-equivalent", for everything except audit history and the schema. Audit rows also stay readable and changeable for the
owner role, a superuser and anyone with the disk. The tamper detection in the
[hosted GA spec](../spec/hosted-ga.md) (BD1 to BD16) is still needed.

## What the server needs beyond reading and writing rows

Checked by reading the source and by running it, see [evidence](#evidence).

| Statement | Where | Works with the proposed rights? |
| --- | --- | --- |
| Migrations at boot or with `hikyo migrate` | `internal/store/upgrade/migrate.go` | No |
| First boot after a migration: key check, new key hierarchy, phase `healthy` | `internal/upgradegate/gate.go`, `execute` | No, it writes the control tables |
| **Every** boot: rewrite of the release trust state, even when unchanged | `Session.RefreshTrust` | **No. This alone stops a non-owner server today** |
| Every transaction: `SELECT ... FOR SHARE` on `upgrade_control` | `Admission.GuardPostgres` | Yes, with UPDATE on the one column `singleton` |
| Commit order of audit rows: a deferred trigger runs `UPDATE` as the caller | migrations `00011`, `00088` | No, unless the caller may UPDATE audit rows |
| Pre-upgrade backup fence and its release, operator key rotation | `backup_fence.go`, `operator_rotation.go` in `internal/store/upgrade` | No, they write the control tables |
| Audit pruning, two `DELETE` queries | `audit_retention.sql` | No, unless the caller may DELETE audit rows |
| Ordinary backup export: `COPY ... TO`, `pg_sequences` | `internal/store/backup.go` | Yes, SELECT is enough |
| Restore: `LOCK TABLE`, `TRUNCATE`, `DISABLE TRIGGER`, `setval`, `COPY ... FROM` | `internal/store/backup.go` | No |
| Rollback and scratch reset: drop and recreate everything in `public` | `rollback.go`, `scratch_reset.go` in `internal/store/upgrade` | No. The rollback preflight refuses before anything changes |
| Advisory locks, `set_config`, durability and version probes, `pg_control_system()` | `lock.go`, `store.go` | Yes |

There are no unlogged tables and no extensions. Deleting an organisation does not touch
audit rows: the "org-deletion cascade" that the audit ADR allows was never built.

## Decisions for the owner

### 1. How are the two credentials configured?

- **A. One credential per process (recommended).** The server gets `HIKYO_DB` with the
  runtime login. A one-time migration job gets `HIKYO_DB` with the owner login. One new
  setting that is not secret, `HIKYO_DB_RUNTIME_ROLE`, names the runtime role and turns
  the split on. The server never holds the owner credential. *What it costs:* the
  migration job also needs the root key, which a locked ADR forbids today
  ([amendment](#proposed-amendments-to-locked-adrs)), and unattended upgrades and
  automatic security maintenance do not work with the split.
- **B. Both credentials in the server.** Simpler to deploy, and migrations at boot keep
  working. It helps against SQL injection only: an attacker who controls the process
  reads both.
- **C. One login that switches with `SET ROLE`.** No new secret, but injected SQL can
  switch back. It protects against mistakes, not against an attacker.
- **D. No split.** Keep relying on the CI check and the planned tamper detection.

### 2. How does audit pruning delete rows?

- **A. A database function with a minimum age (recommended).** The server may call the
  function but may not delete. The function never deletes anything newer than a minimum
  age, which only the owner role can change. Hosted sets 90 days, the shortest retention it
  promises. With the split on, every operator must choose a value
  (`HIKYO_AUDIT_MIN_RETENTION_DAYS`, a second new setting): at 1 day, a compromised
  server can still erase everything older than a day. *What remains on hosted:* security
  events are kept for 365 days, but the server decides which events count as security
  events, so a compromised server could delete them from day 90.
- **B. A separate pruning job with the owner credential.** The server can delete
  nothing. It costs one more scheduled job per instance, and the owner credential is
  then in use every day instead of only during upgrades.
- **C. Give the server DELETE on audit tables.** No new code, but a compromised server
  can erase the whole trail.

### 3. Who applies the rights?

- **A. `hikyo migrate` (recommended).** After the migrations, in the same locked session,
  it applies the grants from one list in the code. The boot check and the existing
  credential check (`verifyPostgresRuntimePrivileges`) read the same list. Today that check
  accepts a role that [cannot start the server](#a-defect-this-work-found). It first takes away what the
  role had, so rights added by hand do not survive. The operator creates the roles; Hikyo
  refuses if they are missing, because creating them would need `CREATEROLE`.
- **B. A documented SQL script the operator runs after each upgrade.** Less code. One
  forgotten run stops the server after an upgrade that adds a table.

Not offered: `ALTER DEFAULT PRIVILEGES`. A future table that should be restricted, such
as the planned audit order table, would silently get full rights.

### 4. Is it required for hosted general availability?

- **A. Required for hosted, optional for self-hosters (recommended).** It is cheapest
  before the rolling-upgrade work package (W2 in the [hosted GA spec](../spec/hosted-ga.md)),
  which has to know which commands hold the owner credential. Self-hosters who choose the
  split give up unattended upgrades and automatic security maintenance.
- **B. Optional everywhere.** It can then slip behind GA, and hosted starts with one
  all-powerful credential.

## Design, if the recommendations are accepted

### Roles

| Role | Rights |
| --- | --- |
| `hikyo_owner` (login) | Owns the database, the schema and every object |
| `hikyo_runtime` (no login) | Holds the grants below. Owns nothing |
| Runtime logins, for example `hikyo_runtime_a` | Members of `hikyo_runtime`. Two can overlap, so a password changes without an outage |

The names are examples; `HIKYO_DB_RUNTIME_ROLE` accepts any.

| Command | Credential |
| --- | --- |
| `hikyo server`, `hikyo admin`, `hikyo escrow verify`, ordinary backup export, restore drill (its scratch database needs an owner) | Runtime |
| `hikyo migrate`, restore, rollback, backup for an upgrade, operator key rotation | Owner |

With the setting present, only `hikyo migrate` applies migrations; `--auto-migrate` is off
everywhere else. The server refuses to start unless its login has every right it needs and
none from a fixed list it must never have: superuser, `BYPASSRLS`, `CREATEROLE`, `CREATE`,
temporary objects, ownership of a Hikyo object, membership of the owner, `UPDATE`, `DELETE`
or `TRUNCATE` on audit events, any write to the minimum age or to the upgrade tables beyond
`upgrade_control.singleton`, and EXECUTE on the audit trigger functions. Other differences are allowed, so that two releases
can run side by side. The check catches a wrong configuration. It does not stop an attacker,
who would skip it; the database does that.

### Rights of `hikyo_runtime`

| Object | Rights |
| --- | --- |
| Ordinary tables | SELECT, INSERT, UPDATE, DELETE |
| `audit_tenant_events`, `audit_instance_events` | SELECT, INSERT |
| `audit_retention_policy` | Ordinary rights. The minimum age holds even if the server changes the policy |
| Audit minimum age (new table) | SELECT |
| `upgrade_control` | SELECT, and UPDATE on the column `singleton` only |
| `upgrade_pending`, `upgrade_nonces`, `goose_db_version` | SELECT |
| Sequences | SELECT, USAGE (`goose_db_version_id_seq`: SELECT) |
| Pruning functions | EXECUTE, taken away from `PUBLIC` |
| Audit trigger functions | None. EXECUTE is taken away from `PUBLIC`; triggers still run |
| Temporary objects | None. Taken away from `PUBLIC` on the database |
| Anything else (TRUNCATE, REFERENCES, TRIGGER, MAINTAIN, CREATE) | None |

An unknown new table gets the ordinary rights. A test fails when a table whose name starts
with `audit_` or `upgrade_` is missing from the list, so restricted tables need a choice.

### Database changes

One PostgreSQL migration. It makes the two commit-order trigger functions
`SECURITY DEFINER` with a fixed `search_path`, and adds the pruning functions and the
minimum-age table. The same migration takes EXECUTE on these functions away from `PUBLIC`.
That matters: without it, the server's role could attach a trigger function to a temporary
table of its own and run its own code as the owner. A review found this and the
[evidence](#evidence) confirms it.

It must be a migration, because the signed schema digest covers function
definitions. Grants and owners are not in the digest, by design.

The pruning function limits the cutoff to the minimum age instead of failing, so clock
differences do not stop pruning. The server refuses a retention policy shorter than the
minimum. `hikyo migrate` writes the minimum from `HIKYO_AUDIT_MIN_RETENTION_DAYS` on every
run, because a restore brings back the archive's older value. Without the split it writes 1
day, which is today's lowest allowed policy.

A cheaper route for the triggers was rejected: granting UPDATE on only the column
`commit_seq`. Export pages select on that column, so a compromised server could set it to
NULL and hide a row from every export.

SQLite has no roles and keeps the CI check. Its schema does not change.

### Upgrades

1. The migration job runs with the server's own configuration, root key and upgrade state
   volume, and the same user ID. Only the database credential differs. With
   `HIKYO_DB_RUNTIME_ROLE` set, `hikyo migrate` goes on to `healthy` instead of stopping at
   `schema-applied`, and then applies the grants. Every server holds the owner
   credential and the root key today, so this is not a new exposure, and the job is short and has no listener. The alternative,
   a database function that lets the server mark an upgrade healthy, was rejected: it copies
   the upgrade state machine into SQL and lets a compromised server change it.
2. Servers start with `--auto-migrate=false` and the runtime credential. They write nothing
   to the control tables. If their release bundle carries newer trust data than the
   database, they refuse and say to run `hikyo migrate`. The job sets a lock timeout, because
   a server can hold a row lock on `upgrade_control` and block it.

**Rolling upgrades ([hosted-service ADR](./hosted-service.md), decision 9).** The job runs the expand step under the
migration lock while old servers keep serving. Raising the Sealed minimum release, finalize
and abort also write control state, so W2 must make them commands that run with the owner
credential, not something a server does. While two releases share the database, the role has
every right that either one needs. A right that the new release drops is taken away at
finalize, so an abort still works. All grants change in one transaction.

**A hostile release (MV14 in the hosted GA spec).** Its own migration job held the owner credential. Changing only
the runtime credential is enough if that job never ran; otherwise change both, and compare
the schema and functions with a clean release.

**Restore and rollback** recreate the tables, which drops the grants. Run `hikyo migrate`
afterwards. Until then the server refuses to start, so a missed step is visible and safe.

**Unattended upgrades** migrate and roll back inside the server, and automatic security
maintenance needs unattended upgrades. Neither can be combined with the split. Configuration refuses the pair.

### Self-hosters

With one DSN and no new setting, nothing changes: migrations at boot, unattended upgrades and
pruning keep working. The server is then still the owner.

To switch, keep the current role as the owner, create the runtime role and login, run
`hikyo migrate` with the owner DSN and both new settings, and give the server the new DSN and
the same settings. No tables change owner. If the current role does not own the database
itself, a database administrator must first take temporary objects away from `PUBLIC`.
To undo it, remove both settings, restore the old DSN and run `hikyo migrate` again.

### Row-level security

Row-level security does not apply to a table's owner, so it needs this split to protect
anything. The split does not turn on row-level security or `FORCE`. The trigger and pruning
functions run as the owner and are therefore exempt from policies without `FORCE`. A
self-hoster with one DSN would get no protection from policies without `FORCE`. The
[tenant-isolation ADR](./tenant-isolation.md) rejected row-level security and says when to
look at it again; that is a separate decision.

## Evidence

PostgreSQL 18 in disposable local databases, source at `bf95c9843`. Changes for the test were kept
out of this branch.

**The unchanged server cannot run as a non-owner.** With exactly the grants that
`verifyPostgresRuntimePrivileges` accepts, boot ends with
`permission denied for table upgrade_pending`.

**With one change it can.** After skipping the trust write when nothing changed, the same
server booted as `hikyo_runtime` and `/readyz` returned 200. Audit rows were written with their
commit order. The only denied statement was the pruning `DELETE`. This boot used the column
grant on `commit_seq`, because changing the trigger functions by hand was refused:
`candidate schema differs from signed target`.

**With the proposed audit rights:**

| As `hikyo_runtime` | Result |
| --- | --- |
| Insert an audit row, trigger unchanged | Fails at COMMIT: `permission denied` |
| Insert an audit row, trigger `SECURITY DEFINER` | Works, also with a temporary table of the same name in the way |
| Run own code as the owner through a trigger function, a temporary table and a custom cast | **Worked** with EXECUTE left on `PUBLIC`. Refused after taking it away, and refused separately without temporary objects |
| `UPDATE`, `DELETE`, `TRUNCATE` on audit tables | Refused |
| Disable triggers, drop a constraint or table, create a table, replace a trigger function | Refused |
| `session_replication_role`, `setval`, writes to the control tables and migration history | Refused |
| Prune with a 90 and 365 day cutoff | Works |
| Prune with cutoff "now" | Deletes only rows older than the minimum age |
| Lower the minimum age, or call the pruning function without the right | Refused |
| Prune security rows of 100 days old by calling them access events | **Works.** This is the remainder named in decision 2 |
| `LOCK TABLE orgs IN ACCESS EXCLUSIVE MODE` | **Works.** Blocking the service stays possible |

**Owner-only steps fail safely as `hikyo_runtime`:** migrating an empty database, the first boot
after a migration, the rollback preflight and the scratch reset were all refused.

**Normal traffic works.** The PostgreSQL store conformance tests ran with every server connection
logged in as `hikyo_runtime`: 115 subtests passed and 3 failed. One failure is a test that itself
creates a table, which was refused as intended. The other two come from the test patch, which did
not handle a connection pool option. No other statement was denied. The conformance tests do not
cover pruning or the HTTP API.

**Not tested:** the full isolation suite as the runtime role, a connection pooler, a managed PostgreSQL service, CloudNativePG, the cost of a
`SECURITY DEFINER` trigger per audit row, and a rolling upgrade, which does not exist yet.

### A defect this work found

A managed configuration rollout can switch the server to another database credential. Its check
accepts a role that has only SELECT on `upgrade_pending`, but the server then cannot start with
that role. It affects availability only, and only operators who point a rollout at a restricted
role. Stage 2 fixes it by skipping the unchanged trust write.

## Proposed amendments to locked ADRs

These take effect only through the procedure in
[GOVERNANCE.md](../../GOVERNANCE.md#amendment-procedure).

**[threat-model.md](./threat-model.md), "Operator-equivalent (documented)".** Add:

> On PostgreSQL an operator can run the server with a role that does not own the schema
> ([database role split](./database-role-split.md)). An attacker with that role still rewrites
> identities and authorization state and is still treated as operator-equivalent, but cannot
> change the schema or existing audit records, except by pruning beyond the owner-set minimum
> age. Hosted production requires the split.

**[audit-model.md](./audit-model.md), "The application layer holds INSERT and SELECT only".** Add:

> On PostgreSQL the retention deletion query is a database function, content-pinned like the
> query it replaces. With the [database role split](./database-role-split.md) the server's role
> has only INSERT and SELECT on both tables, so the database enforces this invariant too. The
> function never deletes a row newer than a minimum age that only the owner role can change; it
> limits a newer cutoff to that age.

**[hosted-service.md](./hosted-service.md), decision 9.** Add:

> The expand step, finalize, abort and every other write to the upgrade control state run as
> commands with the schema owner's credential. No serving node holds that credential.

**[system-architecture.md](./system-architecture.md), "`hikyo migrate`" and "Keyring lifecycle
by mode".** Add to both:

> With `HIKYO_DB_RUNTIME_ROLE` set, `hikyo migrate` also reads the root key, completes the
> health check that otherwise happens at the first server boot, and applies the runtime role's
> grants. It opens no listener. Without the setting it still loads no keyring.

Originating tickets to reopen: [#8](https://github.com/Hikyo-Org/Hikyo/issues/8) (threat model),
[#22](https://github.com/Hikyo-Org/Hikyo/issues/22) (architecture),
[#24](https://github.com/Hikyo-Org/Hikyo/issues/24) (audit model). For the hosted-service ADR the
owner waived reopening tickets on 2026-11-04. This proposal has no issue of its own yet.

## Stage 2, after the decision

1. One list of rights, used by the grants, the boot check and `verifyPostgresRuntimePrivileges`.
2. `RefreshTrust` skips an unchanged write; `HIKYO_DB_RUNTIME_ROLE`; `hikyo migrate` to `healthy`.
3. The migration, taking the next free number, the minimum-age setting, and the pruning queries
   that call the functions. Restore must accept the seeded minimum-age row.
4. Chart: a migration job with its own Secret, and the runtime role setting.
5. Tests: the runtime role is refused DDL, the trigger attack above, and audit UPDATE, DELETE
   and TRUNCATE; an audited write
   and pruning work; the server refuses an owner login when the setting is present; the
   PostgreSQL isolation suite runs as the runtime role.
6. Docs: `configuration.mdx`, `cloud-deployment.mdx` (which asks for "a dedicated database role"
   without saying what it needs), `upgrades.mdx` and the restore pages.

## Review record

Two independent reviews by `claude-opus-5-6` in fresh contexts on 2026-12-22, one on Standards and
one on Spec, returned 8 findings each. The most serious was the trigger attack described under
[database changes](#database-changes). All 16 were fixed. A second round, limited to those changes,
returned 5 more, all fixed and not reviewed again. Cross-provider review has **not run** and is not
recorded as clean. The owner has not decided yet.
