# Project sealers inside the operation's transaction

## The defect

`sealerFor` opened a complete read transaction only to authenticate and
authorize the caller before `Keyring.ForProject`. The operation then opened its
own transaction and did the same again. With HA freshness on, every cache hit
opened a third transaction to read the active key version. On a cache miss the
keyring-wide lock was held across the datastore calls, so one slow project
stopped every other project's lookups.

## Design

The operation's own transaction does everything
(`internal/service/sealer.go`):

1. Before the transaction, `Keyring.LookupProject` notes in memory which key set
   is cached. It reads no store and does not touch the LRU order.
2. The transaction authorizes the caller and charges the budgets.
3. It then asks for the sealer, and must show its own live proof for that very
   project (`authz.ProvesProject`).
   - The set that was cached before the transaction and still is: use it. No
     statement.
   - Anything else, and always under HA: read the openable key versions with one
     statement on this transaction. Cached handles are kept when they match.
4. No key exists yet: leave the transaction with a private error, mint outside,
   and run the operation again, once.

This differs from the suggested direction in one point. The suggestion was to
leave the transaction and rerun on every cache miss. A miss now costs one
statement and no rerun, because reading and unwrapping a stored key needs no
second connection; only a mint does. The key versions then come from the same
snapshot as the ciphertext they open.

### Why a refused caller learns nothing

Step 1 costs the same for every project, and a refusal happens in step 2. So the
refused caller gets one transaction and the same statements whether the key is
cached, stored, never minted, or the project does not exist. Skipping the
preflight only when the cache is warm would have broken this.

### Why no stale key set stays cached

The old code read and cached under one lock. Without that, lookups finish in any
order around a rotation, and an older set could be cached after a newer one had
been read. `cacheDEK` prevents it with two rules:

- Versions only grow. A project's cache entry remembers the highest active
  version any lookup has read, even when no set is cached. A set below it is not
  cached.
- A set is cached only if the project was not evicted, and no entry was pushed
  out by the LRU bound, since the lookup began.

A set that was cached before a transaction and still is then holds every version
the transaction's rows can name. The comment on `cacheDEK` has the argument.
`TestProjectLookupRandomInterleavings` checks it on random schedules, and
`TestProjectLookupNeverCachesAStaleSet` pins the known bad ones.

### What still authorizes in a transaction of its own

- `ReencryptProject` walks many transactions under one active version, which it
  must know before the first of them, so it still authorizes ahead.
- `RotateDEK` authorizes first because preparing the next version may mint the
  first one. Unchanged.
- The secret scan ahead of key create, environment create and definitions apply.
  A blocked scan must leave no key row, so its verdict lands before the write can
  mint. These operations take two transactions, were three.
- The §179 entry charge of `Values.Import`, `Values.Copy` and the other
  operations on the default budget. It takes a concurrency slot before the write
  transaction exists, so a flood is refused without queueing for SQLite's one
  writer. Import with a budget, as every server runs it, takes two transactions,
  was three.

The remaining direct callers of `Keyring.ForProject`, such as background workers,
lease minting and transit, are unchanged. Under HA each still costs one extra
read transaction.

## Also changed

- `Revisions.Show` and `Adapters.ResumeOriginMove` called `ForProject` inside
  their own transaction, which needed a second connection while holding the
  first. They now use the same transaction, as does `SSH.Issue`.

## Worth knowing

- A refused operation now runs in the operation's own transaction. For writes
  that is a write transaction, as it already was for every write that does not
  seal.
- Under HA, write transactions on PostgreSQL now read the project's key rows at
  SERIALIZABLE. A rotation or first mint that overlaps can cost one a retry.
- Commit order at the datastore decides concurrent first uses. The loser reads
  the winner's key.

## Evidence

- Transactions and statements per operation: `internal/service/sealer_test.go`,
  both engines, counted at the SQLite driver and on the PostgreSQL wire.
- Refusals: the error and audit record of 35 operations against a foreign, a
  missing and an empty scope were identical before and after, compared once by
  hand. `TestRefusalWorkHidesTheProjectKey` keeps the lasting part: for every
  operation that takes a sealer, the work done for a refused caller does not
  depend on whether the project or its key exists. `SelfConfig.TestMail` is not
  in it, because its project is the server's own binding.
- Measurements, method and suite results are in the pull request.
