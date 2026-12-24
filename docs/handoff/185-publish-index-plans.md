# Handoff: project writes read small tables through indexes (#185)

It follows [project storage accounting](./185-project-storage-accounting.md), which
removed the first cause of publishes in unrelated orgs aborting each other.

## The defect

PostgreSQL reads a table of up to about eight pages whole, even when an index serves
the query. Under SERIALIZABLE that takes a predicate lock on the whole table, so any
write by another org conflicts with it. Every publish reads `pending_changes` and
deletes from it, and that table holds only the open drafts of the instance, so it
stays small.

## What changed

- `LockProject` also turns sequential scans off for the rest of the transaction, with
  `set_config(..., true)` in the same query. Publish, import, copy, drafts, key edits
  and creating or deleting an environment all take that lock. There is no extra round
  trip.
- Authorization reads drafts, values or approvals before that lock in three cases: a
  publish allowed only by an access rule, a first value, and an approval vote or merge
  allowed by a rule.
  Those reads turn the setting on themselves (`Resolver.preferIndexes`), which costs one
  round trip on these paths only.
- From then on the repositories and authorization send their statements under a text of
  their own, with ` /* indexes preferred */` at the end (`PostgresTransaction.text`),
  also in a batch and for audit inserts. The audit's actor lookup does not: no publish
  writes `principals`. The comment is added after `rowsec.For` has read the statement,
  because that check treats a statement with `/*` differently. pgx prepares one statement per text and
  connection, and PostgreSQL does not make a cached plan again when `enable_seqscan`
  changes. Without this, a table scan cached by an ordinary read came back inside the
  write.

Reads, and writes that do neither, keep the server's settings and their plans. An
approval vote takes no project lock, so it changes only when an access rule allows it.

## Measurements

The base is `dev` at 161406215, with the storage accounting and the batched writes, and
without row-level security (#2220). These numbers were not measured again after that
merge.

Eight orgs publish at the same moment through the real service path, 48 publishes,
four attempts each, warm connections, default server settings, three alternating runs.
Failed means all four attempts failed.

| Variant | Failed | Retries |
|---|---|---|
| before | 10, 13 and 6 | 106, 104 and 104 |
| this change | 0, 0 and 0 | 55, 56 and 51 |

Before, the test saw a lock on the whole of `pending_changes` 83 to 90 times in each
run. With this change it saw none.

An earlier series, before the batched writes and with #2175, compared the parts:
nothing set 7 failed, `enable_seqscan = off` alone 14, together with separate
statements 0. The failed count without the change varies a lot between runs. The zero
does not.

Import of 1,000 values and publishes in an environment of 1,000 keys, milliseconds,
four alternating runs (publishes: best of five in each run):

| | Before: mean (lowest) | This change: mean (lowest) |
|---|---|---|
| Import 1,000 new values | 247 (235) | 244 (234) |
| Import 1,000 replaced values | 347 (338) | 297 (283) |
| Publish 1 changed value | 57 (54) | 55 (53) |
| Publish 100 changed values | 175 (173) | 171 (162) |

Nothing got slower. Only the replacing import changed by more than the runs differ
among themselves.

## Rejected

- **The setting on every serializable write, sent with `BEGIN`.** This was the first
  version. The review found that it makes the audit prune 25 to 75 times slower at a
  million audit rows, past the 15 s transaction deadline: with sequential scans off,
  PostgreSQL walks a poor index and fetches the rows in random order. The retention
  sweep would stop with it.
- **Gentler cost settings.** `random_page_cost = 1.0` still scanned a table of one
  page. `cpu_tuple_cost = 0.5` stopped working at two rows.
- **`plan_cache_mode = force_custom_plan`** instead of separate statements. It works,
  but plans every statement again: imports took about 9% longer and publishes 17 to
  19%.

## Checked

- **Poolers.** The setting ends with the transaction. Through PgBouncer 1.26.2 in
  transaction mode, two clients shared one server connection and the second saw the
  default. The same holds after a rollback.
- **Queries without a usable index still scan.** Deleting 500 of 500,000 rows without
  an index took 19 ms before and 22 ms after.
- **Prepared statements.** A statement that is used both before and after a project
  lock now takes two places per connection in pgx's cache (512) and in PgBouncer's
  `max_prepared_statements` (200). Past those limits a statement is prepared again,
  which costs a round trip and not an error.

## What still makes unrelated publishes retry

1. **More than about 32 values.** A publish reads every live value of its environment
   and every entry of the previous snapshot. PostgreSQL turns more than 32 separate
   rows or pages of one table into a lock on the whole table. Two orgs with 60 values
   each, written at different times, cost a retry in 10 of 10 rounds. With 20 values
   it was 0 of 10. The same happens with many drafts: 100 in one project, spread over
   a table of 5,000, locked the table, and 20 did not.
2. **The audit `commit_seq` trigger** (#2087).
3. **Shared pages.** Rows written at the same moment share heap pages, and PostgreSQL
   locks a whole page after three reads on it. An index read always locks the whole
   index page, so orgs whose keys lie next to each other can meet there. That fades as
   the tables grow: with short ids it was 3 to 5 of 5 rounds at 60 snapshots in the
   instance and none at 12,000.
4. **Scheduled rotations.** Their publish reads and changes the rotation tables before
   the project lock. Two of them can meet when two nodes run rotations at the same
   moment. Turning scans off earlier did not help on a table of six rows.

Approval votes that a grant allows are not publishes, and they still scan the approval
tables whole. Two votes in unrelated orgs can abort each other. They did so before.

The first can be avoided on the server. With `max_pred_locks_per_relation = 1000`, a
reload and not a restart, the 60-value case had 0 retries in 10 rounds. That setting is
advice for operators and not part of this change. It uses the shared lock table that
`max_pred_locks_per_transaction` sizes, so both should be raised together on a busy
server; only the first was tested.

Whole-table locks that remain harmless: on a small instance a publish can still lock
`projects` whole, from the reads before the project lock, and `principals`, from the
audit's lookup of the actor. A publish writes neither.

## Tests

- `TestAuthorizationReadsBeforeTheLockPreferIndexes`: each of the four reads that
  authorization makes before the lock turns scans off and uses its own text, and none does in a read.
- `TestProjectLockReadsSmallTablesThroughIndexes`: one connection, ten ordinary reads,
  then a write, alone and in a batch. Its control sends the reads' own statement and gets the table lock.
- `TestOverlappingPublishesInTwoOrgsNeedNoRetryPostgres` now runs with default server
  settings: one changed value per org, one value by access rule, and 40 values. It fails
  without this change, with either half of it, and without the setting for the draft
  read. It keeps causes 2 and 3 out, and because it packs each org's values together
  it does not show cause 1. It connects as the table owner, which row-level security
  does not bind. A temporary copy that reads and publishes with the server's restricted
  login (`HIKYO_DB_RUNTIME`) also needed no retry in its three cases of five rounds.
