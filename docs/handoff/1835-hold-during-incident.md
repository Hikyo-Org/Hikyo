# Handoff: #1835 hold new access and credentials while an incident is open

Issue: https://github.com/Hikyo-Org/Hikyo/issues/1835. The incident list, item
names and rotation steps came earlier in #2401. The owner decided the rest on
2026-12-31. The rules are in the
[incident-containment ADR](../adr/incident-containment.md#amendment-an-open-incident-holds-new-access-and-credentials-1835).

## Contract

- `refuseUnderIncident` in `internal/service/incident_hold.go` is the one check.
  A new writer of access or of a credential must call it before it writes.
- Every grant to a person or service account passes it in `writeGrantRowState`,
  which only the host-local recovery command skips, by name. An empty maker is an
  error, not an exemption. First-boot setup and instance connections write their
  grants elsewhere and are not held.
- A sign-up is refused before the budget, next to the policy check.
- The restore drill sets `Identities.drill`, because the scratch copy of an old
  release has no incidents table.
- `domain.Rule.Within` decides whether a replaced rule is a narrowing. It answers
  false when it cannot tell.
- `Incidents.relist` runs before a resume spends its proof. It reuses the
  enumeration of `Open`. Only `heldKinds` stop the resume: a kind that people can
  make without a responder must not be added there, or a suspected account could
  hold off its own containment.
- No migration, no new operation and no new API field. The grant, template and
  email invitation routes now declare the 409 they answer. Accepting an invitation
  and signing up keep their uniform refusal and record the cause `incident-hold`.

## Coverage

`internal/isolation/incident_hold_test.go`, on SQLite and PostgreSQL: the writers
under an open incident and after closing, a responder on the shared paths, the area
rules, renewal and revocation, and the second listing. SSH certificates and
emergency access are covered in their own test files.
