# Handoff: the owner's fourth round of answers on hosted GA (1335)

Date: 2026-12-23. It follows [the third round](./1335-hosted-ga-owner-answers-3.md). Tickets: [Wayfinder map: Hikyo hosted service at general availability](https://github.com/Hikyo-Org/Hikyo/issues/1301) and the amendment set [#2081](https://github.com/Hikyo-Org/Hikyo/issues/2081).

## Result

Accepted by the owner on 2026-12-23. Each answer accepts a recommendation. No locked ADR was changed.

| No. | Answer | Worked out in |
| --- | --- | --- |
| OC2 | Outside cryptographers approve the protocol design before any Sealed code. A free beta may open before the rest of the review is finished, with a public statement that says so and **tells people not to store real production secrets in it**. Paying customers wait | SY17, H42, GL9, GL70 |
| OC3 | Two people confirm before a shred that the org's own admins did not approve | Section 4.12, SY18, GL112, GL113 |
| OC4 | One org admin can end the contract, and any other admin can stop that | Section 4.12, H30, GL112 |
| OC10 | Closing the service or a region ends every contract there, after at least 90 days' public notice and then the same 37 days | Section 4.12, H30, GL112 |

## Where an answer meets an earlier decision

These are owner decisions in tickets, not locked ADRs. Their text in the tickets is unchanged.

- **OL3 and KS7, beside OC10.** OL3 says that a contract end is never the staff's choice, and KS7 that the hoster never shreds without the customer. Closing the service is Hikyo's choice, so OC10 is an exception for every org in a region or on the service. For a single org both stand as they were.
- **KS4 and OL4, beside OC3.** They request the destruction of the keys when the 7 days start. MB13 requests it only after the second confirmation. The owner accepted the two confirmations, and was not asked about this later moment.

## Next steps

1. The owner answers what is left in the [confirmation list](../spec/hosted-ga-owner-confirmations.md#still-unanswered): 46 of the 65 rows, 13 details and the MCP question.
2. **In January, in one pull request, and each only after its amendment has merged:**
   - *Hostile releases.* Section 8 of the specification gets the exact sentence that [pull request 2156](https://github.com/Hikyo-Org/Hikyo/pull/2156) adds to the present honest statement. Section 8 will replace that statement, so the sentence would otherwise be lost.
   - *One maintainer who approves their own release.* [Pull request 2184](https://github.com/Hikyo-Org/Hikyo/pull/2184) was withdrawn on 2026-12-24. [Pull request 2235](https://github.com/Hikyo-Org/Hikyo/pull/2235) replaces it: two people are needed only for `recovery-2` and recovery bridges, and one person may make every other release, without an end date. The owner ended its notice early on 2027-01-01. [Proposal 24](../spec/hosted-ga-amendments.md#24-stable-workflow-signing) says that the rule "stays for publishing a release". That is right again for ordinary releases. Check only whether the row must name the exception for `recovery-2` and bridges.

## Blocked

- A co-approver has to accept the two confirmations before a shred (GL68).
- Counsel has to check the notice period for closing the service or a region.
