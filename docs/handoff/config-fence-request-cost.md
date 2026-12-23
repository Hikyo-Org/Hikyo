# Handoff: the configuration fence no longer costs a transaction per request

Status: implemented on this branch, PR to `dev`.

## Problem

`API.requireCurrentRuntime` refuses business requests on a runtime that a newer
configuration generation replaced. To compare one number it opened a complete
admitted transaction for every validated API request.

## Measured

A relay between the server and PostgreSQL 18 counts what the driver sends: one
round trip for each simple query or extended-protocol Sync. Each request goes
through the real HTTP stack on a warm connection. "After" is what
`TestConfigFenceCost` in `internal/isolation/config_fence_test.go` logs.
"Before" is the same test with the production files of `bf95c9843` put in place
through `go test -overlay`. Transactions / round trips per request:

| Instance | Request | Before | After |
|---|---|---|---|
| unmanaged | whoami | 2 / 28 | 1 / 21 |
| unmanaged | delivery, unchanged | 3 / 41 | 2 / 35 |
| unmanaged | delivery, full | 3 / 43 | 2 / 37 |
| managed | whoami | 2 / 29 | 1 / 21 |
| managed | delivery, unchanged | 3 / 42 | 2 / 35 |
| managed | delivery, full | 3 / 44 | 2 / 37 |
| managed, enrolled topology | whoami | 2 / 30 | 1 / 21 |
| managed, enrolled topology | delivery, unchanged | 3 / 43 | 2 / 35 |
| managed, enrolled topology | delivery, full | 3 / 45 | 2 / 37 |

The separate check cost 7, 8 or 9 round trips. It now costs none for a recovery
operation, one statement for delivery with a bearer credential, and 7 for every
other operation and for delivery with an ID token. SQLite has no round trips; it
saves the same transaction, with its host lock.

## What changed

1. Recovery operations (whoami, login, `listOrgs` and the rest of
   `runtimeRecoveryOperation`) ran on the last usable graph whatever the check
   said. They no longer run it.
2. `fetchDelivery` carries the check in its own first transaction, after
   admission and before any domain SQL (`SelfConfig.Fenced`,
   `store.GenerationFence`, the guards in `internal/store/tx`). A request that
   opened no transaction is checked before its answer is used. A fetch with an
   ID token is checked in a separate transaction first, because its validation
   charges the per-IP allowance that logins share.
3. Generation, topology and latest rollout are one statement on both engines.

## Guarantee

Unchanged: a request that arrives after a generation commits, on any node, is
refused or served by the new graph. The accepted window is also unchanged: a
generation can commit after the check and before the work ends. A fetch is
compared with the runtime that was active when it arrived. Refusals keep their
shape and still come before authentication; SCIM still authenticates first.

## Decided against

- A cache, or invalidation with LISTEN/NOTIFY. It weakens the guarantee on
  other nodes, and needs Marc's decision.
- One autocommit statement outside an admitted transaction. A node that
  maintenance fenced off would touch domain tables while a migration changes
  them, which [runtime fencing](661-runtime-fencing.md) excludes.
- Joining concurrent requests to one read. It gains nothing unless requests
  overlap, and one hung connection would hold up every request.
- The in-transaction check for all operations. It is only safe for an operation
  whose first effect is a `tx.Read` or `tx.Write`, or that calls
  `store.DB.SettleGeneration` before an earlier one. That is verified for
  `fetchDelivery`, the operation every workload polls.

## Left as is

MCP, workers and the other operations keep a separate check.
[#2175](https://github.com/Hikyo-Org/hikyo/pull/2175) lowers what any transaction
costs, this one included. To move another hot operation:

1. Check the condition above for every path through its handler.
2. Wrap its handler in `SelfConfig.Fenced`.
3. Skip the check for it in `requireCurrentRuntime`, next to
   `selfFencedOperation`.
4. Add it to `TestConfigFenceRefusesStaleRuntimes`.
