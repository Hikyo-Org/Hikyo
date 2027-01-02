# Handoff: remove an organisation member in one operation (#1832)

## Result

`DELETE /api/v1/orgs/{org}/members/{principal}` (API revision 25) removes a member in one
transaction. `hikyo access member remove` at organisation scope and **Members → Remove member**
both call it. Before, the CLI looped over single revocations: the first one ended the caller's own
session, so removing yourself stopped after one grant, and access rules were never touched.

One removal revokes the member's grants at every scope in the organisation, access rules, temporary
access and developer credentials, cancels their open access requests, and ends their sessions. The
answer holds counts and the personal values left behind, by key, project and environment.

## Rules it follows

- Grants, rules and temporary access are authorized under the operations that revoke them alone,
  before the first write. Developer credentials need no authority of their own (`manage-identities`
  is not checked): any single revocation already ends them. When open requests are
  all it finds, sessions and developer credentials stay: cancelling a request never ended them. A
  person whose only item here is a developer credential, held under an instance grant, is not a member;
  ending that credential alone still needs `manage-identities`. The one new authority is
  `member.cancel-access-request` (`manage-members@project`): only the requester could cancel an open
  request before.
- A SCIM, structural or lockout-retention origin, or the last `manage-members` holder, refuses the
  whole removal. Approved temporary access needs `read` in its environment, as `access.revoke` does.
- Locks: the target and, when the target manages members, every manager of the organisation, in one
  sorted pass. Every SCIM release (a user, members leaving a group, and deleting a group, mapping or
  connection) now locks the people it releases, and all managers when it releases one, in the same
  order, and so does revoking one `manage-members` grant of the organisation or the instance by hand
  (one of a project locks only its holder). Before, one of them and a removal could deadlock, and
  PostgreSQL ended one side. Other writers can still meet that way and are retried, for example a new manager that ends a lockout retention, and a deleted key or project
  whose access rules belong to two managers.
- Audit events of developer credentials and of personal values in one environment are written as one
  batch on PostgreSQL.
- Audit: no new event type. One `grant.revoked`, `rule.revoked`, `access.revoked`,
  `access.cancelled`, `identity.developer_credential_revoked` or `personal_value.holders_read` per
  item, all in the organisation's trail. `access.cancelled` gains an optional `target_principal`.
- Two reads span the organisation's projects, which the SQL predicate check cannot prove:
  `ListActiveAccessRequestsInOrg` and `PersonalValuesHeldInOrg`. Both bind the proof's `org_id`. As
  `docs/adr/generated-boundaries.md` prescribes, they carry no scope annotation and are pinned under
  `scoped_queries` in `internal/lint/testdata/reviewed_pins.json`, with the test that proves the bound.
- A workspace session is refused: the answer locates personal values, which that session may never
  learn.
- Personal values are not deleted. The personal-values ADR suspends them when access ends and deletes
  them 14 days later unless access returns; an administrator can delete one sooner.

## Limits

- A project address and `--instance-scope` keep the loop: membership is an organisation fact. When
  the project comes from the environment, a pin file or a context, the CLI says that only that
  project's grants were revoked.
- Instance-scope grants are outside the operation, so an instance administrator keeps their inherited
  access.
- A pending email invitation is not cancelled. The server never tells an administrator whether an
  address matched an account, so linking the two here would disclose it.
- Sessions end on the whole instance, and developer credentials in other organisations stop working,
  because the human-auth ADR advances one session generation per person on any revocation. Grants in
  other organisations stay.

## Decisions

Decided by the maintainer on 2026-12-22:

1. Keep the current rule: a removal ends sessions and developer credentials on the whole instance.
   Scoping that to the organisation needs a human-auth ADR amendment, which is deferred, not accepted.
   The proposed text is in the description of pull request #2132.
2. Keep the personal-values ADR's 14-day rule. A removal does not delete personal values.
3. Keep the reason in the refusal when a manager without `read` removes someone with temporary access.
4. Pin the two reads across the organisation's projects through the existing reviewed-pin route. No ADR
   changes.

## Evidence

- `go test ./internal/isolation -run 'TestRemoveMember|TestAccessMemberRemoveCLI$'` on SQLite and
  PostgreSQL 18: everything ended in one organisation with a grant in a second one intact, rollback
  on a failure at the last write, refusals, two managers leaving at once, temporary access, and the
  real CLI removing its own caller. `TestRemoveMemberReadsStopAtTheOrg` calls both pinned reads for a
  person with data in two organisations, and fails for either read without its `org_id` bound.
  `TestRemoveMemberUnderRowLevelSecurity` removes a member over the restricted PostgreSQL login that
  row-level security binds.
- `TestSCIMReleaseLocksMembersInOneOrder` and `TestSCIMReleaseLocksManagersInOneOrder` cover the lock
  order of the SCIM releases, and every case fails without the single lock pass.
  `TestGrantRevokeLocksManagersInOneOrder` does the same for revoking one `manage-members` grant.
- `RemoveMemberDialog.test.tsx`: the page refreshes only when something may have changed, and a failed attempt
  offers only Close, so a second one starts from the refreshed list.
- `Members.email-invite.test.tsx`: moving to another organisation drops an open removal.
- Stories `RemoveMember`, `RemoveMemberResult`, `RemoveMemberResultPhone`, `RemoveMemberRefused`,
  `RemoveMemberAlreadyGone`, `RemoveYourself`; flow
  `members.spec.ts`, "invites a member who establishes a credential and signs in, resets it, then
  removes the member".

## 2027-01-01 follow-up (#2466)

- A removal now also withdraws the person's pending email invitations to the organisation, in the same
  transaction, also when the person is contained or restricted. It unbinds their account from them, as a
  SCIM deactivation does (#1831). This replaces the residual above that says a pending email invitation is
  not cancelled.
- The rows stay listed, and no answer or event names them: the server still never tells an administrator
  whether an address matched an account.
- New tests: pending invitations withdrawn without showing it, and a rollback on a failure before, at and
  after that withdrawal. This replaces the rollback at the last write.

## 2026-12-23 amendment of the human-auth ADR

- A removal now follows the human-auth ADR amendment of 2026-12-23, which supersedes decision 1 above. It
  ends the person's sessions when the caller may: when you remove yourself, when you manage members on the
  instance, or when you administer every other organisation the person belongs to and they hold no
  instance-wide grant. Then developer credentials in other organisations stop working too. Otherwise both
  stay. Grants in other organisations always stay. This replaces the residual above that says sessions end
  on the whole instance.
- Removal ends every delegation of the person in the organisation. This replaces the rule above that says any
  single revocation already ends their developer credentials.
