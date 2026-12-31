# Handoff: #1831 SCIM deactivation ends all access in the organisation

Issue: https://github.com/Hikyo-Org/Hikyo/issues/1831. The owner decided on
2026-12-31 that switching a person off removes all their access in that
organisation. The account and its sessions stay.

## Contract

- `SCIM.deprovision` is the one path for `active: false`, DELETE, and creating
  an already inactive user for an existing account.
- `releaseArgs.manual` lets the shared release algorithm also release the origins
  people put on grants. Lockout retention therefore applies to them too.
- `SCIM.endGivenAccess` deletes access rules, revokes temporary access, cancels
  open requests and unbinds email invitations. The invitation stays listed and no
  event names it, so nobody learns which account an address belongs to. It must not call `revokeRule`,
  which ends the person's sessions in every organisation.
- Another active SCIM user of the same account in the same binding keeps
  everything given by hand. An active user in a second binding does not.
- `scim-user.end-access` is an internal operation at environment level, because
  an access request can only be resolved with a proof for its environment. It
  has no route.
- Nothing raises `manual_grants_remain` any more. The state stays in the API and
  the database for users that an earlier version deactivated.

No migration and no change to the API contract, only its descriptions.

## Coverage

`internal/isolation/scim_deactivate_access_test.go` runs on SQLite and
PostgreSQL: all kinds of access with the same session before and after,
temporary access, a second active user, DELETE after an earlier deactivation, and
the last member manager.

## Remaining

- The release notes need one line: an upgrade does not remove what an earlier
  deactivation left. The upgrade guide and the SCIM page explain it.
