# Handoff: the owner's first answers on hosted GA (1335)

Date: 2026-12-22. It follows [the GA specification](./1335-hosted-ga-specification.md). Tickets: [Wayfinder map: Hikyo hosted service at general availability](https://github.com/Hikyo-Org/Hikyo/issues/1301) and the amendment set, [#2081](https://github.com/Hikyo-Org/Hikyo/issues/2081).

## Result

The owner answered eight points of the [confirmation list](../spec/hosted-ga-owner-confirmations.md). The answers are in the "Answers so far" table there, and worked out in the [specification](../spec/hosted-ga.md) as shown here. The gates, the amendment proposals and the DPA draft follow them. No locked ADR was changed.

The list of the co-approver's tasks (section 14 of the [gate list](../spec/hosted-ga-gates.md#14-the-co-approvers-tasks)) also gained the tasks that other rules already asked for. Section 7 of the confirmation list records five open questions about the co-approver, with recommendations. None of them is decided.

| Point | Answer | Worked out in |
| --- | --- | --- |
| OC1 | A separate domain, chosen by the owner, whose name is recorded once it is bought | Section 4.7, GL87 |
| OC5 | Audit rows are never pruned early, on the condition that the owner is told at 50%, 75%, 85%, 90%, 95% and 100% full, with frequent reminders from 90% | SY22, GL168, GL169 |
| OC7 | Not accepted, under investigation | SY11, section 9.1, GL89, proposals 4 and 12 |
| OC8 | The owner keeps the third escrow share for now. If Hikyo grows, a notary keeps it. That is prepared now, with no fixed moment | SY19, H48, GL15, GL16, GL164. The owner alone can rebuild the root key. Under delegation, the same holds for the backup key |
| OC16 | A customer can object and leave, or host Hikyo themselves | SY23, H49, GL155, GL156, the DPA draft. An objection does not hold up the change |
| OC36 | Half the size and half the load test | SY24, GL126 |
| OC50 | A captcha | SY25, GL165, GL166. Under delegation: a proof of work that Hikyo hosts itself, with ALTCHA |
| OC51 | Throwaway mail domains refused, `+alias` accepted, at most 3 free orgs per inbox | SY26, GL167 |

Every other row of the list is still unanswered.

## Next steps

1. The owner answers the details that were added under delegation (OC1a to OC51a in the list), and the remaining rows.
2. The investigation of org names reports. Then IR7, SA7, GL89, proposals 4 and 12, and [#2106](https://github.com/Hikyo-Org/Hikyo/issues/2106) get their text. #2106 cannot start before that.
3. When the domain is bought, record its name in the specification and in [#2082](https://github.com/Hikyo-Org/Hikyo/issues/2082). Nothing public names it before that.
4. The amendment pull requests under #2081 use the proposals as they stand after this change.

## Blocked on the owner

- Buying the domain. The holder must meet the registry's conditions.
- Four separate offline places for the escrow shares, before the first key ceremony.
- Who, if anyone, may reach those shares when the owner cannot act.
- Five questions about the co-approver, CQ1 to CQ5 in the [confirmation list](../spec/hosted-ga-owner-confirmations.md#7-open-questions-about-the-co-approver). CQ1 comes first, because the two-person checks on instance records and contract ends rest on it, and perhaps those on deploys.
- Counsel's answer on GDPR Article 28(2): question 3 in section 10 of the [DPA draft](../research/hosted-dpa-content.md).

## Checks and reviews

The pull request records which checks and reviews ran, and on which commit. The signup check has been compared on paper only: nobody has built it, timed it or tried it with a screen reader.
