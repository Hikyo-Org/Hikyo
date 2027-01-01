# Post-quantum migration: policy, decision register and proposed amendments (ADR, proposed 2026-11-02)

> **Worst-case amendments (2026-12-04):** the owner added DEC-21 to DEC-28 and amended DEC-02, DEC-05, DEC-13 and DEC-14 on the assumption that 256-bit curves and RSA are broken now and lattices may be weakened; see [worst-case amendments](#worst-case-amendments-2026-12-04). Not operative until each implementing pull request merges.

> **Owner decisions (2026-12-30):** DEC-07, DEC-05 (protocol 1 only), DEC-23 and DEC-25 are amended or confirmed as built; see [owner decisions of 2026-12-30](#owner-decisions-of-2026-12-30).

> **Owner decision (2026-12-31):** DEC-05 is applied to the Kubernetes operator through an optional setting; see [owner decision of 2026-12-31](#owner-decision-of-2026-12-31).

> **Owner decision (2026-12-31, NIST schedule):** generated private PKI and SSH keys no longer default to P-256 and Ed25519, and E-02 and E-16 get an end date; see [NIST transition schedule and classical defaults](#nist-transition-schedule-and-classical-defaults-2026-12-31).

> **Terminology amendment (2026-11-27, [#1334](https://github.com/Hikyo-Org/Hikyo/issues/1334)):** wording aligned to [GLOSSARY.md](../../GLOSSARY.md) (the spec path to `docs/spec/encrypted-webhook.md`); no decision changed. Owner-authorized in place of the cross-model review in GOVERNANCE.md; see the governance ticket.

> **Status: Proposed. Not operative. Nothing here is locked or authorized.** The
> owner accepted the register as recommended and gave maintainer security approval
> on 2026-11-02. It is not operative until each ADR amendment is recorded and its implementation merges. This file
> records the
> decisions that
> [#1124](https://github.com/Hikyo-Org/Hikyo/issues/1124) needs from the owner
> and, for each affected locked ADR, the amendment text that would land through the
> governance route. This file itself edits no locked ADR; four banners, labelled not owner-locked, were
> added to the ADRs they name (see the register notes). Locking follows the [governance route](#governance-route).

## Context

[#1123](https://github.com/Hikyo-Org/Hikyo/issues/1123) migrates Hikyo's public
key cryptography to post-quantum (PQ) confidentiality and authenticity. The
supporting documents are indexed by the
[contract README](../security/pqc/README.md), which holds the source pin; the
dated PR state is in the [handoff](../handoff/1124-pqc-contract.md#state-on-2026-11-02)
and the governance recheck is below: [inventory](../security/pqc/inventory.md),
[profiles](../security/pqc/profiles.md),
[migration](../security/pqc/migration.md) and
[qualification](../security/pqc/qualification.md). The program coordination is
the [program draft](../design/post-quantum-program.md); sources read are in the
[handoff](../handoff/1124-pqc-contract.md#primary-documents).

Two claims are defined separately and neither implies the other:
quantum-resilient **confidentiality** and quantum-resistant **authenticity**.

## Owner decisions already made (2026-11-02)

Recorded as made; no others are implied.

| Decision | Effect |
| --- | --- |
| The PQ program runs no cross-provider review. The owner said "No cross provider review" on 2026-11-02; signed commit `13068ab2460c44d226111322a99ca65b20a3d02e` on PR #1148 records the decision in its own words ("the PQ program runs no cross-provider review") | Each amendment banner records cross-provider review as **SKIPPED by explicit owner instruction**. It is not CLEAN. Independent adversarial review (Standards, Spec and security) remains required |
| PR #1148 stays a draft | The program draft is not merge-ready; this contract is stacked on it. **Superseded on 2026-11-04** (historical row kept): the owner authorized merge to `dev` once required checks are green, bottom-up, and accepted publication in the next nightly. That instruction is the maintainer security approval for each PR's final head that is independently reviewed and green at merge, except #1172, which is held until the `/api/v1` freeze is decided. Merging this contract makes nothing operative; each ADR amendment takes effect on its own trigger. Not decided and still open: the `/api/v1` freeze, Transit signed bytes, ML-DSA recovery custody, #1183 and the F-nn decisions, DEC-17 thresholds, the #1126 profile selector and vault path, #1132 signing granularity, the #1127 proxy leg and #1133's five choices |
| DEC-01 to DEC-20 are accepted as recommended. The owner replied "As recommended" on 2026-11-02 to the register at `383290434d2cf614cd8aa31600c1f79d1e53f4d7`, after being told its final repairs were not re-reviewed | The Decision column below is the owner decision. This commit is the record |
| Maintainer security approval of this contract at `27a16c276c1834b4edb059d10414b13cd4e90729`. The owner replied "Continue as recommended" on 2026-11-02 to approving that text, after being told what the final pass changed and that its last repairs had no independent review | Covers the policy text only. Each implementation PR needs its own maintainer security approval. Owner and maintainer are one person, so this is not independent human review |
| **Worst-case amendments (2026-12-04).** The owner replied "Let's address all findings as recommended" to the worst-case review recorded in the [handoff](../handoff/worst-case-2026-12-04.md) | DEC-21 to DEC-28 are added, DEC-02, DEC-05, DEC-13 and DEC-14 are amended, and DEC-01 is reaffirmed (see [worst-case amendments](#worst-case-amendments-2026-12-04)). Not operative until each implementing pull request merges. Cross-provider review is SKIPPED by explicit owner instruction, not CLEAN |
| **The `/api/v1` freeze: option A (2026-11-04).** The owner, Marc Went, chose to amend [api-cli-surface](./api-cli-surface.md) (#25) so the closed Transit and PKI enums grow once, for `mldsa65` only | A banner on the API and CLI surface ADR records it, not owner-locked wording. `api/freeze.go` gains a closed exception list of exactly the permitted findings; `*-enum-value-added` stays off the allowlist. The skew break (a consumer validating with the `v1.0.0` Zod schemas fails a whole list holding one `mldsa65` value) is accepted and stated there. Cross-provider review is SKIPPED by explicit owner instruction, not CLEAN. Operative when the implementing pull request merges. The same day the owner also accepted the Transit signed-bytes departure described in the #1129 handoff and confirmed the #1126 profile selector and vault path, the #1127 proxy leg and #1132 signing granularity as built. This row supersedes those items in the "Not decided and still open" list of the PR #1148 row above, and ends that row's hold on #1172, which stays as history. #1172 still needs its public surface and its own review |

This is a **waiver of part of the amendment procedure, not a match with it**
(see below). It is also broader than its precedent: the
[developer credentials ADR](./developer-credentials.md) waived cross-provider
review for one decision (#807) and says the waiver is task-specific, whereas the
2026-11-02 instruction covers the whole program.

## Governance route

Until the owner's amendment of 2026-12-31
([#2056](https://github.com/Hikyo-Org/Hikyo/issues/2056)), the
[amendment procedure](../../GOVERNANCE.md#amendment-procedure) said a locked ADR
"may be amended only by reopening its originating ticket, running the same
adversarial cross-model review that locked it, and recording the amendment in
the ADR itself". For each ADR below: (1) owner decision in this register, (2)
reopen the originating ticket, (3) independent adversarial review, with
cross-provider review waived as above, (4) banner and body update inside that
ADR, (5) operative when the implementing PR merges, matching the banner
convention. Step 2 applies to the existing ADRs below; this proposed ADR itself
locks under #1124, which is still open. Whether adversarial review by models of
one provider satisfied "the same cross-model review" after the waiver was not
settled by GOVERNANCE; under DEC-18 the owner accepted it for this program. Since
that amendment the procedure asks for an independent adversarial review, by a
fresh reviewer, which may be the same model as the author. Marc Went is owner and
sole maintainer, so owner approval and maintainer security approval come from one
person and are not independent human review; adversarial review compensates (see
[CONTRIBUTING](../../CONTRIBUTING.md#security-sensitive-contributions)).

Neither GOVERNANCE nor #1123 states that a reopened ticket covers only its
amendment; DEC-18 records that as the owner's reading. Recheck on 2026-11-02:
[#26](https://github.com/Hikyo-Org/Hikyo/issues/26) is closed;
[#79](https://github.com/Hikyo-Org/Hikyo/issues/79) and
[#527](https://github.com/Hikyo-Org/Hikyo/issues/527) are open and record the
1.0.0 publication and roadmap. This plan changes no 1.0 membership, milestone,
freeze or gate, reopens no delivered feature (#75, #76, #154, #155, #156, #198)
and adds no release blocker.

## Decision register

Decision owner for every row: **Marc Went**. Status of every row: **owner
decided and security approved, not operative**. A decision takes effect only after
its ADR amendment and the implementing PR, which needs its own security approval. Details are in the
linked documents.

| ID | Topic | Options | Decision | Consequence |
| --- | --- | --- | --- | --- |
| DEC-01 | Allowed KEM sets ([profiles](../security/pqc/profiles.md#candidate-parameter-sets)) | (a) hybrid X25519 + ML-KEM-768 only; (b) also ML-KEM-1024 hybrids for TLS; (c) pure ML-KEM | (a) | NIST's default ML-KEM-768 (category 3) and existing library paths; (c) drops the classical hedge and has no age path |
| DEC-02 | Allowed signature sets | (a) ML-DSA-65 only; (b) 65 default, 87 for roots; (c) include ML-DSA-44; (d) SLH-DSA | (a); revisit (b) at DEC-14 **Amended 2026-12-04, see [worst-case amendments](#worst-case-amendments-2026-12-04).** | ML-DSA-44 is category 2; SLH-DSA is not in the Go standard library. Pure ML-DSA with context, no pre-hash |
| DEC-03 | Composition and stripping ([profiles](../security/pqc/profiles.md#signature-composition-and-stripping-resistance-dec-03)) | (a) all required signatures verify, required set from verifier trust state, suite-bound bytes; (b) PQ-only for new surfaces; (c) either signature suffices; (d) composite | (a) in the dual window, (b) as end state; (c) rejected | (c) gives no PQ forgery resistance; (d) has no stdlib support |
| DEC-04 | Symmetric hierarchy and category-1 floor ([profiles](../security/pqc/profiles.md#symmetric-floor-and-assumptions)) | (a) retain it and declare a category-1 floor on the named objects (age file keys, `operator.age`, TLS 1.3 records); (b) patch or fork age; (c) add a 256-bit layer around archives | (a) | Archive payload and metadata, webhook payloads, the custody record holding root escrow and TLS records are 128-bit strength; fields keep 256-bit only while no `operator.age` copy holds a root that opens them, because a `root_escrow` opens the whole hierarchy. (b) is a custom primitive change excluded by #1123. This Consequence text was reworded in review and is not the owner's text |
| DEC-05 | Profile structure and default | (a) two opt-in modes, existing behavior unchanged; (b) hybrid writes by default once qualified; (c) strict default | (a) now; reconsider (b) after #1135 **Amended 2026-12-04, see [worst-case amendments](#worst-case-amendments-2026-12-04).** | No silent change for existing installs |
| DEC-06 | Strict TLS profile and hop scope | (a) TLS 1.3, explicit `[X25519MLKEM768]`, tickets off, `VerifyConnection` for authenticity; (b) also other Go hybrids; (c) Go defaults. Scope: the single [hop table](../security/pqc/profiles.md#hop-starting-profiles); strict first only on the listener and owned clients; pin-based hops excluded from authenticity | (a) with that table | (c) rejected: `GODEBUG` can remove defaults. Go has no signature-scheme setting. Every hop has one starting profile. The listener presents a chain and verifies no client chain. A strict ML-DSA listener certificate may exclude clients (E-18); pin-based owned clients get no authenticity claim (E-20) |
| DEC-07 | Encodings, fingerprints, domain separation, identifiers | (a) new algorithm-bearing namespaces and labels; (b) reuse existing; (c) per child | (a) | (b) would reinterpret `age-x25519-sha256:`; (c) lets each child invent policy |
| DEC-08 | Size and work bounds ([profiles](../security/pqc/profiles.md#size-and-work-bounds-per-consumer)) | (a) smallest fit, no global raise: at most 32 hybrid recipients (managed value cap 65536 bytes), webhook v2 field bounds; (b) raise global caps; (c) keep 256 or 64 | (a) | 33 recipients fit a managed value, 64 do not; deterministic refusal before output |
| DEC-09 | Vectors, errors, maintenance, errata | (a) pinned Wycheproof plus age/HPKE vectors, closed error classes, errata review per Go minor and NIST publication; (b) library tests only | (a) | (b) misses #1135's reference-vector requirement; FIPS 203/204 carry open errata notes |
| DEC-10 | Precedence, downgrade, stale-node fencing, exceptions | (a) managed > bootstrap > default, with host-authority recovery registered (E-21); stale nodes fenced (amended 2026-11-04, see the Decision cell); expiry 180 days, two renewals then an ADR-recorded decision; (b) environment overrides managed; (c) longer or no expiry | (a), **amended by the owner on 2026-11-04**: strict is per process, stale-node fencing is not built and the fence stays #1127 work (E-22) | Single approver is a residual risk. A stale node keeps serving after strict is selected and is not reported as not enforcing (E-22) |
| DEC-11 | Rollout, retirement, floor, historical access ([migration](../security/pqc/migration.md)) | (a) the ladder with observable gates; floor persistence stated as a child requirement; where strict is selected, archive restore needs receipt-bound provenance or quarantine, for hybrid and classical alike, never for default compat restores; re-encrypted copies; classical evidence read-only after a quantum break, countersigning an option for the owning child; (b) same without any countersigning | (a) | Floor is one-way. Provenance mechanism, receipt signer, pin and hold release are not designed here, and today only upgrade exports write a receipt, so strict backups stay HOLD (E-19). Audit exports are forgeable today; #1135 records the non-claim (E-12). Unobservable readers and local floors are registered (E-17); classical archive copies E-10 |
| DEC-12 | Key generation, escrow, custody, `operator.age` ([migration](../security/pqc/migration.md#operator-custody-vault-operatorage-i08)) | Vault: (a) keep age-scrypt sealing and `Rewrap`; (b) seal with the existing 256-bit envelope keyed from the root. Consequences are in migration; the design is left to #1126. Custody: software only vs a named external provider first | (a) now, (b) as target; software custody | Old passphrase copies hold a live `root_escrow`, so retiring them needs root rotation; old identities still open history; `Rewrap` keeps stale escrow that drills use; removing the prompt strands interrupted hosts; before #1154 (PR #1337) root rotation did not re-seal, so a root-sealed vault failed to unlock afterwards; it now re-seals the runtime-owned vault, and the root-only host vault stays unreachable and is not re-sealed. The vault is outside "fields keep 256-bit". E-09, E-16 |
| DEC-13 | Pairing SRP and DPoP | (a) HOLD with E-01; (b) invent a composition; (c) redesign pairing | (a) **Amended 2026-12-04, see [worst-case amendments](#worst-case-amendments-2026-12-04).** | (b) excluded by the issue; no standardized PQ PAKE found (see [pairing feasibility](../security/pqc/pairing-feasibility.md)); `go-jose` v4.1.8 (2026-11-02) supports ML-DSA on Go 1.27, so the library is not the DPoP blocker, but ML-DSA-65 DPoP is 8252 bytes against the 8192 cap and the 2048-byte JWK and header bounds, and enrollment would stay classical. **#1135 was blocked by #1130, so (a) would have deadlocked it. The owner narrowed #1135's scope with #1130 as the linked residual work, which #1123 permits, so #1130 no longer blocks #1135** |
| DEC-14 | Release trust and artifact signing ([migration](../security/pqc/migration.md#release-trust-and-install-paths)) | (a) requirements on #1132: PQ-capable trust documents, sequence-only progression, claim only after persisted all-required verification, every binary-replacement path closed or registered, anchor feasibility examined; maintainer-held stable signer; ML-DSA recovery key custody HOLD until the owner names it before #1132; (b) offline root ceremony; (c) defer | (a) **Amended 2026-12-04, see [worst-case amendments](#worst-case-amendments-2026-12-04).** | The PQ trust-anchor bootstrap is an unsolved gap and the release-authenticity claim stays HOLD until #1132 closes every replacement path (E-11, E-15). Nightly has no PQ signer. Losing the sole ML-DSA recovery key leaves no PQ-signed reinstall (E-18) |
| DEC-15 | Sigstore and classical supply chain | (a) exceptions (E-03, including source supply chain I32) plus first-party PQ signature in addition; (b) no artifact PQ claim yet; (c) drop Sigstore | (a) | No claim these ecosystems migrated |
| DEC-16 | SSH CA, federation, authenticators, imports | (a) exceptions E-02, E-04 to E-06 and E-13; no `@golang.org` certificate names; (b) ship those names; (c) hold the profile | (a) | OpenSSH has no PQ signatures |
| DEC-17 | Budgets (PQ-11) | (a) byte bounds now; latency, CPU and memory thresholds set by the owner from each child's own baseline before that child's acceptance (#1127 TLS, #1129 Transit, #1132 release, #1133 PKI), #1135 verifies; (b) numbers now | (a) | Breaks the #1127 and #1135 cycle; (b) would invent numbers |
| DEC-18 | Amendment governance | (a) one reopened ticket per ADR, that amendment only, adversarial review, cross-provider waiver as above, owner accepts the waiver as sufficient; (b) bundled amendment; (c) reopen all together | (a) | Waiver is explicit, not a match; 1.0 unchanged |
| DEC-19 | Private PKI root (#1133) | (a) offline ML-DSA root, operator-held, signs intermediates; (b) online evaluation root only; (c) classical root over PQ intermediate | (a) | (c) is not a PQ-authenticated chain; no HSM assumed |
| DEC-20 | Rollout authority (#1131) | (a) in-band transition "through the existing authenticated authority", as #1131 words it; (b) mailbox announcement; (c) operator re-enrollment out of band | (c), **a departure from #1131's wording, accepted by the owner** | (a): the only algorithm required today is Ed25519, so a forger installs its own ML-DSA key, and the controller cannot check MFA. (c): enrollment is an immutable ConfigMap; a new key or id fails the existing journal check and emptying the journal loses the plan Restore needs; these are #1131 requirements (E-14) |

### Register notes (not owner text)

- **Package v0.7, 2026-11-04.** DEC-10 amended, E-22 added and E-19 widened, reviewed by `claude-opus-5-5` (not human review). The approver is the owner and sole maintainer; the immutable record is signed ledger commit `e26ff8e388537bd34c9194fff8fc51806122b253` on PR #1148.
- **DEC-10 amended 2026-11-04.** The owner decided that strict is per process, that stale-node fencing is not built, and that the fence stays #1127 work. The 2026-11-02 acceptance of DEC-10 (a) stands with that change. The limit is registered as E-22 in the [migration policy](../security/pqc/migration.md#exception-register).
- **Review-derived choices confirmed, 2026-12-05.** The maintainer relayed that the owner accepted all recommendations on the review-derived choices of the [worst-case amendments](#review-derived-choices-owner-confirmed-2026-12-05).
- **Worst-case amendments, 2026-12-04.** DEC-02, DEC-05, DEC-13 and DEC-14 carry an in-place pointer to the amended text, following the DEC-10 precedent. Their original Decision text is kept as history. The first draft failed an independent `claude-opus-5-5` review (13 Important findings); the repaired text is in the section.
- **Consequence column.** The Decision column is the owner's. The Consequence column is explanatory text written for review. DEC-04's Consequence was reworded in review (the 256-bit field statement holds only while no `operator.age` copy holds a root that opens the fields; the profiles and migration documents use the same wording) and is not the owner's text.
- **Amendment banners.** The banners on the API and CLI surface, encryption model, threat model and signed upgrade compatibility ADRs derive from these decisions and were narrowed in review. The owner chose to label them not owner-locked (2026-11-04). Each has a separate note stating its relation to the body of its ADR. Independent adversarial review of them is recorded on the amendment PR; cross-provider review is SKIPPED by explicit owner instruction, not CLEAN.

## Worst-case amendments (2026-12-04)

**Trigger.** Reports from early December 2026 point three ways:

- **256-bit curves:** the [NSA advisory as read by Filippo Valsorda](https://words.filippo.io/nsa-advisory/) and [Bruce Schneier](https://www.schneier.com/blog/archives/2026/12/nsa-urging-transition-to-post-quantum-cryptography.html) suggest these curves may be classically weakened. This is unconfirmed.
- **Lattices:** AI-found lattice cryptanalysis was [published](https://github.com/anthropics/formal-math/tree/main/lattices). Its [independent assessment](https://cirg.org/statements/1/) finds no practical threat to ML-KEM or ML-DSA.
- **National advice accelerated:** the [joint CISA statement](https://www.cisa.gov/news-events/news/joint-statement-recent-advances-cryptographic-and-cybersecurity-capabilities), [NCSC UK](https://www.ncsc.gov.uk/news/ncsc-statement-on-recent-post-quantum-cryptography-research), [BSI](https://www.bsi.bund.de/DE/Service-Navi/Presse/Pressemitteilungen/Presse2026/261203_Umstieg_quantensichere_Kryptografie.html) and [NCSC NL](https://www.ncsc.nl/nieuws/ga-aan-de-slag-met-de-migratie-naar-post-quantumcryptografie).

No practical break is public. The owner asked for the register to assume the worst case. A review of the register against that case found that hybrid "all required signatures verify" composition (DEC-03) holds. The gaps are:

- classical defaults;
- an unwired release verifier;
- channel authenticity that rests on ECDSA or RSA certificates.

**Owner decision and provenance.** On 2026-12-04 the owner, Marc Went, replied "Let's address all findings as recommended" to that review. The section was first recorded in signed commit `d8cde2ea7`. The recommendation is recorded verbatim in the [handoff](../handoff/worst-case-2026-12-04.md), added in signed commit `5d632e4b3`. Two independent `claude-opus-5-5` reviews then found Important findings, and the repairs are in `5d632e4b3`, `5076dd3d3` and later commits on PR #1651. Choices that came from those reviews rather than from the accepted recommendation are marked **(review-derived, owner-confirmed 2026-12-05)**. They are listed under [review-derived choices](#review-derived-choices-owner-confirmed-2026-12-05). On 2026-12-05 the maintainer relayed that the owner accepted all recommendations on them.

Status of every row: **owner decided, not operative**. Each row takes effect when its implementing pull request merges with independent adversarial review. Cross-provider review stays SKIPPED by the 2026-11-02 owner instruction, not CLEAN.

**Tiers.**

- **Tier A** means curves and RSA are broken classically now, and ML-KEM and ML-DSA hold. Hybrid AND composition survives. The damage is present-day forgery and decryption of recorded traffic.
- **Tier B** means lattices are broken too. Only these survive:
  - symmetric primitives at or above the DEC-04 category-1 floor (including age's 128-bit file key with ChaCha20-Poly1305);
  - SHA-2, HMAC and HKDF;
  - Argon2id and scrypt;
  - pre-shared keys;
  - stateless hash-based signatures.

| ID | Topic | Decision | Consequence |
| --- | --- | --- | --- |
| DEC-21 | Threat target | Tier A is the default target. Tier B is hedged in four places only: release-root and release-manifest authenticity (SLH-DSA on PQ-signed releases, DEC-02 amended; an operator-approved digest for releases without a PQ signature set, DEC-14), owned channels with a pre-shared key (DEC-23, DEC-25), pairing (DEC-13 amended) and scrypt-only archives whose passphrase has enough entropy to resist offline guessing (the export path enforces no strength floor). Every Tier B claim also requires that its pin, digest, code or pre-shared key reached the operator in person, by voice with a known maintainer, on printed media or over an existing pre-shared-key channel. Delivery that relies on ML-DSA alone falls under E-24. Every other surface carries a Tier B non-claim (E-24) | Hybrids are worthless under Tier B. A Tier B claim is never made where E-24 applies |
| DEC-01 (reaffirmed) | KEM set | Keep hybrid X25519 + ML-KEM-768. ML-KEM-1024 is not added | ML-KEM-768 is category 3 and keeps margin above the DEC-04 category-1 floor against incremental attacks. A structural lattice break defeats 1024 as well, so pre-shared keys are the hedge. The binding constraint is age's fixed ML-KEM-768 recipient. Claiming CNSA 2.0 compliance would need ML-KEM-1024, and Hikyo makes no such claim |
| DEC-02 (amended) | Signature set | ML-DSA-65 stays the general algorithm. The DEC-02 (b) revisit is settled: no ML-DSA-87. **Pure SLH-DSA-SHA2-128s with a context string** (FIPS 205 §10.2, not HashSLH-DSA) is added to the release root and recovery sets and to every offline-signed release manifest signature set (DEC-14). The extension to manifests, and leaving the private PKI without it, are (review-derived, owner-confirmed 2026-12-05). Required sets are ECDSA P-256 + ML-DSA-65 + SLH-DSA, all verifying (DEC-03). The private PKI does not use SLH-DSA: a certificate carries one signature, DEC-03 rejects composites, and the DEC-19 chain is ML-DSA-65 only. Products verify SLH-DSA with `github.com/cloudflare/circl/sign/slhdsa`, which becomes a direct dependency when #1132 merges and is covered by DEC-26, and never sign with it. ACVP SLH-DSA vectors join DEC-09 | Category 1 matches the DEC-04 floor; pk 32 bytes, signature 7856 bytes, with bounds rechecked per consumer (DEC-08). Under Tier B, the authenticity of a PQ-signed release survives because its manifest set includes SLH-DSA, provided the root pin was confirmed as DEC-21 requires. A release without a PQ signature set (nightlies, keyed releases, shell installers) carries no SLH-DSA: it is admitted only against an operator-approved digest (DEC-14), which supports a Tier B claim for the manifest only when it reached the operator as DEC-21 requires. Certificates and other ML-DSA delegations do not survive (E-24) |
| DEC-05 (amended) | Profile default | **New installs** default to the strict or hybrid profile on every surface whose implementing pull request ships that profile with its qualification tests. **Backups are excluded**: their strict profile stays opt-in until signed receipts exist, because under DEC-11 and E-19 a strict default would quarantine ordinary restores (review-derived, owner-confirmed 2026-12-05). New installs do not wait for #1135, and flipping existing installs still does (review-derived, owner-confirmed 2026-12-05). **Release trust is excluded** from the new-install strict default until the first PQ-signed release is published; until then new installs keep `compat` with the startup warning, and its 180-day degraded diagnostic counts from that publication (#1663; review-derived, owner-confirmed 2026-12-05). **Existing installs** keep `compat` and log a startup warning. Diagnostics report them as degraded 180 days after the first release that contains the surface's implementing pull request. `compat` remains an explicit, audited downgrade. On the listener, strict is key exchange only (DEC-06): browsers keep their classical certificate, and owned clients get the ML-DSA-65 chain selected under DEC-23 (E-18) | Running installs never flip silently. Proxies and peers that cannot negotiate hybrid TLS need the explicit downgrade |
| DEC-13 (amended) | Pairing | **Option (c), a redesign; this supersedes the HOLD and narrows E-01.** A single-use, short-lived 256-bit code is delivered out of band. **HMAC-SHA-256**, keyed by HKDF-SHA-256 of the code under a DEC-07 label, covers the full transcript and the RFC 9266 `tls-exporter` value of the strict hybrid TLS connection. Key confirmation runs in both directions. A code is consumed before verification and refused when reused, and comparisons are constant time. The post-pairing proof of possession is **symmetric**: both sides derive a pairing key from the code with HKDF, and it is never transmitted. **Every later connection between paired instances**, directory fetches included, runs a mutual HMAC-SHA-256 under that key over the connection's own `tls-exporter` value: the client proves in its request and the server in its response. This replaces the classical SPKI pin for paired remotes (review-derived, owner-confirmed 2026-12-05). A two-signature DPoP is not built | This approximates RFC 8773 (an external pre-shared key with certificates in TLS 1.3); Go's `crypto/tls` has no external pre-shared keys, hence the exporter route. It is pre-shared-key authentication, not a new PAKE, so the exclusion of (b) does not apply. Without the exporter binding, an attacker forging the server certificate under Tier A could relay the transcript. An RFC 9449 proof has one `alg`, and ML-DSA-65 DPoP exceeds the 8192-byte bound. Anything transmitted during pairing keeps E-01's Tier B non-claim |
| DEC-14 (amended) | Release trust | The PQ verifier becomes **required** on install, update and startup paths once an operator has pinned a PQ root. The pin is a full SHA-256 over the canonical encoding of the whole root set. Publishing through several independent channels raises the cost of an attack but does not authenticate, because each online channel may rest on classical certificates. The pin is therefore confirmed through a channel that does not rely on classical public-key authentication: in person, by voice with a known maintainer, on printed media, or over an existing PQ-authenticated channel (DEC-23). A pin confirmed only online is registered under E-11. The confirmation-channel requirement is review-derived and owner-confirmed 2026-12-05: the accepted text said "several channels". A PQ anchor delivered inside a classically signed update is never trusted. Until a PQ-signed release exists, strict release trust accepts an update only against a SHA-256 digest the operator obtains through the same kind of channel as the pin, never one authenticated only by classical TLS. The digest covers the release manifest, the document that carries the sequence number, not only the binary. That digest never authorises a lower sequence, or a different manifest at the same sequence (an identical manifest at the same sequence is needed for restarts), so sequence-only progression holds and no rollback path opens. An operator-approved digest obtained through such a channel stays accepted for releases without a PQ signature set (nightlies, keyed releases, shell installers). It never overrides a failed PQ verification and never lowers the sequence. Two non-claims apply: startup enforces admission and sequence for the build's declared identity, while artifact bytes are authenticated at install time only, because a binary checking its own hash is circular; and in digest mode, release metadata other than the manifest (`metadata.json`, `catalog.json`, including withdrawals) rests on classical signatures only. The sequence, digest-scope and non-claim wording is from the #1663 review (review-derived, owner-confirmed 2026-12-05). Updates are not frozen | Narrows E-11 (bootstrap is operator pinning, no longer unsolved) and E-15 (strict closes the classical update path). ML-DSA recovery key custody stays HOLD for the owner, and generating keys is a human step |
| DEC-22 | Exposure rotation | Re-encryption is hygiene, not remediation. Provide tooling and a runbook to rotate secrets that: sat in X25519 `age` backups; crossed classical TLS; went through webhook protocol 1; were uploaded through a GitHub sealed box (E-06). Rotate bearer tokens and sessions. Re-enroll TOTP seeds over a DEC-23 channel, and rotate the root key if it ever crossed a classical channel. Shorten default token and session lifetimes (#1659): browser session idle 7d to 24h and absolute 30d to 7d; CLI session idle 30d to 7d and absolute 90d to 30d; new SCIM credentials 365d to 90d; machine credentials stay 30d and developer delegations stay 8h (review-derived, owner-confirmed 2026-12-05). Existing sessions keep their old absolute expiry, so the runbook revokes them after upgrade. Replacement secrets need channel authentication that survives Tier A as well as hybrid key exchange. They are delivered out of band; sealed so that only an authenticated receiver can open them (encrypted webhook protocol 2 to a hybrid recipient key verified through a channel that does not rely on classical public-key authentication, or DEC-25 protocol 3 under its pre-shared key); or over a hybrid connection whose server is authenticated by the DEC-19 ML-DSA-65 private CA, over WireGuard with a pre-shared key (both DEC-23), or over a DEC-13 paired connection with its mutual HMAC. A hybrid hop authenticated only by an ECDSA or RSA certificate does not qualify: under Tier A an attacker who forges that certificate terminates the connection and reads the secret. A replacement that can only cross such a hop (a provider or relay hop, or a browser on public web PKI) gets no claim against an active Tier A attacker and stays under E-07 or E-23 (review-derived, owner-confirmed 2026-12-05) | Copies an adversary already holds cannot be destroyed. Rotation is the only fix |
| DEC-23 | Channel authenticity | Owned clients (CLI, agents, operator and admin automation) authenticate the server with the DEC-19 ML-DSA-65 private CA, or reach Hikyo over WireGuard with a pre-shared key. The listener holds two certificate chains and selects per ClientHello: ML-DSA-65 when the client offers the ML-DSA-65 signature scheme, classical otherwise. Owned clients refuse a classical chain, so a downgrade gains nothing (review-derived, owner-confirmed 2026-12-05). Under strict, an SPKI pin to a classical leaf is refused (review-derived, owner-confirmed 2026-12-05); paired remotes use DEC-13 instead. Browsers on public web certificates are registered as E-23. **Amendments from the #1654 review (review-derived, pending owner confirmation):** the refusal of a classical chain applies only to owned clients with ML-DSA trust; an SPKI pin on an ML-DSA-65 leaf key is a third authentication route, because TLS verifies the handshake signature against the pinned key; the listener serves the ML-DSA-65 chain only to a TLS 1.3 client that offers the scheme and asks for a name that chain covers, or, without a server name, when the chain covers the local address of the connection; and classical CLI `system-ca` trust and classical operator bundles stay accepted under strict as a registered, expiring exception in the narrowed E-20 | Narrows E-18 and E-20. A strict key exchange does not stop active impersonation while server certificates are ECDSA or RSA |
| DEC-24 | Federation authority | An OIDC token, a SAML assertion or a classical passkey alone never grants instance-admin authority. Under enforcement (new installs), admin step-up accepts only single-use TOTP (RFC 6238 §5.2) or an ML-DSA-65 passkey (COSE alg -49) (review-derived, owner-confirmed 2026-12-05). Because a TOTP code does not bind to its channel (action-approval), step-up counts as Tier A-safe only over a channel that **authenticates the client**: a WireGuard peer with a pre-shared key on an operator-designated admin interface, mTLS with an ML-DSA-65 client certificate from the DEC-19 CA, or local host access over a Unix socket or loopback. An IP range alone never qualifies. **Product consequence (review-derived, owner-confirmed 2026-12-05):** when no such channel is configured, browser admin over public web PKI stays allowed, audited and reported by diagnostics under E-23. An operator can switch it to refusal | Under Tier A, RS and ES tokens, RSA and ECDSA assertions and ES256 passkeys are forgeable, and a TOTP code typed into an impersonated page can be relayed within its window. Narrows E-04 and E-05. This changes the action-approval and permission-model ADRs (governance table) |
| DEC-25 | Encrypted webhook | Protocol 3 is a **separate outer layer** over the unchanged protocol 2 message, so age's key schedule is not patched (DEC-04 (b)). An XChaCha20-Poly1305 key comes from HKDF-SHA-256 with the 256-bit receiver pre-shared key as input, a random salt of 32 bytes or more per message, and a DEC-07 label with version and key id as info. It seals the whole protocol 2 envelope, signatures included. The associated data binds the version, key id, destination and sender. Acknowledgements carry HMAC-SHA-256 under a separate derived ack key. The pre-shared key is a managed secret sealed under the project DEK, or a file reference, identified by key id, with a bounded two-key overlap during rotation. Protocol 1 is deprecated: new installs refuse new protocol 1 targets, and existing ones follow the DEC-05 deadline | Confidentiality and authenticity, including acknowledgements, survive Tier B where a pre-shared key is configured and was delivered as DEC-21 requires. `docs/spec/encrypted-webhook.md` is amended in the #1128 implementing pull request under adversarial review (the declared-amendment banner route chosen on 2026-11-04) |
| DEC-26 | Build inputs | An independent reproducible rebuild compares release digests. The second source is: a separate runner; modules fetched directly from their VCS origin with `GOPROXY=direct` into an isolated module cache, checked against `go.sum`; and a Go toolchain pinned by SHA-256 checked against two sources. New or changed modules in pull requests must match between the proxy and the direct origin | Existing `go.sum` SHA-256 pins hold, but the Go checksum database's Ed25519 tree heads do not. A direct-origin fetch is another classical-TLS channel and new modules have no prior `go.sum` entry, so agreement between two paths raises the cost of an attack without authenticating. A rebuild through the same proxy would only detect a compromised build machine. This adopts the reproducible-rebuild upgrade that oss-mechanics names. Narrows E-03 |
| DEC-27 | Stateful hash-based signatures | LMS and XMSS are rejected | Reusing state without an HSM is catastrophic (NIST SP 800-208 assumes hardware state management). This deliberately departs from CNSA 2.0, which allows LMS and XMSS for firmware and code signing |
| DEC-28 | Rollout authority, PKI and SSH CA | New rollout enrollments default to strict (Ed25519 + ML-DSA-65, DEC-20 re-enrollment). The DEC-19 offline ML-DSA-65 PKI root is built now, with no SLH-DSA (DEC-02 amended). A hybrid ML-DSA SSH CA ships only after an algorithm name defined in a specification is verified as supported by a released OpenSSH; until then E-02 stands | Shorter certificate lifetimes do not help when the CA key itself can be forged |

**Archives.**

- Backups and exports with hybrid `age` recipients survive Tier A only. Their Tier B non-claim is E-24.
- Exports sealed only with an scrypt passphrase survive Tier B only while the passphrase has enough entropy to resist offline guessing. The export path refuses an empty passphrase but enforces no strength floor.
- Classical archive copies stay under E-10, with DEC-22 rotation.

**Residual risks outside Hikyo's control:**

- browser certificates on the public web (E-23);
- GitHub logins and commit signatures;
- Sigstore (Fulcio and Rekor);
- the Go checksum database, narrowed by DEC-26;
- identity providers;
- Apple notarization.

### Review-derived choices, owner-confirmed 2026-12-05

These choices came from the independent reviews, not from the recommendation
accepted on 2026-12-04. The owner confirmed them on 2026-12-05 (relayed by the
maintainer), and the rows above carry the confirmed text:

1. DEC-05: new installs do not wait for #1135, and backups are excluded from the new-install default.
2. DEC-13: a mutual HMAC bound to `tls-exporter` on every later paired connection, replacing the classical pin.
3. DEC-14: pin and digest confirmation through a channel that does not rely on classical public-key authentication.
4. DEC-23: dual listener certificate chains selected per ClientHello, and refusal of classical SPKI pins under strict.
5. DEC-24: browser admin allowed under E-23 when no client-authenticating channel is configured.
6. Migration E-05: offering ML-DSA-65 passkey parameters for step-up reverses the owner's F-05 decision.
7. DEC-22: the specific lifetime values from #1659, including keeping machine credentials at 30d.
8. DEC-05 for release trust (#1663): release trust is excluded from the new-install strict default until the first PQ-signed release is published. Until then new installs keep `compat` with the startup warning, and the 180-day degraded diagnostic counts from that publication.
9. DEC-14 wording (#1663), now applied to the row above:
   - Sequence: the digest "never authorises a lower sequence, or a different manifest at the same sequence" (an identical manifest at the same sequence is needed for restarts).
   - Digest scope: an operator-approved digest obtained through a DEC-14 channel stays accepted for releases without a PQ signature set (nightlies, keyed releases, shell installers). It never overrides a failed PQ verification and never lowers the sequence.
   - Non-claim: startup enforces admission and sequence for the build's declared identity; artifact bytes are authenticated at install time only. A binary checking its own hash is circular.
   - Non-claim: in digest mode, release metadata other than the manifest (`metadata.json`, `catalog.json`, including withdrawals) rests on classical signatures only.
10. DEC-02: SLH-DSA also covers every offline-signed release manifest signature set, and the private PKI, including the DEC-19 offline root, does not use it. The recommendation said roots only.
11. DEC-22: replacement secrets need recipient or channel authentication that survives Tier A, not only a hybrid hop.

<a id="review-derived-choices-from-1654-pending-owner-confirmation"></a>

### Review-derived choices from #1654, confirmed 2026-12-30

The #1654 review added these. They were not in the list confirmed on 2026-12-05.
The owner confirmed all four on 2026-12-30
([amendment 3](#owner-decisions-of-2026-12-30)); wherever this file still marks
one of them "pending owner confirmation", that mark is replaced:

1. DEC-23 (#1654): an SPKI pin on an ML-DSA-65 leaf key authenticates the server, as a third route beside the private CA and WireGuard.
2. DEC-23 (#1654): chain selection also requires TLS 1.3 and coverage of the requested server name, or of the local address when no name is sent.
3. Migration E-20 (#1654): classical `system-ca` trust and classical operator bundles under strict, owner Marc Went, expiring 2027-06-02.
4. DEC-23 (#1654): the confirmed refusal of a classical chain is narrowed to owned clients with ML-DSA trust, which is what allows classical `system-ca` clients under strict. This matches the shipped behaviour.

The exception register reconciliation is in [migration](../security/pqc/migration.md#worst-case-reconciliation-2026-12-04).

## Owner decisions of 2026-12-30

Decided by the owner, 2026-12-30, accepting the recommendation on each open
issue. These amend this register only; no locked ADR text changes. No
cross-model review was done; an independent review by a model of one provider
reads these amendments with the change that records them.

1. **Key identifiers stay as built, per surface (#1124, packet C-01).**
   Replaces the DEC-07 (a) requirement of new algorithm-bearing namespaces and
   labels wherever a surface spells them differently, including the #1133
   `sha256:` fingerprint over the SPKI. #1129's signed bytes were already
   accepted on 2026-11-04. Reason: the algorithm is carried by the prefix, the
   hashed label or the hashed key encoding, and changing a spelling would
   reinterpret identities that operators have already confirmed and pinned.
   A new surface still follows DEC-07.
2. **Exception terms stay as written, per surface (#1124).** The
   [exception register](../security/pqc/migration.md#exception-register), its
   companion registers and their separate ID spaces are accepted as built.
   This makes no further row effective: DEC-10 still needs an exact peer and
   version, so E-02 to E-05, E-07 and E-13 stay accepted in principle only.
3. **DEC-23 is confirmed (#1654).** The four
   [#1654 choices](#review-derived-choices-from-1654-confirmed-2026-12-30) are
   accepted as built, including classical `system-ca` trust and classical
   operator bundles under strict, registered in E-20 until 2027-06-02. Replaces
   "pending owner confirmation". Reason: refusing public or classical private
   CA chains would break every such install, and the clients report the hop as
   degraded.
4. **Protocol 3 is accepted as built (#1128).** The seven choices of the
   [protocol 3 handoff](../handoff/1128-webhook-v3.md#owner-decisions) stand:
   one deadline date, a 30-day rotation overlap cap, file-reference key custody
   only, associated data bound as endpoint id and instance id, a fingerprint
   that excludes the pre-shared key, the primitive allowlist entry and the
   store lint exceptions. Narrows DEC-25, which also allowed a managed secret
   sealed under the project DEK and bound "destination and sender".
5. **The protocol 1 deadline is 2027-06-02 (#1128).** Replaces, for protocol 1
   only, the DEC-05 count of 180 days from the first release that contains the
   rule. The date no longer moves when that release is cut. It is never later
   than DEC-05 allows as long as that release is cut after 2026-12-04. The
   other surfaces that share the date keep the DEC-05 rule.
6. **ML-DSA private certificates stay off (#1133)** until the relying-party
   matrix has been run. Replaces the recommendation in the #1133 handoff to
   confirm the five choices and enable on the Go and OpenSSL matrix. The
   `sha256:` fingerprint spelling, one of the five, is accepted by amendment 1;
   the other four stay deferred.

## Owner decision of 2026-12-31

Decided by the owner on the open items of #1127. Cross-model review did not run
and is not CLEAN; the owner's standing review policy of 2026-10-29, outside this
repository, makes it optional. An independent review by a model of one provider
reads this with the change that records it.

1. **Operator instances (#1127, DEC-05).** New instances use strict through a new
   optional setting, `HikyoInstance.spec.tlsProfile`, and existing instances do
   not change. Manifests for new instances set `strict`. Kubernetes cannot tell a
   new object that omits the field from a stored one, so an omitted field is
   `compat` in both cases. This is narrower than the DEC-05 default: such a new
   instance is `compat` without an explicit choice. The operator logs a warning;
   there is no audit event and no dated diagnostic for this hop.
2. **Host-authority recovery (#1127, E-21).** Lowering the listener profile from
   the server itself is recorded as `transport.tls_profile_downgraded`.

## NIST transition schedule and classical defaults (2026-12-31)

**Trigger.** On 2026-12-30 NIST replaced the transition dates of SP 800-131A and
IR 8547 with a [status page](https://csrc.nist.gov/projects/crypto-transitions/timelines).
The question came from a follow-up joint statement by United States agencies, which
was not read directly (see the [handoff](../handoff/nist-schedule-2026-12-30.md#sources)).
The dates here are NIST's:

| Algorithms | Status |
| --- | --- |
| ECDSA, EdDSA and ECDH on curves below 384 bits, P-256 and Ed25519 included | Deprecated now. Disallowed after 2027-12-31, except to verify signatures and recompute keys for data already protected |
| RSA of at least 2048 bits, and curves of 384 bits or more | Acceptable through 2028-12-31, then deprecated. Planned to be disallowed after 2032-12-31 |
| ML-KEM, ML-DSA, SLH-DSA, AES, SHA-256 and stronger | Acceptable |

A disallowed algorithm may stay one input of a hybrid key exchange, or one
component of a dual signature, when another component is approved. DEC-01 and
DEC-03 therefore stand. The page has no row for X25519; this register treats it
like P-256. Hikyo makes no NIST or CNSA compliance claim.

**Owner decision, 2026-12-31.** The owner chose option A of the assessment of
that schedule. Cross-model review did not run and is not CLEAN.

1. **Defaults.** A key Hikyo generates without a named algorithm is ECDSA P-384
   for private PKI issuers and certificates, and RSA-3072 for SSH CAs and SSH
   user keys. RSA-3072 is the only member of the closed SSH set without a 2027
   end date: DEC-02 and DEC-03 rule out the ML-DSA composite OpenSSH has (F-04).
   A certificate or SSH profile that does not allow the new default falls back to
   the old one, because a certificate profile can only be narrowed; a
   profile that allows neither still needs the algorithm named. A PKI issuer
   rotation keeps the algorithm of the issuer's newest version unless the operator
   names another. The web form for a generated certificate key always names one,
   and starts on an allowed algorithm without a 2027 end date if there is one.
   The web forms for new profiles start with the new default as the only allowed
   algorithm. That list also limits supplied keys, so a profile saved with it
   refuses a P-256 request or an Ed25519 public key. An SSH profile can add an
   algorithm later; a certificate profile must list it before its first save.
2. **Notice.** The CLI warns when a private PKI, SSH or Transit key it creates,
   rotates or imports, a certificate it issues or renews, or a profile it saves
   uses P-256 or Ed25519. The web shows a note when one is picked and when a
   rotation or renewal keeps one, but not for a key or request the user supplies.
   Neither looks at the CA key behind a certificate. Nothing is refused. The
   `/api/v1` contract gains only descriptions of these defaults.
3. **End dates.** E-02 and E-16 get 2027-12-31 as their latest end for P-256 and
   Ed25519, in the [exception register](../security/pqc/migration.md#worst-case-reconciliation-2026-12-04).
   Neither row becomes effective by this: DEC-10 still needs an exact peer and
   version.

Not decided here: ML-DSA recovery custody (#1132), moving the operator pin to
ML-DSA (#1126), and enabling ML-DSA private certificates, which stay off under
decision 6 of 2026-12-30 (#1133). Also open: whether the other rows that rest on
X25519 or Ed25519 alone, such as the compat hops of E-08 (#1127) and the compat
rollout enrollments of E-14 (#1131), get the same end date. Today E-08 names no end
date, and E-14 lasts until re-enrollment.

## Proposed amendments to locked ADRs

Proposed text only, copied into the named ADR when its ticket is reopened. Backups and
TLS come first: the encryption model, the confidentiality part of the threat model and
the backup custody sentence of signed upgrade compatibility and the trust-store field in
the API and CLI surface are recorded in those ADRs as banners that are not owner-locked. Common review sentence: "Independent adversarial review is
required; cross-provider review is SKIPPED by explicit owner instruction
(2026-11-02) and is not CLEAN."

| ADR (originating ticket) | Sections affected | Depends on |
| --- | --- | --- |
| [encryption-model](./encryption-model.md) (#14, per its title and the #930 amendment) | Backups and exports; Primitives; Erasure | DEC-01, 04, 05, 08, 11, 12 |
| [threat-model](./threat-model.md) (#8) | Attacker classes; Compromise assumptions; boundaries 2 and 5 | DEC-01, 05, 06 |
| [transit](./transit.md) (#156, named in its decision text) | D2, D3, D4, D5, D9, D10 | DEC-02, 03, 07, 08 |
| [remote-instance-pairing](./remote-instance-pairing.md) (its record names #8 and #71 as reopened) | Cryptographic profile; Limits of the guarantee | DEC-13 |
| [pki](./pki.md) (#154) | D2, D3, D5, D7, D9 | DEC-02, 03, 06, 08, 19 |
| [signed-upgrade-compatibility](./signed-upgrade-compatibility.md) (#638, its lock record) | Release identity and trust; Backup and restore custody | DEC-03, 07, 11, 14, 15 |
| [stable-workflow-signing](./stable-workflow-signing.md) (PR #714 and the owner's 2026-09-08 decision; it has no grilling issue) | Decision (keyless stable signing, recovery-signed policy) | DEC-14, 15 |
| [system-architecture](./system-architecture.md) (#22; "Packaging & release artifacts" trust model, already superseded in part by stable-workflow-signing) | Signing trust model wording | DEC-14, 15 |
| [oss-mechanics](./oss-mechanics.md) (#33; "Signing" custody, ceremony, rotation, compromise) | Same | DEC-14, 15 |
| [api-cli-surface](./api-cli-surface.md) (#25; found while implementing #1127) | The closed trust-store and bundle field set, and the sticky-entry rule, from the #966 amendment | DEC-05, 06 |
| [api-cli-surface](./api-cli-surface.md) (#25; found while implementing #1129 and #1133) | The version promise (closed enums never grow, old clients keep working) and the freeze guard: a one-time growth of the Transit and PKI enums for `mldsa65` only, with the skew break stated | Owner decision of 2026-11-04 (option A) |
| [action-approval](./action-approval.md) (#1533, epic #1532) | Step-up factors accepted for instance-admin actions: classical passkeys no longer satisfy it under enforcement | DEC-24 |
| [permission-model](./permission-model.md) (#15) | Instance-admin authority from federated or passkey-only sessions | DEC-24 |
| [oss-mechanics](./oss-mechanics.md) (#33) | Ceremony: an independent reproducible rebuild becomes validation evidence | DEC-26, DEC-27 |
| [pki](./pki.md) (#154) | Offline ML-DSA-65 root built now; no SLH-DSA in the private PKI (review-derived, owner-confirmed 2026-12-05) | DEC-02 (amended), DEC-28 |
| [encryption-model](./encryption-model.md) (#14) and [threat-model](./threat-model.md) (#8) | Defaults for new installs; Tier A and Tier B attacker classes | DEC-05 (amended), DEC-21 |
| [remote-instance-pairing](./remote-instance-pairing.md) (its record names #8 and #71 as reopened) | The owner-locked HOLD banner (line 9) is superseded by the redesign | DEC-13 (amended) |
| [signed-upgrade-compatibility](./signed-upgrade-compatibility.md) (#638) and [stable-workflow-signing](./stable-workflow-signing.md) (PR #714) | Required PQ verification, root-set pin, digest gate, SLH-DSA on offline-signed manifests | DEC-14 (amended), DEC-02 (amended) |
| [human-auth](./human-auth.md) (#16) | Factor set and reauthentication for instance-admin step-up; session and bearer lifetimes | DEC-24, DEC-22 |
| [ops-spec](./ops-spec.md) (#32; recipient hygiene "exactly one age identity per retention class") | Recipients: listed because DEC-08 and DEC-12 touch them, no change proposed. Token and session lifetime values: shortened | DEC-08, DEC-22 |

Non-ADR owners: `docs/spec/encrypted-webhook.md` (#1128) and the self-configuration
specs (#1131); DEC-18 does not state their revision route. The owner chose the declared-amendment
banner on 2026-11-04.

### Encryption model

Landed as the 2026-11-02 banner on [encryption-model](./encryption-model.md), which is the only copy.

### Threat model

The recording-adversary class landed as the 2026-11-02 banner on [threat-model](./threat-model.md). Still proposed: a future quantum forger class for the surfaces of the authenticity profile, added with the authenticity children. Neither claim extends to peers or authenticators in the exception register.

### Transit

Landed as the 2026-11-02 banner on [transit](./transit.md), which is the only copy.

### Remote-instance pairing

Landed as the 2026-11-02 banner on [remote-instance-pairing](./remote-instance-pairing.md), which is the only copy.

### Private PKI

Carried word for word (checked against the proposal at `e5539c280`) as the locked-amendment banner on [pki](./pki.md), which is the only copy and is operative only when the #1133 implementation merges. What the implementation added is in a second banner there, not locked, with five choices awaiting the owner's confirmation.

### Signed upgrade compatibility and stable workflow signing

Landed as the 2026-11-02 banners on [signed-upgrade-compatibility](./signed-upgrade-compatibility.md#release-identity-and-trust), [stable-workflow-signing](./stable-workflow-signing.md), [system-architecture](./system-architecture.md) and [oss-mechanics](./oss-mechanics.md), with the proposal text verbatim and operative only when #1132 merges. The proposal block as it stood is in this file at commit `4bad16b59`.

## Locked constraints preserved

Symmetric hierarchy and envelope; immutable key purposes; tenant and environment
authorization; admission and egress limits; sealed custody; durable redacted
audit; recovery holds and restore reconciliation; multi-node fences; no custom
primitive, ad hoc PAKE, mandatory HSM or KMS, public CA, ACME or OCSP expansion,
or FIPS certification.
