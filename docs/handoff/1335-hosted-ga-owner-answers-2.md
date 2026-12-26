# Handoff: the owner's second round of answers on hosted GA (1335)

Date: 2026-12-22. It follows [the first round](./1335-hosted-ga-owner-answers-1.md). Tickets: [Wayfinder map: Hikyo hosted service at general availability](https://github.com/Hikyo-Org/Hikyo/issues/1301), the amendment set [#2081](https://github.com/Hikyo-Org/Hikyo/issues/2081), and the two access rules [#2080](https://github.com/Hikyo-Org/Hikyo/issues/2080).

## Result

All of these were accepted by the owner on 2026-12-22. The [confirmation list](../spec/hosted-ga-owner-confirmations.md#answers-so-far) records each one. No locked ADR was changed.

| Point | Answer | Worked out in |
| --- | --- | --- |
| OC50a | The captcha is the invisible check | SY25 |
| OC8b, CQ2 | The backup key is split like the root key, so for now the owner alone can rebuild that one too | SY19 |
| New | Someone the owner trusts, other than the co-approver, must be able to reach one of the owner's pieces of each key | SY19, GL172, H48. The person is not chosen yet |
| CQ3 to CQ5 | Two people may share the co-approver's tasks, a firm is allowed, and the names of customers' projects and contacts stay hidden from them | SY29, GL68, GL175, the DPA draft, proposals 1, 2, 3 and 6 |
| OC6, OC9, OC11 to OC14 | Yes, as the list words them | SY1, SY2, SY6, SY13. IR11 and IR12 keep their unconfirmed details |
| OC19 | The country limit stays until counsel clears the transfer annex | Section 4.13 |
| SP1 to SP19 | Accepted as a working draft, which the outside cryptographers may still change. **Not an approval to build** | SY30 |
| Repair after tampering | For launch, restoring the whole instance is the only repair when an org's records were changed while its keys were off | SY30, H41, #2077 |
| Attack review | Part of the cryptographers' assignment. **Not done** | SY17, #2077 |
| H17, H19 | One addition to each | Section 8.3, proposal 1 |
| SS16 | A SCIM binding that waits for approval accepts `active:false` only | SY28, GL173, proposal 14 |
| SS27 | Removing a provider waits for a person's confirmation when accounts of key holders in a Sealed org would go | SY28, GL174, proposal 12 |

**Still open:** CQ1, who can replace the co-approver. Everything about org names (OC7) is outside this change.

## Next steps

1. The owner answers the details that were added under delegation (the rows that end in a letter), and the remaining rows of the list.
2. When part 1 of the outside review is done, the older text that the protocol draft departs from changes in one go (SY30). Its section 1.2 has the list. Proposals 1, 3, 11 and 15 then need the additions it asks for, with a new classification. The draft itself has to add names and free text to its record of sealed audit fields (SY29).
3. The amendment pull requests under #2081 use the proposals as they stand after this change. Their 14-day notice cannot start before the governance change, [pull request 2057](https://github.com/Hikyo-Org/Hikyo/pull/2057), has merged.

## Blocked on the owner

- Choosing the person who can reach one of the owner's pieces of each key, before the first key ceremony.
- Who signs a restore when the owner cannot act. The key pieces alone do not solve that (SY19).
- CQ1.
- One more gap in H19: a removal that is pending while the evidence store cannot be reached (section 9.1 of the specification).
- A payment provider that can show the co-approver only the number and state of an invoice.

## Checks and reviews

The pull request records which checks and reviews ran, and on which commit. Nobody has tried the SCIM rule with a real directory.
