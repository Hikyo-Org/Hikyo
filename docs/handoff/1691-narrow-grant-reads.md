# #1691: narrowed grant-write reads

## What changed

- `writeGrantRowState` reads the exact principal, capability and scope
  (`FindGrantRows`).
- A grant write reads the grantor's instance-scope rows and its rows in the
  target's org (`CallerGrantRowsInOrg`).
- `checkTargetFootprint` reads the actor's `manage-members` rows
  (`CallerGrantRowsByCapability`) for every target other than the actor, before
  any answer that depends on the target, so a missing target and a foreign one
  cost the same statements. The rule and roster writers share it, and one roster
  write reads the rows once however many principals it names.
- Step-up withholding reads the instance-scope grants only when the narrowed
  rows hold an instance-scope row that could be dropped.
- Migration 00107 adds `grants (principal_id, org_id)`, `grants (org_id)` and
  `grants (principal_id, capability, org_id)`. The last two are not in the issue:
  the per-org grant cap scanned the whole table on every grant write, and the
  capability read scanned every grant its actor holds. The capability index
  carries `org_id` so the exact dedup lookup stays one seek.
- PostgreSQL cannot seek through `IS NOT DISTINCT FROM`, so its exact lookup has
  one arm per `org_id` NULL case.

## The chokepoint read

- `authorize()` reads `ListGrantsForPrincipalInOrg`: instance-scope rows and the
  resolved chain's org (instance operations: instance scope only), under the
  same privacy, containment, restore and expiry gates as the full read.
- Rows of other orgs cannot cover anything inside a chain, so no decision
  changes.
- The protected-org marker travels on the returned rows. One marker row, with an
  empty capability, is returned whenever the full read would return any row, so
  a principal whose only grants lie elsewhere keeps the protected profile.
- The missing-scope decoy runs the same statement with the asserted org, filtered
  by the caller's own principal, so refusal work is unchanged (#1611).
- Recovery on schemas older than containment keeps the full read.

## Measurement

ms per org create, one admin, 400 orgs, buckets of 50, no `-race`:

| Engine | Before (dev) | After |
|---|---|---|
| SQLite | 7.9 to 92.2 | 3.2 to 3.9, flat |
| PostgreSQL | 45.9 to 174.7 | 30.4 to 41.9, flat (two quiet runs) |

## Non-self grants

The capability read is proportional to the `manage-members` rows the actor
holds. An org creator holds one per org, so for them it still grows: one
non-self grant took 0.9 ms at 40 orgs and 2.3 ms at 400 on SQLite, and 7.0 ms
and 7.3 ms on PostgreSQL.

## Remaining work

An independent security review before merge. Full-set grant reads remain on
paths that do not run once per granted capability (`CallerHolds`, rule
delegation, revoke, lockout).
