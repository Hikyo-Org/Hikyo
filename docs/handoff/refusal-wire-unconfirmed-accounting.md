# Refusal wire tests and unconfirmed accounting

## Failure

The post-merge `ci-dev` run 42376115723 on dev `36a1c989e` failed isolation
shard (1). `TestRequestRefusalConnectionAndWorkspaceWire/postgres` reported
`auth_refusal_siblings_test.go:204: request missing from supported instance
reader` after 1.36 seconds. The package ended at 859 seconds, inside its budget,
so this was not a timeout.

## Diagnosis

- **History.** The test was added in `42a3dea49` on 2026-10-28. No isolation
  shard failed on any dev `ci-dev` run before `36a1c989e`. That covers about 60
  runs from 2026-11-03. Shard (1) passed on the #1167 merge `4c1e13e53` in 824
  seconds.
- **#1167.** It changes none of the code on this path. That includes the
  refusal middleware (`internal/server/refusal.go`), the signals owner
  (`internal/service/refusal.go`), the window writer
  (`internal/store/authn/refusal.go`), the window and sample bounds
  (`internal/audit/refusal.go`), the reader and the test helpers. Its audit
  registry change adds personal value events only. No open PR touches these
  files.
- **Local runs on PostgreSQL 18.** Alone, 30 of 30 runs passed. Under `-race`
  with `GOMAXPROCS=1`, 40 of 40 passed, and every attempt reported zero
  accounting failures. A whole-package run reached the personal value tests
  without a failure. It then hit the 40 minute local timeout chosen for it,
  before the refusal tests ran. With the repair, every refusal test passed
  twice on both engines, 72 engine subtests, and the only retry lines were the
  deliberate ones in the regression.
- **Mechanism.** The refusal middleware discards `Refusals.Record` errors by
  design. Under the
  [refusal signals ADR](../adr/auth-refusal-signals.md), `Record` has a 100 ms
  total deadline. A missed deadline is a visible, non-durable accounting failure
  in health, not a refused response. The test served each request once. It then
  asserted that the paired request's sample was retained, without checking that
  its accounting had confirmed. If one write misses the budget on a loaded
  runner, the sample is never staged and the assertion fails with exactly this
  message. This is the same assumption issue 79 corrected for the emitter
  fixture (`b52f5d564`). The CI trace does not record health, so it cannot prove
  that this attempt was the one that missed its budget.

## Repair

`confirmedRefusal` in `auth_refusal_storage_test.go` serves a refused request,
compares the health failure counter before and after, and returns the first
attempt whose accounting confirmed. Each unconfirmed attempt is logged. Three
unconfirmed attempts fail the test with the health snapshot. A confirmed attempt
whose sample is missing still fails the retention assertion.

It is applied to every test that asserts a retained sample after a runtime
`Record`:

- connection and workspace wire;
- SCIM revoked;
- revoked replay;
- failed dedicated commit;
- supported instance consumers;
- MCP revocation.

`Seal` shares the same writer and budget. `sealRefusals` seals again after a
missed deadline only, at most three times; any other error fails at once. A
retry after a lost receipt finds nothing to seal.

The revoked replay test checks the sealed count against the exact count staged
in the pending window, not against one. On PostgreSQL, a commit can land while
its receipt is lost. The unconfirmed attempt then stages too, and the request
is served again.

`TestAuthenticationRefusalWireUnconfirmedAccounting` and the blocked datastore
test still own the unconfirmed outcome. Production code is unchanged: the
deadline, writers, waiters, retry policy and worker interval are all untouched.

