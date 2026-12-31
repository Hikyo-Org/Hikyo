# External compatibility and residual-risk register, v2 (2026-11-03)

Status: **not an operative capability claim. Owner authorized merge of this
documentation on 2026-11-04 (maintainer security approval for this PR only). The owner
recorded the dispositions for F-01 to F-11 on 2026-11-04 (see Follow-ups); F-01, F-04,
F-05 and F-09 are decided; F-03 (in the staged-rollout runbook), F-06, F-08 and
F-10 are recorded (2026-11-23); F-07 is recorded (2026-12-31); F-02 and F-11 stay
open as tracked work.** Tracking [#1134](https://github.com/Hikyo-Org/Hikyo/issues/1134),
under [#1123](https://github.com/Hikyo-Org/Hikyo/issues/1123). Stacked on the
transport policy (PR #1156; the register was written and tested on its head
`f5d5491829d6`; the base has since moved and the sweep was not rerun on it;
main merge-base `b22eb0adb6480b3b2c61b8c86dee6df1a5a552a8`). The tested candidate is named in the
[handoff](../../handoff/1134-external-compat.md). Route rows `Xnn` are new here;
`Inn` is [inventory](inventory.md), `E-nn` and `DEC-nn` are the
[migration register](migration.md#exception-register) and the
[ADR register](../../adr/post-quantum-migration.md#decision-register). This
document changes no DEC row and builds no mechanism. A claim here is only what
a row proves. "Read" means the primary source was read for this document on
**2026-11-03** unless a row states another date.

## Facts that differ from the register

1. **OpenSSH now has a PQ signature.** The register says OpenSSH has none
   (migration "SSH, federation, authenticators", inventory I25, DEC-16). The
   [release notes](https://www.openssh.org/releasenotes.html) say 10.4
   (2026-07-06) added experimental `mldsa44-ed25519` (ML-DSA-44 plus Ed25519,
   composite) and 10.6 (2026-10-06) enabled `ssh-mldsa44-ed25519`. The 10.6 tag
   (`V_10_6_P1`) defines the certificate type `ssh-mldsa44-ed25519-cert`
   (`ssh-mldsa-eddsa.c`) and lists both names in the default key algorithms
   (`myproposal.h`). The [PQ page](https://www.openssh.org/pq.html) still says
   "in the future", so it is stale. **E-02 stands, for different reasons**:
   - the scheme is ML-DSA-44, which DEC-02 excludes (category 2), and DEC-03 did not select a
     composite (option (d));
   - `golang.org/x/crypto` v0.58.0 has no composite type, only pure ML-DSA with
     `@golang.org` certificate names;
   - the standards track is moving: Datatracker shows
     `draft-miller-sshm-mldsa65-ed25519-composite-sigs`, replaced by
     `draft-miller-sshm-mldsa44-ed25519-composite-sigs` (last updated
     2026-06-02), replaced by `draft-miller-sshm-composite-sigs` (-00
     2026-07-23, -01 2026-08-20), replaced by
     [draft-ietf-sshm-composite-sigs-00](https://datatracker.ietf.org/doc/draft-ietf-sshm-composite-sigs/)
     (SSHM working group stream, Standards Track intended, 2026-08-21). The
     current draft defines `ssh-mldsa44-ed25519` and `ssh-mldsa87-p384`, key and
     signature names only; OpenSSH's certificate type is its own. An ML-DSA-65
     composite existed in the first draft and is not in the current one.

   Local OpenSSH is 10.3p1, so 10.6 behavior is NOTRUN.

   **Recheck 2026-12-04 (DEC-28, SSH CA), primary sources.** DEC-28 ships a hybrid
   ML-DSA SSH CA only after OpenSSH support for the chosen algorithm is verified.
   Result: **not implemented**; E-02 stands (DEC-28).
   - [Release notes](https://www.openssh.org/releasenotes.html): 10.6 (2026-10-06)
     enabled `ssh-mldsa44-ed25519` without the earlier `@openssh.com` suffix;
     10.6p2 (2026-11-05) lists as a bugfix that it enables the name "as an allowed
     CA signature algorithm". Tag `V_10_6_P2` lists it in `SSH_ALLOWED_CA_SIGALGS`
     and defines `ssh-mldsa44-ed25519-cert`
     ([myproposal.h](https://github.com/openssh/openssh-portable/blob/V_10_6_P2/myproposal.h),
     [ssh-mldsa-eddsa.c](https://github.com/openssh/openssh-portable/blob/V_10_6_P2/ssh-mldsa-eddsa.c)).
     A CA signature therefore needs 10.6p2 or later.
   - [draft-ietf-sshm-composite-sigs-01](https://www.ietf.org/archive/id/draft-ietf-sshm-composite-sigs-01.txt)
     (2026-11-17, an Internet-Draft, not an RFC) now also defines the certificate
     format and the names `ssh-mldsa44-ed25519-cert` and `ssh-mldsa87-p384-cert`
     (section 5). This supersedes "key and signature names only" above. The IANA
     [SSH parameters registry](https://www.iana.org/assignments/ssh-parameters/ssh-parameters.xhtml)
     lists `ssh-mldsa44-ed25519` and `ssh-mldsa87-p384`.
   - **No released OpenSSH supports an ML-DSA-65 user certificate.** `V_10_6_P2`
     has no ML-DSA-65 composite and no pure `ssh-mldsa-65`
     ([draft-sfluhrer-ssh-mldsa](https://datatracker.ietf.org/doc/draft-sfluhrer-ssh-mldsa/)).
     The individual
     [ML-DSA-65 composite draft](https://datatracker.ietf.org/doc/draft-miller-sshm-mldsa65-ed25519-composite-sigs/)
     expired on 2026-10-30.
   - The one supported name uses ML-DSA-44, which DEC-02 excludes and which the
     owner declined for SSH on 2026-11-04 (F-04). Adopting it needs a new owner
     decision. The F-04 recheck trigger (a composite without ML-DSA-44 in
     OpenSSH, or support in `x/crypto`) was checked for OpenSSH only; `x/crypto`
     was not rechecked.
2. **RFC 9964 is published** ([ML-DSA for JOSE and COSE](https://www.rfc-editor.org/rfc/rfc9964),
   May 2026). The IANA [COSE registry XML](https://www.iana.org/assignments/cose/cose.xml)
   lists algorithms `ML-DSA-44`, `ML-DSA-65`, `ML-DSA-87` = -48/-49/-50 (reference
   RFC 9964, "Recommended: Yes", registered 2025-04-24, updated 2025-10-24) and
   key type `AKP` = 7 (reference RFC 9964; that registry has no "Recommended"
   column for key types). The IANA [JOSE registry XML](https://www.iana.org/assignments/jose/jose.xml)
   lists `alg` `ML-DSA-44`, `ML-DSA-65`, `ML-DSA-87`, "Implementation Requirements:
   Optional", same dates. Migration says the JOSE identifier status "was not
   checked". `go-jose` v4.1.6, the pin when this was written, had no ML-DSA. v4.1.8
   (2026-11-02) added it behind a `go1.27` build tag and `dev` now pins v4.1.9
   (rechecked 2026-11-23, F-06); Hikyo's key loader and signature allowlists
   still accept no ML-DSA, so E-04 holds, but "no identifier exists" is no
   longer the reason.
3. **WebAuthn Level 3 is a W3C Recommendation (2026-08-25).** Its full text
   contains no mention of ML-DSA or post-quantum (0 matches, whole document
   read locally). ML-DSA credentials ride the generic COSE algorithm field.
4. **No external route has a strict setting.** Each selector: the server reads `HIKYO_TLS_PROFILE`
   (`internal/config/config.go:657`) for the listener only; the CLI uses the
   per-origin trust entry field `tls_profile` (`internal/cli/trust.go:91`); the
   operator client reads `spec.tlsProfile` of its `HikyoInstance` (since
   2026-12-31, #1127; see
   [transport policy](../../operations/transport-policy.md)). No adapter,
   federation, mail, SAML metadata, PostgreSQL, update, pairing or SDK transport
   reads any of them. This is by decision (hop table, E-08). Pairing v2 needs no
   setting: its own requests always require the strict key exchange. See
   [strict-route refusal](#strict-route-refusal).
5. **GitHub's SSH now offers `mlkem768x25519-sha256`.** The
   [GitHub changelog of 2026-09-22](https://github.blog/changelog/2026-09-22-security-improvements-for-ssh/)
   says it will be enabled on github.com and GitHub Enterprise Cloud with data
   residency, **except the US region**, on 2026-10-14, and in GitHub Enterprise
   Server 3.24. The [2025-09-15 blog](https://github.blog/engineering/platform-security/post-quantum-security-for-ssh-access-on-github/)
   had announced `sntrup761x25519-sha512` (also not in the US region). A
   credential-free handshake from OpenSSH 10.3p1 to github.com on 2026-11-03
   negotiated `mlkem768x25519-sha256` with host key `ssh-ed25519`, fingerprint
   `SHA256:+DiY3wvvV6TuJJhbpZisF/zLDA0zPMSvHdkr4UvCOqU`, equal to the Ed25519
   fingerprint in `api.github.com/meta`; it ended at "Permission denied
   (publickey)" with no key offered. Whether `sntrup761x25519-sha512` is still
   offered was not tested. Hikyo's GitHub adapter uses HTTPS, not SSH, so this
   is peer context (X07), not a Hikyo route.
6. **GitHub documents "Libsodium sealed boxes", not X25519.** The
   [concepts page](https://docs.github.com/en/actions/concepts/security/secrets)
   says "Secrets use Libsodium sealed boxes, so that they are encrypted before
   reaching GitHub"; the [REST guide](https://docs.github.com/en/rest/guides/encrypting-secrets-for-the-rest-api)
   says "encrypt the secret value using libsodium". Neither names X25519; that
   is a property of [libsodium's sealed box](https://libsodium.gitbook.io/doc/public-key_cryptography/sealed_boxes).
7. **PostgreSQL 18's default `ssl_groups` is `X25519:prime256v1`**: no hybrid
   group unless the operator sets one. Measured on 2026-12-31 (F-07): the primary
   store and the dynamic-secret provider connect **classically by default**. They
   use the hybrid group over TLS 1.3 when the server lists `X25519MLKEM768` first, see [database result](#database-result-x13-f-07).
8. **OIDC also accepts PS256/384/512.** `internal/oidcrp/oidcrp.go:34-38`
   allows RS, ES and PS families; **inventory I18 omits PS** and is wrong by that
   much. The signature family is still classical.
9. **AWS KMS has ML-KEM key specs.** The [key spec reference](https://docs.aws.amazon.com/kms/latest/developerguide/asymmetric-key-specs.html)
   lists `ML_KEM_512/768/1024` (Encapsulate, Decapsulate) beside `ML_DSA_44/65/87`.
   Hikyo uses no KMS key for its own custody (software, DEC-12), so this is out of profile
   today but matters if an external custody seam is ever designed.
10. Statements now stale, for the owner's next version, not edited here:
    migration "SSH, federation, authenticators" ("no PQ signatures"), inventory
    I25 and I18, the DEC-16 consequence column, and migration's "JOSE ML-DSA
    identifier's status was not checked". A dated pointer in migration links this
    document.

## Classifications

| Class | Meaning here |
| --- | --- |
| verified supported | An actual client and peer pair ran with the claimed PQ property and downgrade behavior observed |
| compatibility-only | A primary document or a first-party decision describes the peer, the route works, and no PQ claim is possible or made |
| blocked | A PQ path needs something unavailable (standard, library, owner decision) |
| unknown | Peer behavior not read or not run; no claim |
| out of profile | Hikyo is not a party to the cryptography or the owner excluded it |

**No route is "verified supported".** Local fixtures qualified two partial
properties (X01 wire format, X07/X08 negotiation) and none qualified a PQ
authenticity property.

## Sweep scope

Routes were gathered by searching non-test Go under `internal` and `cmd` for
`http.Client{`, `http.Transport{`, `DefaultTransport`, `DefaultClient`, `tls.Dial`,
`tls.Config{`, `net.Dial`, `.DialContext`, `ProxyFromEnvironment`,
`rest.InClusterConfig`, `rest.Config`, `clientcmd`, `kubernetes.New`,
`http.NewRequest`, `http.Get(`, `.Do(req`, `DefaultTransport.(*http.Transport).Clone`,
`LoadDefaultConfig`, `DefaultConfig()`, `ClientContext`. Every Go hit is a row
below or local-only:
the CLI and operator clients to Hikyo (I11, owned, #1127), `internal/updater`
(unix socket), `internal/hostupgrade` and `internal/app/unattended_process.go`
(local health probes configured by the operator), `internal/netpolicy` (library),
`internal/mailtest`, `internal/tlstest` (fixtures), `internal/diagnostics` (a wrapper; three of its four callers pass an `updatecheck` client, and `internal/cli/client.go:162` wraps the CLI trust-entry transport, I11, #1127). `internal/repscan` runs a
local `git` with remote access disabled. Inbound listeners are I09 (#1127). The
re-sweep with the `DefaultTransport` and `LoadDefaultConfig` terms found the SAML
metadata proxy leg (X11), the AWS STS and ambient credential chain (X23), and
ambient SDK defaults already in X15. **Shell scripts are in scope only for
`install/install.sh.in` and `install/upgrade-nightly.sh`** (X24); release
publishing scripts, CI workflows and container pulls are not examined here and
are E-03, E-11 and E-15. A later census that finds another outbound client must
add a row.

## Table A: facts

Versions in Tables A and B and the exception terms are candidate-time
snapshots unless a row says otherwise. The rows X10, X12, X15, X22, E-04
and E-13 were updated to the `dev` pins on 2026-11-23; every other version
is a snapshot and was not re-measured. Known drifts on `dev`:
`golang.org/x/crypto` v0.59.0 (rows say v0.58.0), Go 1.27.4 (rows say
1.27.3), `go-mail` v0.8.2 (rows say
v0.8.1), `go-smtp` v0.26.0 (rows say v0.25.0) and `aws-sdk-go-v2` v1.48.0
(rows say v1.47.5). The X13 row was measured on 2026-12-31 with its own versions.

Lifetime `H` is the confidentiality or verification horizon from the
[inventory](inventory.md). "Chain" cells say "not observed" where no handshake
was captured: Go's verifier also accepts ML-DSA chains (profiles.md TLS detail),
so a classical chain is never assumed.

| ID | Route (inventory) | Protocol or contract | Peer / library version | H | KEX / encryption | Signature family | Anchor | Wrapping and recovery |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| X01 | GitHub Actions secret submission (I15) | `PUT .../actions/secrets` with `encrypted_value` and `key_id`, value "encrypted with LibSodium" ([REST reference](https://docs.github.com/en/rest/actions/secrets)) | Hikyo `x/crypto` v0.58.0 `nacl/box`; libsodium 1.0.22 (local) | Until the secret or repo key is rotated | Sealed box: X25519 + XSalsa20-Poly1305, ephemeral sender key, no sender authentication (libsodium doc). Provider key version via `key_id` | none (anonymous box); transport authenticity is X02 | Provider public key fetched over X02 | Provider-held decryption key; recovery is re-fetch and re-submit (`internal/crypto/sealed_box.go:20`, `internal/adapter/githubactions/module.go:27`) |
| X02 | GitHub REST API TLS and provider storage (I14) | HTTPS, `MinVersion` TLS 1.2 (`githubactions/client.go:312`) | GitHub endpoint version unknown; Go 1.27.3 offers `X25519MLKEM768` by default ([Go docs](https://pkg.go.dev/crypto/tls)) | Provider retains plaintext after decrypt | Negotiated group unknown (NOTRUN). Provider storage encryption not documented in sources read | Chain not observed | WebPKI | Credential refresh |
| X03 | GitLab, Forgejo (I14) | HTTPS REST (`gitlab/client.go:194`, `forgejo/client.go:110`) | Peer-defined (SaaS or self-hosted) | As X02 | Peer-controlled; unknown | Chain not observed; optional pin or bundle (GitLab) | Operator CA or WebPKI | Credential refresh |
| X04 | Vault KV adapter (I14) | HTTPS (`vaultkv/credential.go:133`) | Peer build unknown | As X02 | Peer-controlled; unknown | Chain not observed | Operator CA | Credential refresh |
| X05 | AWS Secrets Manager (I14) | HTTPS via `aws-sdk-go-v2` v1.47.5 (`awssm/client.go:166`) | [AWS blog 2025-04-07](https://aws.amazon.com/blogs/security/ml-kem-post-quantum-tls-now-supported-in-aws-kms-acm-and-secrets-manager/): AWS limits the claim to KMS, ACM and Secrets Manager **non-FIPS** endpoints in all `aws`-partition Regions, and the client must offer ML-KEM (`X25519MLKEM768`). STS and the ambient chain are not named (X23). [Secrets Manager doc](https://docs.aws.amazon.com/secretsmanager/latest/userguide/pqtls.html): all Regions except China, no group named | As X02 | Documented for Secrets Manager endpoints only: hybrid on non-FIPS endpoints. Hikyo's Go TLS offers it by default. Negotiated group NOTRUN | Chain not observed | WebPKI | Credential refresh |
| X06 | Cloudflare API (I14) | HTTPS (`cloudflare/client.go:185`) | [Cloudflare docs](https://developers.cloudflare.com/ssl/post-quantum-cryptography/): sites and APIs served through Cloudflare over TLS 1.3 support hybrid; `api.cloudflare.com` is not named | As X02 | Documented for Cloudflare-served APIs; this host unknown | ML-DSA only Cloudflare-to-origin; visitor side "still under development" (doc) | WebPKI | Token refresh |
| X07 | OpenSSH session key exchange (I25; Hikyo is not a party) | SSH transport | Local OpenSSH 10.3p1 (LibreSSL 3.3.6); `mlkem768x25519-sha256` default since 10.0 ([RFC 10042](https://www.rfc-editor.org/rfc/rfc10042), Informational, Aug 2026); github.com offers it (fact 5) | Session lifetime | **Hybrid**: `mlkem768x25519-sha256` observed (fixture) | Host key `ssh-ed25519` in the fixture (a fixture property); a 10.6 client also offers `ssh-mldsa44-ed25519` | Operator `known_hosts` | n/a |
| X08 | SSH CA certificates and KRL (I25) | OpenSSH user certificates and KRL (`internal/sshca`) | Hikyo `x/crypto/ssh` v0.58.0; OpenSSH 10.6 composite (fact 1) | CA trust lifetime: until the CA leaves every sshd `TrustedUserCAKeys`. Hikyo-issued certificates are bounded by TTL; a forged one is not | n/a | **Classical** CA, observed with `ssh-keygen -L`: Ed25519 (`ssh-ed25519`), ECDSA P-256 (`ecdsa-sha2-nistp256`), RSA 3072 (`rsa-sha2-512`) (`sshca/keys.go:39-45`). The user key in the fixture is Ed25519 (`ED25519-CERT` is its type, not the CA's signature) | sshd `TrustedUserCAKeys` / KRL | CA rollover; KRL; sealed CA key |
| X09 | WebAuthn / COSE (I19) | WebAuthn L3 REC 2026-08-25; COSE IANA entries (fact 2) | `go-webauthn` v0.18.2 (verifies ML-DSA AKP on go1.27); authenticator versions unknown | Credential lifetime | n/a | RP offers the library default list, classical (`webauthnrp.go:104`, no `WithCredentialParameters`); no ML-DSA credential is created | Authenticator and RP ID | Other credentials; recovery codes |
| X10 | OIDC id_token and JWKS signing (I17, I18) | OIDC/JOSE; RFC 9964 defines JOSE `ML-DSA-65` | `go-oidc` v3.21.0, `go-jose` v4.1.9 (rechecked `dev` pin; candidate v4.1.6; ML-DSA in `mldsa.go` since v4.1.8, Go 1.27 build tag; not accepted by Hikyo's allowlists) | Token validity | n/a | Accepts RS256/384/512, ES256/384/512, PS256/384/512 only (`oidcrp.go:34-38`, `oidcfed.go:119,128`) | IdP JWKS over X11 | Admin reconfigures; re-fetch |
| X11 | Federation TLS: discovery, JWKS, token, userinfo, SAML metadata (I17) | HTTPS (`federationhttp/client.go:137`, `ca.go:57`, `oidcfed.go:343`, `oauth2rp.go:68` default transport). **SAML metadata leg:** `saml_providers.go:977` clones `http.DefaultTransport`, keeping ambient `ProxyFromEnvironment`, and `:1115` runs TLS to an `https://` proxy before the nested session; the proxy is outside any claim | IdP peer unknown | Token or assertion | Peer-controlled; Go default offered; unknown | Chain not observed | IdP CA or WebPKI | Re-fetch |
| X12 | SAML SP and IdP signing (I18) | XML-DSig; allowlist `samlsp/response.go:43` | `gosaml2` v0.12.0, `goxmldsig` v1.6.1 (latest release 2026-08-04; RSA and ECDSA only, no ML-DSA); an ML-DSA identifier exists only in an Internet-Draft ([draft-eastlake-rfc9231bis-xmlsec-uris-11](https://datatracker.ietf.org/doc/html/draft-eastlake-rfc9231bis-xmlsec-uris), 2026-11-19, latest revision at 2026-11-23; the URIs are unchanged from -09 (2026-08-21), `http://www.w3.org/2026/08/xmldsig-more#ml-dsa-65`), not an RFC or W3C Recommendation | Assertion window; SP key 10 years | n/a | RSA-SHA256/384/512, ECDSA-SHA256/384/512; SP key RSA-3072 | IdP metadata, confirmed | SP key rollover |
| X13 | Database client crypto: primary and dynamic PostgreSQL (I12, I13) | PostgreSQL TLS; `verify-full` required except `localhost`, loopback IPs and unix sockets (`config.go:1533-1571`, `postgres.go:94`) | `pgx` v5.14.1; PostgreSQL 18 default `ssl_groups` `X25519:prime256v1` ([docs](https://www.postgresql.org/docs/current/runtime-config-connection.html)) | Database copies | Server-controlled; hybrid needs an operator-set group on an OpenSSL build that has it ([measured 2026-12-31](#database-result-x13-f-07)) | Not asserted by the test; classical in its fixture | Operator CA | Database restore |
| X14 | Cloud and provider key custody (I08, I22) | Hikyo custody is software only (DEC-12); no KMS key is used for Hikyo's own keys | AWS KMS [key specs](https://docs.aws.amazon.com/kms/latest/developerguide/asymmetric-key-specs.html) (undated page): `ML_DSA_44/65/87`, `ML_KEM_512/768/1024`, `SYMMETRIC_DEFAULT` AES-256-GCM | n/a | n/a | n/a | n/a | n/a |
| X15 | SOPS, kubeconfig and OpenBao imports, ambient SDK sources, **and key services SOPS contacts** (I28, I30) | SOPS file decryption with the ambient keyring: age, GPG, and KMS, Vault Transit and the other SOPS key sources `gcpkms`, `azkv`, `hcvault`, `hckms`; "a file encrypted to a KMS or Vault Transit key CONTACTS THAT KEY SERVICE" (`importer/sops.go:20-23`, `cli/importer.go:233`); `importer/k8s.go:66,251`, `importer/vault.go:267` | `sops` v3.13.3, `client-go` v0.37.2 (rechecked `dev` pin; candidate v0.37.1), `openbao/api/v2` v2.7.1; key-service builds unknown | Source ciphertext and data keys | Source key policy (age X25519, PGP, KMS) and source TLS | Source | Source operator | Re-import |
| X16 | Third-party trust services (I26, I27, I31, I32; E-03) | Sigstore, Kyverno image verification and chart policy, Apple, OS packages, Go checksum database, commit signing | Read 2026-11-23: the sources read state no PQ issuance or signing in production. **Sigstore:** [Post-Quantum Cryptography for Sigstore](https://blog.sigstore.dev/pqc-sigstore/) (2026-10-02) targets a production-ready PQC public instance for mid-2027, names ML-DSA, and keeps the classical instance running until a turndown tentatively 2029 or 2030; it describes no PQC capability as live and keeps Rekor v1 the default. It supersedes the [2025-06-06 post](https://blog.sigstore.dev/post-quantum-2025/) ("will wait for reliable and vetted PQCA to be part of Go's `crypto` package"); [Trail of Bits, 2026-01-29](https://blog.trailofbits.com/2026/01/29/building-cryptographic-agility-into-sigstore/) describes algorithm-agility work and ML-DSA prototypes, not a deployment. **Apple:** [Apple Platform Security, quantum-secure cryptography](https://support.apple.com/guide/security/secc7c82e533/web) (published 2026-01-28) lists iMessage PQ3 (iOS 17.4), quantum-secure TLS in the developer networking APIs and CryptoKit ML-KEM and ML-DSA (iOS 26), and SSH key exchange (macOS 26); it makes no statement that code signing, update signing or certificate issuance is post-quantum. **OS packages:** [Red Hat, 2025-10-07, updated 2026-02-27](https://developers.redhat.com/articles/2025/10/07/signing-rpm-packages-using-quantum-resistant-cryptography) calls RPM hybrid ML-DSA signing (RPM 6, RHEL 10.1) a technology preview "not intended for production use" and does not say Red Hat's own repositories are signed with it; [Ubuntu 26.04 post](https://discourse.ubuntu.com/t/post-quantum-support-in-the-upcoming-26-04-lts/76840) (2026-02-12) covers key exchange and library ML-DSA, not archive signing; no Debian or Ubuntu archive PQ signing statement found. **Commit signing:** [RFC 9980](https://www.rfc-editor.org/rfc/rfc9980) (June 2026) standardizes ML-DSA+Ed25519 composite OpenPGP signatures, but [GitHub's commit-signature documentation](https://docs.github.com/en/authentication/managing-commit-signature-verification/about-commit-signature-verification) lists only GPG, SSH and S/MIME verification and says nothing on PQ. **Kyverno:** no PQ statement found in the v1.17 or v1.18 announcements or the `verifyImages` docs (latest release v1.20.0, 2026-11-12, release notes not read in full) and no PQ issue in its repository. **Go checksum database:** no PQ statement found; the [design](https://go.googlesource.com/proposal/+/refs/heads/master/design/25530-sumdb.md) signs tree heads and allows a new log URL, and no Go issue on PQ signing was found | Release and source history | n/a | None found for Kyverno, Apple signing, Debian or Ubuntu archives, sumdb or GitHub commit verification; Sigstore, Red Hat RPM and OpenPGP are plans, previews or specs | Service operators | Vendor process |
| X17 | Mail relay (I16) | SMTP over TLS or STARTTLS, `MinVersion` TLS 1.2 (`mail.go:107`) | `go-mail` v0.8.1, `go-smtp` v0.25.0; relay unknown | Retained mail | Relay-controlled; unknown | Chain not observed | Relay CA | Credential update |
| X18 | TLS terminators outside the process (I10) | Reverse proxy, ingress, CDN | Operator topology unknown | Unknown | Outside the process | Operator | Operator | Operator |
| X19 | Encrypted webhook delivery to a receiver (I14, I21) | HTTPS push of an age-encrypted envelope (`encryptedwebhook/client.go:118-120`, public-egress dialer) | Receiver build unknown; protocol 1 payload is age X25519 (first-party, PQ version is #1128) | Receiver retention; envelope at most 5 min | Payload: age X25519 (classical). TLS hop: receiver-controlled; unknown | Chain not observed; ack Ed25519 | Receiver CA or WebPKI | New generation moves the destination id |
| X20 | Update check, release download, self-update (I11, I26) | HTTPS to GitHub release hosts (`updatecheck/source.go:88`, `releaseDownloadHost`; `selfupdate/selfupdate.go:61`), public dialer, TLS 1.2 minimum | GitHub endpoint unknown | Public data; authenticity is I26 | Peer-controlled; unknown | Authenticity is signed metadata (P-256, E-11, E-15), not the TLS chain | WebPKI plus pinned release trust | Reinstall |
| X21 | Pairing: remote fetch, directory, identity probe, proxy leg (I11, I20) | HTTPS to another Hikyo instance (`internal/remotefetch`). [Pairing v2](pairing-v2.md): redemption checks a leaf SPKI pin, a directory request proves the pairing key. v1 connections and static credentials: leaf SPKI pin | Peer is a Hikyo instance; its listener may be strict (#1127) | Pairing credentials | v2 requests always strict; v1 connections, static credentials, the identity probe and the proxy leg at compat (Go default offered). The peer may be strict | v1 connections and static credentials: the pin replaces chain verification (E-20); v1 adds a classical DPoP proof (E-01), a static credential is a bearer token. v2: HMAC proofs bound to the connection; the pin is checked only at redemption. Identity probe and proxy leg: normal chain and hostname checks | Pin read over a classical chain | Revoke, re-pair |
| X22 | Kubernetes API and kubelet (I30) | Bearer-token HTTPS via client-go (`cmd/hikyo/config_rollout.go:59`, `app/self_config_deployment.go:106`, `operator/manager.go:124`, `storagehealth/kubernetes.go:60`) | `client-go` v0.37.2 (rechecked `dev` pin; candidate v0.37.1); API server and kubelet builds unknown | Short-lived tokens | Cluster-controlled; unknown | Cluster CA, chain not observed | Cluster CA | Token refresh |
| X23 | AWS STS and the ambient credential chain (I14) | Separate `sts.<region>` endpoint (`awssm/auth.go:265-267`) with its own client and `STSAllowedCIDRs` dialer (`client.go:162-168`); AssumeRole and WebIdentity (`auth.go:289-302`); `LoadDefaultConfig` (`auth.go:313`) whose SDK-owned sources (IMDS, ECS, IRSA files) keep the SDK transport (`auth.go:270-272`). **Read from code, not run** | `aws-sdk-go-v2` v1.47.5; STS is not named in the AWS blog (X05) | Temporary credentials until expiry | STS: peer-controlled, unknown. Default IMDS (`http://169.254.169.254`) and ECS (`http://169.254.170.2`) endpoints: plain HTTP, no TLS | STS chain not observed; no chain on the plain-HTTP default IMDS and ECS endpoints | WebPKI; link-local or private ambient endpoints | Re-assume the role |
| X24 | Installer downloads (I26; Hikyo's Go TLS does not apply) | `curl --proto =https` to the release source (`install/install.sh.in:78`, which also sets `--tlsv1.2`), and to `api.github.com`, `github.com` releases including cosign, and `raw.githubusercontent.com` (`install/upgrade-nightly.sh:365-380`, no `--tlsv1.2`) | Host `curl` and its TLS library; versions unknown | Public artifacts | Host-library-defined; unknown | Authenticity is pinned root hash and signed metadata (E-11, E-15), not this transport | Pinned root hash | Reinstall |
## Table B: disposition

Classification, evidence, recheck trigger, consumer impact if a strict-style
policy is demanded, concrete follow-up, and the exception. Owner for every row is
**Marc Went** (default under DEC-10). Follow-ups `F-nn` are filed as #1175 to #1185.

| ID | Class | Evidence (read 2026-11-03) | Recheck trigger | Consumer impact | Follow-up | Exception |
| --- | --- | --- | --- | --- | --- | --- |
| X01 | compatibility-only | source: GitHub docs, libsodium doc; local: wire-shape test, libsodium 1.0.22 interop both ways; provider NOTRUN | GitHub docs name a different algorithm or PQ, or a new `key_id` scheme | Strict does not govern this route and does not disable it; no PQ alternative may replace the envelope | F-01 (decided 2026-11-04: stays exception E-06) | E-06 |
| X02 | unknown | source: Go docs; no GitHub HTTPS evidence read; provider NOTRUN | GitHub states a PQ TLS group, or a capture is authorized | Unknown | F-02 | E-07, E-08 |
| X03 | unknown | none beyond source | A peer's build is named | Unknown | F-02 | E-07, E-08 |
| X04 | unknown | none beyond source | Peer build named | Unknown | F-02 | E-07, E-08 |
| X05 | compatibility-only | source: AWS blog and doc; negotiated group NOTRUN; AWS limits the claim to non-FIPS endpoints | Authorized capture; AWS states FIPS endpoint support | Strict could work only where a non-FIPS endpoint negotiates the group | F-02 | E-07, E-08 |
| X06 | unknown | source: Cloudflare doc does not name `api.cloudflare.com` | Capture or doc names the host | Unknown | F-02 | E-07, E-08 |
| X07 | out of profile | local: OpenSSH 10.3p1 negotiated `mlkem768x25519-sha256`; classical-only client accepted by default sshd; refused with `KexAlgorithms mlkem768x25519-sha256`; github.com handshake (fact 5) | **Fired:** OpenSSH 10.6 offers a PQ signature by default; remaining: an operator names a fleet | The control is sshd `KexAlgorithms` (fixture). `WarnWeakCrypto` only logs a weak client and is not a control. Hikyo carries no SSH session | F-03 done (#1177): [runbook section](../../operations/pqc-staged-rollout.md#operator-owned-hybrid-only-ssh-key-exchange-x07-f-03) | E-02 limits only the signatures |
| X08 | blocked | source: closed set refuses ML-DSA keys; local: Ed25519, ECDSA and RSA CA certificates accepted by real sshd, CA family read with `ssh-keygen -L`; 10.6 composite NOTRUN | `x/crypto` adds the OpenSSH composite; the composite draft becomes an RFC; OpenSSH or the draft adds ML-DSA-65; owner revisits DEC-02 or DEC-03 | Existing classical CAs unchanged; no strict possible | F-04 (decided 2026-11-04): the composite is not adopted (ML-DSA-44 is outside DEC-02, DEC-03 did not select composites) | E-02 |
| X09 | unknown | source: IANA, W3C, go-webauthn; no primary authenticator or platform statement read | A primary authenticator statement; a change of position on credential parameters | RP creates classical credentials only; offering library PQC parameters would include ML-DSA-44 (excluded by DEC-02) | F-05 (decided 2026-11-04): classical credentials only | E-05 |
| X10 | blocked | source: RFC 9964 and Hikyo allowlists; `go-jose` v4.1.9 (rechecked `dev` pin; candidate v4.1.6) has ML-DSA (Go 1.27) but the allowlists and key loader refuse it | Hikyo widens key loading and the allowlist together (tracked in #1180; see the F-06 row and commit 5a6606bfd, which closed #1191); an IdP issues one | A PQ-only IdP fails at verify (closed allowlist) | F-06 recheck recorded (#1180 stays open): #1130 and #1132 notes posted 2026-11-23 | E-04 |
| X11 | unknown | source only, including the SAML metadata proxy leg | As X02 | Unknown | F-02 | E-04, E-08 |
| X12 | blocked | source: allowlist; ML-DSA identifier only in an Internet-Draft (-11, 2026-11-19); `goxmldsig` v1.6.1 has none | The identifier is published as an RFC or W3C Recommendation; `goxmldsig` supports it | As X10 | F-06 recheck recorded (#1180 stays open) | E-04 |
| X13 | compatibility-only | test negotiation: `x25519` with PostgreSQL 18 defaults, `x25519mlkem768` once `ssl_groups` lists it first; `verify-full` enforced | PostgreSQL enables a hybrid group by default | Strict is not selectable; server-controlled | F-07 done (#1181) | E-08 |
| X14 | out of profile | source: AWS key spec reference; Hikyo custody is software only, so no KMS key is used for Hikyo's own keys | An external custody seam is designed | None for Hikyo keys | none | none (key-service contact is X15, E-13) |
| X15 | unknown | source: `importer/sops.go` disclosure; key-service builds and the `gcpkms`, `azkv`, `hcvault`, `hckms` sources not read. **No PQ claim** covers the SOPS, kubeconfig and OpenBao imports or the key services SOPS contacts (F-08, [qualification](qualification.md)) | Source key policy named per import | Imports carry the source's policy; a KMS or Vault Transit file contacts that service | F-08 done (#1182); the operator runbook wording for import sources is #1135 scope and outside #1182 | E-13 |
| X16 | unknown | source: statements read 2026-11-23 (X16 row); none states PQ issuance or signing in service; Sigstore targets mid-2027 | A service states PQ issuance or signing in production | None | F-10 done (#1184); recheck at the trigger | E-03 |
| X17 | unknown | source only | Relay named | Unknown | F-02 | E-07, E-08 |
| X18 | out of profile | none | Topology supplied | Outside the claim | none | E-08 |
| X19 | unknown | source only; payload PQ is #1128 | Receiver named; #1128 lands | Strict would affect only the TLS leg; envelope is first-party | F-02; payload: #1128 | E-07, E-08 |
| X20 | unknown | source: hop table says compat; peer not read | GitHub states a TLS group | Strict not selectable | F-02 | E-08; authenticity E-11, E-15 (#1132) |
| X21 | compatibility-only | source: hop table and #1127 handoff (first-party peer). Updated 2026-12-31: v2 requests are strict without a setting; local: a test in `internal/isolation/remote_pairing_e2e_test.go` shows that redemption refuses a listener that offers only `X25519`; for directory requests the evidence is source only (`channelBound` in `internal/remotefetch/pairing.go`) | #1130: v2 qualified, v1 connections gone | v2 already requires it. Elsewhere on this route strict is not selectable. It gives confidentiality only (E-20) | #1130 | E-01, E-08, E-20 (owned by #1130, #1127) |
| X22 | unknown | source only | Cluster build named | Unknown | F-02 | E-08 |
| X23 | unknown | source: `awssm/auth.go`, `client.go` (code read, not run); the AWS blog does not name STS | An authorized run of each ambient source; AWS names STS | Strict not selectable; SDK-owned sources bypass the vetted transport | F-02, F-11 | E-07, E-08 |
| X24 | unknown | source: installer scripts; host `curl` library unknown | A named host library; E-11 and E-15 close | Strict not selectable; transport is not the authenticity control | F-02 | None for transport (not a hop-table row); authenticity E-11, E-15 (#1132) |

### Follow-ups

Each line is a title and a one-sentence body, filed as the linked issue. All
are owned by Marc Went. Rows served are in Table B. On 2026-11-04 the owner accepted
the dispositions proposed for F-01 to F-11. F-01, F-04, F-05 and F-09 are decided
in their bodies below; F-03, F-06, F-08 and F-10 are recorded in this file
(2026-11-23, #1177, #1180 (stays open), #1182, #1184), and so is F-07 (2026-12-31,
#1181); F-02 and F-11 stay open as tracked work.

| ID | Title | Body | Rows |
| --- | --- | --- | --- |
| [F-01](https://github.com/Hikyo-Org/Hikyo/issues/1175) | Decide what strict means for the GitHub sealed-box submission | Decided 2026-11-04: strict does not disable the GitHub Actions secret route, because the provider requires a libsodium sealed box (no PQ alternative, no second wrapper) and strict does not govern that route (F-09). It stays exception E-06, recorded in the migration register | X01 |
| [F-02](https://github.com/Hikyo-Org/Hikyo/issues/1176) | Authorized read-only capture of the negotiated TLS group on external hops | In a named environment, capture the negotiated TLS group and certificate key type for each external hop, record peer and version, and update the matching exception row; no provider write. | X02 to X06, X11, X17, X19, X20, X22, X23, X24 |
| [F-03](https://github.com/Hikyo-Org/Hikyo/issues/1177) | Add an sshd operator runbook line for hybrid-only key exchange | Document `KexAlgorithms mlkem768x25519-sha256` as the operator control (not `WarnWeakCrypto`, which only logs) in the #1135 runbook. Done 2026-11-23: [runbook section](../../operations/pqc-staged-rollout.md#operator-owned-hybrid-only-ssh-key-exchange-x07-f-03) recommends exactly that line, with an operator-owned sntrup761 option for pre-9.9 clients outside DEC-01, and OpenSSH versions checked against the release notes | X07 |
| [F-04](https://github.com/Hikyo-Org/Hikyo/issues/1178) | Decide whether to track OpenSSH's composite SSH signature | Decided 2026-11-04: Hikyo does not adopt `ssh-mldsa44-ed25519`, because DEC-02 excludes ML-DSA-44 and DEC-03 did not select composites. Recheck if OpenSSH ships a composite without ML-DSA-44 or `x/crypto` adds one. | X08 |
| [F-05](https://github.com/Hikyo-Org/Hikyo/issues/1179) | Decide WebAuthn credential parameters and recovery for ML-DSA | Decided 2026-11-04: the relying party does not offer ML-DSA credential parameters (the library list includes ML-DSA-44, which DEC-02 excludes). It stays on classical credentials under E-05, with no enrollment or recovery work. Recheck on a primary authenticator statement. | X09 |
| [F-06](https://github.com/Hikyo-Org/Hikyo/issues/1180) | Track ML-DSA support in `go-jose` and `goxmldsig` for federation | Record a recheck of `go-jose` and `goxmldsig` ML-DSA support and any XML-DSig identifier against #1130 and #1132, since RFC 9964 now registers JOSE `ML-DSA-65`. Decided 2026-11-13 (commit 5a6606bfd, which closed #1191): federation key loading (`jwkssource.decodeJWKS`) accepts only RSA, ECDSA and Ed25519 keys (the `oidcfed` allowlist has no EdDSA, so Ed25519 loads but verifies nothing today), so enabling federation ML-DSA must widen that key-type set and the `oidcfed` signature allowlist together. Recheck 2026-11-23: `go-jose` v4.1.8 added ML-DSA (Go 1.27 build tag), `dev` pins v4.1.9; `goxmldsig` v1.6.1 has none; an XML-DSig ML-DSA identifier exists only in an Internet-Draft (-11, 2026-11-19; E-04) | X10, X12 |
| [F-07](https://github.com/Hikyo-Org/Hikyo/issues/1181) | Build a disposable hybrid-capable PostgreSQL fixture | Provide a disposable PostgreSQL 18 with an OpenSSL build that has a hybrid group and `ssl_groups` set, and capture the group Hikyo's client negotiates. Done 2026-12-31 with the official `postgres:18` image the owner approved: [result](#database-result-x13-f-07) | X13 |
| [F-08](https://github.com/Hikyo-Org/Hikyo/issues/1182) | State "no PQ claim" in the import capability record | Make the SOPS, kubeconfig and OpenBao import capability record say no PQ claim covers source key services (#1135). Done 2026-11-23 in X15 and E-13 here and in the [qualification](qualification.md) import row | X15 |
| [F-09](https://github.com/Hikyo-Org/Hikyo/issues/1183) | Decide per-route strict selection for external hops | Decided 2026-11-04: narrowed under DEC-06. Strict stays on the listener and owned clients, with no strict claim on any external route, and no per-route selector is built; see [strict-route refusal](#strict-route-refusal) | all |
| [F-10](https://github.com/Hikyo-Org/Hikyo/issues/1184) | Re-read third-party trust-service PQ statements | Re-read Sigstore, Kyverno, Apple, OS package, commit signing and Go checksum database statements on PQ issuance and signing and update X16 and E-03. Done 2026-11-23: no service states PQ issuance or signing in production (X16, E-03) | X16 |
| [F-11](https://github.com/Hikyo-Org/Hikyo/issues/1185) | Run the AWS ambient credential sources in an authorized environment | In a named AWS environment, run IMDS, ECS and IRSA credential discovery and record the transport each uses and whether it can negotiate a hybrid group. | X23 |

### Database result (X13, F-07)

Is Hikyo's database connection post-quantum? **No, not with PostgreSQL's
defaults.** The operator can make its key exchange hybrid on the server.

Measured on 2026-12-31 against the official image
`postgres:18@sha256:06cad38a5d9f5d24b4d83d86def30795d5e4b757fedbf5281172b576dedcd941`
(PostgreSQL 18.6, OpenSSL 3.5.6) with Hikyo's client (Go 1.27.5, `pgx` v5.14.1),
over TLS 1.3 with `sslmode=verify-full`. The primary store's pool and the
dynamic-secret provider gave the same result. Migration and upgrade sessions open
their own connections and were not measured.

| Server `ssl_groups` | Negotiated group | The provider without its hybrid group |
| --- | --- | --- |
| `X25519:prime256v1` (default) | `x25519`, classical | accepted |
| `X25519MLKEM768:X25519:prime256v1` | `x25519mlkem768`, hybrid | accepted |
| `X25519MLKEM768` | `x25519mlkem768`, hybrid | refused in the handshake |

Two tests read the group from finished handshakes of real connections:
`TestProviderTLSGroupIsDecidedByTheServer` in `internal/dynamic/postgres` and the
`primary store TLS group` case of `TestRotationExecutorRealPostgres` in
`internal/isolation`. CI starts the TLS server for both.

The [self-hosting guide](../../site/src/content/docs/docs/self-hosting.mdx) has the
operator steps. Its `openssl s_client` check named `X25519MLKEM768` with the hybrid
group first, and did not with the default. Also measured on this image:

- With a group that its OpenSSL does not know, `ALTER SYSTEM SET ssl_groups` and
  `pg_reload_conf()` succeed, the log says `SSL configuration was not reloaded`,
  the old groups stay in use and the next server start fails.
  `ALTER SYSTEM RESET ssl_groups` and a reload undid it while the server ran.
- With `ssl = off` the same change logs no SSL message, so a clean log does not
  prove a hybrid connection.

The limits stay: this is a test negotiation, not an observed production one.
Hikyo does not require or report the group, and a server that also allows
classical groups still accepts a classical client. The result says nothing about the
certificate, which was classical in this fixture. E-08 stays.

### Residual risk by route class

What a recording adversary gets today, what a future forger gets, and the claim
that limits. On every TLS hop the claim limit is the same: **no PQ confidentiality
or peer authenticity on this hop**.

| Routes | A recording adversary gets (classical KEX negotiated or payload classical) | A future quantum forger gets | Claim limited |
| --- | --- | --- | --- |
| X01 | The sealed box is classical X25519 whatever the TLS group: a recorded or provider-stored value is readable once X25519 breaks, because the provider public key is public. Provider storage unknown | Nothing here (anonymous box) | No PQ confidentiality for GitHub-delivered secrets (E-06, E-07) |
| X02 to X06, X11, X17, X19, X22 | The session: API calls, bearer credentials, and for adapters the plaintext secret values or the age ciphertext inside TLS, if the peer negotiates classical | Impersonation of the peer to Hikyo if the chain is classical | No PQ confidentiality or peer authenticity on this hop. Rotate long-lived credentials that crossed it after a strict migration (E-07 prior exposure) |
| X23 | The web-identity token and the temporary credentials, which authorize secret writes until they expire; ambient sources (IMDS, ECS, IRSA) are SDK-owned and were read from code, not run. On the default IMDS and ECS endpoints (plain HTTP) any on-path observer reads them today, with no quantum capability | STS: impersonated endpoint if the chain is classical. Default IMDS and ECS: nothing quantum is needed, since plain HTTP has no peer authentication to forge (a link-local or container-network on-path actor suffices) | No PQ confidentiality or peer authenticity on the STS hop. The default IMDS and ECS endpoints have no confidentiality or peer authenticity at all, PQ or classical (E-07, E-08) |
| X07 | Nothing if both ends negotiate the hybrid KEX; the classical exchange is accepted by default sshd | Forged host or user signatures | Operator-owned; Hikyo makes none |
| X08 | Not applicable (no confidentiality) | The CA private key, once recovered, lets the holder choose principals, validity and extensions. Exposure lasts until the CA leaves every sshd `TrustedUserCAKeys`. Hikyo's issuance policy and short TTLs do not constrain a forger, and the KRL only stops revoked serials and keys | No PQ authenticity for SSH CA certificates (E-02) |
| X09, X10, X12 | Not applicable | Forged assertions, tokens or WebAuthn signatures log in as any user | No PQ authenticity for federated or passkey login (E-04, E-05) |
| X13 | The database session (queries, stored values) if the server negotiates a classical group, which is the default; measured hybrid with TLS 1.3 and `X25519MLKEM768` first in `ssl_groups` | Impersonated server | No PQ confidentiality or peer authenticity on this hop (E-08) |
| X14, X15 | X15: a SOPS file encrypted to age X25519 or PGP recipients, retained anywhere, is readable once those keys break; contact with a KMS or Vault Transit service exposes data keys if that hop is classical. X14 has no Hikyo exposure | Source-defined | No PQ claim covers import sources or their key services (E-13) |
| X16 | Nothing secret | Forged Sigstore certificates or log entries, Kyverno or chart-policy bypass, forged Apple, OS package or commit signatures, so a malicious artifact or commit is accepted | No PQ authenticity for the artifact and source supply chain (E-03) |
| X18 | Everything crossing the terminator: ingress bearer tokens and secret values sent to or from Hikyo, if the outer hop negotiates classical | Impersonated terminator | No PQ confidentiality or peer authenticity on this hop; outside the process (E-08) |
| X20 | Public release data only | A forged P-256-signed release or metadata document accepted by an install, which is the E-11 and E-15 limit on every `pqc-auth` claim | No PQ confidentiality or peer authenticity on this hop; release authenticity is #1132 |
| X21 | Directory requests of v1 connections and static credentials, and any pairing made with v1, if the TLS group is classical. The requesting instance never sends a v2 request over a classical group. If a proxy ends TLS in front of the remote, or an egress proxy intercepts the TLS of a directory request, the proxy's own connection towards Hikyo can be classical; Hikyo refuses the request, but only after it has crossed that connection | Forged pin or peer | No PQ claim for pairing (E-01, E-20) |
| X24 | Public artifacts and the trust root request | A forged install script or trust root over a classical channel | No PQ confidentiality or peer authenticity on this hop; the fresh-install channel is E-11 |

## Allowed capability statement

Candidate: the tested head named in the handoff, written on `f5d5491829d6` (see the header for the base since). For every
route in this register:

- Hikyo claims **no post-quantum confidentiality and no post-quantum
  authenticity**. No route is verified supported. "PQ-ready" is not allowed.
- Hikyo's own Go clients offer the library-default hybrid group
  (`X25519MLKEM768`) on external TLS hops, which is Go's default, not Hikyo policy.
  Whether it is negotiated is the peer's choice and was **not observed in
  production** on any TLS route (NOTRUN).
- The AWS SDK's default IMDS and ECS credential endpoints (X23) are plain HTTP
  with no TLS, so no group is negotiated there and the exposure needs no quantum
  capability.
- X01: the value is sealed to the provider's X25519 key with a libsodium
  sealed box. Confidentiality of that payload rests on X25519 and is classical.
  The route is not replaced or wrapped, and strict does not disable it (F-01).
  Provider storage and TLS are unknown.
- X07/X08: Hikyo issues only classical SSH CA certificates (Ed25519, ECDSA
  P-256, RSA 3072). A PQ session key exchange protects traffic only where the
  operator's sshd negotiates it (observed locally with OpenSSH 10.3p1). Hikyo
  makes no claim about it, and none about OpenSSH 10.6's composite signature.
- X15: Hikyo makes no PQ claim for SOPS, kubeconfig or OpenBao imports or for
  the key services SOPS contacts; the source's key policy and TLS govern
  (E-13).
- X09 to X12: signatures verified by Hikyo are RSA, ECDSA or Ed25519. A PQ
  signature from an IdP or authenticator is refused (OIDC, SAML) or not
  requested (WebAuthn). No PQ authenticity claim.
- Authentication by the peer is separate from key exchange everywhere.
- **Unresolved first-party gaps keep the parent claim (#1123) blocked**: this
  document closes none, and records the F-09 narrowing (below).

## Strict-route refusal

What #1156 enforces: `Profile.Apply` on the native listener (server config
`HIKYO_TLS_PROFILE`) and on the CLI client (per-origin trust entry `tls_profile`);
`requireStrictTLS` refusal at startup, managed Apply and certificate preparation.
A strict CLI trust entry refuses a classical-only or TLS 1.2 peer before any
request byte or credential (`internal/cli/client_tls_profile_internal_test.go`
`TestCLIStrictProfileAgainstRealPeers`; `internal/tlspolicy/profile_test.go`
`TestHandshakeMatrix`). The operator client refuses the same way for an
instance with `spec.tlsProfile: strict` (fact 4). No other
route has a strict setting.

What exists elsewhere and fails closed today for identity: the closed SSH
algorithm set (`ErrUnsupportedKey`), the OIDC and SAML signature allowlists,
`verify-full` for non-local PostgreSQL. An unknown algorithm is refused before
it is accepted.

**Decided 2026-11-04 (F-09, [#1183](https://github.com/Hikyo-Org/Hikyo/issues/1183)):
narrowed under DEC-06.** Strict stays on the listener and owned clients. No
per-route selector is built, and no strict claim is made on any external route:
adapters, federation, mail, SAML metadata, PostgreSQL, update, pairing and SDK hops.

- Why: a per-hop selector would extend DEC-06's scope (strict only on the listener
  and owned clients) and would let a strict listener break unrelated routes. A
  provider-required envelope (X01) is not disabled by strict because strict does
  not govern it (F-01); it stays exception E-06.
- Owner: Marc Went. The nearest related work is #1127's hop table (E-08).
- Recheck trigger: the owner decides to extend DEC-06 scope, or a route gains a
  peer-evidence row showing it can negotiate the strict group.
- Residual risk: every external route stays at compat, except the requests of
  pairing v2 (fact 4); strict neither protects nor refuses any other route;
  operators name an exception by `Xnn` and `E-nn`, not by a runtime control. Unrelated routes are unaffected by
  `HIKYO_TLS_PROFILE=strict`, and so are the unsafe ones.
- Claim limit: no external route may be called strict, hybrid-enforced or
  PQ-protected (the same limit as E-07, E-08). The X21 rows record which TLS
  settings the pairing v2 client uses. That is not a claim for the route.
- The F-09 disposition #1134 needed to close is recorded. #1134 still has the
  other open follow-ups and unverified routes listed above.

Added instead, as executable evidence of existing fail-closed behavior:
`TestParsePublicKeyRefusesAnMLDSAKey` (`internal/sshca`) and
`TestSealAnonymousBoxIsTheLibsodiumSealedBoxShape` (`internal/crypto`).

## Local qualification record

Go 1.27.3 darwin/arm64, local only, loopback sshd, no real provider write, no
host or trust change. The one real-provider contact is a credential-free SSH
handshake to github.com that offered no key (fact 5).

| Check | Result |
| --- | --- |
| `go test -p 2 -count=1 -v ./internal/sshca/` with OpenSSH 10.3p1 (LibreSSL 3.3.6) | PASS. Per CA algorithm: negotiated `kex=mlkem768x25519-sha256`, host key `ssh-ed25519`, user key `ED25519-CERT`, signing CA from `ssh-keygen -L`: `ED25519 using ssh-ed25519`, `ECDSA using ecdsa-sha2-nistp256`, `RSA using rsa-sha2-512`. Classical-only client (`curve25519-sha256`): default sshd accepts, hybrid-only sshd refuses with "no matching key exchange method" before authentication. `HIKYO_SSHE2E_REQUIRED=1` turns an old client into a failure. No workflow or script sets it, so no hosted lane is known to run these tests |
| `ssh -Q kex` / `ssh -Q key-cert` on 10.3p1 | KEX list includes `sntrup761x25519-sha512` and `mlkem768x25519-sha256`; no ML-DSA key or certificate type (predates 10.4) |
| libsodium 1.0.22 helper (built in a scratch directory, not committed), temporary Go test | Hikyo `SealAnonymousBox` output opened by `crypto_box_seal_open`; libsodium `crypto_box_seal` output (63 bytes) opened by `box.OpenAnonymous`. Both PASS. The helper and test were removed; the repo test pins the 48-byte overhead and freshness |
| `ssh -vv` to github.com without credentials | `mlkem768x25519-sha256`, host key matches the published Ed25519 fingerprint (fact 5) |
| PostgreSQL 18.6 with and without a hybrid group (2026-12-31) | PASS, see [database result](#database-result-x13-f-07) |
| Any real-provider API call, OpenSSH 10.6, federation or mail peer | **NOTRUN**: no authorization or fixture |

## Exception terms (proposed; only E-06 is effective)

DEC-10 makes an exception effective only with an exact peer and version, an
expiry and a recheck trigger. **E-06 is effective** since the owner's decision on
2026-11-04 (peer GitHub Actions secrets API, version libsodium sealed box as
documented on 2026-11-03, API version `2022-11-28`, expiry 2027-05-03, recheck trigger GitHub documenting a PQ option
or a different algorithm); its row is in the migration register. **None of the other
rows is effective**, and recording this table does not make one effective: each
stays ineffective until the owner names its peer and version. A date of 180 days from
2026-11-03 would be **2027-05-02**, at most two renewals; the clock starts when the
peer is named. Owner: Marc Went. Rows owned by other tickets (E-01, E-08, E-11,
E-15, E-20) are not repeated. These terms are pointed to from the
[migration register](migration.md#exception-terms-1134).

| ID | Routes (same as Table B) | Peer and version known | Why ineffective | Recheck trigger |
| --- | --- | --- | --- | --- |
| E-02 | X07, X08 | OpenSSH 10.3p1 local only; `x/crypto/ssh` v0.58.0; no deployed sshd named | Peer unnamed | `x/crypto` adds composite; draft becomes an RFC; DEC-02 or DEC-03 revisited |
| E-03 | X16 (includes I31: Kyverno and chart policy) | None named; statements read 2026-11-23: Sigstore public instance (PQC targeted mid-2027), Kyverno (no PQ statement found in the v1.17 and v1.18 announcements and `verifyImages` docs; v1.20.0 notes not fully read), Apple (no signing statement), RHEL 10.1 RPM (technology preview), Debian and Ubuntu archives (none found), GitHub commit verification (GPG, SSH, S/MIME), Go checksum database (none found) | Peers unnamed, no versions; no service states PQ issuance or signing in production | A service states PQ issuance or signing in production, for example the Sigstore PQC public instance |
| E-04 | X10, X11, X12 | Libraries: `go-oidc` v3.21.0, `go-jose` v4.1.9 (rechecked `dev` pin; candidate v4.1.6; ML-DSA since v4.1.8, Go 1.27 only), `gosaml2` v0.12.0, `goxmldsig` v1.6.1 (no ML-DSA); no IdP; rechecked 2026-11-23 | IdP unnamed | Hikyo allowlists and key loader accept ML-DSA (tracked in #1180; see the F-06 row and commit 5a6606bfd, which closed #1191); `goxmldsig` adds ML-DSA; the XML-DSig identifier is published as an RFC or W3C Recommendation; an IdP issues PQ |
| E-05 | X09 | `go-webauthn` v0.18.2; no authenticator | Authenticator unnamed | Primary authenticator statement; a change of position on credential parameters |
| E-06 | X01 | Effective 2026-11-04: GitHub Actions secrets API; libsodium sealed box as documented on 2026-11-03, API version `2022-11-28`; expires 2027-05-03 | None | GitHub documents a PQ option or a different algorithm |
| E-07 | X02 to X06, X17, X19, X23 | Go 1.27.3 client; no peer | Peers unnamed | A peer is named and captured |
| E-13 | X15 | `sops` v3.13.3, `client-go` v0.37.2 (rechecked `dev` pin; candidate v0.37.1), `openbao/api/v2` v2.7.1; no source; no PQ claim covers the import sources or their key services | Sources unnamed | Source key policy named |

## Recovery, enrollment and rotation

Existing paths are unchanged and listed in Table A: SSH CA rollover with two
trusted CAs and KRL (exercised by `TestOpenSSHAuthenticationKRLExpiryAndRotation`),
SAML SP rollover, WebAuthn other credentials and recovery codes, GitHub
re-fetch and re-submit. Future live-authentication forgery (SSH, SAML, OIDC,
WebAuthn) is separate from captured-traffic confidentiality (X01, X02, X07);
this document makes neither claim. No credential, certificate, authenticator or
trust anchor was created, rotated or enrolled.

## Sources read 2026-11-03

OpenSSH [PQ page](https://www.openssh.org/pq.html) and
[release notes](https://www.openssh.org/releasenotes.html) (10.6, 2026-10-06; the
page and notes disagree), OpenSSH portable source at tag `V_10_6_P1`
(`ssh-mldsa-eddsa.c`, `myproposal.h`) and master (`sshkey.c`);
[draft-sfluhrer-ssh-mldsa-08](https://datatracker.ietf.org/doc/draft-sfluhrer-ssh-mldsa/)
(individual, not adopted);
[draft-ietf-sshm-composite-sigs-00](https://datatracker.ietf.org/doc/draft-ietf-sshm-composite-sigs/);
[RFC 10042](https://www.rfc-editor.org/rfc/rfc10042);
[RFC 9964](https://www.rfc-editor.org/rfc/rfc9964);
[IANA COSE registry](https://www.iana.org/assignments/cose/cose.xhtml);
[WebAuthn L3](https://www.w3.org/TR/webauthn-3/); GitHub
[concepts](https://docs.github.com/en/actions/concepts/security/secrets),
[secrets guide](https://docs.github.com/en/rest/guides/encrypting-secrets-for-the-rest-api),
[REST reference](https://docs.github.com/en/rest/actions/secrets),
[2025 SSH blog](https://github.blog/engineering/platform-security/post-quantum-security-for-ssh-access-on-github/),
[2026-09-22 changelog](https://github.blog/changelog/2026-09-22-security-improvements-for-ssh/);
[libsodium sealed boxes](https://libsodium.gitbook.io/doc/public-key_cryptography/sealed_boxes);
AWS [blog](https://aws.amazon.com/blogs/security/ml-kem-post-quantum-tls-now-supported-in-aws-kms-acm-and-secrets-manager/),
[Secrets Manager PQ TLS](https://docs.aws.amazon.com/secretsmanager/latest/userguide/pqtls.html),
[KMS key specs](https://docs.aws.amazon.com/kms/latest/developerguide/asymmetric-key-specs.html);
[Cloudflare PQ](https://developers.cloudflare.com/ssl/post-quantum-cryptography/);
[PostgreSQL 18](https://www.postgresql.org/docs/current/runtime-config-connection.html);
[Go `crypto/tls`](https://pkg.go.dev/crypto/tls);
[Sigstore](https://blog.sigstore.dev/post-quantum-2025/). FIDO vendor commentary
was seen only in search results and supports no row.

## Sources read 2026-11-23

Follow-ups F-03, F-06, F-08 and F-10: OpenSSH
[release notes](https://www.openssh.org/releasenotes.html) and
[sshd_config(5)](https://man.openbsd.org/sshd_config); Sigstore posts
([2026-10-02](https://blog.sigstore.dev/pqc-sigstore/),
[2025-06-06](https://blog.sigstore.dev/post-quantum-2025/)) and
[Trail of Bits, 2026-01-29](https://blog.trailofbits.com/2026/01/29/building-cryptographic-agility-into-sigstore/);
[Apple Platform Security](https://support.apple.com/guide/security/secc7c82e533/web);
[Red Hat RPM PQ signing](https://developers.redhat.com/articles/2025/10/07/signing-rpm-packages-using-quantum-resistant-cryptography);
[Ubuntu 26.04 PQ post](https://discourse.ubuntu.com/t/post-quantum-support-in-the-upcoming-26-04-lts/76840);
[RFC 9980](https://www.rfc-editor.org/rfc/rfc9980);
[GitHub commit signature docs](https://docs.github.com/en/authentication/managing-commit-signature-verification/about-commit-signature-verification);
[Go sumdb design](https://go.googlesource.com/proposal/+/refs/heads/master/design/25530-sumdb.md);
Kyverno v1.17 and v1.18 announcements and `verifyImages` docs;
[draft-eastlake-rfc9231bis-xmlsec-uris-11](https://datatracker.ietf.org/doc/html/draft-eastlake-rfc9231bis-xmlsec-uris);
`go-jose` v4.1.8 and v4.1.9 releases and `mldsa.go`; `goxmldsig` releases,
`xml_constants.go`, issues and pull requests.
