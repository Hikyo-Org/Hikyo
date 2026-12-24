# Handoff: project storage accounting (#185)

## The defect

Every publish and import checks the project's stored bytes against
`MaxProjectStorageBytes`. The check summed three tables inside the write
transaction:

- `snapshot_entries`, which has no index that starts with the org or project, so
  it read every key of every retained revision of every org.
- `snapshots`, for the parameter contracts.
- `value_entries`, for the live cells.

On PostgreSQL it also made publishes in unrelated orgs abort each other. Under
SERIALIZABLE a sequential scan locks the whole table for predicate conflicts, and
so does an index read once it passes `max_pred_locks_per_relation`, which is 32
pages by default. Any insert by another org then conflicts.

## What changed

- `project_storage` holds one row per project: `value_bytes` and
  `snapshot_bytes`. The check reads that row.
- `snapshots.payload_bytes` holds the size of the payload a revision stores: its
  entries plus a parameter contract other than `{}`. A publish sets it, and
  retention sets it to zero.
- Triggers on `projects`, `value_entries` and `snapshots` keep the row in step, on
  both engines. A writer of live cells has nothing to remember. A writer of a
  snapshot must supply `payload_bytes`, because the database does not check it.
  There are two such writers: `materialize` and the upgrade-time configuration
  writer.
- On PostgreSQL the row is read and changed only through `add_project_storage`, an
  `INSERT ... ON CONFLICT DO UPDATE`. Its conflict check takes no predicate lock at
  all, which a `SELECT` or an `UPDATE` cannot avoid. See Choice.
- `DeleteSnapshotEntriesForEnvironment` finds its rows through the environment's
  snapshots instead of scanning `snapshot_entries`.

The refusal is unchanged: the same total, the same text, inside the transaction.
A project without a row fails the check, so it can never count as zero.
`SumSnapshotPayloadByProject` and `SumValuePayloadByProject` (doctor, metric)
still add up the payload tables, so they are an independent check.

## Choice

pgbench, SERIALIZABLE, no retries, every client writes only its own orgs. 100
projects, 60 revisions, 20 keys, PostgreSQL 18.7 with 3 CPUs, 8 seconds a run.
Each transaction does one read and inserts a snapshot with 5 entries.

| Read | Whole-table lock | Aborted, 2 clients | Aborted, 10 clients |
|---|---|---|---|
| none (floor) | none | 0.0% | 0.01% |
| before: sum of entries | `snapshot_entries` | 36.0% | 85.5% |
| before: sum of contracts | `snapshots` | 2.9% | 86.1% |
| A: index on `(org_id, project_id, environment_id)` | `snapshot_entries` (the heap) | 16.1% | 86.6% |
| B: size per snapshot, summed | `snapshots` | 5.8% | 91.0% |
| B with a covering index | `snapshots` | 7.3% | 90.9% |
| C: one row per project, planner's choice | the counter table | 64.9% | 96.2% |
| C: one row per project, index forced | none | 0.0% | 0.03% |

A and B fix the time and not the aborts, so C is the smallest option that fixes
both. Forcing the index was not enough. The independent review found that it still
locks one index page that many projects share. PostgreSQL writes to that page
whenever the row's own page is full, which happens when one publish changes many
values, or while an old snapshot such as a backup export stays open. Same setup, 10
clients, one read plus the given number of row updates per transaction:

| Read and update the row through | 1 update | 100 updates | 1, old snapshot open | 100, old snapshot open |
|---|---|---|---|---|
| a forced index scan | 0% | 49.0% | 1.8% | 40.1% |
| `ON CONFLICT DO UPDATE` (this change) | 0% | 0% | 0% | 0% |

The second review found a deadlock between the retention sweep and a publish.
PostgreSQL checks the foreign key from `project_storage` to `projects` again on the
second and every later change of the row in one transaction. That check waited for the project lock a publish holds, while
the publish waited for the row the sweep changed. The project lock is now
`FOR NO KEY UPDATE` instead of `FOR UPDATE` (`LockProject` and
`LockOrgProjectIDsForDelete`). It still admits one project writer at a time and still
conflicts with the `FOR SHARE` of a rule create. It lets foreign key checks pass, so
inserts that reference a project, such as grants, no longer wait for a publish either.
`TestRetentionSweepDoesNotDeadlockWithPublish` covers it.

Two other ways out were tried and dropped. The key cannot go: the tenant-isolation ADR
requires it. A project lock in the sweep would widen what the scheduler does to tenant
rows, and the review showed that it deadlocks with a rule create and a project delete.

