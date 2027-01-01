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
- `refuseGainsUnderIncident` asks it once for each person or machine that gains access when an
  environment changes or is cloned, or a key moves: in `envChange.confirm` and `confirmWidenings`
  before the machine widening gate, in `Keys.UpdateMetadata`, and for a clone in
  `Environments.create`.
- `refuseMovesUnderIncident` asks it again for what a key move shows in an environment created later:
  creating one gives a rule on all environments nothing new, so nobody would ask then.
- `refuseTransitGains` and `Pins.Set` ask it when somebody can do or read more than before.
  `FileTargets.UpdateKeys` asks it once when a key is added, and an emptied list of transit callers counts
  as more.
- `refuseForAllUnderIncident` is for a change that opens something to everybody who holds a
  capability, such as `Keys.Reclassify` to config. It asks only for the subjects of open account
  incidents whether they gain.
- A SCIM mapping passes the person who makes it (`scimContext.maker`), so the hold judges their session.
- A sign-up is refused before the budget, next to the policy check.
- The restore drill sets `Identities.drill`, because the scratch copy of an old
  release has no incidents table.
- `narrows` decides whether a replaced rule only takes access away. It answers
  false when it cannot tell.
- `setReplacementsApart` lists a responder's machine credential as
  `consumer.adopt`, so that no resume revokes it. It trusts only what the server
  recorded: maker, time, a `credential-reset` grant from before the opening, and no
  incident against the maker that was open when the credential was made or later.
  A credential the ledger already lists to revoke stays that.
- `Incidents.relist` runs before a resume spends its proof and before a close. It reuses the
  enumeration of `Open`. Only `heldKinds` stop the resume: a kind that people can
  make without a responder must not be added there, or a suspected account could
  hold off its own containment.
- `Close` lists again in the transaction that closes (`listAgain`). SCIM,
  adapters and dynamic providers are read right before it, each in a transaction of
  its own, so a SCIM credential a responder makes in that short gap is not seen.
- No migration, no new operation and no new API field. The grant, template,
  email invitation and machine reveal routes now declare the 409 they answer. Accepting an invitation
  and signing up keep their uniform refusal and record the cause `incident-hold`.

## Coverage

`internal/isolation/incident_hold_test.go`, on SQLite and PostgreSQL: the writers
under an open incident and after closing, a responder on the shared paths, the area
rules, renewal and revocation, and the second listing. SSH certificates and
emergency access are covered in their own test files.

## 2027-01-01 follow-up

- Previewing an email invitation that an incident holds gives the same `404` as accepting it. `Preview` asks `templateHeld`, which has
  to decide as `writeGrantRowState` does for `Accept`: only a grant the person does not have yet is held.
- `SignupDoor` asks the same `signupHeld` as a sign-up and shows one that is held as paused. The Members
  panel still shows the policy as active.
- A new certificate and a new lease ask the hold twice: with the intent and again when they settle. A held
  certificate is recorded as failed, and the role of a held lease is dropped. An SSH certificate is signed
  and recorded in one transaction, so it asks once. Renewals are not held.
- `transitAccess.oldest` counts the compromise mark for encrypt, sign, hmac, verify and hmac-verify, so a
  lower bound that adds only compromised versions is not held for them. Decrypt and rewrap read such a
  version, so for them it is.
