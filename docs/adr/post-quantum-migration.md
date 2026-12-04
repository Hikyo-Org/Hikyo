# Post-quantum migration: policy, decision register and proposed amendments (ADR, proposed 2026-11-02)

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
| **The `/api/v1` freeze: option A (2026-11-04).** The owner, Marc Went, chose to amend [api-cli-surface](./api-cli-surface.md) (#25) so the closed Transit and PKI enums grow once, for `mldsa65` only | A banner on the API and CLI surface ADR records it, not owner-locked wording. `api/freeze.go` gains a closed exception list of exactly the permitted findings; `*-enum-value-added` stays off the allowlist. The skew break (a consumer validating with the `v1.0.0` Zod schemas fails a whole list holding one `mldsa65` value) is accepted and stated there. Cross-provider review is SKIPPED by explicit owner instruction, not CLEAN. Operative when the implementing pull request merges. The same day the owner also accepted the Transit signed-bytes departure described in the #1129 handoff and confirmed the #1126 profile selector and vault path, the #1127 proxy leg and #1132 signing granularity as built. This row supersedes those items in the "Not decided and still open" list of the PR #1148 row above, and ends that row's hold on #1172, which stays as history. #1172 still needs its public surface and its own review |

This is a **waiver of part of the amendment procedure, not a match with it**
(see below). It is also broader than its precedent: the
[developer credentials ADR](./developer-credentials.md) waived cross-provider
review for one decision (#807) and says the waiver is task-specific, whereas the
2026-11-02 instruction covers the whole program.

## Governance route

The [amendment procedure](../../GOVERNANCE.md#amendment-procedure) says a locked
ADR "may be amended only by reopening its originating ticket, running the same
adversarial cross-model review that locked it, and recording the amendment in
the ADR itself". For each ADR below: (1) owner decision in this register, (2)
reopen the originating ticket, (3) independent adversarial review, with
cross-provider review waived as above, (4) banner and body update inside that
ADR, (5) operative when the implementing PR merges, matching the banner
convention. Step 2 applies to the existing ADRs below; this proposed ADR itself
locks under #1124, which is still open. Whether adversarial review by models of one provider satisfies "the
same cross-model review" after the waiver is not settled by GOVERNANCE; under
DEC-18 the owner accepts it for this program. Marc Went is owner and sole maintainer, so
owner approval and maintainer security approval come from one person and are not
independent human review; adversarial review compensates (see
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
| DEC-02 | Allowed signature sets | (a) ML-DSA-65 only; (b) 65 default, 87 for roots; (c) include ML-DSA-44; (d) SLH-DSA | (a); revisit (b) at DEC-14 | ML-DSA-44 is category 2; SLH-DSA is not in the Go standard library. Pure ML-DSA with context, no pre-hash |
| DEC-03 | Composition and stripping ([profiles](../security/pqc/profiles.md#signature-composition-and-stripping-resistance-dec-03)) | (a) all required signatures verify, required set from verifier trust state, suite-bound bytes; (b) PQ-only for new surfaces; (c) either signature suffices; (d) composite | (a) in the dual window, (b) as end state; (c) rejected | (c) gives no PQ forgery resistance; (d) has no stdlib support |
| DEC-04 | Symmetric hierarchy and category-1 floor ([profiles](../security/pqc/profiles.md#symmetric-floor-and-assumptions)) | (a) retain it and declare a category-1 floor on the named objects (age file keys, `operator.age`, TLS 1.3 records); (b) patch or fork age; (c) add a 256-bit layer around archives | (a) | Archive payload and metadata, webhook payloads, the custody record holding root escrow and TLS records are 128-bit strength; fields keep 256-bit only while no `operator.age` copy holds a root that opens them, because a `root_escrow` opens the whole hierarchy. (b) is a custom primitive change excluded by #1123. This Consequence text was reworded in review and is not the owner's text |
| DEC-05 | Profile structure and default | (a) two opt-in modes, existing behavior unchanged; (b) hybrid writes by default once qualified; (c) strict default | (a) now; reconsider (b) after #1135 | No silent change for existing installs |
| DEC-06 | Strict TLS profile and hop scope | (a) TLS 1.3, explicit `[X25519MLKEM768]`, tickets off, `VerifyConnection` for authenticity; (b) also other Go hybrids; (c) Go defaults. Scope: the single [hop table](../security/pqc/profiles.md#hop-starting-profiles); strict first only on the listener and owned clients; pin-based hops excluded from authenticity | (a) with that table | (c) rejected: `GODEBUG` can remove defaults. Go has no signature-scheme setting. Every hop has one starting profile. The listener presents a chain and verifies no client chain. A strict ML-DSA listener certificate may exclude clients (E-18); pin-based owned clients get no authenticity claim (E-20) |
| DEC-07 | Encodings, fingerprints, domain separation, identifiers | (a) new algorithm-bearing namespaces and labels; (b) reuse existing; (c) per child | (a) | (b) would reinterpret `age-x25519-sha256:`; (c) lets each child invent policy |
| DEC-08 | Size and work bounds ([profiles](../security/pqc/profiles.md#size-and-work-bounds-per-consumer)) | (a) smallest fit, no global raise: at most 32 hybrid recipients (managed value cap 65536 bytes), webhook v2 field bounds; (b) raise global caps; (c) keep 256 or 64 | (a) | 33 recipients fit a managed value, 64 do not; deterministic refusal before output |
| DEC-09 | Vectors, errors, maintenance, errata | (a) pinned Wycheproof plus age/HPKE vectors, closed error classes, errata review per Go minor and NIST publication; (b) library tests only | (a) | (b) misses #1135's reference-vector requirement; FIPS 203/204 carry open errata notes |
| DEC-10 | Precedence, downgrade, stale-node fencing, exceptions | (a) managed > bootstrap > default, with host-authority recovery registered (E-21); stale nodes fenced (amended 2026-11-04, see the Decision cell); expiry 180 days, two renewals then an ADR-recorded decision; (b) environment overrides managed; (c) longer or no expiry | (a), **amended by the owner on 2026-11-04**: strict is per process, stale-node fencing is not built and the fence stays #1127 work (E-22) | Single approver is a residual risk. A stale node keeps serving after strict is selected and is not reported as not enforcing (E-22) |
| DEC-11 | Rollout, retirement, floor, historical access ([migration](../security/pqc/migration.md)) | (a) the ladder with observable gates; floor persistence stated as a child requirement; where strict is selected, archive restore needs receipt-bound provenance or quarantine, for hybrid and classical alike, never for default compat restores; re-encrypted copies; classical evidence read-only after a quantum break, countersigning an option for the owning child; (b) same without any countersigning | (a) | Floor is one-way. Provenance mechanism, receipt signer, pin and hold release are not designed here, and today only upgrade exports write a receipt, so strict backups stay HOLD (E-19). Audit exports are forgeable today; #1135 records the non-claim (E-12). Unobservable readers and local floors are registered (E-17); classical archive copies E-10 |
| DEC-12 | Key generation, escrow, custody, `operator.age` ([migration](../security/pqc/migration.md#operator-custody-vault-operatorage-i08)) | Vault: (a) keep age-scrypt sealing and `Rewrap`; (b) seal with the existing 256-bit envelope keyed from the root. Consequences are in migration; the design is left to #1126. Custody: software only vs a named external provider first | (a) now, (b) as target; software custody | Old passphrase copies hold a live `root_escrow`, so retiring them needs root rotation; old identities still open history; `Rewrap` keeps stale escrow that drills use; removing the prompt strands interrupted hosts; before #1154 (PR #1337) root rotation did not re-seal, so a root-sealed vault failed to unlock afterwards; it now re-seals the runtime-owned vault, and the root-only host vault stays unreachable and is not re-sealed. The vault is outside "fields keep 256-bit". E-09, E-16 |
| DEC-13 | Pairing SRP and DPoP | (a) HOLD with E-01; (b) invent a composition; (c) redesign pairing | (a) | (b) excluded by the issue; no standardized PQ PAKE found (see [pairing feasibility](../security/pqc/pairing-feasibility.md)); `go-jose` v4.1.8 (2026-11-02) supports ML-DSA on Go 1.27, so the library is not the DPoP blocker, but ML-DSA-65 DPoP is 8252 bytes against the 8192 cap and the 2048-byte JWK and header bounds, and enrollment would stay classical. **#1135 was blocked by #1130, so (a) would have deadlocked it. The owner narrowed #1135's scope with #1130 as the linked residual work, which #1123 permits, so #1130 no longer blocks #1135** |
| DEC-14 | Release trust and artifact signing ([migration](../security/pqc/migration.md#release-trust-and-install-paths)) | (a) requirements on #1132: PQ-capable trust documents, sequence-only progression, claim only after persisted all-required verification, every binary-replacement path closed or registered, anchor feasibility examined; maintainer-held stable signer; ML-DSA recovery key custody HOLD until the owner names it before #1132; (b) offline root ceremony; (c) defer | (a) | The PQ trust-anchor bootstrap is an unsolved gap and the release-authenticity claim stays HOLD until #1132 closes every replacement path (E-11, E-15). Nightly has no PQ signer. Losing the sole ML-DSA recovery key leaves no PQ-signed reinstall (E-18) |
| DEC-15 | Sigstore and classical supply chain | (a) exceptions (E-03, including source supply chain I32) plus first-party PQ signature in addition; (b) no artifact PQ claim yet; (c) drop Sigstore | (a) | No claim these ecosystems migrated |
| DEC-16 | SSH CA, federation, authenticators, imports | (a) exceptions E-02, E-04 to E-06 and E-13; no `@golang.org` certificate names; (b) ship those names; (c) hold the profile | (a) | OpenSSH has no PQ signatures |
| DEC-17 | Budgets (PQ-11) | (a) byte bounds now; latency, CPU and memory thresholds set by the owner from each child's own baseline before that child's acceptance (#1127 TLS, #1129 Transit, #1132 release, #1133 PKI), #1135 verifies; (b) numbers now | (a) | Breaks the #1127 and #1135 cycle; (b) would invent numbers |
| DEC-18 | Amendment governance | (a) one reopened ticket per ADR, that amendment only, adversarial review, cross-provider waiver as above, owner accepts the waiver as sufficient; (b) bundled amendment; (c) reopen all together | (a) | Waiver is explicit, not a match; 1.0 unchanged |
| DEC-19 | Private PKI root (#1133) | (a) offline ML-DSA root, operator-held, signs intermediates; (b) online evaluation root only; (c) classical root over PQ intermediate | (a) | (c) is not a PQ-authenticated chain; no HSM assumed |
| DEC-20 | Rollout authority (#1131) | (a) in-band transition "through the existing authenticated authority", as #1131 words it; (b) mailbox announcement; (c) operator re-enrollment out of band | (c), **a departure from #1131's wording, accepted by the owner** | (a): the only algorithm required today is Ed25519, so a forger installs its own ML-DSA key, and the controller cannot check MFA. (c): enrollment is an immutable ConfigMap; a new key or id fails the existing journal check and emptying the journal loses the plan Restore needs; these are #1131 requirements (E-14) |

### Register notes (not owner text)

- **Package v0.7, 2026-11-04.** DEC-10 amended, E-22 added and E-19 widened, reviewed by `claude-opus-5-5` (not human review). The approver is the owner and sole maintainer; the immutable record is signed ledger commit `e26ff8e388537bd34c9194fff8fc51806122b253` on PR #1148.
- **DEC-10 amended 2026-11-04.** The owner decided that strict is per process, that stale-node fencing is not built, and that the fence stays #1127 work. The 2026-11-02 acceptance of DEC-10 (a) stands with that change. The limit is registered as E-22 in the [migration policy](../security/pqc/migration.md#exception-register).
- **Consequence column.** The Decision column is the owner's. The Consequence column is explanatory text written for review. DEC-04's Consequence was reworded in review (the 256-bit field statement holds only while no `operator.age` copy holds a root that opens the fields; the profiles and migration documents use the same wording) and is not the owner's text.
- **Amendment banners.** The banners on the API and CLI surface, encryption model, threat model and signed upgrade compatibility ADRs derive from these decisions and were narrowed in review. The owner chose to label them not owner-locked (2026-11-04). Each has a separate note stating its relation to the body of its ADR. Independent adversarial review of them is recorded on the amendment PR; cross-provider review is SKIPPED by explicit owner instruction, not CLEAN.

## Worst-case amendments (2026-12-04)

**Trigger.** Early December 2026 reports suggested that 256-bit elliptic curves
may be classically weakened. They also covered AI-found lattice cryptanalysis and
accelerated national migration advice (the NSA's urging, the joint CISA statement,
NCSC UK, BSI and NCSC NL). The claims are unconfirmed and no practical break is
public. The owner asked for the register to assume the worst case. A review of
this register against that case found that the hybrid "all required signatures
verify" design (DEC-03) holds. The gaps are classical defaults, an unwired release
verifier and channel authenticity that rests on ECDSA or RSA certificates.

**Owner decision.** On 2026-12-04 the owner, Marc Went, replied "Let's address all
findings as recommended" to that review. The rows below record each
recommendation as decided. Status of every row: **owner decided, not operative**.
Each row takes effect when its implementing pull request merges with independent
adversarial review. Cross-provider review stays SKIPPED by the 2026-11-02 owner
instruction, not CLEAN.

**Tiers.**

- **Tier A** means curves and RSA are broken classically now, and ML-KEM and
  ML-DSA hold. Hybrid AND composition survives. The damage is present-day forgery
  and decryption of recorded traffic.
- **Tier B** means lattices are broken too. Only symmetric keys, SHA-2, HMAC and
  HKDF, Argon2id, pre-shared keys and stateless hash-based signatures survive.

| ID | Topic | Decision | Consequence |
| --- | --- | --- | --- |
| DEC-21 | Threat target | Tier A is the default target. Tier B is an opt-in hardening for long-lived roots and owned channels | Hybrids are worthless under Tier B. Only DEC-02 (amended), DEC-25 and the pre-shared key paths hedge it |
| DEC-01 (reaffirmed) | KEM set | Keep hybrid X25519 + ML-KEM-768. ML-KEM-1024 is not added | A structural lattice break defeats 1024 as well. Pre-shared keys (DEC-25, DEC-23) are the hedge |
| DEC-02 (amended) | Signature set | ML-DSA-65 stays the general algorithm. **SLH-DSA-SHA2-128s** is added for long-lived roots only: the release root and recovery set (DEC-14) and the offline PKI root (DEC-19). Products verify it with `github.com/cloudflare/circl/sign/slhdsa` and never sign with it. Signing happens offline in separate tooling. Root sets require ECDSA P-256, ML-DSA-65 and SLH-DSA, and all must verify (DEC-03) | Category 1 matches the DEC-04 floor. A signature is 7856 bytes, and bounds must be rechecked per consumer (DEC-08). Stateful LMS and XMSS are rejected (DEC-27) |
| DEC-05 (amended) | Profile default | **New installs** default to the strict or hybrid profile on every surface whose qualification exists. **Existing installs** keep `compat`, but they log a startup warning, and after a 180-day deadline (matching DEC-10's exception expiry) diagnostics report them as degraded. `compat` remains an explicit, audited downgrade | No silent flip of running installs. Proxies and peers that cannot negotiate hybrid TLS need the explicit downgrade |
| DEC-13 (amended) | Pairing | Option (c), a redesign. SRP-2048 is replaced by a single-use, short-lived 256-bit code delivered out of band. That code keys an HMAC or HKDF authentication of the pairing transcript over strict hybrid TLS. DPoP moves to the DEC-03 hybrid set, or to a symmetric proof-of-possession key established at pairing | This is standard pre-shared-key authentication, not a new PAKE, so the earlier exclusion of (b) does not apply. A broken discrete log would otherwise allow offline guessing from a recorded SRP transcript |
| DEC-14 (amended) | Release trust | The PQ verifier becomes **required** on install, update and startup paths once an operator has pinned a PQ root. The PQ root is published out of band in at least two independent channels, and the operator pins it by fingerprint. A PQ anchor delivered inside a P-256-signed update is never trusted. Until a PQ-signed release exists, strict release trust accepts an update only against a SHA-256 digest the operator supplies from a second channel. Updates are not frozen | ML-DSA recovery key custody stays HOLD for the owner. Generating keys is a human step |
| DEC-22 | Exposure rotation | Re-encryption is hygiene, not remediation. Provide tooling and a runbook to rotate secrets that sat in X25519 `age` backups, crossed classical TLS, went through webhook v1 or were uploaded through a GitHub sealed box. Rotate bearer tokens and sessions, and shorten default lifetimes | Copies an adversary already holds cannot be destroyed. Rotation is the only fix |
| DEC-23 | Channel authenticity | Owned clients (CLI, agents, operator and admin automation) pin a private CA that issues ML-DSA certificates (DEC-19), or reach Hikyo over WireGuard with a pre-shared key. Browsers on public web certificates are a registered residual risk | A strict key exchange does not stop active impersonation while server certificates are ECDSA or RSA |
| DEC-24 | Federation authority | An OIDC token, SAML assertion or passkey alone never grants instance-admin authority. Admin actions require a factor Hikyo verifies itself (TOTP) over the DEC-23 channel | Under Tier A, RS and ES tokens, RSA and ECDSA assertions, and ES256 passkeys can be forged |
| DEC-25 | Encrypted webhook | Protocol 3 mixes a 256-bit receiver pre-shared key into the protocol 2 hybrid construction through HKDF. Protocol 1 is deprecated: new installs refuse new protocol 1 targets, and existing ones warn until the DEC-05 deadline | The pre-shared key is the Tier B hedge where Hikyo owns both ends |
| DEC-26 | Build inputs | Release builds get an independent reproducible rebuild that compares digests. New dependencies are cross-checked against a second source, because the Go checksum database signs its tree heads with Ed25519 | Existing `go.sum` SHA-256 pins already hold |
| DEC-27 | Stateful hash-based signatures | LMS and XMSS are rejected | Reusing state without an HSM is catastrophic |
| DEC-28 | Rollout authority, PKI and SSH CA | New rollout enrollments default to strict (Ed25519 + ML-DSA-65, DEC-20 re-enrollment). The DEC-19 offline ML-DSA PKI root is built now. A hybrid ML-DSA SSH CA ships only after OpenSSH support for the chosen algorithm is verified from the upstream release notes | Shorter certificate lifetimes do not help when the CA key itself can be forged |

Residual risks outside Hikyo's control: browser certificates on the public web,
GitHub logins and commit signatures, Sigstore (Fulcio and Rekor), the Go checksum
database, identity providers and Apple notarization.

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
| [ops-spec](./ops-spec.md) (#32; recipient hygiene "exactly one age identity per retention class") | Listed because DEC-08 and DEC-12 touch recipients; no change proposed | DEC-08 |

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
