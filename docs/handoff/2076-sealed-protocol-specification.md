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

1. The outside review ([#2077](https://github.com/Hikyo-Org/Hikyo/issues/2077)) starts with section 19 of the specification. It includes the attack review.
2. The owner answers the points that are still open below.
3. No format is frozen before that review. Section 3 lists what else some of them wait for.
4. Sealed code waits for the review (SY17, GL9).

## Accepted by the owner on 2026-12-22

- **SP1 to SP19** as a working draft, except how SP14 seals names and free text (section 14). That came later, and was decided under delegation. The outside cryptographers may still change them, and this is not an approval to build on the formats.
- **OC6, OC9, OC11, OC12, OC13 and OC14,** as the [confirmation list](../spec/hosted-ga-owner-confirmations.md) words them.
- **Restoring the whole instance** is the only repair at launch when the check before an undo fails (section 11.2). The question about a gentler repair for one org stays in section 19.
- **The attack review** is part of the assignment in #2077. It has not been done.
- **One addition to H17 and two to H19.** The second one to H19 covers a removal that is pending while the evidence store is out. Section 17 has the text. They enter the honest statement through the amendment procedure.
- **The backup key** is split like the root key.
- **CQ1 (SY31):** a co-approver or a named reserve on the previous approver list must also sign the list that replaces a co-approver. SP20 in section 12.2 works this out. Its details are under delegation: that it goes for every new list, a purpose of its own for the reserve, the steps, the log entry for each list, and what happens if nobody can sign.
- **The approver list's `log_key`** (decided on 2026-12-23, sections 12.2 and 12.4). The owner holds it, separate from their approver key and from the release recovery keys, with two encrypted offline copies in two different places. The co-approver and the reserve get no copy. If every copy is lost, a release has to bring a new starting list.
- **What SP18 and SP19 say on three points.** An undo that came after the backup needs a new quorum after a restore. Once each key service was asked to destroy its key, a shred also ends when one never answers, and the receipt names each key whose destruction nobody confirmed. While a cancel that came in time is under way, silence does not make the org `shredded`. SP19 says how such a cancel ends. After a cancelled shred, an org that was open needs a separate undo.

## Still open for the owner

- **Section 1.2** lists where the draft departs from earlier text. The lines that name one of SP1 to SP19 were accepted with it, as a working draft. The other lines still need an answer, apart from the OL9 line on cancelling a shred, which is accepted. Together they concern BD8, RB2 to RB4, KS2 to KS4, KS9, KS11, S3, OL3, OL4, OL6, OL8, OL9, OL11, MB12, MB14, MB15, SS4, MK5, SY2, SY6, SY18, IR12, DU1, the token type list and the `reason` list. The earlier text stands until it is amended.
- **The passkey test ([#1614](https://github.com/Hikyo-Org/Hikyo/issues/1614)).** SP6 and the browser formats depend on it.
- **SY31 and H21 do not fully match SP20,** for W3 or a later round. They say that the release recovery keys and the key of a former co-approver or reserve can mislead a client that has not seen the newer approver list. By step 5 of section 12.2, that also takes the `log_key` of the list that the client has. On this point the GA specification states slightly more risk than there is. On another it states less: a step to a new list waits for the public log, so an outage delays taking a co-approver off the list, and a lost `log_key` also needs a new starting list. SY31 names neither. H21 changes only through the amendment procedure.
- **The recovery key string** needs a new type, `rk`, in the closed list of the [machine-identities ADR](../adr/machine-identities.md).
- **SY6** says that the approver list has an `ed25519+mldsa65` signature and that the log holds the Ed25519 half. The first does not match the release recovery keys, and Rekor does not accept the second. SP5 and SP11 say what to do instead.
- **RB2** lists what the environment record covers. SP10 adds snapshot entries and personal values.
- **Envelope kinds 10 to 19** go into the encryption-model amendment ([proposal 3](../spec/hosted-ga-amendments.md)).

## For W9

Section 14 needs a list of the readable strings per event type. Every string that is not on it is sealed. W9 also fixes the form of the readable part, and moves every name that an org chose out of the keys of a payload.

Section 11.4 of the specification lists the entries that the erasure ledger must hold. The ledger must be able to write several entries all or none. Until W9 decides otherwise, every change that needs an entry is refused while the ledger cannot be reached, a cut-off, a suspension, a cancel and a release among them. **For a cut-off, W9 must change that.** It has to take effect at once, with the entry following later, and W9 has to say how a restore in between learns of it (section 11.4). When this is merged, the same requirement goes into the ticket for W9. W9 also has to say how entries are protected against forging.

## Checks and reviews

The pull request records which checks ran, and on which commit.

- An AI review checked the draft against the GA specification and the vectors. Its confirmed findings are fixed.
- **Not done:** the independent AI review that should attack the constructions. A safety filter stopped it before it reported anything. It was not tried again, and it is now part of #2077. The agent that manages the work read the whole text once and found five problems, now fixed. It uses the same model as the author, so that is not a replacement.
- Neither replaces the outside review, and neither counts for GL9.
