# Handoff: pairing protocol v2 (#1130, DEC-13 amended)

## Result

New pairings use protocol v2, specified in
[pairing-v2.md](../security/pqc/pairing-v2.md): a single-use 256-bit code,
HKDF-SHA256 and HMAC-SHA256 bound to the RFC 9266 `tls-exporter` value over strict
hybrid TLS, and a mutual HMAC proof on every later directory fetch. Existing v1
connections keep working, are logged, and appear in the serving instance's
diagnostics.

## Evidence (local)

- Go: `internal/service`, `internal/app`, `internal/server`, `internal/cli`,
  `internal/pairing`, `internal/remotefetch`, `internal/audit`, `internal/authz`,
  `api` and `scripts/ops-floor` pass. `internal/isolation` passes for the pairing,
  remote, invariant, diagnostics, reencrypt and restore-drill selection, with
  PostgreSQL.
- `scripts/ci`: only the doctor findings test was run (copied out of the package,
  because the package needs bash 4.1 or newer and the host has 3.2).
- Web: pairing, remotes and sensitivity Vitest selection (90 tests), typecheck,
  and the browser pairing flow on desktop and mobile.
- Hosted CI and independent review: not run yet.

## Decisions for the owner

1. A TLS-terminating reverse proxy can no longer pair or serve paired directory
   fetches. The browser flow asserts that refusal against the shared TLS front,
   and pairs successfully with a second fixture instance that terminates strict
   TLS on its own listener (`startPairingPeer`).
2. v2 directory fetches check neither the SPKI pin nor the certificate chain. A
   TLS terminator in the middle sees the token and proof, both useless to it, and
   the fetch is refused.
3. Custom passwords, phrases and generated word phrases are removed.
4. Diagnostics report a live v1 connection as degraded from the earlier of
   `pairing.E01Expiry` (2027-05-03) and `pairing.V1Deadline` (2027-06-02).
   DEC-05 (amended) counts from the first release containing v2, so that release
   should move the second. An E-01 renewal moves the first.
5. The upgrade deletes pending v1 invitations. Both instances must run v2 to pair.
6. The locked pairing ADR banner is stale. Proposed text is in `pairing-v2.md`.
7. The response proof is a new optional `DirectoryListing.pairing_proof` member,
   because the API freeze refuses a new response header.
8. The audit event type `remote.pairing_started` is removed. The retired v1
   `start` and `finish` routes stay in the frozen contract, always refuse, and are
   audit-exempted.

## Not done

- The viewing side of a v1 connection is only logged, not reported in diagnostics.
- Before and after UI screenshots.

## Review round 1

- Migration 00100 now also drops the v1 exchanges table and the invitation
  `attempts` column. Revoking a connection clears its sealed pairing key.
- One pairing code pairs at most one remote on the requesting side too.
- Migration number 00100 collides with other open pull requests; renumber when
  merging.
- 2027-06-02 is also defined by #1662 (`CompatDegradedFrom`) and #1664
  (`protocol1DegradedAfter`); consolidate when merging.
- Check results for this round are in the pull request body.

## Review round 2

- Tier B wording: "not transmitted" now covers only the exchange between the
  instances; the claim also needs each administrator's connection to resist Tier B
  (E-23, E-24 otherwise).
- A code that already paired is refused before the redemption is sent. The claim
  at commit time still decides a race.
- The pairing-state prune clears sealed keys of expired and earlier-epoch
  connections.
- Tests added for the earlier-date choice and the 503 mapping; e2e peer cleanup,
  recovery text and the qualification test path fixed.

## Next steps

1. Review the pull request against `pairing-v2.md` and the amended DEC-13.
2. Retarget to `main` once #1651 merges.
