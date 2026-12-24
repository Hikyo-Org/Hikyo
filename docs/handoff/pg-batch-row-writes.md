# Batched row writes on PostgreSQL

## Result

Loops that wrote one row per key waited for one PostgreSQL round trip per row, inside a
SERIALIZABLE transaction. They now collect their rows and write each kind in one call:

| Operation, warm caches | Round trips before (20 / 60 keys) | After (20 / 60 keys) |
|---|---|---|
| Changed delivery poll | 54 / 94 | 34 / 34 |
| Import that overwrites every key | 189 / 477 | 52 / 52 |
| Publish of one draft per key | 281 / 769 | 126 / 286 |

A test asserts that the poll and import counts do not grow with the key count. The figures
were measured once with the same tracer and fixture. No test covers the publish row.

## How it works

- A PostgreSQL query marked `:batchexec` sends one statement per row in one round trip. It
  pairs with SQLite's `:exec` query of the same name. The SQL contract lint still compares
  their parameters and bind sites, and a pinned query that becomes a batch needs a new pin.
- `internal/store/pgbatch` runs those queries: 500 rows at most per batch, always closed,
  first failed row returned unwrapped. Use it for every `:batchexec` query.
- Repository methods that write rows take any number of them: `Audit().InsertTenant`,
  `Values().Put` and `Clear`, `Snapshots().InsertEntry`, `RecordSecretValueOccurrence` and
  `InsertChange`, `Pending().Discard`. SQLite loops inside them, except `Discard`, which
  sends one `DELETE` per 500 ids on both engines.
- `scanConfigValue` returns its audit events. The caller must insert them, after its own
  event for the value.
- The project key version is asserted once per write call and once before the snapshot
  entries, so twice in an import, whatever the key count.

## Evidence

- `TestPostgresRoundTripsDoNotGrowPerKey` counts round trips with a pgx tracer.
- `internal/isolation/row_batch_test.go`: order across batches, rollback and mapped error
  for a refused row in the middle, and a retry after a serialization failure in a batch.
- `BenchmarkDeliveryPoll` (PostgreSQL leg) and `BenchmarkPostgresImportOverwrite` need
  `HIKYO_TEST_POSTGRES_DSN`.

## Not changed

- Publish still resolves the environment and the grants per key while it authorizes the
  selected keys (4 round trips per key). That is the rest of its growth.
- `internal/service/revision_diff.go` audits one row at a time, but only for a single named
  key, so two rows at most, each under its own proof.
- Creating a pin (`internal/service/pins.go`) audits one disclosed secret at a time.
- Copy reads its source values one key at a time.
- Restore of an old revision (`internal/service/rollback.go`) stages and audits one key at
  a time.
- Offline reconciliation claims each record on its own, because it needs each row's answer.
  A request holds at most 60 records. Its audit rows are batched.
- `synchronous_commit`, the `commit_seq` triggers and lock 84. The hosted GA design
  replaces the last two.
