# Handoff: #1835 hold new access and credentials while an incident is open

Issue: https://github.com/Hikyo-Org/Hikyo/issues/1835. The incident list, item
names and rotation steps came earlier in #2401. The owner decided the rest on
2026-12-31. The rules are in the
[incident-containment ADR](../adr/incident-containment.md#amendment-an-open-incident-holds-new-access-and-credentials-1835).

## Contract

- `refuseUnderIncident` in `internal/service/incident_hold.go` is the one check.
  A new writer of access or of a credential must call it before it writes.
- Every grant passes it in `writeGrantRowState`, which only the host-local
  recovery command skips, by name. An empty maker is an error, not an exemption.
- `Incidents.relist` runs before a resume spends its proof. It reuses the
  enumeration of `Open`.
- No migration, no new operation and no new API field. Held writes answer the
  existing conflict; accepting an invitation answers its uniform 404 and records
  the cause `incident-hold`.

## Coverage

`internal/isolation/incident_hold_test.go`, on SQLite and PostgreSQL: each writer
under an open incident, by a responder and after closing; the area rules; renewal
and revocation; and a resume that stops for a new credential.
