# Worst-case post-quantum review, 2026-12-04

This file records the recommendation the owner accepted, so the
[worst-case amendments](../adr/post-quantum-migration.md#worst-case-amendments-2026-12-04)
can be audited against it.

## Question

On 2026-12-04 the owner asked how to ensure security, and what must change,
assuming the worst case after the December 2026 reports on RSA, elliptic-curve
and post-quantum cryptanalysis.

## Recommendation as presented (verbatim decisions)

| Decision | Recommendation | Alternative |
|---|---|---|
| DEC-02, signature algorithms | **A.** Add SLH-DSA for roots only, verify-only in the product | **B.** Keep ML-DSA-65 only, which stays exposed to Tier B |
| DEC-05, defaults | **A.** Strict and hybrid by default for new installs, existing installs warned with a deadline | **B.** Keep opt-in, which leaves Tier A open on every default install |
| DEC-14, release trust | **A.** PQ verification required, with a trust anchor delivered out of band through several channels | **B.** Keep relying on Sigstore |
| DEC-13, pairing | **A.** Replace with an out-of-band code | **B.** Disable pairing until a PQ design exists |
| DEC-01, key exchange | **Keep** X25519 + ML-KEM-768 | ML-KEM-1024 adds little: a structural lattice break defeats it too, so pre-shared keys are the real hedge |

## Findings as presented

P0, forgery and recorded-data exposure:

1. Release and update path: PQ verification required, out-of-band PQ anchor
   with operator pinning, updates gated on an operator-checked digest rather
   than frozen.
2. Rotate rather than only re-encrypt: secrets in X25519 backups, secrets that
   crossed classical TLS, webhook v1 and GitHub sealed-box uploads, plus bearer
   tokens and sessions with shorter lifetimes.
3. Channel authenticity before any login: owned clients pin an ML-DSA private
   CA or use WireGuard with a pre-shared key; browsers are a residual risk.
4. Strict TLS on owned hops for new installs with an explicit downgrade; fix
   the plain-http proxy leg.

P1, long-lived signing authority:

5. Rollout authority, PKI and SSH CA move to ML-DSA; an SSH CA only once
   OpenSSH support is verified.
6. Pairing replaced with a high-entropy out-of-band code.
7. Federation alone never grants admin rights; require a factor Hikyo verifies
   over the pinned channel.

P2, Tier B hedges:

8. Hash-based signatures (SLH-DSA) for roots, verify-only, signed offline;
   LMS and XMSS avoided.
9. Pre-shared keys where Hikyo owns both ends, never hand-rolled into TLS.
10. Independent reproducible rebuilds and a second-source module check.

## Owner reply

"Let's address all findings as recommended." The owner also asked for an Opus
verifier on the result.

## Review

The first ADR draft failed an independent `claude-opus-5-5` review with 13
Important findings: pairing channel binding, the pairing Tier B and DPoP
design, webhook protocol 3 against DEC-04 (b), SLH-DSA in X.509 chains, the
Tier B claim scope, archives, browser step-up, the DEC-05 gate, DEC-14
channels and rollback, in-place annotation, exception reconciliation,
governance rows and provenance. The amended section records the repairs.

## Implementation

| Workstream | Issue |
| --- | --- |
| Release trust | #1132 |
| Strict TLS defaults and proxy leg | #1127 |
| Exposure rotation | #1652 |
| Encrypted webhook protocol 3 and protocol 1 retirement | #1128 |
| Admin step-up | #1653 |
| Pairing redesign | #1130 |
| PKI root, rollout authority, SSH CA | #1133, #1131 |
| Build inputs | #1655 |
| Owned-client channel pinning | #1654 |

Human-only steps: generate the production SLH-DSA and ML-DSA signing keys;
name ML-DSA recovery custody; publish the root-set fingerprint and confirm
it through a channel that does not rely on classical public-key authentication
(DEC-14 as amended after review); perform the rotations in the runbook.

The verbatim sections above record what was presented. Later repairs live in
the ADR and are marked there when they are review-derived.

## Status at handoff, 2026-12-05

Every pull request below is stacked on #1651 (this ADR), except #1675, which is
stacked on #1671. Nothing is merged. Each pull request has had at most three
independent Opus review rounds; findings from the final round were fixed
directly where they were small. Under the convergence rule the maintainer now
accepts each one or asks for another round.

Later on 2026-12-05 the review-derived choices, including the release trust
wording from #1663, were recorded as
[owner-confirmed](../adr/post-quantum-migration.md#review-derived-choices-owner-confirmed-2026-12-05).

| Pull request | Workstream | Final round | Open for the maintainer |
| --- | --- | --- | --- |
| #1651 | ADR amendments | 3 rounds | Accept, or a fourth round; release trust wording listed from #1663 |
| #1658 | Build inputs (#1655) | Pass | cel-go option (a) recommended; desktop pins; Apple signing after the reproducible rebuild; fail-closed module origins; advisory PR check; nightly advisory rebuild |
| #1659 | Exposure rotation, DEC-22 (#1652) | 3 rounds | Accept, or a fourth round (recommended) |
| #1662 | PKI root and rollout authority (#1133, #1131) | 3 rounds | Five decisions, including the kind rehearsal |
| #1663 | Release trust (#1132) | 3 rounds | Decisions, plus two later CodeRabbit findings (oversized environment file, nightly post-quantum floor) for a small fourth round |
| #1664 | Encrypted webhook protocol 3 (#1128) | Pass | Four decisions |
| #1670 | Pairing v2 (#1130) | Fixed in `93bc701a1` | Accept; UI screenshots still needed |
| #1671 | Strict TLS default (#1127) | Pass; wording fixed in `c0a22fd45` | Accept |
| #1673 | Admin step-up (#1653) | Fixed in `bef04439c` | Accept |
| #1675 | Owned-client pinning (#1654) | Fixed in `32328cf5a` | Accept; merge #1671 in again first |

Follow-up issues: #1665 to #1669, #1676 (operator trust condition) and #1677
(CLI reference trust flags).

### Next steps

1. Maintainer: review and merge #1651 into `dev`. It now carries every child pull request.
2. Maintainer: confirm the [#1654 review additions](../adr/post-quantum-migration.md#review-derived-choices-from-1654-pending-owner-confirmation) and the proposed amendment banners in the audit model and tenant isolation ADRs.
3. Human-only: production SLH-DSA and ML-DSA keys, recovery custody, the
   root-set fingerprint confirmation, the runbook rotations, and the kind
   rehearsal unless waived.

## Integration

On 2026-12-05 the child pull requests were merged into the #1651 branch with
signed merge commits, in this order: `dev`, #1658, #1659, #1663, #1662, #1664,
#1671, #1675, #1670, #1673. #1675 was stacked on #1671 and is retargeted to the
#1651 branch. The status table above predates this integration.

- **Migrations:** `00100` `install_profile` (#1664), `00101`
  `tls_install_profile` (#1671, the same file in #1675), `00102`
  `remote_pairing_v2` (#1670), `00103` `instance_step_up` (#1673).
- **Install-state markers: both kept.** `fresh_install` records that no root key
  wrapper existed when migration `00100` ran. `tls_default_profile` is the TLS
  policy default, raised to strict only when a fresh genesis initializes the
  hierarchy. A datastore migrated by an older release and never initialized is
  fresh for the first and keeps `compat` for the second, so one source of truth
  would change behaviour. Neither migration writes the other's column.
- **DEC-05 date:** one constant, `domain.PQCompatDegradedFrom`. Pairing keeps
  its own variable `V1Deadline`, initialized from it, because the E-01 expiry can
  end protocol v1 earlier.
- **Runbook:** the DEC-22 exposure window ends only for a hop with both hybrid
  confidentiality and server authentication that survives Tier A.
- **ADR:** the choices the #1654 review added were not in the list confirmed on
  2026-12-05; they are listed separately as pending.
- **Query pin:** the isolation run found `InstallProfile` and
  `CoordinationTransportPolicy` (new boot reads of the singleton
  `instance_identity` row) missing from the annotated-query pin, and the
  `CreateSelfConfigBinding` hash stale after it gained the `migration_version`
  column. All were reviewed and the pin regenerated from the test's output.

### Checks on the combined head, 2026-12-05

Run locally on macOS:

- `go build ./...`, `go vet ./...`, `internal/boundary`, `scripts/ci`, Go import
  formatting and golangci-lint (new and strict) pass.
- Isolation subsets (invariants, audit core, migrations and upgrades, install
  profile, TLS, remotes, step-up, webhook, rollout, self-config) pass with
  SQLite and PostgreSQL 18 after the query pin.
- The affected Go tests pass. `internal/lint` needs `CGO_ENABLED=0` here: with
  the local default its Windows vet context cannot find `windows.h`.
- The development compatibility declaration is regenerated and checks clean
  against PostgreSQL 18.
- Web typecheck passes; 2573 of 2574 unit tests passed, and the one stale
  sensitivity pin passes after review and re-pin.
- Documentation status, site verification and relative links pass.
- The full `internal/isolation` suite was not run locally; CI shards it.

### Dev landing, 2026-12-05

`ci-dev-required` refuses a dev PR that changes CI or publisher definitions.
Only #1658 does, so it was reverted from this branch with the owner's approval.
It lands on main as a separate CI-definition PR through the merge queue, and
then reaches dev through a main-to-dev backmerge. Everything else merges into
dev through #1651.

The integration recheck also corrected the runbook. Pairing protocol v2 does
not close a hop under Tier B, because its pairing code authenticates but
encrypts nothing.

### Landing, 2026-12-05

Everything in the status table has landed. The table and its next steps above
describe the state before this landing.

| Pull request | Target | Result |
| --- | --- | --- |
| #1651, carrying #1659 to #1675 | `dev` | Merged as `27232e9d5` |
| #1684, the #1658 CI definitions plus the hybridget path route from #1671 | `main` | Merged as `5b308ef07` through the merge queue |
| #1689, the main-to-dev back-merge | `dev` | Merged as `3359e3737` |
| #1690, the module origin step order check | `dev` | Merged as `44445835a` |
| #1687, the mobile drawer test fix | `dev` | This pull request |

- **Back-merge:** done by hand, because every `pull_request_target` run of
  `nightly-promote` has failed at startup since 2026-12-03, so the automatic
  back-merge never starts. Its scheduled runs still succeed. Until that is
  fixed, a same-repository merge that gives `main` real commits `dev` lacks,
  such as CI definitions or a hotfix, needs a manual back-merge. A clean
  promotion needs none: its back-merge would add only a merge commit and fail
  admission.
- **Queue flake:** the first queue run of #1684 failed on the mobile drawer
  test, which clicked the scrim at its centre under the open drawer. #1687
  fixes the test on `dev`. `main` keeps the flaky test until the next
  promotion.
- **#1690:** CodeRabbit found on #1689 that the coverage inventory checked the
  module origin step only after other normalizers had removed their own
  additions. The step must now be fourth as written.

### Remaining

1. Human-only: production SLH-DSA and ML-DSA keys, recovery custody, the
   root-set fingerprint confirmation, and the runbook rotations.
2. Owner: confirm the
   [#1654 review additions](../adr/post-quantum-migration.md#review-derived-choices-from-1654-pending-owner-confirmation)
   and the proposed amendment banners in the audit model and tenant isolation
   ADRs.
3. The kind rehearsal from #1662 was treated as waived by the owner's "get them
   merged"; run it if that was not the intent.
4. #1670 still needs its UI screenshots for the remote connection pages.
5. Fix the `nightly-promote` startup failure for `pull_request_target` runs.
6. Follow-up issues: #1665 to #1669, #1676, #1677, #1681 and #1683.
