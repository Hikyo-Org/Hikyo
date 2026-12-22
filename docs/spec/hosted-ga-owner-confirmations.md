# Hosted service GA: owner confirmation list

Status: **2026-12-22. The owner has confirmed none of these.** This list belongs to the [GA specification](./hosted-ga.md).

The owner delegated these decisions. Agents made them, and the specification builds on them. Each stays open until the owner confirms or changes it. Items marked "SY" were decided while writing the specification, in [section 6](./hosted-ga.md#6-synthesis-decisions).

The order is by how hard a choice is to take back, then by its effect. Each row gives the choice, the runner-up, and what would have changed the choice. "Decide by" names the first point at which changing your mind gets expensive.

## 1. Hard or impossible to undo

| No. | Decision taken | Runner-up | What would change it | Decide by |
| --- | --- | --- | --- | --- |
| OC1 | **A separate domain for the hosted service, with an origin per instance** ([IR1 to IR3][r1328]) | Subdomains of `hikyo.app` | Moving the docs, demo and analytics off `hikyo.app` | Permanent once the first customer registers a passkey |
| OC2 | **Two people before a shred that the customer's own quorum did not approve.** The outside co-approver confirms before the cut-off and again before the shred ([MB13][r1324]) | One instance administrator, with the 30 and 7 days as the only brake | The co-approver declining the task | First outside org. A shred cannot be undone |
| OC3 | **One org admin can end the contract, and any other admin can withdraw that** ([MB12, MB14][r1324]) | The full deletion quorum for ending a contract too | Customers finding one admin's power to start a 37-day path to a shred too much | First outside org |
| OC4 | **Hikyo never prunes audit rows early, even when an instance runs out of space, and says so in public** ([AS6][r2058]) | Keep the rule, but leave it out of the honest statement | Counsel objecting to the wording | Publication. Taking the promise back later is a weakening change |
| OC5 | **Order rows collapse after 365 days** ([AS11][r2058]). This weakens a decision the owner made (AO3), so it is only proposed | Keep them for the life of the org, and accept the growth | Customers or auditors needing to link old exports hash by hash | Before the audit order ships. Collapsed rows cannot be rebuilt |
| OC6 | **Abuse never leads to deletion by Hikyo.** The org stays suspended without an end date ([SA16][r1613]) | A fourth contract-end cause, with two people, at least 30 days after the suspension and no appeal open | Counsel saying that keeping the data is itself a problem | First outside org |
| OC7 | **An instance signing key, and clients that refuse when the check fails** ([IR11, IR12][r1328]) | TLS alone at GA, with the gap stated | The co-approver not being able to renew records reliably. An expired record stops every hosted CLI, CI job and operator. A stronger version would also list the TLS key, and would cause an outage whenever that key changes unplanned | First client release that enforces it |
| OC8 | **Org names are no longer unique** ([IR7][r1328]) | Keep uniqueness, and give a new org a generated name that its admin changes later | Self-hosted tools that find an org by name | Before signup opens. Two orgs with one name cannot be split afterwards |
| OC9 | **No org moves between instances** ([IR15][r1328]) | A move the customer runs, with a guided checklist | A need to empty an instance, or a large customer outgrowing one | First instance that fills up |

## 2. Promises in the contract

These become hard to change once customers have signed. Counsel has reviewed none of them.

| No. | Decision taken | Runner-up | What would change it |
| --- | --- | --- | --- |
| OC10 | **An objection to a new sub-processor holds up the change for the whole instance, for 81 days or more from the notice** ([DP6][r1621]) | The customer may leave, but the change starts on day 30 anyway | Keeping two providers for that long costing more than Hikyo can carry, or free orgs using objections to stall changes |
| OC11 | **Org ids stay in incident records for 5 years** ([DP8][r1621]) | 1 year, the same as the evidence store | Counsel saying Hikyo has no basis to keep them that long |
| OC12 | **The Commission's standard clauses, unchanged** ([DP2][r1621]) | Our own text | Counsel finding that the records in DP9 cannot be squared with Clause 10(d) |
| OC13 | **No customers outside the EEA, unless their country has an adequacy decision, until counsel clears the transfer annex** ([DP3][r1621]) | Accept them from day one with the annex as it stands | Early customers waiting there |
| OC14 | **An urgent sub-processor change can start after 72 hours** ([DP6][r1621]) | No exception, always 30 days | Counsel saying 72 hours is not enough time to object |
| OC15 | **An unpaid org becomes read-only 14 days after the due date, and its contract ends no sooner than 60 days after that.** No shred before day 111 ([MB11, MB12][r1324]) | 30 days before read-only, for more goodwill | Counsel's advice on notice of default, or consumer customers |

## 3. Security

| No. | Decision taken | Runner-up | What would change it |
| --- | --- | --- | --- |
| OC16 | **Raw bearer service-account tokens stay refused in Sealed orgs**, now that the unsealer is gone (R5, SY1) | Accept them, and state that anyone who sees traffic after TLS ends can read them | Early customers with clients that cannot seal |
| OC17 | **The signed org policy stays, as an allowlist signed by an admin's own key** (R6, SY2) | Rely on the rows the server signs, until the unsealer exists | The admin signature on every new key turning out to block teams |
| OC18 | **The web app may ask for keys within limits:** unlock per environment, silent reads inside it, and a passkey confirmation for every write and any other read (SC10 over KC12, SY14) | A confirmation for every request | The owner's test showing that even this many prompts is too many |
| OC19 | **The hoster's service is a machine with instance rights, limited to usage, limits, announced billing suspensions and release** ([MB6][r1324]) | A person applies every change by hand | So few paying orgs at launch that manual work is fine. That would avoid amending the permission-model ADR |
| OC20 | **A lost site is restored at a second, named site in the same country**, never at the backup provider (SY4) | Restore at the backup provider, and drop the promise that it holds only ciphertext | No second site being affordable in a region |
| OC21 | **Two new incident classes and an emergency end for a broken envelope version** (SY9) | Treat both as a hostile release, and rotate everything | The co-approver or a reviewer finding a class too narrow |
| OC22 | **Replacing secrets after leaving a Standard org is advised, not required** ([IM9][r2053]) | Mark each imported environment until its secrets are replaced | Customers reading "Sealed" as covering the old copies too |
| OC23 | **Nothing that grants access moves in an import** ([IM6][r2053]) | Invite the old members automatically | Early customers with many members and no sign-in of their own finding the invitations the main obstacle |
| OC24 | **The import creates projects, keeps classifications and adds required rules afterwards** ([IM3, IM5][r2053]). This relaxes three locked rules | The customer creates each project first, and every key arrives as `secret` | A way for a wrong classification to reach more people in the new org than in the old one |
| OC25 | **The web app setting that shows or hides values stays** (R4, SY3) | Drop it, because no unsealer verifies it | Customers misreading "hidden" as a guarantee |
| OC26 | **Hikyo's own signatures are hybrid** (SY6) | Ed25519 alone at GA | The log or a key device not supporting ML-DSA |
| OC27 | **Audit rows of orgs suspended for abuse stay for their full period. Instance trail limits belong to the ops spec. Repeated security actions have no hard stop** (SY12) | Remove such rows early, and stop repeated security actions at a limit | A flood of security actions that fills an instance |
| OC28 | **While an org is cut off, audit copies are sealed to a public key.** The protocol specification settles how state changes are signed (SY13) | Store those events without the personal fields | The external reviewers objecting |
| OC29 | **SCIM `DELETE` removes the account and all its grants** when it exists only through the org's provider (SY16) | Remove only the grants SCIM gave | Directories that send `DELETE` for temporary leave |

## 4. Money, scale and limits

| No. | Decision taken | Runner-up | What would change it |
| --- | --- | --- | --- |
| OC30 | **About 1,000 orgs and 50 fetches a second for a full instance, tested at double, and paying for that test** ([LT1 to LT5][r1620]) | Half that, for a cheaper test | A launch plan with fewer or much larger customers |
| OC31 | **Free orgs get 120 fetch units a minute, charged by size, and share half the instance cap** ([LT9, LT10][r1620]) | 300 units, today's number | Evidence that real environments mostly deliver hundreds of values |
| OC32 | **Writes in one org queue instead of retrying.** This changes RB2 ([LT8][r1620]) | Retry only, at 1 write a second | A measured write transaction under about 10 ms |
| OC33 | **60 error-seconds per rollout and a 24-hour soak** ([LT15, LT17][r1620]) | 120 seconds and 72 hours | A test that cannot reach 60 seconds, or a defect that shows only after a day |
| OC34 | **Hold callers to their usual rate at the audit allowance** ([AS4][r2058]) | Only warn, and let a person act | The flood gate failing, or held orgs missing secret changes in practice |
| OC35 | **100,000 audit rows a week by default** ([AS3][r2058]) | 200,000 | More than 5% of real orgs on default limits reaching 80%, with room left on the instance |
| OC36 | **90 days of access audit on hosted instances, although it probably sets their size** ([load targets][r1620], item 5) | A shorter hosted default, or moving old rows to cheaper storage | Measured bytes per row |
| OC37 | The same 90 days, seen from audit storage ([AS9][r2058]) | 30 days | Measured rows more than twice the estimate, without AS10's envelope making up for it |

OC36 and OC37 are one choice, raised by two tickets. One answer settles both.

## 5. Product and service

| No. | Decision taken | Runner-up | What would change it |
| --- | --- | --- | --- |
| OC38 | **Appeals go to a second named person, within 24 hours after a direct suspension** ([SA15][r1613]) | The owner decides every appeal | Nobody suitable accepting the role before launch |
| OC39 | **Only a person can suspend for abuse, usually after a 72-hour question** ([SA12, SA13][r1613]) | Automatic suspension on the source-network signal | Real malware use that outruns the person on call |
| OC40 | **No captcha, proof of work or payment card at GA.** A determined flood can stop new email signups for a while ([SA3, SA5][r1613]) | A payment card for local email signups | Junk using up the new-org budget or the cap on 3 days in a month |
| OC41 | **Throwaway mail domains are refused outright** ([SA6][r1613]) | Accept them and only count them | Real customers being turned away |
| OC42 | **One central billing service without customer logins** ([MB7, MB8][r1324]) | A separate billing login | Finance teams needing self-service without being org members |
| OC43 | **A static list of instances, and no lookup** ([IR5][r1328]) | An emailed list of your instances | More than about five instances in a region, or support load from lost addresses |
| OC44 | **The `hikyo` import source is GA work** ([IM2][r2053]) | Open GA with documented manual steps and their losses | Early customers who all start empty |
| OC45 | **History and the audit trail stay behind** ([IM1, IM8][r2053]) | Keep the old trail as a sealed, read-only attachment marked as unverified | A customer or auditor who must keep both in one place |
| OC46 | **Four milestones: a first launch may come before general availability** (SY15). The gate list assigns each gate to one | One launch, with import and unattended access included | The owner wanting a single opening |
| OC47 | **The region holds security and privacy contacts** (SY5) | The billing service holds them, and MB9 changes | None foreseen |
| OC48 | **The end-of-contract path works wherever custody keys are used**, self-hosted included (SY7) | Hosted only, against MB2 | None foreseen |
| OC49 | **Location rules, clarified:** mail, metrics, the payment company and what a customer sees (SY8) | Reopen each ticket | Counsel reading the DPA differently |
| OC50 | **Changing instance creates a new org and a new billing customer** (SY10) | Carry the billing customer over | A customer with a long prepaid contract |
| OC51 | **Order and load:** names before signup, encryption before the transaction opens, and the appender's rate as the cap (SY11) | Settle each during the build | The first load test |

## 6. Other things only the owner can do

These are not confirmations. The build waits for them.

1. **Test real passkeys** in Chrome, Firefox and Safari, with the script in the [prototype ticket][t1614]. It decides how the web app opens values.
2. **Choose and buy the hosted domain**, after OC1.
3. **Ask the outside co-approver** whether they accept every task: deploys, restores, DNS changes, instance records and shreds.
4. **Name** a deputy for vulnerability reporting, and a second person for abuse appeals.
5. **Engage counsel** for the DPA, the terms, the Cyber Resilience Act and the Digital Services Act.
6. **Choose and pay** the external cryptographic reviewers (gate 9), the hosting, custody, evidence and backup providers, and the load test.
7. **Form the company** and move the trademarks and release control to it.
8. **Decide whether `eu-de` alone counts as general availability**, if no second Dutch backup provider qualifies.
9. **Merge the governance change**, not before its public notice closes on 2027-01-05 at 00:00 UTC, and then freeze the amendment set.

<!-- links -->

[r1324]: https://github.com/Hikyo-Org/Hikyo/issues/1324#issuecomment-7929877381
[r1328]: https://github.com/Hikyo-Org/Hikyo/issues/1328#issuecomment-7929946361
[r1613]: https://github.com/Hikyo-Org/Hikyo/issues/1613#issuecomment-7930019888
[r1620]: https://github.com/Hikyo-Org/Hikyo/issues/1620#issuecomment-7930155929
[r1621]: https://github.com/Hikyo-Org/Hikyo/issues/1621#issuecomment-7930292598
[r2053]: https://github.com/Hikyo-Org/Hikyo/issues/2053#issuecomment-7930452048
[r2058]: https://github.com/Hikyo-Org/Hikyo/issues/2058#issuecomment-7930938281
[t1614]: https://github.com/Hikyo-Org/Hikyo/issues/1614
