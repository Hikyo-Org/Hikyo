# Sealed protocol specification

> **DRAFT. Not reviewed by outside cryptographers.** Date: 2026-12-22. Ticket: [#2076](https://github.com/Hikyo-Org/Hikyo/issues/2076). Part of the [hosted service GA specification](./hosted-ga.md), which wins where the two differ, except on the points its section 9.2 hands to this document.
>
> **No Sealed code may be written from this text yet.** The [hosted-service ADR](../adr/hosted-service.md) requires the exact construction to be reviewed under gate 9 first. The pull request says what AI review it had. AI review does not replace the outside review, does not count towards GL9, and is not evidence that any construction here is sound.
>
> This document changes no locked ADR. The owner accepted SP1 to SP19 as a **working draft** on 2026-12-22. That is not an approval to build on these formats, and the outside cryptographers may still change them. **No format here is frozen** (section 3).

## Contents

1. [How to read this](#1-how-to-read-this)
2. [The open points of section 9.2, answered](#2-the-open-points-of-section-92-answered)
3. [What is not frozen](#3-what-is-not-frozen)
4. [Encoding](#4-encoding)
5. [Algorithms](#5-algorithms)
6. [Keys](#6-keys)
7. [Sealed envelopes and slots](#7-sealed-envelopes-and-slots)
8. [Signatures and MACs](#8-signatures-and-macs)
9. [The signed org policy and the key holder list](#9-the-signed-org-policy-and-the-key-holder-list)
10. [Environment record, org checkpoint and rollback](#10-environment-record-org-checkpoint-and-rollback)
11. [Cut-off and shred](#11-cut-off-and-shred)
12. [Instance record, approver list and epoch keys](#12-instance-record-approver-list-and-epoch-keys)
13. [The transit envelope](#13-the-transit-envelope)
14. [Audit copies](#14-audit-copies)
15. [Seeds on devices](#15-seeds-on-devices)
16. [Limits](#16-limits)
17. [Threat table](#17-threat-table)
18. [Test vectors](#18-test-vectors)
19. [Questions for the outside reviewers](#19-questions-for-the-outside-reviewers)
20. [Not verified](#20-not-verified)
21. [Sources](#21-sources)

## 1. How to read this

- MUST, MUST NOT and MAY have their RFC 2119 meaning, in capitals only.
- Codes such as KS3 or SY2 are looked up in the [decision index](./hosted-ga.md#3-decision-index). Codes that start with **SP** are new here. SP1 to SP19 were **decided under delegation in this document, and accepted by the owner on 2026-12-22 as a working draft**. SP20 works out an answer that the owner gave on that day, and one of 2026-12-23 on who holds the log key. Section 12.2 says which part is the owner's, and the rest is under delegation. The outside review ([#2077](https://github.com/Hikyo-Org/Hikyo/issues/2077)) may still change each of them. The names and free text in SP14 came after that draft, for SY29 and CQ5a. How they are sealed was decided here, also under delegation, and is not part of what the owner accepted with the draft.
- "Node" is a Hikyo server process. "Store" is the evidence store. Other terms are in the [glossary](../../GLOSSARY.md).
- A verifier that refuses something does so with one error and no detail about which check failed, unless a named refusal is given here. It never falls back to a weaker check.

### 1.1 Decisions made here

| Code | Decision | Section |
| --- | --- | --- |
| SP1 | Server rows (BD8) and org checkpoints carry an HMAC-SHA256, not a signature | [2.1](#21-mac-or-hybrid-signature-for-server-rows-and-checkpoints) |
| SP2 | Clients cannot verify BD8 rows or checkpoints at GA | [2.2](#22-whether-clients-can-verify-bd8-signatures) |
| SP3 | While an org is cut off, state changes go into checkpoints signed with the node store-signing key | [2.3](#23-signing-state-changes-while-an-org-is-cut-off) |
| SP4 | A federated token travels inside the transit envelope, like a service-account token | [2.4](#24-how-a-federated-token-travels) |
| SP5 | The public log holds a digest under a separate Ed25519ph log key. The hybrid signatures stay beside the record | [2.5](#25-whether-rekor-accepts-ml-dsa) |
| SP6 | A reload locks the key origin again. **Depends on [#1614](https://github.com/Hikyo-Org/Hikyo/issues/1614)** | [2.6](#26-what-a-reload-does-to-an-unlocked-key-origin) |
| SP7 | Only the decryption half of a holder key is ever sent to a server. The signing half never leaves the device | [6.3](#63-holder-keys) |
| SP8 | The roster names keys by a hash over both public keys, and marks who may sign the policy | [9.1](#91-signed-org-policy) |
| SP9 | A removed holder key comes back only through a new signed policy. A person who returns registers a new key | [9.2](#92-key-holder-list) |
| SP10 | The environment record also commits to every retained snapshot's entries and to personal values | [10.2](#102-environment-record) |
| SP11 | The full pinned release-recovery set signs the approver list, in its own format instead of `ed25519+mldsa65` | [12.2](#122-approver-list) |
| SP12 | The 30-second window is split: at most 25 seconds old, at most 5 seconds ahead | [13.4](#134-what-the-server-checks) |
| SP13 | Paths and queries have one strict spelling. The server refuses any other instead of normalising it | [13.3](#133-request-binding) |
| SP14 | Personal audit fields, names and free text are covered by a salted commitment, so the chain verifies without opening them. How names and free text are sealed is under delegation | [14](#14-audit-copies) |
| SP15 | A recovery key is printed as a `hik_1_rk_` string. **Needs an amendment** to the closed type list of the [machine-identities ADR](../adr/machine-identities.md) | [15.1](#151-recovery-key-string) |
| SP16 | An admin starts a cut-off with a signature instead of a presented key | [11.3](#113-statements-by-the-orgs-people) |
| SP17 | While the end-of-contract path runs, the org's people cannot undo the cut-off. A release, a withdrawal or a stop comes first | [11.2](#112-changes-allowed-while-keys-are-not-open) |
| SP18 | After a restore, the key state comes from the erasure ledger. The end-of-contract path still blocks an undo, and its 7 days start again, unless a key service may already have been asked to destroy a key | [11.2](#112-changes-allowed-while-keys-are-not-open) |
| SP19 | A shred is cancelled when at least one key service confirms the cancel, and the other has answered or counts as lost. An org without one of its custody keys gets a new one after the undo | [11.2](#112-changes-allowed-while-keys-are-not-open) |
| SP20 | A co-approver or the reserve on the list before it signs each new approver list too, with `ed25519+mldsa65`. Clients have a starting list built in and check every step from there | [12.2](#122-approver-list) |

### 1.2 Where this text departs from an earlier decision

Nothing here changes those decisions. A line that names one of SP1 to SP19 belongs to that SP, which the owner accepted as a working draft. A line that names SP20 needs the owner's answer, except for the part that 12.2 calls the owner's. Every other line still needs the owner's answer, except where it says that the owner accepted it. In both cases the earlier text stands until it is amended.

| Earlier text | Here |
| --- | --- |
| BD8, RB2 and proposal 1's checkpoint row: a key derived from the org key signs every checkpoint | SP3: the node store-signing key signs it while the org's keys are off |
| RB2: what the environment record covers | SP10 adds snapshot entries and personal values |
| KS2: an admin who cuts off "presents a holder key". S3: an admin approves a support grant the same way | SP16: the admin signs a statement with it. The key is not sent |
| KS3 and KS4: "two org admins" undo a cut-off, or start or cancel a shred. S3: "one org admin" approves a support grant | 11.3: only admins whose key may sign the org policy count. Someone who was just made an admin counts from the policy version that gives their key `may_sign`, and there is no new version during a cut-off. A cut-off needs no such mark |
| OL11 and MB15: what the erasure ledger records, "so a restore cannot lose them" | 11.4 fixes the entries and their order, and adds what was asked of the key services. SP18: a restore does not replay an undo, so an org whose undo came after the backup needs a new quorum (accepted by the owner on 2026-12-22). The 7 days of a contract end start again, and an earlier step 2 no longer counts, unless a key service may already have been asked to destroy a key |
| OL11: an entry is durable "before the change it records commits" | 11.4 requires an exception for a cut-off while the ledger cannot be reached: it takes effect first, and the entry follows. W9 works it out. If both key services are out as well, a restore before the ledger or one of them is back loses the cut-off, and someone who can write to the database can remove it while no floor entry covers it. OL11 and gate GL84 say that a cut-off survives every restore |
| OL9: cancelling a deletion "returns the org to the key state it had before the request" | A cancel always leads to `cut-off`. An org that was open needs an `undo-cut-off` as well, by the same quorum (11.3). Accepted by the owner on 2026-12-22 |
| OL3: a contract end cuts the org off, and then "the KS4 7-day shred-pending window runs" | During those 7 days, `key_state` is `cut-off` and `end_cause` is present. It becomes `shred-pending` only at the second confirmation, because MB13 moved the request for destruction there |
| RB3: the batch job re-asserts an org's latest floor entry, and "never writes a lower value" | 10.4: while an org's keys are off, it re-asserts every entry from the base on. The older ones are lower than the latest, but the store has each of them already |
| RB4: during a store outage, writes "still commit", and a node without a mark "refuses" the org | 10.6: such a node keeps the removal, suspension or cut-off as a pending request, and writes no checkpoint |
| KS9 and KS11.1: every org has two custody keys | SP19: one key, after a cancel that came too late for the other, or after an undo while one key service was away, until a new one is made. That can take as long as the provider is away |
| KS4 and OL4: a shred destroys both custody keys | SP19: a key service that never answers does not keep the org from becoming `shredded`. That can be true of both. The receipt names each key whose destruction nobody confirmed. The owner accepted this on 2026-12-22. After a cancel that came in time, a silent key service keeps the org `shred-pending` instead, also after the 7 days: until its key counts as lost if the other service confirmed the cancel, and otherwise until it answers or the org gives up the cancel |
| OL6 and proposal 3: the audit key is wrapped by the two custody keys | The master key is the innermost layer, as for the org key (6.2, 14) |
| MK5: the key record goes with the last grant | The slots go. The public `holder-key` record and its registration stay as long as a stored policy version names them (9.1) |
| SY2: the roster holds the public keys | SP8: it holds a hash over them |
| SY6: the approver list has an `ed25519+mldsa65` signature, and the log holds "the Ed25519 half" | SP11 and SP5. With SP20 a list has both kinds of signature |
| IR12: clients do not embed the approvers' keys, and the instance serves one approver list | SP20: a client has a starting list built in, and the instance serves every list. A new approver still needs no client release, unless neither a co-approver nor a reserve can sign, or the log key is lost |
| SY18: the instance configuration names the approver list | 11.3: a hosted server also has a starting list built in, and accepts from its configuration only what follows from that one, step by step |
| The closed list of token types in the [machine-identities ADR](../adr/machine-identities.md) | SP15 adds `rk` |
| The list of `reason` values in [section 15 of the amendment proposals](./hosted-ga-amendments.md) | 13.4 adds `envelope_invalid` and `epoch_unknown` |
| KS3: two admins, or one with a recovery key, undo a cut-off | SP17: not while the end-of-contract path runs. OL3 points the same way: cancelling is "only by settling the contract", and the quorum "then undoes the cut-off". It does not say that the server refuses an earlier undo |
| MB12 and OL8: a contract end or a legal deletion order starts the end-of-contract path | An org has one path at a time. A second cause, a legal order included, cannot start while another path runs, also when that path is held or stalled (11.2) |
| MB14: the list of what stops a contract end does not mention a legal order | Such a path stops only when Hikyo records that the order was a mistake or was lifted (11.2) |
| SS4: removing access always proceeds | Before an org's first checkpoint after a restore, a removal is refused and has to be sent again (SP18) |
| MB15: a release never changes the key axis | After step 2, a release takes the org from `shred-pending` back to `cut-off` (11.2). It never opens a key |
| DU1: a `reason` comes only after the caller is authorized in the org | The envelope is checked before that, so its `reason` values come earlier (13.4) |

## 2. The open points of section 9.2, answered

The format questions of the first bullet are answered in sections 9 and 10.

### 2.1 MAC or hybrid signature for server rows and checkpoints

**SP1. An HMAC-SHA256 under a key derived from the org key.** Rows and checkpoints use different derived keys.

Reason: the only party that checks these records is a node, and every node already holds the org key. A signature would prove nothing more to that party, because whoever can open the org key could sign as well. A MAC over SHA-256 with a 256-bit key is not weakened by a quantum computer in a way that matters here, and costs 32 bytes instead of about 3.4 KB per row.

Rejected: `ed25519+mldsa65`. It would let someone without the org key verify. No such verifier exists at GA (SP2). If the post-GA unsealer or a witness needs one, that is a new suite beside this one, not a change to it.

Consequence: the word "signed" in BD8, RB2 and the GA specification means "authenticated by the server's MAC" for these records.

### 2.2 Whether clients can verify BD8 signatures

**SP2. No, not at GA.** A MAC cannot be checked without the key, and a client must never get the org key. RB9 already says so: the CLI compares the epoch, sequence and hash that the server reports, and nothing more.

What a client **can** verify: epoch keys, instance records and approver lists; that a policy chain is consistent in itself (section 9.1), and that a holder key belongs to a roster entry. It cannot verify that the chain is the right one. The chain's anchor is the genesis entry, and no client has the key that signed it. A server could show a whole invented chain to a client that has never seen the org's policy. A client that wants to know who may hold keys reads the policy, not the key holder list.

Rejected: publishing a verification key for BD8 rows. It needs SP1's rejected signature, and the key would come from the same server the client is trying to check.

### 2.3 Signing state changes while an org is cut off

The BD8 key comes from the org key, which cannot be opened during a cut-off. Two things break: new rows cannot be authenticated, and existing rows cannot be checked.

**SP3. One checkpoint format, two authenticators.** While the org's key state is not `open`, the org checkpoint is signed with the **node store-signing key** (`ed25519+mldsa65`), which is pinned in the instance configuration and does not depend on the org key. The checkpoint commits to every security row by hash, so nodes check rows against it without a MAC. The sequence keeps counting, so the floor works unchanged. The full rules are in section 11.

What such a checkpoint may change is a closed list: it can remove people and approvals, suspend the org or lift a suspension, and record the steps of a shred or of the end-of-contract path. It cannot add a key holder, an admin, a policy version or an environment change. An undo needs hybrid signatures of the org's own people (KS3), which nobody at Hikyo can make.

Reasons: removing a membership "always proceeds" (SS4), suspension and the shred steps happen in this state, and refusing them is not possible. The key exists already (RB8), and someone who can only write to the database does not have it.

Rejected:

- **A second MAC key per org under the master key alone.** Someone with the database and the root key could then forge state. That is exactly who a cut-off must stop.
- **A separate journal beside the checkpoint.** It needs its own ordering, floor and replay rules. A second format for the same facts is a second place to get them wrong.
- **Refusing all changes until the undo.** It breaks SS4 and KS4.

What it gives up: the store-signing key is one key per instance, not one per org. Someone who steals it **and** can write to the database and the store can mark any org cut off, and remove people from an org that is. They can also take back such a removal before the store has an entry that covers it, and write a chain that fails the check at the undo, which keeps the org cut off (11.2). They cannot open a value or undo a cut-off.

### 2.4 How a federated token travels

**SP4. Inside the transit envelope, as its own credential type** (section 13.2). A federated token sent as an ordinary `Authorization` header to a Sealed org is refused with `envelope_required`, before the token is verified.

Reasons:

- A captured token is worth stealing until it expires. In the envelope it is bound to one request and is unreadable to anyone who logs requests after TLS ends.
- One rule covers every machine credential, so the refusal and the client minimum (MV8) have no exception.
- The clients that federate with a Sealed org are Hikyo's own (the CLI and the Kubernetes operator), and both can seal.

Nothing else about federation changes. The token is validated exactly as before, its audience MUST equal `<instance origin>/orgs/<org id>` as the [hosted-service ADR](../adr/hosted-service.md) requires for a Sealed org, and it reaches only environments with unattended access (decision 11). The org in the envelope MUST be the org in the path.

Rejected: the ordinary header, on the ground that these tokens are short-lived. The binding is what lives long, but a captured token still opens every unattended environment it reaches until it expires.

Cost: a workflow that calls the API with `curl` and a platform token cannot use a Sealed org.

### 2.5 Whether Rekor accepts ML-DSA

**No, not for the entries we need. Checked in the source on 2026-12-22.**

| What | Accepts | Source |
| --- | --- | --- |
| Rekor v1, `hashedrekord` | RSA, ECDSA P-256, P-384 and P-521, Ed25519ph. The server's list of client algorithms also names pure Ed25519, but this entry type verifies with Ed25519ph. No file in the repository mentions ML-DSA | `rekor` at `aee3d3c`, `pkg/api/api.go`, `pkg/types/hashedrekord/v0.0.1/entry.go` |
| Rekor v2, `serve` mode | RSA PKCS#1 v1.5, the same ECDSA curves, Ed25519ph. ML-DSA is not in the list a server may be configured with | `rekor-tiles` at `90d3da2`, `internal/algorithmregistry/algorithmregistry.go`, `CLIENTS.md` |
| Rekor v2, `serve-identity` mode | ML-DSA-**44** only. Its README says "Unstable, do not use in production" | `rekor-tiles` at `90d3da2`, `README.md`, `pkg/types/identity_v1` |
| Sigstore's algorithm registry | Names ML-DSA-44, 65 and 87, marked "experimental" and "not yet fully functional" | `protobuf-specs` at `7b8eb99`, `sigstore_common.proto` |

**SP5.** The log entry is a `hashedrekord` over the SHA-512 digest of the complete signed record, signature container included, signed with **Ed25519ph** by a dedicated **log key** that the approver list names. The hybrid signatures stay beside the record.

This refines SY6, which said the log would hold the digest "with the Ed25519 half". That does not work literally: the Ed25519 half is a pure Ed25519 signature over other bytes, and neither Rekor version accepts it for this entry type. A separate key avoids using one key for two signature schemes. It also gives monitors one public key to search for, so a record that was signed but should not have been can be found.

The log key gives no authority. A record is valid because of its hybrid signatures. The next approver list and every instance record do need an entry made with it (12.2, 12.4). The log proof only shows that it was published. The log's own checkpoint signatures are classical, so a quantum attacker could forge proof of publication, not the record.

Not verified: that the public instances run these versions with these defaults. No entry was submitted.

### 2.6 What a reload does to an unlocked key origin

**SP6. It locks. The next open needs the passkey again.** This is a delegated recommendation. It **depends on the passkey test in [#1614](https://github.com/Hikyo-Org/Hikyo/issues/1614), which has not been run**, and which also decides whether a key origin exists at all.

Rules, for branch A and for branch B alike:

- The unlocked seed and everything derived from it live only in the memory of the page that unlocked them. They are never written to `sessionStorage`, `localStorage`, IndexedDB, a cookie, a service worker or a shared worker.
- Reloading, navigating away, closing, 15 idle minutes or 8 hours after the unlock all end the unlock (KC11).
- Under branch A the key-origin frame belongs to the app page, so reloading the app reloads the frame and locks it too.

Reason: keeping an 8-hour unlock across a reload means storing something that opens the seed without the passkey. That is the thing the passkey protects against, and it would sit on the disk of a shared or stolen machine.

Rejected: storing the unlocked state for the 8 hours, wrapped under a non-extractable WebCrypto key. Any script on that origin can use such a key, and the browser profile on disk then holds both parts.

Cost: a prompt after every reload. If the test shows that this is too much, the choice goes back to the owner together with H14A-wide.

## 3. What is not frozen

**Nothing in this document is frozen** before part 1 of the outside review is done (GL9, SY17, SY30). No data may be written in these formats that must stay readable.

Six of the decisions behind them were accepted by the owner on 2026-12-22, as the [confirmation list](./hosted-ga-owner-confirmations.md) words them: OC6, OC9, OC11, OC12, OC13 and OC14. These formats no longer wait for those six answers. What they still wait for is in the second table. The first table stays for the reviewers, because it shows what would change if one of the six were changed after all.

| Accepted | Formats that depend on it | What another answer would change |
| --- | --- | --- |
| **OC6** (instance signing key) | Instance record, approver list, epoch key statement, `instance` and `log` keys (section 12) | TLS alone: all of these go. The epoch key is served as `kem_public_key` and `epoch_key_id` without a signature. The transit envelope itself stays the same |
| **OC9** (fingerprint must be compared) | `fingerprint_compared` in the roster entry (9.1), the fingerprint display (6.3) | Optional: the value 0 becomes acceptable for a newcomer. The bytes stay the same, the acceptance rule changes |
| **OC11** (raw bearer tokens refused) | Credential types 3 and 4 in the transit payload, `envelope_required` (13) | Raw tokens accepted: type 3 stays for Hikyo's own clients, type 4 becomes optional, and a raw token needs a presenter of its own |
| **OC12** (signed org policy) | Org policy, roster, `removed` list, holder key registration (9), `policy_version` and `policy_hash` in the checkpoint (10.3), `policy_hash` and `recovery_key_id` in the genesis entry (10.5) | Server rows only: these go. The key holder list then has to carry the key hashes itself, and KS3 signatures need another source for the public keys |
| **OC13** (Hikyo's own signatures are hybrid) | Every record signed by an `instance`, `node-store`, `owner` or `co-approver` key: cut-off checkpoints, floor and genesis entries, pending requests, restore epoch, store carry-over, instance record, epoch key statement, shred confirmation, and the signature of a co-approver or reserve under a new approver list. Also `signing_key_id` and the approvers' public keys in the approver list | Ed25519 alone: suite `ed25519`, no ML-DSA key or signature field |
| **OC14** (audit copies sealed to a public key while cut off) | The cut-off form of an audit copy and the public half of the audit key (14) | No personal fields: a cut-off copy carries the commitment and an empty `sealed` field, and the audit key has no public half |

What the formats still wait for:

| Waiting for | Formats |
| --- | --- |
| Part 1 of the outside review (GL9, SY17, SY30) | **Everything in this document** |
| The passkey test, [#1614](https://github.com/Hikyo-Org/Hikyo/issues/1614) | Browser seed storage (15.3), SP6 |
| [Amendment proposals 1 and 3](./hosted-ga-amendments.md) being locked | Envelope kinds 10 to 19 (7.1), and everything that depends on the changed ADR text |
| An amendment to the machine-identities type list | The recovery key string (15.1) |
| The design for registering a recovery key's hash (15.1), before the outside review | The recovery key's registration (6.3) |
| The final HPKE and hybrid KEM RFCs (CH6) | A change becomes a new suite. The suite here stays readable |
| W10 and W14 | Provider pins, and the `consumers`, `destinations` and `issuer_bindings` lists of the policy (9.1) |
| OC28 (emergency end of an envelope version) | No bytes. It only decides when a version stops being accepted |

## 4. Encoding

### 4.1 Building blocks

```text
U8(n), U32(n), U64(n)   fixed-width unsigned integer, big-endian
LP(x)                   U32(length of x in bytes) || x
TUPLE(f1, ..., fn)      LP(f1) || ... || LP(fn)
LIST(i1, ..., in)       U32(n) || LP(i1) || ... || LP(in)
REC(label; f1, ..., fn) LP(label) || LP(f1) || ... || LP(fn)
H(x)                    SHA-256(x)
HEX(x)                  lowercase hexadecimal
```

`LP` is the length prefix that `internal/crypto` already uses. **Every** field is length-prefixed, integers included, so a parser needs no field-specific framing. This matches the associated data of the existing envelopes. The encrypted webhook writes integers in decimal instead. That format is unrelated and does not change.

A **label** is the ASCII string `hikyo/sealed/` + name + `/v1`. This document writes only the name: `REC(slot-info; ...)` starts with `LP("hikyo/sealed/slot-info/v1")`. A change to a record's fields, order or meaning needs a new version of its label.

### 4.2 Field types

| Type | Rule |
| --- | --- |
| `id` | 1 to 128 bytes from `A-Z a-z 0-9 . _ : -`. Compared byte for byte |
| `text` | 0 to 1024 bytes of valid UTF-8 without U+0000 to U+001F or U+007F. Compared byte for byte, never normalised |
| `u8`, `u32`, `u64` | Exactly 1, 4 or 8 bytes |
| `bool` | `u8` with the value 0 or 1 |
| `b32` | Exactly 32 bytes |
| `bytes` | Any bytes, within the limit given |
| `time` | `u64`, Unix seconds. `time_ms` is `u64`, Unix milliseconds |
| `T?` | `T`, or zero bytes for "absent". A present `text?` is never empty |
| `list` | A `LIST`. "Items `T`" gives the type of each item. `TUPLE(name type, ...)` is a `TUPLE` with those fields in that order |

### 4.3 Parsing

A parser MUST refuse:

- a length that runs past the end, or any byte left over after the last field, at every nesting level;
- an unknown label, or a label other than the one the caller expects;
- a wrong width, a `bool` above 1, an enum value that is not listed, or a value outside its type's rule;
- a list whose items are not in strictly ascending order, unless the field says otherwise. Items are compared byte by byte as encoded, **without** their own `LP` length. A shorter item that is the start of a longer one comes first. This also refuses exact duplicates. Where the table names a unique field, two items with the same value in it are refused too;
- anything above the limits in section 16, checked before allocating.

A value that parses has exactly one encoding, so a parser never needs to re-encode in order to compare. **Hashes, MACs and signatures are always taken over the received bytes, after a successful parse.**

Binary values in JSON are standard base64 with padding, canonical only.

### 4.4 Set digests

Several records commit to a set of rows. A set is a list of **leaves**, each a `REC`, sorted in strictly ascending order of their encoded bytes. The first field after the label is the row's id, and two leaves with the same id are refused.

```text
MTH([])        = H("")
MTH([d])       = H(0x00 || d)
MTH(D[0:n])    = H(0x01 || MTH(D[0:k]) || MTH(D[k:n])),  k = largest power of two below n
SET(name, D)   = H(REC(set; name, U64(n), MTH(D)))
```

`MTH` is the Merkle tree hash of [RFC 6962](https://www.rfc-editor.org/rfc/rfc6962), section 2.1. `SET` adds the name of the set and its size, so a digest of one kind of set never stands in for another. A node MAY keep inner hashes, but MUST be able to recompute the digest from the rows.

## 5. Algorithms

| Suite string | Meaning |
| --- | --- |
| `hpke-647a-0001-0003` | HPKE base mode. KEM `0x647a` (MLKEM768-X25519, also called X-Wing), KDF `0x0001` (HKDF-SHA256), AEAD `0x0003` (ChaCha20-Poly1305) |
| `ed25519+mldsa65` | Pure Ed25519 (RFC 8032) and pure ML-DSA-65 (FIPS 204), both over the same bytes. Both MUST verify |
| `hmac-sha256` | HMAC-SHA256, 32-byte key, full 32-byte tag |
| XChaCha20-Poly1305 | Envelope algorithm id 1, as today: 32-byte key, 24-byte random nonce, 16-byte tag |

- `HKDF(key, info) = HKDF-SHA256(IKM = key, salt = empty, info, L = 32)`, as `internal/crypto` does today. `key` is always 32 uniformly random bytes or an output of this function.
- **HPKE.** The KEM is the one in [draft-ietf-hpke-pq-05](https://datatracker.ietf.org/doc/draft-ietf-hpke-pq/05/), section on `MLKEM768-X25519`. The key schedule is RFC 9180, mode `0x00`. An encapsulated key is 1120 bytes, a public key 1216 bytes, a private key a 32-byte seed. Each HPKE context seals **exactly one** message. A sender never reuses an encapsulated key.
- A recipient MUST refuse an encapsulated key or public key of another length, an ML-KEM encapsulation key that fails the check of FIPS 203, and an all-zero X25519 result.
- Go's `crypto/hpke`, `crypto/mlkem`, `crypto/mldsa`, `crypto/ed25519`, `crypto/hkdf` and `crypto/hmac` implement all of this except XChaCha20-Poly1305, which comes from `golang.org/x/crypto` (CH5). Nothing here needs a primitive written by Hikyo.
- `crypto/hpke`'s one-call `Seal` and `Open` take no associated data. Records that bind everything in `info` use them. The transit envelope uses `NewSender` and `NewRecipient`.
- **Signing** uses the hedged ML-DSA mode. The deterministic mode is for test vectors only.
- **Randomness.** Keys, seeds, nonces and salts come from the operating system's generator. A failed or short read aborts. No nonce, salt or encapsulation is ever derived or supplied by a caller outside tests.
- A suite string is part of the bytes that are hashed, signed or used as `info`. A verifier decides which suite it requires from its own state, never from the presented record. An unknown suite is refused. A new suite is added beside this one, and a reader keeps the old one only as long as stored data needs it.

## 6. Keys

### 6.1 The server's keys

| Key | Size | Id | Made by | Stored as |
| --- | --- | --- | --- | --- |
| Master key | 32 | as today | | as today |
| Org key | 32 random | `oky_<uuid>`, `u32` version from 1 | Node, at org creation or rotation | Kind 12 under the master key, that record then wrapped twice (6.2) |
| Audit key | 32 random | `aky_<uuid>`, `u32` version from 1 | Node, at org creation | Kind 18 under the master key, wrapped twice the same way |
| Environment key | 32 random | `eky_<uuid>`, `u32` version from 1 | Node, during the request that creates or rotates it | Only in slots |
| Epoch key | 32-byte KEM seed | `ek_` + HEX(...), section 12.3 | Node | Kind 17 under the master key, in the unlogged table |
| Node store-signing key, instance signing key | Two 32-byte seeds each | 8.1 | Two-person ceremony. Opening them later does **not** need two people, see below | Under root custody, like the master key (RB8, IR11) |

**Root custody is not two-person control.** The owner keeps two of the three escrow shares of the root key (SY19, the owner's answer of 2026-12-22), and can rebuild that key alone. The backup key is split in the same way, as the owner accepted on the same day, so a backup will do as a copy of the database. With such a copy, the owner alone then opens everything under root custody: the master key, the instance signing key and the node store-signing keys. That lasts until someone else takes over a share.

The org key is never used directly. Each use has its own key:

```text
OrgSubkey(purpose) = HKDF(org key, REC(org-subkey; purpose, org_id, org_key_id, U32(org_key_version)))
purpose: "slot" | "personal-slot" | "field" | "row-mac" | "checkpoint-mac"

EnvSubkey(purpose) = HKDF(environment key, REC(env-subkey; purpose, org_id, project_id, env_id, env_key_id, U32(env_key_version)))
purpose: "seal" | "commitment"

AuditSubkey(purpose) = HKDF(audit key, REC(audit-subkey; purpose, org_id, audit_key_id, U32(audit_key_version)))
purpose: "fields" | "kem"
```

**Key commitment.** `EnvSubkey("commitment")` is stored in the environment record (10.2). After opening any slot, a node MUST recompute it and compare it in constant time **before** using the key. XChaCha20-Poly1305 and ChaCha20-Poly1305 do not commit to their key, so without this check two holders could be given slots that open to different keys. The commitment is an HKDF output of a random 256-bit key, so it tells a reader nothing useful about that key.

**The server wraps, never a client.** Slots are made by the node that has the environment key in memory. It checks the commitment first, so a hostile key holder cannot give another holder a slot with a different key.

**Digest keys.** Each environment has its own random `change_token` and `scanning_fingerprint` keys, sealed as kind 11. In a Sealed org they replace the instance-wide roots of the existing digests. The labels and inputs of those digests do not change. Every other digest that is keyed by the server today is derived from the `change_token` key with its own existing label, or is refused (PV7).

### 6.2 Custody wraps

The org key and the audit key are first sealed under the master key (kinds 12 and 18). That whole envelope is the plaintext for **both** key services, separately:

```text
wrapped_i = KeyService_i.Encrypt(custody key i, plaintext = envelope, associated data = HEX(H(REC(custody-aad;
              org_id, purpose, key_id, U32(key_version), provider))))
```

| `custody-wrap` | Type | Content |
| --- | --- | --- |
| `org_id` | `id` | |
| `purpose` | `text` | `org-key` or `audit-key` |
| `key_id` | `id` | `oky_...` or `aky_...` |
| `key_version` | `u32` | |
| `provider` | `id` | `ovhcloud` or `scaleway`. A self-hoster names their own |
| `key_reference` | `text` | The provider's name for the custody key |
| `ciphertext` | `bytes` | What the provider returned, unchanged, at most 4096 bytes |

- The kind 12 or 18 envelope MUST NOT be stored anywhere without a custody wrap, not even briefly (KS11.1).
- A wrap row is only a pointer. A node MUST check what it opens: the envelope's associated data binds the org, the key id and both versions. A wrap copied from another org therefore opens at the provider and then fails.
- The provider's associated data is an extra layer. Nothing here depends on a provider checking it. The value is 64 ASCII characters because one provider takes text and the other takes bytes (section 20).
- After unwrapping through one provider, a node does not compare with the other. A daily job does, and raises an alert when they differ.

**Rotating the org key** needs no customer. The node makes version n+1, wraps it under both custody keys, re-seals the outer layer of every slot, personal slot and org field, recomputes the row MACs, and writes a new checkpoint. Until the job is done, records under version n open with version n. Versions are never mixed within one record: the envelope header names its version.

### 6.3 Holder keys

A **holder seed** is 32 random bytes, made on the holder's device. A person has one seed per org (KC1, MK1). A recovery key is a seed of its own.

```text
HolderSubkey(purpose) = HKDF(seed, REC(holder-subkey; purpose, U8(role), org_id))
purpose: "kem" | "ed25519" | "mldsa65"          role: 1 = member, 2 = recovery

kem_seed     -> the 32-byte private key of KEM 0x647a, used as is
ed25519 seed -> RFC 8032 private key
mldsa65 seed -> the ML-DSA key generation seed (xi in FIPS 204)
```

The org id and the role are part of the derivation. The same seed used by mistake in two orgs, or as both a member and a recovery key, gives unrelated keys. The client therefore needs the org id before it can make a key. At org creation the server first returns the id that it reserved.

**SP7. The seed never leaves the holder's devices. A request carries only `kem_seed`.** That is the "holder key" that decision 4 says a credential presents. Everything a person or a recovery key signs is signed on the device.

Reason: H15 says that one captured key keeps opening what it holds. If the whole seed were sent, the same capture would also give the attacker the holder's signature, and with an admin's signature they could add their own key to the roster or undo a cut-off. HKDF is one-way, so `kem_seed` does not lead back to the seed.

Rejected: sending the seed and letting the server derive what it needs. It is simpler, and it defeats the reason SY2 gives for having the policy.

The public side is one record:

| `holder-key` | Type | Content |
| --- | --- | --- |
| `org_id` | `id` | |
| `role` | `u8` | 1 or 2 |
| `kem_suite` | `id` | `hpke-647a-0001-0003` |
| `kem_public_key` | `bytes` | 1216 bytes |
| `signature_suite` | `text` | `ed25519+mldsa65` |
| `ed25519_public_key` | `b32` | |
| `mldsa65_public_key` | `bytes` | 1952 bytes |

```text
holder_key_id = "hk_" || HEX(H(holder-key record))
```

The id therefore covers both public keys, the org and the role. A node MUST recompute it whenever it loads a key record.

**Fingerprint shown to people.** The first 20 bytes of `H(holder-key record)` in RFC 4648 base32, 32 characters, shown as eight groups of four. The two people compare all eight groups. A client that can compare by machine, for example from a QR code, MUST compare the full `holder_key_id`. An attacker who swaps a key must find a second key with the same 160 bits.

**Registering a key.** The holder signs this with the new key itself (8.1), which shows that they hold it and that they claim it for this account:

| `holder-key-registration` | Type | Content |
| --- | --- | --- |
| `org_id` | `id` | |
| `principal_id` | `id?` | The person. Absent for a recovery key |
| `holder_key_id` | `id` | |
| `issued_at` | `time` | |

Without it, someone could register another person's public key as their own and receive nothing, but confuse the roster. The signature proves possession of the signing half only. Nothing proves possession of the KEM half. A holder who registers a KEM key they cannot use locks only themself out.

## 7. Sealed envelopes and slots

### 7.1 Envelope kinds

Sealed records use the envelope that `internal/crypto` already has, unchanged:

```text
header = 0x01 || kind || 0x01 || LP(wrapping_key_id) || U32(wrapping_key_version) || LP(nonce)
record = header || XChaCha20-Poly1305(key, nonce, plaintext, AAD = header || LP(field1) || ... || LP(fieldn))
```

The kinds are new because MV1 requires that a Sealed org's rows carry only Sealed kinds, checked on the kind byte. Kinds 1 to 9 keep their meaning and are refused in a Sealed org's rows. The kind byte is part of the associated data, so these records need no label of their own.

| Kind | Name | Key | `wrapping_key_id`, version | Associated data fields, in order |
| --- | --- | --- | --- | --- |
| 10 | `sealed_value` | `EnvSubkey("seal")` | Environment key | `org_id`, `project_id`, `env_id`, `key_id`, `row_id`, `field_tag` |
| 11 | `sealed_field` | `EnvSubkey("seal")` | Environment key | `org_id`, `project_id`, `env_id`, `owner_table`, `owner_row_id`, `field_tag` |
| 12 | `org_key` | Master key | `master`, its version | `org_id`, `org_key_id`, `U32(org_key_version)`, `U32(master_key_version)` |
| 13 | `env_slot` | `OrgSubkey("slot")` | Org key | The slot context (7.2) |
| 14 | `token_slot` | Token slot key (7.2) | `slot_id`, 1 | The slot context (7.2) |
| 15 | `personal_slot` | `OrgSubkey("personal-slot")` | Org key | `org_id`, `project_id`, `env_id`, `key_id`, `row_id`, `owner_principal_id`, `holder_key_id` |
| 16 | `org_field` | `OrgSubkey("field")` | Org key | `org_id`, `project_id`, `owner_table`, `owner_row_id`, `field_tag` |
| 17 | `epoch_key` | Master key | `master`, its version | `instance_id`, `U64(epoch)`, `epoch_key_id`, `U32(master_key_version)` |
| 18 | `audit_key` | Master key | `master`, its version | `org_id`, `audit_key_id`, `U32(audit_key_version)`, `U32(master_key_version)` |
| 19 | `audit_fields` | `AuditSubkey("fields")` | Audit key | `org_id`, `event_id` |

- Kinds 10 and 11 cover everything the environment key seals: value, pending and snapshot rows (10), and transit key material, SSH CA keys and digest keys (11). `field_tag` tells the three value tables apart, as today.
- Kind 16 covers adapter credentials.
- A reader MUST require the exact kind, key id and version it expects, and take every associated data field from the row's own location, never from the record.
- Kind numbers become final when the encryption-model amendment locks them.

### 7.2 Slots

A slot holds one environment key version for one holder. The **slot context** is used in both layers:

```text
slot context = org_id, project_id, env_id, env_key_id, U32(env_key_version), slot_id, U8(slot_type), holder_id, holder_key_id
```

| `slot_type` | Holder | `holder_id` | `holder_key_id` | Inner record |
| --- | --- | --- | --- | --- |
| 1 | Member | Principal id | `hk_...` | HPKE |
| 2 | Recovery key | Its `hk_...` id | `hk_...` | HPKE |
| 3 | Service-account token | Credential id | absent | Kind 14 |
| 4 | Instance (decision 11) | `instance` | absent | The 32-byte environment key itself |

```text
stored slot = kind 13 envelope over the inner record, AAD fields = slot context

types 1, 2: inner = REC(hpke; "hpke-647a-0001-0003", enc, ct)
            enc, ct = HPKE.Seal(holder's kem_public_key, info = REC(slot-info; "hpke-647a-0001-0003", slot context...), aad = empty, environment key)

type 3:     inner = kind 14 envelope over the environment key, AAD fields = slot context
            key   = HKDF(token body, REC(token-slot-key; slot context...))
            token body = the 32 bytes that the base62 body of the token encodes

type 4:     inner = environment key
```

- **To open:** find the slot, check that it is in the committed slot set (10.2), open the outer layer, require the inner form that belongs to `slot_type`, open it, require exactly 32 bytes, check the key commitment.
- The type is in the outer associated data, so a slot of type 4 cannot be passed off as another type, or the other way around, without the org key.
- **Someone who has the org key** can remove the outer layer and put an inner record in another slot's place. The inner layer then refuses, because its context names the environment, version, slot and holder it was made for (ADR decision 3, property 3).
- A token's verifier is SHA-256 of the whole token string. The slot key is HKDF over the body. Neither helps to find the other.
- For types 1 and 2, `holder_key_id` MUST be effective (9.2) both when a slot is made and when it is opened.
- During an environment key rotation, slots of both versions exist. A new token gets one slot for each.

### 7.3 Personal slots

A personal value is sealed directly to its owner, without a key in between:

```text
stored = kind 15 envelope over REC(hpke; "hpke-647a-0001-0003", enc, ct)
enc, ct = HPKE.Seal(owner's kem_public_key, info = REC(personal-info; "hpke-647a-0001-0003",
            org_id, project_id, env_id, key_id, row_id, owner_principal_id, holder_key_id), aad = empty, value)
```

HPKE base mode does not say who sealed something. That is acceptable here: a row that the server did not write has no valid outer layer, and is not in the committed set.

Replacing a member key (MK4) re-seals each of the person's rows, with a new encapsulation for each.

## 8. Signatures and MACs

### 8.1 Hybrid signatures

A **payload** is a complete `REC`, so it starts with its own label.

```text
message   = REC(signature; "ed25519+mldsa65", LIST(signer key ids), payload)
context   = "hikyo/sealed/signature/v1"                                   (ML-DSA context string)
signed    = REC(signed; payload, LIST(TUPLE(key_id, "ed25519+mldsa65", ed25519 signature, mldsa65 signature), ...))
```

- Ed25519 and ML-DSA-65 sign the **same** `message`. The label is its first field, and also the ML-DSA context, as in the [encrypted webhook](./encrypted-webhook.md).
- Both lists follow the order rule of 4.3. Signer ids are unique and all have the same length, so the order is the same in both. Every signer signs a message that names **all** signers, so a record signed with two keys cannot be cut down to one, and one person's signature on their own cannot be used as half of a pair they did not know about.
- **Verifying.** The verifier first works out which keys must sign from its own state and the rules for that payload. Where a rule names one or more purposes, such as "an `owner` and a `co-approver`", and more than one key has such a purpose, any one key of each named purpose will do. Where it names a choice, such as "a `co-approver` or `reserve`", exactly one key of either will do. The verifier looks up the presented ids in its own list of keys, and refuses unless there are exactly the keys that the rule asks for. It then requires that the presented list names exactly those keys, in order, that both signatures of each verify, and that the lengths are exactly 64 and 3309 bytes. It never takes a public key from the signed container.
- **One failed half fails the record.** A verifier MUST NOT report which half failed.
- A signature of one algorithm on its own is never a valid `signed` record. An Ed25519 key of a hybrid pair is never used outside this format, and the log key (12.4) never inside it.

Ids of Hikyo's own signing keys bind the purpose, so a key cannot serve a second one:

```text
signing_key_id = "sk_" || HEX(H(REC(signing-key; purpose, "ed25519+mldsa65", ed25519_public_key, mldsa65_public_key)))
purpose: "instance" | "node-store" | "owner" | "co-approver" | "reserve"
```

| Payload | Must be signed by |
| --- | --- |
| `org-policy` | One holder key, by the rules of 9.1 |
| `holder-key-registration` | The key it registers |
| `org-action` | One holder key each, by the rules of 11.3 |
| `org-checkpoint` while keys are not open, `floor-entry`, `genesis-entry`, `pending-request` | `node-store` |
| `restore-epoch`, `store-carry-over`, `instance-record` | `owner` **and** `co-approver` |
| `shred-confirmation` | `co-approver` |
| `epoch-key` | `instance` |
| `approver-list` | The pinned release-recovery set, in its own format. As a step after another list, also one `co-approver` or `reserve` on the list **before** it (12.2). A `reserve` key signs nothing else |

### 8.2 MACs

```text
tag           = HMAC-SHA256(OrgSubkey(purpose), REC(mac-input; "hmac-sha256", org_key_id, U32(org_key_version), payload))
authenticated = REC(authenticated; payload, "hmac-sha256", org_key_id, U32(org_key_version), tag)
```

`purpose` is `row-mac` for security rows and the key holder list, and `checkpoint-mac` for org checkpoints. Tags are compared in constant time. The key id MUST be the org's. The version MUST be the current one. While an org key rotation runs, a **row** under the previous version is accepted too, and a checkpoint is not: the first checkpoint of the rotation is already under the new version.

### 8.3 Security rows

| `security-row` | Type | Content |
| --- | --- | --- |
| `org_id` | `id` | |
| `row_kind` | `id` | From the table below |
| `row_id` | `id` | |
| `row_version` | `u64` | From 1, plus one for every change |
| `fields` | `list` | Items `bytes`: the values of the kind's columns, each encoded by its own type, **in the order given**, not sorted |

| `row_kind` | `fields`, in order |
| --- | --- |
| `org-state` | `access` (`id`: `active` or `suspended`), `access_cause` (`text?`: a fixed code, never free text, because the ledger repeats it), `key_state` (`id`: `open`, `cut-off`, `shred-pending` or `shredded`), `state_changed_at` (`time`: when `key_state`, `shred_by`, `destroy_not_before` or an `end_` field last changed. For a change that a ledger entry calls for (11.4), the time of the checkpoint that makes it), `destroy_not_before` (`time?`: present exactly when `key_state` is `shred-pending` or `shredded`), `evidence` (`list` of `b32`: the hashes of the signed statements that led to that change, or of the ledger entry if there is no statement, or if a node finished the change from the entry (11.4); SP18 has the case of a restore), `end_cause` (`id?`: one of MB12's causes, or a legal order, while the end-of-contract path is past step 1), `end_epoch` and `end_sequence` (`u64?` each: the `restore_epoch` and `sequence` of the checkpoint that recorded step 1, or of the first checkpoint after a restore (SP18); present exactly when `end_cause` is), `shred_by` (`id?`: `org` after a `start-shred`, `contract` after step 2; present exactly when `key_state` is `shred-pending` or `shredded`) |
| `protection-mode` | `mode` (`id`: `sealed`) |
| `admin-role` | `principal_id` (`id`), `role` (`id`: the org role as the permission model names it), `granted_by` (`id`), `granted_at` (`time`) |
| `support-grant` | `grantee` (`id`), `scope` (`list` of `text`), `created_at` (`time`), `expires_at` (`time`) |
| `support-approval` | `grant_id` (`id`), `approver_principal_id` (`id`), `statement_hash` (`b32`), `approved_at` (`time`) |
| `audit-key` | `audit_key_id` (`id`), `audit_key_version` (`u32`), `kem_suite` (`id`), `kem_public_key` (`bytes`) |

A new kind, or a new column that has security meaning, needs a new entry here first. A node refuses a row kind that it does not know. Destinations, issuer bindings and consumers get their kinds with W14.

A row that verifies on its own can still be old. **A node MUST NOT act on a security row until it is also in the current checkpoint's `security_set`.**

## 9. The signed org policy and the key holder list

### 9.1 Signed org policy

An allowlist, signed by the org's own people (SY2).

| `org-policy` | Type | Content |
| --- | --- | --- |
| `org_id` | `id` | |
| `policy_version` | `u64` | From 1, plus one each time |
| `previous_policy_hash` | `b32?` | `H` of the previous `org-policy` payload. Absent only in version 1 |
| `protection_mode` | `id` | `sealed` |
| `roster` | `list` | Items `TUPLE(holder_key_id id, role u8, principal_id id?, may_sign bool, fingerprint_compared bool)`. `holder_key_id` is unique. No two members share a principal |
| `sign_in_methods` | `list` | Items `TUPLE(method id, provider_id id?, pin b32?)`. W10 defines what a pin covers |
| `consumers` | `list` | Items `TUPLE(consumer_id id, pin b32)`. MUST be empty until W14 defines it |
| `destinations` | `list` | Items `TUPLE(destination_id id, pin b32)`. MUST be empty until W14 defines it |
| `issuer_bindings` | `list` | Items `TUPLE(issuer_id id, pin b32)`. MUST be empty until W14 defines it |
| `issued_at` | `time` | |
| `signer_key_id` | `id` | The only signer |

- **SP8. The roster names a key by its `holder_key_id`**, which is a hash over both public keys. The keys themselves are in the key record. SY2 asks for "public encryption and signing keys" in the roster. The hash binds them just as firmly and keeps a policy for 500 people near 60 KB instead of 1.6 MB. The verifier MUST load the key record, recompute the id and use only those keys.
- **`may_sign`** marks who may sign the next version. SY2 says "an org admin whose own key is on the roster". Whether someone is an admin is a server row, so without this mark a verifier outside the server, or a thief of the server's keys, could count any member as an admin. The node requires both: the mark, and a current `admin-role` row. A recovery entry always has `may_sign = 1` and no `principal_id`.
- `policy_hash = H(org-policy payload)`.

**Every version.** Each member entry has a `principal_id`, and no two have the same. At least one entry has `may_sign = 1`.

**Accepting version 1.** The roster has the creator's member key with `may_sign = 1`, one or more recovery keys, and nothing else. `fingerprint_compared` is 0 everywhere, because nobody has compared anything yet. A recovery key in that same roster signs. Every entry has a key record with a valid registration. The policy proves nothing about who made it. What anchors it is the genesis entry, which holds its hash and is written before the org's first write.

**Accepting version n+1.** All of these MUST hold:

1. `org_id` and `protection_mode` are unchanged, `policy_version` is n+1 and `previous_policy_hash` is the hash of version n as the current checkpoint commits to it.
2. The signer is on the roster of version **n**, not only on that of n+1, is **effective** (9.2) whatever path of rule 3 applies, and the signature verifies.
3. One of these is true:
   - *Admin.* The signer is a member with `may_sign = 1` in version n and has a current `admin-role` row.
   - *Recovery.* The signer has role 2 in version n. SY2 allows this only when no admin is able to sign. A verifier cannot check that, so the node asks for the reason, records it, and alerts every admin.
   - *Replacing one's own key* (MK4). The signer has role 1. The two rosters are equal except for one entry: the signer's own is replaced by one with the same `role`, `principal_id` and `may_sign`, another `holder_key_id`, and `fingerprint_compared = 0`. Every other field of the policy is equal, except `issued_at`.
4. An entry whose `holder_key_id` is in version n too has the same `principal_id` there. An entry that is not in version n and does not come from a key replacement has `fingerprint_compared = 1`. For a new recovery key that means the fingerprint printed with it. The signer's client sets it only after the person confirmed the comparison (OC9). It is a statement by the signer. A client that lies cannot be caught, but the statement is signed and stays in the chain.
5. No entry has a `holder_key_id` that is in the key holder list's `removed` list. One exception: on the path *Replacing one's own key*, an entry that version n already has may stay, because that signer may not change other people's entries. It stays in `removed` too.
6. Every new entry has a key record with a valid registration for the same `principal_id`.

The client MUST show the signer what changes between the versions, taken from the two signed payloads and not from a server summary.

**The chain is kept.** Every version stays stored for as long as the org exists. So do the public `holder-key` records and registrations that it names, also after a person has left. Anyone with the genesis entry can walk it: from version 1, whose hash the genesis entry holds, checking at every step rule 1 against the previous payload, the roster and signature parts of rule 2, and the roster part of rule 3. Whether a signer was effective or an admin at the time cannot be checked outside the server. After a restore the chain may fork at the restored version. A walker accepts a fork only where a restore epoch explains it.

### 9.2 Key holder list

Who currently holds keys. The server writes it, authenticated as in 8.2.

| `key-holder-list` | Type | Content |
| --- | --- | --- |
| `org_id` | `id` | |
| `list_version` | `u64` | From 1, plus one for every change |
| `entries` | `list` | Items `TUPLE(holder_key_id id, role u8, principal_id id?)`. `holder_key_id` is unique |
| `removed` | `list` | Items `id`: holder key ids, each still on the roster of the current policy |

**Effective.** A holder key is effective if, and only if, it is in `entries`, **and** the current policy's roster has it with the same `role` and `principal_id`, **and** it is not in `removed`.

**SP9. Removing needs no signature. Undoing it does.** A key enters `entries` in the same change that accepts the first policy version that lists it. Removal takes the key out of `entries` and puts its id into `removed`. In the same change its slots go, and `rotation_due` is set on every environment where it was a holder (RB5). While the org is cut off, those two wait for the undo (11.2). The key is then not effective: the server MUST NOT move an id out of `removed` while the roster has it, and rule 5 makes the next admin's version drop it. When a new policy version no longer lists the key, its id leaves `removed`. If the key was not removed before, it leaves `entries` instead, and its slots go. That counts as a removal for `rotation_due`, except when people replace their own key without suspecting that it was captured (RB5). Coming back then needs a signature. Who may remove whom is the ADR's rule and does not change here: removing a key holder needs a holder key and is refused below two holders or one recovery key, and removing a membership always proceeds (decision 6 and SS4). A person who returns registers a new key, as MK5 already implies.

Without this list, a roster entry that nobody has cleaned up yet would let the server re-add someone who was removed, without any signature. This does not stop a server that ignores the rule. It makes doing so a visible break of a committed record.

Which environments a key opens is not in this list. That is the environment record's holder set.

## 10. Environment record, org checkpoint and rollback

### 10.1 Leaves of the sets

`sealed_hash` is `H` of the row's complete stored envelope.

| Set name | Leaf label | Leaf fields |
| --- | --- | --- |
| `holders` | `holder` | `holder_id` (`id`), `slot_type` (`u8`), `holder_key_id` (`id?`) |
| `slots` | `slot` | `slot_id` (`id`), `slot_type` (`u8`), `holder_id` (`id`), `holder_key_id` (`id?`), `env_key_version` (`u32`), `sealed_hash` (`b32`) |
| `values` | `value-row` | `row_id` (`id`), `key_id` (`id`), `sealed_hash` (`b32`) |
| `pending` | `pending-row` | `row_id` (`id`), `key_id` (`id`), `owner_id` (`id`), `operation` (`id`: `set` or `unset`), `staged_from_revision` (`u64`), `staged_from_entry` (`id?`), `source` (`id`), `secret` (`bool`), `material_secret` (`bool`), `sealed_hash` (`b32?`, absent for `unset`) |
| `snapshots` | `snapshot` | `snapshot_id` (`id`), `revision` (`u64`), `schema_revision` (`u64`), `payload_present` (`bool`), `parameter_contract_hash` (`b32`), `entries` (`b32`: the set below) |
| `snapshot-entries` | `snapshot-entry` | `row_id` (`id`), `key_id` (`id`), `key_name` (`text`), `classification` (`id`), `value_entry_id` (`id`), `sealed_hash` (`b32`) |
| `personal` | `personal-row` | `row_id` (`id`), `key_id` (`id`), `owner_principal_id` (`id`), `sealed_hash` (`b32`) |
| `key-material` | `key-material` | `row_id` (`id`), `material_kind` (`id`: `transit-key`, `ssh-ca-key` or `digest-key`), `sealed_hash` (`b32`) |
| `security` | `security-entry` | `row_id` (`id`), `row_kind` (`id`), `row_hash` (`b32`: `H` of the `security-row` payload) |
| `environments` | `environment-entry` | `env_id` (`id`), `record_hash` (`b32`: `H` of the `environment-record`) |

The last two are the sets of the org checkpoint. The others belong to one environment.

A column that changes what a reader does with a row, and that is not listed here, is not protected. Adding such a column to a table means adding it to the leaf, under a new label version.

### 10.2 Environment record

| `environment-record` | Type | Content |
| --- | --- | --- |
| `org_id`, `project_id`, `env_id` | `id` each | |
| `record_version` | `u64` | From 1, plus one for every change |
| `env_key_id` | `id` | |
| `key_versions` | `list` | Items `TUPLE(env_key_version u32, state u8, commitment b32)`. `env_key_version` is unique. State 1 is current, 2 is retiring. Exactly one is current, and it is the highest. At most two |
| `holders` | `b32` | Set digest |
| `slots` | `b32` | Set digest |
| `current_snapshot_id` | `id?` | Absent before the first publish. MUST be in `snapshots` |
| `snapshots` | `b32` | Set digest over every retained snapshot |
| `rotation_due` | `bool` | |
| `values`, `pending`, `personal`, `key_material` | `b32` each | Set digests, in this order |

- **SP10.** RB2 lists the key version, holder set, slot set, snapshot pointer, rotation-due flag, value rows, pending rows and other key material. This record also covers two things that RB2 does not name. *Snapshot entries:* a pointer alone would let someone who can write to the database delete a row from the current snapshot, and a workload would silently get one value fewer. *Personal values:* without them, an old personal value could be put back at any time, and H19 would be wrong for them.
- A new rotation starts only when no version is `retiring`. A version is dropped from `key_versions` once no row in any of the sets, retained snapshots included, is sealed under it, and its slots are deleted in the same change.
- A write that seals under an environment key MUST use the current version, and is refused when `rotation_due` is 1 (RB5, RB6). One exception: re-sealing an existing row from the retiring version to the current one goes on, because it adds nothing that the retiring version did not already protect. Without it, a removal during a rotation could never be followed by the next rotation.
- A new holder gets a slot for every version in `key_versions`. Rotating means: a new current version, slots under it for every effective holder, and `rotation_due` back to 0, in one change. A removal during a rotation sets the flag again. The running re-seal is then finished first, and the next rotation clears the flag.
- The record itself carries no MAC. It counts only through the checkpoint.

### 10.3 Org checkpoint

| `org-checkpoint` | Type | Content |
| --- | --- | --- |
| `instance_id` | `id` | |
| `org_id` | `id` | |
| `restore_epoch` | `u64` | 0 until the instance's first restore |
| `restore_epoch_hash` | `b32?` | `H` of the `restore-epoch` payload that opened this epoch. Absent only in epoch 0 |
| `sequence` | `u64` | From 1, plus one for every change |
| `org_key_id`, `org_key_version` | `id`, `u32` | The org key in use, or last used |
| `policy_version`, `policy_hash` | `u64`, `b32` | The current policy |
| `key_holder_list_hash` | `b32` | `H` of the `key-holder-list` payload |
| `security_set` | `b32` | Digest of the set `security`: every current security row |
| `environment_set` | `b32` | Digest of the set `environments`: every environment of the org |
| `key_state` | `id` | As in the `org-state` row. The two MUST be equal |
| `base_sequence` | `u64` | 0 while `key_state` is `open`, otherwise see 11.1 |
| `base_checkpoint_hash` | `b32?` | Absent while `key_state` is `open` |
| `previous_checkpoint_hash` | `b32?` | Absent while `key_state` is `open`. Otherwise the `checkpoint_hash` of the checkpoint just before this one (11.1) |
| `written_at` | `time` | |

`checkpoint_hash = H(org-checkpoint payload)`. It leaves out the authenticator, so it stays the same however the checkpoint was authenticated.

The authenticator follows from `key_state`: `open` requires the MAC of 8.2 (`checkpoint-mac`), anything else requires the `node-store` signature. A checkpoint with the other authenticator is refused.

Every change to a covered row writes a new checkpoint at `sequence + 1` in the **same transaction**. The writer MUST first check the checkpoint that it builds on, as in 10.6. Otherwise a node would authenticate rows that someone else had changed.

### 10.4 Floor entry

| `floor-entry` | Type | Content |
| --- | --- | --- |
| `instance_id`, `org_id` | `id` each | |
| `restore_epoch`, `sequence` | `u64` each | |
| `checkpoint_hash` | `b32` | |
| `key_state_open` | `bool` | 1 if the checkpoint has a MAC |
| `written_at` | `time` | Informative. Never used for ordering |

Signed by `node-store`. Object names in the store are for finding entries. What counts is the signed content, whose `org_id` and `instance_id` MUST match what was asked for.

- Order: by `restore_epoch`, then `sequence`. A **re-assertion** of a quiet org repeats the same triple with a new `written_at`.
- **Equivocation:** two valid entries with the same epoch and sequence and a different `checkpoint_hash`. The org is refused and an alert goes out.
- Before writing, the batch job checks the checkpoint's authenticator, its `org_id`, that it is not below the store's highest entry, and for a cut-off checkpoint the chain rules of 11.1. It never writes a lower one (RB3), except to repeat an entry that the store already has, as in the last point.
- **At once, not in the batch** (RB3): the entry for a change of the org state, a key holder, a holder of an environment (unattended consumers and adapter destinations included), an admin role, a support grant, the policy, the mode or `rotation_due`, for the rotation of an environment key, for the use of a recovery key, and for the first checkpoint after a restore. While `key_state` is not `open`, that is every checkpoint. If the store cannot be reached, the change stands and the entry follows. Until then the server shows the change as not yet secured.
- While `key_state` is not `open`, the batch job re-asserts **every** entry of the org from the base on, not only the latest, so that none of them passes the store's write-once retention (BD16) before the undo compares them.

### 10.5 Genesis entry

| `genesis-entry` | Type | Content |
| --- | --- | --- |
| `instance_id`, `org_id` | `id` each | |
| `restore_epoch` | `u64` | The instance's current one |
| `policy_hash` | `b32` | Of policy version 1 |
| `recovery_key_id` | `id` | The key that signed version 1 |
| `written_at` | `time` | |

Signed by `node-store`, written once, before the org's first write. It is a floor at (`restore_epoch`, 0). A second genesis entry for an org with other content is equivocation. An org that is in the database and has no genesis entry in the store is refused (RB8).

### 10.6 Accepting a checkpoint

The node reads the org's highest floor entry (cached for 60 seconds) and its own highest accepted (`restore_epoch`, `sequence`, `checkpoint_hash`). The **floor** is the higher of the two. If they have the same epoch and sequence and another hash, that is equivocation. The node MUST refuse the org when any of these is true:

1. The checkpoint does not parse, or its `instance_id` or `org_id` is wrong.
2. Its authenticator is wrong for its `key_state`, or does not verify.
3. It is below the floor, or equal in epoch and sequence with another hash.
4. Its `restore_epoch` is not the one opened by the newest valid restore epoch in the store, or `restore_epoch_hash` does not match it.
5. The policy, key holder list, security rows or environment records that the request uses are not the ones it commits to.
6. Any row that the request reads or changes is not in the matching set of the environment record.
7. `key_state` is not `open` and the request needs the org key.

A node with neither a store entry nor its own mark for an org refuses it. If the store cannot be reached, a node goes on with its own mark for at most 1 hour (RB4).

**Taking access away does not wait for the store.** This is about a cut-off, a suspension, and the removal of a membership, an admin role or a key holder (RB4, SS4, KS6).

- A node **with** a mark still makes these changes after that hour. It checks the checkpoint that it builds on against its own mark, however old, and serves nothing else.
- A node **without** a mark cannot tell whether the database was put back. If it wrote a checkpoint, it could hide that. It stores a `pending-request` in the database instead, signed by `node-store`. The server shows the change as not yet complete.
- **Checked once.** The node checks the change on receipt: a statement (11.3) against the rows of the newest checkpoint in the database, and the rules of 11.2 as if the requests that are already pending had been applied. For a tripwire it checks that the org opted in (KS10). Storing a request takes the same lock on the org as writing a checkpoint. If another checkpoint was written first, the node starts again with that one.
- **In this order, while the ledger can be reached:** the ledger entry, for a cut-off or a suspension; the pending request; and for a cut-off, dropping the cached key and disabling the custody keys. While it cannot, a cut-off does not wait for its entry, and disabling a key never does. 11.4 says what W9 must add for that.
- **Applied together.** Every request path reads pending requests together with the org state (KS5). The first node that has a mark, or can read the store, applies them before it serves the org again: the **next** checkpoint contains all that name the checkpoint before it, and what the ledger calls for (11.4). A cut-off also deletes the support rows (11.2). The node verifies the signature and the checkpoint hash, and does not check the statement again. A long outage therefore does not make a request expire. The order does not matter, because each request only takes something away and they were checked together. A row or a list that several of them change gets one new version. Of two suspensions, the later `access` entry in the ledger counts.
- **A MAC that cannot be checked.** The custody keys may already be disabled when a node writes the checkpoint that takes `key_state` away from `open`: after a pending cut-off, or when the node finishes a cut-off from the ledger. The node then checks the rest of the list above, and leaves the MAC of the checkpoint before it to the undo (11.2), as after a restore (10.7). The org is refused either way.
- A pending request that names any other checkpoint is refused, and one that is still there after a restore is dropped. An old one can therefore not be used again. The ledger keeps a cut-off and a suspension, except a cut-off whose late entry was not written yet (11.4). A removal has to be made again (10.7).
- Someone who can only write to the database cannot make a pending request. They can delete one, for as long as the outage lasts (A4). A deleted cut-off or suspension is made again from the ledger, once that has the entry (11.4). A deleted removal is lost, and the server no longer shows it as asked for.
- **Everything else.** `undo-cut-off`, `start-shred` and both steps of a contract end are never pending. A node that may not go on without the store refuses them, and they can be sent again while the statements are valid. A cancel, and a release, a withdrawal or a stop, are taken at once: the node writes the ledger entry, and for a cancel it asks the key services (SP19). A node that may write a checkpoint makes the change in the database later (11.4).

| `pending-request` | Type | Content |
| --- | --- | --- |
| `instance_id`, `org_id` | `id` each | |
| `checkpoint_hash` | `b32` | The newest checkpoint in the database when the request was stored |
| `change` | `id` | `cut-off`, `suspend`, `remove-membership`, `remove-admin-role` or `remove-key-holder` |
| `subject` | `id?` | The principal id, `row_id` or holder key id that goes. Absent for `cut-off` and `suspend` |
| `statements` | `list` | Items `b32`: `H` of the admin's `org-action` for a `cut-off`, which is stored beside it. Empty for a tripwire and for every other change |
| `cause` | `text?` | The `access_cause` (8.3). Present exactly for `suspend` |
| `requested_by` | `id?` | Absent for a tripwire |
| `received_at` | `time` | |

A request that reads a **set**, such as a delivery fetch, checks the digest over the whole set. Checking only the rows that it found would miss a deleted one.

### 10.7 Restore epoch

| `restore-epoch` | Type | Content |
| --- | --- | --- |
| `instance_id` | `id` | |
| `new_epoch` | `u64` | The previous epoch plus 1 |
| `previous_statement_hash` | `b32?` | `H` of the previous `restore-epoch` payload. Absent for epoch 1 |
| `backup_reference` | `text` | Which backup was restored |
| `restored_to` | `time` | |
| `orgs` | `list` | Items `TUPLE(org_id id, restore_epoch u64, sequence u64, checkpoint_hash b32)`. `org_id` is unique. What the restored database holds |
| `lost_orgs` | `list` | Items `id`: orgs with a genesis entry that are not in the restored database |
| `issued_at` | `time` | |

Signed by `owner` and `co-approver`. Their two keys are pinned in the instance configuration itself (RB8). It is one key each, so only the person who was named for this task can sign as the co-approver. They are **not** taken from the approver list (12.2), so who signs that list makes no difference here. Someone who can change the configuration can change them (A14). Kept in the store.

- `orgs` and `lost_orgs` together MUST name every org with a genesis entry. An org in neither is refused.
- **First checkpoint of the new epoch.** For each org in `orgs`, a node checks that the database's checkpoint has exactly the epoch, sequence and hash named, and that its authenticator verifies. The next point has the one case in which a MAC cannot be checked. It then writes a checkpoint with `new_epoch`, `sequence + 1` and the statement's hash. Every other checkpoint from an older epoch is refused from then on, including valid ones from the abandoned timeline.
- **If the org was cut off after the backup was made,** the erasure ledger replays the cut-off (OL11) and the org key does not open. The node then relies on the hash in the signed `restore-epoch`. It checks the MAC when an undo opens the org key again, and its first checkpoint is a cut-off checkpoint whose base is the restored one.
- **If the restored checkpoint is itself a cut-off checkpoint,** its base stays the base, and the first checkpoint of the new epoch names the restored one as the one before it. SP18 says what happens to a shred or an end-of-contract path (11.2).
- **A restore also brings back** people, admins and keys that were removed after the backup was made, and a `removed` list from that time. Nothing here can tell. The notice to every org (RB7) MUST say so, and removals have to be made again. Only the erasure of a member is replayed from the ledger (OL11).
- A new restore epoch must be exactly one higher than the last. Two valid statements for one epoch are equivocation, and the instance refuses every Sealed org.

**Moving the store** (RB8) uses `store-carry-over`, signed by the same two:

| `store-carry-over` | Type | Content |
| --- | --- | --- |
| `instance_id` | `id` | |
| `old_store`, `new_store` | `text` each | The locations, as in the instance configuration |
| `restore_epoch` | `u64` | The current one |
| `orgs` | `list` | Items `TUPLE(org_id id, restore_epoch u64, sequence u64, checkpoint_hash b32, genesis_hash b32)`. `org_id` is unique |
| `issued_at` | `time` | |

A node that is configured with `new_store` accepts it only with this statement. Each org's floor there starts at the values listed.

### 10.8 What the CLI remembers

With every response about a Sealed org, the server reports `restore_epoch`, `sequence`, `checkpoint_hash`, and for an environment `record_version` and `H(environment-record)`. The CLI keeps the highest per org and per environment. It refuses a lower value, and one that is equal with another hash (RB9). A higher epoch comes with the hash of the restore epoch and this org's own entry in it, and the CLI tells the user. The server MUST NOT show the whole statement, because it names every org on the instance. The CLI does **not** check the signatures on it at GA.

This helps only against a server that reports honestly. A hostile server can report whatever it likes.

## 11. Cut-off and shred

### 11.1 Cut-off checkpoints (SP3)

The **base** is the last checkpoint with `key_state = open`. `base_sequence` and `base_checkpoint_hash` name it, and stay the same in every checkpoint until the org key opens again.

A cut-off checkpoint is valid only if all of these hold:

1. It is signed by `node-store`, and `key_state` is `cut-off`, `shred-pending` or `shredded`.
2. The store has no floor entry with `key_state_open = 1` in this epoch with a sequence above `base_sequence`. If it has one for `base_sequence` itself, the hashes are equal. After a restore, the base may be the restored checkpoint of the older epoch.
3. `policy_version`, `policy_hash`, `environment_set`, `org_key_id` and `org_key_version` are equal to the base's.
4. Its `sequence` is one above that of the checkpoint that `previous_checkpoint_hash` names. For the first cut-off checkpoint that is the base. For every later one it is a cut-off checkpoint with the same `base_sequence` and `base_checkpoint_hash`.
5. Its security rows and key holder list differ from those of **the checkpoint before it** only by the changes in 11.2.

Comparing with the base alone is not enough. A later checkpoint could then undo a removal: it would look the same as the base.

**The chain.** The checkpoints from the base on form a chain by hash.

- The node keeps the payload of every checkpoint in it, and every version of the rows and the key holder list that they commit to, until the org key is open again or the shred is final.
- Before a node accepts a cut-off checkpoint, it checks rules 1 to 5 for every step after the last one that it has already accepted, or after the base.
- The floor (10.6) MUST be on that chain. If the store's highest entry, or the node's own mark, has a sequence between the base and this checkpoint and names another hash than the chain does, that is equivocation. The org is refused and an alert goes out.
- **An entry covers everything before it,** because its hash commits to the whole chain. A sequence without an entry of its own is therefore normal: an outage or a crash can leave several checkpoints under one entry. Only checkpoints above the highest entry are not covered.
- The chain may cross a restore epoch, only at a checkpoint that the `restore-epoch` statement names. Entries of the older epoch above that sequence belong to the abandoned timeline and are never compared, also not at the undo (11.2).

While cut off, a node checks security rows by their hash in `security_set`. Rows that change are stored without a MAC.

### 11.2 Changes allowed while keys are not open

| Change | Needs |
| --- | --- |
| `access` to `suspended` or back, or `access_cause` | As when open (SA11, MB6). The row's other fields do not change |
| Deleting **every** `support-grant` and `support-approval` row | MUST happen in the first cut-off checkpoint (KS2, S12) |
| Deleting an `admin-role` row | As when open |
| Moving a key from `entries` to `removed` in the key holder list | As when open |
| `key_state` from `open` to `cut-off` | An admin's statement, an opted-in tripwire (KS10), or a shred confirmation with step 1 |
| `key_state` from `open` or `cut-off` to `shred-pending` | A quorum for `start-shred`, or, from `cut-off` only, a shred confirmation with step 2 while `end_cause` is present |
| `key_state` from `shred-pending` to `cut-off` | If `shred_by` is `org`: a quorum for `cancel-shred`. If it is `contract`: a release, a withdrawal or a stop that counts for this cause (MB13 to MB15). The key services come first (SP19). In the second case the `end_` fields go in the same change |
| `end_cause`, `end_epoch` and `end_sequence` from absent to present | A shred confirmation with step 1. If the org was already cut off, `key_state` stays `cut-off`. Refused while it is `shred-pending`. The other two name the checkpoint that makes this change |
| `end_cause`, `end_epoch` and `end_sequence` from present to absent | A release, a withdrawal or a stop that MB14 allows for this cause. `key_state` never becomes `open` by it (GL115) |
| `key_state` from `shred-pending` to `shredded` | Each key service confirmed the destruction, or its key counts as lost (SP19) |
| Any of the changes above that a ledger entry calls for and the row does not have yet | The entry (11.4) |
| Any field of `org-state`, in the first checkpoint after a restore | SP18. The walk compares it with the ledger entries that name a checkpoint of an older epoch (11.4) |

`shred_by` is set when `key_state` becomes `shred-pending`, stays the same through `shredded`, and goes when the org is `cut-off` again. `end_cause`, `end_epoch` and `end_sequence` stay the same while they are present. `state_changed_at`, `destroy_not_before` and `evidence` change only together with one of these fields or `key_state`. While `shred_by` is `contract`, `end_cause` is present. The first checkpoint after a restore sets all these fields as SP18 says.

**No support while keys are off.** A checkpoint whose `key_state` is not `open` is refused if its rows include a `support-grant` or a `support-approval`. No such row can be added, and `approve-support` is refused. After the undo, support needs a new request and a new approval.

Everything else is refused, including any new row and any change of the last admin (SS18, SS26). A key holder who is not leaving the org cannot be removed below two holders or one recovery key, as when open. Removing a membership proceeds (SS4), even if nobody is left who can sign. No quorum can then form, and the org stays cut off. The server MUST say so before it removes the last admin who can sign. Adding someone, changing the policy, and any write that needs an environment key wait for the undo.

**A key state never destroys anything by itself.** Before a node enables a custody key again, or asks a key service to destroy one, it MUST verify the signed statements behind that step itself: the quorum of 11.3, or the co-approver's confirmations. It checks them against the policy that the base commits to and the state rows they name. The rows and statements stay stored until the org is open again or shredded. A ledger entry is never enough to enable a key or to ask for its destruction (11.4). It is enough to go on with a cancel, which does neither. Otherwise someone with the store-signing key could write `shred-pending` and let the service destroy an org's keys for them.

**When destruction is requested.**

- *A shred by the org (KS4).* The node asks both key services right away to destroy every custody key of the org that a `key-made` names (11.4), 7 days ahead. `destroy_not_before` is the time of the start plus 7 days. A `cancel-shred` that the node receives before that time withdraws both requests (SP19). One that comes later is refused, and the key services are not asked: the shred is final (KS4).
- *Every request* goes out under the lock on the org, after the checkpoint with `shred-pending` and its statements are stored, and after a `destruction-asked` entry for that service. While a cancel is under way (SP19), the node writes no such entry and sends nothing. So a release or a cancel that comes before the request always wins (MB15).
- *If the node stops halfway,* the next one verifies the stored statements again, asks each key service what it has, and sends a request that is missing and due. The time in the statements counts only when a node accepts them, not here.
- *If the statements no longer count,* because of a restore (SP18), a node cannot send a missing request. The org stays `shred-pending`. An alert goes out every day, and every admin is told, and on the end-of-contract path the co-approver as well. New statements that name the current `org-state` row let the node send it: a `start-shred`, or, while `end_cause` is present and after `destroy_not_before`, a confirmation of step 2. Either will do, whoever started the shred. They change nothing in the row, and no waiting time starts again. The ledger gets `shred-confirmed-again`. While a cancel is under way, no request is missing, and both are refused, except in the last line of the table in SP19.
- *The end of a contract (MB13, SY18).* Step 1 cuts the org off, or finds it cut off already, and sets `end_cause`. The keys stay disabled. Step 2 takes an org from `cut-off` to `shred-pending`. It is accepted only while `end_cause` is present and equal to the confirmation's `cause`, and no earlier than 7 days after the store received its first floor entry at or above (`end_epoch`, `end_sequence`), in the order of 10.4: the epoch first, then the sequence. The epoch matters, because an abandoned timeline can have left older entries with higher sequences. `destroy_not_before` is then the time of acceptance plus 15 minutes. The node asks for destruction no earlier than that. The provider's own delay comes on top. A step 2 that is sent again while the org is `shred-pending` only stands in for statements that no longer count, as above, and does not wait 7 days.
- *One path at a time.* An org has at most one end-of-contract path. A path runs while the ledger has a `path-started` and no `path-ended` after it, also when it is held or stalled, until the org is `shredded`. While one runs, the instance refuses to start another, for a legal order as well. It writes nothing to the ledger and names the running path. Whoever has the second cause keeps it, and starts its path after the first has ended. When a path ends, the people who may start one are told.

  **Open, for a lawyer:** may a legal deletion order wait like this, also behind a path that Hikyo cannot stop itself, such as a customer's own termination that is held? It is question 14 in the [DPA draft](../research/hosted-dpa-content.md#10-questions-for-counsel-in-one-place). If it may not wait, the order would take over the running path: the ledger would record the new cause, step 1 and the days already waited would still count, and a release, a withdrawal or a stop for the old cause would no longer count. `end_cause` would then have to be allowed to change, which the table above and the vectors refuse today. A cancel that is already under way would decide only about the keys, so the `end_` fields would have to stay after it, and a new step 2 would be needed.
- *A release, a withdrawal or a stop* counts only if MB14 allows it for the cause of the running path. For a legal order, that is only Hikyo's record that the order was a mistake or was lifted. Otherwise it changes nothing about the path, and nothing about the path is written to the ledger. A release for a paid invoice lifts the billing suspension on receipt in every case (MB15), with its own `access` entry. On an org that is `shredded`, all three are refused. One that counts clears the three `end_` fields. An earlier confirmation then no longer fits the state, because it names the old row's version and hash. If `shred_by` is `contract`, the org goes back to `cut-off` in the same change. In that case it is a cancel, also after `destroy_not_before`. It always succeeds if no key service was asked yet, and otherwise if one can still cancel (MB15, GL114, SP19). Nobody signs a release. Someone who forges one can delay a destruction, or let the org's own quorum undo the cut-off before it has settled. They cannot open a key or have one destroyed.
- **SP17.** `undo-cut-off` is refused while `end_cause` is present. Otherwise the org's own people could stop the path without settling. A `start-shred` is still allowed, because the org may always delete itself (KS4). Its window and its `cancel-shred` then follow KS4, and a release does not change them.
- **SP18. After a restore.** The first checkpoint of the new epoch comes before any other. Only a cut-off, a suspension, a `cancel-shred`, and a release, a withdrawal or a stop can be taken before it. Everything else is refused, and can be sent again after it. The node judges them against the state that SP18 gives at that moment, not against the restored row, and does not change the row yet. Only a statement names the restored row, because the signers see no other, and as its `restore_epoch` the `new_epoch` of this restore. The ledger entries name the restored checkpoint, so SP18 uses them as well. Statements and confirmations name the `restore_epoch`, so none from before the restore counts. What they had led to comes from the erasure ledger (11.4), not from the restored rows. That checkpoint records it. `key_state` is the first of these that fits:
  1. `shredded`, if the ledger has `keys-destroyed`. `shred_by` and `destroy_not_before` are as in case 2. The replay then deletes the org (OL11).
  2. `shred-pending`, if the ledger has a `destruction-asked` and no `cancel-done` after it, or if a cancel is under way (SP19). `shred_by` and `destroy_not_before` come from the latest `shred-started`. The cancel then goes on.
  3. `cut-off`, if the restored row is not `open`, if the ledger has a `cut-off` after the restored checkpoint, or if the `end_` fields are present by the rule below. This includes an org whose undo came after the backup: it needs a new quorum. It also includes a shred for which no key service was asked yet. The admins, or the co-approver, are told that it has to be started again.
  4. `open` otherwise, with a MAC checkpoint as in 10.7.

  The `end_` fields do not depend on that. They are present if the ledger has a `step-1` and no `path-ended` after it. So an undo is still refused (SP17, OL3). `end_cause` comes from the latest `step-1`. `end_epoch` and `end_sequence` name this first checkpoint. So the 7 days before step 2 start again, no old entry in the store can shorten them, and an old confirmation of step 2 does not count. Step 1 is not confirmed again, because the ledger has it. The node also deletes the wraps of every key that a `key-dropped` names.

  `access` and `access_cause` come from the latest `access` entry, if there is one. If `key_state`, `shred_by`, `destroy_not_before` or an `end_` field differs from the restored row, `state_changed_at` is the time of this checkpoint, and `evidence` is `H` of the `restore-epoch` payload followed by the hashes of the ledger entries that were used. Otherwise both stay as restored. A path that is still in its 30 days of notice has no step 1 and touches none of these fields.
- **SP19. When a cancel counts, and when a key is lost.** The two key services can answer differently, and either custody key alone opens the org key (6.2, KS9). A **cancel** is a `cancel-shred` while `shred_by` is `org`, or a release, a withdrawal or a stop that counts (above) while it is `contract`. It never enables a key. It is **under way** from its `cancel-requested` until a `cancel-done` or a `cancel-ended`.
  - *On receipt.* The node checks it once and writes `cancel-requested`. Everything later rests on that entry, also when the statements have expired or a restore came in between. The node asks both key services at once, and again until they answer.
  - *The answers.* A service may hold more than one custody key of the org. What counts is the newest one there, by the `key-made` entries (11.4). A request or a cancel is about all of them. A key that its service reports as not existing counts as destroyed, here and at the end of a shred. A service **confirms** when it has cancelled, when it has no request, or when it was not **asked in this shred**: the ledger has no `destruction-asked` for it after the latest `cancel-done`, or none at all. Then nothing needs to be cancelled there. The key is **gone** when its service says that it cannot cancel, or that the key is destroyed. It is also gone if a `key-dropped` names it, whatever the service answers. It is **lost** when the service gives no answer at all until `destroy_not_before` plus `destruction_delay`. That is the longest time that this provider takes between the date in a request and the destruction. It is pinned per provider in the instance configuration. An alert goes out.

  | The services | What happens |
  | --- | --- |
  | At least one confirms. The other confirms, or its key is gone or lost | The ledger gets `cancel-done`, a `key-dropped` for a key that is gone or lost, and for a contract shred `path-ended`. The org goes back to `cut-off`. The key that is left stays disabled. The node deletes the wraps of a key that is gone or lost, and keeps only its name at the provider |
  | One or both have not answered, and the key is not lost yet | The org stays `shred-pending`, and the node goes on asking |
  | Both keys are gone | The cancel came too late. The ledger gets `cancel-ended`. Whoever cancelled is told, a release does not clear the `end_` fields, and the shred goes on |
  | None confirms, and one or both keys are lost | The org stays `shred-pending`, and the node goes on asking. An org with a cancel is never deleted because of silence. If the service comes back, its answer decides. The org's quorum, and nobody else, can also give up the cancel with a new `start-shred`, whoever started the shred. It names the current row and changes nothing in it. The ledger gets `cancel-ended` and `shred-confirmed-again`, and the end of a shred follows |

  - *The end of a shred* without a cancel, or whose cancel came too late: the org becomes `shredded` when each service was asked in this shred, and has confirmed the destruction, or has not confirmed it by the time above and no longer answers. A service confirms it when it reports every key that a `key-made` names there as destroyed. The silence of a service that was never asked does not count. The receipt names a key whose destruction nobody confirmed. Its wraps go with the org's rows, and leave the backups with them (OL4).
  - *Fewer than two keys.* An org key and an audit key whose wrap at one service is missing are wrapped again there, under a **new** custody key, as soon as the org is open and that service can be reached. The ledger gets `key-made` first. Until then an alert goes out every day, and the admins see that one key service holds the only key. The old key stays disabled, and goes with the org's other keys at a later shred.

**Turning keys off.** This is the order while the ledger can be reached. 11.4 says what W9 must add for the time when it cannot. For a cut-off, the node writes the ledger entry (11.4), then the org state and the first cut-off checkpoint, without any support row, in one transaction (KS5, 10.3), and drops the cached key. It then writes the floor entry and disables every custody key that has a wrap. If it stops halfway, the next node repeats the remaining steps. If the store cannot be reached, the custody keys are disabled all the same, and the floor entry follows later (10.6 has the case of a node without a mark). The org is refused either way.

**Turning keys on again.** After a valid undo, the node reads **every** entry of the org in the store from the base on, not only the highest, and walks the chain:

1. every step from the base to the newest checkpoint follows rules 1 to 5;
2. every entry in the store names the hash that the chain has at its epoch and sequence. An entry above the newest checkpoint is a failure too. Entries of an abandoned timeline do not count (11.1).

If the newest checkpoint has no entry yet, the node writes it now, after the walk and not before. If the store cannot be reached, the undo is refused, and the same statements can be sent again while they are valid. Only then does the node write `undo` to the ledger and enable the custody keys that have a wrap. If one of the two services cannot be reached or cannot enable its key, the undo goes on with the other. The node opens the org key and checks the base checkpoint's **MAC**. It then authenticates the rows again and writes a MAC checkpoint with the next sequence. If it could not enable one of the keys, it writes `key-dropped` to the ledger after all checks have passed and before this checkpoint, and deletes that key's wraps in the same transaction as the checkpoint (SP19). If a check fails, or it could enable neither key, it writes a new `cut-off` to the ledger, disables the custody keys again and raises an alert. It holds the lock on the org from the `undo` entry until one of these two ends.

*If it stops halfway,* the row is not `open` and the ledger has an `undo` that is later than any `cut-off`. The next node that gets the lock writes a new `cut-off` to the ledger, disables the custody keys, and raises an alert. The row has not changed, so the same statements can be sent again while they are valid. A key that was already dropped stays dropped.

*If the org is `open` and a key service says that a key with a wrap is disabled,* the cached key is dropped and the org is refused (KS6). If the ledger has a cut-off that was not finished, the node finishes it (11.4). Otherwise an alert goes out, and the org stays refused until someone with access to the key service has found out why. The node MUST NOT enable the key, because it has no statement for that.

*If the walk, the base's MAC or the check of the rows fails,* no quorum of the org can repair it. The org stays cut off until the instance is restored to a backup from before the first bad step (10.7). That is a restore of **every** org on the instance, because a restore of one org comes only after GA (OL5). Owner and co-approver decide whether it is worth that. The owner accepted on 2026-12-22 that this is the only repair at launch (SY30). If no backup is old enough, there is no repair at launch: backups are normally gone after 35 days, and a cut-off can last longer. Section 19 asks the outside reviewers for a gentler one.

What this finds: a step that 11.2 does not allow, also when a later step hides it, and a chain that was written again after the store had an entry for the first one. The store keeps what it once received, so whoever writes a second chain cannot remove the entry that contradicts it. What it does **not** find:

- *A forged removal,* because removals are allowed. A person whose key or admin role was removed during a cut-off stays removed after it.
- *A removal that no entry covers yet.* That takes the store-signing key, database write, and the time before the store has an entry that covers the removal. This is short as a rule, but it includes the whole of a store outage, because changes go on during one (10.6).

In the MAC checkpoint after the undo, the node deletes the slots of every key that was removed and of every token that was revoked since the base, and sets `rotation_due` on every environment where such a key was a holder (RB5). It could not do that earlier, because the environment records may not change during a cut-off.

### 11.3 Statements by the org's people

| `org-action` | Type | Content |
| --- | --- | --- |
| `org_id` | `id` | |
| `action` | `id` | `cut-off`, `undo-cut-off`, `start-shred`, `cancel-shred` or `approve-support` |
| `subject` | `id?` | The grant id for `approve-support`, otherwise absent |
| `restore_epoch` | `u64` | |
| `state_version` | `u64` | `row_version` of the `org-state` row that the signer saw |
| `subject_hash` | `b32` | `H` of that `org-state` row's payload. For `approve-support`, of the `support-grant` row's |
| `issued_at`, `expires_at` | `time` each | At most 7 days apart |
| `signer_key_id` | `id` | |

Each person signs a statement of their own, on their own device. A quorum is a set of statements with the same `org_id`, `action`, `subject`, `restore_epoch`, `state_version` and `subject_hash`, all within their time: `issued_at` is at most 5 minutes ahead of the node's clock, and `expires_at` has not passed.

| Action | Statements needed |
| --- | --- |
| `cut-off` | One admin, with or without `may_sign` (KS2). None when an opted-in tripwire triggers it (KS10) |
| `undo-cut-off`, `start-shred`, `cancel-shred` | Two admins, or one admin and one recovery key (KS3, KS4) |
| `approve-support` | One admin. Only while `key_state` is `open` |

- An **admin** here is an effective member key whose `principal_id` has an `admin-role` row in the current checkpoint. For every action except `cut-off`, its roster entry also has `may_sign = 1` in the current policy. A cut-off only takes access away, so someone who was just made an admin can use it at once. Two admins means two different principals. Two recovery keys are not a quorum.
- The node accepts a quorum only if `state_version` and `subject_hash` are those of the `org-state` row that is current at the moment when the node receives it (a cancel in SP19 and a pending cut-off in 10.6 take effect later, and are not checked again. An undo that stopped halfway is, see 11.2). For `approve-support`, `subject_hash` is that of the current `support-grant` row. The state version and its hash change with every state change. An old statement therefore cannot be used for a later cut-off.
- A **recovery key** here is an effective key with role 2.
- **SP16.** KS2 says that an admin who cuts off "presents a holder key". The signature shows the same thing without sending the key. It also works when no slot can be opened.
- A `start-shred` statement is signed while the org is still open or already cut off. On an open org it is one state change, from `open` to `shred-pending`, and the first cut-off checkpoint already has that state. A `cancel-shred` leads to `cut-off`, never to `open`.

On the end-of-contract path, the two confirmations of MB13 are made with a `co-approver` key (SY18). On a self-hosted instance, the configuration names that key (SY18). A hosted instance takes it from the approver list. Its server release has a starting list built in, as a client has. The configuration holds the newer lists that the instance serves, with their signatures and log entries. The node takes the ones with a higher `sequence` than its starting list, by the five steps of 12.2, and uses the list it ends with. If a step fails, it accepts no confirmation. It stores none of this in the database, so a restore changes nothing here:

| `shred-confirmation` | Type | Content |
| --- | --- | --- |
| `instance_id`, `org_id` | `id` each | |
| `step` | `u8` | 1 (cut off) or 2 (destroy) |
| `cause` | `id` | One of MB12's causes, or a legal order (OL8), as W12 names them. The same values as `end_cause` (8.3) |
| `restore_epoch`, `state_version` | `u64` each | |
| `state_hash` | `b32` | `H` of the `org-state` payload that the co-approver saw. It MUST be the current one when the node accepts the step |
| `issued_at`, `expires_at` | `time` each | At most 24 hours apart |

The node accepts a confirmation only within its time, as for a quorum. An `issued_at` can therefore lie at most 24 hours before acceptance. MB13 wants the invoice looked up "at that moment", so a longer time has no use. It refuses one unless the ledger has a `path-started` with the same cause and no `path-ended` after it. So a withdrawal during the notice counts as well. It refuses step 1 until 30 days after the `path-started`, except on a legal order that allows no notice (OL3, OL8). For non-payment it also refuses one if the hoster connection has not called in the last 48 hours (MB13).

### 11.4 What the erasure ledger must hold

W9 owns the format of the ledger. SP18, SP19 and 10.6 work only if it has at least these entries. All of them hold ids, codes, times and hashes only (OL11), and each has the time when it was written.

| Entry | Written | Holds |
| --- | --- | --- |
| `access` | For a suspension or its end | `access`, `access_cause` |
| `cut-off` | For everything that takes an org away from `open`: a cut-off, a `start-shred`, a step 1. Also after an undo that failed or stopped, and in the first checkpoint after a restore if that is not `open` | `H` of the statement or confirmation, if there is one |
| `undo` | Before the custody keys are enabled | `H` of each statement |
| `path-started` | Only if no other path runs (11.2). When the notice of a contract end starts, or a legal order without one | `end_cause`, and whether there is a notice |
| `step-1` | For step 1 of a contract end | `end_cause`, `H` of the confirmation |
| `path-ended` | For a release, a withdrawal or a stop that counts, also during the notice. If it is a cancel, together with `cancel-done` | The settlement id, or who stopped the path |
| `shred-started` | For a `start-shred` or a step 2 | `shred_by`, `destroy_not_before`, `H` of each statement |
| `shred-confirmed-again` | For new statements while the org is `shred-pending` (11.2, SP19) | `H` of each statement |
| `destruction-asked` | Before the request goes to a key service, one for each | The service |
| `cancel-requested` | When a cancel has been checked | Which kind, `H` of each statement or the settlement id |
| `cancel-done` | When a cancel has succeeded (SP19) | |
| `key-made` | Before a custody key is made at a key service, the first two of an org included | The service, the key |
| `key-dropped` | For a key that will not be used again: with `cancel-done`, or during an undo (11.2) | The key |
| `cancel-ended` | When a cancel came too late, or was given up (SP19) | Which of the two |
| `keys-destroyed` | At the end of a shred (SP19) | Each key whose destruction nobody confirmed |

**An entry counts.** Under the lock on the org, a node checks what is asked, writes the entry, and then makes the change (OL11). If one change needs several entries, they are written together, all or none. An entry is never refused or taken back afterwards. A node that stopped, or that could not write a checkpoint, can leave the row behind the ledger. The next node then finishes the change. It looks before every other change of the `org-state` row and before every request to a key service, when it starts, and in the daily job of 6.2. It holds the same lock while it looks, so it never sees a change that another node is still making. It does every line that applies, from the top down:

| The ledger | The row or the keys | The node |
| --- | --- | --- |
| `keys-destroyed` | The row is not `shredded` | Makes it `shredded`, and stops here |
| `cut-off` is later than any `undo` | The row is `open` | Makes the cut-off (11.2) |
| `undo` is later than any `cut-off` | The row is not `open` | Writes a new `cut-off`, and disables the keys (11.2) |
| `cancel-done` is later than any `shred-started` | The row is `shred-pending` | Goes back to `cut-off` |
| A `key-dropped` names a key | That key still has a wrap | Deletes the wrap, and keeps the key's name at the provider |
| `step-1` is later than any `path-ended` | The row has no `end_` fields | Sets them, as in 11.2 |
| `path-ended` is later than any `step-1` | The row has `end_` fields | Clears them |
| The latest `access` | The row has other values | Sets them |
| Any | The row is not `open`, and a key service has a key of the org enabled, for example because it could not be reached at the cut-off | Disables the key |
| A cancel is under way | The row is `shred-pending` | Goes on with it (SP19) |

A `shred-started` alone calls for nothing. If its statements did not reach the database, the org stays cut off, and the shred has to be started again.

- **After a restore,** SP18 says what the first checkpoint holds. From then on, this table applies again.
- **What the ledger alone cannot do.** A node never enables a key or asks for a destruction because of an entry. Both need the signed statements themselves (11.2).
- **`evidence`** of a change that no signed statement belongs to, or that a node finishes from an entry, is `H` of the entry. If there are several, they are in the order of their numbers.
- **A node that may not write a checkpoint** (10.6) still does the part at the key services. It refuses the org if the row is not what the entries call for.
- **Order.** Each entry has a number per org, one more each time. "Latest", "before" and "after" between entries go by that number.
- **Against a checkpoint.** Each entry also names the epoch and sequence of the org's newest checkpoint at that moment. It is **after** the restored checkpoint if that pair is the same or higher, in the order of 10.4. The same counts, because the change came on top of that checkpoint. The entries that SP18 used name a checkpoint of an older epoch than the one that the restore opened. Later ones do not, so an undo can still repeat what SP18 decided.
- **For W9.** The ledger must be able to write several entries all or none. OL11 has no exception for a time when the ledger itself cannot be reached. W9 must say what happens then to a cut-off, a cancel and a release. Without an answer the rule above holds: no entry, no change, and whoever asked gets an error. For a cut-off that is **not good enough to build**, and W9 MUST replace it, as the next point says. A cancel has a similar problem, because its deadline passes while the ledger is out. It must also say how entries are protected: whoever can forge them can keep an org cut off, lift a suspension, stop a shred, have the wraps of its keys deleted, or have the org itself deleted as `shredded`.
- **Required of W9: a cut-off does not wait for the ledger.** An outage may be part of the attack that the cut-off answers. So W9 MUST make the node refuse the org, write the org state and the first cut-off checkpoint, drop the cached key and disable the custody keys at once, also when the ledger cannot be reached. A node that has no mark and cannot reach the store still writes no checkpoint: it stores a pending request, and does the rest (10.6). The entry follows as soon as it can. If this node stops first, the next one writes the entry, from the pending request or the cut-off checkpoint. W9 has to say how that works, also after the request was applied or deleted. The late entry MUST be written only once, and before the entry of anything that happened to that org after the cut-off, an `undo` included. So a node that is asked for such a change writes the late entry first, and refuses the change if it cannot. A node that finds a cut-off without its entry writes the entry before it does anything that the table above calls for. **Disabling a key is the exception:** it never waits for the ledger. If a key service cannot be reached either, a node tries again until every custody key with a wrap is disabled, also while the ledger is still out. The late entry names the org's newest checkpoint at the moment it is written, as every entry does, not the one that the cut-off built on. W9 MUST also give it something that identifies the cut-off, such as `H` of the pending request or of the cut-off checkpoint. Then a node that takes over can see whether it was written. Otherwise an old cut-off would count as newer than the undo that ended it, and cut the org off again. W9 has to say how a restore in between learns of the cut-off. A key service can tell it: a restore does not touch the keys there, and a node that finds a disabled key refuses the org (11.2). W9 still has to say how such an org becomes `cut-off` again, because an undo needs that state.
  **What cannot be promised:** if the ledger and both key services are out, only the database, the memory of the nodes and perhaps a floor entry in the store know of the cut-off. SP18 takes the key state from none of them, so a restore before the ledger or one of the key services is back loses it. In that time, someone who can write to the database can also undo it without a restore: they delete the pending request, or, while no floor entry covers the cut-off checkpoint, put back the state from before it (A4). W9 needs a record that survives that.

## 12. Instance record, approver list and epoch keys

### 12.1 Instance record

| `instance-record` | Type | Content |
| --- | --- | --- |
| `instance_origin` | `text` | `https://` + host, by the rules below |
| `key_origin` | `text` | `https://keys.` + the same host |
| `region` | `id` | |
| `signing_key_id` | `id` | Purpose `instance` |
| `ed25519_public_key` | `b32` | |
| `mldsa65_public_key` | `bytes` | 1952 bytes |
| `sequence` | `u64` | From 1, plus one for every record of this origin |
| `approver_list_sequence` | `u64` | The approver list that its signers are in |
| `issued_at`, `expires_at` | `time` each | At most 90 days apart |

Signed by one `owner` and one `co-approver` key from the approver list. The record is public and does not contain the instance id, which the [multi-instance ADR](../adr/multi-instance.md) keeps behind sign-in.

**Origins.** A hosted origin is `https://` followed by a host of at most 253 characters, and nothing after it: no port, path, user or trailing dot. Each label is 1 to 63 characters of `a-z`, `0-9` and `-`, does not start or end with `-`, and does not start with `xn--`. A client **refuses** any other spelling of a host under the hosted domain. It does not normalise it. To decide whether a name is under the hosted domain, it first lowercases it, converts it to its ASCII form and removes trailing dots. A name that then falls under the hosted domain, but was not spelled in the strict form, is refused and never treated as self-hosted.

**A client MUST refuse**, before sending any holder key or token: a record that is missing for a hosted origin, does not parse or verify, names another origin, has expired or is not valid yet (5 minutes of tolerance), has a `sequence` below the client's stored or configured minimum, or is equal to it with other content; an approver list that 12.2 refuses; or a missing or invalid log proof (12.4). It then stores the new minimum.

### 12.2 Approver list

| `approver-list` | Type | Content |
| --- | --- | --- |
| `sequence` | `u64` | From 1, plus one each time |
| `previous_hash` | `b32?` | Absent only in the first |
| `approvers` | `list` | Items `TUPLE(purpose id, signing_key_id id, ed25519_public_key b32, mldsa65_public_key bytes)`. The purpose is `owner` or `co-approver`, one or two of each, or `reserve`, at most one. `mldsa65_public_key` has 1952 bytes. `signing_key_id`, `ed25519_public_key` and `mldsa65_public_key` are each unique |
| `log_key` | `b32` | Ed25519 public key for section 12.4. Not one of the approvers' |
| `issued_at` | `time` | |

**SP11. Signed under the release trust root**, by the mechanism of `VerifyPQKeyset` in `internal/releasetrust`: a `hikyo.dev/pq-signature-set/v1` document beside the list, over the existing signing input, with a new document kind `approver-list` (label `hikyo/release-trust/approver-list/v1`), channel `stable/v1`, subject `approver-list`, no version or source, the list's `sequence`, and the pin's digest as policy. The payload is the exact `REC` above. **Every** member of the pinned recovery set MUST sign. In the current code that set is ECDSA P-256, ML-DSA-65 and SLH-DSA-SHA2-128s.

SY6 lists the approver list among the records that use `ed25519+mldsa65`. The release recovery keys are not of that kind, and a second set of offline keys for one document would be worse. The set in use includes ML-DSA-65 and a hash-based signature, so it is no weaker.

**SP20. A co-approver or the reserve on the previous list signs as well.** The owner accepted on 2026-12-22 that a list that replaces a co-approver needs this signature too (CQ1, SY31). The owner also decided when a reserve is needed and who can be one, and that the same list and rule decide whose signature counts for a deploy. That the rule goes for **every** new list, also one that only changes the owner's key or the log key, and the other details here are under delegation. Who holds the log key is the owner's decision of 2026-12-23 (below). The signature is one `signed` record (8.1). Its payload is the exact `REC` of the new list, and its only signer is a `co-approver` or the `reserve` on the list **before** it.

A verifier takes a list as the next step after the one it has only if all of this holds:

1. `sequence` is one higher, and `previous_hash` is `H` of the `REC` of the list it has.
2. The `signed` record verifies with exactly one `co-approver` or `reserve` key of the list it has.
3. The release recovery set has signed the list (SP11).
4. The list keeps every rule of its table, and each `signing_key_id` follows from its purpose and its two keys (8.1).
5. The `signed` record is in the public log that also holds the deploys (SC7), in an entry made with the `log_key` of the list it has (12.4).

The first list, and a list built into a release, are not a step after another one. They need only SP11.

**The reserve** is a person who can sign the replacement of a co-approver who cannot or will not do it. They have to be on the list before the first paying customer (SY31). They come from outside the owner's circle and do not work for the co-approver's firm. **A `reserve` key counts only for a new approver list,** and for nothing else. A person who becomes the co-approver gets a new key with that purpose. Under delegation (SY31): when two people share the co-approver's tasks and both conditions hold between them, each can be the other's reserve. That meets the requirement above, and the list then has no `reserve`. When they work for one firm, the reserve is a third person.

**Where a client starts.** Every client that checks instance records has a complete list built in, the **starting list**. Each client release builds in the newest one. A client also stores the newest list to which every step held, even if it then refuses the instance record.

- *The stored list has a higher `sequence`:* the client starts from it.
- *Both have the same `sequence`, but other content:* the client refuses every hosted instance, and says that two different lists exist. No correct release causes this for a client whose stored list is the right one, because a new starting list always has a higher `sequence`.
- *Otherwise* it starts from the built-in list, and stores that. If it had stored an older list, it first checks whether the steps above lead from that one to the built-in one, with the lists that the instance serves. If they do not, or if there are more steps than section 16 allows, it warns once that it could not check how the approvers changed since the list it had stored, and goes on. The built-in list has replaced the older one by then, so there is no reason to refuse.

A client that refuses because of its stored list says so. That is the case when both lists have the same `sequence`, and when the lists of an instance do not lead on from the stored one. Only a person can clear it, by removing the stored list, or by taking a release whose starting list has a higher `sequence`.

The instance serves every list since the first, each with its signatures and its log entry. The client takes the ones after the list it starts from, one step at a time, and refuses the instance if a step fails. It refuses an instance record whose `approver_list_sequence` is not the `sequence` of the list it ends with.

- A client that has seen the new list no longer accepts a key that is not on it. It also refuses an instance that still serves only the old one. So a new list needs new instance records for **every** instance, published together.
- A client that was not upgraded follows, because it can check each step with keys that it already has (IR12).
- A CI job can pin the `sequence` and `H` of a list. That is an extra check. The job starts as above, and then refuses unless the steps also lead from the pinned list to the one it ended with, within the lists it was served. No client release replaces a pin. The limit of section 16 counts for these steps too, so a very old pin has to be renewed.

**Either `co-approver` key may sign everything** that a `co-approver` must sign (8.1), when two people share the tasks (SY29). The list does not say which key is for which task. Reasons:

- A key per task would leave each task with one person. If that person is away, nobody can renew an instance record within its 90 days, and every hosted client stops.
- Each change in who does what would need a new list, and with it new instance records for every instance.
- The signature names its `signing_key_id`, so it shows afterwards which of the two signed.

The division of tasks is therefore an agreement between people, and no check here enforces it. Whoever has one of the two keys has every power of the co-approver, and the owner can pick which of the two to ask. The exceptions are a restore and a move of the store. Those have one pinned co-approver key in the instance configuration, not on this list (10.7). Two `co-approver` keys never count as an `owner` and a `co-approver`.

**Deploys.** An entry in the deployment log (SC7) counts only with the signatures of an `owner` and a `co-approver` on this list (SY31). The entry of an emergency deploy has the owner's signature only, and says so. W3 fixes the format, how an entry names its list, and what a client does with a deploy that was approved under an earlier one. A deploy without either entry gives a warning and is not blocked (H11).

**If neither a co-approver nor a reserve can sign, or the log key is lost,** the protocol has no exception. The owner then publishes a client release and a server release with a new starting list. The recovery set signs that list, its `sequence` is higher than that of every list before it, and its `previous_hash` names the last of them. Each server gets that release before its configuration holds the new starting list or any list after it.

- *An upgraded client* starts from the new list, and gives the warning above. A client that stored nothing cannot see that anything unusual happened, so the release notes MUST say it. A job with a pin refuses until someone changes the pin.
- *During the switch* the instance serves two sets: the old lists with the last record made under them, and all lists with a record made under the new one. A client uses the set that contains the list it starts from, and in which every step after that one holds. The step to the new starting list never holds, so a client that was not upgraded uses the old set. It therefore works until the old record expires, at most 90 days after it was made. Nobody can renew that record. After that, only the new set is left.
- *Notice.* Every org is told at least 30 days before the client release. The notice goes out at once, because the old record is already running out. This is a promise, and no client can check it.

**After a new release trust root,** the recovery set has to sign every served list again, because its signatures name the pin (SP11). The instance serves the signatures under both pins for as long as clients with the old one are supported, also for lists made in that time. The other signatures and the hashes stay valid, because they cover only the list. A new root does not replace step 1 or 2.

**What SP20 does not stop**

- The owner can change the list together with **any one** co-approver, or with the reserve, if the owner has the release recovery keys.
- The release recovery keys, the key of a **former** co-approver or reserve, and the `log_key` of the list that the client has, can together mislead a client that has not seen the list without that person, such as a new CI job. The third key only helps while it is really kept apart from the release recovery keys. The owner holds the log key and may hold release recovery keys as well: no document settles who holds all of those. Step 5 makes such a list visible to whoever reads the log, but only afterwards.
- The owner can publish an official release with a new starting list at any time, also without the notice. A hostile release can do the same, or leave the rule out (A14). Browsers check none of this.
- **A step to a new list counts only once it is in the public log.** While that log cannot be reached, no step counts. So the key of a co-approver who has to go still counts, also for the end of a contract (11.3). Only a server release with a new starting list, which needs no log entry, takes it off there. Clients accept no new instance record in that time, because each needs a log proof (12.1, 12.4). A new starting list does not help them either.
- It covers this list only. The co-approver's rights at the key service and the registrar, the pinned keys of 10.7 and the escrow shares each need a step of their own (SY31).
- The owner chooses the first co-approver. The rule shows that a second key signed, not that a second person decided freely.

**Losing the `log_key` of the newest list** now stops new lists, because of step 5, and new instance records, because of 12.4. Only a new starting list, as above, helps then. **Who holds it was decided by the owner on 2026-12-23:** the owner does, separate from their approver key and from the release recovery keys, with two encrypted offline copies in two different places. The co-approver and the reserve get no copy. The reason for that is under delegation: without the log key, someone who has the key of a former co-approver or reserve and the release recovery keys still fails step 5. Whoever has the log key can add entries to the log, but cannot make any record valid.

So nobody but the owner can bring this key back from a copy. If it and both copies are lost, only a release with a new starting list helps. If the owner is permanently unavailable, the log key is gone in the same way, and so is the owner's own signature, which every instance record needs (12.1). A new starting list then also takes whoever holds the release recovery keys.

### 12.3 Epoch keys

Epoch `e` is `floor(Unix seconds / 3600)`.

```text
epoch_key_id = "ek_" || HEX(H(REC(epoch-key-id; U64(epoch), "hpke-647a-0001-0003", kem_public_key)))
```

| `epoch-key` | Type | Content |
| --- | --- | --- |
| `instance_origin` | `text` | |
| `epoch` | `u64` | |
| `kem_suite` | `id` | `hpke-647a-0001-0003` |
| `kem_public_key` | `bytes` | 1216 bytes |
| `epoch_key_id` | `id` | |
| `use_from` | `time` | `e * 3600` |
| `use_until` | `time` | `(e + 1) * 3600` |
| `accept_until` | `time` | `(e + 2) * 3600` |

Signed by `instance`.

- The key for epoch e is made and published at the start of epoch e-1, used by clients in epoch e, accepted in epoch e+1 and deleted when epoch e+2 begins (K4). It exists for at most about 3 hours.
- The first node to insert a row for an epoch wins, and the others use that row. After the table was emptied by a crash or failover, a node makes a new key for the same epoch. It has another id. Two valid keys for one epoch are therefore normal, and clients name the **key**, not only the epoch.
- A client checks the signature under the instance record's key, that `instance_origin` is the origin it is talking to, that the id and the three times follow from the other fields, and that its own clock is between `use_from` and `use_until`, with 5 minutes of tolerance.
- A client of a self-hosted instance has no instance record and does not check the signature (IR13).
- Backups MUST leave out the table (K6.4).

### 12.4 The log entry (SP5)

The log holds a `hashedrekord` entry with the SHA-512 digest of the complete `signed` record, an **Ed25519ph** signature (RFC 8032, empty context) by `log_key` over it, and that public key. The instance serves the entry with its inclusion proof and the log's signed checkpoint, in the bundle format of the deployment log (SC7). An approver list that is a step after another has an entry in the same log, over its `signed` record and with the `log_key` of the list before it (12.2).

A client checks that the digest matches the record it received, that the entry names the `log_key` of the approver list that counts for it, the Ed25519ph signature, the inclusion proof, and the checkpoint signature under the public log's own key, which is pinned in the client. W3 fixes which log is used and how its key is pinned.

## 13. The transit envelope

Hikyo's clients send holder keys and machine tokens only like this (decision 12).

### 13.1 On the wire

```text
Hikyo-Sealed-Envelope: v1.<base64url without padding of the transit-envelope record>
```

| `transit-envelope` | Type | Content |
| --- | --- | --- |
| `kem_suite` | `id` | `hpke-647a-0001-0003` |
| `epoch` | `u64` | |
| `epoch_key_id` | `id` | |
| `client_nonce` | `bytes` | 16 random bytes |
| `timestamp` | `time_ms` | |
| `enc` | `bytes` | 1120 bytes |
| `ciphertext` | `bytes` | |

`v1` is the envelope version that MV9 retires. A request carries the header at most once. The header value is at most 16,384 bytes, and the edge MUST let a header of that size through.

```text
info       = REC(transit-info; "hpke-647a-0001-0003", instance_origin, U64(epoch), epoch_key_id)
aad        = the transit-aad record (13.3)
ciphertext = HPKE.Seal(epoch public key, info, aad, transit-payload record)
```

### 13.2 What is inside

| `transit-payload` | Type | Content |
| --- | --- | --- |
| `credentials` | `list` | Items `TUPLE(type u8, secret bytes)`. `type` is unique. At least one item |

| `type` | `secret` | Notes |
| --- | --- | --- |
| 1 | A member's `kem_seed`, 32 bytes | |
| 2 | A recovery key's `kem_seed`, 32 bytes | |
| 3 | A service-account token, the whole string, at most 8192 bytes | `wl` or `au`. Its body is also its holder key |
| 4 | A federated token, the compact JWS as issued, at most 8192 bytes | Opens no slot. Needs unattended access |

Types 3 and 4 authenticate the request. They exclude each other, types 1 and 2, and any other credential on the request. Types 1 and 2 accompany a person's session or `cli` or `dev` credential, which stays an ordinary header (H18).

One `kem_seed` opens every environment its holder has in the org, so a request that touches several environments needs no more than this.

### 13.3 Request binding

| `transit-aad` | Type | Content |
| --- | --- | --- |
| `instance_origin` | `text` | |
| `method` | `id` | Uppercase |
| `path` | `bytes` | The path of the request target, exactly as sent |
| `query` | `bytes` | Everything after `?`, exactly as sent. Empty if there is no `?` |
| `content_type` | `text` | The `Content-Type` value as sent, or empty |
| `body_digest` | `b32` | `H` of the body bytes as sent |
| `org_id` | `id` | |
| `presenter_kind` | `id` | `session`, `credential` or `enveloped` |
| `presenter_id` | `id?` | See below |
| `epoch`, `epoch_key_id`, `client_nonce`, `timestamp` | `u64`, `id`, `bytes`, `time_ms` | As in 13.1 |

- **Presenter.** `session` with the non-secret session id that the server exposes for this purpose, for `br` and `ws` artifacts, `credential` with the credential id of a `cli` or `dev` credential, or `enveloped` with no id, when the credential is inside.
- **SP13. One spelling.** The path and query are bound as the bytes that were sent, and there is exactly one accepted way to write them. The server MUST refuse anything else before routing. It never normalises, so a proxy and the application cannot read one envelope as two different requests.
  - Path: `/`, or `/` followed by segments joined by `/`; no segment is empty, `.` or `..`, so there is no trailing slash; only `A-Z a-z 0-9 - . _ ~ ! $ & ' ( ) * + , ; = : @` unescaped; every other byte as `%` and two uppercase hex digits; no escape of a character that may stand unescaped; no `%2F`, `%5C` or `%00`.
  - Query: `name=value` pairs joined by `&`; each pair has exactly one `=`, and a name that is not empty; only `A-Z a-z 0-9 - . _ ~` unescaped; every other byte escaped as above. No `?` without a query. The order of the pairs is bound as sent.
  - **The usual encoders do not produce this form.** Go's `url.Values.Encode` and `URLSearchParams` write a space as `+`. `URLSearchParams` also leaves `*` bare and escapes `~`. `encodeURIComponent` leaves `! ' ( ) *` bare, which is wrong in a query, and escapes `$ & + , ; = : @`, which is wrong in a path. Go's `url.PathEscape` escapes `! ' ( ) * , ;`, which is wrong in a path. A client needs an encoder written to this section, checked with the vectors.
- A request with an envelope MUST NOT have a `Content-Encoding`, a method-override header, or trailers.
- **A header that changes what the request does MUST be added here first**, in a new envelope version. `Accept` and the client version header do not.

### 13.4 What the server checks

In this order. The first failure ends the request.

1. A Sealed org needs an envelope for anything that needs a holder key, and for every machine credential. Without one: `envelope_required`. A raw service-account or federated token is refused with the same reason, before it is looked up.
2. One header, known version, length within the limit, valid base64url without padding or stray bits, record parses. An envelope version that the server once accepted and no longer does gives `client_upgrade_required`. A version it has never known is `envelope_invalid`.
3. **SP12.** `now - 25,000 ms <= timestamp <= now + 5,000 ms`. Otherwise `clock_skew`, with the server's time.
4. The epoch key is known, `epoch` is its epoch, and `now` is before its `accept_until`. Otherwise `epoch_unknown`. The time counts, not only the deletion: a key that was deleted late MUST NOT be accepted for longer.
5. The path and query are in the strict form.
6. The node builds `transit-aad` from **its own view** of the request, session and org, and opens the envelope. The body is read and hashed first, within the route's size limit.
7. The payload parses, and its types fit the presenter.
8. For types 1 and 2: the KEM public key derived from `kem_seed` is that of an **effective** holder key of this org and role, and for type 1 its `principal_id` is the authenticated person.
9. Types 3 and 4 authenticate as today. The credential's org MUST be `org_id`.
10. Authorization, then the slot. The key is used for this request only and never stored.

Steps 2 and 5 to 8 fail with one reason, `envelope_invalid`, except for a retired version in step 2. `epoch_unknown`, `clock_skew`, `envelope_required` and `client_upgrade_required` are `reason` values on the existing error code (DU1). All of them come before authorization, because nobody is authenticated yet when the envelope is checked. They MUST NOT show whether a credential exists. `envelope_required` does show that the org is Sealed.

**The window.** Decision 12 says 30 seconds. Accepting 30 seconds in both directions would let someone who recorded a request from a fast clock repeat it for up to 60 seconds. With 25 and 5, any envelope is accepted for at most 30 seconds in all, which is what H17 says. A request that takes longer than 25 seconds to arrive fails and is retried.

### 13.5 What the client does

- It checks the epoch key (12.3) before it seals anything.
- `epoch_unknown`: fetch the key again, check it, retry once. `clock_skew`: retry once with the server's time. Each retry is a new envelope with a new nonce and encapsulation. After that, it reports the error.
- A client whose own clock is outside the epoch key's use period by more than the tolerance stops with a clear clock error. It does not take the server's word for the hour.
- The corrected time MUST lie within `use_from` and `accept_until` of the epoch key in use, and is never kept for later requests. Whoever ends the TLS connection can send a false time and so get an envelope that becomes valid later. This rule limits that to the life of one epoch key, at most about 2 hours ahead.
- It never falls back to a raw credential, whatever the server answers. For a hosted origin it always seals. For a self-hosted origin it seals whenever the instance publishes an epoch key, and once it has seen that an org is Sealed, it never sends that org a raw one.

### 13.6 What this does not do

- **Replay.** Nodes keep no list of used nonces. Whoever has the exact request, with its session, can repeat it within the window and read the response (H17). For types 3 and 4 the recorded request alone is enough. `client_nonce` lets an investigator recognise a repeat in the logs. It does not stop one.
- **Responses** are not sealed (H15).
- **Forward secrecy** is only what deleting the epoch key gives (H16).

## 14. Audit copies

Each event that goes to the evidence store has its personal fields sealed (OL6), and also the names that an org gave to something inside it, and free text (SY29). Of an event, the store's readers, the co-approver among them, then see its readable fields: ids, times, values from closed lists, digests, and the org's own name. The chain must verify without opening any of it.

| `audit-personal` | Type | Content |
| --- | --- | --- |
| `salt` | `b32` | Random, new for each event |
| `actor` | `text` | |
| `source_ip` | `text` | |
| `user_agent` | `text` | Every byte that `text` does not allow is replaced by `?`, then cut to 1024 bytes at a character boundary |
| `details` | `list` | Items `TUPLE(path text, value text)`. `path` is unique. Every sealed string of the event's payload, see below. In the order of 4.3, so a shorter `path` comes first |

```text
personal_commitment = H(audit-personal record)
```

**What goes into `details`.** Every string value in the event's payload, at any depth, except those that W9 lists as readable for that event type. Only an id that Hikyo made, a value from a closed list, a time, a digest without a name or free text behind it, or the name of the org that the event belongs to may be on that list. A string that is not listed is sealed, so a new field is hidden until someone decides otherwise. Numbers, booleans, `null` and the names of fields stay readable. Going by the kinds of today's audit schema would not do: its `KindString` stands for "trusted vocabulary", but some fields of that kind are called `name`.

- `path` is the string's JSON Pointer in the payload before anything is taken out, for example `/changes/0/name`. It has the plain form of RFC 6901, sections 3 and 4, not the URI form of section 6. It is never cut. An event with a path that `text` does not allow is refused.
- `value` gets the same replacement and the same cut as `user_agent`.
- The readable part of the event MUST NOT hold a sealed string. W9 fixes its form, also for an object or list that is left empty. That form can show that something was left out, and the length of `sealed` shows roughly how much.
- **A name that an org chose MUST NOT be a key in the payload,** only a value. A key next to a number or a readable string would stay visible. W9 changes each event type that does this.
- The whole record is at most 64 KiB (section 16). W9 keeps each event type below that, because an event that cannot be sealed is refused, and the action with it.
- The org's own name is not sealed: the owner decided that the outside co-approver may see it (OC7, SY27). This draft treats an earlier name of the same org alike, as in the record of a rename. The name of any other org is sealed like every other string.

**SP14.** The chain hash of an event covers `personal_commitment`, not the fields and not their ciphertext. The detector can therefore check the chain without the audit key. Someone who can open the copy checks that what they opened matches the commitment. The random salt keeps the commitment from being used to test guesses of an address or a name, also after a shred. The salt is stored next to the event in the instance, and is deleted with it.

What else goes into the event hash, and the format of the chain head, belong to W9. That work MUST include `org_id`, the audit position, the event id and `personal_commitment`.

| `audit-copy` | Type | Content |
| --- | --- | --- |
| `org_id`, `event_id` | `id` each | |
| `audit_key_id`, `audit_key_version` | `id`, `u32` | |
| `personal_commitment` | `b32` | |
| `form` | `u8` | 1 or 2 |
| `sealed` | `bytes` | |

- **Form 1, keys open:** `sealed` is a kind 19 envelope over the `audit-personal` record.
- **Form 2, keys not open (SY13):** `sealed = REC(hpke; "hpke-647a-0001-0003", enc, ct)`, with `info = REC(audit-info; "hpke-647a-0001-0003", org_id, audit_key_id, U32(audit_key_version), event_id)` and an empty `aad`. The recipient's private key is `AuditSubkey("kem")`. Its public key is in the org's `audit-key` security row, which the checkpoint commits to. A node MUST take it from there, and never from a copy of the row that the checkpoint does not cover.

The private half is derived from the audit key, which both custody keys wrap. A cut-off therefore makes both forms unreadable, a shred makes them unreadable for good, and an undo brings them back. OL6 says the audit key is "wrapped by the org's two custody keys". Here the master key is the innermost layer, as for the org key (1.2), so that a key service alone, together with a copy of the store, cannot open the fields.

## 15. Seeds on devices

### 15.1 Recovery key string

**SP15.** `hik_1_rk_` + the base62 body of the 32-byte seed + the 6-character checksum, exactly the grammar of `internal/crypto/bearer.go`. Each leading zero byte of the seed is a leading `0` in the body. The scanner rule and the audit redaction for `hik_` then cover it. The client shows it once, together with the org's id and name, and never sends it anywhere.

**Its hash is registered too. Not designed yet.** The owner decided on 2026-12-23 that a leaked recovery key must be recognisable ([leaked tokens, 5A](./leaked-token-intake-proposal.md#9-what-happens-next)). When the key is made, the client also registers the SHA-256 of the whole string. The string itself still goes nowhere. **This must be settled before the outside review reads this document**, because keys made without a registered hash stay unrecognisable. Open points: which record holds the hash, whether the new key signs it, what the server does when it is missing, and that a client can register a wrong hash, which the server cannot notice.

The list has already fallen behind the code, which also makes `dev`, `br`, `rc`, `st`, `ob` and `cs`. The amendment should bring the whole list up to date.

`rk` is not in the type list that the [machine-identities ADR](../adr/machine-identities.md) closes, so it **needs an amendment**. This document does not make it. A server MUST refuse an `rk` string wherever it sees one, and treat it as leaked.

The checksum finds typing errors. It protects nothing. The string does not say which org it belongs to: with the wrong org id the derived key is unknown, and is refused.

### 15.2 CLI and desktop

The operating system's key store, or the passphrase file, holds one `seed-file` record per instance and account:

| `seed-file` | Type | Content |
| --- | --- | --- |
| `instance_origin` | `text` | |
| `account_id` | `id` | |
| `seeds` | `list` | Items `TUPLE(org_id id, seed b32)`. `org_id` is unique |

The passphrase file is an [age](https://age-encryption.org/v1) file with exactly one scrypt recipient and a work factor from 15 to 20 (KC5). The record is its plaintext. Reading refuses any other recipient type and any higher factor.

### 15.3 Browser

*(Not frozen: #1614.)*

**Branch A.** The stored record is `REC(browser-seed; key_origin, account_id, org_id, credential_id, nonce, ciphertext)`. `ciphertext` is XChaCha20-Poly1305 over the 32-byte seed, with a random 24-byte `nonce` and the associated data `REC(browser-aad; key_origin, account_id, org_id, credential_id)`, under

```text
HKDF(PRF output, REC(browser-wrap; key_origin, account_id, org_id, credential_id))
PRF input (WebAuthn prf, eval.first) = H(REC(browser-prf; key_origin, local salt))        local salt: 32 random bytes per browser
```

The local salt is stored beside the record. It is not secret. `credential_id` is the base64url form, without padding, of the raw WebAuthn credential id. The PRF output is 32 bytes and is never sent anywhere (SC6).

**Branch B.** The same record. `key_origin` is the app's origin, because there is no other, and `credential_id` is the word `webcrypto`, because no passkey is involved. It has the seed under a non-extractable AES-256-GCM key from WebCrypto, a random 12-byte nonce and the same associated data. Each write uses a new key, so a nonce is never used twice with one key.

### 15.4 Copying a seed to a new device

The server relays the messages and is not trusted (KC7). N is the new device, E the enrolled one.

```text
1. N: new HPKE key pair (pk, sk), nonce_n = 32 random bytes
      commit = H(REC(pair-commit; pairing_id, pk, nonce_n))          N -> E: commit
2. E: nonce_e = 32 random bytes                                      E -> N: nonce_e
3. N:                                                                N -> E: pk, nonce_n
4. E: refuses if commit does not match
5. both: T    = REC(pair-transcript; instance_origin, account_id, pairing_id, commit, pk, nonce_n, nonce_e)
         code = first 8 bytes of H(T) as U64, modulo 100,000,000, as 8 digits with leading zeros
6. The person compares the check code on both devices, ticks the orgs on E, and confirms on both
7. E: enc, ct = HPKE.Seal(pk, info = REC(pair-info; "hpke-647a-0001-0003", H(T)), aad = empty,
                          REC(pair-payload; LIST(TUPLE(org_id, seed), ...)))      E -> N: REC(hpke; suite, enc, ct)
8. N: opens it, derives each public key, and refuses a seed whose holder_key_id is not the one registered for that org
```

- The commitment in step 1 forces N to fix its key before it sees `nonce_e`, and E sends `nonce_e` before it sees the key. A server in the middle therefore cannot search for keys that give the same code on both sides. Each attempt succeeds with a chance of 1 in 100 million.
- E accepts one commitment per pairing id. A pairing lives for 5 minutes, is used once, and an account can start 10 a day.
- `pk` is used for one message, and `sk` is deleted after step 8.
- The device pairing code only finds the pairing. It is not a secret, and it is not the check code.

## 16. Limits

Checked before parsing or allocating. Above a limit, the record is refused.

| What | Limit |
| --- | --- |
| Envelope header value | 16,384 bytes |
| Service-account or federated token | 8,192 bytes |
| Roster | 10,000 entries |
| `org-policy`, `key-holder-list` payload | 4 MiB |
| Every other signed payload, except the two below | 64 KiB |
| `restore-epoch`, `store-carry-over` payload | 64 MiB |
| Signers of one record | 2 |
| Slots per environment | 20,000 |
| Leaves per set | 1,000,000 |
| `audit-personal` record | 64 KiB |
| Custody wrap ciphertext | 4,096 bytes |
| Approvers | 5 |
| Steps from one approver list to a newer one (12.2) | 64. A client that is further behind needs a newer release |
| Key versions per environment record | 2 |
| Versions, sequences and epochs | At most 2^63 - 1, because the database stores signed integers |

Random 24-byte nonces are safe for any number of messages that one key can see here. No key in this document encrypts with a counter or a 12-byte random nonce under a reused key.

## 17. Threat table

"Stops" means that this construction prevents it. "Does not stop" is as important. This table claims nothing beyond the [honest statement](./hosted-ga.md#8-the-honest-statement), whose numbers are in the last column. If the two differ, the honest statement is right and this table has a mistake.

| Attacker | What stops them | What does not | Statement |
| --- | --- | --- | --- |
| **A1. Has a copy of the database or a backup** | Every slot needs the org key, and so the root key and a custody key. Member and recovery slots also need a holder key. Personal values need the owner's key | Reads all metadata | H1, H3, H22 |
| **A2. A1, with the root key.** The owner alone can become A2 (SY19, 6.1) | As A1: the custody wrap. Still needs a holder key after that. The epoch key table is in no backup | With the live database, opens transit captures of the last 3 hours or so. Also has the instance signing key and the node store-signing keys. That makes them A5 with write access to the database and the store, and A8 with the domain | H1, H16, SY19 |
| **A3. A2, with the use of a custody key** | Member and recovery slots still need a holder key | Opens environments that have, or had without a rotation since, unattended access. Opens destination credentials and sealed audit fields | H2, H24 |
| **A4. Can write to the database, has no keys** | Cannot forge a row, checkpoint or slot. Cannot move a slot, value or personal value to another place. Cannot add a holder: that needs an admin's signature. An older state is below the floor. Deleted rows change a set digest | Can put back a whole older state for about 1 minute after a security change, about 2 minutes after another, and up to 1 hour while the store is out. Can delete a pending removal for as long as the store is out (10.6). Can remove a cut-off that neither the ledger nor a key service has recorded, by deleting its pending request, or by putting back the state from before it while no floor entry covers the cut-off checkpoint (10.6, 11.4). Can swap the key of a newcomer whose fingerprint nobody really compares. Can change ordinary grants, names, schemas and other metadata, which **no** record here covers. Can delete things, and so stop the service | H19 |
| **A5. A4, with the node store-signing key and write access to the store** | Cannot open a value, make a MAC, sign a policy or undo a cut-off. Before the keys come back, every step since the base is checked and compared with every store entry. Cannot bring back a removed key, admin role or support grant that a store entry covers (11.2) | Can mark any org cut off, or write a floor so high that the org is refused. Can suspend, or remove people, in an org that is cut off, and those removals stay after the undo. Can take back a removal until the store has an entry that covers it, so also during a whole store outage. Can write a chain of their own, which keeps the org cut off until the whole instance is restored (11.2). They can leave the org without a quorum that can undo it. That is a loss of access, not of secrecy. Cannot get keys destroyed: that needs the statements themselves (11.2) | H19 (production access) |
| **A6. Logs requests after TLS ends** | Sees only ciphertext instead of holder keys, tokens and federated tokens. Cannot change the request, move it or use it for another session | Can repeat the exact request within 30 seconds. Reads responses. Can use session, SCIM and billing credentials | H15, H17, H18 |
| **A7. Took over the domain or a certificate** | Hikyo's CLI, desktop app and operator refuse an epoch key without a valid signature, and an origin without a record that an `owner` and a `co-approver` on the approver list signed (12.1, 12.2) | Browsers check nothing. Whoever relays to the real server reads responses and ordinary headers. They can send a false time and get an envelope that becomes valid later, within the life of the epoch key (13.5). With the release recovery keys, the key of a former co-approver or reserve and the `log_key` of the list that the client has, they can mislead a client that has not seen the newer approver list. The `log_key` only helps while it is kept apart from the release recovery keys (12.2). Self-hosted instances have no record | H21 |
| **A8. Has the instance signing key, and A7** | A client with a stored or configured minimum sequence, once a newer record exists | A client without one, for up to 90 days | H21 |
| **A9. A hostile dependency in the web app** | Branch A: cannot read the seed | Can ask the key origin to open anything in an unlocked environment. Branch B: can use the unlocked key fully. Sees everything on the page | H13, H14A, H14A-wide, H14B |
| **A10. Holds keys for one environment, or belongs to another org** | Slots, values and keys are bound to one org, project, environment, version and holder, and cannot be used elsewhere. A key holder cannot give others a different key, because the server wraps and checks the commitment | Knows everything they were allowed to open | H5, H25 |
| **A11. Was removed** | The key is not effective again without an admin's signature, once the store has an entry that covers the removal. Before that, A4 or A5 can put the older state back. Nothing new is sealed under the old version until rotation | Keeps what they saw. With an old backup and the org key, their key still opens old values | H25, H2 |
| **A12. A stolen admin key and session** | Cannot undo a cut-off or cancel a shred with that one person | Can add their own key to the roster, and so open what that admin can open. If they made a second admin before the cut-off, the two together are a quorum. Every admin is alerted | H8, H15 |
| **A13. One of Hikyo's approvers**, or all the co-approvers together | Cannot make an instance record alone. For clients and servers that keep their release, the owner cannot name another approver alone, also not with every release recovery key. A new release can name anyone (12.2, A14). A co-approver or reserve cannot name one without all of those keys and the owner's `log_key` (12.2). Cannot make a restore epoch or store move alone without production access, which can change the pinned keys (10.7) | The owner and any one co-approver together can restore any org to an older state, or vouch for a false instance | H10, H20, H30 |
| **A14. Has production access, or ships a hostile release** | **Nothing in this document.** Signing keys stay on devices (SP7), so a captured holder key does not become an admin's signature | Can read keys and values in use, use the server's keys, skip every check here, ship a client or server with another starting list (11.3, 12.2), and capture what the web app gets | H6, H11, H12, H15, H44 |
| **A15. A key service** | Holds only a wrapped org key, under the master key | Can destroy or refuse its custody key. If both do, the org is lost | H38, H40 |
| **A16. Records traffic now, has a quantum computer later** | Slots, transit envelopes and form 2 audit copies use a hybrid KEM. Signatures need both halves | TLS where it is classical, public certificates, the log's own signatures, OIDC tokens' signatures, and the hops to key services, adapters and identity providers | [8.8](./hosted-ga.md#88-never-claimed) |

**By construction.**

| Construction | Stops | Does not stop |
| --- | --- | --- |
| Custody wrap of the org key (6.2) | A1, A2, A15 | A3, A14 |
| Slots and the key commitment (6.1, 7.2) | A1 to A4, A10, A16 | A3 where there is unattended access, A6 without the envelope, A14 |
| Personal slots (7.3) | A1 to A4, A10 | A14, and the key swap in A4 |
| Signed policy and roster (9) | A4, A5, A11 | A12, A14, and a fingerprint that nobody compares |
| Checkpoint, floor and MACs (8.2, 10) | A4 outside the delay | A4 within it and for metadata, A5 during a cut-off, A13 when both work together, A14 |
| Statements for undo and shred (11.3) | A5, A12 with one person | A12 with two, A14 |
| Transit envelope (13) | A6, A7 for Hikyo's own clients, A16 | A7 in browsers, a repeat within the window, A14 |
| Instance record, approver list, log (12) | A7, and A13 alone for clients and servers that keep their release | A8 for clients without a minimum, A13 together, A14, and the key of a former co-approver or reserve together with the release recovery keys and the `log_key` of the list that the client has, for clients without the newer list. The `log_key` only helps while it is kept apart from the release recovery keys (12.2) |
| Sealed audit copies (14) | A reader of the evidence store, the co-approver included | A3, A14, and anyone who reads the instance's own trail |
| Separate signing half of the seed (6.3) | A14 turning a captured key into a signature | A14 using the captured key |

**Two gaps in the honest statement.** The owner accepted one addition to H17 and two to H19 on 2026-12-22. They enter the honest statement through the amendment procedure, and until then [section 8](./hosted-ga.md#8-the-honest-statement) keeps its present wording.

- H19 says that someone who can write to the database "can put older data back for about 1 minute". That is true for values, keys, holders, settings under BD8 and personal values. It is **not** true for metadata that no checkpoint covers: names, descriptions, schemas and ordinary grants can be put back or changed at any time without being noticed. Accepted addition: "These time limits do not cover names, descriptions, schemas and ordinary permissions. Someone who can write to our database can change those or put them back at any time, and we may not notice."
  The "up to 1 hour while our evidence store is unreachable" has an exception as well: a removal that a node without a mark had to leave pending can be deleted for as long as the store is out (10.6). Second accepted addition: "If you remove someone while our evidence store is unreachable, that removal can be undone until the store is back."
- H17 says that a recorded request can be repeated "within 30 seconds". That is true for someone who only records. Someone who stands between the client and the server can also send a false time, hold back the envelope that the client then makes, and use it later (13.5, A7). Accepted addition: "Someone who can also intercept the connection may be able to hold a request back and use it later than that."

## 18. Test vectors

| File | What |
| --- | --- |
| [`sealed_protocol_vectors.json`](../../internal/crypto/testdata/sealed_protocol_vectors.json) | The vectors, positive and negative |
| [`sealed_protocol_vectors_test.go`](../../internal/crypto/sealed_protocol_vectors_test.go) | The generator and the first check |
| [`sealed_protocol_check.py`](../../internal/crypto/testdata/sealed_protocol_check.py) | The second check |

The generator is a Go **test file**. Go never links test files into a program, so no server, CLI or web build can reach it. All keys in it are fixed test values and MUST NOT be used.

**What the file holds.** 145 accepted cases and 222 that MUST be refused. Each case is an operation with its input, and an output or a refusal. Most refused cases are an accepted case with one named change, so that change causes the refusal. It can be caught by an earlier check than the one the name suggests: an all-zero X25519 part, for example, also breaks the tag, so that case does not prove that the zero check is there. Examples are a slot moved to another environment, holder, project or org; an inner record moved by someone who has the org key; a slot whose key does not match the commitment; a signature with one half missing, or made without the context or the signer list; two single signatures joined into one; a policy that skips a version, moves a key to another person or lists a removed key; a checkpoint below the floor or with the wrong authenticator; an undo by one person; an approver list signed by the wrong person; a cut-off chain that brings back a removed key or was written a second time; an end-of-contract path that is moved to an earlier checkpoint, or a step 2 without a step 1; a request with another path, body, org or session; and 38 malformed paths, queries and origins.

**What the first check covers.** The Go test makes every case again and compares the file byte for byte. It opens what it sealed with Go's `crypto/hpke`, `crypto/mldsa`, `crypto/ed25519` and `x/crypto`. Sealing uses fixed randomness, which `crypto/hpke` does not allow, so the test has its own HPKE sender and `crypto/hpke` opens the result.

**What the second check covers.** The Python program shares no code with the first. It reads the record layouts **from the tables in this document**, and compares them with the layouts that the Go test declares. A field that is missing, misplaced or mistyped on one side therefore fails, also when the bytes would be the same. It does not read the table of row kinds in 8.3 or the formula for `signing-key` in 8.1. It computes every output again and refuses every bad case. ML-KEM and ML-DSA come from OpenSSL 4.1.0, the classical algorithms from the `cryptography` package 44.0.1, and the hybrid KEM, HPKE, HKDF and HChaCha20 are written out in the program. It is run by hand, not in CI.

**What neither covers.** One author wrote this text, the generator and the second check, so a shared misunderstanding would pass both. The vectors show that two programs agree on bytes. **They do not show that a construction is secure.** There are no vectors for `client_upgrade_required`, for an ML-KEM key that fails the FIPS 203 check, for a public key of the wrong length, apart from one `owner` key in an approver list that is one byte short, for the release recovery set's signatures under an approver list, which list a client starts from, two lists with one `sequence`, a pinned list, an instance record that names another list than the newest, the server's own steps (11.3), the limit of 64 steps, which set a client uses during a switch, a `reserve` key under any other record, the log entry, `age` files, key service calls, browser storage branch B, the environment rows that 10.6 compares, the statements, the ledger entries of 11.4, the rules for `details` in section 14 beyond its encoding, the times behind each step of 11.2, SP17 to SP19, how a pending request is applied, or anything else that depends on timing. The author checked the state rules of 11.2 and 11.4 with a small model that is not kept in the repository. For one org, it tried every crash point together with outages of the two key services, a contract end, and one backup and restore. An undo that fails and a pending cut-off were tried only with two of those three at a time. It does not cover `access`, the evidence store or the lock. It checks the author's own reading of the rules and is not a proof. Nothing checks the values of `access`, `access_cause` and `end_cause`, or that `destroy_not_before` and `state_changed_at` name the right time. Both programs refuse every chain that crosses a restore epoch, and every store entry of another epoch, although 11.1 allows both. When they accept a single checkpoint, they compare the floor only with that checkpoint. The walk before an undo compares the whole chain with every entry.

## 19. Questions for the outside reviewers

The constructions I am least sure of come first.

1. **Cut-off checkpoints (section 11).** The author's own second reading found two holes here, and a reader found a third. All are closed, which is a reason to look here first. Is the chain of 11.1, with its comparison against the store, enough? Is it sound to switch the authenticator from an org-specific MAC to an instance-wide signature, and back? Can someone with the store-signing key prepare something during a cut-off that survives the checks of 11.2 and still weakens the org after the undo? Is the base well defined after a restore? When a check before an undo fails, 11.2 knows one repair: restore the whole instance, for every org. Is that really the only safe one, or is there a sound repair for that org alone?
2. **The roster chain and the server's rows (section 9).** The admin check mixes the signed `may_sign` mark with a row that only the server authenticates. Can a removed or demoted admin still get a policy version accepted? Is `removed` enough against bringing someone back, also across a restore epoch?
3. **The transit envelope (section 13).** Are the bound fields complete? Is the strict spelling of paths and queries tight enough for real proxies? Is a false server time (13.5) worth more than a limit, for example a signed time?
4. **Splitting the seed (6.3).** The KEM half goes to servers, the signing half does not. Is HKDF with separate labels enough separation between keys of an ML-KEM hybrid, Ed25519 and ML-DSA that come from one seed?
5. **Copying a seed (15.4).** The protocol is a commitment, two nonces and an 8-digit code. Is the order of the messages right, and are 8 digits with 10 attempts a day enough? Should an established protocol replace it?
6. **The hybrid signature (8.1).** Both halves sign the same labelled bytes. There is no binding between the two signatures themselves. Does it matter that an Ed25519 verifier may accept small-order public keys that a member registers for themself?
7. **Key commitment (6.1).** Is an HKDF output next to a non-committing AEAD enough here, or should the slot use a committing construction? Should the outer layer and the token slots have a commitment too?
8. **HPKE base mode for slots.** The sender is not authenticated. We rely on the outer layer and the checkpoint. Is there a case where that is not enough, for example with personal values and a stolen org key?
9. **An Internet-Draft KEM for data at rest (CH6).** `0x647a` comes from a draft that expires on 2027-01-07 and that refers to another draft for the hybrid itself. Data sealed now must open for years. Is it acceptable to freeze the bytes in our own vectors?
10. **Set digests (4.4).** Does the RFC 6962 tree with sorted leaves, a size and a name have a collision between sets that we missed?
11. **Salted commitments in the audit chain (section 14).** Is a plain SHA-256 over a random salt and the fields a good enough commitment?
12. **A cut-off while the erasure ledger is out (11.4).** It has to take effect before its ledger entry. Is the state of the custody keys at the two key services a good enough second record for a restore? Is there a better one for the case in which the key services are out as well, that also survives someone who can write to the database?
13. **The custody wrap order (6.2).** The provider sees a ciphertext under the master key. Is there a reason to use the providers' data key functions instead?
14. **Replacing an approver (12.2).** A new list needs the release recovery set and one co-approver or reserve on the list before it. Is the walk from a built-in list sound, also when a client release replaces the stored list? Is a log entry under the previous list's log key worth it, now that losing that key stops new lists, and an outage of the public log delays the removal of a co-approver? Is there a better answer to the key of a former co-approver than a pin?

## 20. Not verified

- **No outside cryptographer has read this.**
- **No independent review has attacked the constructions.** An AI review with that task was stopped by a safety filter before it reported anything. The owner decided on 2026-12-22 that the attack review is part of the assignment for the outside cryptographers ([#2077](https://github.com/Hikyo-Org/Hikyo/issues/2077)).
- That OVHcloud's and Scaleway's key services behave as their SDKs say. The source shows optional associated data for symmetric keys (bytes at Scaleway, a UTF-8 string called `context` at OVHcloud) and a limit of 65,535 bytes of plaintext at Scaleway. No call was made.
- That both key services can schedule a destruction 7 days ahead and cancel it, as KS4 and 11.2 need. GL114 asks the providers.
- Which Rekor version and settings the public instances run. No entry was submitted. On 2026-12-22 Sigstore's default signing configuration named only the v1 instance.
- That browsers return a PRF output on the key origin (#1614).
- That the edge, once chosen, passes a 16 KiB header and leaves the path and query untouched.
- That Go's WASM build of `crypto/hpke` and `crypto/mldsa` runs fast enough in a browser. It was not built or measured.
- The cost of recomputing set digests for a large environment. RB2's performance is W5's to measure.
- `crypto/mldsa` and `crypto/hpke` are not available in every FIPS mode of Go. Hikyo makes no FIPS claim.

## 21. Sources

Read at the source on 2026-12-22, in the version named.

| Subject | Version |
| --- | --- |
| HPKE | [RFC 9180](https://www.rfc-editor.org/rfc/rfc9180), and its successor draft [draft-ietf-hpke-hpke-06](https://datatracker.ietf.org/doc/draft-ietf-hpke-hpke/06/) (2026-11-18) |
| Hybrid KEM for HPKE | [draft-ietf-hpke-pq-05](https://datatracker.ietf.org/doc/draft-ietf-hpke-pq/05/) (2026-07-06, expires 2027-01-07), [draft-irtf-cfrg-concrete-hybrid-kems-04](https://datatracker.ietf.org/doc/draft-irtf-cfrg-concrete-hybrid-kems/04/) (2026-07-24). The first refers to version 03 of the second |
| X-Wing | [draft-connolly-cfrg-xwing-kem-11](https://datatracker.ietf.org/doc/draft-connolly-cfrg-xwing-kem/11/) (2026-09-23) |
| HKDF, ML-DSA in X.509 | [RFC 5869](https://www.rfc-editor.org/rfc/rfc5869), [RFC 9881](https://www.rfc-editor.org/rfc/rfc9881) |
| JSON Pointer | [RFC 6901](https://www.rfc-editor.org/rfc/rfc6901), sections 3 and 4 |
| Go | 1.27.5, source of `crypto/hpke`, `crypto/mldsa` and `crypto/mlkem` |
| Rekor | `sigstore/rekor` `aee3d3ce520d` (latest release v1.6.6), `sigstore/rekor-tiles` `90d3da2dc9bd` (latest release v2.4.11), `sigstore/protobuf-specs` `7b8eb99c5bab`, `sigstore/sigstore` `73d2671800f2`, `sigstore/root-signing` main |
| Key services | `scaleway/scaleway-sdk-go` `25895fc5ce56`, `ovh/okms-sdk-go` `19bdab1760e6` |

FIPS 203, FIPS 204, RFC 6962 and RFC 8032 are cited as the standards that Go implements. They were not read again for this draft.
