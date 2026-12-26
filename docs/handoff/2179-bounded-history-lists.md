# Bounded history in the lease, approval-request and developer-credential lists

Follow-up issues: #2179 and #2180. Branch: `dunky13/wire-bounded-lists`.

## Result

- `listLeases`, `listApprovalRequests`, `listMyDeveloperCredentials` and
  `listProjectDeveloperCredentials` return every live row plus the 200 most recently
  finished ones. The optional `history_truncated` says when older rows were left out.
- `listMySessions` leaves out sessions past their idle or absolute limit, as its
  contract already said.
- Nothing is deleted, there is no migration, and `/api/v1` changes only by addition.

## How it works

- `store.FinishedHistoryLimit` is the one bound. `store.TrimFinishedHistory` cuts the
  finished rows and reports the cut, so a query must read one row past the limit.
- Leases and approval requests use two queries whose state conditions are exact
  complements. A new state must land in one of them. Never put a `LIMIT` on the live
  half.
- "Most recent" is the time a row finished: `last_transition_at` for a lease,
  `resolved_at` for a request, and the earlier of revocation and expiry for a
  developer credential. A bulk revocation also stamps credentials that expired long
  before it, which is why the earlier time counts.

## Evidence

`internal/isolation/bounded_history_test.go` seeds 5,000 finished rows per list and
checks the rows, their order and the flag over HTTP on SQLite and PostgreSQL. With
the limit lifted, every test in it fails. Leases went from 2,550,923 to 104,521 bytes.

## Remaining

- Decided by the owner on 2026-12-23: finished leases and approval requests beyond the
  200 are no longer listed. They stay in the database, but an older approval request
  has no route that reads it back. Paging can be added later without breaking
  `/api/v1`. The same bound on developer credentials was not part of that question.
- #2179: the access-request and certificate lists are capped without looking at state,
  so they can hide a row that needs action.
- #2180: listing or minting a developer credential reads the whole instance's table.
