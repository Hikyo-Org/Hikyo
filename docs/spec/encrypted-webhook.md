# Encrypted webhook receiver protocol, version 1

> **Terminology amendment (2026-11-27, [#1334](https://github.com/Hikyo-Org/Hikyo/issues/1334)):** wording aligned to [GLOSSARY.md](../../GLOSSARY.md) (the file renamed from `sealed-webhook.md`, "sealed webhook" and `sealed-webhook` to encrypted webhook and `encrypted-webhook`, `HIKYO_SEALED_WEBHOOK_FILE` to `HIKYO_ENCRYPTED_WEBHOOK_FILE`, and the code package paths. The wire domain labels, media types and vector file name keep their `sealed` spelling because they are protocol values); no decision changed. The v1 API keeps `sealed-webhook` and `operator` as the wire values until v2. The CLI, UI and code use `encrypted-webhook` and `instance-admin` and accept the old names as deprecated aliases, including the provider id on API input and `HIKYO_SEALED_WEBHOOK_FILE`. Owner-authorized in place of the cross-model review in GOVERNANCE.md; see the governance ticket.

Status: normative for the `encrypted-webhook` deployment adapter (`sealed-webhook` on the v1 API; [#163](https://github.com/Hikyo-Org/Hikyo/issues/163)).
Owning ADR: [deployment-adapter.md](../adr/deployment-adapter.md), declared amendment of 2026-09-26.
Reference implementation: `internal/crypto/webhookenvelope` (all cryptography),
`internal/adapter/encryptedwebhook` (sender), `internal/encryptedreceiver` and
`cmd/hikyo-receiver-example` (receiver).

## 1. Purpose and trust boundary

The encrypted webhook adapter pushes secret values from Hikyo to a generic HTTPS
receiver without turning a webhook into a plaintext exfiltration path.

- **Endpoints are instance-admin configuration.** They live in the
  operator-owned registry file named by `HIKYO_ENCRYPTED_WEBHOOK_FILE`. A tenant
  can create an `encrypted-webhook` adapter only for an origin already present and
  activated there; a tenant never supplies a URL that Hikyo dials.
- **Activation requires an out-of-band fingerprint.** The receiver operator
  computes the fingerprint (section 6) and reads it to the instance admin over
  an independent channel; the admin types it into `confirmed_fingerprint`.
  Trust on first use is refused: a missing or mismatched value refuses boot.
- **Nothing a receiver returns can move the boundary.** There is no callback
  URL, redirects are refused, the path is fixed, the destination address is
  re-resolved and re-vetted at every dial, and the only response Hikyo acts on
  is an acknowledgement signed by the pinned acknowledgement key.
- **Values exist only inside recipient-encrypted ciphertext.** They never
  appear in URLs, headers, envelope metadata, logs, audit payloads, metrics,
  retries, diagnostics, or acknowledgement bodies.

## 2. Keys

| Key | Holder | Algorithm | Text form | Pinned by |
|---|---|---|---|---|
| Recipient | receiver (secret), registry (public) | age X25519 | `age1...` | instance admin, in the fingerprint |
| Acknowledgement | receiver (secret), registry (public) | Ed25519 | `ed25519:` + 64 lowercase hex | instance admin, in the fingerprint |
| Envelope signing | Hikyo instance (secret), receiver (public) | Ed25519 | PKCS#8 PEM file; public `ed25519:` + hex | receiver operator |

A key id is `sha256:` followed by the lowercase hex SHA-256 of the raw 32-byte
Ed25519 public key.

The instance signing key file is referenced by `signing_key_file` and must be
mode `0600` (no group or other access) on Unix. It can be produced with
`openssl genpkey -algorithm ed25519`.

## 3. Transport

- `POST {origin}/hikyo/v1/sync`, where `origin` is an exact `https://host[:port]`
  with no userinfo, path, query, or fragment. No other method or path exists.
- Request `Content-Type: application/vnd.hikyo.sealed-envelope.v1+json` and
  `Accept: application/vnd.hikyo.sealed-ack.v1+json`; no other application
  header is sent (no credential, no idempotency header).
- TLS 1.2 or newer, no proxy (ambient proxy variables are not consulted),
  redirects refused. The receiver's certificate must be valid for the host of
  `origin` and chain to the system roots or, for a target with `ca_bundle_file`
  in the operator's registry, only to the CA certificates in that file; no other
  target is affected. The file is not part of the
  fingerprint, because the receiver never sees it.
- Every dial resolves the host and refuses the connection if **any** answer is
  private, loopback, link-local, metadata, or otherwise non-public, unless the
  operator's `HIKYO_ADAPTER_EGRESS_POLICY_FILE` grants that CIDR to this exact
  origin. The vetted address is the address dialled (DNS rebinding safe).
- Round-trip timeout 1 to 10 seconds; acknowledgement body bound 1 to 65536
  bytes, both set per endpoint by the instance admin.
- A receiver answers `200` with `Content-Type:
  application/vnd.hikyo.sealed-ack.v1+json` and a signed acknowledgement. Any
  other status, media type, size, or shape is "no acknowledgement".

## 4. Envelope

JSON object with exactly these members (unknown members are refused):

| Member | Type | Rule |
|---|---|---|
| `v` | integer | `1` |
| `target_id` | string | endpoint id, `[a-z0-9][a-z0-9._-]{0,62}` |
| `instance_id` | string | Hikyo instance id, same syntax |
| `namespace` | string | tenant-chosen receiver namespace, same syntax |
| `route` | string | Hikyo adapter target id, or `probe` |
| `generation` | integer | endpoint trust-boundary generation, >= 1 |
| `source` | object | `{org, project, environment, revision}`; all zero for `probe`, otherwise all set and `revision` >= 1 |
| `op` | string | `upsert`, `prune`, or `probe` |
| `names` | array | `[{surface, name}]`; empty for `probe`, 1..256 for others; `surface` is `secret` or `variable`; `name` matches `[A-Z_][A-Z0-9_]{0,255}`; no duplicates |
| `ciphertext` | string | standard base64 of the age ciphertext, at most 1 MiB decoded |
| `idempotency_key` | string | 64 lowercase hex |
| `issued_at`, `expires_at` | string | UTC `YYYY-MM-DDTHH:MM:SSZ`; `0 < expires_at - issued_at <= 5m` |
| `key_id` | string | id of the Hikyo signing key |
| `sig` | string | base64 Ed25519 signature (64 bytes) over the signed bytes |

`names` are canonical effective names, public-class identifiers exactly like
the ownership ledger's. No value, credential, or value-derived digest appears
in any member other than `ciphertext`.

**Signed bytes.** The concatenation of length-prefixed fields (each a uint32
big-endian byte length then the bytes; integers as base-10 ASCII), in order:
the domain string `hikyo/sealed-webhook/envelope/v1`, `v`, `target_id`,
`instance_id`, `namespace`, `route`, `generation`, `source.org`,
`source.project`, `source.environment`, `source.revision`, `op`, the count of
`names`, then `surface` and `name` for each entry, the raw ciphertext bytes,
`idempotency_key`, `issued_at`, `expires_at`, `key_id`. This is the same
injective encoding as the encryption-model AAD schema. A frozen known-answer
vector lives in `internal/crypto/webhookenvelope/webhookenvelope_test.go`.

**Payload.** The ciphertext decrypts to JSON:

```json
{"idempotency_key": "<same as envelope>", "binding": "<tenant adapter credential>",
 "values": [{"surface": "secret", "name": "DB_PASSWORD", "value": "..."}]}
```

`values` mirrors `names` exactly (same order) for `upsert` and is empty for
`prune` and `probe`. `binding` is the tenant's write-only adapter credential;
the receiver uses it to authorize the namespace. Because it travels only
inside the ciphertext, no bearer credential crosses the wire in clear.

## 5. Acknowledgement

| Member | Rule |
|---|---|
| `v` | `1` |
| `envelope_digest` | `sha256:` + hex SHA-256 of the exact request body bytes |
| `idempotency_key` | the envelope's |
| `status` | `applied`, `already_applied`, `conflict`, or `rejected` |
| `reason` | absent for success; otherwise `[a-z0-9_]{1,64}` (no free text) |
| `key_id` | id of the acknowledgement key |
| `sig` | Ed25519 over length-prefixed `hikyo/sealed-webhook/ack/v1`, `v`, `envelope_digest`, `idempotency_key`, `status`, `reason`, `key_id` |

Defined reasons: `unauthorized` (binding refused for the namespace),
`exists_unowned` (the name exists and this route does not own it),
`stale_revision`, `generation_mismatch`, `wrong_target`. Receivers may add
reasons within the syntax; Hikyo treats unknown ones as a rejection.

## 6. Fingerprint

`sha256:` + hex SHA-256 over length-prefixed `hikyo/sealed-webhook/fingerprint/v1`,
canonical origin, canonical age recipient, canonical acknowledgement key text,
generation. Changing the host, port, recipient key, acknowledgement key, or
generation changes the fingerprint and therefore requires re-confirmation.
`hikyo-receiver-example fingerprint` prints it; `hikyo adapter webhook
fingerprint` prints the one of protocols 2 and 3.

The ledger's destination id for a target is derived from the fingerprint and
namespace. When the fingerprint changes, every target bound under the old one
fails closed with a destination-id mismatch before any request is sent, and
an operator must re-bind it deliberately: remove the target (prune through
the old boundary before the registry changes, or retain and have the receiver
operator release the route's names), then add a new target. Receiver-side
ownership is per route, so a new target cannot silently take over names
written by an old one.

## 7. Receiver obligations

A conforming receiver MUST, in this order:

1. Refuse without an acknowledgement (any non-200) a body that is too large,
   malformed, signed by an unpinned key, badly signed, expired, or issued more
   than 30 seconds in the future. The signature is verified before any
   decryption.
2. Decrypt, and refuse without an acknowledgement if the payload's
   `idempotency_key` or `values` do not match the envelope.
3. Answer `rejected/wrong_target` or `rejected/generation_mismatch` when the
   envelope names another endpoint or generation, and `rejected/unauthorized`
   when the binding does not authorize the namespace.
4. Answer `applied` for a valid `probe` without state change. Step 3 applies to
   a probe as well. Hikyo sends probes with a wrong binding on purpose (section
   8), so a receiver that locks after wrong bindings must not count a probe.
5. If the idempotency key was seen, answer the recorded outcome again
   (`already_applied` for an earlier `applied`) without re-applying.
   Receivers keep keys at least as long as the maximum envelope lifetime.
6. Refuse to overwrite or delete a name the route does not own
   (`conflict/exists_unowned`), and refuse a lower revision than the one that
   last wrote the name (`rejected/stale_revision`).
7. Apply durably, record the outcome under the idempotency key, then sign and
   return the acknowledgement. Acknowledgement bodies never echo values.

A receiver pins Hikyo's signing keys with optional `not_after` instants; a
retiring key is accepted only for envelopes issued at or before it.

## 8. Sender behaviour and outcome mapping

Each ledger effect (one name on one surface) is one envelope. Every envelope is
sealed before the journal's Prepare fence, so no plaintext-bearing work runs
after the provider-write lease is taken except the POST itself. The
idempotency key is derived from the endpoint id, fingerprint, route, target
generation, source revision, op, surface, and name: a retry of the same effect
in the same revision reuses it; a new revision derives a new one.

| Result | Ledger | Outbox |
|---|---|---|
| verified `applied` / `already_applied` | owned (upsert) or released (prune) | continue |
| verified `conflict` | bare reservation released with a conflict artifact; claimed state kept | conflict, needs attention; retried until the receiver releases the name or an operator renames. `adapter adopt` is refused for this provider: the protocol carries no adopt intent, so a receiver never transfers an unowned name to a route |
| verified `rejected/unauthorized` | reservation released; claimed state kept | terminal provider-auth failure |
| verified `rejected/*` | reservation released; claimed state kept | failure, retried |
| no acknowledgement (transport error, timeout, non-200, oversized, malformed, wrong media type) | **dispatched**, outcome **unknown** | retried with the same idempotency key |
| forged acknowledgement (unpinned key, bad signature, wrong digest or idempotency key) | **dispatched** (the receiver may have applied it), outcome failure | **terminal**, needs attention |

A route move does not retry a definite refusal of its scrub or its activation: a
verified `conflict` or `rejected/*`, a 3xx or 4xx answer other than 408, 412 and 429, or an
address that the network policy of the instance does not allow. It stops with
`attention_required`, because a move that retries cannot be cancelled. The exception is
`rejected/unauthorized` for a scrub: the names that remain are released and stay at the
receiver, and the move goes on.

Ambiguity is never reported as success. A crash between receiver apply and
acknowledgement surfaces as `unknown`; the retry is answered
`already_applied`, which alone advances the target to owned.

The management sentinel `MANAGED_BY_HIKYO` is upserted first on both surfaces
and pruned last on teardown, exactly as on the other adapters.

**Recipient proof.** A verified acknowledgement proves that the responder holds
the acknowledgement keys. It does not prove that the responder can decrypt. So
when Hikyo tests a destination that is not bound yet, it sends 16 more probes
after the first one, one after another and within 15 seconds together. That is
the case for a new target, for a target that moves, and for a target that is
added again after a key change, because a new key is a new fingerprint. Each of
these probes holds, chosen at random, either the binding or a wrong binding, so
about half of them are wrong on purpose. All of them have the same size. The
receiver must answer `applied` to the first kind and `rejected/unauthorized` to
the second kind. Only a party that decrypts a probe can tell the two kinds
apart, so a responder without the recipient identity passes with a chance of 1
in 65,536. One wrong answer refuses the target, and so does a missing one: a retry
would send wrong bindings again and again. A move then stops in
`attention_required`, where it can be replaced or cancelled. This is the same for
every protocol version, and the messages have no new field. A test of a target that
is bound already sends one probe and does not repeat the proof.

## 9. Lifecycle

- **Pause / resume / resync / retain-or-prune / teardown** follow the #157
  target controls unchanged; prune only ever names ledger-owned names.
- **Hikyo signing-key rotation (overlap):** the receiver pins the new key,
  the old key gains a `not_after` at least one maximum outbox retry window in
  the future (default guidance 24 hours), the instance admin replaces
  `signing_key_file`, and after the window the receiver drops the old key.
  Rotation does not change the fingerprint.
- **Recipient or acknowledgement key rotation / host move:** bump
  `generation`, re-confirm the new fingerprint, and re-bind targets. The old
  and new receiver configurations are separate trust boundaries.
- **Multi-node takeover:** workers are fenced by the #146 leases; a worker
  that loses authority fails the journal gate at the start of the sync, before
  Prepare, and again after Prepare, and never reaches the receiver.

## 10. Out of scope

Tenant-configurable URLs, JOSE/JWS envelopes, webhook ingestion into Hikyo,
and receiver SDKs beyond the reference example.

## 11. Protocol version 2

> **Declared amendment ([#1128](https://github.com/Hikyo-Org/Hikyo/issues/1128)).**
> Operative when the implementing PR merges: a target configured with
> `"protocol": 2` uses this section. It is opt-in per target and never
> automatic. Sections 1 to 10 are the version 1 protocol and are unchanged:
> version 1 targets stay byte-compatible and keep their original policy.
> Independent adversarial review was required and done; cross-provider review
> is SKIPPED by explicit owner instruction (2026-11-02) and is not CLEAN. The
> owner authorized merge on 2026-11-04, which is the maintainer security
> approval for this change. That approval does not close the registered limits
> in 11.10 or the open items listed in the handoff.
>
> **Revision route.** DEC-18 does not state one for this owner. The owner
> accepted on 2026-11-04 the declared-amendment banner on
> [deployment-adapter.md](../adr/deployment-adapter.md), the route #163 used,
> carrying this section.

Decisions applied: DEC-01 (age hybrid recipient `mlkem768x25519`), DEC-02
(ML-DSA-65 only), DEC-03 (all required signatures verify, required set from the
verifier's pinned state, suite-bound bytes), DEC-07 (algorithm-bearing
identifiers, new labels), DEC-08 (numeric bounds below). Version 2 selects
exactly one suite and negotiates nothing:

| Role | Algorithm | Text form |
|---|---|---|
| Payload encryption | age `HybridRecipient`, X25519 + ML-KEM-768, stanza type `mlkem768x25519` | recipient `age1pq1...` (1959 characters); identity `AGE-SECRET-KEY-PQ-1...` |
| Envelope and acknowledgement signing | **both** Ed25519 and ML-DSA-65, both required (suite `ed25519+mldsa65`) | `ed25519:` + 64 hex; `mldsa65:` + 3904 lowercase hex (1952 bytes) |

ML-DSA-65 alone (DEC-03 end state) is a later suite with its own string, label
version and trust generation. It is **not built** here: no verifier accepts a
single-algorithm signature set in version 2.

### 11.1 Version separation

A version 2 message cannot be read as version 1 or the reverse:

- Path `POST {origin}/hikyo/v2/sync`; media types
  `application/vnd.hikyo.sealed-envelope.v2+json` and
  `application/vnd.hikyo.sealed-ack.v2+json`. A version 1 only receiver
  answers 404 or 415, which the sender classifies as "no acknowledgement"
  (outcome unknown, retried). **There is no fallback to version 1 on any error.**
- Every domain label is new: `hikyo/sealed-webhook/{envelope,ack,fingerprint,destination,idempotency,key-id}/v2`.
  A label belongs to one purpose and appears as the first length-prefixed field
  of every signed or hashed input. It is also the ML-DSA `Options.Context`
  (pure ML-DSA, no pre-hash, hedged signing).
- Every JSON member name is spelled exactly as listed, appears once, and
  belongs to the object's member set, at every depth. A case variant
  (`SIG_ED25519`, `V`), a duplicate or an unknown member refuses the message
  before any value is built from it; `encoding/json` alone would match case
  variants and keep the last duplicate.
- The `v` member is `2` and the `suite` member must equal `ed25519+mldsa65`;
  both are inside the signed bytes. Any other version, suite, algorithm,
  member, or key identifier prefix is refused, never defaulted.
- A signature made under another algorithm, target, route, version, suite,
  recipient or key identifier does not verify because every one of them is in
  the signed bytes.

### 11.2 Identifiers

- Key id: `ed25519-sha256:` or `mldsa65-sha256:` followed by the lowercase hex
  SHA-256 over length-prefixed `hikyo/sealed-webhook/key-id/v2`, the algorithm
  name, and the raw public key. Version 1 key ids (`sha256:...`) are never
  accepted in version 2.
- Recipient id: `mlkem768x25519-sha256:` + hex SHA-256 over length-prefixed
  `hikyo/sealed-webhook/key-id/v2`, `age-mlkem768x25519`, and the canonical
  recipient text.
- Fingerprint: `swh2-mlkem768x25519-ed25519-mldsa65-sha256:` + hex SHA-256 over
  length-prefixed `hikyo/sealed-webhook/fingerprint/v2`, canonical origin,
  canonical hybrid recipient, canonical Ed25519 acknowledgement key text,
  canonical ML-DSA-65 acknowledgement key text, the suite string, generation.
  Changing any of them changes the fingerprint and the destination id, so
  targets bound under another fingerprint (including a version 1 fingerprint
  of the same origin) fail closed before any request is sent.

### 11.3 Envelope

JSON object with exactly these members (unknown members refused):

| Member | Rule |
|---|---|
| `v` | `2` |
| `suite` | `ed25519+mldsa65` |
| `key_id_ed25519`, `key_id_mldsa65` | the sender's two key ids, as in 11.2 |
| `recipient_id` | the pinned recipient id; the receiver refuses any other before decrypting |
| `target_id`, `instance_id`, `namespace`, `route`, `generation`, `source`, `op`, `names` | as section 4 |
| `ciphertext` | standard base64 of the age ciphertext, at most 1 MiB decoded (1,398,104 base64 characters) |
| `ciphertext_digest` | `sha256:` + hex SHA-256 of the raw ciphertext bytes |
| `idempotency_key` | 64 lowercase hex, derived under the version 2 idempotency label; also the replay context |
| `issued_at`, `expires_at` | as section 4; `0 < expires_at - issued_at <= 5m` |
| `sig_ed25519` | base64 of exactly 64 bytes (88 characters) |
| `sig_mldsa65` | base64 of exactly 3309 bytes (4412 characters) |

**Signed bytes.** Length-prefixed fields (uint32 big-endian length, base-10 ASCII
integers) in order: `hikyo/sealed-webhook/envelope/v2`, `v`, `suite`,
`key_id_ed25519`, `key_id_mldsa65`, `recipient_id`, `target_id`, `instance_id`,
`namespace`, `route`, `generation`, `source.org`, `source.project`,
`source.environment`, `source.revision`, `op`, the count of `names`, then
`surface` and `name` per entry, `ciphertext_digest`, `idempotency_key`,
`issued_at`, `expires_at`. Both signatures cover these identical bytes; the
ciphertext is bound through its digest, which the receiver recomputes.

**Payload** and its rules are section 4's. The ciphertext is encrypted to
exactly one recipient, the pinned hybrid recipient.

### 11.4 Acknowledgement

Members: `v` (`2`), `suite`, `envelope_digest` (SHA-256 of the exact request
body), `idempotency_key`, `status`, `reason` (rules of section 5), the
acknowledgement signer's `key_id_ed25519` and `key_id_mldsa65`, `sig_ed25519`,
`sig_mldsa65`. Signed bytes: length-prefixed
`hikyo/sealed-webhook/ack/v2`, `v`, `suite`, `key_id_ed25519`,
`key_id_mldsa65`, `envelope_digest`, `idempotency_key`, `status`, `reason`.
The sender accepts an acknowledgement only if **both** signatures verify under
its two pinned acknowledgement keys, the suite and key ids match its pinned
state, and the digest and idempotency key are those of the request. A missing,
duplicate or wrong-size signature, an acknowledgement signed by one algorithm
only, or an acknowledgement of another version is never a success.

### 11.5 Bounds (DEC-08)

Scope of "before allocation": the request body, the declared length, the names
array (counted on the token stream) and the member set are enforced before any
value is built from them, and field lengths are checked before base64 decoding
and before any verification. String **contents** are not: `checkShape` and the
struct decode each decode every string, so a string-heavy body costs about
twice what one pass would. Measured as cumulative allocation per parse: a 1.5 MB
string of invalid UTF-8 allocates about 49 MiB (about 220 ms), 256 names with
large strings about 41 MiB, empty names at the bound under 0.01 MiB, and a 64 KiB
acknowledgement at most about 2.2 MiB. The body bound caps all of it and the
reference receiver has no concurrency cap; a receiver exposed to untrusted
callers needs one (registered in 11.10).

| Field | Bound |
|---|---|
| Request body | at most 1,529,176 bytes: 1,398,104 base64 ciphertext characters plus 128 KiB for 256 names (about 300 bytes each), identifiers, the 4,412 and 88 character signatures and key ids. The largest legal envelope measured is 1,478,120 bytes (256 names of 256 characters, every identifier and integer at its maximum, ciphertext at the 1 MiB limit). A declared `Content-Length` over the bound is refused before reading |
| Ciphertext | 1 MiB decoded (unchanged); base64 length checked before decoding |
| Age header | at most 4096 bytes before the `---` line, exactly one stanza of type `mlkem768x25519` with one argument decoding to 1120 bytes and a body decoding to 32 bytes; anything else (X25519, scrypt, ssh, plugin, unknown, several stanzas) is refused before any key is tried |
| Signature fields | exact encoded lengths above, checked before base64 decoding and before any verification |
| Public keys | ML-DSA-65 1952 bytes decoded (3904 hex characters), Ed25519 32 bytes, length checked before parsing |
| Acknowledgement | 64 KiB (unchanged). A protocol 2 target must configure at least 5,120 bytes: a real acknowledgement is about 4,961 bytes and the largest legal one is 5,038. A smaller bound would refuse every acknowledgement after the receiver had applied the value, so activation refuses it |
| Names | at most 256, counted on the token stream: a body of empty name objects is refused before any is decoded into a structure |
| Ciphertext base64 | canonical only (no line breaks, no stray trailing bits) |
| Names, lifetime, skew | 256, 5 minutes, 30 seconds (unchanged) |

### 11.6 Receiver obligations

Section 7's order applies with these additions. The required signature set comes
from the receiver's **pinned sender entry** (a pair of one Ed25519 and one
ML-DSA-65 key with an optional `not_after`), never from the presented message.

1. Refuse without an acknowledgement (non-200): wrong path or media type, over
   the body bound, malformed, an unpinned or mismatched key pair, a missing,
   duplicate or wrong-size signature, either signature invalid, a
   `ciphertext_digest` that does not match, a `recipient_id` that is not the
   receiver's own, expired, or issued more than 30 seconds in the future. Both
   signatures are verified before any decryption.
2. Refuse a ciphertext whose header is not exactly one `mlkem768x25519`
   stanza (no classical, passphrase, ssh, plugin or additional recipient).
   This is a Hikyo-side check: age's decrypt path has no label check, so a
   holder of a classical identity elsewhere is outside it.
3. Everything else is section 7 steps 2 to 7. The acknowledgement carries
   both signatures.
4. A receiver that is **PQ-required** serves only `/hikyo/v2/sync` and answers
   404 for the version 1 path even for pinned version 1 sender keys. A
   receiver in transition serves both paths with separate recipient identities
   (X25519 and hybrid), separate sender pins (an Ed25519 key for version 1, a
   key pair for version 2) and separate acknowledgement signers; each message is
   interpreted only under its own version. The Ed25519 keys **may be shared**:
   the reference receiver builds the version 2 acknowledgement signer from the
   version 1 Ed25519 acknowledgement key plus an ML-DSA-65 key, and 11.8 step 2
   keeps the instance's existing Ed25519 signing key as half of the sender pair.
   A shared Ed25519 key never authorizes version 2 by itself (both signatures
   are required), but it does authorize version 1, which is the path 11.10
   limits. The ML-DSA-65 keys and the recipient identities are never shared. It
   has **one** generation, **one** applied-values store and **one** idempotency
   store, shared by both versions (see 11.10).

### 11.7 Sender behavior

- Per-target `protocol` in the operator registry is `1` (default, absent) or
  `2`. A protocol 2 target requires an `age1pq1` recipient, `ack_key` (Ed25519),
  `ack_key_mldsa65` and the top-level `signing_key_file_mldsa65`; a protocol 1
  target refuses all of them. The registry is checked at boot against the
  confirmed fingerprint; any mismatch refuses the boot.
- Outcome mapping, retry, backoff, idempotency, the Journal fences and the
  durable INTENT and OUTCOME audit are those of section 8 and are
  protocol-blind. An acknowledgement that is well formed but fails signature,
  key, digest or idempotency binding is forged (terminal); anything else
  without a valid acknowledgement is unknown and retried under the same key
  **as version 2**. A protocol 2 target never emits a version 1 request after
  an error. After its first confirmed delivery, an origin cannot go back to
  protocol 1 through the registry either (see the next point). A manual resync
  fences the target with a new generation, which is an input of the idempotency
  key, so it re-delivers under new keys and a receiver applies the same values
  again; replay protection does not stop that, and a receiver with apply-time
  side effects must expect it.
- **Protocol floor (R-1128-B).** The first confirmed delivery to an origin with
  protocol 2 or 3 records that protocol as the floor of the origin, in the same
  transaction as the OUTCOME. A confirmed delivery is a verified `applied` or
  `already_applied` acknowledgement for the upsert or prune of one name. The
  namespace marker counts, and so does a name in a push that fails afterwards. A
  probe does not count, and neither does a refused, forged or unknown result.
  Boot refuses a registry whose entry for that origin has an older protocol, and
  names the target. A floor only rises. Removing the entry and adding it again
  does not remove the floor.
- A private key never appears in an argument vector, log, audit payload, error
  or response. Signing keys are `0600` PKCS#8 PEM files; the ML-DSA key is
  seed-only PKCS#8 (the only form Go accepts).

### 11.8 Rollout and lifecycle

Receiver first, as in the [migration policy](../security/pqc/migration.md):

1. Upgrade the receiver to read version 2 while still serving version 1.
   Version 1 senders are unaffected, provided the receiver keeps its one
   generation: both versions are checked against it.
2. Generate the receiver's hybrid identity and ML-DSA acknowledgement key and
   the instance's **ML-DSA** signing key. The instance **keeps its existing
   Ed25519 signing key**: a single signer serves every target, so replacing it
   would make the remaining protocol 1 targets sign with a key their receivers
   do not pin. Pin the sender pair (the existing Ed25519 public key and the new
   ML-DSA public key) on the receiver.
3. Read the version 2 fingerprint to the instance admin out of band. The admin
   changes the registry entry of that origin **in place** (an origin is
   configured once) to protocol 2, **keeping the generation**. Moving to
   protocol 2 changes the fingerprint and so the destination id: Hikyo targets
   bound under the protocol 1 entry fail closed before any request and must be
   re-bound. A rotation of the recipient or an acknowledgement key is the event
   that raises the generation, and it raises it for both versions on a receiver
   that serves both.
4. Ownership is per route in the one shared store, and a namespace has one
   sentinel. A new route in a namespace the old route still holds conflicts on
   the sentinel: bind the protocol 2 route in a new namespace, or prune the old
   route through the old boundary first (or have the receiver operator release
   its names).
5. **Sender rollback** is possible only until the first confirmed protocol 2
   delivery to the origin, for any target or namespace. After that, Hikyo refuses
   the protocol 1 entry (11.10, R-1128-B). Until then, rollback is the protocol
   1 registry entry (its fingerprint and generation, which did not change), and
   removal of `signing_key_file_mldsa65` when no other target uses protocol 2 or 3.
   Targets still bound under protocol 1 and not pruned resume, unless their names
   were released and a protocol 2 route took the namespace (then they conflict, as
   below). A protocol 2 route fails closed. A route that was pruned does not come back: a re-bound
   protocol 1 route is a different route and conflicts with names the protocol
   2 route now owns until the receiver operator releases them, and a conflict
   is recorded per revision, so publish a new revision afterwards.
   **Receiver rollback** is only to a build that reads version 2.
6. Retire version 1 on the receiver (remove the X25519 identity and version 1
   pins) only after no sender uses it; that is a separate decision. At
   retirement the receiver operator also resets the shared applied-values and
   idempotency store and resynchronizes: entries written through the version 1
   path while both versions were served are not repaired by retirement, and
   entries record no protocol version, so inspection catches only an implausible
   revision (R-1128-A). For the reference receiver: stop it, because state is
   loaded at startup and rewritten whole from memory; remove its `-state` file;
   restart; then have every sender redeliver, because the reset also drops
   genuine values.
7. Key rotation overlaps by pinning the new sender pair and giving the old pair
   a `not_after`; a pair is two keys and rotates as one. Changing the
   recipient or either acknowledgement key is a new generation (step 3).

Residual limits: the webhook hop is TLS 1.2 or newer with the system trust
store, or the target's own CA file (section 3), and the classical certificate; strict `tlspolicy` does not reach it
(register row X19 of PR #1171), so the hop gives no post-quantum transport or
authenticity claim and the payload's protection rests on the hybrid recipient.
The age file key is 16 bytes (category 1 floor, DEC-04). Version 1 messages
already recorded are exposed to a recording adversary.

### 11.10 Registered limits of a dual-serving receiver

- **R-1128-A, classical write path while both versions are served.** A receiver
  that still serves version 1 accepts version 1 envelopes signed by the pinned
  Ed25519 key and carrying the namespace binding credential. An actor who holds
  both can rewrite or prune the values a route owns in the shared store,
  including values originally delivered under version 2. The actor is either a
  key thief, who needs the binding credential separately, or a future actor who
  can forge Ed25519 and who can read the binding credential out of recorded
  version 1 traffic (the credential travels only inside the X25519 age
  ciphertext). The checks on the version 1 path do not bound this actor: the
  actor chooses the `source.revision` and the `idempotency_key`, and the
  idempotency lookup runs before the route checks. Two effects were measured
  against the reference receiver:
  (a) a forged version 1 write with a very high revision (for example the
  maximum int64) makes a genuine version 2 write at a lower revision answer
  `rejected: stale_revision`, and the stored value stays the forged one;
  (b) a forged version 1 write that carries the idempotency key of a future
  version 2 delivery makes the genuine delivery answer `already_applied` with no
  write, and the sender maps that to a success it records as owned.
  The version 2 all-required rule does not protect values or keys a version 1
  path can also write. Claim limited: the authenticity claim for version 2
  delivery holds only for state written after version 1 is retired and the
  shared store has been reset (step 6). Retiring version 1 stops
  new classical writes; it does not repair the applied-values or idempotency
  entries already in the store, so those entries stay forged until the operator
  clears them. No mechanism is added for this and the idempotency store rules
  are unchanged. Owning tickets: #1128 (this child), #1135 (closure
  record).
- **R-1128-B, the rollback floor starts with the first confirmed delivery.**
  DEC-11 requires a floor that a binary or operator cannot lower by stripping PQ
  verification, and the [migration policy](../security/pqc/migration.md#rollback-floor-and-historical-verification)
  requires that a floor survives a restore. The owner decided on 2026-12-31 that
  this floor is one-way and starts with the first confirmed delivery, so that a
  change that never delivered anything can still go back (11.7). What the floor does
  not cover, and so where this surface departs from DEC-11:
  (a) before the first confirmed delivery, an administrator can still restore the
  protocol 1 entry, also after a successful probe;
  (b) the floor belongs to the origin. The same receiver under another origin is
  another target, with its own confirmed fingerprint and without a floor;
  (c) the floor is stored in the instance's database and is part of its backups.
  Restoring a backup from before the first confirmed delivery removes it, and so
  can anyone who writes to the database as its owner. A server with its own
  database login (`HIKYO_DB_RUNTIME`) can add a floor, but not change or delete
  one. Whoever has that login can therefore add a floor that no delivery earned,
  and only the owner can delete it;
  (d) the registry file is read at start. A replica that already runs with an
  older registry, or that starts with one while another replica confirms the first
  delivery, keeps it until its next start. Until then it delivers to targets bound
  under the older protocol with that protocol, and it cannot apply a change of the
  managed owner settings or of its own node settings. Such a change fails with
  `preparation_failed`. If the replica was away when the change started, the others
  apply it. The replica then reports `activation_failed`, is not ready, delivers
  nothing, and answers only sign-in and configuration repair. A restart with the new
  registry ends this, and so does applying the previous settings again. A change of
  only the mail settings, the update channel or another node's settings still works;
  (e) a target that used protocol 2 or 3 before the release that added the floor
  gets one with its first confirmed delivery after the upgrade.
  Owning tickets: #1128, #1135.
- **Two-pass string decode (cost, not a bypass).** Each string in a body is
  decoded by the member-set walk and again by the struct decode, bounded by
  the 1,529,176 byte body cap; see the scope note in 11.5. The reference
  receiver parses version 1 with the same member-set walk, so a version 1
  body over 256 names is refused before any is decoded into a structure, and
  its strings are decoded twice under the 1,463,637 byte version 1 body cap.
  No concurrency cap exists in the reference receiver. Owning ticket: #1128
  for the receiver guidance; a production receiver owns its own admission
  control.
- **The recipient key is proven only when a target is bound** (section 8). What
  the proof does not show: a target that was bound before the release that added
  it has no proof until it is added again; a later test of a bound target does not
  repeat it; and a responder that holds the acknowledgement keys can pass the
  probes on to the real receiver and return its answers. Such a responder still
  cannot read a value.

### 11.9 Published vectors

[`internal/crypto/webhookenvelope/testdata/sealed-webhook-v2-vectors.json`](../../internal/crypto/webhookenvelope/testdata/sealed-webhook-v2-vectors.json)
is the protocol vector: one envelope and its acknowledgement, the pinned public
keys, the key ids, recipient id, fingerprint and destination id they derive, the
exact signed bytes of both messages in hex, and negative bodies with the error
class each must produce (stripped Ed25519 or ML-DSA signature, tampered scope,
downgraded suite, version 1 member set, a classical-only recipient with valid
signatures, an extra recipient stanza, another receiver's recipient id, an
acknowledgement with a stripped or forged signature, an acknowledgement for
another envelope). It contains one test-only age identity so a second
implementation can decrypt. A conforming implementation recomputes the signed
bytes from the parsed members, verifies both signatures under the context
string equal to the label, and refuses every negative body.

The ML-DSA signatures were also verified with a non-Go implementation
(OpenSSL 3.5.9): wrap the raw 1952-byte key in the ML-DSA-65 SubjectPublicKeyInfo
header `308207b2300b0609608648016503040312038207a100` and run
`openssl pkeyutl -verify -pubin -keyform DER -inkey KEY.der -in SIGNED_BYTES -sigfile SIG -pkeyopt context-string:hikyo/sealed-webhook/envelope/v2`
(the acknowledgement uses `.../ack/v2`). The ciphertext decrypts with the
`age` command line tool (v1.3.2) and the vector identity, which is the same
upstream project as the library, not an independent implementation of age.

## 12. Protocol version 3: pre-shared key layer

> **Declared amendment ([#1128](https://github.com/Hikyo-Org/Hikyo/issues/1128)),
> post-quantum-migration ADR DEC-25.** Operative when the implementing PR merges:
> a target configured with `"protocol": 3` uses this section. It is opt-in per
> target and never automatic. Sections 1 to 11 are unchanged except for the
> protocol 1 deprecation in 12.8. The change is reviewed under #1128 with
> adversarial review. Cross-provider review is SKIPPED by explicit owner
> instruction (2026-11-02) and is not CLEAN. The revision route is the
> declared-amendment banner, as for section 11.

Protocol 3 is a **separate outer layer** over the unchanged version 2 message.
Nothing inside age or version 2 changes, and the pre-shared key never enters
age's or version 2's key schedule (DEC-04 (b)). It hedges the case where both
the curves and the lattices fail (DEC-21 Tier B): a recorded request cannot be
opened, and neither a request nor an acknowledgement can be forged, without the
pre-shared key. That claim holds only where the key reached the receiver and
the instance administrator over a channel DEC-21 accepts, and only subject to
12.7.

Suite: `psk256-hkdf-sha256-xchacha20poly1305-hmac-sha256+mlkem768x25519+ed25519+mldsa65`.

### 12.1 Version separation and identifiers

- Path `POST {origin}/hikyo/v3/sync`; media types
  `application/vnd.hikyo.sealed-envelope.v3+json` and
  `application/vnd.hikyo.sealed-ack.v3+json`. **There is no fallback to version
  2 or version 1 on any error**, in the sender or in the receiver.
- Labels: `hikyo/sealed-webhook/{fingerprint,destination,idempotency,key-id,psk-seal-key,psk-seal-aad,psk-ack-key,psk-ack-mac}/v3`.
  "Length-prefixed" means, as in section 11, a uint32 big-endian length before
  each field and base-10 ASCII integers, with the label as the first field.
- **Pre-shared key:** 32 uniformly random bytes. Text form `psk256:` followed by
  exactly 64 lowercase hex characters; surrounding whitespace is ignored. Any
  other length or spelling refuses activation. A passphrase is not a
  pre-shared key.
- **Key id (`psk_id`):** `psk256-sha256:` + hex SHA-256 over length-prefixed
  `.../key-id/v3`, `psk256`, the 32 raw key bytes. It is public.
- **Fingerprint:** `swh3-psk256-mlkem768x25519-ed25519-mldsa65-sha256:` + hex
  SHA-256 over length-prefixed `.../fingerprint/v3`, canonical origin, canonical
  hybrid recipient, canonical Ed25519 and ML-DSA-65 acknowledgement keys, the
  version 3 suite, generation. The pre-shared key is **not** an input, so it can
  rotate (12.6) without re-binding targets; possession is proven by every
  request and acknowledgement.
- The destination id and idempotency key are derived as in version 2 under the
  version 3 labels, so a target bound under another version fails closed.

### 12.2 Envelope

JSON object with exactly these members, under the member-spelling rules of 11.1:

| Member | Rule |
|---|---|
| `v` | `3` |
| `suite` | the version 3 suite |
| `psk_id` | the id of the key that seals this message |
| `target_id` | the destination: the endpoint id, as signed inside |
| `instance_id` | the sender identity, as signed inside |
| `salt` | standard base64 of 32 random bytes, fresh per message |
| `nonce` | standard base64 of 24 random bytes |
| `ciphertext` | standard base64 of the XChaCha20-Poly1305 output |

- Seal key: `HKDF-SHA256(IKM = pre-shared key, salt = salt, info = LP(".../psk-seal-key/v3", 3, psk_id), L = 32)`.
- Associated data: `LP(".../psk-seal-aad/v3", v, suite, psk_id, target_id, instance_id)`.
- Plaintext: the complete version 2 request body of 11.3, **signatures
  included**, with `idempotency_key` derived under the version 3 label.

### 12.3 Acknowledgement

Members, exactly: `v` (`3`), `suite`, `psk_id`, `ack` (standard base64 of a
complete version 2 acknowledgement as in 11.4, whose `envelope_digest` is the
SHA-256 of the **version 3** request body), `mac` (base64 of 32 bytes).

- Ack key: `HKDF-SHA256(IKM = pre-shared key, salt = empty, info = LP(".../psk-ack-key/v3", 3, psk_id), L = 32)`.
- `mac = HMAC-SHA256(ack key, LP(".../psk-ack-mac/v3", 3, suite, psk_id, ack bytes))`,
  where `ack bytes` are the decoded `ack` member.
- The sender requires `psk_id` to be the key it sent with, compares the MAC in
  constant time **before** parsing the inner acknowledgement, and then applies
  every version 2 check, including both signatures. A version 1 or 2
  acknowledgement is never accepted.

### 12.4 Bounds (DEC-08)

| Field | Bound |
|---|---|
| Request body | at most 2,039,948 bytes: the base64 of a maximal version 2 body plus the 16 byte tag, plus 1 KiB |
| `salt`, `nonce` | exact encoded lengths (44 and 32 characters), checked before decoding |
| `ciphertext` | at most 2,038,924 base64 characters, canonical only |
| Inner body | every bound of 11.5, applied after the outer layer opens |
| Acknowledgement | 64 KiB. A protocol 3 target must configure at least 7,168 bytes |

### 12.5 Receiver obligations

1. Refuse without an acknowledgement (non-200): wrong path or media type, over
   the bound, malformed outer layer, unknown or retired `psk_id`, or an outer
   layer that does not authenticate. **Nothing inside is parsed before the outer
   layer authenticates.**
2. Apply every version 2 obligation of 11.6 to the opened body, then require its
   `target_id` and `instance_id` to equal the outer ones.
3. Acknowledge under the pre-shared key the request used.
4. A receiver configured with a pre-shared key serves only `/hikyo/v3/sync` and
   answers 404 on the version 1 and 2 paths, even with their key material
   configured. The reference receiver reopens the configured ones only with an
   explicit `allow_earlier_protocols`, for migration.

### 12.6 Sender behavior, key custody and rotation

- Registry: `"protocol": 3` needs everything version 2 needs plus `psk_file`, a
  mode `0600` file path relative to the registry; other protocols refuse it. A
  missing, unreadable, over-permissive or malformed key refuses the boot. A
  version 3 target never emits another version's request.
- The key is a file reference only. It never appears in a log, error, audit
  record, response or argument vector; only `psk_id` is public.
- Generate it once (`hikyo adapter webhook psk-keygen`) and move it between the
  receiver operator and the instance administrator over a confidential channel.
- **Rotation:** the receiver accepts two keys, exactly one of them carrying a
  `not_after` at most 30 days ahead when the receiver starts. Add the new key to
  the receiver and give the old one its `not_after`; switch the sender's
  `psk_file` content and restart or republish its configuration; then remove the
  old key from the receiver. The fingerprint and generation do not change. A
  request under the old key after its `not_after` is refused. A request retried
  across the switch keeps its idempotency key.
- A **suspected compromise** of the key is not rotated through the overlap:
  remove the old key from the receiver at once.

### 12.7 Registered limits

- **Dual serving.** With `allow_earlier_protocols`, the limits of 11.10
  (R-1128-A) apply to version 3 state as well: an earlier path writes the same
  stores. No Tier B claim holds for a receiver while it serves an earlier
  protocol, or for state written before the shared store was reset after closing
  them (11.8 step 6).
- **Shared key holders.** Anyone holding the pre-shared key can remove the outer
  layer. The version 2 signatures and recipient then protect the message only at
  Tier A.
- **Rollback floor** (R-1128-B) applies to version 3 as well: after the first
  confirmed version 3 delivery, the registry can restore neither version 2 nor
  version 1 for that origin. The limits in 11.10 are the same.
- **Metadata.** `psk_id`, `target_id`, `instance_id`, the message size and timing
  are visible to the transport; the version 2 envelope's namespace and names are
  not.
- The TLS hop is unchanged from 11.8.

### 12.8 Protocol 1 deprecation (DEC-25, DEC-05 amended)

- Migration 00100 records once whether the install had been initialized.
- A **new install** refuses to boot, or to activate a configuration, with a
  protocol 1 target.
- An **existing install** keeps protocol 1, logs a warning naming the targets at
  every activation, and reports the diagnostic
  `encrypted-webhook-protocol-1`: severity `warn`, then `error` with "degraded"
  from 2027-06-02, for every install alike. The owner fixed this date on
  2026-12-30; it does not move when the release is cut
  ([DEC-05 amendment](../adr/post-quantum-migration.md#owner-decisions-of-2026-12-30)).

### 12.9 Published vectors

[`internal/crypto/webhookenvelope/testdata/sealed-webhook-v3-vectors.json`](../../internal/crypto/webhookenvelope/testdata/sealed-webhook-v3-vectors.json)
holds one request and acknowledgement with test-only keys: the pre-shared key and
its id, fingerprint, destination id, idempotency key, both derived keys, the
associated data, and the bodies. Salt, nonce and signature randomness come from
the generator run, so a second implementation verifies the vector; it does not
reproduce the bytes. Negative cases (wrong or missing key, downgrade, tampering,
bounds, rotation) are in the package tests.
