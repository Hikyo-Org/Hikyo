# #1691: narrowed grant-write reads

## What changed

- `writeGrantRowState` reads the exact principal, capability and scope
  (`FindGrantRows`).
- A grant write reads the grantor's instance-scope rows and its rows in the
  target's org (`CallerGrantRowsInOrg`).
- `checkTargetFootprint` reads the actor's `manage-members` rows, and only when
  the target is neither the actor nor already in the org
  (`CallerGrantRowsByCapability`). The rule and roster writers share it.
- Step-up withholding reads the full grant set only when the narrowed rows hold
  an instance-scope row that could be dropped.
- Migration 00107 adds `grants (principal_id, org_id)` and `grants (org_id)`.
  The second index is not in the issue: the per-org grant cap scanned the whole
  table on every grant write.
- PostgreSQL cannot seek through `IS NOT DISTINCT FROM`, so its exact lookup has
  one arm per `org_id` NULL case.

## Remaining work

`authorize()` still reads the caller's full grant set (`ListGrantsForPrincipal`),
about twice per org create. On SQLite this keeps one create growing from 2.7 ms
at 0 to 50 orgs to 7.9 ms at 350 to 400 orgs. Narrowing it changes the
authorization chokepoint, which the issue's proposed fix does not cover, so the
"flat from 0 to 400" acceptance is met on PostgreSQL only. A maintainer decides
whether to narrow the chokepoint in a follow-up or to accept the remainder.

The issue also asks for an independent security review before merge.
