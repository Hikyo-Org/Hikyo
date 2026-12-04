# PQ release signing, bootstrap and recovery runbook (draft, NOT EXECUTABLE)

> **Not executable.** This is a plan for review, written for
> [#1132](https://github.com/Hikyo-Org/Hikyo/issues/1132). It must not be
> followed on any production system until **the owner names the custody of the
> ML-DSA recovery key** (DEC-14) and the maintainer has reviewed this runbook and
> given security approval, which has not happened. The SLH-DSA recovery key
> (DEC-02 amended) falls under the same hold. No signer exists, no root,
> key or trust file has been created or changed, and no release, tag,
> publication, root activation, notarization submission or environment cutover is
> authorized by this document. It contains no command to run, on purpose: the
> signing tool is not built, and the verifier fixtures generate their own
> nonproduction keys inside tests.
>
> Independent adversarial review is required; cross-provider review is SKIPPED by
> explicit owner instruction (2026-11-02) and is not CLEAN.

The classical procedures stay as they are: [release signing](../release/signing.md),
[online signing](../release/online-signing.md) and
[signed nightlies](signed-nightlies.md). Apple signing and notarization are
untouched; read [Apple signing](../release/apple-signing.md) first if that ever
changes. The verifier behavior this runbook relies on is in
[the #1132 handoff](../handoff/1132-release-verifiers.md); limits it cannot lift
are in [release trust exceptions](../security/pqc/release-trust-exceptions.md).

## What a PQ claim can and cannot say

A `pqc-auth` claim for release and update needs three things at once: a
persisted verification that required every algorithm of the pinned set, an
anchor that reached the host without a forgeable introduction, and every
binary-replacement path closed. Hosts now require the verifier on install,
update and startup once the operator pins a root. The anchor is only as good as
the channel that confirmed its fingerprint (E-11). Paths without a PQ signer
(nightlies, the shell bootstrap scripts, hand-replaced images) rest on an
operator-approved digest or nothing (E-15). **The claim stays HOLD.** Do not
publish wording that says otherwise.

## Roles and keys

| Role | Algorithm set | Held by | Signs | Cannot sign |
| --- | --- | --- | --- | --- |
| Recovery set | P-256 recovery key (existing) **and** an ML-DSA-65 key **and** an SLH-DSA-SHA2-128s key, all required | Owner, offline. ML-DSA and SLH-DSA custody **not named: HOLD** | The PQ keyset, the stable policy, nightly policies and every bridge. On the recovery-signed legacy track also metadata and catalog. The SLH-DSA key additionally co-signs **every release manifest**. The set does **not** sign a root: the root is whatever the operator pins | Routine releases on its own |
| Release set | One ML-DSA-65 release key, valid for a declared release-sequence range | A named maintainer, at the local publish step | Together with the recovery SLH-DSA key, the stable manifest. Alone: optional individual artifacts, and metadata and catalog under a keyless delegation | The keyset, any policy, any bridge, any root |
| Delegated CI | Sigstore keyless identity for the pinned workflow (existing) | GitHub Actions | Unchanged classical evidence only | Anything PQ. CI never holds a PQ key |

Only these algorithm identifiers exist in the PQ form: `ecdsa-p256-sha256`,
`mldsa65` and `slh-dsa-sha2-128s` (FIPS 205 pure mode with context, SPKI per
RFC 9909). SLH-DSA is accepted only for the recovery set and release manifests.
A keyset cannot delegate it. ML-DSA-44, ML-DSA-87, other SLH-DSA parameter sets,
HashSLH-DSA, RSA, Ed25519 and P-384 are refused. Products only verify.

Because the manifest needs the recovery SLH-DSA key, **every release needs an
offline step with recovery material**. If that is too much custody traffic, the
alternative is a separate SLH-DSA release key listed in the keyset; that is a
design change for the owner.

## Preconditions (all must be recorded before any step below)

1. The owner names ML-DSA and SLH-DSA recovery custody and a failure domain
   separate from the datastore and the root key (E-18, DEC-12). Software custody
   only; no HSM or KMS is assumed.
2. A release containing the required-verifier wiring has shipped and the reviewed
   minimum version is recorded. Older builds ignore every PQ setting.
3. The maintainer has reviewed the verifier and this runbook and given security
   approval for enabling a signer. Merging verifier code does not enable a signer.
4. A separate offline signing tool exists and has been reviewed. It is **not
   built**.
5. Every other binary-replacement path is closed or registered: the nightly
   track, the first-use bridge script, hand image replacement and the chart image
   policy.

## Key generation (requirements, not steps)

- Generate on the custodian host with the platform entropy source, through
  protected input and output paths. An ML-DSA seed is 32 bytes and is the whole
  key, stored as seed-only PKCS#8. An SLH-DSA-SHA2-128s private key is 64 bytes
  with a 32-byte public key.
- A private key never appears in argv, a log, an audit record, a receipt, an
  error, a commit or a CI secret. The dangerous-print escape is never used.
- The public key is distributed as a canonical SPKI PEM; the key identity is
  `<algorithm>:` plus a SHA-256 over the length-prefixed domain, algorithm and
  public key bytes. A key file is accepted only when its digest matches the pin.
- Escrow follows the existing rule: a failure domain separate from the datastore
  and the root key. With one maintainer that means separate storage and access
  control, not separate people.

## Offline ceremony: introducing a PQ root (human steps, not yet permitted)

1. On an offline custodian host, generate the ML-DSA-65 and SLH-DSA recovery keys.
   Export only their SPKI public keys.
2. Write the root (`hikyo.dev/trust-root/v2`): the unchanged v1 fields, then
   `pq` with the profile, a generation number and exactly three recovery entries
   in this order: the v1 P-256 recovery key, the ML-DSA-65 key, the SLH-DSA key.
   Encode it canonically (the stable JSON encoding, no trailing newline); any
   other encoding is refused.
3. Compute the fingerprint: SHA-256 of the whole root file. Never publish a
   single key's hash as the fingerprint.
4. A second person, or the owner on a second host, recomputes it from the offline
   material.
5. Publish the fingerprint on at least two independently operated channels. No
   online channel is unforgeable once classical signatures can be forged, and
   several of them together still do not authenticate it. Offer confirmation in
   person, by voice with a maintainer the operator knows, on printed media, or
   over an existing PQ-authenticated channel.
6. Sign the keyset with the full recovery set, then each metadata, catalog and
   policy snapshot that hosts must verify.
7. Operators obtain the root and the three public keys, confirm the fingerprint
   through one of the channels in step 5, and set `HIKYO_PQ_ROOT_FILE`,
   `HIKYO_PQ_ROOT_SHA256` and `HIKYO_PQ_EVIDENCE_DIR`. A pin confirmed only online
   stays under E-11. An update never delivers or changes a pin.

## Offline ceremony: signing a release (human steps, not yet permitted)

The signing input for every document is fixed by the verifier (`PQSigningInput`):
the length-prefixed label for the document kind, the profile, the pin digest and
generation, the ordered required algorithm and key identities, the document kind,
channel, version, subject, source commit, sequence and policy digest, then the
SHA-256 of the exact bytes. Every required algorithm signs the same bytes. ML-DSA
and SLH-DSA use the label as their context. A signature set lists one signature
per required algorithm and nothing else.

1. Build and verify the release by the existing keyless procedure. Do not skip it.
2. Carry `release-manifest.json` to the offline hosts. Read its version, sequence,
   source commit and artifact digests before signing.
3. The maintainer signs with the ML-DSA release key. The owner signs the same
   input with the recovery SLH-DSA key. Combine both into the release set.
4. If metadata, catalog or a policy changed, sign each new snapshot with the keys
   its kind requires.
5. On a different host, lay the files out as the
   [evidence directory](manual-upgrades.md#release-trust-gate) and run an upgrade
   gate or the verifier in `internal/releasetrust` against it.
6. Publish the evidence files beside the release. They are deliberately **not**
   listed in the manifest, because shipped installers refuse an unknown artifact
   kind. Hikyo does not download them: operators place them in their evidence
   directory.
7. Never sign in CI and never sign a document without reading its bytes first.

## Release key rotation and revocation (planned)

- A rotation or revocation is a new keyset at the next sequence, signed by the
  **full** recovery set. One remaining algorithm cannot replace the other.
- Rotation: add the new release key with a start sequence, close the old key's
  range, publish the new keyset. Exactly one entry may cover a release sequence
  and it must not be revoked; two covering entries are refused. A revoked entry
  still counts toward coverage, so when replacing a revoked key remove its entry
  (or close its range before the sequence) rather than adding a second entry
  beside it, or every release is refused (the verifier fails closed).
- Revocation: mark the key revoked in a new keyset sequence. A revoked key
  cannot sign even for sequences it once covered. A host that has verified the
  revoking keyset remembers its sequence, even if it refused that update (at the
  keyset, snapshot or release stage), so an older keyset is refused as a
  rollback. A pinned host persists that floor beside its release-trust state. A
  cache directory that starts empty has no floor, and the floor is a local claim
  (E-17). The verifier does not remember revoked key identities: a later keyset
  signed by the full recovery set could list a revoked key again. Never do so;
  replace the key instead. This is a rule, not a control.
- After a revocation no PQ verification succeeds until a keyset names a new key.
  A pinned host then refuses releases that have PQ evidence; an approved digest
  does not override a failed verification.

## Recovery of a lost or compromised PQ recovery key (planned)

There is no in-band transition. The only recovery is an **operator-installed
root of a higher generation, obtained from an independently verified source**
(an offline reinstall). That is root replacement, not an authenticated
transition, and the claim it supports is limited accordingly (E-11, E-18).

1. Generate a new key for each lost recovery algorithm under the custody rules above.
2. Issue a new PQ root with the next generation and the same P-256 recovery key.
3. Publish a keyset at the next sequence signed by the new full recovery set.
4. Signatures bind the pin digest and generation, so a new generation invalidates
   **every** existing set, not only the keyset. Sign again under the new pin, with
   the new full recovery set and the release key: the keyset, metadata, catalog,
   stable policy, nightly policies, every bridge still in force, the manifest of
   each release that must stay verifiable, and any per-artifact sets. Until a host
   has the new root, it fails against these sidecars, because each document has
   one sidecar name. Old releases' sidecars stop verifying under the new pin.
5. The operator installs the new root on each host from the independent source
   and updates the pinned fingerprint.
   Hosts keep their sequence floors, but each stage must verify again under the
   new pin before any claim is made. A host presented with the old root after the
   new one is refused as a rollback below the generation floor.
6. Treat all evidence signed by the lost key as unverifiable for new decisions,
   and record the loss.
7. Floors are never lowered, so a keyset at an extreme sequence (the maximum
   64-bit value) cannot be superseded even by a new generation. Producing it needs
   the full recovery set, and the only exit is a fresh installation with no floor
   from an independently verified source, which is itself the E-17 gap. Do not
   sign a keyset whose sequence is not the next integer.
8. This departs from the migration policy, which asks that any trust change need
   every required algorithm of the current pinned set. A lost key makes that
   impossible; the departure is registered in the handoff for the owner.

## What the verifier's claim helper means

`AuthenticityClaim` says the persisted record has keyset, metadata, catalog and a
release each verified under the current pin. It stays true after a revocation until
a stage is verified again, because the record keeps stages from earlier keysets. It
does not say the release signer is still valid (R-15), it does not authenticate the
record, and it does not lift E-11 or E-15. Do not use it as a freshness check. A
superseded stable policy that a later catalog lists again is also still accepted
(R-16).

## Rollback

Roll back only to a build at or above the format floor, with valid trust and
retained custody. Never strip PQ verification, lower a persisted floor, re-enable a
revoked key or destroy retained keys. A floor with a newer format than a reader
understands makes that reader refuse the surface; a reader built before the floor
existed cannot refuse (E-17).

## Evidence to keep for each signing event

Candidate commit, pin digest and generation, key identities, the signature set
digests, the verifier output on an independent host, the persisted floor values,
and the exact bytes verified. Local verification, hosted CI, real-provider checks
and runtime acceptance are separate evidence classes and are reported separately.

## Open decisions for the owner

1. Name the ML-DSA and SLH-DSA recovery key custody (blocks everything above).
2. Decide whether the release key is distinct from the recovery key. The verifier
   and fixtures require them distinct; the decided inputs do not say.
3. Accept that every release manifest needs the offline recovery SLH-DSA key, or
   ask for a separate SLH-DSA release key in the keyset.
4. Decide whether the nightly track gets a PQ signer (E-15).
5. Set the DEC-17 latency, CPU and memory thresholds from the measured baseline.

Signing granularity is settled: the owner confirmed it as built on 2026-11-04. The handoff has
the estimated size difference between manifest only and manifest plus every artifact.
