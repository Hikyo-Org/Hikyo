# Hosted service: DPA outline, sub-processor list and Art. 30(2) record

> **Draft for counsel. NO LEGAL REVIEW HAS TAKEN PLACE.** No lawyer has read this text. It is not legal advice, not a contract and not in force, and nobody has signed or accepted it. A Dutch privacy lawyer must review it before any customer sees it. Square brackets mark a value that is not known yet. "Counsel:" marks a legal question this draft does not answer.

**Date:** 2026-12-21. **Ticket:** [Grilling: DPA and sub-processor list content](https://github.com/Hikyo-Org/Hikyo/issues/1621), which holds the decisions (DP1 to DP12) and their reasons. This file holds the outline and the templates.

**Changed on 2026-12-22** after the owner's answers on objections, on who keeps the escrow shares, on the signup check, on org names, on what the co-approver may see and on who can replace them (SY19, SY23, SY25 to SY27, SY29 and SY31 in the [specification](../spec/hosted-ga.md#6-synthesis-decisions)). On these points this file differs from DP6 in the ticket.

**Codes.** RG: [regions](https://github.com/Hikyo-Org/Hikyo/issues/1326). BR: [breach response](https://github.com/Hikyo-Org/Hikyo/issues/1318). OL: [org lifecycle](https://github.com/Hikyo-Org/Hikyo/issues/1325#issuecomment-7479869255). BD: [breach detection](https://github.com/Hikyo-Org/Hikyo/issues/1317). HA: [HA and scaling](https://github.com/Hikyo-Org/Hikyo/issues/1327#issuecomment-7225668252). CR: [CRA and NIS2](https://github.com/Hikyo-Org/Hikyo/issues/1339). O: [observability](https://github.com/Hikyo-Org/Hikyo/issues/1431). SC: [supply chain](https://github.com/Hikyo-Org/Hikyo/issues/1331#issuecomment-7218738089). MB: [metering and billing](https://github.com/Hikyo-Org/Hikyo/issues/1324#issuecomment-7929877381). IR: [installations and routing](https://github.com/Hikyo-Org/Hikyo/issues/1328#issuecomment-7929946361). SA: [signup abuse controls](https://github.com/Hikyo-Org/Hikyo/issues/1613#issuecomment-7930019888). K: [key custody](https://github.com/Hikyo-Org/Hikyo/issues/1314).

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
4. **The region annex**, one per region: Annex IV (sub-processors) plus where the data is. An org's region is fixed when it is created (RG3), so its annex is too.
5. **The transfer annex**, only for a customer established outside the EEA in a country without an adequacy decision. It holds the transfer clauses, Module Four. Until counsel clears it, such a customer cannot create an org (accepted by the owner on 2026-12-22).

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
| 9, 10 | 7.5 | Sensitive data | The service is not designed for it, and Hikyo does not inspect values to find it. All values get the strictest handling. Counsel: whether that is enough |
| 28(2), 28(4), 28(3)(d) | 7.7 | Sub-processors | **Option 2, general authorisation.** The blank reads: 30 days; 72 hours for an urgent replacement (section 6). An objection lets the customer leave, and does not stop the change. Counsel: whether that is allowed (section 10, question 3) |
| 28(3)(a), Ch. V | 7.8 | Transfers outside the EEA | None by Hikyo or its listed sub-processors at GA. Section 1 covers customers outside the EEA |
| 28(3)(e) | 8(a), 8(b) | Requests from data subjects | The customer answers them with the product's own tools. A request that reaches Hikyo goes to the privacy contact promptly, and within 3 working days at the latest, unanswered |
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
- The person who creates the org gives: the controller's legal name, address and country of establishment; their own name and position; the privacy contact's name, position and email; and, if the customer has them, its data protection officer and its EU representative. They confirm that they may bind the controller.
- Three facts are shown in plain words next to the button, not only in the text: Hikyo deletes the org for good after the contract ends (3.4), what stays afterwards (section 7), and how sub-processors change (section 6).
- The product shows its own stored copy of the text, so what is accepted is what is hashed. The public copy and the sub-processor lists are on a different domain from the instances (IR3).
- An org created while a sub-processor change is pending sees that change before accepting, and accepts the list with it. It has no separate right to object to that change.
- The BV signs each version once, in advance. The customer's acceptance is the second signature.
- **The acceptance record** holds: org ID, controller details, who accepted and in what position, DPA version and its SHA-256 hash, region annex version, date and time. The customer can download the exact text with this record at any time, and may ask for a countersigned PDF.

Counsel: whether this meets the "signature and accession date" line of Annex I. EDPB 07/2020 para. 101 recommends signatures.

### 3.2 Changing the DPA

- A new version is sent to the privacy contact and shown to every org admin. It binds an org only when an admin accepts it. Until then the accepted version stays in force.
- Publishing a new version on a website changes nothing (EDPB 07/2020 para. 110).
- A change to the sub-processor list is not a new version. It follows section 6.

### 3.3 Breaches

- **Who is told:** the org's security contacts (BR2). The customer must keep them current. The billing contact is the fallback. An org without one, such as a free org, falls back to its org admins, by mail (SY5 in the [specification](../spec/hosted-ga.md#6-synthesis-decisions)). Admins also see the notice in the product.
- **When:** without undue delay. Hikyo decides within 24 hours of the first alert whether there is an incident, and sends the first notice within 24 hours of that decision. So the first notice comes at most 48 hours after the first alert. Updates follow at least every 72 hours, and the final report within 30 days (BR3).
- **What:** what Art. 33(3) and Clause 9.2 ask for, as far as Hikyo can know it: the nature, the categories, the window, a contact point, the likely consequences and the measures taken. Hikyo does not look inside a Sealed org to write the notice. The exposure report the customer opens in its own org has the detail.
- **Who files:** the customer decides on notices to its authority and to people. Hikyo does not file for the customer.
- **For login accounts** Hikyo is the controller and does its own notices.
- Hikyo keeps a register of every incident (section 7).

Counsel: whether the 24-hour triage step fits "without undue delay". EDPB 9/2022 para. 44 says the processor only needs to establish that a breach occurred, not how serious it is.

### 3.4 End of the contract

- **Return.** The customer can export its values (through a key holder), metadata and audit trail at any time until the cut-off.
- **The customer deletes the org itself:** a 7-day window, then the shred and the hard delete.
- **The contract ends without that** (OL3). There are three causes (MB12, SA16): the customer ends it, the org has been suspended for 60 days over an unpaid invoice, or Hikyo closes the service or a region after at least 90 days' public notice. A legal deletion order starts the same path (OL8), and may skip the notice below. Hikyo never ends one customer's contract because it wants to, or for abuse.
- **Then:** every admin and security contact is told. For 30 days the org is read-only and export stays open. It is cut off, and after at least 7 more days it is shredded and hard-deleted. A second person must confirm before the cut-off and again before the shred (MB13). Until Hikyo asks the key providers to destroy the keys, at least 15 minutes after the second confirmation, settling an unpaid invoice stops this. So does any admin who withdraws the customer's own ending, which one admin alone can start. A later stop works only if the provider can still cancel the destruction. A stop after the cut-off leaves the keys cut off until two admins, or one with a recovery key, switch them on again (KS3). The DPA gives Hikyo this instruction in advance.
- **An abuse suspension has no end date** (SA16). The data stays until Hikyo lifts the suspension, the customer deletes the org, or the contract ends. Export and deletion stay open all that time.
- **The customer's choice** between deletion and return can change until the cut-off (EDPB 07/2020 para. 140). Return is always followed by deletion.
- **Two dates.** Sealed values are unreadable once the shred is final, except for someone who copied the org's opened org key from a server's memory before that. That copy still removes the outer layer in every backup until it expires (H44). To read a value from a backup, they also need the backup key and a key that opens the environment, such as a key holder's, or the root key if unattended access was on when the backup was made. Turning it off and rotating later does not change older backups. Before the shred is final, those older backups can also be opened without a copied org key, by someone with the backup key, the root key and the use of one of the org's custody keys (H2). Everything else the shred reaches is gone from the backups 35 days later. If a backup outlives that date, the customer is told why, and the second receipt waits.
- **Two signed receipts** go to the security contacts, and to the billing contact if there is one. They are meant as the certificate that Clause 10(d) asks for. They state that the key providers' own purge is not verified.
- **What stays** is section 7, and only that.

Counsel: does the advance instruction hold as the customer's choice and consent? Does section 7 fit Art. 28(3)(g)? Clause 10(c) gives the processor one reason to end the contract; may the main contract add non-payment and closing the service? Are at least 90 days' public notice, then 30 days and 7 days, enough when Hikyo closes the service or a region? May data under an abuse suspension stay without an end date?

### 3.5 Audits

- Every customer gets the current audit and test reports, Annex III and its row of the Art. 30(2) record.
- Every customer may audit, or send an independent auditor, "at reasonable intervals or if there are indications of non-compliance" (Clause 7.6). Hikyo charges nothing for its own cooperation with that. This goes further than CR4, which only promises reports.
- Unrestricted access and inspection terms for financial firms (DORA Art. 30(3)) are a separate agreement, on request, at the customer's cost (CR4).
- An audit never shows one customer another customer's data.

Counsel: the line between the second and third point. EDPB 07/2020 para. 145 warns that costs must not put a customer off.

## 4. Annex II: the processing

| Item | Text |
| --- | --- |
| Subject and purpose | Storing, versioning and delivering the customer's configuration and secrets, and recording who did what |
| Nature | Storage, encryption, decryption during a request, delivery to machines and destinations the customer chose, logging, backup, deletion |
| People | The customer's members and invitees; its security contacts and privacy contact; the people its machine identities belong to; anyone whose data the customer puts in a value |
| Data | Names, email addresses and roles in the org; grants; public keys; audit events with actor, IP address and user agent; usage counts; names of projects, environments and keys; the values themselves, whose content Hikyo does not know |
| Sensitive data | Not intended. See Clause 7.5 above |
| Duration | The contract, then the periods in sections 3.4 and 7. During the contract, access events stay 90 days in the database and 365 days in the off-host copy, where their personal fields are encrypted |
| Place | The org's region country. The two custody key companies and the mail company may be anywhere in the EEA, so mail leaves the region country |

## 5. Annex III: security measures

Each line must be true on the day the DPA goes live, and must match the hosted-service ADR's honest statement.

- Values are encrypted under org keys. Each org key is wrapped by two custody keys at two separate companies, and the customer can cut both off.
- The server decrypts during a request. Hikyo stores no key that opens secret values, "except for environments you enable or have enabled for unattended sync or workload identity, and the destination credentials you give us for them" (honest statement).
- Names, schemas and audit metadata in the instance are not encrypted with org keys.
- *Until gate 9 passes:* the outside review of the whole design is not finished, the service is a free beta, and the customer should not store real production secrets in it (H42, SY17).
- Two people for every deploy, except a published emergency path for urgent fixes (SC1), and for every change to the root key or the key policy at the key service. One person at Hikyo can rebuild the root key and the backup key from their offline pieces without the second person (H48). Someone that person trusts can reach one of those pieces of each key, and could rebuild both together with the outside co-approver. The rebuilt keys do not open sealed values, with the exceptions in H2 and H24.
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
| Second site, one per region: backups and erasure ledger replica | Ciphertext, IDs and hashes | A different company from the production host, in the region country, with write-once storage. Never the place of a site restore (SY4) | [not contracted] |
| Place of a site restore, one per region | Everything in use after a site loss | The production host's rules. It must be on the list before the first org, so that a disaster needs no notice period. Never the backup provider (SY4). Another company is preferred, and the production host's own second site is allowed | [not contracted] |
| Keys that wrap the root key and the backup key (K2, HA12) | The wrapped keys and the log of their use. With a database copy, the root key opens environments with unattended access | EEA company not subject to non-EEA law. The production host's own key service, or one of the two custody key companies | [not contracted] |
| Evidence store and tamper detector, one per region | Org IDs, event types, times and hashes; sealed personal fields, names and free text; security contacts; incident records | EEA company, in the region country, separate from the production host, the second site and both custody key companies; write-once in compliance mode | [not contracted] |
| Custody keys, first company | Wrapped org keys and the log of their use | EEA company not subject to non-EEA law; anywhere in the EEA | OVHcloud, France [not contracted] |
| Custody keys, second company | The same | The same; a separate company | Scaleway, France [not contracted] |
| Mail delivery, for the product and for the tamper detector | Addresses, and the mail text: invitations, sign-in, reset and confirmation links, notices | EEA company not subject to non-EEA law; processing in the EEA; security mail on its own sending domain (SA3). One company for both weakens the detector's independence (BD10), so two are better | [not contracted] |
| Outside co-approver | Read access to the evidence store; copies of every customer notice and of alerts for the whole instance; org IDs of contracts that are ending (MB13); one of three shares of the root key and one of the backup key, useless alone (K8, SY19) | One or two people, or a firm that names them, in the EEA; confidentiality; no access to values. The name of an org may be shown, with its org ID (SY27). **Not shown:** every name that an org gave to something inside it, free text, and the names of contacts (SY29). For an unpaid invoice, only its number and state. A reserve is named before the first paying customer (SY31). Until they take over, they read nothing and can sign nothing but a new approver list. They sign the same duty of confidentiality. If any of this is not built when the DPA is signed, this row lists what they can see instead | [not contracted] |
| Support mailbox or ticket tool | Whatever a customer writes | EEA company; the form warns against sending secrets | [only if a third party runs it] |
| Traffic scrubbing against denial of service | IP addresses and encrypted traffic | Passes traffic through, never ends TLS (RG9); EEA company | [only if not the production host] |
| Pager for the on-call person | Signals with an org ID | EEA company, or send no org ID and leave it off the list | [only if a third party runs it] |

**Not on this list, and why**

| Party | Why |
| --- | --- |
| Payment provider, the billing service's host and its mailer | They handle Hikyo's own billing data, never org content. The payment provider gets a billing customer number, not the org ID (MB9, MB10). They are named in the privacy notice, and the region's list links to it. RG5's place rules still apply to them |
| Signup check | Hikyo hosts all of it: the list of refused mail domains (SA6), and the proof-of-work check for a new org by email (SY25). Nothing goes to another company |
| A notary or bank for the escrow shares | None at GA (SY19). If one is added later, it holds one of three pieces and no customer data. Counsel: whether it belongs on the list then |
| Registrar, DNS host and certificate authority | They hold instance names, which carry no customer name (IR1, IR3). The DNS host sees which instance name is looked up, and from which resolver. Counsel: confirm |
| Metrics, logs and traces | Hikyo runs them on the production host (O10). A separate party would go on the list |
| Transparency log for deploys, public website, status page, advisory page | No customer data |
| Sync destinations, sign-in providers and log streams the customer sets up | The customer chose them and instructs the delivery |
| Sign-in with an outside account (for example GitHub), if hosted offers it | The person chooses it, and login accounts are Hikyo's controller data. Counsel: confirm |

### 6.4 How a change works

| Day | What happens |
| --- | --- |
| 0 | Notice to the privacy contact by mail, to every org admin in the product, and in the region's public change log |
| 0 to 30, day 30 included | Any org admin can object in the product, after signing in again. No reason is needed. Silence counts as authorisation (EDPB 07/2020 para. 157) |
| 23 | The last day on which an org can delete itself and be gone before the change starts. That takes 7 days (KS4) |
| After day 30 | The change may start, whether or not an org has objected |
| 31 to 44 | Hikyo and an objecting customer look for a solution. The org works normally. Its data may already be with the new company |
| 44 | No solution: the customer's contract ends without a fee, and prepaid money for the time after that is returned. The end-of-contract path starts (3.4) |
| 74 at the earliest | Cut-off, after the second person confirms |
| 81 at the earliest | Shred and deletion, after the second person confirms again |

- **An objection does not hold the change** (owner, 2026-12-22). The customer may leave without a fee. A shared instance cannot leave one org out, so between day 31 and its deletion the data of an objecting org can be with the new company. The notice, and the screen where an admin objects, say so.
- **Being gone in time.** An org that starts deleting itself by day 23 is gone before the change can start, because deleting takes 7 days. The notice gives the date. This needs two admins, or one admin with a recovery key (KS4). An org without either can only end its contract, which takes at least 37 days, so it cannot be gone in time.
- **The objection is the customer's own ending of the contract, on a condition.** The product says so before the admin confirms: "If we find no solution by [day 44], this ends your contract." This keeps to MB12, where Hikyo never ends one customer's contract by its own choice. Any admin can withdraw it until the keys are destroyed, and that withdraws the objection too.
- **The same screen warns** that after the cut-off, reopening the org needs two admins, or one admin and a recovery key (KS3), even if the objection is withdrawn.
- **Objecting by mail.** The privacy contact can object by mail. That cannot end the contract by itself, because a privacy contact may not be allowed to bind the customer. Hikyo tells every admin at once. An admin must confirm in the product by day 44. If no admin can sign in, the contracting party confirms in writing, Hikyo checks that through a second channel, and an objection from any admin or security contact stops it (MB12). An objection nobody confirms lapses on day 44, and the privacy contact, the security contacts and all admins are told.
- **Being gone does not cover the records in section 7, or older backups.** Backups stay with the old company until they expire, and are not copied to the new one. The records stay after the org is gone. If the change replaces the company that holds them, write-once entries stay with the old company until they expire, and the other records move to the new one: org IDs, hashes and incident facts, never names or values. The notice says so.
- A replaced company stays on the list until it holds no more data.

**Urgent replacement.** Allowed only when a listed company fails, stops or becomes unsafe, and no listed company can take over. The notice goes out at least 72 hours before any data moves, and says why it is urgent. The right to object and leave without a fee stays, but data may already have reached the new company. There is no last day to be gone first, because deleting an org takes 7 days. The notice says both.

| Role | Urgent path? |
| --- | --- |
| Mail, evidence store and tamper detector, support, scrubbing, pager | Yes. A mail company can read sign-in and reset links, so the notice says that |
| Outside co-approver | Yes, also when the co-approver simply leaves. Until there is a new one, nobody can confirm the end of an objecting org's contract (MB13). That org can still delete itself |
| Second site | Yes, but only to store backups, which are encrypted. An instance is never restored there (SY4) |
| Production host, place of a site restore | No. The listed place of a site restore takes over |
| Custody key companies | No. Either custody key alone opens an org key (KS9), so one company can fail without stopping the service. That leaves one copy of each key until a replacement is in place |
| Root key service | No (DP6). No custody key replaces it: while it cannot be reached, no server starts and no restore runs. The way out is to rebuild the root key from its escrow, which the owner can do alone (SY19), and wrap it at another company that is already on the list (K2, K8). The backup key sits at the same service. A restore therefore also needs that key rebuilt, from its own escrow shares (HA12, SY19). Counsel: whether that company's wider task needs a notice of its own. If no listed company can do it, this role has no quick way out |

Counsel: whether two periods can fill the one blank in Clause 7.7(a), whether 72 hours leaves "sufficient time", whether an objection may count as a conditional ending of the contract, and whether a right to leave is enough as "the opportunity to object" when the change goes ahead anyway (section 10, question 3).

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
> - **Earliest start:** [date, more than 30 days from now]
>
> **You can object, and leave without a fee. You cannot stop the change.** If you object, your data may still be with us when the new company starts, and then it can reach that company.
>
> **To be gone first, start deleting your org by [date, day 23].** Deleting takes 7 days. It needs two org admins, or one admin with a recovery key. Export what you need before that. Some records stay after deletion, and older backups stay with the old company until they expire.
>
> You can object until [date]. An org admin can do that in Hikyo, under the org's privacy settings. You can also reply to this mail, and we will check with you that the objection is real. You do not have to give a reason. If we find no solution by [date], your contract ends without a fee and we return what you paid in advance. The change goes ahead in either case.
>
> This mail has no links and never asks for a password.

**For an urgent replacement,** the "Earliest start" line and the three paragraphs below it become:

> - **Earliest start:** [date and time, at least 72 hours from now]
> - **Why it is urgent:** [reason]
>
> You can object until [date]. An org admin can do that in Hikyo, under the org's privacy settings. You can also reply to this mail, and we will check with you that the objection is real. You do not have to give a reason, and you can leave without a fee. But you cannot stop the change, and your data may already have reached the new company before we have dealt with your objection. Deleting your org takes 7 days, so it cannot be gone before the change starts.

Each notice is recorded: notice number, org ID, list version, sent, delivered or bounced, objection and its outcome. After a bounce, the notice goes to the security contacts and the org admins are alerted.

### 6.6 Contract with each sub-processor

- The same duties in substance as the DPA (Art. 28(4), Clause 7.7(b)).
- The customer may take over the contract's end and order deletion if the BV disappears or goes bankrupt (Clause 7.7(e)).
- A copy for the customer on request, with secrets removed (Clause 7.7(c)).
- It tells Hikyo about its own sub-processor changes early enough for Hikyo's 30 days.
- It tells Hikyo about a breach early enough for the deadlines in 3.3.

## 7. What stays after an org is deleted

| Record | What it holds | How long | Role proposed to counsel |
| --- | --- | --- | --- |
| Evidence store entries, including the log of staff searches in the log store (O12) | Org ID, event type, time, hash, and the org's name where an event holds it (SY27). Personal fields are sealed under a key the shred destroys | The audit trail's `security` period (BD16): 365 days from writing. That is the ops spec's default, chosen here for hosted | Open, see below |
| Lifecycle events in the instance trail | Org ID, event, time | The same `security` period | Controller |
| Stop page refusals and confirmations in the instance trail (SY27) | Org ID, operation, time, and the person. In the evidence store the person is sealed under a key the shred destroys | The same `security` period | Controller |
| Erasure ledger | IDs and hashes, and the stages of an ending contract (MB15) | Until no backup older than the entry is left, normally 35 days | Controller, or part of finishing the deletion |
| Incident record and register | Org ID, class, window, instances, digests, notice status. No names or contacts | Org IDs: 5 years after the final report. Then the org IDs are removed; the rest stays | Controller (its own accountability) |
| Copies of the two deletion receipts, the acceptance record, and the record of sub-processor notices | Org ID and controller details; the name of the person who accepted | 5 years after the org is deleted | Controller (its own contract evidence) |
| Server logs and traces | Org IDs and other IDs, no names (O10) | 30 days | Processor |
| The co-approver's copies of notices and alerts | Org IDs, org names in notices, incident facts | 365 days, as a duty in its contract | Processor |
| Logs kept by the key companies and the mail company | Key IDs and times; addresses and delivery status | [each company's own period; at most 365 days for key logs and 30 days for mail logs] | Processor |
| Support mail, if a customer wrote any | What the customer wrote | 12 months after the question is closed | Processor |
| Abuse case record, if there is one (SA11) | Org ID, evidence, decision | Section 8 | Controller |
| Security contacts and privacy contact | Name, address | Until the second receipt is sent (OL17) | Processor |
| Billing records, held centrally in the EEA | Hikyo's own controller data: legal name, address, billing contact, org ID, invoices, billed counts | 7 or 10 years for the financial administration, 12 months for the rest (MB9). Counsel confirms | Controller |

- **A hold.** If a claim or an authority's investigation is open when a period ends, only the records it needs are kept until it closes.
- **For an org that is still active, too.** The database keeps access events for 90 days. The off-host copy in the evidence store keeps the same events for 365 days, with their personal fields, the names of things inside the org and free text encrypted. The org's own name is not (SY27). Annex II must say so, not only this section. (Added from [Grilling: bounding audit storage per org](https://github.com/Hikyo-Org/Hikyo/issues/2058#issuecomment-7930938281).)
- **This list is what the closed decisions show.** It must be checked against the running service before launch.
- **Why 5 years.** A Dutch damages claim expires five years after the injured party knows both the damage and who is liable (BW 3:310(1)). The final report is when a customer normally knows both. The same period fits the acceptance record, receipts and notices, counted from the deletion. A longer outer limit exists in Dutch law, and a data subject may learn of damage later: counsel. The GDPR sets no period for breach records and leaves it to the controller (EDPB 9/2022 para. 124). The AP's page sets none either.

Counsel: Art. 28(3)(g) and Clause 10(d) allow a copy after the end only where EU or Member State **law requires** storage. No such law was found for the evidence store entries. Three ways to look at: Hikyo as controller for this small, disclosed remainder; the customer's documented instruction to keep it; or a shorter period.

## 8. Where Hikyo is the controller

Not covered by the DPA; the privacy notice covers it: login accounts (BR5), billing, the records marked "Controller" in section 7, the names of staff in the production access feed, and these:

| Data | Purpose | How long |
| --- | --- | --- |
| Source network of a signup (SA2) | Preventing abuse: limits, and tying a batch of junk signups together | 30 days |
| Email address of a signup that was never finished (SA4) | Sending the link, and limiting mail to one inbox | Until 24 hours after the last link expires |
| Keyed digest of the inbox that created an org (SY26) | At most 3 free orgs per inbox | Until the org is deleted |
| Who created an org, who last renamed it, and for which orgs and names a person passed the stop page (SY27) | Deciding when the stop page appears | Until the org is deleted. The first two also go when that account is gone, and what a person passed when they leave either org |
| Requests that the stop page refused, and pages that were passed: person, org id, operation (SY27) | Showing in the instance trail what happened, without telling the org | As long as other events in the instance trail |
| Address of someone who may invite by email, how it was verified, and by which provider (SY27) | Showing who sent an invitation | Until the account is deleted, that sign-in is removed, or the provider states another address or no longer vouches for it |
| An address that someone asked to confirm by mail (SY27) | Sending the link, and limiting mail to one inbox | Until 24 hours after the link expires |
| Used challenges of the signup check (SY25). They hold no address and no name | Accepting each solved challenge once | Until the challenge expires |
| Name and address of a person who reports abuse (SA11) | Confirming the report and telling them the decision | 90 days after the decision and any appeal |
| Abuse case record (SA11, SA13) | Showing why Hikyo acted | 12 months after the case closes. A case stays open while its suspension lasts |
| Access logs of the static front page, with IP addresses (IR5) | Security of the site | 30 days |

The hold in section 7 applies here too. Counsel: these periods.

Counsel: accounts created by a customer's own SSO or SCIM. The customer decides who gets one, but the login belongs to Hikyo's service.

## 9. Art. 30(2) record of processing

Kept for every region, in electronic form, and shown to the AP on request (Art. 30(3), 30(4)).

**Kept whatever the exemption says.** Today Art. 30(5) exempts a company under 250 people only if, among other things, its processing is occasional, and Hikyo's is not. Omnibus IV raises that to 1,000 people and keeps the duty only for processing that is likely to be a high risk or needs a data protection officer. Hikyo keeps the record even if that exempts it, because customers get their part as evidence (3.5).

**Part A, once per region**

| Art. 30(2) | Entry |
| --- | --- |
| (a) Processor | [BV name, address, email]. EU representative: none needed, the BV is in the EU. Data protection officer: [none, or name; counsel] |
| (a) Other processors | The region's sub-processor list, version [n] |
| (b) Categories of processing | Storage and delivery of configuration and secrets; membership and access; audit trail and evidence copies; backup and restore; product mail; support under a grant; deletion |
| (c) Transfers outside the EEA | None by Hikyo or its sub-processors. Transfers to a customer outside the EEA are in part B |
| (d) Security measures | Annex III, version [n] |

**Part B, one row per controller**

| Org ID | Controller, address, contact | EU representative and data protection officer, if any | Country, and transfer basis if outside the EEA | DPA version, accepted on | Region annex version | Options that change the processing (unattended access on, support grant open) | Ended on |
| --- | --- | --- | --- | --- | --- | --- | --- |
| | | | | | | | |

Part B comes from the acceptance records, which are kept in the region and not in the central billing service, and the org's own settings at instance level. Nobody looks inside an org to fill it. It stays in the region. A row is kept as long as the acceptance record: 5 years after the org is deleted.

Hikyo also keeps its own Art. 30(1) record for section 8. That is separate from this file.

## 10. Questions for counsel, in one place

1. Does the advance instruction to shred at the end of a contract hold as the customer's choice under Art. 28(3)(g)?
2. May the records in section 7 stay, in which role, and for how long? This includes the 5 years.
3. Do the additional terms leave the Clauses unchanged? Can two notice periods fill Clause 7.7(a)? May an objection count as a conditional ending of the contract? **And the main point since 2026-12-22:** the customer gets at least 30 days' notice, may object and may leave without a fee, but the change starts after day 30 anyway, and the data of an objecting customer can reach the new company before it is deleted. Is that a real "opportunity to object" under GDPR Art. 28(2) and Clause 7.7(a)? If not, would a longer notice help, so that ending the contract finishes in time? And may an org that is created while a change is pending be without a right to object to it, because it saw the change before accepting?
4. Does acceptance in the product meet Annex I's signature line?
5. Does the breach timeline in 3.3 meet Art. 33(2)?
6. Is the outside co-approver a sub-processor, or a person under Hikyo's authority (EDPB 07/2020 para. 78)? This draft lists it either way.
7. Who is the controller for login accounts made by a customer's SSO or SCIM?
8. Does the BV need a data protection officer (Art. 37)?
9. Is the transfer annex complete for customers outside the EEA, including one that is itself subject to the GDPR (Art. 3(2))?
10. Liability, and how the DPA and the main contract fit together.
11. Is any further text needed for German customers in eu-de?
12. May Hikyo end a contract for non-payment or closure next to Clause 10(c), and keep data under an abuse suspension without an end date?
13. Are the abuse-prevention periods in section 8 right?
14. How quickly must a legal deletion order be carried out? May it wait for another end-of-contract path that is held or stalled? In the draft [Sealed protocol specification](../spec/sealed-protocol.md#112-changes-allowed-while-keys-are-not-open), an org has one such path at a time, so an order can wait a long time behind one that Hikyo cannot stop by itself, such as a customer's own termination.
