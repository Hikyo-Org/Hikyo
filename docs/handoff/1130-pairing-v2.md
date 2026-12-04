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
   fetches. The browser fixture models exactly that deployment, so its flow now
   asserts the refusal. The successful exchange is covered only against a direct
   listener (`internal/isolation/remote_pairing_e2e_test.go`). A browser success
   path needs a serving fixture with its own strict TLS listener.
2. v2 directory fetches check neither the SPKI pin nor the certificate chain. A
   TLS terminator in the middle sees the token and proof, both useless to it, and
   the fetch is refused.
3. Custom passwords, phrases and generated word phrases are removed.
4. `pairing.V1Deadline` is 2027-06-02. DEC-05 (amended) counts from the first
   release containing v2, so that release should move it. E-01 itself expires on
   2027-05-03 and needs its own renewal or disposition before then.
5. The upgrade deletes pending v1 invitations. Both instances must run v2 to pair.
6. The locked pairing ADR banner is stale. Proposed text is in `pairing-v2.md`.
7. The response proof is a new optional `DirectoryListing.pairing_proof` member,
   because the API freeze refuses a new response header.
8. The audit event type `remote.pairing_started` is removed. The retired v1
   `start` and `finish` routes stay in the frozen contract, always refuse, and are
   audit-exempted.

## Not done

- The viewing side of a v1 connection is only logged, not reported in diagnostics.
- The unused v1 exchanges table is retained.
- Before and after UI screenshots.

## Next steps

1. Review the pull request against `pairing-v2.md` and the amended DEC-13.
2. Retarget to `main` once #1651 merges.
