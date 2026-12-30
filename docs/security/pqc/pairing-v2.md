# Pairing protocol v2 (#1130, DEC-13 amended)

Status: implementation of [DEC-13 (amended)](../../adr/post-quantum-migration.md#worst-case-amendments-2026-12-04).
It takes effect when the pull request carrying it merges with independent adversarial
review. Cross-provider review is SKIPPED by the 2026-11-02 owner instruction, not
CLEAN. This is not an independent cryptographic audit.

It replaces the SRP-2048 exchange and, for new connections, the Ed25519 DPoP proof
described in the [pairing ADR](../../adr/remote-instance-pairing.md). The
[feasibility note](pairing-feasibility.md) records why no post-quantum PAKE was
selected. v2 is not a PAKE: it is pre-shared-key authentication with a code that
has full entropy.

## Threat

Under Tier A, discrete log is broken. A recorded SRP-2048 transcript then allows an
offline dictionary attack on the pairing secret, and Ed25519 DPoP proofs can be
forged. v2 uses only HMAC-SHA256, HKDF-SHA256, a 256-bit random code and TLS 1.3.

## Standard approximated

[RFC 8773](https://www.rfc-editor.org/rfc/rfc8773.html) (TLS 1.3 certificate
authentication with an external pre-shared key) is the standard this approximates:
the external key authenticates both ends in addition to the certificate. Go's
`crypto/tls` has no external pre-shared keys, so v2 authenticates at the
application layer and binds that authentication to the TLS connection with the
[RFC 9266](https://www.rfc-editor.org/rfc/rfc9266.html) `tls-exporter` channel
binding. Unlike RFC 8773, the code does not enter the TLS key schedule: handshake
confidentiality rests on `X25519MLKEM768` alone.

## Roles and artifacts

The flow keeps the v1 shape.

1. The requesting instance prepares locally. It draws the code with `crypto/rand`,
   shows it once, and seals it in `requester_state` (version 2) under its keyring,
   bound to the administrator and credential epoch. Preparation contacts no remote.
2. The requester gives the code to the remote administrator out of band.
3. The remote administrator creates an invitation with that code. The invitation
   bundle (version 2) holds the invitation ID, HTTPS origin, SPKI pin, a random
   invitation capability and expiry. It never holds the code.
4. The requester imports the invitation. Its server redeems it in one request.

Redemption needs both the code and the invitation.

## Code encoding

The code is 32 random bytes followed by the first 3 bytes of
`SHA-256("hikyo.pairing.v2/code-check" || bytes)`, encoded as 56 Crockford base32
characters and shown in 14 groups of 4 joined by hyphens. Input ignores case,
spaces and hyphens and reads `O` as `0` and `I` or `L` as `1`. The checksum catches
typing errors before an invitation is created; it is not authentication. Custom
passwords and word phrases are refused.

## Lifetime, single use and rate limits

| Control | Bound |
| --- | --- |
| Code lifetime on the requester | 1 hour from preparation |
| Invitation lifetime on the remote | default 10 minutes, at most 1 hour |
| Redemption attempts | exactly one per invitation: it is consumed before the MAC is verified, and stays consumed when verification fails |
| Code reuse | the remote keeps a SHA-256 verifier of every code it accepted and refuses to create a second invitation for it |
| Live invitations | 100 per instance |
| Unauthenticated requests | the existing pre-authentication admission limits |

Whoever holds the invitation capability but not the code can burn the invitation.
That is a denial of service only; a new code and invitation recover.

## Channel requirement

Redemption and every later paired request run over the `internal/tlspolicy` strict
profile: TLS 1.3 only, `X25519MLKEM768` only, no resumption. The remote refuses a
request whose connection to the Hikyo listener is not TLS 1.3 with
`X25519MLKEM768`. At redemption the requester also checks the invitation's SPKI pin
before any HTTP byte.

Consequence: **a proxy or load balancer that terminates TLS in front of the remote
breaks v2 pairing and v2 directory fetches**, and so does a TLS-intercepting egress
proxy on the requesting side. Their connection to Hikyo has a different exporter
value, which is exactly what a man in the middle looks like. A proxy that
re-encrypts to Hikyo under the strict profile passes the channel check, so the
redemption reaches the invitation, consumes it and fails the MAC: the invitation
is spent. TCP (layer 4)
passthrough and an HTTPS `CONNECT` egress proxy work. v1 had no such requirement.

## Key schedule

`L` is the domain label `hikyo.pairing.v2/hkdf-sha256/hmac-sha256` (DEC-07).
`E` is `ExportKeyingMaterial("EXPORTER-Channel-Binding", empty context, 32)`.
`code` is the 32 random bytes. Each key is `HKDF-SHA256(ikm = code, salt = none,
info)`, 32 bytes.

| Key | info |
| --- | --- |
| Requester confirmation `Kc` | `L/client-confirm` |
| Remote confirmation `Ks` | `L/server-confirm` |
| Request proof key `Kp` | `L/request-proof` \|\| NUL \|\| `E` |
| Connection token body `T` | `L/connection-token` \|\| NUL \|\| `E` |

`enc(...)` writes each field with a 4-byte big-endian length prefix.

```text
transcript = enc(L, invitation ID, origin, SPKI pin, invitation capability, E)
client_mac = HMAC-SHA256(Kc, transcript)
server_mac = HMAC-SHA256(Ks, transcript || enc(connection ID))
```

## Exchange

`POST /api/v1/auth/pairing/v2/redeem`

```text
request   {invite_capability, client_mac}
response  {connection_id, server_mac}
```

The remote consumes the invitation, compares `client_mac` in constant time, then
creates the machine principal, directory grant and instance connection in the same
transaction. The requester compares `server_mac` in constant time before it stores
anything. That is key confirmation in both directions, under distinct keys.

**Nothing long-lived crosses the pairing exchange between the instances.** Both
sides derive the connection token (the `hik_1_ic_` artifact built from `T`) and
`Kp` independently. The invitation capability is the only bearer value sent during
pairing, and it is spent by the request that carries it. Later directory requests
do transmit the connection token, in `Authorization: DPoP`; `Kp` is never
transmitted.

## Mutual authentication of every later connection

Decision: a symmetric proof-of-possession key, not the DEC-03 hybrid signature set.

- An RFC 9449 proof is one JWS with one `alg`. A two-signature proof would be a new
  composition.
- An ML-DSA-65 DPoP proof is 8252 bytes, over the 8192-byte bound, and its JWK and
  header exceed their 2048-byte bounds
  ([measurements](pairing-feasibility.md)). The frozen API cannot raise them.
- HMAC-SHA256 survives Tier B.
- The verifier is the resource owner, so a verifier that can forge proofs gains no
  authority it does not already hold.

The only later connection between paired instances is the directory fetch. Each
one is a fresh connection on which both sides prove the never-transmitted `Kp` over
that connection's own `E`. Each directory request carries
`Authorization: DPoP <connection token>` and a `DPoP` header with:

```text
v2.<jti>.<iat>.<mac>
jti = 24 random bytes, base64url without padding (32 characters)
iat = Unix seconds, canonical decimal
mac = HMAC-SHA256(Kp, enc(L/request, method, URI without query or fragment,
                          SHA-256(token), jti, iat, E)), base64url without padding
```

A `200` answer carries the optional listing member `pairing_proof`:

```text
HMAC-SHA256(Kp, enc(L/response, jti, E)), base64url without padding
```

The two directions use distinct labels, so neither proof can be reflected. Both are
compared in constant time. The requester verifies the response proof before it
uses anything else in the answer, and refuses a missing or wrong one. The proof is
a response member rather than a header because the frozen API permits a new
optional response member and refuses a new response header.

The header names `Authorization: DPoP` and `DPoP` are reused; the v2 value is not a
JWT and claims no RFC 9449 conformance. A request proof is at most 128 bytes, far
below the 8192-byte bound. Replay protection equals v1: maximum age 1 minute,
future skew 5 seconds, one-time `jti` admission in the database, 256 live entries
per connection and 10,000 per instance, retention of 65 seconds from issuance, fail
closed when full.

**This replaces the SPKI pin as the authentication of a paired v2 remote.** The
certificate key is classical, so a pin proves nothing against an attacker who can
forge with it. v2 directory fetches therefore do not check the certificate or the
pin: authentication is the mutual proof, bound to the connection. Whoever
terminates TLS without `Kp` learns the connection token, which authenticates
nothing alone, and a request proof that is useless on any other connection. It
cannot produce a response proof the requester accepts. A changed certificate no
longer requires re-pairing a v2 remote. The pin stays stored on the entry and is
still checked at redemption, and remains the only server authentication of v1 and
static-credential remotes.

The verifier follows the protocol version **stored on the connection**, never the
shape of the presented proof. The remote seals `Kp` under its instance keyring
(covered by reencryption). The requester seals the token and `Kp` in the existing
remote credential field.

## Failure behaviour

Everything fails closed. No step retries with a weaker protocol.

| Class | Cause | Remote answer |
| --- | --- | --- |
| invalid pairing | unknown, expired, revoked, consumed or stale-epoch invitation; wrong MAC | 401, no detail |
| channel | connection is not TLS 1.3 with `X25519MLKEM768`; checked before any state is read | 409 with a fixed message |
| protocol retired | v1 `start` or `finish` | 409 with a fixed message |
| limit | pre-authentication admission bound reached | 429 |
| directory | wrong, stale, replayed or foreign-connection proof; channel not strict | 401, no detail; a full replay store answers 409 `limit_exceeded` |

The requester reports fixed classes too: invalid code or invitation, version 1
invitation or preparation, channel refused (handshake or remote 409), remote without
v2 (404), refused (401), confirmation failed (`server_mac` mismatch) and limit. A
directory fetch whose answer lacks a valid response proof is recorded as
`credential-rejected`; a channel that cannot be strict is `unreachable`.

## Compatibility and migration

- New pairings use v2 only. The v1 `start` and `finish` endpoints stay in the frozen
  contract, marked deprecated, and always refuse. The SRP library is removed.
- Upgrading deletes pending v1 invitations (they lived at most 1 hour). Pending v1
  preparations and bundles are refused. Both instances must run v2 to pair.
- Existing v1 connections keep working with Ed25519 DPoP. Each side logs a warning.
- The remote's operational diagnostics report finding `pairing-protocol`: `warn`
  while live v1 connections remain, and `error` ("Degraded") from 2027-05-03, the
  earlier of the E-01 expiry and the DEC-05 limit (`pairing.V1DegradedFrom`). The
  requesting side reports `remote-pairing-protocol` for its own v1 entries.
- A revoked v2 connection's sealed `Kp` is cleared in the revoking transaction.
  An expired connection, or one from an earlier credential epoch, has it cleared
  by the next pairing-state prune (invitation creation or a paired directory
  request).
- DEC-05 (amended) counts 180 days from the first release containing this change.
  That date is not known before the release, so `pairing.V1Deadline` carries
  2027-06-02 (180 days from 2026-12-04), which can only be early. The first release
  containing v2 should move it to its release date plus 180 days. A renewal of
  E-01 moves `pairing.E01Expiry`.
- Re-pairing: see [remote instance pairing operations](../../operations/remote-instance-pairing.md).

## Limits of the claim

- TLS certificate authentication stays classical (ECDSA or RSA). v2 does not rely
  on it against an active forger: without the code or `Kp` a forger cannot produce
  any of the MACs, and cannot relay one because `E` differs.
- The request body of the directory fetch is empty and the answer holds names only.
  Both are protected by TLS between the two proven endpoints; the proofs cover the
  connection, not the bytes.
- **Tier A:** pairing authentication and request proofs hold. Transport
  confidentiality holds through ML-KEM-768.
- **Tier B:** code authentication and the secrecy of the code and `Kp` hold only
  under both conditions below. Neither value is transmitted in the exchange
  between the two instances, and `Kp` is never transmitted at all. There is no
  confidentiality claim for anything that crosses that TLS channel. That includes
  the invitation capability and the connection token, which each directory request
  sends in `Authorization: DPoP`, so a recorded and broken channel exposes it
  (E-01). The token alone authenticates nothing.
  1. Per DEC-21, the code reached the other operator in person, by voice with a
     known maintainer, on printed media or over an existing pre-shared-key
     channel.
  2. The code also crosses each administrator's browser or CLI connection to
     their own instance. Each of those connections must itself resist Tier B, for
     example by running over WireGuard with a pre-shared key (DEC-23).
  Otherwise the code's delivery carries no Tier B claim: a browser session on
  public web PKI falls under E-23, and any other channel without a pre-shared key
  falls under E-24. `Kp` is derived from the code, so it inherits that limit.
- Anyone who obtains both code and invitation before redemption can pair in the
  requester's place.
- A compromised instance host or keyring exposes `Kp`.
- v1 connections remain classical until re-paired (E-01).

## Proposed amendment to the pairing ADR

Proposed text, not applied to the locked banner:

> Amended by DEC-13 (2026-12-04): new pairings use protocol v2 as specified in
> `docs/security/pqc/pairing-v2.md`. The SRP profile, custom passwords and phrases,
> and generated word phrases are retired. Strict hybrid TLS terminating on the
> Hikyo listener is required to redeem an invitation and for every v2 directory
> fetch. A v2 remote is authenticated by the mutual per-connection pairing proof,
> not by its SPKI pin. Existing v1 connections remain
> classical under E-01 and are reported degraded from 2027-05-03.
