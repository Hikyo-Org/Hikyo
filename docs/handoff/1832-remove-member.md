# Handoff: remove an organisation member in one operation (#1832)

## Result

`DELETE /api/v1/orgs/{org}/members/{principal}` (API revision 23) removes a member in one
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
  sorted pass.
- Audit: no new event type. One `grant.revoked`, `rule.revoked`, `access.revoked`,
  `access.cancelled`, `identity.developer_credential_revoked` or `personal_value.holders_read` per
  item, all in the organisation's trail. `access.cancelled` gains an optional `target_principal`.
- Two reads span the organisation's projects, which the SQL predicate check cannot prove:
  `ListActiveAccessRequestsInOrg` and `PersonalValuesHeldInOrg`. Both bind the proof's `org_id`, state
  a reason and are pinned in `internal/isolation/testdata/annotated_queries.json`.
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

## Open decisions for the maintainer

1. Scope session and developer-credential ending to the organisation. This needs a human-auth ADR
   amendment. Recommendation: keep the current rule here and decide it separately.
2. Delete personal values at removal instead of after 14 days. Recommendation: keep the ADR's rule.
3. A manager without `read` who removes someone with temporary access is told that such access
   exists somewhere they cannot read. The alternative is a refusal without a reason. Recommendation:
   keep the reason; an organisation manager can grant themselves `read`.

## Evidence

- `go test ./internal/isolation -run 'TestRemoveMember|TestAccessMemberRemoveCLI$'` on SQLite and
  PostgreSQL 18: everything ended in one organisation with a grant in a second one intact, rollback
  on a failure at the last write, refusals, two managers leaving at once, temporary access, and the
  real CLI removing its own caller.
- `RemoveMemberDialog.test.tsx`: the page refreshes only when something may have changed, and a failed attempt
  offers only Close, so a second one starts from the refreshed list.
- `Members.email-invite.test.tsx`: moving to another organisation drops an open removal.
- Stories `RemoveMember`, `RemoveMemberResult`, `RemoveMemberResultPhone`, `RemoveMemberRefused`,
  `RemoveMemberAlreadyGone`, `RemoveYourself`; flow
  `members.spec.ts`, "invites a member who establishes a credential and signs in, resets it, then
  removes the member".
