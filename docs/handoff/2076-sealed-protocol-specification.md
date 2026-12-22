# Handoff: Sealed protocol specification (2076)

Date: 2026-12-22. Ticket: [Write the Sealed protocol specification](https://github.com/Hikyo-Org/Hikyo/issues/2076), part of W1 in the [build order](../spec/hosted-ga.md#10-build-order).

## Result

| File | Content |
| --- | --- |
| [sealed-protocol.md](../spec/sealed-protocol.md) | The draft: answers to section 9.2, every format, limits, threat table, questions for the outside reviewers, what was not verified |
| [sealed_protocol_vectors.json](../../internal/crypto/testdata/sealed_protocol_vectors.json) | Test vectors, accepted and refused |
| [sealed_protocol_vectors_test.go](../../internal/crypto/sealed_protocol_vectors_test.go) | Generator and first check. A Go test file, so no build can contain it |
| [sealed_protocol_check.py](../../internal/crypto/testdata/sealed_protocol_check.py) | Second check, run by hand. Reads the record layouts from the specification |

It is a **draft**. No product Sealed code was written. No ADR, owner decision or ticket was changed. Section 1.2 of the draft lists where it proposes something else than an earlier decision. The ticket stays open until outside cryptographers have reviewed the text.

After a change to a format: change the tables in the specification and the layouts in the Go test, then run

```sh
go test ./internal/crypto/ -run TestSealedProtocolVectors -update-sealed-vectors
python3 internal/crypto/testdata/sealed_protocol_check.py
```

## Next steps

1. The owner answers the points below.
2. The outside review ([#2077](https://github.com/Hikyo-Org/Hikyo/issues/2077)) starts with section 19 of the specification.
3. Formats marked **not frozen** (section 3) are frozen only after the confirmation they wait for, and after the review.
4. Sealed code waits for the review (SY17, GL9).

## Blocked on the owner

- **OC6, OC9, OC11, OC12, OC13, OC14.** Section 3 of the specification says what changes with each answer.
- **SP1 to SP19,** decided under delegation, need confirmation. Section 1.2 names the ones that depart from earlier text: BD8, RB2 to RB4, KS2 to KS4, KS9, KS11, S3, OL3, OL4, OL6, OL8, OL9, OL11, MB12, MB14, MB15, SS4, MK5, SY2, SY6, DU1, the token type list and the `reason` list.
- **The passkey test ([#1614](https://github.com/Hikyo-Org/Hikyo/issues/1614)).** SP6 and the browser formats depend on it.
- **H19 and H17** are not fully true as worded. Section 17 says why.
- **Who holds the release recovery keys** (CQ1 in pull request 2137). The approver list needs two people only if one person does not hold all of those keys (section 12.2).
- **The recovery key string** needs a new type, `rk`, in the closed list of the [machine-identities ADR](../adr/machine-identities.md).
- **SY6** says that the approver list has an `ed25519+mldsa65` signature and that the log holds the Ed25519 half. The first does not match the release recovery keys, and Rekor does not accept the second. SP5 and SP11 say what to do instead.
- **RB2** lists what the environment record covers. SP10 adds snapshot entries and personal values.
- **A shred whose key service never answers** still ends as `shredded`, even if that is true of both services. The receipt names each key whose destruction nobody confirmed (SP19). After a cancel that came in time, the org stays `shred-pending` instead, until the service answers or the org's quorum gives up the cancel.
- **Envelope kinds 10 to 19** go into the encryption-model amendment ([proposal 3](../spec/hosted-ga-amendments.md)).

## For W9

Section 11.4 of the specification lists the entries that the erasure ledger must hold. The ledger must be able to write several entries all or none. W9 still has to say what a cut-off, a cancel and a release do while the ledger cannot be reached, and how entries are protected against forging.

## Checks and reviews

The pull request records which checks ran, and on which commit.

- An AI review checked the draft against the GA specification and the vectors. Its confirmed findings are fixed.
- **Not done:** the independent AI review that should attack the constructions. A safety filter stopped it before it reported anything. It was not tried again. The agent that manages the work read the whole text once and found five problems, now fixed. It uses the same model as the author, so that is not a replacement.
- Neither replaces the outside review, and neither counts for GL9.
