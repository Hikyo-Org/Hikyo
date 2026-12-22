# Research: PostgreSQL row-level security as a second tenant barrier

> Evidence for the [proposed amendment](../adr/tenant-isolation.md#proposed-amendment-row-level-security-as-a-second-layer) to the tenant-isolation ADR. It decides nothing. Row-level security is written RLS below.

Date: 2026-12-22
Code: `bf95c9843`, migrations through `00108`. PostgreSQL 18, PgBouncer 1.26.2, both in disposable local containers.
Prototype: a throwaway patch applied at build time (`go test -overlay`). None of it is in the repository.

## Result

1. **RLS does what it promises.** With the org filter removed from the audit page query, an org A reader received five org B rows. With a policy, the same broken query returned only org A rows.
2. **It covers less than it seems.** Of the 663 reviewed queries without a tenant filter, 424 read no table that has an `org_id`, so an org policy cannot protect them. Another 132 need to see all rows, so they would run with the policy switched off. Eleven more read instance rows or run before the org is known, so they need an exception or the same switch.
3. **The picture is much better on a few sensitive tables.** 133 queries touch the seven tables that hold values, snapshots, key definitions and audit. 114 of them already name the org. Of the other 19, one runs during a request, and the rest are background, privacy or instance work.
4. **The cost has two parts: mode switches and query plans.** A machine fetch needs five switches with every table protected and one with the seven tables. Five separate switches added about 10 ms to a 90 ms fetch on a loaded test host. One switch, or five sent together with their queries, added nothing measurable. On a large audit table, the first form of the policy made a page read about 19 times as many buffers. A different form of the same policy avoided this when PostgreSQL planned for the actual values.
5. **It would not have stopped the one cross-org advisory Hikyo has published.**

## 1. The missing-filter test

Policy on each table, for a role that does not own it:

```sql
CREATE POLICY p ON audit_tenant_events USING (
  org_id = NULLIF(current_setting('hikyo.org', true), '')
  OR current_setting('hikyo.mode', true) = 'bypass');
ALTER TABLE audit_tenant_events ENABLE ROW LEVEL SECURITY;
```

The prototype sets both values with `set_config(..., true)`, which lasts until the transaction ends. The org comes from the last proof that `authz.Verify` accepted. A proof without an org, and the `authn` resolution surface, use `bypass`. With neither value set, no row is visible.

These runs go through the real services: `Audits.Query` and `Delivery.Fetch` with a minted machine credential.

| Query change | Without policy | With policy |
| --- | --- | --- |
| Audit page, unchanged | 12 org A rows | 13 org A rows (each read audits itself) |
| Audit page, **org filter removed** | 14 org A rows and **5 org B rows** | 15 org A rows |
| Fetch, unchanged | revision 1, 2 keys | revision 1, 2 keys |
| Fetch, latest-snapshot read loses its whole chain filter | not found | revision 1, 2 keys |
| Fetch, one of the other three reads loses its whole chain filter | revision 1, 2 keys | revision 1, 2 keys |
| Fetch, entries read loses its chain and snapshot filters | refused: ciphertext belongs to org B | **3 keys, one from another environment of org A** |
| Fetch, four snapshot reads lose only `org_id` | revision 1, 2 keys | revision 1, 2 keys |
| Fetch, four snapshot reads lose the whole chain filter | refused: ciphertext belongs to org B | revision 1, 2 keys |

The table uses a fixture where org B has a newer snapshot with its own entries.

- **No fetch returned an org B value.** Removing the whole chain filter from any one of the four reads was harmless without a policy: one case answered not found, and three were correct. Only the audit read leaked after a single fault, so RLS adds more there than on secret delivery.
- **Encryption already stops foreign values.** Each ciphertext is bound to its org and project. Without a policy, the two worst cases failed loudly on org B's ciphertext.
- **RLS can turn that loud failure into a quiet one.** With the entries read missing its chain and snapshot filters, the policy hid org B, and the fetch then returned an extra `DATABASE_URL`, taken from another environment of the same project. The policy compares only the org.

## 2. Which mode each unfiltered query needs

PostgreSQL planned all 1,383 named queries with `EXPLAIN (GENERIC_PLAN, VERBOSE)`, and the plan gave the tables read and whether each has an `org_id = parameter` condition. Seven recovery queries target older schemas and do not plan; they count as needing all rows. The choice between the last three rows of this table was made by hand from the SQL and its callers, so treat it as a judgement.

| Mode needed | `authn-resolution` | `instance-scoped` | Total |
| --- | --- | --- | --- |
| None: no table with `org_id` is touched | 312 | 112 | **424** |
| One org: the query already names it | 57 | 12 | **69** |
| One org: it could run in org mode, though the query does not bind it directly | 17 | 10 | **27** |
| One org plus instance rows, or before the org is known | 11 | 0 | **11** |
| All rows | 63 | 69 | **132** |
| Total | 460 | 203 | **663** |

- **Most do not need a full bypass, but mostly because no policy could apply.** Among the 239 that touch an `org_id` table, 143 (60%) need all rows or an exception.
- **The 424** use tables such as `principals`, `accounts`, `sessions`, `machine_credentials` and `external_identities`. A plain `org_id` policy cannot protect them. Most are instance-wide by design. Some, such as `orgs` and `incident_items`, could be covered through their own id or a parent row.
- **The 27 are where RLS would add most.** Many act on a bare id, for example `GetRule` and `ProjectMachineReveal`, and rely on the service to have checked the org.
- **The 11** include grant reads and deletes that also reach instance grants (`org_id` is NULL), incident queries that also serve account incidents, and `GetServiceAccountByID`, which runs during sign-in.
- **The 132** are credential lookups before the org is known, a person's grants across orgs, account erasure, retention, metrics, worker queues and restore.
- The other 720 queries already pass the build check that requires the tenant filter. RLS would check 698 of them a second time. The remaining 22 touch no `org_id` table.

82 tables have an `org_id`. The migrated database has 155 tables, including the migration tool's own.

### Only the most sensitive tables

`value_entries`, `pending_changes`, `personal_values`, `snapshots`, `snapshot_entries`, `keys` and `audit_tenant_events` are touched by 133 queries. The check found no direct org condition in 19:

| Work | Queries |
| --- | --- |
| Retention and collection | `ListEligibleSnapshotPayloads`, `MarkSnapshotCollected`, `DeleteCollectedSnapshotEntries`, `ListPersonalValuesForRetention`, `PruneTenantAuditRetention`, `ListPersonalValueOwners` |
| Account erasure and containment | `PrivacyAuditTenant`, `DeletePersonalValuesForOwner`, `RecordPersonalValueNoticesForOwner`, `ClearPersonalSuspensionForOwner` |
| Instance diagnostics and self-configuration | `SumValuePayloadByProject`, `SumSnapshotPayloadByProject`, `SampleSecretValueEntry`, `GetSelfConfigPreviousRevision`, `InsertSelfConfigJob`, `RecoverSelfConfigTarget` |
| Adapter work, bound to the org through a join | `AdapterMapping`, `AdapterWorkerActivateCollisionQuery` |
| During a request | `WorkloadPinState` |

**Background workers.** Twelve queries on these seven tables run in adapter, rotation, lease, PKI and SSH workers. Eleven name the org, but workers have no authorization proof to take it from. The prototype hid this by running workers in all-rows mode. A real version has to set the org from the claimed job.

## 3. Cost

### Machine fetch

A mode switch is one extra statement. It costs a network round trip unless it is sent together with the next query. A fetch ran 24 statements in the traced run.

With every table protected a fetch switches five times, because authorization reads across orgs between org-bound reads.

1,500 rounds ran each variant once in random order. The difference is the median of the paired differences against the baseline, with a bootstrapped 95% interval. The baseline is the same user rights with policies bypassed, and it ran twice to show the noise.

| Variant | Switches | Extra round trips | Median fetch | Difference | 95% interval |
| --- | --- | --- | --- | --- | --- |
| Baseline | 0 | 0 | 90.2 ms | | |
| Baseline again | 0 | 0 | 90.9 ms | +0.2 ms | -2.0 to +1.8 |
| 82 tables, switch sent alone | 5 | 5 | 101.8 ms | **+10.4 ms** | +8.5 to +12.6 |
| 82 tables, switch sent with the query | 5 | 0 | 91.9 ms | +0.4 ms | -1.3 to +2.5 |
| 7 tables, switch sent alone | 1 | 1 | 90.7 ms | +0.5 ms | -1.6 to +2.8 |
| 7 tables, switch sent with the query | 1 | 0 | 90.6 ms | -0.8 ms | -2.6 to +1.0 |

The host was under heavy load, so the absolute times are far above normal, and differences under about 3 ms cannot be seen. An idle `SELECT 1` took 0.76 ms (median). An earlier run that compared blocks of fetches was discarded, because its noise was larger than the effect.

### Large tables

The fetch test ran on a small database, so it could not show plan changes. A copy of `audit_tenant_events` with 400,000 rows in 200 orgs did. This is one page of 101 rows for one org, planned for its actual values (`plan_cache_mode = force_custom_plan`):

| Policy | Plan | Buffers | Time |
| --- | --- | --- | --- |
| None | index on org and sequence | 105 | 0.7 ms |
| `org_id = setting OR mode = 'bypass'`, as in section 1 | reads the whole org, then sorts | 2,017 | 8.8 ms |
| The same with subselects | reads the whole org, then sorts | 2,017 | 6.6 ms |
| `CASE WHEN mode = 'bypass' THEN true ELSE org_id = setting END` | index on org and sequence | 105 | 0.3 ms |

PostgreSQL counts the org filter twice and expects 20 rows instead of about 2,000. The cost then grows with the org's audit trail. The `CASE` form avoids the double count and still hides the other orgs. It also refuses inserts for another org. The paged export order behaved the same way.

**With default settings the policy is not what makes this read slow.** The same query, prepared and run repeatedly with its real parameters, switched to a generic plan after five runs. From then on no policy, `OR` and `CASE` all read 2,326 buffers, because the generic plan scans the time index across every org's rows. This was measured in SQL, not through Hikyo's own connection pool. It exists today without RLS and is tracked separately in [#2171](https://github.com/Hikyo-Org/Hikyo/issues/2171).

Times are single runs on a loaded host; the buffer counts are the reliable part. Other tables and queries were not checked. In its own test, a reviewer also saw a policy stop an operator that PostgreSQL does not mark leakproof (`jsonb @>`) from using its index.

### Pooler

Through PgBouncer in transaction mode, with one server connection shared by eight clients of two orgs, 2,400 of 2,400 scripted transactions saw exactly their own org, and saw nothing after commit. A session-level setting did leak: a different client saw the previous client's org. The setting must therefore always be transaction-local.

## 4. Running the existing tests under policies

A selection of the isolation tests ran on PostgreSQL with policies on all 82 tables and the runtime role active. Three shards each hit a 14-minute limit on the loaded host, so this is partial coverage: of 666 selected tests, 240 finished. In 215 of them, statements ran under the policies.

- 234 passed, one was skipped, and five failed. All five pass without policies.
- **Two failures are real, and both are a security regression.** An incident confirms that a lease, adapter target or rotation is gone by asking whether it exists anywhere in the instance. That query ran in the incident's org mode, so the other org's live object was hidden and the incident recorded it as gone. The tests are `TestIncidentOwnersKeepAnObjectOfAnotherOrgLive` and `TestIncidentRotationHaltConfirmsOnlyWhenGoneFromTheInstance`.
- Three failures come from the prototype, which had not granted its role access to a second test database or schema: `TestAuditCore`, `TestAuditActorTransactionOwnersAreIndependent` and `TestIncidentRotationListingIsBoundedByTheLookupBudget`.

So most of the code already works under policies, but the mode cannot be taken from the proof alone. A query that must see all rows has to say so, or it fails silently and in the unsafe direction. None of the tables in these two failures is among the seven sensitive ones.

## 5. What broke, or would break

- **Machine fetch failed on the first try** with every table protected: `crypto: no active key for scope`. The receipt key is an instance row that stores `org_id = ''`, read by an ordinary query with no annotation. The policy on `tier3_keys` needs an exception. This was not visible from the annotations.
- **Rows without an org disappear.** `grants` and `registration_policies` hold instance rows with a NULL `org_id`. An org policy hides them, and authorization needs them.
- **Restore cannot run under a policy.** It uses `COPY ... FROM`, which PostgreSQL refuses for a user bound by policies (`COPY FROM not supported with row-level security`), also in all-rows mode. Restore must run as the owner.
- **Backups would lose rows silently.** Backup export uses `COPY table TO STDOUT` as the running role. In org mode it copied three of six audit rows and reported success. In all-rows mode the copy is complete. `SET row_security = off` turns a policy into an error, but it refuses whenever a policy applies to the user, also in all-rows mode. It therefore only guards an export that runs as the owner or with `BYPASSRLS`. An export by the runtime user must set the mode and check it.
- **The audit commit-order trigger fails if the org changes before commit.** It updates the new row at commit, as the calling role. Setting org B after an org A insert gave `audit_tenant_events 25 has no commit-order position`. Making the function `SECURITY DEFINER` avoids this, which the planned owner and runtime role split already proposes.
- **Zero rows instead of an error.** A query in the wrong mode returns nothing, which looks like missing data. Section 4 shows the harm: an incident reported a live object as gone.

## 6. What RLS does not stop

Each row was run on PostgreSQL 18, with three audit rows in each of two orgs.

| Case | Observed |
| --- | --- |
| Table owner, `ENABLE` only | Sees both orgs. An instance with one database user runs as the owner |
| Table owner, `FORCE` | Sees nothing until a mode is set |
| Superuser, even with `FORCE` | Sees both orgs |
| Code sets the wrong org | Returns the wrong org's rows |
| SQL injection, or a compromised server | One statement can change the setting and then read: from org A mode, an injected `set_config` returned org B |
| An org A row naming a person known only to org B, the shape of [GHSA-jh65-9x78-p75j](https://github.com/Hikyo-Org/Hikyo/security/advisories/GHSA-jh65-9x78-p75j) | Accepted. The row's own `org_id` is correct |
| Writing a row for another org | Refused |
| Unique constraints | An insert that collides with a hidden org B id still reports a duplicate key, so existence leaks |
| `TRUNCATE` | Ignores policies |
| Another project or environment in the same org | Not covered. The policy only compares the org |

**Advisories.** Of the 16 published as of 2026-12-22, one crosses orgs, GHSA-jh65-9x78-p75j, and RLS would not have stopped it. The [peer comparison](./hosted-peer-isolation.md) found one cross-tenant isolation failure across six vendors, a GitHub App linked into another tenant's workplace, which is also not a missing row filter.

## 7. Limits of this work

- The host was heavily loaded by other work. Counts of switches, rows and failures are exact. Timings are not production figures.
- The classification finds direct `org_id = parameter` conditions. A query bound only through a correlated subquery can be counted as unbound, which overstates the need for wider modes. A query that names the org can still need NULL rows, which understates it.
- The policies in the fetch and suite runs used the `OR` form. The `CASE` form was tested only on the large audit table.
- Conflicts between SERIALIZABLE transactions under policies were not measured. A plan that reads more rows can cause more of them.
- No managed PostgreSQL provider was tested, and no pooler other than PgBouncer. PgBouncer was tested with SQL scripts, not with Hikyo.
