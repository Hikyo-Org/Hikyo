# Release trust exceptions: external signing and platform limits (#1132)

Status: **drafted for review, not operative**. Nothing here authorizes a signer, a
root, a release or a cutover. It records, for the release and update surface,
the limits that sit outside Hikyo's control, so that no `pqc-auth` claim is made
for a chain that includes them. It extends, and does not replace, the
[exception register](migration.md#exception-register) (E-03, E-11, E-12, E-15,
E-17, E-18) and the [register decisions](../../adr/post-quantum-migration.md#decision-register)
DEC-14 and DEC-15. The route facts for X16, X20 and X24 are in
`docs/security/pqc/external-compatibility.md` on the #1134 branch and are not
copied or edited here.

Owner for every row: **Marc Went** (a person, as DEC-10 requires). Expiry:
180 days from the date a row becomes effective or the next trigger, whichever is
first; two renewals, then an ADR-recorded decision. A row is effective only once
its peer, version, expiry and trigger are filled in by the owner; the version
column below says what was read and what was not.

| ID | Limit | What stays classical | Peer and version read | Claim it blocks | Recheck trigger | Residual risk | Ticket |
| --- | --- | --- | --- | --- | --- | --- | --- |
| R-01 | Sigstore keyless stable and nightly signing (E-03, X16) | Fulcio certificate and Rekor log signatures (ECDSA/Ed25519 by the public-good operator), the GitHub OIDC token | Public-good instance. The only statement read is the Sigstore blog of 2025-06-06, which says the instance waits for PQ support in Go's `crypto` before issuing PQ material; nothing later was read | A PQ claim for any stable manifest, catalog, metadata or provenance that rests on a keyless bundle alone | Sigstore states PQ issuance; cosign or `sigstore-go` ships a PQ bundle profile | A quantum forger of the log or certificate chain can produce a bundle that verifies. The first-party ML-DSA release signature is required in addition, never instead (DEC-15), and only where a verifier is taught to require it | #1134 (E-03) |
| R-02 | Nightly track (E-15) | Keyless only; the nightly manifest, the installer-side recovery check of nightly metadata and catalog by `openssl` with the P-256 recovery key (`install/upgrade-nightly.sh`) | `nightly/v1` profile as built | Any nightly claim, and every claim that depends on `sudo hikyo upgrade` (nightly only), the unattended image replacement or the first-use bridge | A nightly PQ signer is decided by the owner; `upgrade-nightly.sh` gains a reader its host OpenSSL supports | A forged classical update replaces the binary that does the verifying, so this limits every other `pqc-auth` surface too | #1132 |
| R-03 | Image replacement (E-15) | The replacement image verifies itself with its own stamped trust (`internal/app/unattended_upgrade.go`) | Chart and image as built | The same as R-02 | A PQ pin slot exists in the stamped trust | The verifier is whatever the new image brings; an image signed classically brings its own pin | #1132 |
| R-04 | Chart image policy (Kyverno), keyed or keyless mode (E-03) | Kyverno's image verification, Cosign signatures on OCI payloads | Chart templates as built (`chart/hikyo/templates/kyverno-verify-images.yaml`); Kyverno's PQ status was not read | A PQ claim for admitted images | Kyverno or Cosign states PQ verification | Admission accepts a classically signed image | #1134 (E-03) |
| R-05 | Operating system and package signing | Debian, RPM, APK and Arch packages are verified only through the signed release bundle; no repository-level package signing is produced, and the host package manager's own trust is the host's | Not read: dpkg, rpm, apk, pacman signature algorithms on any distribution | A PQ claim for a package installed any other way than through the bundle verifier | A distribution states PQ package signatures | An attacker who can forge the distribution's signature ships a malicious package that the bundle verifier never sees | #1134 (E-03) |
| R-06 | Homebrew cask (nightly and stable) | The cask pins a SHA-256 of the artifact; Homebrew's tap trust and Git transport are the host's | `scripts/release/publish-homebrew-cask.sh` as built | A PQ claim for a Homebrew install | Homebrew states PQ tap signing | The cask file is classically authenticated by Git hosting only | #1134 (E-03) |
| R-07 | Apple code signing and notarization | Developer ID and notarization tickets | **Not touched by #1132.** `docs/release/apple-signing.md` is the canonical policy and notarization submission needs its own authority | A PQ claim for a macOS binary or disk image | Apple states PQ signing | Gatekeeper accepts a classically signed binary, and there is no first-party PQ path on macOS | #1134 (E-03); Apple policy |
| R-08 | Commit signing, Go checksum database, source supply chain (I32) | Git signatures, `sum.golang.org`, GitHub-hosted source | Not read beyond the register | A PQ claim for the source that was built | A source host or Go states PQ support | A forged commit or checksum is built into a signed artifact | #1134 (E-03) |
| R-09 | Fresh-install, first-use and self-update transport (E-11, X20, X24) | Install scripts: HTTPS by the host `curl` to `raw.githubusercontent.com`, `github.com` and `api.github.com` (X24). Go self-update client: HTTPS to GitHub release hosts with a TLS 1.2 minimum (X20, `selfupdate/selfupdate.go`). Both carry a pinned root or hash that is only as authentic as the channel | Host `curl` and TLS library versions unknown (X24); GitHub endpoint groups unknown (X20) | A PQ claim for any host that took its anchor or update through these channels | A bootstrap that does not rely on a classical channel exists; the owner decides | The pinned root hash is only as authentic as the script that carries it, and authenticity of an update is the signed metadata, not the transport | #1132, #1127 (E-08) |
| R-10 | Hosts with an OpenSSL below 3.5 or no PQ reader (E-17) | The bootstrap script verifies with `openssl dgst` and embedded Python; it has no ML-DSA reader, and it is not given one | OpenSSL on a Linux systemd host is the distribution's; the build host here has OpenSSL 4.0.3 only | A PQ claim for any host that updates through that script | The script is retired or a reader its target distributions all support exists | Legacy hosts stay classical indefinitely and cannot be counted by Hikyo | #1132 |
| R-11 | Binaries without a shipping-path call to the PQ readers (E-17) | A binary built before the PQ readers, or built after them with no caller (they are unwired), accepts classical-only updates forever, ignores sidecars, and cannot refuse a floor it does not know | Every shipped version | Any fleet-wide claim | None can be observed; third-party and offline copies are unmeasurable | A forger of classical metadata can still update these hosts | #1132, #1135 (E-17) |
| R-12 | Sole ML-DSA recovery key (E-18, DEC-14) | Custody is **not named**. Losing the sole key leaves no in-band PQ trust change and no PQ-signed reinstall | Not applicable; no key exists | Any activation of the PQ recovery set | The owner names custody before a root is activated | Recovery is an operator-installed root of a higher generation, which is not an authenticated transition **Sequence exhaustion:** a keyset at the maximum sequence is accepted and later keysets are refused even after a generation change, because floors are kept; producing it needs the full recovery set, and the only exit is a fresh installation with no floor from an independently verified source (E-17). The verifier does not cap keyset sequences. The offline-recovery floor rule is that a floor is never lowered and a higher generation keeps every sequence | #1132 (E-18) |
| R-13 | No expiry or freshness bound | `releasetrust` has no clock and the migration policy proposes no cutoff, so "expired" means superseded by sequence | n/a | A freshness or "not stale" claim for any PQ or classical trust document | The owner decides to add a clock or a signed freshness statement; a trusted time source exists | A host served stale-but-current evidence indefinitely (a freeze) is not told. A withheld revocation is invisible until a newer sequence arrives | #1132; #1135 verifies |
| R-14 | Revoked key identities are not remembered | A revocation is remembered through the keyset sequence floor only | n/a | A claim that a revoked release key stays revoked | The verifier records revoked ids, or the owner accepts the rule in the runbook | A later keyset signed by the full recovery set can list a revoked key again; the rule "replace, never re-list" is a procedure, not a control | #1132 |
| R-15 | The claim helper survives a revocation | The persisted record combines the newest keyset with metadata, catalog and release stages verified under older keysets, so `AuthenticityClaim` stays true after a revocation until a stage is verified again | n/a | Any reading of the helper as "the current release signer is valid" | The record gains per-keyset stage binding, or the helper is renamed | A host may report a claim for a release signed by a key a newer keyset revoked | #1132 |
| R-16 | Superseded stable policy | Policy sets carry no floor, so a superseded stable policy stays PQ-valid if a later catalog lists its digest again | n/a | A claim that only the newest delegation is accepted | A policy sequence floor is added | The classical catalog inventory, not PQ, decides which policy is current | #1132 |
| R-17 | Release stage has no digest | The PQ floor stores a release sequence and pin but no digest, so two different PQ-signed manifests at one sequence are not detected by the floor (an approved digest is refused there unless it is the running release) | n/a | A claim of release equivocation detection | The release stage stores a digest | An equivocated release at an accepted sequence is not flagged by the PQ floor | #1132 |
| R-18 | Artifact stage takes no floor | `VerifyPQArtifact` checks the keyset object only against the pin, so a superseded keyset object under the same pin is accepted for an artifact signed by a key a later keyset revoked; `VerifyPQRelease` compares with the floor | n/a | A claim that artifact verification honours a revocation the host has already seen | A floor argument is added to `VerifyPQArtifact`, or the caller contract is enforced where an official path calls it | A caller that passes an older keyset object accepts an artifact signed by a revoked key | #1132 |

## Build input hedges for R-08 (DEC-26)

R-08 stays open. Two checks narrow it, both described in the
[CI guide](../../development/ci.md#build-input-cross-checks): new or changed
`go.sum` pins are compared with the module's VCS origin, and stable releases must
match an independent rebuild that fetches modules from their origins and installs
a SHA-256 pinned Go toolchain. Neither authenticates commits, the publishing
build's own toolchain is not pinned this way, and both checks still rest on
classical TLS to the hosts involved.

### Committing `vendor/`: evaluated, not adopted

Measured on 2026-12-04 with `go mod vendor` at Go 1.27.4:

| Module | Vendored modules | Files | Size | gzip of the tree |
| --- | --- | --- | --- | --- |
| root | 328 | 16411 | 331 MB | 58.6 MB |
| `desktop/` | 37 | 2366 | 33 MB | 5.8 MB |

The repository had 6171 tracked files and a 333 MB pack.

- Integrity gains nothing over `go.sum`. Go does not hash `vendor/` against
  `go.sum`: in a scratch module, a line appended to a vendored dependency built
  and ran under `-mod=vendor`, and `go mod verify` still passed. Committing it
  would therefore add a way to change dependency code that only review catches,
  unless CI also regenerates the tree and requires no diff.
- It does nothing for a new or changed dependency. `go mod vendor` copies from
  the same download the checksum database vouched for; the origin cross-check is
  the second source.
- What it would add: builds without a module proxy, and dependency changes that
  show up as reviewable source diffs. Neither is a DEC-26 requirement, and
  reviewing updates of this size by hand is not realistic.

Decision input: do not commit `vendor/`. Revisit if offline source availability
becomes a requirement.

No row is closed by this change. Each is registered with a named owner and an
unblocking trigger so that the missing control stays visible.
