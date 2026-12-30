# Owned-client post-quantum pinning and dual chains (#1654)

Status: **implemented, PR #1675 open, not merged.** Independent review, green
hosted CI and owner confirmation of DEC-23 are outstanding.

Branch `dunky13/owned-client-pq-pinning`, stacked on
`dunky13/tls-strict-default-profile` (PR #1671, merged in at `3b5c78b73`).
Merge #1671 first. If it changes, merge its branch into this one with
`git merge --signoff -S`; do not rebase.

**Update 2026-12-30.** PR #1675 is merged and the owner confirmed DEC-23 and the
choices under "Owner decisions" as built
([amendment 3](../adr/post-quantum-migration.md#owner-decisions-of-2026-12-30)).
The status above and the "pending" wording below are the record of 2026-12-04.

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
- No datastore migration; this change takes no number.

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
3. `system-ca` and the operator's classical bundles stay accepted under strict.
   Refusing would break every public-CA install. Now registered in the narrowed
   E-20 (owner Marc Went, expiry 2027-06-02); confirm or reject (ADR pending
   item 12). The CLI and operator report them `degraded`.
4. An ML-DSA-65 leaf SPKI pin is accepted under strict. DEC-23 and E-20 now name
   it as a third route; confirm (ADR pending items 10 and 11, the latter for the
   chain-selection rule).
5. Client degraded state is immediate, local and unaudited, and there is no
   `hikyo doctor` finding: doctor reports server state, and the server cannot see
   a client's pin. The CLI profile downgrade from #1671 is local the same way.
6. DEC-23 fixes the chain selection by ClientHello, so an ML-DSA chain on a name
   shared with `compat` classical pins breaks those pins; they must be
   re-established, or the ML-DSA chain given its own name. A separate name does
   not help clients that dial an IP address the ML-DSA chain also covers: they
   send no server name.
7. The operator refuses any non-certificate PEM block, in classical bundles too.
   An existing `HikyoInstance` with a stray block stops syncing after upgrade.

## Residuals

- Paired remotes keep classical pins until the DEC-13 redesign. A PQ chain on the
  name a peer dials breaks them, as it breaks classical CLI pins and Go
  `system-ca` clients on that name. Use a separate DNS name, and keep shared IP
  addresses out of the ML-DSA certificate.
- Without a server name the listener matches the ML-DSA chain against its local
  address. Behind NAT or a TCP load balancer a client dialing an IP address gets
  the classical chain, so `pq-ca` fails closed there.
- The operator's `degraded` state is a log line, not a status condition: one
  would need a new type in the closed condition set, which is also projected into
  the delivery-target report sent to the server. Tracked in
  [#1676](https://github.com/Hikyo-Org/Hikyo/issues/1676).
- `cli-reference.mdx` does not document the trust flags. Tracked in
  [#1677](https://github.com/Hikyo-Org/Hikyo/issues/1677).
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

Local macOS runs. Results for the first head (2026-12-04, before the #1671 merge):

- `go build ./...`, `go vet ./...`: pass.
- Full `go test -p 2 ./...` before the boundary fix: all other packages passed;
  `internal/boundary` and one TLS consumer test failed and were fixed and rerun
  (pass); `internal/app`, `internal/isolation` and `internal/lint` hit the
  default 10 minute timeout; `scripts/ci` refused macOS bash 3.2.
- `internal/app` complete with `-timeout=45m`: pass (648 s).
- `internal/lint` complete at `f6a053276`: pass (453 s).
- Full `internal/isolation` and `scripts/ci`: not completed locally.

At the last read of `c0f8e79fd`, 11 hosted checks had passed, including golangci
on new code, and `repository invariants` was still pending.

Independent Opus review round 1 of `c0f8e79fd`: FAIL (3 Important, 6 Nit,
1 pre-existing). I1, I2, I3 and N1 to N6 are addressed on this branch. The
pre-existing P1 (`cli-reference.mdx` lacks the trust flags) is not (#1677).

Round 2 of `30e59fe03`: FAIL (1 Important, 3 Nit, plus pre-existing stale
citations). Repaired: damaged PEM blocks are refused by the operator and by
`ParsePQAnchors`, the shared-name wording, the DEC-23 opening sentence and the
citations. The status condition (#1676) and the CLI reference (#1677) are
tracked as issues.

Round 3 of `a626f3b22`: FAIL (1 Important). A block whose BEGIN line was
damaged (four dashes, or a tab) escaped the BEGIN count, so the operator dropped
an ML-DSA root and fell back to classical trust. `PEMBlocks` now also requires
the END marker count to match. New short-dash and tab cases fail without the
fix and pass with it. This was the third round, so the maintainer decides
whether to accept the PR.

Local runs at `3643bd1c0`:

- `go build ./...`, and `go vet` on the packages below plus `app`, `isolation`
  and `tlstest`: pass.
- `operator/...`, `tlspolicy`, `cli`, `clienttrust`: pass.
- `app` TLS subset: pass.
- `isolation` subset (`TLS|CLISystemCA|Downgrade|Consumer`) on SQLite and
  PostgreSQL 18.7, including both
  `TestRequestRefusalCommitProxyPreservesTLSRequirement` subtests: pass.
- Doc status: pass.
- Not run locally: full `app`, full `isolation`, `lint`, `scripts/ci` and
  golangci.

Local runs at `9166c6dfe` (repairs plus the #1671 merge), no failures:

- `go build ./...`, and `go vet` on the packages below plus `isolation` and
  `tlstest`: pass.
- `cli`, `clienttrust`, `tlspolicy`, `operator/...`, `config`, `pki`,
  `boundary`, `runtimeconfig`: pass.
- `app` TLS subset: pass.
- `isolation` subset (`TLS|CLISystemCA|Downgrade|Consumer`) on SQLite and
  PostgreSQL 18.7: pass.
- Not rerun locally: full `app`, full `isolation`, `lint`, `scripts/ci` and
  golangci.
- Added afterwards: tests for the shared-name warning and for the compat bundle
  field in the refusal; they, `go vet` on `app` and `cli`, and doc status pass.

## Next steps

1. Independent review round 3, the final one.
2. Hosted CI on the new head.
3. Merge #1671 first; if it moves, merge its branch into this one.
4. Owner confirmation of DEC-23 and the decisions above.
