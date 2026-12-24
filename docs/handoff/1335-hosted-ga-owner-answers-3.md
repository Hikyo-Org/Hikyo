# Handoff: the owner's third round of answers on hosted GA (1335)

Date: 2026-12-22. It follows [the second round](./1335-hosted-ga-owner-answers-2.md). Tickets: [Wayfinder map: Hikyo hosted service at general availability](https://github.com/Hikyo-Org/Hikyo/issues/1301), the amendment set [#2081](https://github.com/Hikyo-Org/Hikyo/issues/2081), and the encryption ADR's register [#1240](https://github.com/Hikyo-Org/Hikyo/issues/1240).

## Result

All of these were accepted by the owner on 2026-12-22. The [confirmation list](../spec/hosted-ga-owner-confirmations.md#answers-so-far) records each one, and now has a short list of [what is still unanswered](../spec/hosted-ga-owner-confirmations.md#still-unanswered). No locked ADR was changed.

| Point | Answer | Worked out in |
| --- | --- | --- |
| CQ1 | A co-approver or a named reserve must also sign the approver list that replaces a co-approver. The reserve is required before the first paying customer. The same rule decides whose signature counts for a deploy | SY31, GL59, GL91, GL95, GL113, GL177, H10, H21, H30 |
| OC8c | The person the owner trusts stays, without close ties to the co-approver | SY19, GL172, H48 |
| H19, SY30b | One more sentence in H19, and H41 stays as written | Section 8 |
| SS16a, SS27a | Only a plain `active:false` counts. The person who removes a provider confirms | SY28, GL173, GL174 |
| CQ5a | All names inside an org and free text are hidden, and an invoice shows its number and state only | SY29, GL175, the DPA draft |
| SY30a | The older text stays until part 1 of the outside review is done | SY30 |
| OC7a, two points | The refusal after a rename, and the stricter exception for the last person to rename | SY27, proposal 4 |
| SP18, SP19 | As merged, still as a working draft | SY30 |

Not an answer, but in the same change: proposal 3 names HPKE and the transit envelope, which #1240 asked for.

## Next steps

1. The [Sealed protocol draft](../spec/sealed-protocol.md) takes over SY31, under [#2076](https://github.com/Hikyo-Org/Hikyo/issues/2076): row SP11, the row on SY6 in section 1.2, sections 8.1, 11.3, 12.1, 12.2 and 12.4, the rows A7, A13 and A14, the coverage row on the approver list in section 17, a purpose for the reserve, and the notes that call CQ1 and the H19 sentence open.
2. The owner answers what is left in the confirmation list, before the amendment pull requests open.
3. The amendment pull requests under #2081 use the proposals as they stand after this change. Their 14-day notice cannot start before the governance change, [pull request 2057](https://github.com/Hikyo-Org/Hikyo/pull/2057), has merged.

## Blocked on the owner

- Choosing the reserve co-approver, and the person who can reach one of the owner's pieces of each key.
- Who signs a restore when the owner or the co-approver cannot. Neither the key pieces nor the reserve solve that (section 9.1 of the specification).
- Whether the MCP server seals tokens for every org or only for Sealed ones (#1240).

## Checks and reviews

The pull request records which checks and reviews ran, and on which commit. Nobody has built the rule of SY31, and the outside cryptographers have not seen it.
