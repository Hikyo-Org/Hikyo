# Codebase simplification pass, 2026-12-08

The pass removed code that no requirement, repository rule or second
caller needs. It cut dead code, single-caller indirection, hand-rolled
standard library code, test-only exports and redundant guards. Security
checks, input validation and size limits stayed. It took performance
gains where they came free.

## Pull requests

| PR | Base | Scope | Lines |
|---|---|---|---|
| #1739 | dev | Store reads: N+1 and two-query lookups become one query; dead store code | +446 / -466 |
| #1741 | dev | `web/`, `scripts/ci` test decoding, SQL predicate lint regexps | +366 / -1280 |
| #1740 | main | Dead fork-gate reconciler script and its CI fixture step | +32 / -344 |
| PR A (`dunky13/codebase-simplification-pass`) | dev | Go backend: server, cli, security, service, other internal packages | +1134 / -1840 |

PR A adds two bug fixes found during the pass:

- GitHub `Retry-After` overflow caused an immediate retry. It is now clamped
  in a shared `adapter.RetryAfter`.
- The operator custody file is now refused by size instead of being
  truncated at 4 MiB.

Every PR had an independent review, and every finding was fixed and
re-reviewed.

## Not run locally

The full `internal/isolation`, `internal/app` and `scripts/ci` suites
exceed the local timeout. CI covers them.

## Deferred candidates

These items were found but left unchanged. Each one is either
user-visible, contradicts a recorded decision, or is too large for a
behaviour-identical pass.

- **CLI-1:** about 240 lines of duplicated CLI command plumbing.
- **STORE-5:** about 2-2.5k lines of PostgreSQL/SQLite repository
  duplication that could share one implementation.
- **STORE-4, STORE-10:** smaller store items.
- **SVC-1, SVC-3, SVC-16, SVC-17:** service items. SVC-17 covers
  `Backup.ExportUpgrade`, which only tests use.
- **SRV-3, SRV-5, SRV-12:** server items.
- **SRV-4:** not cut. `SkipValue` accepts `1e400`, so the cut would change
  behaviour.
- **WEB-4, WEB-6, WEB-8, WEB-11, WEB-15:** web items, including the
  duplicate `useEnvironments` hooks and derive-and-reset effects in
  `Matrix.tsx`.
- **SCR-2, SCR-5, SCR-7:** script items. SCR-7 fixture bodies are pinned
  in the raw-SQL allowlist.
- **SEC-2:** test-only authz forwarders. This is a wide change across sqlc
  queries, lint and isolation tests.
- **SEC-3:** unreachable `crypto/rand.Read` error branches. These were
  left in place by choice.
- **SEC-14:** not cut, because a test uses `newSigner`.
- **Recorded decisions kept:** INT-2 (updater), INT-9 (provider ref CLI
  adoption, handoff 605), incidents work in progress (#1549), WEB-16
  (docs prototypes).

## Possible defects found, not changed

- `Backup.RecordSkip` has no production caller, so the
  `backup.export_skipped` audit event the registry promises never fires.
- `useProjectRetention` exists twice (`api/settings.ts`, `api/history.ts`)
  with the same query key. One copy lacks the transport client, which is
  likely wrong in workspace mode.
- Two further items were reported to the owner directly.

## Next steps

1. Merge the PRs in any order. #1740 needs the usual main-to-dev
   backmerge afterwards.
2. Decide on the possible defects above and open tickets for them.
3. Pick up STORE-5 and CLI-1 as separate tasks if wanted.
