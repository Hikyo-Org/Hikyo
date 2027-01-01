# NIST transition schedule of 2026-12-30: classical key defaults

Decision record:
[post-quantum migration ADR](../adr/post-quantum-migration.md#nist-transition-schedule-and-classical-defaults-2026-12-31).
Tracking: [#1123](https://github.com/Hikyo-Org/Hikyo/issues/1123).

## Question

Does Hikyo need to change after the United States follow-up statement on
post-quantum cryptography and NIST's new transition dates? The owner chose
option A: new defaults for generated private PKI and SSH keys, a notice for
P-256 and Ed25519, and updated records.

## Sources

- Read directly: the NIST
  [transition schedule](https://csrc.nist.gov/projects/crypto-transitions/timelines).
- Not read directly: the
  [statement itself](https://www.nsa.gov/Press-Room/Press-Releases-Statements/Press-Release-View/Article/4687735/usg-follow-up-joint-statement-on-post-quantum-cryptography/),
  because nsa.gov refuses automated requests. Its content comes from a summary of
  a repost. The dates in the decision come from NIST only.

## What changed

| Surface | Change |
| --- | --- |
| `internal/service/pki.go`, `pki_certificates.go` | P-384 by default. A certificate request without an algorithm reads its profile first and keeps P-256 when the profile does not allow P-384 |
| `internal/service/ssh.go` | RSA-3072 by default for CAs, on create and on rotate. A user key without an algorithm keeps Ed25519 when its profile does not allow RSA-3072 |
| `internal/cli/retiring_algorithm.go` | A warning on stderr, based on the algorithm in the server's answer |
| `web/src/routes/retiringAlgorithm.ts` | The same note under the algorithm controls and with a rotation or renewal that keeps such an algorithm, and the new defaults. The issue forms offer only what the chosen profile allows |

The `/api/v1` contract gains only descriptions of the defaults. Stored data and
existing keys do not change.

## Remaining work

1. Name ML-DSA and SLH-DSA recovery custody, so releases can carry a
   post-quantum signature set (#1132). Owner only.
2. Run the relying-party matrix, then enable ML-DSA private certificates (#1133).
3. Move the operator pin and the upgrade vault's signing key from P-256 to ML-DSA
   before 2027-12-31 (E-16, #1126).
4. Revisit the SSH default when OpenSSH ships a certificate algorithm that DEC-02
   and DEC-28 accept, and before RSA is deprecated after 2028-12-31 (E-02).
5. Decide whether the other rows that rest on X25519 or Ed25519 alone, such as E-08
   and E-14, also end on 2027-12-31. Owner only.