The sweep holds the accounting row of every project it collects from until its batch of
at most 100 snapshots commits. A publish to one of them waits for that and then retries,
because its snapshot is older than the batch. The next batch starts at once, so a
project with a large backlog can cost a publish several of its four attempts.

Three rarer meetings also end in a retry:

- Deleting a project removes the row through the foreign key with a plain `DELETE`. On
  an instance with few projects that can abort a publish in another org, or the delete
  itself.
- The sweep and an environment delete can deadlock. They could before this change too:
  one locks a snapshot and then its entries, the other the entries first.
- A project delete and a SCIM group push can deadlock, when the push grants on that
  project and the delete prunes a rule of another member in the push. With the stronger
  lock the push failed with a serialization error instead. Both are retried.

A trigger on `snapshot_entries` would have needed no column on `snapshots`. It
updates the same row once per key, and PostgreSQL walks every earlier version of
that row: a publish of 10,000 keys went from 0.33 s to 1.9 s.

## Measurements

500,000 entries, 200 projects, 10,000 snapshots:

| | PostgreSQL | SQLite |
|---|---|---|
| One total before | 133 to 149 ms | 50 to 72 ms |
| One total after | 0.3 to 0.5 ms | under 1 ms |
| Migration 00109 | 1.3 s | 0.9 s |

- The migration locks `snapshots` while it fills the new column. An upgrade
  already stops every writer.
- Replacing a value costs two more row updates, for the delete and the insert. On
  PostgreSQL each one walks the versions this transaction already made. Inside the
  database that adds about 0.06 s at 1,000 replaced values, 0.6 s at 5,000 (the
  import limit) and 2.3 s at 10,000.
- It does not show in a whole import through the service, where 1,000 values took 2
  to 5 s and 5,000 took 10 to 15 s, before and after, with a spread much larger than
  the accounting. At 5,000 values both versions sit at the 15 s transaction deadline
  and timed out once each. Remembering the row's position within the transaction
  makes the cost linear (0.17 s at 5,000). That is the next step once #2181 makes
  bulk writes fast enough to notice.

## What still makes unrelated publishes abort each other

The check no longer does. Eight orgs published through the real service path at
the same moment, 48 publishes, four attempts each. Failed means all four attempts
failed.

| Code | Default planner: failed / retries | Sequential scans off: failed / retries |
|---|---|---|
| before | 26 / 119 | 22 / 112 |
| after (two runs) | 16 and 18 / 118 and 112 | 0 and 0 / 59 and 58 |
| the check removed (control) | 17 / 119 | 0 / 57 |

Four other causes remain, and none is part of this change:

1. The planner scans small tables whole. Of the tables a publish writes,
   `pending_changes` is the one that stays small on a real instance. Fixed in
   [project writes read small tables through indexes](./185-publish-index-plans.md).
2. The audit `commit_seq` trigger, which belongs to #2087.
3. Rows written at the same moment share heap pages, and PostgreSQL locks a whole
   page after three reads on it. Publishes that change many values can meet that way
   in `pending_changes` and `value_entries`.
4. A publish reads every live value of its environment and every entry of the previous
   snapshot. More than about 32 separate rows or pages of one table lock the whole
   table again.

With all four kept out, overlapping pairs of publishes never retried.

## Other queries from the same scan

The brief listed seven more queries without an index that serves them. None is
changed here:

| Query | Why not |
|---|---|
| `DeleteSecretValueOccurrencesForEnvironment` | Runs once per environment delete, on a table with one short row per secret write. An index would cost every secret publish |
| `RotationPurgeEffects`, `DynamicPurgeEffectsForEnvironment` | Run once per environment delete, on tables with a few rows per rotation run or lease |
| `DeleteSCIMGroupMembersForBinding` | Runs once when a SCIM binding is deleted |
| `AdapterConfigFindings`, `RotationRtClaimDueRun` | Judged and handled with migration 00110 on `dunky13/adapter-effects-index` |
| `PrivacyAuditInstance` | A rare, read-only privacy request |

## Tests

- `TestOverlappingPublishesInTwoOrgsNeedNoRetryPostgres`: two orgs each publish
  changed values at the same moment through the service, and neither may need a
  second attempt. It keeps causes 2 to 4 out. On the old code every round needs a
  retry.
- `TestProjectStorage*`: the backfill, every trigger, that a read touches one row on
  both engines, that no predicate lock is left on `project_storage` even after 200 updates, and
  that a missing row is refused.
- The conformance corpus ends by comparing every project's row with the payload
  tables, and the restore drill compares the rows before and after.
