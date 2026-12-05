# Owned-client post-quantum pinning and dual chains (#1654)

Status: **implemented, PR #1675 open, not merged.** Independent review, green
hosted CI and owner confirmation of DEC-23 are outstanding.

Branch `dunky13/owned-client-pq-pinning`, stacked on
`dunky13/tls-strict-default-profile` (PR #1671, merged in at `3b5c78b73`).
Merge #1671 first. If it changes, merge its branch into this one with
`git merge --signoff -S`; do not rebase.

Threat model: classical asymmetric keys are forgeable, ML-KEM and ML-DSA hold.
Decision: DEC-23 of the [post-quantum migration ADR](../adr/post-quantum-migration.md),
review-derived and **pending owner confirmation**.

## What changed

- Listener: optional second ML-DSA-65 pair (`HIKYO_TLS_PQ_CERT_FILE` and
  `_KEY_FILE`, node values `HIKYO_TLS_PQ_CERT_PEM` and `_KEY_PEM`), selected per
  ClientHello with `SupportsCertificate`.
- CLI: trust mode `pq-ca` (`ca_pem`, `--ca-file`); `strict` refuses a classical
  SPKI pin at handshake and at interactive establishment; `compat` classical pins
  print a `degraded` warning once per command.
- Operator client: a `caBundle` of only ML-DSA-65 roots requires a pure
  ML-DSA-65 chain; otherwise classical, logged `degraded` once per instance URL.
- Shared checks in `internal/tlspolicy/pq.go`, including the certificate path
  walk that `internal/pki` now calls. Test chains in `internal/tlstest`.
- `internal/config` is a leaf package: managed validation refuses a classical
  leaf; the full chain walk runs when the listener generation is built.
- Docs: configuration, contexts, operator and managed configuration pages,
  transport policy, CLI trust operations, API/CLI ADR note.
- No datastore migration. Open branches for #1664, #1670, #1671 and #1662 all
  claim migration 00100; this change takes no number.

## Owner decisions

1. DEC-23 is still pending confirmation (item 4 of the ADR's pending list).
2. Existing pins keep working, degraded, in `compat`, which covers every entry
   without a recorded profile. The exception is an entry that explicitly records
   `strict` (a #1127 bundle opt-in, or the unmerged #1671 default) with a
   classical leaf: it is now refused. #1654 says that path "must refuse classical
   leaves in strict mode" and DEC-23 states no carve-out. **Highest impact:** a
   newly imported provisioned bundle without `tls_profile` is `strict` (#1671),
   so ephemeral CI runners with a classical `spki_pin` bundle are refused until
   the bundle says `"tls_profile": "compat"`.
3. `system-ca` under strict still accepts classical chains. Refusing it would
   break every public-CA install. Recommendation: keep until public CAs issue
   ML-DSA, and record it as part of E-18 or E-20.
4. An ML-DSA-65 leaf SPKI pin is accepted under strict. E-20 says pin-based
   clients carry no authenticity claim; confirm whether a PQ leaf pin may.
5. Client degraded state is immediate, local and unaudited, and there is no
   `hikyo doctor` finding: doctor reports server state, and the server cannot see
   a client's pin. The CLI profile downgrade from #1671 is local the same way.
6. DEC-23 fixes the chain selection by ClientHello, so an ML-DSA chain on a name
   shared with `compat` classical pins breaks those pins; they must be
   re-established, or the ML-DSA chain given its own name.

## Residuals

- Paired remotes keep classical pins until the DEC-13 redesign. A PQ chain on the
  name a peer dials breaks them, as it breaks classical CLI pins and Go
  `system-ca` clients on that name. Use a separate DNS name.
- Controlled Helm rollout (`internal/configrollout`, `rollout-admission.yaml`)
  does not manage the PQ pair.
- `HIKYO_NODE_OVERRIDES` is capped at 65536 bytes, which limits ML-DSA chains
  across many nodes.
- WireGuard with a pre-shared key is documented only.
- Removing the PQ pair is a node configuration change with no dedicated
  downgrade event.
- Older CLI releases cannot read a trust store with a `pq-ca` entry (fail closed).
- A `pq-ca` probe against a classical-only server reports a connection failure
  that carries the TLS error, not a dedicated refusal message.
- Desktop app trust is unchanged.

## Evidence

Local macOS runs, 2026-12-04, without `HIKYO_TEST_POSTGRES_DSN`:

- `go build ./...`, `go vet ./...`: pass.
- Full `go test -p 2 ./...` before the boundary fix: all other packages passed;
  `internal/boundary` and one TLS consumer test failed and were fixed and rerun
  (pass); `internal/app`, `internal/isolation` and `internal/lint` hit the
  default 10 minute timeout; `scripts/ci` refused macOS bash 3.2.
- `internal/app` complete with `-timeout=45m`: pass (648 s).
- `internal/isolation`: only the TLS, downgrade and consumer subsets ran to
  completion (pass). The full rerun was stopped at the 2 hour background limit.
- `scripts/ci`: not completed locally.
- PostgreSQL subtests: skipped (no DSN).
- `check-doc-status.mjs --check`: pass.
- The runs above predate the #1671 merge and the review fixes.
- `internal/lint` complete at `f6a053276`: pass (453 s).
- golangci new-code ratchet at `f6a053276`: 3 findings, fixed in `cdcd23113`,
  not rerun locally. The local hook only verifies signatures.
- After the merge and review fixes: `cli`, `clienttrust`, `tlspolicy`,
  `operator/...`, `config`, `pki`, `boundary`, `runtimeconfig`, TLS subsets of
  `app` and `isolation`, build, vet and doc status: pass.
- CodeRabbit's seven findings on the first head: addressed in `cdcd23113`;
  threads not replied to.

## Next steps

1. Independent Standards and Spec review.
2. Hosted CI on the head, including full `internal/isolation`, `scripts/ci`,
   PostgreSQL and golangci.
3. Merge #1671 first; if it moves, merge its branch into this one.
4. Owner confirmation of DEC-23 and the decisions above.
