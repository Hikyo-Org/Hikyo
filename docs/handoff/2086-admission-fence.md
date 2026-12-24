# #2086: PostgreSQL admission check cost (LT12)

Only the admission check and the fence it needs. Declared pairs, expand,
finalize and abort are untouched, and so is SQLite.

## What changed

- `Admission.BeginPostgres` sends `BEGIN ...; LOCK TABLE upgrade_control IN ROW
  SHARE MODE` in one round trip, then reads everything admission compares in one
  statement. Reads are `READ ONLY` from the start. A backup export must lock its
  tables first (row-level security, #2220), so it and host recovery use a
  `GuardPostgres` in their open transaction, which refuses an existing snapshot.
- `Session.fenced` is the maintenance side: `LOCK TABLE ... IN EXCLUSIVE MODE`
  with a 1 s `lock_timeout`, then a pause of 250 ms doubling to 4 s. It keeps the
  row lock. `RefreshTrust` does not use it, because runtime admission compares
  nothing it writes.
- A standby is refused through `pg_is_in_recovery()`. The old write-mode `BEGIN`
  failed there by itself.
- The raw SQL analyzer now sees SQL in `pgx.TxOptions`.

## Decisions

| Choice | Reason |
| --- | --- |
| Lock in `BEGIN`, not in a pgx batch with the check | On a cold connection pgx prepares the check first. That fixes the snapshot before the lock is granted, and the check then reads the state from before the fence |
| `ROW SHARE` with `EXCLUSIVE`, not `ACCESS SHARE` with `ACCESS EXCLUSIVE` | Plain readers such as `pg_dump` would otherwise hold the fence off for their whole run. The server's own role needs `INSERT` for it, see below |
| Not `SHARE` | It also conflicts with `VACUUM` and `ANALYZE`. One open transaction plus a `VACUUM` then blocks every new transaction, without a time limit |

## Evidence

Base is `bf95c9843`. The database was PostgreSQL 18 in Docker on a shared laptop at
load 30 to 190, so compare the counters first and the times second.

`BenchmarkPostgresReadAdmission` is an empty `tx.Read`: 3,000 reads per run, three
interleaved rounds. The counters include making the test database, about 130
transaction IDs and 160 fsyncs.

| Clients | | ms per read, by round | Transaction IDs | WAL fsyncs |
| --- | --- | --- | --- | --- |
| 1 | before | 14.13, 18.45, 52.14 | 3,136 | 3,168 to 3,185 |
| 1 | after | 11.13, 8.05, 4.97 | 124 to 133 | 154 to 177 |
| 10 | before | 2.26, 3.66, 4.40 | 3,127 to 3,136 | 1,993 to 2,142 |
| 10 | after | 1.40, 0.69, 0.81 | 133 | 158 to 165 |

`BenchmarkDeliveryPoll`, PostgreSQL `typical`, unchanged poll, 150 polls per run in
before, after, after, before order. A poll writes an audit row, so it keeps its own
transaction ID and fsync. Three of 20 runs hit the 15 second deadline during a host
stall, two of them on the base build.

| Poll | Before, median (range) | After, median (range) |
| --- | --- | --- |
| full | 53 ms (36 to 247), n=8 | 46 ms (27 to 170), n=9 |
| config-only | 75 ms (41 to 339), n=8 | 59 ms (23 to 337), n=10 |

That shows no regression. The spread is too wide to claim a gain for polls.

Lock modes with pgbench, synthetic tables, the admission statements only, median
transactions per second of three rounds:

| Clients | `ACCESS SHARE` | `ROW SHARE` (chosen) | `SHARE` |
| --- | --- | --- | --- |
| 1 | 1,082 | 1,236 | 1,151 |
| 10 | 24,054 | 14,958 | 13,209 |
| 40 | 18,939 | 17,567 | 11,228 |

The 10-client gap between the first two comes from the run order. Ten runs each in
alternating order gave 23,393 and 23,549.

With one transaction open and a `VACUUM` waiting, the next `ROW SHARE` admission took
30 ms. The next `SHARE` admission was still blocked when its 3 second limit ended.

On a server started as a standby, the new lock and read succeed and
`pg_is_in_recovery()` is true, while the old write-mode `BEGIN` fails.

Each of these edits makes a fence or admission test fail: fixing the snapshot before
the lock, dropping the maintenance table lock, dropping the lock timeout, dropping
the epoch comparison, dropping the standby check.

## Limits

- Maintenance by a binary from before this change does not wait for the open
  transactions of a newer server. Route checks leave two cases: `hikyo upgrade
  operator rotate` from an old binary, and a signed nightly-to-stable bridge to a
  release built from older code. Stop the server first.
- Nothing cancels a transaction that keeps the fence waiting, so LT12's 60 second
  bound is still open in #2086.

## Server database role (#2163)

`LOCK TABLE ... IN ROW SHARE MODE` checks table privileges only, so `UPDATE` on just
the `singleton` column is refused: without more, a server with `HIKYO_DB_RUNTIME`
cannot serve. That role now also gets `INSERT`, the narrowest right that works: the
primary key and the check on `singleton` refuse a second row. `MAINTAIN` works too, but
allows exclusive locks and leftovers from `REINDEX CONCURRENTLY`.
`TestRuntimeRoleCannotChangeSchemaOrAudit` and `TestConformancePostgresRuntimeRole`
fail without it. The column right stays for the nightly of 2026-12-24, which has the
role split with the old row lock. See the
[role split ADR](../adr/database-role-split.md#rights-of-the-servers-role).

## Open

#2086 adds the 60 second bound and the cancellation with a retryable 503. The owner
accepted the amendment in the
[signed-upgrade ADR](../adr/signed-upgrade-compatibility.md#maintenance-and-ha) on
2026-12-24.
