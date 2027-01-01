# Database role split: the server need not own its schema (ADR, decided 2026-12-22)

> **Status: decided by the owner on 2026-12-22; operative when the pull request that adds it
> merges.** The [decisions](#decisions) list what was offered and chosen. The locked ADRs change
> only through the [proposed amendments](#proposed-amendments-to-locked-adrs).

## Problem

Hikyo has one PostgreSQL credential, `HIKYO_DB`. It owns every table and the running server uses
it. On a hosted instance many customers share one database, so an SQL injection could drop
constraints, disable triggers, change the schema and rewrite every customer's audit trail. Today
only a CI check on our query files keeps audit rows unchanged, and that check does nothing against
someone who sends their own SQL.

## Decisions

| Question | Chosen | Also offered |
| --- | --- | --- |
| Where are the two credentials? | **Both in the server** | One credential per process; no split |
| How does audit pruning delete rows? | **A database function with minimum ages** | A separate owner job; DELETE for the server |
| Who applies the rights? | **Hikyo, after its migrations** | A script the operator runs |
| Required for hosted general availability? | **Yes for hosted, optional for self-hosters** | Optional everywhere |

**What "both in the server" means.** It protects against SQL injection: injected SQL runs with the
restricted role. It does **not** protect against an attacker who controls the server process, because
that process can read both credentials. The recommendation was one credential per process, which
covers that case too. The owner chose the simpler deployment: migrations at boot, unattended
upgrades, automatic security maintenance and rollback keep working, and `hikyo migrate` still needs
no root key. Moving to one credential per process later needs no database change.

## What stays possible with injected SQL

- Reading every row, and changing or deleting every ordinary row, including members, grants and
  credentials.
- Adding false audit rows, because the server must be able to insert.
- Pruning audit rows older than the minimum ages.
- Adding a protocol floor of 2 or 3 for a webhook origin that never had such a delivery. With an older
  protocol for that origin, the next start and every change of the managed owner or node settings then fail.
  The owner repairs it by deleting that row from `encrypted_webhook_protocol_floors`.
- Blocking the service, for example by locking a table or changing the login's own password. The login can
  also create a large object, and the release check then refuses every start ("candidate schema differs from
  signed target"). A superuser or the login itself removes it with `lo_unlink`.

So the [audit-model ADR](./audit-model.md) is still right that "a datastore writer is
operator-equivalent", for everything except audit history and the schema. The tamper detection in the
[hosted GA spec](../spec/hosted-ga.md) (BD1 to BD16) is still needed.

## Design

### Configuration

`HIKYO_DB` keeps its meaning: the role that owns the schema. The new optional `HIKYO_DB_RUNTIME`
names a second login to the same database. When it is set:

1. The server connects as the owner for the release checks and migrations, as today.
2. Still as the owner, and under the migration lock, it gives the second login exactly the rights
   below and writes the minimum audit ages. `hikyo migrate` does the same.
3. It opens its connection pool as the second login. Requests and background jobs use only that pool.

The operator creates the login with `CREATE ROLE ... LOGIN PASSWORD ...` and nothing else. Without
`HIKYO_DB_RUNTIME`, nothing changes for a self-hoster.

Hikyo refuses to start when the second login is the owner or reaches another database, is a superuser,
has `BYPASSRLS`, `CREATEROLE` or `REPLICATION`, may set `session_replication_role`, owns tables or
other objects in the database, or is a member of any
other role. The same goes for a login that still has CREATE on the `public` schema, or CREATE or TEMPORARY on
the database, after Hikyo revoked them, and for tables outside the `public` schema. A member could switch to that role with `SET ROLE`. A DSN that itself switches role is refused
too. `HIKYO_DB` must have the owner's rights, or it could not take any away. Rights added by hand in the
`public` schema are removed at every start. The owner cannot remove rights there that another role granted, so Hikyo
refuses to start while the second login or `PUBLIC` has any.

### Rights of the server's role

| Object | Rights |
| --- | --- |
| Ordinary tables | SELECT, INSERT, UPDATE, DELETE |
| `audit_tenant_events`, `audit_instance_events` | SELECT, INSERT |
| `encrypted_webhook_protocol_floors` | SELECT, INSERT (added 2026-12-31, see below) |
| `audit_prune_floor` | SELECT |
| `upgrade_control` | SELECT, INSERT, and UPDATE on the column `singleton` only (INSERT added 2026-12-24, see below) |
| `upgrade_pending`, `upgrade_nonces`, `goose_db_version` | SELECT |
| Sequences | SELECT, USAGE |
| `prune_tenant_audit`, `prune_instance_audit` | EXECUTE |
| Functions that run with the caller's rights | EXECUTE |
| Other functions that run as the owner (`SECURITY DEFINER`) | None |
| Everything else, including TRUNCATE, CREATE and temporary objects | None. PostgreSQL still lets any role make large objects and change its own login settings and password |

A new table gets the ordinary rights. One that needs less must be added to `runtimeTableGrants`.

**INSERT on `upgrade_control` (added 2026-12-24 with [#2175](https://github.com/Hikyo-Org/Hikyo/pull/2175), after
the owner's decision on this ADR).** The [admission fence](./signed-upgrade-compatibility.md#maintenance-and-ha)
now uses `LOCK TABLE ... IN ROW SHARE MODE`, which needs a right on the whole table. INSERT is the narrowest one
that works: it allows no lock that blocks other requests, and the primary key and the check on `singleton` refuse
a second row. MAINTAIN also works, but allows exclusive locks and a `REINDEX CONCURRENTLY` that can leave an
index behind which stops the next start. Releases before the fence need the UPDATE for `SELECT ... FOR SHARE`, so
a later release can drop it.

**`encrypted_webhook_protocol_floors` (added 2026-12-31 with
[#1128](https://github.com/Hikyo-Org/Hikyo/issues/1128)).** A new table that needs less than the ordinary
rights, as the rule above asks. A row closes the way back to an older webhook protocol, so the server may add
one, but not change or delete one.

### Audit rows (migration `00111`, pruning by unit since `00116`)

- **Commit order.** Deferred triggers UPDATE each new audit row at commit. They now run as the table
  owner (`SECURITY DEFINER`) with a fixed `search_path`.
- **Pruning.** The two DELETE queries became functions that run as the owner, one retention unit
  per call since `00116`. For any caller but the
  owner they apply two limits from `audit_prune_floor`: the minimum age of access and security events,
  and the list of event types that count as access events. Hikyo writes that table from
  `HIKYO_AUDIT_ACCESS_RETAIN_DAYS` and `HIKYO_AUDIT_SECURITY_RETAIN_DAYS` in the server's own
  environment (90 and 365 days by default). SQL cannot change them, so injected SQL deletes nothing
  younger than that. Ages count in hours of 24 to a day, because the caller chooses the session time zone and
  with it the length of a day. A login that is a member of the owner, or that may DELETE from both trails
  itself, has no such limits. One DSN therefore works as before, except that a login with rights set by hand
  also needs EXECUTE on both functions.
- **EXECUTE is taken away from `PUBLIC`** on all of these functions, and stays away from the server's role on
  the triggers. Without that, a role could attach
  a trigger function to its own table and, through a custom type cast, run its own code as the owner.

A managed configuration may ask for another retention than the environment sets. With the split on, a
shorter one has no effect, and a longer one is not protected against injected SQL. The server warns when they
differ. Every process that uses both DSNs writes the minimum from its own environment, so these must match.

SQLite has no roles and keeps the CI check. It gets the unused `audit_prune_floor` table, because both
engines declare the same tables.

### Upgrades, rollback and restore

These keep using `HIKYO_DB`. Restore and rollback recreate the tables, which drops the rights; the next
start gives them back.

**Rolling upgrades ([hosted-service ADR](./hosted-service.md), decision 9).** The new server runs the
expand step as the owner while old servers serve, then sets the rights for its own release in one
transaction. While two releases share a database, a release must not take away a right that the previous
one needs. That is the same rule as for schema changes: removal waits for a later release.

**A hostile release (MV14 in the hosted GA spec)** held both credentials, so both must change.

### Row-level security

Policies do not apply to a table's owner, so they need this split to bind the server. Migration `00113` adds
them to seven tables, without `FORCE`. The trigger and pruning functions run as the owner and are exempt
from policies without `FORCE`. A self-hoster with one DSN would get no protection from policies without
`FORCE`. The owner decided on row-level security separately, in the
[tenant-isolation ADR](./tenant-isolation.md#amendment-row-level-security-as-a-second-layer), with this split
as its prerequisite.

### Limits

- A managed configuration rollout can still change `HIKYO_DB`, but not `HIKYO_DB_RUNTIME`.
- Automatic security maintenance on AWS ECS accepts only the two known secrets, so it refuses a task
  that also sets `HIKYO_DB_RUNTIME`.
- Changing the second login to another name leaves the old one with its rights. Drop the old role.

## Evidence

The proposal was tested on disposable PostgreSQL 18 databases before the decision:

- The unchanged server could not run as a non-owner: it rewrites its release trust state on every boot,
  which needs UPDATE on `upgrade_pending`. The server now does that step as the owner.
- With the proposed rights and one connection role for everything, the PostgreSQL store conformance tests
  gave 115 passing subtests and 3 failures: one test creates a table itself, and two failed in the test
  patch. No other statement was denied.
- The type-cast attack ran code as the owner until EXECUTE was taken away from `PUBLIC`.

The implementation:

- `TestRuntimeRoleCannotChangeSchemaOrAudit` checks 24 refused statements, among them audit UPDATE, DELETE
  and TRUNCATE, and schema changes. It also checks the trigger attack, refused roles, repair of
  added rights, an audited write, and pruning with a cutoff in the future and a hostile session time zone.
- `TestConformancePostgresRuntimeRole` runs the store conformance scenarios as the restricted login, all but one
  that creates a table itself. A later migration or query that needs more rights fails there.
- The real server was started five ways with `--dev`: first install with the split, restart with a shorter
  retention, split removed, both DSNs the same (refused), and `hikyo migrate`. With the split on, every server
  connection used the restricted role and nothing was denied, pruning included.

**Not tested:** a connection pooler, a managed PostgreSQL service, CloudNativePG, and the cost of the changed
trigger per audit row.

### A defect this work found

A managed configuration rollout can switch `HIKYO_DB` to another credential. Its check accepted a role with
only SELECT on `upgrade_pending`, with which the server cannot start. It affected availability only. The check
now requires UPDATE there too, and the right to prune. With the split on, only the owner is accepted.

## Proposed amendments to locked ADRs

These take effect only through the procedure in [GOVERNANCE.md](../../GOVERNANCE.md#amendment-procedure).
Originating tickets to reopen: [#8](https://github.com/Hikyo-Org/Hikyo/issues/8) (threat model) and
[#24](https://github.com/Hikyo-Org/Hikyo/issues/24) (audit model). For the hosted-service ADR the owner waived
reopening tickets on 2026-11-04.

**[threat-model.md](./threat-model.md), "Operator-equivalent (documented)".** Add:

> On PostgreSQL an operator can let the server run its SQL as a role that does not own the schema
> ([database role split](./database-role-split.md)). Injected SQL then still rewrites identities and
> authorization state and is still treated as operator-equivalent, but cannot change the schema or existing
> audit records, except by pruning beyond the configured retention. An attacker who controls the server process
> holds both credentials and is not limited. Hosted production requires the split.

**[audit-model.md](./audit-model.md), "The application layer holds INSERT and SELECT only".** Add:

> On PostgreSQL the retention deletions are database functions, pinned by the migration digest. With the
> [database role split](./database-role-split.md) the server's role has only INSERT and SELECT on both tables, so
> the database enforces this invariant too, and the functions never delete a row younger than the retention in the
> host's own environment.

**[hosted-service.md](./hosted-service.md), "Acceptance gates".** Add:

> The hosted service runs with `HIKYO_DB_RUNTIME` set ([database role split](./database-role-split.md)).

## Review record

The proposal had two review rounds by `claude-opus-5-6` in fresh contexts on 2026-12-22 (Standards and Spec, then
the changes). All 21 findings were fixed; the most serious was the type-cast attack above. The owner then chose
another first option than recommended, and the design was rewritten to match. The implementation reviews are
recorded in the pull request. The one on 2026-12-23 found that a session time zone could shorten the minimum
ages by up to 14 days, and later rounds found rights that the checks missed; all are fixed. Cross-provider review has
**not run** and is not recorded as clean.