`TestConfirmedRefusalServesAgainAfterUnconfirmedAccounting` holds the real
writer on both engines for the first attempt. It requires at least two
attempts, one recorded failure for each attempt but the last, and a retained
sample from the last attempt. It then requires that a confirmed first attempt
is served only once. The revoked replay test requires between one count and
one count per attempt, so a request counted twice still fails when it is
served once. With the
helper bypassed, it fails on both engines with one attempt and one recorded
failure. If its attempt check is also removed, it fails at `no pending window`,
because its only sample was never staged. In the CI test, the other two requests
staged their samples, so the window was pending and only the paired sample was
missing. That gives exactly the CI message. This shows the mechanism can
produce the failure. It does not show that it did on CI.

## Falsifier

If one of these tests fails again in CI with a missing sample, and no
`refusal accounting attempt ... unconfirmed` or `refusal seal attempt ... missed
its budget` line is logged, the mechanism above was wrong. Reopen the diagnosis
from that trace.

## Follow-up: issue #1923, three misses in a row

`TestRequestRefusalMCPArtifactStatesAreSignalledUniformly/modern/postgres`
failed once on ci-dev (run 49865072373, dev `952dff92d`, isolation shard 2) with
two logged retries and `Healthy:false Failures:3 PendingSince:0 InFlight:0
Waiting:0`. CI did not log the writer error: the middleware discards it by
design. An earlier occurrence on the same service is run 48092177042 (2026-12-08,
shard 3, `TestRequestRefusalSharedNodesCountEveryCommittedUpdate/postgres`, "no
progress under bounded contention": none of 64 writes confirmed). Both are
PostgreSQL only, on the shared CI server, and in both every write in a window
missed together.

### Measured

- **Why misses repeat.** A timed-out attempt destroys its connection, and a test
  database's pool holds one. The next attempt must dial, authenticate and run
  the session hooks inside its own 100 ms. That costs about 10 ms idle and 20 ms
  under `-race`, and reaches the whole budget when the CPU is oversubscribed.
  With 36 busy loops on 12 cores and an empty pool, 4 of 40 runs missed all
  three attempts, the CI outcome. With the warm-up below, 0 of 40 had any miss.
- **The first miss was not reproduced.** Unmodified dev passed 80 of 80
  PostgreSQL runs of the issue's test with 36 busy loops on 12 cores. A full
  `internal/isolation` run (78 minutes, PostgreSQL 18, `log_checkpoints` and
  `log_lock_waits` on, every miss logged with its error and time) produced no
  budget miss outside the deliberate hold and flood tests; the server log shows
  the lock timeouts at exactly those tests.
- **What the harness does to the server.** That run saw 33 checkpoints in 78
  minutes, 21 triggered by WAL volume, each writing for 140 to 260 s and syncing
  87,000 to 119,000 files. Every PostgreSQL subtest runs `DROP SCHEMA public
  CASCADE`, recreates the schema and migrates it, so the harness keeps the
  server in checkpoint almost continuously. A local NVMe absorbs the fsyncs
  (2 to 5 s of sync time per checkpoint). Whether a hosted runner's disk turns
  them into commit stalls of 300 ms or more is the leading explanation for the
  first miss. It is not observed.

### Repair

`confirmedRefusal` and `sealRefusals` now commit one write to the refusal row
(`awaitRefusalWriter`) before every attempt. It has no accounting budget, so it
waits out a datastore stall, and it leaves a warm connection, so the budgeted
write no longer pays a dial. Budget, attempt limit and assertions are unchanged;
production code is unchanged. Setup writes that relied on one budgeted `Record`
or `Seal` use the canonical writer or `sealRefusals`. After a miss the helper
logs pool and checkpoint counters (`refusalDatastoreState`).

### Falsifier

A datastore that stays slower than 100 ms per transaction still fails after
three attempts, as intended. If this recurs, read the logged state: checkpoint
counters that moved point at the I/O explanation, a dialed-connection count that
moved at the pool, neither at something not yet found. The next step then is to
stop discarding the writer error, not to touch the budget.

Not changed on purpose: `scripts/ci/start-ci-postgres.sh` (a release-vector
pinned file) and the per-subtest schema drop, which would address checkpoint
pressure directly. Both need their own decision.
