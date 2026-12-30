# #1124: post-quantum contract draft handoff

Written 2026-11-02, revised the same day after review and after the owner's
decision. It records what the draft
contract delivers and what it does not prove, as of that date; it is evidence for
one draft, not a live status board. The source pin is in the
[contract README](../security/pqc/README.md#source-pin).

## Result

[#1124](https://github.com/Hikyo-Org/Hikyo/issues/1124) asks for an
owner-approvable contract so dependent implementers need not invent
cryptographic policy. This draft supplies the documents. On 2026-11-02 the owner
accepted DEC-01 to DEC-20 as recommended, replying "As recommended" to the register
at `383290434d2cf614cd8aa31600c1f79d1e53f4d7` after being told its final repairs were not re-reviewed. Maintainer security approval
of this text followed the same day at `27a16c276`. **Four ADR amendments are recorded as banners that are not owner-locked** (encryption model, threat model recording-adversary class, signed upgrade compatibility backup custody, API and CLI trust-store field), each operative only when the implementation it names merges, so
nothing here is operative yet. The other proposed amendments are HOLD. The issue may close only after those gates or an explicit scoped owner
disposition.

| File | Content |
| --- | --- |
| [README](../security/pqc/README.md) | Entry point, source pin, claim rules |
| [Inventory](../security/pqc/inventory.md) | 32 boundaries (I01 to I32), census, trace, bounds |
| [Profiles](../security/pqc/profiles.md) | Two claims, strength, parameters, bounds, symmetric floor, profiles, composition |
| [Migration](../security/pqc/migration.md) | Ladder, keys, mixed paths, retirement, floor, recovery, dispositions, exceptions E-01 to E-22 |
| [Qualification](../security/pqc/qualification.md) | Test matrix, scope, estimates, critical path |
| [Proposed ADR](../adr/post-quantum-migration.md) | Register DEC-01 to DEC-20, waiver, governance route, proposed amendments; locked ADRs changed only by the recorded banners |

Owner decisions of 2026-11-02 and the amendment route are recorded once, in the
[ADR](../adr/post-quantum-migration.md#owner-decisions-already-made-2026-11-02).

**Update 2026-11-04.** The owner superseded the "draft, not merge-ready" hold: merge
to `dev` is authorized once required checks are green, bottom-up, and publication in
the next nightly is accepted. That instruction is the security approval for each PR's final
reviewed head, except #1172, which that authorization held back. Merging this PR makes nothing operative; a banner
whose trigger is the #1126 or #1127 implementation becomes operative when #1158 or #1156
merges, although those tickets stay open. Decisions still
open are listed in the #1123 ledger, `1123-post-quantum-program.md`.

**Update 2026-12-30.** The owner accepted the key identifiers and exception
terms of each surface as built, as the scoped disposition that closes #1124
([amendments 1 and 2](../adr/post-quantum-migration.md#owner-decisions-of-2026-12-30)).
Later work stays with [#1123](https://github.com/Hikyo-Org/Hikyo/issues/1123).

## What the maintainer approval covered

Marc Went, the owner and sole maintainer, approved the contract text at
`27a16c276` on 2026-11-02 as policy: the inventory including its data-flow trace,
profiles, migration including the exception register, qualification, and the ADR
register with its proposed amendments. That is the maintainer review of "the
data-flow and exception matrix" that #1124's validation section asks for, given by
the one person who is both owner and maintainer, so it is not independent human
review. It did not cover any implementation, key, provider action, release or
locked-ADR edit. Later edits to the contract files change status wording only,
except the 2026-11-04 recheck notes (README source pin, inventory rows I27 and I31 and
the I31 introduction, the `scripts/ci` census class, one line reference and one Helm chart
sentence in migration), which record
changes on `dev` and alter no parameter, decision or exception. The owner's 2026-11-04
decisions are separate and do change the register: DEC-10 amended, E-22 added, E-19 widened,
and the stale-node row in the profiles and qualification matrix replaced. The 2026-11-02
approval does not cover them; package v0.7 records them.

## Acceptance criteria map

| # | #1124 criterion | Answered in | Status |
| --- | --- | --- | --- |
| 1 | Inventory fields and listed surfaces | [Inventory](../security/pqc/inventory.md): boundaries table (purpose, parameters, custody, lifetime, horizon, recovery, provenance), trace table (writers, readers, verifiers), bounds, census | Drafted. The matrix is inside the text the owner approved as maintainer at `27a16c276` (see [what the approval covered](#what-the-maintainer-approval-covered)); no second human reviewed it |
| 2 | Confidentiality and authenticity separate; strength; compliance | [Profiles](../security/pqc/profiles.md#two-claims-defined-separately), [strength](../security/pqc/profiles.md#required-strength-and-compliance-obligations); DEC-01, 02 | Proposal; HOLD |
| 3 | Parameter sets, encodings, fingerprints, domain separation, size maxima, identifiers, vectors, errors, maintenance | Profiles: parameters, encodings, bounds, vectors and errata; DEC-01, 02, 07, 08, 09 | Proposal; HOLD |
| 4 | Symmetric retention and assumptions; PQ versus FIPS | [Profiles: symmetric floor](../security/pqc/profiles.md#symmetric-floor-and-assumptions); DEC-04 | Proposal; usage cap NOTRUN |
| 5 | Compatibility and strict profiles | [Profiles](../security/pqc/profiles.md#compatibility-and-strict-profiles); DEC-05, 06, 10 | Proposal; HOLD |
| 6 | Reader-first rollout, keys, retirement, floor, history, recovery, mixed-path refusal | [Migration](../security/pqc/migration.md); DEC-11, 12 | Proposal; HOLD |
| 7 | Signature composition and stripping | [Profiles](../security/pqc/profiles.md#signature-composition-and-stripping-resistance-dec-03); DEC-03 | Proposal; HOLD |
| 8 | Dispositions: SRP/DPoP, release root, Sigstore, SSH, federation, authenticators, custody | [Migration](../security/pqc/migration.md#dispositions-dec-13-to-dec-16-dec-19-dec-20); DEC-12 to DEC-16, 19, 20 | Proposal; HOLD |
| 9 | ADR amendments, decisions, evidence; #26/#79 recheck | [ADR](../adr/post-quantum-migration.md) | Owner decisions and security approval recorded; four amendments recorded as banners (not owner-locked), the rest HOLD |
| 10 | Test matrix; scope, effort, critical path; unresolved choices | [Qualification](../security/pqc/qualification.md) | Drafted; estimates are estimates |
| 11 | Commit approved inventory, ADRs and handoff with receipts | This handoff and the files above | Not yet: the remaining proposed amendments are outstanding |

## State on 2026-11-02

Rechecked with `gh`. PRs
[#1138](https://github.com/Hikyo-Org/Hikyo/pull/1138) and
[#1139](https://github.com/Hikyo-Org/Hikyo/pull/1139) are merged into the base;
[#1140](https://github.com/Hikyo-Org/Hikyo/pull/1140) (release trust sync) is open
and not a draft; [#1137](https://github.com/Hikyo-Org/Hikyo/pull/1137) and
[#1113](https://github.com/Hikyo-Org/Hikyo/pull/1113) are open drafts;
[#1141](https://github.com/Hikyo-Org/Hikyo/pull/1141) (PKI ML-DSA proposal) and
[#1148](https://github.com/Hikyo-Org/Hikyo/pull/1148) are open drafts. Issues
#1123, #1124 and #1126 to #1135 are open and unassigned. None of those PRs is PQ
acceptance and this package amends none. #26 is closed; #79 and #527 are open;
the release-governance recheck is recorded in the ADR.

## Evidence by class (2026-11-02)

| Class | Status |
| --- | --- |
| Source inspection | Performed at the pin: `rg` census (search 1: 179 non-test Go files; search 2 for SDK-owned TLS and search 3 for `chart`, `deploy` and `install`, and searches 5 and 6 for release tooling and source supply chain, added after review; completeness beyond these searches is not claimed), per-row checks of constants and constructors, Go 1.27.3 standard library, age v1.3.2, `filippo.io/hpke` v0.4.0, `x/crypto/ssh` v0.58.0, `go-webauthn` v0.18.2, `go-jose` v4.1.6, sigstore v1.11.1, vendored gitleaks rule |
| Local checks | New Markdown: no em-dash, no machine-local path, no task-list checkbox under `docs/adr`, relative links and anchors resolve. `scripts/ci/check-doc-status.mjs --check` and `check-doc-status_test.sh` pass. `scripts/ci/fast-feedback.sh --plan --working-tree` selects no lanes for these paths. Docs site verify results are in the PR description |
| Independent review | Independent Standards, Spec and adversarial security reviews ran on earlier unpublished candidates. Confirmed findings were repaired by narrowing claims, registering gaps or stating child requirements; the last repairs were not re-reviewed. Final coverage is in the PR description. Maintainer security approval of the text at `27a16c276` is recorded (scope below); independent human security review: NOTRUN |
| Cross-provider review | SKIPPED by explicit owner instruction (see ADR); not CLEAN |
| Hosted CI | NOTRUN for this revision |
| Tests, handshakes, vectors, fuzz, measurements, both-engine drills | NOTRUN. Sizes are source constants or arithmetic; estimates are labelled |
| Provider, artifact, runtime | NOTRUN. No key was generated and no provider action taken |
| UI | SKIPPED: no rendered UI change |

## Primary documents

Fetched 2026-11-02; the web tool returns a model-made summary of HTML pages, so
"read" means that summary unless noted.

| Document | What was read | Not read |
| --- | --- | --- |
| Go 1.27 release notes | ML-DSA package, x509 and TLS ML-DSA support, `MLKEM1024`, `CurvePreferences` and GODEBUG notes | Full text |
| NIST IR 8547 (final, October 2026) | Landing page and the full PDF body text, extracted locally from the retrieved file: Tables 1 to 8, sec 3.2, sec 4.1 (deprecate after 2030, disallow after 2035; EO 14412 and OMB M-26-15 dates), symmetric statement | Remaining sections only by keyword search |
| NIST FIPS 203, 204, 205 | Landing pages only: dates (2024-08-13), final status, errata notes (FIPS 203: 2025-11-17; FIPS 204: 2026-07-31) | Standards text, parameter tables, errata sheets. Categories come from IR 8547; sizes from Go source |
| NIST PQC FAQ | Entry on doubling AES key length | Rest |
| GitHub secret-encryption docs | Requires libsodium; examples use sealed boxes | Per-endpoint pages |
| OpenSSH PQ page | Key agreement history and default; PQ signatures not yet supported | Release notes |
| age, hpke, Go source | Read from the module cache and GOROOT | n/a |

Not fetched: SP 800-227, RFC 9881 and other IETF documents, ACVP and Wycheproof
vector files, libsodium docs, Sigstore PQ status, SLH-DSA text. No claim relies
on them. Go's `Sign` hedging was read from `crypto/internal/fips140/mldsa`.

## Where source differs from the issue or the earlier draft

| Item | Finding |
| --- | --- |
| #1123 links a "versioned TLS policy API" | The link is a version-pinned docs URL for `tls.Config`; Go 1.27.3 offers `MinVersion`, `MaxVersion` and `CurvePreferences` and no other group or version policy setting was found |
| #1131 says to bootstrap PQ trust "through the existing authenticated authority" | DEC-20 option (a) is that wording and lets a classical forger install its own ML-DSA key; the decided option (c), operator re-enrollment, departs from it, and the owner accepted that on 2026-11-02 |
| Earlier README: #1138, #1139 open | Both merged; #1140 is open and not a draft |
| Earlier inventory: `charts` | The draft searched the wrong path. The real `chart/hikyo` exists at the pin and is now I31; PR #1113 (Helm distribution, since merged into `dev`) is separate |
| Earlier census | Search 1 alone missed `internal/storagehealth` (kubelet TLS with a bearer token) and the Kubernetes, OpenBao and default-transport clients; now I30 |
| ML-DSA and FIPS | Certified module alias v1.0.0 has no ML-DSA; v1.26.0 with it is in process |
| Library ML-DSA capability | Present in Go `x509`, `tls`, `x/crypto/ssh` (certificates under unspecified vendor names), `sigstore`, `go-webauthn`; absent in `go-jose`, `go-srp`, `go-oidc`, SAML libraries. Not product readiness |
| Hybrid sizes | `age1pq1` recipient 1959 characters; about 168 hybrid recipients fit the 256 KiB header [est] but only 33 fit one managed value (65536 bytes) |
| Wycheproof | Go's tests fetch the vectors at runtime; they are not in the tree |

## Remaining HOLD and NOTRUN

DEC-01 to DEC-20 are owner decided and not operative; maintainer security approval is recorded, and
every ADR amendment not yet recorded as a banner is HOLD, and the four recorded ones are operative only when their implementation merges. Largest uncertainties:
pairing feasibility (#1130), release-root custody and field installers (#1132),
external peers (#1134), and every measurement. The 22 to 38 engineer-week total
is a low-confidence estimate above the issue's range; reasons are in
[Qualification](../security/pqc/qualification.md#refined-scope-effort-and-critical-path).
Key retention and rollback requirements are proposals in
[Migration](../security/pqc/migration.md).

## Next steps (state of 2026-11-02)

1. The [register](../adr/post-quantum-migration.md#decision-register) has the owner
   decisions and security approval. The final repairs had no independent re-review;
   cross-provider review stays SKIPPED.
2. For each locked ADR follow the governance route in the ADR.
3. Dependent children (#1126 to #1135) stay HOLD until their amendments are
   recorded, and each implementation PR needs its own security approval; recheck the pin, open PRs and ownership before taking
   one.

No step here authorizes key generation, provider action, release or deployment.
