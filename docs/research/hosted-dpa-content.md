# Hosted service: DPA outline, sub-processor list and Art. 30(2) record

> **Draft for counsel. Not legal advice, not a contract, not in force.** Nobody has signed or accepted this text. A Dutch privacy lawyer must review it before any customer sees it. Square brackets mark a value that is not known yet. "Counsel:" marks a legal question this draft does not answer.

**Date:** 2026-12-21. **Ticket:** [Grilling: DPA and sub-processor list content](https://github.com/Hikyo-Org/Hikyo/issues/1621), which holds the decisions (DP1 to DP12) and their reasons. This file holds the outline and the templates.

**Codes.** RG: [regions](https://github.com/Hikyo-Org/Hikyo/issues/1326). BR: [breach response](https://github.com/Hikyo-Org/Hikyo/issues/1318). OL: [org lifecycle](https://github.com/Hikyo-Org/Hikyo/issues/1325#issuecomment-7479869255). BD: [breach detection](https://github.com/Hikyo-Org/Hikyo/issues/1317). HA: [HA and scaling](https://github.com/Hikyo-Org/Hikyo/issues/1327#issuecomment-7225668252). CR: [CRA and NIS2](https://github.com/Hikyo-Org/Hikyo/issues/1339). O: [observability](https://github.com/Hikyo-Org/Hikyo/issues/1431). SC: [supply chain](https://github.com/Hikyo-Org/Hikyo/issues/1331#issuecomment-7218738089).

## Sources

Read in the original text for this draft, except where the last row says otherwise.

| Short name | Source |
| --- | --- |
| GDPR | [Regulation (EU) 2016/679](https://eur-lex.europa.eu/eli/reg/2016/679/oj/eng), Arts. 5, 17, 28, 30, 33 and 82 |
| The Clauses | [Implementing Decision (EU) 2021/915](https://eur-lex.europa.eu/eli/dec_impl/2021/915/oj/eng), the Commission's controller-processor clauses under Art. 28(7) |
| Transfer clauses | [Implementing Decision (EU) 2021/914](https://eur-lex.europa.eu/eli/dec_impl/2021/914/oj/eng), Module Four (processor to controller); only Clause 8 of that module was read closely |
| EDPB 07/2020 | [Guidelines 07/2020 v2.1](https://www.edpb.europa.eu/system/files/documents/2023-10/EDPB_guidelines_202007_controllerprocessor_final_en.pdf) on controller and processor |
| EDPB 22/2024 | [Opinion 22/2024](https://www.edpb.europa.eu/system/files/2024-10/edpb_opinion_202422_relianceonprocessors-sub-processors_en.pdf) on processors and sub-processors |
| EDPB 9/2022 | [Guidelines 9/2022 v2.0](https://www.edpb.europa.eu/system/files/2023-04/edpb_guidelines_202209_personal_data_breach_notification_v2.0_en.pdf) on breach notification |
| AP | [Verwerkersovereenkomst](https://www.autoriteitpersoonsgegevens.nl/themas/basis-avg/avg-algemeen/verwerkersovereenkomst) and [Datalekregister](https://www.autoriteitpersoonsgegevens.nl/themas/beveiliging/datalekken/datalekregister) |
| CRA | [Regulation (EU) 2024/2847](https://eur-lex.europa.eu/eli/reg/2024/2847/oj/eng), Arts. 13 and 14 |
| Omnibus IV | [PE-CONS 49/26](https://data.consilium.europa.eu/doc/document/PE-49-2026-INIT/en/pdf), the agreed text that amends GDPR Art. 30(5). That the Council adopted it on 11 December 2026 and that it is not yet published comes from secondary sources |
| BW 3:310 | Dutch Civil Code, Book 3, Art. 310(1), as quoted by the [Hoge Raad, ECLI:NL:HR:2020:20](https://uitspraken.rechtspraak.nl/details?id=ECLI:NL:HR:2020:20), para. 3.1. The statute page itself could not be opened |

## 1. Shape of the document

One DPA for every region, in five parts:

1. **The Clauses, unchanged.** Clause 2 forbids changing them, except to fill in the annexes and to add terms that do not contradict them. Clause 4 makes them prevail over any other agreement between the parties.
2. **Hikyo's additional terms** (section 3 below). They fill gaps and may never lower the Clauses.
3. **Annexes I to III**, the same for every region: parties, processing, security measures.
4. **The region annex**, one per region: Annex IV (sub-processors) plus where the data is. An org's region is fixed when it is created (RG1), so its annex is too.
5. **The transfer annex**, only for a customer established outside the EEA in a country without an adequacy decision. It holds the transfer clauses, Module Four. Until counsel clears it, such a customer cannot create an org.

Counsel: confirm that the additional terms do not contradict the Clauses, and that a provider's click-accepted copy still counts as the unchanged Clauses.

## 2. Clause-by-clause outline

The "Filled in as" column is what goes into the options, blanks and annexes.

| GDPR | Clause | What it says | Filled in as |
| --- | --- | --- | --- |
| 28(3), opening words | 6, Annex II | Subject matter, duration, nature, purpose, data and people | Section 4 |
| 28(3)(a) | 7.1, 7.2 | Only on documented instructions | The instructions are the DPA, the product documentation of the accepted version, and what the org's members and machines do in the product. A support grant (metadata only, started by the customer) is an instruction. Staff cannot start one |
| 28(3)(a), last part | 7.1(a) | A legal duty may override instructions; the customer is told first unless the law forbids it | OL8: what a block, disclosure or deletion order does. For most environments Hikyo can hand over ciphertext, metadata and the audit trail. It can open values only where unattended access is on, or in use on a running server. Counsel: orders from outside the EU (GDPR Art. 48) |
| 28(3), last sentence | 7.1(b) | Hikyo says so when an instruction breaks the law | To the privacy contact, at once |
| 28(3)(b) | 7.4(b) | Confidentiality of staff | Staff with production access work from the EEA (RG5). The outside co-approver signs the same duty |
| 28(3)(c), 32 | 7.4, Annex III | Security measures, "concretely and not in a generic manner" | Section 5 |
| 9, 10 | 7.5 | Sensitive data | The service is not designed for it, and Hikyo cannot see whether a customer stores it. All values get the strictest handling. Counsel: whether that is enough |
| 28(2), 28(4), 28(3)(d) | 7.7 | Sub-processors | **Option 2, general authorisation.** The blank reads: 30 days; 72 hours for an urgent replacement (section 6) |
| 28(3)(a), Ch. V | 7.8 | Transfers outside the EEA | None by Hikyo or its listed sub-processors at GA |
| 28(3)(e) | 8(a), 8(b) | Requests from data subjects | The customer answers them with the product's own tools. A request that reaches Hikyo goes to the privacy contact within 3 working days, unanswered |
| 28(3)(f) | 8(c) | Help with security, impact assessments and prior consultation | The security pages, Annex III and the honest statement |
| 28(3)(f), 33(2) | 9.1, 9.2 | Breaches | BR15, see section 3.3 |
| 28(3)(g) | 10(d) | Delete or return at the end, and certify it | Section 3.4 and section 7 |
| 28(3)(h) | 7.6 | Information and audits | Section 3.5 |
| 28(9) | 2, Annex I | In writing, electronic form included | Section 3.1 |
| 28(10) | none | A processor that decides purposes becomes a controller | Section 8 lists what Hikyo does as a controller |
| 82 | none | Liability | Counsel and the main contract. The DPA must not limit a data subject's rights |

Clause 5 (docking) is optional and left out: nothing at GA needs a third party to join.

## 3. Additional terms

### 3.1 Parties and acceptance

- **Processor:** the Dutch BV of CR1, [name, address, registration number]. It does not exist yet.
- **Controller:** the legal entity or person named at acceptance.
- **Acceptance** is a step of creating an org, on every plan, free ones and the beta included. Without it no org is created.
- The person who creates the org gives: the controller's legal name, address and country of establishment; their own name and position; the privacy contact's name, position and email; and the customer's data protection officer if it has one. They confirm that they may bind the controller.
- Three facts are shown in plain words next to the button, not only in the text: Hikyo deletes the org for good after the contract ends (3.4), what stays afterwards (section 7), and how sub-processors change (section 6).
- The BV signs each version once, in advance. The customer's acceptance is the second signature.
- **The acceptance record** holds: org ID, controller details, who accepted and in what position, DPA version and its SHA-256 hash, region annex version, date and time. The customer can download the exact text with this record at any time, and may ask for a countersigned PDF.

Counsel: whether this meets the "signature and accession date" line of Annex I. EDPB 07/2020 para. 101 recommends signatures.

### 3.2 Changing the DPA

- A new version is sent to the privacy contact and shown to every org admin. It binds an org only when an admin accepts it. Until then the accepted version stays in force.
- Publishing a new version on a website changes nothing (EDPB 07/2020 para. 110).
- A change to the sub-processor list is not a new version. It follows section 6.

### 3.3 Breaches

- **Who is told:** the org's security contacts (BR2). The customer must keep them current. The billing contact is the fallback, and admins see the notice in the product.
- **When:** without undue delay. Hikyo decides within 24 hours of the first alert whether there is an incident, and sends the first notice within 24 hours of that decision. So the first notice comes at most 48 hours after the first alert. Updates follow at least every 72 hours, and the final report within 30 days (BR3).
- **What:** what Art. 33(3) and Clause 9.2 ask for, as far as Hikyo can know it: the nature, the categories, the window, the likely consequences and the measures taken. Hikyo cannot see inside a Sealed org, so the exposure report the customer opens in its own org gives the detail.
- **Who files:** the customer decides on notices to its authority and to people. Hikyo does not file for the customer.
- **For login accounts** Hikyo is the controller and does its own notices.
- Hikyo keeps a register of every incident (section 7).

Counsel: whether the 24-hour triage step fits "without undue delay". EDPB 9/2022 para. 44 says the processor only needs to establish that a breach occurred, not how serious it is.

### 3.4 End of the contract

- **Return.** The customer can export its values (through a key holder), metadata and audit trail at any time until the cut-off.
- **The customer deletes the org itself:** a 7-day window, then the shred and the hard delete.
- **The contract ends without that** (OL3): every admin and security contact is told. For 30 days the org is read-only and export stays open. Then it is cut off, and after 7 more days it is shredded and hard-deleted. Settling the contract before then cancels this. The DPA gives Hikyo this instruction in advance. It never applies because staff choose to.
- **The customer's choice** between deletion and return can change until the cut-off (EDPB 07/2020 para. 139). Return is always followed by deletion.
- **Two dates.** Sealed values are unreadable once the shred is final. Everything else the shred reaches is gone from the backups 35 days later. If a backup outlives that date, the customer is told why, and the second receipt waits.
- **Two signed receipts** go to the security contacts and the billing contact. They are the certificate that Clause 10(d) asks for. They state that the key providers' own purge is not verified.
- **What stays** is section 7, and only that.

Counsel: does the advance instruction hold as the customer's choice and consent? Does section 7 fit Art. 28(3)(g)?

### 3.5 Audits

- Every customer gets the current audit and test reports, Annex III and its row of the Art. 30(2) record.
- Every customer may audit, or send an independent auditor, "at reasonable intervals or if there are indications of non-compliance" (Clause 7.6). Hikyo charges nothing for its own cooperation with that.
- Unrestricted access and inspection terms for financial firms (DORA Art. 30(3)) are a separate agreement, on request, at the customer's cost (CR4).
- An audit never shows one customer another customer's data.

Counsel: the line between the second and third point. EDPB 07/2020 para. 145 warns that costs must not put a customer off.

## 4. Annex II: the processing

| Item | Text |
| --- | --- |
| Subject and purpose | Storing, versioning and delivering the customer's configuration and secrets, and recording who did what |
| Nature | Storage, encryption, decryption during a request, delivery to machines and destinations the customer chose, logging, backup, deletion |
| People | The customer's members and invitees; the people its machine identities belong to; anyone whose data the customer puts in a value |
| Data | Names, email addresses and roles in the org; grants; public keys; audit events with actor, IP address and user agent; names of projects, environments and keys; the values themselves, whose content Hikyo does not know |
| Sensitive data | Not intended. See Clause 7.5 above |
| Duration | The contract, then the periods in sections 3.4 and 7 |
| Place | The org's region country. The two custody key providers may be anywhere in the EEA |

## 5. Annex III: security measures

Each line must be true on the day the DPA goes live, and must match the hosted-service ADR's honest statement.

- Values are encrypted under org keys. Each org key is wrapped by two custody keys at two separate companies, and the customer can cut both off.
- The server decrypts during a request. Hikyo stores no key that opens secret values, "except for environments you enable or have enabled for unattended sync or workload identity, and the destination credentials you give us for them" (honest statement).
- Names, schemas and audit metadata are not encrypted with org keys.
- Two people for every deploy, except a published emergency path for urgent fixes (SC1), and for every change to the root key or the key policy.
- Production shell access is opened only when needed, logged to a store Hikyo cannot shorten, and shown to every org on the instance. One person can open it, and that person can read values in use. This makes access visible; it does not prevent it.
- A hash-chained audit trail, copied to a write-once store at a separate provider.
- Backups are encrypted before upload and kept at a second provider in the same country, for at most 35 days in normal operation.
- Three zones, a tested site restore, and a restore that replays deletions before it serves.
- TLS ends only on Hikyo's own servers in the region country.
- [Certifications and test reports, when they exist.]

Never write "zero knowledge", or that Hikyo cannot access the customer's data.

## 6. Sub-processor list and changes

### 6.1 Who goes on the list

Any party other than the BV that stores or can read personal data Hikyo processes for a customer, encrypted or not. That includes a sub-processor's own sub-processors. When in doubt, it is listed.

### 6.2 Template, one list per region

**Region:** [eu-nl / eu-de]. **List version:** [n]. **In force from:** [date].

Each entry has these fields. The first four come from RG11, the rest from Annex IV of the Clauses, EDPB 07/2020 para. 152 and EDPB 22/2024.

| Field | Entry |
| --- | --- |
| Legal name | |
| Location of the processing | |
| Purpose, and where its responsibility ends | |
| Parent company, and the law it falls under | |
| Registered address | |
| Contact person: name, position, contact details | |
| What it can see: values in plaintext / contact data / metadata / ciphertext only | |
| Instances it serves | |
| Transfer outside the EEA, and its legal basis | None, or [basis] |
| Proof of safeguards (certificate, report, contract date) | |
| Its own sub-processors, with the same fields | |
| Listed since; replaced on | |

### 6.3 Roles and requirements at GA

No provider is contracted. Only the two custody key companies have been chosen (RG10).

| Role | What it can see | Requirement | Name |
| --- | --- | --- | --- |
| Production host, one per region: servers, database storage, TLS, own telemetry | Everything in use, values included | EEA company not subject to non-EEA law; in the region country; three zones | [not contracted] |
| Second site, one per region: backups, erasure ledger replica, site restore | Ciphertext while it stores backups. Everything in use if an instance is restored there | The same as the production host, because of the restore. A different company, in the region country, with write-once storage | [not contracted] |
| Evidence store and tamper detector, one per region | Org IDs, event types, times and hashes; sealed personal fields; security contacts; incident records | EEA company, in the region country, separate from the four other companies in this table that hold data or keys; write-once in compliance mode | [not contracted] |
| Custody keys, first company | Wrapped org keys and the log of their use | EEA company not subject to non-EEA law; anywhere in the EEA | OVHcloud, France [not contracted] |
| Custody keys, second company | The same | The same; a separate company | Scaleway, France [not contracted] |
| Mail delivery, for the product and for the tamper detector | Addresses, and the mail text: invitations, sign-in and reset links, notices | EEA company not subject to non-EEA law; processing in the EEA | [not contracted] |
| Outside co-approver | Read access to the evidence store; copies of notices without names | Person or firm in the EEA; confidentiality; no access to values | [not contracted] |
| Support mailbox or ticket tool | Whatever a customer writes | EEA company; the form warns against sending secrets | [only if a third party runs it] |
| Traffic scrubbing against denial of service | IP addresses and encrypted traffic | Passes traffic through, never ends TLS (RG9); EEA company | [only if not the production host] |
| Pager for the on-call person | Signals with an org ID | EEA company, or send no org ID and leave it off the list | [only if a third party runs it] |

**Not on this list, and why**

| Party | Why |
| --- | --- |
| Payment provider, signup check | They work on data for which Hikyo is the controller. They belong in the privacy notice. If either ever receives org content, it moves to the list |
| Metrics, logs and traces | Hikyo runs them on the production host (O10). A separate party would go on the list |
| Transparency log for deploys, public website, status page, advisory page | No customer data |
| Sync destinations, sign-in providers and log streams the customer sets up | The customer chose them and instructs the delivery |
| Sign-in with an outside account (for example GitHub), if hosted offers it | The person chooses it, and login accounts are Hikyo's controller data. Counsel: confirm |

### 6.4 How a change works

| Day | What happens |
| --- | --- |
| 0 | Notice to the privacy contact by mail, to every org admin in the product, and in the region's public change log |
| 0 to 30 | Any org admin or the privacy contact can object, in the product or by mail. No reason is needed. Silence counts as authorisation (EDPB 07/2020 para. 157) |
| 30 | If no org on the instance objected, the change may start |
| 30 to 44 | Hikyo and an objecting customer look for a solution. Hikyo may drop the change. The org works normally |
| 44 | If the customer has not withdrawn its objection, its contract ends without a fee. Prepaid fees for the time after that are returned. The end-of-contract path starts (3.4) |
| 81 at the latest | The org is shredded and deleted, and the change may start |

- **The change never starts on an instance while an objecting org still has data there.** A shared instance cannot leave one org out, so the change waits for all of them.
- A customer that wants to leave sooner deletes its org itself, which takes 7 days.

**Urgent replacement.** Allowed only when a listed company fails or becomes unsafe, no listed company can take over, and the new one never sees values in plaintext and holds no custody key. The notice goes out at least 72 hours before any data moves, and says why it is urgent. The right to object and leave without a fee stays, but data may already have reached the new company. The notice says that too.

Counsel: whether two periods can fill the one blank in Clause 7.7(a), and whether 72 hours leaves "sufficient time".

### 6.5 Notice template

> **Subject:** Hikyo [region]: planned change of a sub-processor ([notice number])
>
> We plan to [add / replace] a company that processes data for your org [org ID].
>
> - **Company:** [legal name, address, contact person]
> - **What it will do:** [purpose and limits]
> - **What it can see:** [plaintext values / contact data / metadata / ciphertext only]
> - **Where:** [country, city]. **Parent company and its law:** [..]
> - **It replaces:** [name, or "nobody"]
> - **Safeguards:** [proof]. **Transfer outside the EEA:** [none, or basis]
> - **Earliest start:** [date, at least 30 days from now]
>
> You can object until [date]. Sign in to Hikyo and open the org's privacy settings, or reply to this mail. You do not have to give a reason. If we cannot agree, you can leave without a fee and we return what you paid in advance. If you do nothing, the change goes ahead.
>
> This mail has no links and never asks for a password.

Each notice is recorded: notice number, org ID, list version, sent, delivered or bounced, objection and its outcome. A bounce goes to the security contacts, then the billing contact, and alerts the org admins.

### 6.6 Contract with each sub-processor

- The same duties in substance as the DPA (Art. 28(4), Clause 7.7(b)).
- The customer may take over the contract's end and order deletion if the BV disappears or goes bankrupt (Clause 7.7(e)).
- A copy for the customer on request, with secrets removed (Clause 7.7(c)).
- It tells Hikyo about its own sub-processor changes early enough for Hikyo's 30 days.
- It tells Hikyo about a breach early enough for the deadlines in 3.3.

## 7. What stays after an org is deleted

| Record | What it holds | How long | Role proposed to counsel |
| --- | --- | --- | --- |
| Evidence store entries | Org ID, event type, time, hash. Personal fields are sealed under a key the shred destroys | The audit trail's `security` period: 365 days from writing | Open, see below |
| Lifecycle events in the instance trail | Org ID, event, time | The same `security` period | Controller |
| Erasure ledger | IDs and hashes | Until no backup older than the entry is left, normally 35 days | Controller, or part of finishing the deletion |
| Incident record and register | Org ID, class, window, instances, digests, notice status. No names or contacts | Org IDs: 5 years after the final report. Then the org IDs are removed; the rest stays | Controller (its own accountability) |
| Copies of the two deletion receipts, the acceptance record, and the record of sub-processor notices | Org ID and controller details; the name of the person who accepted | 5 years after the org is deleted | Controller (its own contract evidence) |
| Security contacts and privacy contact | Name, address | Until the second receipt is sent (OL17) | Processor |
| Billing records | Hikyo's own controller data | Hikyo's billing retention. Not set here | Controller |

- **A hold.** If a claim or an authority's investigation is open when a period ends, only the records it needs are kept until it closes.
- **Why 5 years.** A Dutch damages claim expires five years after the injured party knows both the damage and who is liable (BW 3:310(1)). The final report is when a customer normally knows both. The GDPR sets no period and leaves it to the controller (EDPB 9/2022 para. 124). The AP's page sets none either.

Counsel: Art. 28(3)(g) and Clause 10(d) allow a copy after the end only where EU or Member State **law requires** storage. No such law was found for the evidence store entries. Three ways to look at: Hikyo as controller for this small, disclosed remainder; the customer's documented instruction to keep it; or a shorter period.

## 8. Where Hikyo is the controller

Not covered by the DPA; the privacy notice covers it: login accounts (BR5), signup and abuse checks, billing, the security and accountability records of section 7, and the names of staff in the production access feed.

Counsel: accounts created by a customer's own SSO or SCIM. The customer decides who gets one, but the login belongs to Hikyo's service.

## 9. Art. 30(2) record of processing

Kept for every region, in electronic form, and shown to the AP on request (Art. 30(3), 30(4)).

**Kept whatever the exemption says.** Today Art. 30(5) exempts a company under 250 people only if, among other things, its processing is occasional, and Hikyo's is not. Omnibus IV raises that to 1,000 people and keeps the duty only for processing that is likely to be a high risk or needs a data protection officer. Hikyo keeps the record even if that exempts it, because customers get their part as evidence (3.5).

**Part A, once per region**

| Art. 30(2) | Entry |
| --- | --- |
| (a) Processor | [BV name, address, email]. Representative: none needed, the BV is in the EU. Data protection officer: [none, or name; counsel] |
| (a) Other processors | The region's sub-processor list, version [n] |
| (b) Categories of processing | Storage and delivery of configuration and secrets; membership and access; audit trail and evidence copies; backup and restore; product mail; support under a grant; deletion |
| (c) Transfers outside the EEA | None. For a customer outside the EEA: [country], transfer clauses Module Four or an adequacy decision |
| (d) Security measures | Annex III, version [n] |

**Part B, one row per controller**

| Org ID | Controller, address, contact | Data protection officer | DPA version, accepted on | Region annex version | Options that change the processing (unattended access on, support grant open) | Ended on |
| --- | --- | --- | --- | --- | --- | --- |
| | | | | | | |

Part B comes from the acceptance records and the org's own settings at instance level. Nobody looks inside an org to fill it. It stays in the region.

Hikyo also keeps its own Art. 30(1) record for section 8. That is separate from this file.

## 10. Questions for counsel, in one place

1. Does the advance instruction to shred at the end of a contract hold as the customer's choice under Art. 28(3)(g)?
2. May the records in section 7 stay, in which role, and for how long? This includes the 5 years.
3. Do the additional terms leave the Clauses unchanged? Can two notice periods fill Clause 7.7(a)?
4. Does acceptance in the product meet Annex I's signature line?
5. Does the breach timeline in 3.3 meet Art. 33(2)?
6. Is the outside co-approver a sub-processor, or a person under Hikyo's authority (EDPB 07/2020 para. 78)? This draft lists it either way.
7. Who is the controller for login accounts made by a customer's SSO or SCIM?
8. Does the BV need a data protection officer (Art. 37)?
9. Is the transfer annex complete for customers outside the EEA?
10. Liability, and how the DPA and the main contract fit together.
11. Is any further text needed for German customers in eu-de?
