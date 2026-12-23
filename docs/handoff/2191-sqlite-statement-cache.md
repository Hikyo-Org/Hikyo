# SQLite statement cache and account lookups (#2191)

## Result

- `internal/store/sqlite_statements.go` wraps the modernc SQLite driver and keeps up to 256 idle prepared statements per connection. The plain driver parsed and planned every statement on every call.
- The read pool keeps all four connections open. `database/sql` keeps two idle connections by default, and a new connection reads the whole schema again.
- Nine SQLite queries that filter on active principals use a correlated `EXISTS`. SQLite read every principal for one account lookup with `IN (SELECT ...)`. `WorkloadPinState` uses `CROSS JOIN` to start from the pin.
- PostgreSQL queries did not change. pgx already keeps prepared statements, and its planner turns the `IN` filter into an index lookup.

Before and after numbers are in the pull request.

## Rules to keep

- A statement must leave the cache while it runs. Two result sets on one native statement corrupt each other and can hang.
- A statement that failed is dropped, never kept.
- A new cache needs an entry in the cache registry (invariant 12), and a changed annotated query needs a new hash in `internal/isolation/testdata/annotated_queries.json` (invariant 13). The pre-push hook does not run either check. `scripts/ci/static-invariants.sh` does.
- Measure SQLite on Linux. On macOS, releasing the WAL read lock took about 100 us per read and hid the real cost.

## Checked and rejected

- **The newline that sqlc adds makes the driver parse twice:** false, measured equal.
- **Kept `PRAGMA` statements return old values:** false, SQLite expires them.
- **Large publishes and imports (1000 keys):** no measurable gain from this change. The time is spread over inserts, encryption and validation. The storage check, about 20 percent of a publish in the profile, is handled separately.

## Remaining work

- About 137 of 1372 SQLite queries still scan a table or a whole index. Most serve rare administration or restore work on small tables. The adapter effects scan, which grows with use, is handled in its own change with a migration.
- Each delivery poll commits an audit row with `synchronous=FULL`, so SQLite poll throughput is bounded by the disk's flush time. That is the accepted durability policy, not a defect.
- One early parallel benchmark run failed while the host was stalled, and its error text was not kept. 62 later runs passed.
