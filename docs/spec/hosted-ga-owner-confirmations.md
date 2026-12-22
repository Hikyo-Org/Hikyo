# Hosted service GA: owner confirmation list

Status: **2026-12-22. The owner has answered eight of these 65: OC1, OC5, OC7, OC8, OC16, OC36, OC50 and OC51.** Every other row is still unanswered. This list belongs to the [GA specification](./hosted-ga.md).

The owner delegated these decisions. Agents made them, and the specification builds on them. It covers the choices raised by the tickets closed on 2026-12-21 and later, and those made while writing the specification. Each stays open until the owner confirms or changes it. Items marked "SY" were decided while writing the specification, in [section 6](./hosted-ga.md#6-synthesis-decisions).

The order is by how hard a choice is to take back, then by its effect. Each row gives the choice, the runner-up, and what would have changed the choice. "Decide by" names the first point at which changing your mind gets expensive. In sections 2 to 5 that point is the same for almost every row: **before the amendment pull requests open**, because a later change can need a new review and a new 14-day notice. Decide OC23 with the passkey test, before W8 starts, and the numbers in section 4 before the load test.

## Answers so far

All on 2026-12-22. The second column says what the owner decided. "What followed" was worked out by an agent under delegation, and its open details are in the table below this one.

| No. | What the owner decided | What followed |
| --- | --- | --- |
| OC1 | **Confirmed.** The hosted service gets a domain of its own | A separate domain, chosen by the owner, whose name is recorded once it is bought |
| OC5 | **Confirmed, on a condition.** The owner is told when an instance is 50%, 75%, 85%, 90%, 95% and 100% full, with frequent reminders from 90% | Audit rows are never pruned early. The owner is told at each level. When the storage is really full, every audited operation fails, deliveries included ([SY22](./hosted-ga.md#6-synthesis-decisions)) |
| OC7 | **Not accepted, under investigation.** The owner does not agree that org names are not unique | IR7 is on hold, with everything built on it: SA7, the gate GL89, parts of proposals 4 and 12, and ticket [#2106](https://github.com/Hikyo-Org/Hikyo/issues/2106). Signup on a hosted instance cannot open before there is an answer |
| OC8 | **Changed, to the runner-up.** The owner keeps the third escrow share, because Hikyo is only starting. If Hikyo grows, a notary keeps it. That is prepared now, and has no fixed moment | **The owner alone can rebuild the root key.** Under delegation, the same holds for the backup key (OC8b). The honest statement says both (H48). The handover to a notary is described now, without a date (SY19) |
| OC16 | **Changed, to the runner-up.** A customer may object and leave. Someone who does not want the hosted service as it is offered can host Hikyo themselves | An objection no longer holds the change. A customer who objects may still have data on the instance when the new company starts. To be gone first, an org starts deleting itself by day 23 (SY23) |
| OC36 | **Changed, to the runner-up.** Half the size and half the load test | A full instance is about 500 orgs and 25 fetches a second, tested with 50 a second from 1,000 orgs. Every number that follows is calculated again (SY24) |
| OC50 | **Changed.** Signup gets a captcha | A check that Hikyo hosts itself, when someone creates an org by email. It is a proof of work, so there is no puzzle (SY25) |
| OC51 | **Confirmed, with two additions.** Throwaway mail domains are refused, `+alias` addresses are allowed, and one inbox can have at most 3 free orgs | The cap counts the free orgs that exist on the instance (SY26) |

**Details added to these answers, still to be confirmed.** An agent chose them under delegation.

| No. | Decision taken | Runner-up | What would change it |
| --- | --- | --- | --- |
| OC1a | **The holder must meet the registry's conditions,** and the runbook says how that stays so. If a person buys the domain first, it moves to the BV when that exists. The name is permanent from the first passkey, and losing it would lose every passkey | Check the conditions only when buying | None foreseen |
| OC5a | **Reminders until the measure drops:** daily from 90%, every 4 hours from 95%, hourly at 100%. Acknowledging one stops neither the reminders nor the next level. They count for each measure of LT11, and come from outside the database | Daily only | Too many messages from one measure that hovers around a level |
| OC5b | **At a really full volume the instance stops** rather than work without audit rows, and a cut-off then fails as well (SY22) | Keep a small reserve that only security actions may use | The owner wanting a cut-off to work on a full instance. That needs a design of its own |
| OC8a | **No date and no fixed trigger for the notary, and a yearly reminder.** The owner judges when Hikyo has grown enough. The first paying customers are served while the owner alone can rebuild the keys, and H48 says so | A fixed moment, such as a number of customers | Counsel, a customer or the outside reviewers finding it too weak |
| OC8b | **The backup key follows the same rule,** with escrow shares of its own. The owner then keeps four shares in four separate places | A notary for the backup key only | Four separate places turning out not to be practical |
| OC16a | **The last safe day to start deleting is day 23,** and the notice names it. The org needs two admins, or one with a recovery key, to delete itself. The urgent 72-hour path stays (OC20). An org created while a change is pending accepts the new list with the DPA, and has no separate right to object to it | A longer notice, such as 45 days, so that ending the contract also finishes in time | Counsel saying that 30 days with a free exit is not a real chance to object |
| OC36a | **What does not halve:** the limits per org, latency targets, restore targets, the 1.1 TB example, three zones, and the cap of about 300 fresh orgs (SY24) | Halve the limits per org too | The load test |
| OC50a | **An invisible proof of work, with ALTCHA,** on the hosted signup page only, and off by default for self-hosters. It adds little against a determined attacker (SY25) | Cap, with a looser content security policy and a second server. Or a visible puzzle, which shuts some people out | The owner having meant a visible puzzle, or ALTCHA no longer being maintained |
| OC51a | **The cap counts free orgs that exist,** suspended ones included, per instance and for federated signup too. "Free" means on the default limits. A hoster can raise it (SY26) | Count every org ever created, and keep that record after deletion | People creating and deleting orgs in a loop |

## 1. Hard or impossible to undo

| No. | Decision taken | Runner-up | What would change it | Decide by |
| --- | --- | --- | --- | --- |
| OC1 | *Answered: confirmed.* **A separate domain for the hosted service, with an origin per instance** ([IR1 to IR3][r1328]) | Subdomains of `hikyo.app` | Moving the docs, demo and analytics off `hikyo.app` | Permanent once the first customer registers a passkey, a beta user included |
| OC2 | **Outside cryptographers review the protocol specification before Sealed code is written**, as the locked ADR says. **A free beta may then open before the rest of gate 9 is finished**, with a public statement that the review is not finished (SY17) | For the code: amend the ADR so that it may start earlier. For the beta: move all of gate 9 to the first launch | For the code: the review taking so long that nothing else can go on. For the beta: a user storing real production secrets, or the reviewers finding a serious fault late | Before W4 to W8 start, and before the first outside org |
| OC3 | **Two people before a shred that the customer's own quorum did not approve.** The outside co-approver confirms before the cut-off and again before the shred ([MB13][r1324]) | One instance administrator, with the 30 and 7 days as the only brake | The co-approver declining the task. MB13 also changes when destruction is requested (OL4, KS4), which was the owner's decision | First outside org. A shred cannot be undone |
| OC4 | **One org admin can end the contract, and any other admin can withdraw that** ([MB12, MB14][r1324]) | The full deletion quorum for ending a contract too | Customers finding one admin's power to start a 37-day path to a shred too much | First outside org |
| OC5 | *Answered: confirmed, on a condition.* **Hikyo never prunes audit rows early, even when an instance runs out of space, and says so in public** ([AS6][r2058]) | Keep the rule, but leave it out of the honest statement | Counsel objecting to the wording | Publication. Taking the promise back later is a weakening change |
| OC6 | **An instance signing key, and clients that refuse when the check fails** ([IR11, IR12][r1328]) | TLS alone at GA, with the gap stated | The co-approver not being able to renew records reliably. An expired record stops every hosted CLI, CI job and operator. A stronger version would also list the TLS key. That would stop an attacker with a false certificate from relaying traffic, but would cause an outage whenever that key changes unplanned | Before the W1 formats freeze. After that, the first client release that enforces it |
| OC7 | *Not accepted, under investigation.* **Org names are no longer unique** ([IR7][r1328]) | Keep uniqueness, and give a new org a generated name that its admin changes later | Self-hosted tools that find an org by name | Before signup opens. Two orgs with one name cannot be split afterwards |
| OC8 | *Answered: the runner-up was chosen. The text here is what was proposed.* **Who holds the pieces that rebuild the keys.** A third party such as a notary or a bank keeps the third escrow share, and releases it only with the signed consent of both the owner and the co-approver. The backup key is at the same key service as the root key, but under another account and policy, with its escrow shares elsewhere, so one provider holds both (SY19). This changes the owner's K8 and HA12 | The owner keeps the third share. Then the owner alone could rebuild the root key | No third party willing to do it at a fair price | The key ceremony of the first instance |
| OC9 | **An org admin must confirm a newcomer's key fingerprint before signing it** (SY2). The owner's MK3 left it optional | Optional, and the honest statement says a swapped key can go unseen | Teams clicking it away without comparing | Before the W1 formats freeze |
| OC10 | **Hikyo closing the service or a region ends every contract there** ([MB12][r1324], cause 3). The owner's OL3 said a contract end is never the staff's choice | Customers must delete their own orgs, and Hikyo keeps running until they have | Counsel wanting a longer notice than 30 days | First outside org |
| OC11 | **Raw bearer service-account tokens stay refused in Sealed orgs**, now that the unsealer is gone (R5, SY1) | Accept them, and state that anyone who sees traffic after TLS ends can read them | Early customers with clients that cannot seal | Before the W1 formats freeze, for the envelope |
| OC12 | **The signed org policy stays, as an allowlist signed by an admin's own key** (R6, SY2) | Rely on the rows the server signs, until the unsealer exists | The admin signature on every new key turning out to block teams | Before the W1 formats freeze |
| OC13 | **Hikyo's own signatures are hybrid** (SY6) | Ed25519 alone at GA | The log or a key device not supporting ML-DSA | Before the W1 formats freeze |
| OC14 | **While an org is cut off, audit copies are sealed to a public key.** The protocol specification settles how state changes are signed (SY13) | Store those events without the personal fields | The external reviewers objecting | Before the W1 formats freeze |

## 2. Promises in the contract

These become hard to change once customers have signed. Counsel has reviewed none of them.

| No. | Decision taken | Runner-up | What would change it |
| --- | --- | --- | --- |
| OC15 | **Abuse never leads to deletion by Hikyo.** The org stays suspended without an end date ([SA16][r1613]) | A fourth contract-end cause, with two people, at least 30 days after the suspension and no appeal open | Counsel saying that keeping the data is itself a problem |
| OC16 | *Answered: the runner-up was chosen. The text here is what was proposed.* **An objection to a new sub-processor holds up the change for the whole instance, for 81 days or more from the notice** ([DP6][r1621]) | The customer may leave, but the change starts on day 30 anyway | Keeping two providers for that long costing more than Hikyo can carry, or free orgs using objections to stall changes |
| OC17 | **Org ids stay in incident records for 5 years** ([DP8][r1621]) | 1 year, the same as the evidence store | Counsel saying Hikyo has no basis to keep them that long |
| OC18 | **The Commission's standard clauses, unchanged** ([DP2][r1621]) | Our own text | Counsel finding that the records in DP9 cannot be squared with Clause 10(d) |
| OC19 | **No customers outside the EEA, unless their country has an adequacy decision, until counsel clears the transfer annex** ([DP3][r1621]) | Accept them from day one with the annex as it stands | Early customers waiting there |
| OC20 | **An urgent sub-processor change can start after 72 hours** ([DP6][r1621]) | No exception, always 30 days | Counsel saying 72 hours is not enough time to object |
| OC21 | **An unpaid org becomes read-only 14 days after the due date, and its contract ends no sooner than 60 days after that.** No shred before day 111 ([MB11, MB12][r1324]) | 30 days before read-only, for more goodwill | Counsel's advice on notice of default, or consumer customers |
| OC22 | **Every customer may audit Hikyo without paying for Hikyo's time** ([DP10][r1621]). The owner's CR4 charged for extra audits. Only the extra DORA terms are paid now | Charge a reasonable fee after the first audit in a year | Counsel saying a fee is allowed, or free orgs asking for many audits |

## 3. Security

| No. | Decision taken | Runner-up | What would change it |
| --- | --- | --- | --- |
| OC23 | **The web app may ask for keys within limits:** unlock per environment, silent reads inside it, and a passkey confirmation for every write and any other read (SC10 over KC12, SY14). This changes the owner's KC12, which had no confirmations | A confirmation for every request | The owner's test showing that even this many prompts is too many |
| OC24 | **The hoster's service is a machine with instance rights, limited to usage, limits, announced billing suspensions and billing release** ([MB6][r1324]). This replaces the owner's L9, a service account that only changes limits | A person applies every change by hand | So few paying orgs at launch that manual work is fine. That would avoid amending the permission-model ADR |
| OC25 | **The powers over an org are split** (SY18). Abuse suspension has its own capability, and the co-approver signs each shred confirmation with their own key | One capability for billing, contract end and abuse, as MB6 and SA10 say | The co-approver not being able to sign from their own device |
| OC26 | **DNS, registrar, certificates and the front page also need two people** ([IR3][r1328]). This widens the owner's SC1. It also widens the emergency path: the owner alone may change the front page when an instance fills up and there is no co-approver (IR5) | One person, with an alert to the other | A registrar or DNS host that cannot enforce it |
| OC27 | **A lost site is restored at a second, named site in the same country**, never at the backup provider (SY4). The owner's later standby (HA3, HA17, OL7) moves there too, away from the place where the backups are. The ledger replay counts within the 4 hours | Restore at the backup provider, and drop the promise that it holds only ciphertext | No second site being affordable in a region |
| OC28 | **Two new incident classes and an emergency end for a broken envelope version** (SY9). The last one is an exception to the owner's MV9 | Treat both as a hostile release, and rotate everything | The co-approver or a reviewer finding a class too narrow |
| OC29 | **Replacing secrets after leaving a Standard org is advised, not required** ([IM9][r2053]) | Mark each imported environment until its secrets are replaced | Customers reading "Sealed" as covering the old copies too |
| OC30 | **Nothing that grants access moves in an import** ([IM6][r2053]) | Invite the old members automatically | Early customers with many members and no sign-in of their own finding the invitations the main obstacle |
| OC31 | **The import creates projects, keeps classifications and adds required rules afterwards** ([IM3, IM5][r2053]). This relaxes three locked rules | The customer creates each project first, and every key arrives as `secret` | A way for a wrong classification to reach more people in the new org than in the old one |
| OC32 | **The web app setting that shows or hides values stays** (R4, SY3) | Drop it, because no unsealer verifies it | Customers misreading "hidden" as a guarantee |
| OC33 | **Audit rows of orgs suspended for abuse stay for their full period. Instance trail limits belong to the ops spec. Repeated security actions have no hard stop** (SY12). These rows count toward the rule that on-call has 5 days, so the cap on fresh orgs starts at about 300 instead of SA5's 500, at the ticket's example figures | Remove such rows early, and stop repeated security actions at a limit | A flood of security actions that fills an instance |
| OC34 | **SCIM `DELETE` removes the account and all its grants** when it exists only through the org's provider. The last admin is always kept, also when a provider is removed (SY16, SS27) | Remove only the grants SCIM gave | Directories that send `DELETE` for temporary leave |
| OC35 | **Corrections to the sign-in ticket**, drafted by an agent after the owner's session ([addendum][r1321a]). An instance provider whose binding an instance admin approved still attaches accounts across the instance. `active:false` takes away only the grants SCIM gave. A session records which method each sign-in used, and someone who signed in through the org's provider may enrol factors and devices for that org only (SS1, SS5, SS6, SS20) | The owner's first text: SCIM never attaches, and `active:false` removes every grant in the org | An org admin being able to reach accounts outside the org through such a binding |

## 4. Money, scale and limits

| No. | Decision taken | Runner-up | What would change it |
| --- | --- | --- | --- |
| OC36 | *Answered: the runner-up was chosen. The text here is what was proposed.* **About 1,000 orgs and 50 fetches a second for a full instance, tested at double, and paying for that test** ([LT1 to LT5][r1620]) | Half that, for a cheaper test | A launch plan with fewer or much larger customers |
| OC37 | **Free orgs get 120 fetch units a minute, charged by size, and share half the instance cap** ([LT9, LT10][r1620]) | 300 units, today's number | Evidence that real environments mostly deliver hundreds of values |
| OC38 | **Room to grow** (SY20). An instance closes to orgs on default limits at 80% of their half. Public signup waits for the load test and the raised cap. Until then there is room for about two free orgs at their full limit | Open public signup at the first launch, with a small cap on orgs | A public launch date that comes before the load test |
| OC39 | **What to do about order rows, which are never deleted.** An instance closed at half its storage limit fills up about 15 to 22 months later at the ticket's example figures, without one new org. (It was 7 to 11 before OC36 halved the size.) [AS11][r2058] proposes to collapse them after 365 days. That weakens the owner's AO3, so it is **not built and not in the amendment set** | The specification's default: keep them, forecast the growth, and raise the tested restore limit or use cheaper storage in time (SY20) | Customers or auditors needing to link old exports hash by hash |
| OC40 | **Writes in one org queue instead of retrying.** This changes RB2 ([LT8][r1620]) | Retry only, at 1 write a second | A measured write transaction under about 10 ms |
| OC41 | **When a rollout raises the Sealed minimum, old servers leave traffic first** ([LT13][r1620]). This reverses the order in the owner's MV7. A KMS worst case of 100 unwraps a second (200 before OC36) replaces KS5's 5,000 ([LT20][r1620]) | The owner's order, with up to 7.5 more error-seconds | The remaining servers not carrying the load during the switch |
| OC42 | **An import is refused when it would pass the new org's limits** ([IM12][r2053]). The owner's L7 let an import go over | Let it go over, with the usual warning | Early customers hitting the limits on arrival |
| OC43 | **60 error-seconds per rollout and a 24-hour soak** ([LT15, LT17][r1620]) | 120 seconds and 72 hours | A test that cannot reach 60 seconds, or a defect that shows only after a day |
| OC44 | **Hold callers to their usual rate at the audit allowance** ([AS4][r2058]). The owner's L8 set no limit on audit volume | Only warn, and let a person act | The flood gate failing, or held orgs missing secret changes in practice |
| OC45 | **100,000 audit rows a week by default** ([AS3][r2058]) | 200,000 | More than 5% of real orgs on default limits reaching 80%, with room left on the instance |
| OC46 | **90 days of access audit on hosted instances, although it probably sets their size** ([load targets][r1620], item 5) | A shorter hosted default, or moving old rows to cheaper storage | Measured bytes per row |
| OC47 | The same 90 days, seen from audit storage ([AS9][r2058]) | 30 days | Measured rows more than twice the estimate, without AS10's envelope making up for it |

OC46 and OC47 are one choice, raised by two tickets. One answer settles both.

## 5. Product and service

| No. | Decision taken | Runner-up | What would change it |
| --- | --- | --- | --- |
| OC48 | **Appeals go to a second named person, within 24 hours after a direct suspension** ([SA15][r1613]) | The owner decides every appeal | Nobody suitable accepting the role before launch |
| OC49 | **Only a person can suspend for abuse, usually after a 72-hour question** ([SA12, SA13][r1613]) | Automatic suspension on the source-network signal | Real malware use that outruns the person on call |
| OC50 | *Answered: a captcha was chosen. The text here is what was proposed.* **No captcha, proof of work or payment card at GA.** A determined flood can stop new email signups for a while ([SA3, SA5][r1613]) | A payment card for local email signups | Junk using up the new-org budget or the cap on 3 days in a month |
| OC51 | *Answered: confirmed, with two additions.* **Throwaway mail domains are refused outright** ([SA6][r1613]) | Accept them and only count them | Real customers being turned away |
| OC52 | **One central billing service without customer logins** ([MB7, MB8][r1324]) | A separate billing login | Finance teams needing self-service without being org members |
| OC53 | **The core knows nothing about plans or money, and the billing service keeps the customer's billing data in the EEA, outside the region** ([MB1, MB9][r1324]). It never holds security contacts | Keep billing contacts in the region too | Customers who want all their data in one country |
| OC54 | **A static list of instances, and no lookup** ([IR5][r1328]) | An emailed list of your instances | More than about five instances in a region, or support load from lost addresses |
| OC55 | **No org moves between instances** ([IR15][r1328]) | A move the customer runs, with a guided checklist | A need to empty an instance, or a large customer outgrowing one |
| OC56 | **The `hikyo` import source is GA work** ([IM2][r2053]) | Open GA with documented manual steps and their losses | Early customers who all start empty |
| OC57 | **History and the audit trail stay behind** ([IM1, IM8][r2053]) | Keep the old trail as a sealed, read-only attachment marked as unverified | A customer or auditor who must keep both in one place |
| OC58 | **Four milestones: a first launch may come before general availability** (SY15). The gate list assigns each gate to one | One launch, with import and unattended access included | The owner wanting a single opening |
| OC59 | **The region holds security and privacy contacts** (SY5). This changes the owner's BR2 and OL17, which put them in the control plane | The billing service holds them, and MB9 changes | A region being so badly hit that its own mail cannot go out |
| OC60 | **The end-of-contract path works wherever custody keys are used**, self-hosted included (SY7). This changes the owner's OL15, which left self-hosted deletion as it is | Hosted only, against MB2 | Self-hosters not wanting a path that can end in a shred |
| OC61 | **Location rules, clarified:** mail, metrics, the payment company and what a customer sees (SY8) | Reopen each ticket | Counsel reading the DPA differently. It changes three owner decisions: mail is an exception to RG4, the customer sees the instance and not only the region (RG1), and the payment company is not a sub-processor (RG5) |
| OC62 | **Changing instance creates a new org and a new billing customer** (SY10) | Carry the billing customer over | A customer with a long prepaid contract |
| OC63 | **Order and load:** an answer on org names (OC7) before signup opens, large publishes encrypt before their transaction opens, and the audit appender's speed limits the fetch cap (SY11) | Settle each during the build | The first load test |
| OC64 | **The honest statement changes once, for the whole set.** G2 asks for it "in the same change", and G10 asks for one pull request per ADR (SY21) | Repeat the affected sentences in every weakening pull request | A reader of one amendment not finding what it takes away |
| OC65 | **Small additions by this document:** the gates for sign-in per org (section 5a of the gate list), a launch gate per region, two `reason` names in the API proposal, and the rule that the issuer and client ID of an org's own OIDC provider are unique across the instance | Leave them to the implementation tickets | None foreseen |

## 6. Other things only the owner can do

These are not confirmations. The build waits for them.

1. **Test real passkeys** in Chrome, Firefox and Safari, with the script in the [prototype ticket][t1614]. It decides how the web app opens values.
2. **Buy the hosted domain**, a separate domain, chosen by the owner, whose name is recorded once it is bought (OC1). The holder must meet the registry's conditions (OC1a).
3. **Ask the outside co-approver** whether they accept every task. The full list is in [section 14 of the gate list](./hosted-ga-gates.md#14-the-co-approvers-tasks). Decide too whether to name a backup. A restore needs two people and has no emergency path, so the 4-hour promise rests on one person being reachable. Recommended: name one before the first outside org. The owner alone can rebuild the keys (OC8), but the co-approver cannot. So decide too who, if anyone, may reach the owner's escrow shares when the owner cannot act.
4. **Name** a deputy for vulnerability reporting, and a second person for abuse appeals. Decide whether on-call and that deputy share one rota.
5. **Engage counsel** for the DPA, the terms, the Cyber Resilience Act and the Digital Services Act.
6. **Choose and pay** the external cryptographic reviewers (gate 9), the hosting, custody, evidence and backup providers, the company that runs the restore site (SY4), the payment provider, and the load test. A notary or bank for the escrow shares is not needed for the launch. The owner decides when (SY19).
7. **Form the company** and move the trademarks and release control to it.
8. **Decide whether one region alone counts as general availability.** Neither country's suppliers are verified yet.
9. **Merge the governance change**, not before its public notice closes on 2027-01-05 at 00:00 UTC. The amendment set is frozen from the moment this specification is handed over (G10), so an answer that changes a proposal after that needs its own review.
10. **Open an originating ticket** for the hosted-service ADR and one for the stable-workflow-signing ADR. Neither has one, and an amendment needs it.

## 7. Open questions about the co-approver

Nobody has decided these. They came up when the tasks in [section 14 of the gate list](./hosted-ga-gates.md#14-the-co-approvers-tasks) were checked against the rules they come from. The recommendations are an agent's.

| No. | Question | What the documents say now | Recommendation | Decide by |
| --- | --- | --- | --- | --- |
| CQ1 | **Who holds the keys that sign the approver list?** | The list says whose signatures count as the "two people" for the instance record (IR12) and the end of a contract (SY18). IR12 also says that the CLI needs the approvers' keys to check the deployment log (SC7), but not whether they come from this list. If they do, the same question covers deploys. All release recovery keys together sign the list (IR12). The [release signing runbook](../operations/pqc-release-signing-runbook.md#roles-and-keys) gives one of them to the owner, and names no holder yet for the two post-quantum keys. That is the first of its open decisions for the owner, and this is the same decision. If the owner gets those too, the owner alone can replace the co-approver. H30 now says that this may be possible. The restore epoch (H20) does not use this list. Its two keys are in the instance configuration, which someone with production access can change | **Give the ML-DSA-65 recovery key to someone other than the owner,** and keep its sealed spare copy where the owner cannot reach it alone. The runbook requires every key of the set, so one key held elsewhere is enough, and that key does not sign single releases. **The price is high:** the same key serves the open-source releases. An outside person is then needed for each new release keyset, policy and recovery bridge. If the key and its spare are lost, every installation and client, self-hosted ones included, has to get a new trust root by hand, and until then no new approver list can be signed. It also does not stop a release that changes the check itself (H11). Runner-up: the owner holds all of them, and H30 says plainly that one person can change who the second person is | Before those keys are made, and before the first instance record |
| CQ2 | **Who holds the pieces of the backup key?** | HA12 says only "held like the root key" and names nobody. SY19 fills that in under delegation: two shares with the owner and one with the co-approver, as for the root key (OC8b). The runner-up that the owner chose in OC8 named only the root key | **Confirm OC8b.** Runner-up: another person or company for the backup key's third share, so that nobody can rebuild both keys alone | The key ceremony of the first instance |
| CQ3 | **May two people divide the co-approver's tasks?** | GL68 asks for one co-approver who accepts every task | **Yes.** Each task has one named person who accepted it, and never the owner. A natural split is technical work (deploys, code, DNS, key changes, instance records) and control work (contract ends, incidents, notices, an escrow share). GL68 then reads "each task in section 14 is accepted by a named person". The approver list would have to say which key may sign what, or accept that either person can sign everything. Runner-up: one person, with a named backup for all of it | Before anyone signs a contract for the tasks |
| CQ4 | **A person or a firm?** | R3 gives "a contracted security firm" as an example, and SC8 speaks of a "change of firm". Section 14 and GL68 speak of one person. The DPA draft allows both | **Allow both.** The contract may be with a firm, but the keys, the escrow share and the acceptance belong to people it names, at least two of them. The firm reports a change of person before it happens. Runner-up: one person only, which is simpler but has no cover for illness or holidays | With CQ3 |
| CQ5 | **May the co-approver see project names or the names of customers' contacts?** | Not settled, and as designed probably both. BD12 gives read access to the whole evidence store. OL6 encrypts the person, the address and the browser there, and says nothing about the other details of an event, which can hold the name of a project. The DPA draft lists security contacts beside the evidence store (SY5). Looking up an invoice (MB13) can show a customer's name and billing contact | **No to both, as far as it can be done.** Encrypt names in audit copies like the personal fields, keep the contacts outside the co-approver's access, and show only the number and state of an invoice. Until that is built, the DPA draft has to list what the co-approver can see. Runner-up: allow it, and list it | Before the format of audit copies freezes in W1, and before the DPA goes to counsel |

<!-- links -->

[r1321a]: https://github.com/Hikyo-Org/Hikyo/issues/1321#issuecomment-7374545407
[r1324]: https://github.com/Hikyo-Org/Hikyo/issues/1324#issuecomment-7929877381
[r1328]: https://github.com/Hikyo-Org/Hikyo/issues/1328#issuecomment-7929946361
[r1613]: https://github.com/Hikyo-Org/Hikyo/issues/1613#issuecomment-7930019888
[r1620]: https://github.com/Hikyo-Org/Hikyo/issues/1620#issuecomment-7930155929
[r1621]: https://github.com/Hikyo-Org/Hikyo/issues/1621#issuecomment-7930292598
[r2053]: https://github.com/Hikyo-Org/Hikyo/issues/2053#issuecomment-7930452048
[r2058]: https://github.com/Hikyo-Org/Hikyo/issues/2058#issuecomment-7930938281
[t1614]: https://github.com/Hikyo-Org/Hikyo/issues/1614
