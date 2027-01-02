# Hikyo hosted service: general availability specification

Status: **proposal, 2026-12-22.** This is the destination of the map [Wayfinder map: Hikyo hosted service at general availability][t1301], written for [Synthesis: hosted-service GA specification and amendment proposals][t1335]. No Sealed code exists yet, and this set changes no locked ADR.

This document tells an implementer what to build, in what order, and what is still undecided. Four companion files belong to it:

| File | What it holds |
| --- | --- |
| [Amendment proposals](./hosted-ga-amendments.md) | One proposal per locked ADR, with proposed text and classification |
| [Gate list](./hosted-ga-gates.md) | Every acceptance gate, who can clear it, and what it blocks |
| [Owner confirmation list](./hosted-ga-owner-confirmations.md) | Every decision made under delegation, with the owner's answers so far |
| [Penetration test scope](./hosted-ga-pentest-scope.md) | What an outside testing firm is asked to quote on (GL178) |

## 1. How to read this

**Where a decision lives.** Each decision lives in one ticket resolution. This document gives the gist and the code, such as KS2, and section 3 links each code family to its resolution. If this document and a resolution differ, the resolution wins, except on the points of section 3.4 (the owner's answers), section 6 (synthesis decisions), section 7 (later changes) and section 8 (the honest statement), and wherever section 4 repeats one of them. For exact formats, limits and orderings, read the resolution as well. This document gives the gist and does not replace it.

**Locked ADRs still bind.** Until an amendment is locked, the ADR text is the rule for released code. The base design is the [hosted-service ADR](../adr/hosted-service.md), decisions 1 to 12. Read it first. This document describes the design after the proposed amendments.

**Who decided.** Three labels are used:

- **Owner:** the owner decided it in the ticket, on the date shown.
- **Under delegation:** an agent decided it because the owner delegated the ticket. Read every such decision as *decided under delegation, awaiting owner confirmation*. Section 3.4 lists the ones that the owner has answered so far. No other is confirmed.
- **Synthesis:** an agent decided it while writing this document (SY1 to SY32, section 6). The same label applies: *decided under delegation, awaiting owner confirmation*. The owner has confirmed the choice in SY1, SY2, SY6 and SY13 (section 3.4). SY19 and SY22 to SY31 carry out answers of the owner, and so do the attack review and the beta in SY17, and that two people confirm in SY18, and that an outside test comes before the first outside org in SY32. There the sentence that starts with "The owner decided" or "Accepted by the owner" states the owner's decision, and every detail around it is under delegation.

**Words.** Terms follow the [glossary](../../GLOSSARY.md). Older resolutions use retired words. These are the ones you will meet:

| In older resolutions | Term here |
| --- | --- |
| installation | instance |
| org slot key | org key |
| per-org KMS keys | custody keys |
| org head, state record | org checkpoint, environment record |
| off-host store | evidence store |
| holder secret | holder key |
| rotate-everything flow | guided rotation |
| detector, tripwire slot | tamper detector, tripwire value |
| hosted control plane | billing service |

Section 28 of the [amendments](./hosted-ga-amendments.md#28-text-that-is-not-a-locked-adr) lists the terms that the glossary does not have yet. The ones used most: **Declared pair:** two releases whose successor manifest says they may serve the same database together. **Finalize:** the step that ends a declared pair and turns the new release's gated features on. **Hoster connection:** the machine credential through which the billing service talks to an instance. **Instance record:** the signed statement of which signing key belongs to which hosted origin. **Audit allowance:** how many audit rows an org may add in 7 days. **Fetch unit:** the unit in which delivered values count towards a rate. **Roster:** the list, inside the signed org policy, of keys that may be key holders.

**Milestones.** Gates and work refer to these four. SY15 gives the reasons, and SY17 says which part of the external review comes before the Sealed code, and which before M3.

| Milestone | Meaning |
| --- | --- |
| **M1** | The amendment set is locked. |
| **M2** | The first outside org exists on a hosted instance, a free beta included. |
| **M3** | The first paying customer. |
| **M4** | General availability: regions, HA and unattended access all work. |

## 2. The design in one page

**The promise.** Every hosted customer org is **Sealed**. A stolen database or backup opens none of its secret values, even with the instance's root key. This holds for environments without unattended access. Standard orgs exist only on self-hosted instances. The one exception is Hikyo's own system org on each instance, which holds the instance's configuration. The server still sees values while it handles a request. Staff with production access could capture them then. At GA the owner alone has that access. Shell sessions are granted per use, recorded and shown to customers. Other ways in are listed publicly as not recorded. The access is not prevented (owner, 2026-11-13). An **attested unsealer**, a separate machine that alone could open values and proves which code it runs, is planned for after GA.

**The keys.** Each environment has its own environment key, wrapped to each key holder in a slot. Key holders are members, recovery keys, service accounts with a token of their own, and, where unattended access is on, the instance slot. All slots of an org sit inside an outer layer under the **org key**. The org key is wrapped by the instance's master key, and that result is wrapped again under two **custody keys** at two EU key service providers. Either custody key opens it. Destroying both shreds the org everywhere, backups included, except for someone who copied the opened org key from a server's memory before (H44). There is no fallback copy: if both custody keys are lost, the org is lost. The root key can be rebuilt from two of three offline pieces. At GA the owner holds two of them, so the owner alone can rebuild it (SY19).

**Tampering.** Rows that decide who may open what are signed. Each write moves the org's **org checkpoint** forward, and copies go to an **evidence store** at another provider, whose retention nobody can shorten. Closing the whole account there would still end it, and the co-approver would see that. Servers refuse state older than the evidence store has seen. A **tamper detector** replays each org's audit chain there and raises alerts. Hikyo's owner runs it, so customers can also stream their own trail as a check.

**The place.** A customer chooses a region (a country). Each region has one or more instances that share nothing. An instance has at least three server nodes and three PostgreSQL copies, one of each per zone, and survives losing a zone. Each instance has its own web origin and signs its transit keys with an instance signing key.

**The people.** Deploying to production needs two people, and each deploy is listed publicly. The exceptions are the published emergency path, and what someone with production access could do around it (H10). Support sees metadata only, and only after an org admin approves. The hoster can limit, suspend for billing or abuse, and end a contract, but cannot read values through the application.

**The outside.** One central billing service holds plans, prices and invoices. The open-source core has no billing code. It exposes usage and limits through its normal API.

```text
customer device                     hosted instance (one region, three zones)
+-----------------+   sealed        +--------------------------------------+
| CLI / agent     |   envelope      | server nodes (3+)                    |
| browser app     |---------------->|   open slots during a request only   |
| browser key     |                 | PostgreSQL (3 copies, sync quorum)   |
|   origin        |                 +---+--------------+-------------+-----+
+-----------------+                     |              |             |
                                        v              v             v
                               custody providers  evidence store  encrypted
                               A and B (EU)       + tamper        backups
                                                  detector        (in country)
```

## 3. Decision index

Each title links to the resolution. Addenda are linked separately, and a later addendum wins.

### 3.1 Decided by the owner

| Ticket | Codes | Decided | Gist |
| --- | --- | --- | --- |
| [Operator trust boundary][r1312], [addendum 1][r1312a1], [addendum 2][r1312a2] | R1-R9 | 2026-11-12, 2026-11-13 | Two operator roles. The owner alone has production access. Root actions at the key service also need an outside co-approver. Customers cannot pin, delay or veto a release. Addendum 2: GA has no TEE, so staff access to values in use is visible, not prevented |
| [Which keys may span orgs][r1314] | K1-K8 | 2026-11-13 | One org key per org, root key wrapped by an EU key service with a 2-of-3 escrow, random transit epoch keys that are deleted |
| [Per-org kill switch and crypto-shredding][r1315] | KS1-KS12 | 2026-11-13 | Two custody keys per org. One admin cuts off, a quorum undoes or shreds |
| [Support access model][r1316] | S1-S14 | 2026-11-13 | Customer-started, read-only, metadata-only grants of at most 72 hours |
| [Breach detection and tamper evidence][r1317] | BD1-BD16 | 2026-11-17 | Audit chain per org, evidence store, tamper detector, canaries, production access feed |
| [Rollback protection for Sealed state][r1345] | RB1-RB12 | 2026-11-18 | Org checkpoint, floor, restore epoch, rotation due |
| [Member key scope across orgs][r1319] | MK1-MK7 | 2026-11-18 | One member key per person per org |
| [Classical or hybrid cryptography][r1332] | CH1-CH9 | 2026-11-18 | Every new Sealed primitive is hybrid post-quantum |
| [Audit ordering and export lock redesign][r1330] | AO1-AO9 | 2026-11-18 | Writers only insert. One appender per trail sets the order afterwards |
| [Cyber Resilience Act and NIS2 duties][r1339] | CR1-CR10 | 2026-11-18 | A Dutch BV, reporting duties, support periods |
| [Personal values in Sealed orgs][r1322] | PV1-PV7 | 2026-11-27 | Only the owner's member key opens a personal value |
| [Limits model][r1323] | L1-L10 | 2026-11-27 | Per-org limits, stored in the core, unlimited by default when self-hosted |
| [Regions][r1326] | RG1-RG11 | 2026-11-27 | `eu-nl` and `eu-de` first. A region is one country. Data stays there |
| [Breach response and notification][r1318], [addendum BR16][r1318b16] | BR1-BR16 | 2026-11-27 | Notice deadlines, incident classes, guided rotation |
| [Supply-chain posture][r1331], [addendum SC10][r1331a] | SC1-SC10 | 2026-11-27 | Two people per deploy, public deployment log, separate key origin |
| [Per-org SSO, SAML and SCIM][r1321], [addendum SS25-SS28][r1321a] | SS1-SS28 | 2026-11-27. SS25 to SS28: 2026-12-03 | Org-bound providers reach only their own org. The addendum's corrections to SS1, SS5, SS6 and SS20 are **not** the owner's: an agent drafted them under delegation, and they await owner confirmation. One part of SS20 is answered: on 2026-12-31 the owner decided that access given by hand goes too |
| [Member key custody][r1320] | KC1-KC12 | 2026-11-27 | Keys in the OS key store or a passphrase file, an agent, device transfer |
| [HA and scaling][r1327] | HA1-HA17 | 2026-11-27 | Three zones, synchronous replication, site restore within 4 hours |
| [Observability that respects Sealed][r1431] | O1-O13 | 2026-11-27 | Content-free logs, traces and alerts |
| [Governance for the GA amendments][r1333], [erratum 1][r1333e1], [erratum 2][r1333e2] | G1-G19 | 2026-11-27. G14 to G19: 2026-12-07 | Weakening tier, 14-day notice, external cryptographic review |
| [Hosted vocabulary][r1334] | glossary | 2026-12-03 | The terms used here |
| [Mixed-version safety][r1329] | MV1-MV16 | 2026-12-07 | At most two releases at once, a Sealed minimum release, finalize and abort |
| [Org lifecycle and the erasure promise][r1325] | OL1-OL18 | 2026-12-07 | Suspension and key state are separate. Notice, cut-off, shred. Erasure ledger |
| [Day-to-day use of a Sealed org][r1619] | DU1-DU32 | 2026-12-07 | Refusal reasons, protection status, schema adoption per environment, commands |

The task [Reproduce cross-org SERIALIZABLE audit failures][r1311] supplied the measurements behind the AO decisions.

### 3.2 Decided under delegation, awaiting owner confirmation

| Ticket | Codes | Decided | Gist |
| --- | --- | --- | --- |
| [Metering and the billing boundary][r1324] | MB1-MB15 | 2026-12-21 | No billing in the core. A bounded hoster connection. Two people before a shred the customer did not approve |
| [Installations and routing][r1328] | IR1-IR16 | 2026-12-21 | One origin per instance on a dedicated domain, instance signing key, no org moves. The owner confirmed IR7 with additions (SY27) |
| [Signup abuse controls][r1613] | SA1-SA16 | 2026-12-21 | Verified email and small limits. Only a person suspends for abuse. The owner added a signup check, a cap on free orgs per inbox, and a stop page for orgs that look alike (SY25 to SY27) |
| [Load and upgrade targets][r1620] | LT1-LT21 | 2026-12-21 | Gate 7 at 50 fetches/s from 1,000 orgs, after the owner halved it (SY24). Gate 8 at 60 error-seconds |
| [DPA and sub-processor list content][r1621] | DP1-DP12 | 2026-12-21 | One DPA, an annex per region, 30 days' notice of a new sub-processor. An objection no longer holds the change (SY23) |
| [Importing an org from a self-hosted instance][r2053] | IM1-IM13 | 2026-12-22 | A `hikyo` import source. Nothing that grants access moves |
| [Bounding audit storage per org][r2058] | AS1-AS12 | 2026-12-22 | 100,000 audit rows a week by default, then callers are held to their usual rate |

### 3.3 Still open

[Passkey PRF on a separate key origin][t1614] has [interim findings][r1614] from an agent. Nobody has tried it with a real passkey. The test has three possible outcomes, and this document carries all of them (section 4.5).

### 3.4 Answered by the owner on 2026-12-22

The numbers are those of the [owner confirmation list](./hosted-ga-owner-confirmations.md), which records each answer. OC2, OC3, OC4, OC10 and OC66 came a day later, on 2026-12-23. Each of those five accepts a recommendation.

| No. | Answer | Carried out in |
| --- | --- | --- |
| OC1 | Confirmed: a separate domain, chosen by the owner, whose name is recorded once it is bought | IR1, section 4.7 |
| OC5 | Confirmed, with a condition: audit rows are never pruned early, and the owner is told at 50%, 75%, 85%, 90%, 95% and 100% full, with frequent reminders from 90% | SY22 |
| OC8 | Changed: the owner keeps the third escrow share for now. If Hikyo grows, a notary keeps it. That is prepared now, with no fixed moment | SY19 |
| OC8b, CQ2 | Accepted: the backup key is split like the root key, so for now the owner alone can rebuild that one too | SY19 |
| New | Accepted: someone the owner trusts, other than the co-approver, must be able to reach one of the owner's pieces of each key. In the third round: that stays, and they have no close ties to the co-approver (OC8c). That person is not chosen yet | SY19, GL172, H48 |
| CQ1 | Accepted: an approver list that replaces a co-approver must also be signed by the current co-approver or by a named reserve. The reserve is required before the first paying customer. The same rule decides whose signature counts for a deploy | SY31, GL177, H10 |
| OC16 | Changed: a customer may object and leave, and can host Hikyo themselves if they do not want the service | SY23 |
| OC36 | Changed: half the size, and half the load test | SY24 |
| OC50 | Changed: signup gets a captcha. Accepted afterwards: the invisible check (OC50a) | SY25 |
| OC51 | Confirmed, with two additions: `+alias` addresses are accepted, and one inbox can have at most 3 free orgs | SY26 |
| OC6 | Confirmed: an instance signing key, and clients that refuse when the check fails | IR11, IR12, section 4.7 |
| OC9, OC12 | Confirmed: an admin must confirm a newcomer's key fingerprint, and the signed org policy stays | SY2 |
| OC11 | Confirmed: raw bearer service-account tokens stay refused in Sealed orgs | SY1 |
| OC13 | Confirmed: Hikyo's own signatures are hybrid | SY6 |
| OC14 | Confirmed: while an org is cut off, audit copies are sealed to a public key | SY13 |
| OC19 | Confirmed: the country limit stays until counsel clears the transfer annex | Section 4.13 |
| CQ3, CQ4, CQ5 | Accepted: two people may share the co-approver's tasks, a firm is allowed, and the names of customers' projects and contacts stay hidden from them. In the third round (CQ5a): so do all other names inside an org and all free text, and an invoice shows its number and state only | SY29 |
| SP1 to SP19 | Accepted as a working draft of the Sealed protocol, which the outside cryptographers may still change. **Not an approval to build**. In the third round: SP18 and SP19 as they were merged, and the older text stays until part 1 of the outside review is done (SY30a) | SY30 |
| Repair after tampering | Accepted: for launch, restoring the whole instance is the only repair when an org's records were changed while its keys were off. In the third round: H41 tells customers (SY30b) | SY30, H41 |
| Attack review | Accepted: it becomes part of the cryptographers' assignment. It has not been done | SY17 |
| OC66 | Accepted: an outside penetration test is required before the first outside org. The budget, the firm, the timing and whether a summary is published are not decided | SY32, GL178 |
| Allowed networks | Accepted, separately from the confirmation list: an optional list of networks per service account, built before GA, and H51 | [machine-identities](../adr/machine-identities.md#amendment-allowed-networks) |
| H17, H19 | Accepted: one addition to each. In the third round a second one to H19, about a removal while the evidence store is unreachable | Section 8.3 |
| SS16, SS27 | Changed: a SCIM binding that waits for approval accepts `active:false` only and refuses everything else. Removing a provider waits for a person to confirm when it would delete accounts of key holders in a Sealed org. In the third round: only a plain `active:false` counts (SS16a), and the person who removes the provider confirms (SS27a) | SY28 |
| OC7 | Confirmed after an investigation, with additions: org names are not unique, a stop page protects the members of the org that is copied, hosted instances refuse a few names, and domain proof comes later. In the third round, two points of OC7a: after a rename a member is refused until they confirm, and the last person to rename must qualify for the exception too | SY27 |
| OC2 | Accepted on 2026-12-23, with a condition: outside cryptographers approve the protocol design before any Sealed code is written. A free beta may open before the rest of the review is finished, with a public statement that says so. **The owner's condition: that statement tells people not to store real production secrets in the beta.** Paying customers wait until the review is finished | SY17, H42, GL9, GL70 |
| OC3 | Accepted on 2026-12-23: two people confirm before a shred that the org's own admins did not approve. The co-approver confirms before the cut-off and again before the shred. **No co-approver has accepted this task** (GL68) | Section 4.12, SY18, GL112, GL113 |
| OC4 | Accepted on 2026-12-23: one org admin can end the contract, and any other admin can stop that | Section 4.12, H30, GL112 |
| OC10 | Accepted on 2026-12-23: closing the service or a region ends every contract there, after at least 90 days' public notice, followed by the same 37 days. **A lawyer still has to check the notice period** | Section 4.12, H30, GL112 |
| Leaked tokens | Decided on 2026-12-23, separately from the confirmation list: join GitHub's program and revoke leaked tokens automatically, built once the first hosted instance runs. An org may choose to be warned only. **A recovery key's hash is registered, and that design must be settled before the outside review of the protocol.** The amendment is not locked | [leaked-token-intake-proposal.md](./leaked-token-intake-proposal.md), [sealed-protocol.md 15.1](./sealed-protocol.md#151-recovery-key-string) |

## 4. The design by area

Codes that start with MB, IR, SA, LT, DP, IM, AS or SY mark parts that the owner has not confirmed yet, except the owner's own answers in section 3.4. The details around those answers are not confirmed either. The other codes are owner decisions, except the corrections to SS1, SS5, SS6 and SS20 in the addendum (the owner answered the part of SS20 about access given by hand), and what section 7 changes.

Each part names its codes and the work package (W, section 10) that builds it.

### 4.1 Keys (W1, W4)

- **Root key.** An EU key service wraps it, and each node unwraps it once at start (K2). Changing it or its access policy **at the key service** needs the owner and the co-approver. A 2-of-3 Shamir escrow can rebuild it: any two of three shares (K8). The owner holds the first and the third, and the co-approver the second, so **the owner alone can rebuild it** (SY19). The root key is rotated after any escrow use.
- **Org key.** One per org, first wrapped by the master key, then separately by each of two custody keys at different EU providers (K3, KS1, KS9). It is the outer layer of every slot, personal slot and adapter credential. Nodes cache the opened key for 60 seconds (KS5). If a provider **refuses** because the key is disabled or destroyed, the cached key is dropped at once, and the org is refused. While one provider merely **cannot be reached**, the other one opens the key. If neither can be reached, nodes serve from cache for at most 1 hour (KS6). That covers only orgs whose key was cached when the outage began.
- **Key kinds.** Slots wrap to hybrid `MLKEM768-X25519` public keys (CH1). Signatures use `ed25519+mldsa65`, and both halves must verify (CH2). Server, CLI and browser use Go's standard library, the browser through WASM (CH5). GA uses the Internet-Draft KEM id `0x647a` and stores algorithm ids, so a later RFC change becomes a new suite (CH6).
- **Transit.** Clients seal holder keys to an hourly epoch key. Epoch key pairs are random, live in an `UNLOGGED` table and are deleted when epoch e+2 begins (K4). A key is published one epoch early, used for one, and accepted for one more, so it exists for at most about 3 hours. The table is empty after a database crash or failover, and nodes then make new keys. A client that meets an unknown or deleted epoch fetches the new key and retries once. Traffic captured earlier than about 3 hours ago can then no longer be opened from the live database or a backup, provided backups exclude that table (K6.4). A deleted row can stay readable in the database's files until its space is reused. W4 therefore picks a way to delete that removes the file, such as one table per epoch, or H16 stays as qualified.
- **Edge TLS.** The edge prefers hybrid key exchange and records the group used (CH7). A Sealed org refuses classical TLS unless an admin relaxes it, which is audited (CH8). W3 builds both.
- **Before the first customer backup:** K6.1 to K6.5 and KS11.1 to KS11.4 must hold. They are in the gate list.

### 4.2 Rollback protection (W5)

- Each environment has an **environment record**. It commits to the key version, the holder set, the slot set, the snapshot pointer, the rotation-due flag, a hash of the environment's other key material (transit, SSH CA and digest keys), and the Merkle roots of value and pending rows (RB2).
- The org's **org checkpoint** carries a restore epoch and a sequence. It commits to every environment record, every signed security row and the signed org policy.
- The **floor** is the higher of the evidence store's entry (cached 60 seconds) and the node's own memory. A node refuses a checkpoint below the floor, from an old restore epoch, or with rows it does not commit to.
- Security events reach the evidence store at once. Other changes go in a 60-second batch (RB3). A datastore writer therefore has a window of about 1 minute after a security change and about 2 minutes after a routine one. Names, descriptions, schemas and ordinary grants are in no checkpoint. For those there is no such limit, and a change may go unnoticed (H19).
- If the store cannot be reached, nodes serve for at most 1 hour, then refuse. A node that has not yet read an org's entry refuses that org at once (RB4).
- The CLI remembers the highest checkpoint it has seen per org and environment. It refuses a lower one, and reports two different states with one number (RB9). This compares what the server reports. It does not help CI runners or browsers, which remember nothing.
- The store's location, the node's store-signing key and the two restore-epoch verification keys are pinned in the instance configuration. Moving the store needs a carry-over record signed by the owner and the co-approver (RB8).
- **Rotation due** blocks every write that would seal under the old key version until a key holder rotates (RB5, RB6).
- Restoring an instance needs a **restore epoch** signed by the owner and the co-approver (RB7). Each org needs a **genesis entry** before its first write (RB8). At launch, restoring the whole instance is also the only repair for an org whose records were changed while its keys were off (SY30).
- Self-hosted instances may opt in to a store of their own (RB10).

### 4.3 Detection (W5, W9)

- Each org's trail has its own hash chain, and the instance trail has one too. Events are copied to the evidence store, with a chain head every 60 seconds (BD5).
- The server signs support grants, admin roles, org state, mode and the key holder list under a key derived from the org key, and refuses a row that does not verify (BD8).
- The **evidence store** is at an EU provider that hosts neither production nor a custody key, and spans several zones in the region's country (HA15, RG8). It is write-once in a mode the account owner cannot shorten (BD7, BD16).
- Fixed alerts cover key holder changes, rotation, an attempt to change the mode, policy, admin roles, unattended access, recovery key use, support grants, cut-off and shred. No setting turns them off (BD2).
- Canary orgs, honeytokens and opt-in **tripwire values** raise an alert when touched (BD3). A weekly drill fires every canary and one test tripwire, never a customer's own (BD10). An org may let its own tripwires trigger a cut-off (KS10, BD4, BD11).
- Customers see their chain heads, a production access feed with the name, reason, start and end of each production shell session (BD14). Each deploy appears in that feed too (SC2). Customers may stream their own trail (BD6). The owner runs both production and the detector. What does not depend on the owner is the write-once retention, the co-approver's read access and copies of alerts (BD12, without the names that SY29 hides), and the customers' own streams.

### 4.4 Key holders, members and personal values (W6, W7)

- A person has one member key per org (MK1). It never spans orgs. A captured key opens only that person's environments in that org.
- An environment keeps at least two key holders able to open it. A recovery key counts as one (DU9). Two cases differ. Removing a **key holder** is refused if fewer than two would remain (DU9, DU31). Removing a **membership**, by SCIM included, always proceeds. If that leaves fewer than two, publishing is blocked until a holder is added (SS4). Personal values are outside this rule (PV2).
- **Who may be a key holder** is in the signed org policy (SY2). Who currently is one sits in the signed key holder list.
- A new member without a key shows as "no key yet" (MK6). The admin who signs the newcomer's key into the roster must first confirm that they compared its fingerprint (MK3, made required by SY2).
- A member may replace their own key with the old key and fresh reauthentication (MK4). The key record goes when the last grant goes (MK5).
- **Personal values** are wrapped to the owner's member key under the org key. If the owner loses the key, they are deleted at once with a notice (PV1 to PV4). They are never delivered unattended (PV6).
- A complete, tested list of the keyring entry points a Sealed org refuses is a gate (PV7).

### 4.5 Key custody on devices (W6, W8)

- **Seed.** A member key comes from 32 random bytes generated on the first device. A passkey never derives it at GA (KC1).
- **CLI.** The key is in the OS key store, or in an `age` scrypt passphrase file where there is none (KC5). `hikyo agent` holds unlocked keys for 8 hours (KC6). Keys never come from an environment variable, a flag, a file path or CI (KC3).
- **New device.** A pairing code and a check code move chosen orgs from an enrolled device (KC7, KC10).
- **Desktop app.** It is its own device, with its own key store entry (KC9).
- **Approving.** A presented key must hold a slot or be the creator's registered key. Creating a Sealed org needs a key (KC4).
- **Browser.** Keys unlock for a fixed 8 hours, or until 15 minutes idle (KC11).

The passkey test asks two questions, and the answers select the branch:

| Test result | Build | Honest statement |
| --- | --- | --- |
| Passkeys work on the key origin in Chrome, Firefox and Safari, and the owner accepts the confirmation prompts | Branch A | H14A |
| Passkeys work, but the prompts are too many | Branch A without confirmations: an unlocked environment can be read and written silently | H14A-wide |
| Passkeys fail in one of the three, or the key origin cannot sign in to the API or bind the envelope cleanly there | Branch B | H14B |

**Browser, branch A: a separate key origin (SC6). Plan on this one.** Member keys are used only on `https://keys.<instance host>`. Its bundle has no npm package. It carries Hikyo's own Go code as WASM. Any Go module beyond the standard library and `golang.org/x/crypto` needs a written justification (SC5, SC6). The seed is stored there, wrapped under the PRF output of a passkey registered for that exact host (KC8). Build it like this:

1. A key-origin **window** for each passkey step (enrol, unlock, confirm) and a key-origin **iframe** for silent work. The iframe accepts only `open`, `write` and `lock`. Confirmations never count inside the iframe, because a hostile page can hide a frame under a decoy.
2. The key origin calls the API with a bearer credential bound to that origin, handed over through a one-time code.
3. The server exposes a non-secret session id, so the envelope can bind to the session from the key origin.
4. The key origin never serves `/.well-known/webauthn` naming the app origin. The app origin's cross-origin opener policy must not be copied to the window.
5. Unlock covers one environment. Reads inside it are silent. Any other read, and every write, needs a passkey confirmation (SC10, SY14).

**Browser, branch B: the fallback.** A dependency-free chunk on the app origin does the same work. The seed sits in IndexedDB under a non-extractable WebCrypto key, and no PRF is used (KC8). The honest statement then says more (section 8, H14B).

No client ever sends passkey PRF output to a server. That holds in both branches (KC gates, SC6).

### 4.6 Signing in (W10)

- An org may bind its own OIDC, SAML and SCIM provider. An identity from it is keyed `(kind, issuer, subject, org)` and reaches only that org (SS1, SS5).
- SCIM finds accounts only inside the org's own provider. The one exception is an instance provider whose binding an instance admin has approved: it still attaches across the instance (SS8, and the correction to SS6). While an existing binding waits for that approval, it accepts `active:false` and refuses everything else (SS16 as changed by the owner, SY28).
- An org can enforce its provider. Turning that on cuts off every sign-in and developer credential that did not come through it (SS9). An org admin keeps a bypass (SS3), and the last admin with an instance login is protected from lockout (SS18, SS26).
- When a person links a placeholder account to an existing one, an existing key record stays and the placeholder's slots are dropped. That can leave an environment below two key holders, with the usual alert (SS28).
- A session holds a set of sign-ins (SS10). Reach is checked at the operation, not only at login.
- Removing access always proceeds, with an alert (SS4). SY28 has two exceptions. A SCIM binding that waits for approval refuses `DELETE` and group changes, so only `active:false` takes access away. And removing a provider waits for a person to confirm when it would delete accounts of key holders in a Sealed org. A bulk removal gives one alert (SS13).
- SCIM `active:false` ends the person's access in the org, given by hand or by that binding, with the exceptions in [scim-provisioning.md](../adr/scim-provisioning.md) § 5.3 (SS20, and the owner on 2026-12-31, [#1831](https://github.com/Hikyo-Org/Hikyo/issues/1831)). The org's last `manage-members` grant is kept. It also blocks the org-bound link and ends its sign-ins (SS20 as corrected†). `DELETE`, or removing the last grant, deletes an account that exists only through that org's provider (SS20, SY16). Deleting an org deletes its providers, links and such accounts.
- Removing a provider deletes the accounts it leaves without any login (SS27). The last admin is kept, as under SY16. If accounts of key holders in a Sealed org would go, the removal waits until a person confirms it (SY28).
- Provider pins and accepted sign-in methods are in the signed org policy (SS12, SS23, SY2).
- SS25 to SS28 are owner decisions. They were added after the ticket's last review, so W10 checks them first.

### 4.7 Regions, instances and addresses (W3, W11)

- Regions at GA are `eu-nl` and `eu-de` (RG6). A region is chosen when creating an org and is then fixed (RG3). The custody key services are OVHcloud and Scaleway (RG10). The hosting company is not chosen. TLS ends only on the region's own infrastructure (RG9). The evidence store is in the region's country too (RG8).
- **A region opens only when all of these exist in its country:** a production site with three zones, a backup provider that is a different company, an evidence store across several zones that is separate from production and custody, and a named site for SY4's restore. Nobody has verified this for either country (section 9.1).
- Staff who can reach production are in the EEA. Companies that can see values must be EEA companies that are not subject to non-EEA law, for example through a parent company (RG5). Nobody has checked this for a real company yet, and it is a question for counsel.
- An instance's address is `https://<region>-<n>.<hosted domain>`, for example `https://eu-nl-1.<hosted domain>` (IR1). It is permanent (IR2), because passkeys are bound to it. The hosted domain is not `hikyo.app`, but a separate domain, chosen by the owner, whose name is recorded once it is bought (OC1). It has DNSSEC, CAA and HSTS. Losing it would lose every passkey, so the holder must meet the registry's conditions, and the runbook says how that stays so (GL87). Changes to DNS, registrar or certificates need two people (IR3).
- A static front page lists the instances (IR5). There is no lookup service. A person has one login per instance, and hosted instances cannot be linked to each other (IR9).
- An org's address uses its org id (IR6). Org names are not unique, and creating or renaming an org never shows that a name is taken (IR7, SY27). An invitation leads with the inviter's address, shows the org id, has a fixed subject, and is limited to 30 an hour (SA7). Someone who is about to join an org that resembles one of theirs gets a stop page first, and so does a member when their org gets such a name (SY27). A hosted instance refuses a few names, such as those that contain "hikyo".
- A **full instance** refuses new orgs only (IR8). It is full at 50% of any tested limit and warns at 35% (HA7, LT11). Existing orgs keep growing after that, so the owner is told again at each of six levels up to 100% (SY22).
- An **instance signing key** signs each epoch key (IR11). An **instance record**, signed by two people and listed in the deployment log, says which signing key belongs to which origin. It lasts 90 days and is renewed every 30 (IR12). The two people's keys are in an **approver list**. Clients accept a new version of it only with two kinds of signature. All the offline keys that also protect Hikyo's release keys, here called the **release recovery keys**, sign it. They have nothing to do with an org's recovery key. **A co-approver or the reserve on the version before it signs it too** (SY31). So a client that has not been upgraded to a release with a new starting list does not accept another second person on the owner's keys alone, even if the owner holds every release recovery key. SY31 says what that does not stop. W11 builds the list and its replacement drill. Hikyo's own clients refuse a hosted origin without a valid record. Browsers cannot make this check (IR14). Self-hosted instances do not use it (IR13).
- An org never moves between instances (IR15). Export and import is the way.

### 4.8 HA, backup and scaling (W3)

- At least three server nodes, one per zone, sized so any two zones carry peak load (HA3, HA6).
- Three PostgreSQL copies, self-run on CloudNativePG. A commit waits for a standby and never falls back to asynchronous (HA4, HA5, HA8).
- **Losing a zone:** service is back in 2 minutes without data loss (HA9). The target is 99.9% a month (HA2).
- **Losing the site:** restore elsewhere in the country within 4 hours, losing at most 5 minutes (HA10). Replaying the erasure ledger is part of those 4 hours (SY4). SY4 also says where. Afterwards every person signs in and enrols again, and every machine and adapter credential is replaced (HA10, BR16).
- Backups are encrypted before upload, go to a different in-country provider and are write-once (HA11, HA12). No volume snapshots (K6.4).
- A node is ready only after one evidence store read and one custody key unwrap (HA15).

### 4.9 Upgrades (W2)

- At most two releases serve one database: the declared pair (MV2, MV6). New stored state turns on only at finalize (MV1).
- The expand step runs under the migration lock while the old release serves. The **Sealed minimum release** is then raised once enough new nodes are ready to carry peak (MV4).
- Old nodes leave the load balancer before the raise (LT13). Finalize ends the pair (MV3). Abort returns to the previous release (MV5).
- A request on a node that is no longer admitted gets a retryable 503 (MV7). An outdated client gets `client_upgrade_required` with the minimum release (MV8, DU1).
- Database constraints stay as a backstop: the mode cannot change, a Sealed envelope has the right kind, and a Sealed org has no server-keyed digest (MV1).
- The first release that understands declared pairs ships by **full stop**: every node stops, then the new release starts. The audit change and the first Sealed release both come after it (section 10).
- Admission costs one database round trip and no transaction id for a read. The fence that closes a pair never stalls a request for more than 1 second and finishes within 60 (LT12). The check is a table lock ([signed-upgrade ADR](../adr/signed-upgrade-compatibility.md#maintenance-and-ha), accepted by the owner on 2026-12-24); the 60 second bound is still open.
- A rollout may cost at most 60 **error-seconds**: failed requests divided by the normal number of requests a second (LT15).
- Soak for 24 hours before finalize, and decide within 7 days. A security fix may finalize after 30 minutes (LT17).

### 4.10 Audit (W2, W5, W9)

- A write only inserts its audit rows. A leased appender per trail gives them a position and chain hash after commit, in a separate order table (AO1, AO3). An export's cutoff is a position (AO2).
- The change takes two releases: N writes both forms and switches exports to positions when it is finalized. N+1 drops the global lock (AO5, MV1). A GA instance starts at N+1 or later (LT4). SQLite uses the same model (AO9).
- The appender lags at most 1 second at p99 and alerts at 10 (AO6). It must keep up with the instance fetch cap. The test load is 50 fetches and 5 transit operations a second (SY24), which is 3,300 units a minute, because a transit operation counts as one unit against the instance cap (LT10). At 21 rows a unit that is 1,155 rows a second. If it cannot, the cap stays lower (AS, SY11).
- A hosted org may add 100,000 audit rows in any 7 days by default. Over that, each service account and member is held to their own usual rate (AS1 to AS5). Rows are never dropped or removed early (AS6). Retention stays 90 days for access and 365 for security (AS9).
- Order rows live as long as the org, so storage keeps growing after an instance has closed to new orgs. SY20 and SY22 say how that is watched, and SY22 what happens when it is full.
- Copies in the evidence store seal actor, source IP and user agent under a per-org audit key, so a shred makes them unreadable (OL6). SY29 adds the names that an org gave to things inside it, such as projects, and free text. The org's own name is not sealed (SY27).

### 4.11 Limits, load and metering (W12)

- The core stores limits per org and enforces them (L1 to L8). Rates are charged on a shared counter before the write. Storage is checked against a periodic measurement (L4). Object and storage limits never block a security action. Rate limits still apply to them, per named category (L7).
- Hosted defaults per org and minute: 120 fetch units, 120 transit, 30 publishes, 30 adapter syncs, 10 audit exports. One fetch unit covers up to 20 delivered values (LT9).
- The instance fetch cap stays at 1,000 fetch units a minute until gate 7 passes. Then it becomes the measured capacity. Orgs on default limits share at most half of it (LT10). Half of 1,000 is what two such orgs can use, because fetch and transit units both count. So SY20 keeps public signup closed until the cap is raised.
- No row that every request writes may hold its lock while waiting for a standby. Nodes reserve the instance budget in blocks (LT10).
- Writes in one org queue instead of retrying, and sustain 5 a second (LT8, SY11).
- The core reports each org's levels and activity (MB3). It never names a plan or price and never calls a billing system (MB1).
- The **hoster connection** is a machine credential that can read usage, set limits above the defaults, schedule a billing suspension with notice, and release it. It cannot suspend for abuse, cannot touch keys and cannot set a limit to zero (MB6). SY18 separates the powers that people hold.
- An org admin reaches the billing service through a one-time link (MB7). It holds no member names (MB8, MB9).

### 4.12 Lifecycle (W9, W12)

- An org has two independent states. **Access:** active or suspended (billing, abuse, legal). **Keys:** normal, cut off, shred pending or shredded. The stricter refusal wins (OL1).
- A billing suspension refuses writes only. An abuse or legal suspension also stops reads and machine fetches. No suspension refuses a security action. Its rate limit per caller still applies. Export and deletion work too, unless a legal order forbids them (OL2).
- Any admin can **cut off** the org's keys at once, after fresh reauthentication and with a presented holder key (KS2). Two admins, or one with a recovery key, undo that (KS3) or start a **shred**, final after 7 days (KS4).
- **Unpaid invoice:** reminders, then read-only on day 14. The contract ends no earlier than day 74, the cut-off comes no earlier than day 104, and the keys are destroyed no earlier than day 111 (MB11, MB12). The outside co-approver confirms before the cut-off and before the shred, and custody keys are only scheduled for destruction after the second confirmation (MB13). A provider's own delay comes on top. An invoice for time under an abuse suspension cannot start this path (SA16).
- A contract can end for three reasons only: non-payment, the customer ends it, or Hikyo closes the service or a region (MB12). Abuse is not one (SA16). A legal deletion order starts the same path without a contract end (OL8).
  - *The customer ends it.* One org admin is enough, and any other admin can stop it (owner, OC4). Stopping it after the cut-off does not switch the keys on again: that still takes two admins, or one with a recovery key (KS3).
  - *Hikyo closes the service or a region.* That ends every contract there, and never the contract of one org. It takes **at least 90 days' public notice first**, and then the same 30 days of notice and 7 days before the shred (owner, OC10). So the keys are destroyed no earlier than day 127 after the public notice. Counsel has not checked whether that notice is long enough.
  - *Whatever the reason,* the co-approver confirms before the cut-off and again before the shred (owner, OC3). Only a shred that the org starts itself, with two admins or one with a recovery key (KS4), needs nobody at Hikyo. No co-approver has accepted this task (GL68).
- **Erasure.** The live copy goes 7 days after the request. Backups normally follow 35 days later, and a second receipt says so (OL4, OL10). No fixed deadline is promised. An erasure ledger outside backups is replayed after each restore, before serving (OL11).
- GA has no per-org restore (OL5). Recovery is an instance restore.

### 4.13 Signup, contacts and the DPA (W12)

- A new org needs a verified email address, an accepted DPA, a security contact before its first publish, and a privacy contact (SA1, DP3, DP5, BR2).
- Limits: 5 signup requests an hour per IPv4 address or IPv6 /64, 5 new orgs a day per IPv4 address or /48, 3 mails to one inbox in 24 hours, and separate mail and new-org budgets (SA2 to SA4). A cap on fresh orgs bounds the loss (SA5). Disposable mail domains are refused (SA6), and `+alias` addresses are accepted. One inbox can have at most 3 free orgs on an instance (SY26). Creating an org by email also needs a **signup check** that runs in the browser and that Hikyo hosts itself (SY25). It adds a cost for an attacker and replaces none of these limits. There is no payment card.
- The hoster sees four content-free abuse signals (SA9), with a fifth once domain proof exists (SY27), and can look up which org a leaked token belongs to, from the token's stored check value (SA11). A person decides on a suspension, normally after asking and waiting 72 hours, and a second person hears an appeal (SA12 to SA15).
- Until counsel has cleared the DPA's transfer annex, customers are established in the EEA or a country with an adequacy decision (DP3, confirmed by the owner in OC19).
- The privacy contact gets 30 days' notice of a new sub-processor. Any admin or the privacy contact can object, and the customer may then leave without a fee. The change starts after day 30 anyway (SY23). An objection that is not withdrawn ends the contract on day 44 (DP6), so the org's data may be with the new company before it is gone. An org that wants to be gone first starts deleting itself by day 23, because deleting takes 7 days. An urgent replacement needs at least 72 hours, and leaves no time for that.
- The [DPA draft for counsel](../research/hosted-dpa-content.md) has had **no legal review**.

### 4.14 Incidents (W9)

- Triage within 24 hours, first notice within 24 hours of declaring, updates at least every 72 hours, final report within 30 days (BR3). On-call declares alone. The owner and co-approver close (BR4). The incident record is kept outside the instance, beside the evidence store and not inside it, because it changes over time (BR11).
- An **incident class** selects the steps of a **guided rotation** (BR8, BR10): replace holder and recovery keys, rotate environment keys, replace digest, transit and SSH keys, machine tokens, adapter credentials, then the values themselves.
- SY9 adds two classes: a stolen instance signing key, and a DNS or certificate takeover.
- Against a hostile release: stop its pods, revoke it, change the database credentials it held, then abort, finalize, redeploy, or stop and ship a recovery release (MV14). Only clean nodes compute the exposure report (MV15).
- Notices contain no links. An advisory page carries the same text (BR6).

### 4.15 Supply chain and staff access (W3)

- A hosted deploy needs two people. If an urgent security fix cannot reach the co-approver within 4 hours, the owner may deploy alone. That deploy is published with its reason and reviewed afterwards (SC1). A public log lists each deploy, and `/api/v1/meta` returns the running digest (SC2). The cluster refuses an unsigned or unlisted image (SC3). The Helm chart offers self-hosters the same rule, off by default.
- **No CDN or edge layer may serve or rewrite JavaScript** (SC2). Otherwise the logged digest would no longer cover the code in the browser.
- A new version of a dependency waits 7 days, except a security fix. A new runtime dependency needs a written reason in its pull request. The release paths have code owners, and Dependabot also covers GitHub Actions (SC5).
- Log entries are signed by both approvers and stored in Sigstore's Rekor (SC7). Only keys on the approver list count for that (SY31). Without a co-approver, deploys stop except through the emergency path. After 30 days every org is told (SC8), or at once when nobody is left who can sign a new approver list (SY31†).
- Slots are opened in one small part of the server, and a lint rule keeps other packages away from slot keys (SC4).
- The owner alone has production access (R3). Changing the root key or a key service policy at the key service also needs the co-approver. Rebuilding the root key or the backup key from its escrow does not (SY19). A production shell is granted per use, logged to an append-only place and shown in the production access feed (R8, BD14). Every other way into production, such as a database console or the hosting company's console, either goes through the same broker or is listed publicly as not recorded.
- Customers cannot pin, delay or veto a release (R9). A self-hosted org without a TEE is told that its administrator can read values (R7).

### 4.16 Observability (W9)

- Logs, traces and alerts carry ids and fixed codes, never names or values (O1 to O6). A lint rule and a planted-name scan check it (O11). An error response carries a request id (O7). Metrics go to a store at the production provider, in the region's country (O10, HA14).

### 4.17 Daily use of a Sealed org (W7)

- A refusal carries a `reason` after org authorization (DU1). The states a person sees are ordered in the **protection status** (DU4).
- **Schemas.** A publish no longer needs every environment's key at once. Each environment adopts the new schema the next time one of its key holders presents a key there, and shows **schema pending** until then (DU5, DU17, DU24, DU25).
- Service account tokens and federation bindings last at most 90 days (DU6, DU23). An org can limit the networks they work from ([allowed networks](../adr/machine-identities.md#amendment-allowed-networks)). That list ships on its own, outside W7, and applies to every org.
- A client corrects its clock and retries once (DU7), and backs off for 60 seconds during an outage (DU11).
- New commands: `member-key register`, `unlock`, `lock`, `agent`, `device add`, `device approve`, `guided-rotation`, `definitions adopt --env`, `status` and `mcp` (DU30).

### 4.18 Import and leaving (W13)

- `hikyo import --from hikyo` copies projects, environments, definitions, parameters, protected settings and current values between any two instances (IM1, IM2). One person runs it with two stored contexts.
- No credential, member, grant, personal value, old revision or audit trail moves (IM6 to IM8). A report lists everything left behind.
- Because of DU5, each imported environment also needs its adoption step (SY11).
- `values export` is an offline copy with parameters filled in. It is not a full backup.

### 4.19 Unattended access (W14)

- This is ADR decision 11: adapter sync and workload identity. An environment that enables it gets an **instance slot**, which the server can open alone for the listed consumers. It is in GA, after the rest (SY15).
- Consumers, destinations and issuer bindings are in the signed org policy (SY2).
- Such an environment loses the at-rest promise against someone who has the datastore, the root key and use of a custody key.

### 4.20 Company and law (W15)

- A Dutch BV offers the service (CR1). It registers for CRA incident reporting, names a deputy and keeps a runbook (CR3). Reporting duties start at first external availability, so at M2.
- Security fixes are free and separable, each minor release has an end date, and support lasts 5 years (CR5, CR6). Release artefacts are kept for 10 years.
- The risk assessment and the Annex I and II mapping are published before GA. The EU declaration of conformity and CE mark come with the first version placed on the market or substantially modified on or after 2027-12-11, or at GA if that is later (CR8).
- Audit reports go to every customer. Every customer may audit without paying for Hikyo's cooperation. Only the extra DORA terms are paid (CR4 as read by DP10).

## 5. What each milestone needs

| Milestone | Needs | Why |
| --- | --- | --- |
| **M1** Amendments locked | The governance change ([pull request 2057][p2057]) merged, the set reviewed together, the 14-day notice closed, objections answered. The governance change merges by a deviation recorded in its own record (G18) | G2, G6, G10. Code that departs from a locked ADR must not reach a release before the ADR changes |
| **M2** First outside org | W0 to W12 without the billing service, W15, the drills of W16, and the M2 rows of the [gate list](./hosted-ga-gates.md) | Backup, custody, evidence and legal duties start with the first real data, paid or not |
| **M3** First paying customer | The M3 rows of the gate list, which include ADR gates 1 to 9, 11 and 12, the load test, and the billing service | The hosted-service ADR sets the twelve gates |
| **M4** General availability | Import (W13), unattended access (W14, ADR gate 10), allowed networks per service account (GL179), fair adapter sync between orgs (GL180), the M4 rows of the gate list, and the region question in section 9 settled | The map's destination includes them |

## 6. Synthesis decisions

These settle points the tickets left open or in conflict. All are **decided under delegation, awaiting owner confirmation**, except what the owner confirmed in SY1, SY2, SY6 and SY13, and decided in SY17 (the attack review and the beta), SY18 (that two people confirm), SY19, SY22 to SY31 and SY32 (that the test comes before the first outside org).

**SY1. Raw bearer service-account tokens stay refused in a Sealed org (R5).** Accepted by the owner on 2026-12-22 (OC11). The refusal is `envelope_required`. The owner asked for a recheck because the unsealer is gone. The refusal does not depend on it: sending the token only inside the sealed envelope stops anyone who logs requests after TLS ends, without any code change. MV8, DU6 and gate 11 also rely on it.
Cost: any client that cannot seal stops working with Sealed orgs. MCP clients need the local `hikyo mcp` server, which seals for them. Session credentials, SCIM credentials and the hoster connection's credential stay ordinary headers, because identity providers cannot seal and none of these opens a value. Federated tokens are settled in the protocol specification before W14.

**SY2. The signed org policy stays (R6), as an allowlist.** Accepted by the owner on 2026-12-22 (OC12), and so is the required fingerprint check (OC9). It holds: the roster of keys that may be key holders (public encryption and signing keys), the protection mode, accepted sign-in methods and provider pins (SS1, SS12, SS23), and later the unattended consumers, destinations and issuer bindings.

- It can only allow. Removing a person needs no signature. The effective key holders are the roster **and** the signed key holder list (BD8) together.
- Which environment a key holder opens stays in the environment record, so creating an environment needs no admin.
- Version 1 lists the creator's key. The recovery key made at org creation signs it, and its hash is in the genesis entry. Every later version is signed by one org admin whose own key is on the roster. A recovery key can sign again when no such admin is **able to sign**, which covers an admin who still exists but cannot sign in (SS26).
- Before an admin can sign a newcomer's key, the client shows its fingerprint and asks them to confirm that they compared it. MK3 left the comparison optional, and OC9 changes that. H19 needs it.
- A member who replaces their own key signs the change with the old key (MK4). Coming back after losing a key needs an admin's signature.
- The server enforces it, and the org checkpoint commits to it.

Reason: BD8 rows are signed by the server. A roster signed by an admin's own key survives theft of the server's signing key, can be checked by the tamper detector and by customers, and is what the post-GA unsealer needs. It stops someone who can only write to the database. It does not stop a hostile release or a production operator. Until an admin has signed a newcomer's key, only the fingerprint comparison (MK3) protects against a swapped key. The exact format belongs to the protocol specification.

**SY3. The setting that shows or hides values in the web app stays (R4).** The org chooses at signup. A change is written to the trail and sent to every admin. Reason: the key origin (SC6) protects keys, not a value already on the page. "Hidden" no longer means an unsealer verified it, and no claim depends on it.

**SY4. A lost site is restored at a second site in the same country, named in advance.** Another hosting company is preferred. The production company's own second site is allowed. Whoever runs it is on the region's list of companies that can see values and meets RG5. It is never the backup provider. Reason: HA12 promises that the backup provider holds only ciphertext, which would become false if the restore ran there. The instance's DNS and certificates must work there (IR16). The replay of the erasure ledger counts **within** HA10's 4 hours, although the lifecycle ticket noted that it adds time. A customer waits for the end of it either way.

**SY5. The org's region holds its security and privacy contacts.** They are in the instance, with a copy next to the tamper detector so that notices can go out when the instance is down. The central billing service never holds them. Any mail to an org's admins or contacts is sent by the instance. Reason: BR2 and OL17 said "the control plane", but MB9 forbids the billing service from holding them. An org without a billing contact falls back to its org admins. The deletion receipts go to the security contacts, which OL17 keeps until the last receipt is sent, because the admins are gone by then.

**SY6. Hikyo's own signatures are hybrid too.** Accepted by the owner on 2026-12-22 (OC13): the signatures are hybrid. The rest of this point is under delegation. The restore epoch, the instance record, the approver list (the protocol draft signs that one with the release recovery keys instead, SP11, and SY30 says when this text follows; the signature of a co-approver or the reserve that SY31 adds is of this kind), the instance signing key and each node's store-signing key (RB8) use `ed25519+mldsa65` (CH2). Rows and checkpoints that the server signs for itself (BD8) may stay symmetric, because only the server checks them. The protocol specification decides that. A key holder's signing key is derived from the same seed as the encryption key, with separate derivation labels (CH3). Whether Rekor accepts an ML-DSA signature is **not verified**. If it does not, the log stores a digest with the Ed25519 half, and the full signature sits beside the record.

**SY7. The end-of-contract path works on any instance that uses custody keys.** This **changes OL15**, an owner decision, for those self-hosters: OL15 left self-hosted deletion as it is, with a cascade as a separate follow-up. MB2 requires that a self-hoster can do everything the hoster can. MB2 is the later decision, and without custody keys there is nothing to shred, so a self-hoster without them sees no change. On this path only, MB13's timing replaces KS4's: destruction is requested after the second confirmation. MB12's three causes stand. An objection to a sub-processor counts as the customer ending the contract (DP6). A legal deletion order starts the same path (OL8).

**SY8. Location rules, clarified.** Mail may leave the region country, through EEA companies only, as an exception to RG4 (DP7). Metrics are stored at the production provider in the region's country, so there is no separate metrics company (O10 and HA14 agree). The billing service is central, in the EEA, and holds only billing data (RG4, MB8, MB9). The payment company is not a DPA sub-processor, because it never handles customer content. RG1's "sees only the region" is read as "picks only the region", since the address shows the instance. Whether the records kept after deletion fit GDPR Art. 28(3)(g) is for counsel.

**SY9. Two incident classes are added to BR8, and an emergency step to MV9.**

| Class | What was exposed | Steps of the guided rotation |
| --- | --- | --- |
| Instance signing key stolen | Holder keys, enveloped tokens and responses of any client that was sent to an impostor. An impostor also needs DNS or network control | Hikyo issues a new key and a record with a higher sequence. Orgs seen on the false endpoint, or all orgs if that is unknown, follow steps 1 to 6. CI without a minimum sequence may accept the old record until it expires, at most 90 days |
| DNS or certificate takeover | From browsers: sessions, and values and holder keys typed or opened. From every other client, by relaying to the real instance: session credentials, SCIM credentials, the hoster connection's credential, raw bearer tokens of Standard orgs (self-hosted only), and the values in responses (IR11). Enveloped keys and tokens of Hikyo's own clients stay protected | End all sessions, CLI and desktop included. Members who used a browser in the window replace their keys (step 1), and the environments they opened follow step 2. Every token sent as a raw bearer is replaced (step 4), and Hikyo replaces the hoster connection's credential and checks what it was used for. Every value read by **any** client in the window is replaced (step 6) |

MV9 retires an envelope version after two releases and 90 days. If a version is broken, it is retired at once and old clients get `client_upgrade_required`. That is an exception to MV9. BR9's first action is replaced by MV14.

**SY10. Changing instance creates a new org and a new billing customer.** IR15 rules out moves. A person at Hikyo carries over the terms and does not charge twice while both orgs exist. Prepaid money returned after an objection (DP6) is recorded as a **refund**, a kind of its own. MB14's list of what settles is closed, so a refund triggers no release. A release lifts only a suspension that was set for an overdue invoice. It never lifts the read-only state that OL3 requires during a contract-end notice.

**SY11. Order and load, combined.**

- **Org names.** IR7 (org names not unique) ships together with the stop page and the refused names (SY27), before signup opens on a hosted instance. Two orgs with one name cannot be split afterwards.
- The first pair-aware release comes before the audit change, because the audit change uses a feature that turns on at finalize (MV1).
- The hoster connection (MB6) replaces L9's service account.
- Old nodes leave the load balancer before the Sealed minimum is raised (LT13), not after it (MV7).
- Writes in one org queue before they take a snapshot (LT8). This refines RB2, which lets them conflict and retry. The mechanism is an implementation choice, to be measured behind the database's connection pooler.
- Large publishes validate and encrypt **before** the transaction opens, then recheck what they read. Reason: a long write transaction in one org delays the audit order of every org (AO1, LT18).
- A schema change through import needs DU5's adoption step per environment.
- `ClientUpgradeRequired` is a `reason`, not a new error code (DU1 over MV8 and MV9).
- Gate 7's load mix also includes the audit phase of junk orgs (AS). The mix with an import in it is a gate of its own at M4, because gate 7 must pass before M3 and W13 comes later.
- The audit appender must keep up with the instance fetch cap at 21 rows per fetch unit, or the cap stays lower.

**SY12. Audit storage, the three points left open.** Rows of an org suspended for abuse are **not** removed early: AS6 has no exception, and those rows are the evidence for an appeal. The instance trail has no org allowance, so the ops spec owns limits per caller and source for it. Repeated security actions raise a signal and keep their per-caller rate limit, with no hard stop at GA, because a hard stop would let an attacker block an emergency cut-off. The hoster's rule that on-call must have at least 5 days counts these exempt rows too. The ticket's own worst case has the largest rows, and leaves exactly 5 days with 500 junk orgs (orgs made only to flood). Add the exempt rows of publishing at the rate limit, about 302,000 a week per org, and the cap on fresh orgs has to drop to about 300 to keep 5 days. That changes SA5's starting value of 500. Both numbers are estimates. Halving the load (SY24) does not halve this cap: it follows from the storage an instance may use and from what one org may write, not from the number of fetches. AS11 (collapsing order rows after 365 days) is **not part of this amendment set**. It stays a proposal for the owner, and needs its own amendment if accepted.

**SY13. Writing while cut off.** Accepted by the owner on 2026-12-22 (OC14). The org key cannot be opened then, so audit copies are sealed to a hybrid public key whose private half the custody keys wrap (OL6). How the server signs state changes in that state (BD8) is settled in the protocol specification.

**SY14. SC10 wins over KC12.** KC12 rejected confirming every request on the key origin. The later SC10 addendum requires a limit on what the web app may ask. The prototype proposes a middle way: unlock per environment, silent reads inside it, and a passkey confirmation for any other read and for every write. That satisfies SC10 without a prompt per page. It still needs the owner's test and acceptance.

**SY15. Milestones.** The ADR allows a launch without unattended access. The map's destination includes it. Both hold when the first launch (M2, M3) and general availability (M4) are separate.

**SY16. SCIM `DELETE` and manually given access.** An account that exists only through the org's provider cannot sign in after `DELETE`, so the account and all its grants go, with the usual alert and the lockout rule for the last admin (SS20, SS4, SS26). An account that also has an instance login stays, without access in that org except for what [scim-provisioning.md](../adr/scim-provisioning.md) § 5.3 keeps (owner, 2026-12-31, [#1831](https://github.com/Hikyo-Org/Hikyo/issues/1831)). Accounts removed under SS27 follow the same lockout rule: the last admin is kept.

**SY17. The external review has two parts. The first comes before the Sealed code, and a free beta may open before the second is finished.**

Accepted by the owner on 2026-12-23, as recommended, with a condition (OC2): the outside cryptographers approve the protocol design before any Sealed code is written. A free beta may then open before the rest of the review is finished, with a public statement that it is not finished. **That statement tells people not to store real production secrets in the beta.** That is the owner's condition. Paying customers wait until the review is finished. The rest of this point is under delegation, except the attack review.

- *Part 1, the protocol specification.* The ADR says that this specification, "reviewed under gate 9, must fix the exact construction before implementation". So W1 is finished only when outside cryptographers have reviewed it, and every finding that changes the construction is fixed. Packages that need W1 start their Sealed code after that. No proposal in this set changes that sentence. Accepted by the owner on 2026-12-22: part 1 includes an **attack review**, in which the reviewers try to break the constructions ([#2077](https://github.com/Hikyo-Org/Hikyo/issues/2077)). **That review has not been done**, by anyone.
- *Part 2, the rest of gate 9:* the review of decisions 3 to 5, 11 and 12, every finding resolved, and the full report published. The ADR blocks paying customers on it, not a free beta. Until gate 9 passes, the signup page, the DPA and the honest statement all say that the review is not finished, and that nobody should store real production secrets in the beta (H42, GL70). Nothing in the product can enforce that, because Hikyo cannot see what a secret is for. So a beta org gets the same protection and the same duties as any other.

The alternatives are to amend the ADR so that code may start before part 1, or to move all of gate 9 to M2. The first needs its own proposal and classification.

**SY18. The powers over an org are split, so that "two people" holds.** The metering ticket gave one capability, `org-accounts`, to billing work, contract ends and abuse work together. An instance administrator could then create the second person who confirms a shred.

- Abuse suspension gets its own capability, `org-abuse`. Neither the hoster connection nor the co-approver holds it.
- That two people confirm is accepted by the owner (OC3, 2026-12-23). How they sign is under delegation. The two confirmations of MB13 must be signed with the co-approver's key from the approver list. The instance configuration names that list, and the server accepts a new version of it by the rule of SY31. A self-hoster names a key of their own.
- What remains: someone with production access can change the server or its configuration. H30 says so. That includes the list that this check uses.
- Paying in time wins only if the release arrives before the destruction request. A release may take 15 minutes (MB15), so the request goes out at least 15 minutes after the second confirmation. A payment that the payment provider has recorded before that confirmation then arrives in time. A bank transfer still under way may not. The co-approver looks the invoice up first (MB13).

**SY19. The owner alone can rebuild the root key, until a third party takes over a share (OC8).**

The owner decided on 2026-12-22: the owner keeps the third share, because Hikyo is only starting. If Hikyo grows, a notary keeps it. That is prepared now, and has no fixed moment. Accepted by the owner on the same day: the backup key is split in the same way for now (OC8b, CQ2), and someone the owner trusts, other than the co-approver, must be able to reach one of the owner's pieces of each key. Also accepted by the owner on 2026-12-22 (OC8c): this stays, that person has no close ties to the co-approver, and H48 tells customers what the two of them could do together. The rest of this point is under delegation.

- *Who holds what.* K8's escrow has three shares, and any two rebuild the root key. The owner holds the first and the third, in two separate offline places. The co-approver holds the second.
- *What follows.* **The owner alone can rebuild the root key.** That needs neither the co-approver nor the key service, and no log that anyone else sees would show it. K8's rule that the root key is rotated after any escrow use then rests on the owner's word.
- *The backup key (HA12)* is still "held like the root key", but **not together with it**: another key at the key service, under another account and access policy, with escrow shares of its own. Those are divided in the same way, so **the owner alone can rebuild the backup key too**. No place may hold two shares of one key. The owner also keeps the shares of the two keys apart, so the owner needs four separate places. The co-approver has one share of each, which open nothing on their own, and may keep them together. The threat model requires the two keys to fail separately. This does that for a stolen account or one leaked place. It does not do that for the owner, who can reach all four, for the co-approver together with the person the owner trusts, or for the provider, which holds both keys. Another provider for the backup key would solve the last, at the cost of one more company to contract.
- *What the rebuilt keys open.* The backup key opens a backup, with the metadata of every org in it (H22). The root key, with a copy of the database, opens the system org and what is under root custody: the master key, the instance signing key and the nodes' store-signing keys. It does not open Sealed values (H1). For unattended environments and destination credentials it is one of two things needed. The other is use of a custody key (H2, H24). Production access already lets the owner reach these keys in a running server (H15). The difference is that a production shell session is logged and shown to customers, and a rebuild is not.
- *What still needs two people.* Changing the root key, its policy or a custody key policy at the key service (R3), deploys (SC1), a restore (RB7), moving the evidence store (RB8), DNS, registrar, certificates and front page (IR3), the instance record (IR12), both steps of an end of contract (MB13), and closing an incident (BR4). The deploys, the instance record and the end of a contract rest on the approver list, and no change to that list counts without the signature of a co-approver or the reserve, except through a client release with a new starting list or a change to the server's configuration (SY31). None of this protects the root key against the owner.
- *If the owner cannot act.* Someone the owner trusts must be able to reach one of the owner's shares of the root key and one of the backup key. **That person is not chosen yet**, and no public text names them. They have no close ties to the co-approver, so they hold no task of the co-approver and do not work for a firm that does. Nor are they the reserve of SY31, who comes from outside the owner's circle. They can never reach two shares of one key (GL172).
  - With the co-approver's shares, the two of them can rebuild both keys without the owner. That is the purpose, and it is also a new risk: without this, no two people could do it behind the owner's back. H48 says it.
  - **It rebuilds the keys and nothing more.** That person has no production access, no account at a provider and no key of the owner. A restore still needs the owner's own signature (RB7), so if the owner cannot act, no restore can finish.
  - Nodes start through the key service, so all of this matters only when the key service has lost a key or refuses it.

*The handover, prepared now.* It has **no date and no fixed trigger**. The owner judges when Hikyo has grown enough, and the first paying customers are served before it. The honest statement says so (H48). A yearly reminder asks the owner to look at it again. The ceremony is:

1. A notary or a bank agrees to keep one share of each key. It releases a share only with the signed consent of **both** the owner and the co-approver. The contract says what proof replaces a signature if one of the two can no longer sign. The third party knows both people itself, and does not rely on Hikyo's approver list for that.
2. The owner and the co-approver make a new root key, a new master key and a new backup key, and replace **every** other key under root custody: the instance signing key, the nodes' store-signing keys and the keys behind the instance slots. They do it on one offline computer that both watch from start to end, and that is wiped afterwards. The runbook says how the new keys get from there to the key service and the servers. The two keys with an escrow get three new shares each: owner, co-approver, third party. Moving the old third share is not enough, because nobody can prove that no copy of it exists.
3. Each new key is rebuilt from two shares as a test, on that same computer, before it is used.
4. The old keys are still needed for backups that have not expired, so they are split again in the same way. The old shares are destroyed while the co-approver watches, and both sign a record.
5. When the last backup made under the old keys has expired, normally 35 days later, H48 gives way to H48-later. Every org is told.

*What the handover does not do.* It ends what the owner can do with the **escrow** alone. The owner still has production access, and can read keys from a running server (H15). An org key that was copied before the handover keeps working until that org's key is replaced. H48-later says both. After the handover the owner holds one share of each key. The runbook decides whether the person the owner trusts can still reach it (GL164). If they can, they and the co-approver can rebuild the keys without the owner and the notary, and H48-later keeps the sentence that says so.

**SY20. Room to grow.**

- *The half for default limits (LT10).* At the test load of SY24 that half is 1,650 units a minute, exactly the reference peak, with nothing to spare. An instance therefore also closes to new orgs on default limits when their measured peak passes 80% of that half. The load test has a phase with the cap switched on.
- *Before gate 7* the cap is 1,000, so the half is 500. An org at its full default limit uses 240 units, 120 for fetches and 120 for transit, so two of them nearly fill it. An invited beta fits only while its orgs use far less than their limits. **Public signup waits until gate 7 has passed and the cap is raised.**
- *Order rows.* They are kept for the life of the org and grow by an estimated 0.3 to 0.45 TB a year on the ticket's example instance at half its size (SY24). Closed at half of its 1.1 TB limit, that instance passes the limit about 15 to 22 months later, without a single new org, and orgs cannot move away (IR15). The instance forecasts this growth and alerts 6 months ahead. The levels of SY22 come on top. The ways out are a larger tested restore limit, cheaper storage (AS10), or AS11.

**SY21. One honest statement, many pull requests.** G2 says that a weakening amendment updates the honest statement in the same change. G10 says one pull request per ADR. The statement lives in one ADR, so both cannot hold literally. Here "the same change" is read as the set: the hosted-service pull request replaces the whole statement, every other weakening pull request names the H numbers it depends on, and none locks before all do.

**SY22. The owner is told how full an instance is (OC5).** The owner decided on 2026-12-22: AS6 stands, so audit rows are never pruned early, on the condition that the owner is told at 50%, 75%, 85%, 90%, 95% and 100% full, with frequent reminders from 90%. The rest is under delegation.

- *Percent of what.* Of the proven limit that LT11 compares with, for each of its measures: fetch units, audit rows, database size, connections in use, and calls to each key service. Each measure alerts on its own. The declared storage limit has to be below the size of the volume, so that 100% comes before the disk is full.
- *To whom.* To the owner in person, beside on-call. The message names the instance, the measure and the level, and no org.
- *Reminders until the measure drops:* daily from 90%, every 4 hours from 95%, and every hour at 100%. Acknowledging a message records that it was seen. It stops neither the reminders nor the next level. Fetch units and audit rows are measured as the highest hour of the last 7 days. For those two, reminders stop once no hour of the last 24 reached the level.
- *What stays.* The 35% alert (build the next instance), closing to new orgs at 50%, and the six-month forecast. An org's own messages about its allowance (AS4) are something else.
- *How it survives.* The alerts are computed from metrics outside the database and sent by a path that does not use the instance, so a full disk cannot silence them.
- **What happens at 100%.** Nothing is pruned, and nothing works without its audit row. The effect depends on the measure:

| Measure at its limit | Effect |
| --- | --- |
| Storage, at the proven limit | The instance keeps working, but a restore within 4 hours (HA10) is no longer proven |
| Storage, with the volume really full | No audit row can be written, so **every audited operation fails**: fetches, writes, sign-ins and security actions, a cut-off included. The database itself may stop. Only more storage ends it |
| Fetch units | Requests above the instance cap get `429` |
| Audit rows | The appender falls behind. When its count is more than 5 minutes old, every org with an allowance is held to its callers' usual rate (AS2) |
| Connections | Requests wait, or get a retryable `503` |
| Calls to a key service | Unwraps are refused, and the other key service has to carry them. An org whose key is not cached may be refused |

**SY23. An objection to a new sub-processor lets the customer leave. It does not hold the change (OC16).** The owner decided on 2026-12-22: a customer may object and leave, and someone who does not want the service as it is offered can host Hikyo themselves. This replaces the part of DP6 that held a change for the whole instance until day 81 or later. The rest is under delegation, and **the whole point is for counsel** (GDPR Article 28(2), section 10 of the [DPA draft](../research/hosted-dpa-content.md)).

- *Day 0:* notice to the privacy contact, and to every admin in the product (DP5). *Until the end of day 30:* any admin can object in the product, and the privacy contact by mail. *After day 30:* the change may start, whether or not anyone objected.
- An objection gives the right to leave without a fee, and prepaid money back (SY10). Hikyo and the customer can talk until day 44. Any admin can withdraw the objection. One sent by mail lapses unless an admin confirms it by day 44. Otherwise the contract ends on day 44, the keys are cut off on day 74 at the earliest, and destroyed on day 81 at the earliest (DP6, MB13).
- **So the data of a customer who objects can be with the new company from day 31, until it is destroyed.** The notice says that.
- The way to be gone in time is for the org to delete itself. That takes 7 days (KS4), so **day 23 is the last day to start**. The notice gives the date. It needs two admins, or one admin with a recovery key. An org without either can only end its contract, which takes at least 37 days, so it cannot be gone in time.
- Records kept after deletion (H37) can still move. Older backups stay with the old company until they expire, and are not copied to the new one.
- An org created while a change is pending sees that change before it accepts the DPA, and accepts the new list with it. It has no separate right to object to that change.
- The urgent path keeps its 72 hours (DP6). It is still needed, because a listed company can fail without waiting 30 days. It leaves no time to be gone first, and its notice says so.

**SY24. Half the size, half the load test (OC36).** The owner decided on 2026-12-22: half the size and half the load test. The rest is calculated from the ticket's own formulas, under delegation.

| Item | Was | Is now |
| --- | --- | --- |
| Reference instance (LT2) | 1,000 orgs, 10,000 workloads | 500 orgs, 5,000 workloads |
| Reference peak | 50 fetches/s | 25 fetches/s |
| Test load, at double (LT1) | 100 fetches/s from 2,000 orgs | 50 fetches/s from 1,000 orgs |
| Mix at the test load (LT3), a second | 148 operations, 120 commits, 525 audit rows | 74 operations, 60 commits, 262 audit rows |
| Test load in units, with transit | 6,600 a minute | 3,300 a minute |
| Half for orgs on default limits (LT10) | 3,300 | 1,650 |
| New orgs stop at 80% of that half (SY20) | 2,640 | 1,320 |
| Audit appender at the cap | 2,310 rows/s | 1,155 rows/s |
| Junk orgs that fill the cap, and the number in the test | 55, tested with 60 | 28, tested with 30 |
| Failed requests in 60 error-seconds (LT15) | about 8,900 | about 4,400 |
| Fetches in the 60-minute run across orgs, and the failure rate it can rule out (LT6) | 360,000, 0.00083% | 180,000, 0.0017% |
| 90 days of audit (LT19) | 759 million rows, 1.0 to 1.2 TB | 380 million rows, 0.5 to 0.6 TB |
| Key service worst case (LT20) | 200 unwraps/s per provider | 100 unwraps/s per provider |
| Data loaded before the test (LT21) | 2,000 orgs, 20,000 workloads, 1.5 billion rows | 1,000 orgs, 10,000 workloads, 760 million rows |

The mix at the test load, per second:

| Operation | Operations | Commits | Audit rows |
| --- | --- | --- | --- |
| Unchanged fetch | 40 | 40 | 40 |
| Full fetch | 10 | 10 | 210 |
| Reads by people and the API (1 in 15 reveals a value) | 15 | 1 | 2 |
| Transit | 5 | 5 | 5 |
| Staged writes | 2.5 | 2.5 | 2.5 |
| Publishes | 0.25 | 0.25 | 0.5 |
| Sign-ins | 0.5 | 0.5 | 1 |
| Adapter syncs | 0.5 | 0.5 | 1 |

*What does not halve,* because it does not follow from the number of orgs:

- What one org may do: the default limits (LT9), 5 writes a second (LT8), and 100,000 audit rows in 7 days (AS3). One org at its limit now makes about 16% of the audit rows at the test load, instead of 8%.
- Latency and error targets (LT5, LT6), the 60-minute runs, 60 error-seconds, and the 24-hour soak.
- The restore targets, and the 1.1 TB example limit, which follows from restore speed. The levels of 35% and 50% stay as well.
- The cap of 1,000 units a minute before gate 7, the signup limits of SA2 to SA4, and SY12's cap of about 300 fresh orgs.
- Three zones, three nodes and three database copies.
- The change to the audit order (AO5) and the rule against one shared counter (LT4, LT10). At half the load the old audit lock would no longer be full, and one counter could keep up. Both stay, because they leave room for growth and for slower commits, and because the audit chains need the new order anyway.

*What it means.* An instance is full at about 500 orgs and warns at about 350, so the next one is needed twice as early, and no org moves between instances (IR15). The test itself costs less, but not half, because the infrastructure is the same.

**SY25. A signup check for new orgs by email (OC50).** The owner decided on 2026-12-22: signup gets a captcha. This replaces "no captcha or proof of work" in the signup resolution. Accepted by the owner on the same day: it is the **invisible** check described here, and not a visible puzzle. The rest is under delegation.

- *What it is.* A **proof of work**: the browser solves a small calculation, and the visitor solves no puzzle.
- *Where.* On the instance's own signup page, when someone creates an org with an email address. It is checked before a mail is sent and before the mail budget is charged (SA3). Federated signup, an org's own signup page and signing in do not have it.
- *With what.* [ALTCHA](https://github.com/altcha-org/altcha) (MIT), run by Hikyo itself, with the `PBKDF2/SHA-256` calculation. Hikyo uses its `external` browser build and its Go library [`altcha-lib-go`](https://github.com/altcha-org/altcha-lib-go), version 2.5.0 or later, because the library's own `go.mod` retracts v2.0.0 to v2.3.0. The Go library needs only `golang.org/x/crypto`, which Hikyo already uses. It is a new runtime dependency, so its pull request gives the reason in writing and the version waits 7 days (SC5).
- *Why it fits.* IR3 allows no third-party script, and SA6 sends no signup data outside. The files come from the instance's own origin. The build with separate files needs no change to the content security policy and no WebAssembly. The Argon2 and scrypt variants need `'wasm-unsafe-eval'`, so they are not used. The cost of that choice is that PBKDF2 is easier to speed up with a graphics card.
- *What stays off.* ALTCHA's collection of pointer and typing behaviour, its image and audio code, its hosted service (Sentinel), and its link to its own site.
- *What the server does.* It signs each challenge, lets it expire, and accepts it once. Used challenges are remembered until they expire, on all nodes, because the library does not do that. The key that signs challenges has a purpose of its own (proposal 3). A refusal does not depend on the address, so it reveals nothing.
- *Accessibility.* There is no puzzle, so nothing has to be seen, heard or remembered (WCAG 2.2, 1.1.1 and 3.3.8). It works with the keyboard, tells a screen reader its state, and renews an expired challenge without losing what was typed. ALTCHA says that it meets WCAG 2.2 AA. That is the maker's claim, and Hikyo tests it by hand (GL104). Whether the European Accessibility Act applies is for counsel.
- *A general setting.* It is off by default, so a self-hoster sees no change. Hosted instances turn it on. The difficulty is a setting too, and its starting value comes from a measurement on a slow phone.
- **What it does not stop.** Someone with many machines or a graphics card, a person who is paid to sign up, federated signup, and someone with their own mail domain. The gain is modest: SA3 already allows only 10 new orgs an hour by email, and solving 10 challenges costs an attacker almost nothing. SA2 to SA5 stay the real limits.

*Compared on 2026-12-22, from each project's own source:*

| Candidate | Licence | Result |
| --- | --- | --- |
| [ALTCHA](https://github.com/altcha-org/altcha), widget 3.9.1, Go library 2.5.0 | MIT | **Chosen.** Maintained, but mostly by one person. The code is small enough to replace |
| [Cap](https://github.com/tiagozip/cap) | Apache-2.0 | Runner-up. Active, also mostly one person. Needs `'wasm-unsafe-eval'` and `blob:` workers in the content security policy, and a JavaScript server beside Hikyo's Go server |
| [Private Captcha](https://github.com/PrivateCaptcha/PrivateCaptcha) | PolyForm Noncommercial | Not open source, and a paid service may not use it |
| [mCaptcha](https://github.com/mCaptcha/mCaptcha) | AGPL-3.0 | A separate Rust server. Last release in March 2024 |
| [Anubis](https://github.com/TecharoHQ/anubis) | MIT | A proxy in front of a whole site, not a check on one form |
| [go-captcha](https://github.com/wenlng/go-captcha), [dchest/captcha](https://github.com/dchest/captcha) | Apache-2.0, MIT | Visual puzzles, or image and audio codes. A barrier for people with a disability |

**SY26. At most 3 free orgs per inbox (OC51).** The owner decided on 2026-12-22: throwaway mail domains are refused, `+alias` addresses are accepted, and one inbox can have at most 3 free orgs. The first part confirms SA6. The rest is under delegation.

- *Which inbox.* Counted as in SA4: lower case, without the `+tag`, and without dots for Gmail. The account keeps the address as typed.
- *What counts.* Orgs that **exist**, a suspended or cut-off org included, by the inbox whose verified address created them. Deleting an org gives its place back once it is gone. Counting every org ever made would need a record of people who have left.
- *What "free" means.* The core knows no plans (MB1), so an org counts while its limits are the defaults for new orgs. An org with raised limits does not count.
- *Federated signup* counts too, by the verified address in the assertion, and so does a signed-in person who creates another org.
- *When, and what it says.* The check runs when the org is created, after the address is verified. Only someone who has proven the inbox sees the refusal: "This inbox already has 3 free orgs on this instance." The first signup request gets the same answer for everyone (SA4), so nobody learns anything about another person's inbox. Two requests at the same moment cannot pass the cap together.
- *What is stored.* A keyed digest of the inbox, with the org, and not the address. It goes when the org goes.
- *A setting.* A hoster can raise it, for the instance or for one inbox. It is unlimited by default, so a self-hoster sees no change. It never suspends or deletes an org that already exists.
- **What it does not stop.** Someone with their own mail domain, or with many inboxes. It also counts per instance, because instances share nothing (IR5), so the same inbox can have 3 more on another one. A shared address such as `info@` gets 3 for the whole company.

**SY27. Org names, and orgs that look alike (OC7).** The owner decided on 2026-12-22, after an [investigation](../research/hosted-org-identity.md). The questions and answers are in [Grilling: org identity and lookalike names](https://github.com/Hikyo-Org/Hikyo/issues/2136). This confirms IR7 and adds to SA7.

*What the owner decided:*

- Org names are not unique. A signup must not reveal that a company is a customer.
- Someone who is about to join an org that resembles one they already belong to gets a **stop page**, and can pass it.
- There is no stop page only when the new org's creator is, at that moment, an admin of every org of that person's that it resembles.
- An org without a proven domain may invite people. The invitation leads with the inviter's address.
- An address from Google or another single sign-on provider counts as verified when that provider is configured for it, following best practice. An org's admin can always invite by email, also when they sign in only through their org's own provider.
- A hosted instance openly refuses names that contain "hikyo", and the bare names "support", "security", "billing" and "admin". There is no list of well-known brands at first.
- Also accepted by the owner on 2026-12-22 (OC7a), **after a rename:** when a member's org gets a name that resembles another org of theirs, the server refuses that person until they confirm. CI and service accounts keep working. The emergency cut-off, revoking access and leaving always work. Neither org is told.
- Also accepted by the owner on 2026-12-22 (OC7a), **for the exception:** on joining, the last person to rename the org must qualify as well as its creator.
- The outside co-approver may see an org's name. The names of projects and contacts stay hidden from them (SY29).
- All of this ships before public signup opens. **Domain proof comes later:** an org proves a domain through DNS. Two orgs may prove the same one. The first one's admins are told, and an objection suspends the newer proof. A proven org may let Hikyo tell people on its mail domain that another org is not theirs, which is off until it switches that on. On-call gets a private signal when an org without a proven domain invites people under the name of a proven one.

*The rest is under delegation:*

- *A taken name shows nowhere.* Creating **and renaming** an org give the same answer, in the same time, whether or not another org has the name. That holds on every path: signup by email, federated signup, the admin screens, the API and the CLI. The unique constraint in the database goes.
- *Where Hikyo compares.* On the server, when a person opens an invitation and again when they accept it, and before they link an existing account at an org's own sign-in (SS6). Also for a member whose org was renamed, or who was added without accepting. Passing the page is remembered per person, for that pair of orgs and their names. A new match, or a new name, asks again. It is forgotten when the person leaves either org.
- *The server enforces it, not the screen.* Without the confirmation it refuses to accept or to link, with a reason of its own. In the CLI, `--yes` does not pass the page.
- *A member whose org was renamed,* or who was added without accepting, meets the page too. Otherwise someone could join an org with a harmless name, and a rename would turn it into a copy without a page. Until that person confirms, the server refuses the requests of their **own sign-in session** into that org.
  - **Nothing else stops.** Service accounts, CI that uses them, the Kubernetes operator, adapters, SCIM and developer credentials go on as before. They address the org by its id and cannot confirm anything, and a developer credential can only read.
  - **What always works without confirming:** the emergency cut-off and every other security action, removing or revoking anyone's access, the lists needed for that, and leaving the org. A person can leave from the page itself, except the last admin.
  - **Where to confirm.** The web app shows the page, and so does the desktop app, which loads the web app. The CLI prints the same text and asks for a typed confirmation in a terminal. Without a terminal, and in `hikyo mcp`, the command fails and says where to confirm. One confirmation counts everywhere.
  - **When it is decided.** Hikyo checks the members outside the request that renames the org or adds someone, so its time shows nothing. A member who comes in before that check is done is checked at that moment. The exception below is decided once for each rename, and the members it covers count as confirmed. A later change, such as a deleted account, locks nobody out. The person who renamed the org gets no page for their own rename.
- *What counts as resembling.* Three starting rules. The names are the same when case, accents, spacing, punctuation, invisible characters, legal form and lookalike letters are ignored. Or one name contains all words of the other, in any order. Or at most two letters differ, and both names have at least 8 characters. If nothing is left of a name after that, as with "Ltd" or "-", only the names as typed are compared. For the stop page Hikyo compares only with the person's own orgs, at that moment, and stores no simplified copy of a name.
- *The inviter's address* must be verified. There are three ways. Whoever has none of them is asked to confirm an address before the invited address is read, so the question says nothing about that one. After that they can invite.
  - **By signing up with it at Hikyo,** as today.
  - **Through a provider of the instance.** Each has a setting, "treat this provider's verified addresses as verified", which the instance admin sets. Hikyo reads only the signed sign-in answer, or for GitHub its list of the person's addresses. A claim that is missing, false or not a real boolean never counts. The defaults are in the table below.
  - **Through a link that Hikyo mails to it.** This is for everyone else, people of an org's own provider included. The org controls that provider and could state any address, such as one at another company, so the setting does not exist there. An admin who signs in that way gets the question while setting up the org, and anyone else at their first invitation. A session with only the org's own sign-in has no account pages (SS5), so this page is an exception to that. An address confirmed in such a session counts only for invitations into that org. Otherwise an org could set what other orgs' invitations show. The address the provider stated is filled in. With a [proven domain](https://github.com/Hikyo-Org/Hikyo/issues/2144), addresses on it can later count without the mail.
- *What the invitation shows.* An address confirmed by mail stands alone, with "confirmed by mail". One from a provider stands with "according to (provider)". It is kept only for this, apart from the account's own email address, and is never used to sign in, to link or to find an account (proposal 12). If a provider states another address at a later sign-in, the one it stated before stops counting, also when that one was confirmed by mail. An address that counts only through a provider also stops counting when the provider no longer vouches for it, when the instance admin switches the setting off, or when that sign-in is removed. Someone with several verified addresses picks which one the invitation shows.
- *The confirmation mail* has limits of its own: 5 a day for each account, 10 in 24 hours to one inbox, and a budget of 100 an hour for the instance. It does not share those of signup (SA3, SA4). Otherwise anyone who knows an admin's address could use up the three signup mails for it, without signing in, and keep that admin from inviting. Two or more signed-in accounts together can still do that to one inbox for a day, but those are known and can be suspended. The answer goes out before the mail, as in SA4. The subject is fixed, and the mail holds no name of an org or a person, so nobody can put text in it. The link works once, for 1 hour, and **only for the account that asked, while signed in**. Otherwise a stranger who clicks it would give their address to someone else's account. Opening it changes nothing until the person confirms on the page, which shows the account and the address. The answer on the screen is the same whether or not Hikyo knows the address.
- *What the page says.* Which org of theirs it resembles, the ids of both orgs, the inviter's verified address if there was an invitation, and that an org chooses its own name. It does not say which of the two is the real one, because Hikyo does not know. It shows no uploaded picture. Stopping is the obvious choice. Reporting (SA11) and going on are the others.
- *Nobody else is told.* To the inviter and the other org's admins, the invitation waits like any other until the person accepts or it expires. The admins of the org it resembles see nothing at all. Neither org's audit trail, member list, usage, mails nor response times show that a page appeared, that a request was refused for it, or that someone confirmed. The refusal is still recorded before the answer goes out, but in the instance trail and not in the org's (proposal 6). It holds the org id, the person, the operation they tried and a fixed code, and not which org was resembled. Passing the page is recorded there in the same way. In the evidence store the person is sealed under that org's audit key, like the actor in OL6. If a member list ever shows when someone was last active, a refused request counts there like any other. Otherwise the page itself would reveal a customer. A report from the page is handled like any other (SA12), and what the reported org is told names neither the page nor the other org. **What remains:** an admin sees that someone did not accept, does nothing in the org, or left, and can guess why.
- *The exception, exactly.* On joining, the owner's rule: no page only when the org's creator is, at that moment, an admin of every org of that person's that it resembles. If the org was renamed since, the last person to rename it must be one too. Otherwise an admin of a harmless org could rename it, and its creator's standing would hide the page. For someone who is a member already, a rename shows no page when the person who renamed the org is an admin of every org of theirs that it resembles.
- *Who counts as an admin.* Someone who holds `manage-members` on that org itself, through a grant that is valid at that moment. A grant for the whole instance, a support grant and emergency access never count, so Hikyo's own staff get no exception from the rights they have on the instance. The **creator** is the person who gets the first admin access to the org. After a signup that is the person who signed up, not the account behind the signup policy. The creator and the last person to rename the org are stored with it, and forgotten when their account is gone. If one is not known, there is no exception. Nor is there one when that person is no longer an admin of the new org itself. Making someone an admin of the new org later changes nothing.
- *Where these records stay.* The creator, who renamed the org, and which names a person passed are never in an export, an import or an API answer to an org.
- *An instance that already has orgs.* The creator is filled in from the first admin grant, and the last person to rename the org from the audit trail. Where that is not certain, the person counts as unknown. Members keep their access: existing memberships count as confirmed for the name the org has then.
- *What the co-approver sees of an org.* Wherever an org's name is shown to them, its id stands beside it, and what they confirm is the id. A name proves nothing (H50). The name is not sealed in the evidence store, so an event that holds it stays readable there until the entry expires, also after the org is deleted. Alerts still show ids only (O1 to O6).
- *Addresses and scripts use the org id* (IR6). A client that also accepts a name looks only among the caller's own orgs, and refuses with a list of ids when two match. Where two of a person's orgs have close names, the screens show the ids as well.
- *Refused names* are checked with the first rule above, on creating and renaming. It is a setting, off by default for self-hosters and on for every hosted instance. The org that Hikyo makes for its own configuration is exempt.
- *Invisible characters* are refused in new names on **every** instance, self-hosted ones included. The exceptions are those that a script needs, such as the joiners in Persian and the marks for right-to-left text. Existing names stay valid.
- *The on-call signal* is a fifth one beside SA9's four. It carries two org ids and a fixed code, never a name or a domain, and suspends nobody (SA13). It compares with orgs that have proven a domain, so it starts together with [domain proof](https://github.com/Hikyo-Org/Hikyo/issues/2144). That comparison runs outside the inviter's request, so its time shows nothing.
- **What it does not stop.** Someone who is not in the real org yet, such as a new hire, sees no stop page and has to read the inviter's address. If they join the copy first, the page appears when the **real** org invites them. Someone who gets a new account through the copy's own sign-in, instead of linking theirs, has no other orgs in that account, so nothing is compared. That sign-in page therefore shows the org id, and says that the account is for this org only. An address that a provider vouches for, or that was confirmed some time ago, may no longer belong to that person, for example after they left a company. An instance admin can switch the setting on for a provider that checks addresses badly. Someone who takes over an admin account of the real org can create a copy without a stop page. People can click through the page. Whether they notice it has not been tested. A name never proves who is behind an org.

*When a provider's address counts. The defaults and rules are under delegation. Compared on 2026-12-22 from each source:*

| Provider | What its claim proves | Default | Counts when |
| --- | --- | --- | --- |
| Google | [Google](https://developers.google.com/identity/gsi/web/guides/verify-google-id-token) calls itself authoritative for `@gmail.com` addresses, and for a Workspace account, where `email_verified` is true and `hd` is set. For any other address it checked the owner only when the account was made, and it advises another check | On | `email_verified` is true, and the address ends in `@gmail.com` or `hd` is set. Any other address goes to the mail |
| Microsoft Entra | [Microsoft](https://learn.microsoft.com/en-us/entra/identity-platform/optional-claims-reference) says that `email` "isn't guaranteed to be correct" and advises to ask the person, with that claim filled in. A tenant's admins can [control it](https://learn.microsoft.com/en-us/entra/identity-platform/claims-validation). `xms_edov` says whether the owner of the address's domain has been verified. It proves the domain, not the mailbox. For personal accounts and guests the page does not say enough | On, only because `xms_edov` shows that the tenant owns the domain | `xms_edov` is true and `acct` is 0, a member of the tenant. The instance admin has to request `email` and both claims at Microsoft. `email` or `email_verified` alone never counts. A guest and a personal Microsoft account confirm by mail |
| GitHub | The person [clicked a link](https://docs.github.com/en/account-and-profile/how-tos/email-preferences/verifying-your-email-address) once. GitHub does not run the mailbox | Off | With the setting on: the primary address, marked as verified |
| Another OpenID Connect provider | [The standard](https://openid.net/specs/openid-connect-core-1_0.html#StandardClaims) says that `email_verified` means the provider took steps to check, at that time. How is up to the provider | Off | With the setting on: `email_verified` is true |
| SAML | It has no standard claim for this | None | Never. Those people confirm by mail |

The rule behind it: a provider counts by default only where it is itself responsible for the address or its domain. Everywhere else its answer can be out of date.

**SY28. Two rules about taking access away (SS16, SS27).** Accepted by the owner on 2026-12-22, as the answer to [#2080](https://github.com/Hikyo-Org/Hikyo/issues/2080): a SCIM binding that waits for approval accepts `active:false` only and refuses everything else, and removing a provider waits for a person to confirm when it would delete accounts of key holders in a Sealed org. Both change an earlier decision of the owner. Also accepted by the owner on 2026-12-22: only a plain `active:false` counts, to be tested with a real directory (SS16a), and the person who removes the provider is the one who confirms (SS27a). The rest is under delegation.

*SCIM while a binding waits for approval:*

- *What passes.* A request that does nothing except set `active` to `false` for a user the binding already has: a PATCH with only that change, or a PUT that is otherwise equal to what is stored. A request that also changes something else is refused as a whole.
- *What it does.* The same as in an approved binding. The person's access in the org goes, given by hand or by that binding (owner, 2026-12-31), with the exceptions in [scim-provisioning.md](../adr/scim-provisioning.md) § 5.3, and the org's last `manage-members` grant is kept. It can only take access away.
- *What stays refused.* Reading, creating, `active:true`, `DELETE` and every change to a group.
- **What it does not solve.** A directory that takes someone out of a group, sends `DELETE`, or insists on reading the user first gets a refusal. That person then keeps access until the approval, or until an org admin removes them. Nobody has tried this with a real directory (section 9.5).
- It holds only while a binding waits for approval. A binding whose provider is disabled or removed still refuses every request, as the SCIM ADR says.

*Removing a provider:*

- *Which.* An instance provider, and an org's own provider, if a key holder in a Sealed org would lose their account. Any other removal goes on as before.
- *Who confirms.* The person who removes the provider. They see how many such accounts go, per org id, and no names. A machine cannot confirm. A removal that a machine starts waits until a person who may remove that provider confirms it: an instance admin for an instance provider, an admin of that org for an org's own provider. If more accounts are affected by the time they confirm, they are asked again. The owner chose this person over an admin of each affected org, because one org could then keep a provider in place for all others.
- *Until then* nothing is removed. **Disabling a provider needs no confirmation.** It ends the sign-ins through it at once and deletes no account, so a hostile provider can still be stopped immediately.
- *Afterwards* the rules are the old ones: the accounts go, every org admin gets the alert, and an environment can still end up with fewer than two key holders (SS4).

**SY29. The co-approver may be two people or a firm, and does not see the names of customers' projects and contacts (CQ3 to CQ5).** Accepted by the owner on 2026-12-22: two people may share the co-approver's tasks, a firm is allowed, and the names of customers' projects and contacts stay hidden from them. Also accepted by the owner on 2026-12-22 (CQ5a): every name inside an org and every free-text field is hidden from them, and an invoice shows its number and state only, so no company name either. An org's own name may be shown (SY27). The rest is under delegation. SY31 says who can **replace** them.

- *Two people.* Each task in [section 14 of the gate list](./hosted-ga-gates.md#14-the-co-approvers-tasks) has one named person who accepted it, and that is never the owner. The approver list then has to say which key may sign what, or accept that either person can sign everything. The protocol specification settles that.
- *A firm.* The contract may be with a firm. The keys, the escrow shares and the acceptance belong to people it names, at least two of them. The firm reports a change of person before it happens. Each escrow share has one holder, also when two people share the tasks. Otherwise more people could rebuild a key than H48 says.
- *Names in audit copies.* Every name that an org gave to something inside it, such as a project, an environment or a key, and every free-text field, is sealed in the evidence store like the personal fields of OL6. The org's own name is not sealed (SY27†), so that the co-approver may see it, as the owner decided on 2026-12-22. The org id, the ids of objects and the event type stay readable. The chain covers a sealed field through a commitment (SP14 in the draft of SY30), so the tamper detector can still find a change to it. Its own alerts can then show ids only. The draft works this out in its section 14.
- *Contacts.* The copy of the security contacts beside the evidence store (SY5) is outside the co-approver's access. Their copies of notices and alerts show the org id, not who received them, and no project name. A notice may show the org's name beside the id (SY27).
- *Invoices.* When they look up an invoice (MB13), they see its number and its state, and match it to the org id by that number. They must still see that at the payment provider and not through Hikyo, because the check is meant to be independent. Whether a payment provider can limit a login like that is not verified, so it is a condition when the owner chooses one.
- This narrows BD12, which gave read access to the whole store. Until it is built, the DPA has to list what the co-approver can see (GL175).

**SY30. The Sealed protocol draft (W1).** Accepted by the owner on 2026-12-22: SP1 to SP19 are a **working draft**, which the outside cryptographers may still change. **That is not approval to build.** SY17 stands: no Sealed code before part 1 of the review is done. The [draft](./sealed-protocol.md) is merged. Its last reviews changed SP18 and SP19, and the owner accepted those two as merged, still as a working draft: after a restore, an org that was switched on again since the backup needs a new quorum, a deletion completes even if a key service never answers, and its receipt names each key whose destruction nobody confirmed, and a cancelled deletion leaves the org cut off until its admins undo that too. The rest is under delegation.

- *Where the draft departs from an earlier decision*, some of them the owner's, its section 1.2 lists it. The reviewers get the draft as it is. The older text stays in this document and in the tickets until part 1 is done, and changes then in one go (accepted by the owner on 2026-12-22, SY30a). A change to an amendment proposal gets its own review.
- *The formats are not frozen* before part 1 is done, although the six confirmations they waited for are now given.
- **Repair after tampering.** Accepted by the owner on the same day: for launch, restoring the whole instance is the only repair when an org's records were changed while its keys were off. The server then refuses to open that org's keys again. Such a restore reaches **every** org on the instance: it goes back to a backup from before the first bad change, later changes are lost, and everyone signs in and enrols again (H41). People, admins and keys that were removed after that moment come back, and have to be removed again. The owner and the co-approver decide whether it is worth that, and until then the org stays cut off. **If no backup is old enough, there is no repair at launch.** Backups are normally gone after 35 days, and a cut-off can last longer than that. H41 tells customers (accepted by the owner, SY30b). The cryptographers are asked for a gentler repair, for that org alone ([#2077](https://github.com/Hikyo-Org/Hikyo/issues/2077)).

**SY31. A co-approver can be replaced only with the signature of a co-approver or a named reserve (CQ1).** Accepted by the owner on 2026-12-22: an approver list that replaces a co-approver must also be signed by the current co-approver or by a named reserve. The reserve is required **before the first paying customer** (M3), not before the first outside org (M2). They come from outside the owner's circle and do not work for the co-approver's firm. The same rule decides whose signature counts for the approval of a deploy. The rest is under delegation.

- *The rule.* A new version of the approver list counts only if **all** release recovery keys sign it, as before, **and** a co-approver or the reserve on the version before it signs it too. That holds for **every** new version, because otherwise a list could first add a second co-approver, which replaces nobody. So the co-approver also has to agree to the reserve, and to a new key of the owner.
- *The reserve* is on the list with a purpose of its own. **Their key counts for one thing only: a new approver list.** That is their only fixed duty, for when the co-approver cannot or will not sign. They take over the other tasks only when a new list names them as co-approver. Otherwise the owner could go to a reserve who has seen nothing for a deploy or a shred. When two people share the tasks and both conditions hold between them, each can be the other's reserve, and no third person is needed. If they work for one firm, the reserve is a third person beside two co-approvers.
- *What clients check.* The CLI, the desktop app and the Kubernetes operator have a starting list built in. The server sends every version since then, and the client checks each step from the newest list it knows. It refuses an older one.
- *Deploys.* An entry in the deployment log (SC7) counts only with the signatures of an owner and a co-approver key on the list. The entry of an emergency deploy has the owner's signature only and says what it is, and the CLI reports it as one. The CLI warns about a deploy without either entry. It does not block it (H11).
- *The end of a contract.* The server checks the two confirmations of MB13 against the same list, and accepts a new version by the same rule (SY18). The reserve's key does not count for a confirmation.
- *If neither a co-approver nor the reserve can sign,* the protocol has **no exception**. The owner then publishes a client release with a new starting list, and tells every org at least 30 days before. That notice is a promise, which no code can enforce. A newer built-in list replaces the stored one, with a visible warning, and the server offers both during the switch. Clients that are not upgraded stop working with hosted instances. Self-hosted instances are not affected. **Until there is a reserve, this is the only way out.** It leaves little time: the instance record needs a co-approver's signature every 30 days and lasts 90, so about 60 days are left when the first signature is missed, and about 30 once the 30 days' notice has run. The notice therefore goes out at once, and does not wait for the 30 days of SC8.

*What it does not stop:*

- The owner, or someone with the owner's keys and access, can still publish a client without this rule, or an official release with a new starting list at any time and without the notice. They can also change the servers or their configuration, or use the emergency deploy (SC1). Browsers check nothing (IR14).
- The owner chooses the first co-approver. The owner can change the list together with **any one** co-approver, or with the reserve. Where two people share the tasks and the list does not divide them, the owner also picks which of the two signs a deploy, an instance record or a shred.
- The release recovery keys together with the key of a **former** co-approver or reserve can mislead a client that has not seen the newer list, such as a CI job that remembers nothing. A CI job can pin the number and fingerprint of a list, and each new version is an entry in the deployment log, so that it can be compared.
- It covers this list only. The keys for a restore and for moving the store are in the instance configuration (RB7, RB8). The co-approver's rights at the key service and the registrar are set there, and their escrow shares are their own. Replacing a co-approver takes a step for each of these.

The [protocol draft](./sealed-protocol.md#122-approver-list) works this out as SP20, in its section 12.2. If the release trust root is ever replaced, every earlier list has to be signed again. The rule was worked out on paper, and one reviewer looked for a way around it. Nobody has built it, and the outside cryptographers have not seen it.

**SY32. An outside firm tests the application before the first outside org (GL178).** Gate 9 is the only outside security review, and it covers the cryptography. Tenant isolation also rests on authorization code, which CI, the owner and AI reviewers have checked. The repository records no outside tester. One published advisory, [GHSA-jh65-9x78-p75j](https://github.com/Hikyo-Org/Hikyo/security/advisories/GHSA-jh65-9x78-p75j), was a cross-org authorization bug. The [security test profile](../security-testing.md) says that it is not a penetration test. The [scope](./hosted-ga-pentest-scope.md) is written for a firm to quote on.

The owner decided on 2026-12-23 that an outside penetration test is required before the first outside org (OC66). The budget, the firm, the timing and whether a summary is published are not decided.

- *Why M2 and not M3.* The first outside org brings real data onto an instance that it shares, paying or not. A beta org is told not to store real production secrets (SY17, GL70), but nothing can enforce that, and its names and accounts are real. Until gate 7 every org is invited (GL106, SY20), but an invitation is no protection: one hostile or taken-over admin of an invited org is enough for a bug like the advisory above. A cross-org bug found after real data arrives can be an incident with a customer to notify.
- *Cost of M2.* The money is spent before any revenue. The test needs the M2 features to be built, so booking, testing, fixing and retesting add to the date of M2.
- *The runner-up* is M3. The invited beta then runs untested by outsiders. It tests nothing extra, and the only gain is that the money and the time are spent later.
- *Later parts.* The billing service, import and unattended access are built after M2. Each is tested before its milestone, so that the gate does not go stale.
- *Not a new gate 9.* It changes no locked ADR. Unlike gate 9, the owner can change or drop it.

## 7. Where a later decision changes an earlier one

The later one wins. Rows marked † come from a decision that is not confirmed yet.

| Earlier | Later | Effect |
| --- | --- | --- |
| R2, and the answer of the operator trust boundary ticket: GA waits for an attested unsealer | Addendum 2 | No TEE at GA. Staff access is visible, not prevented. The unsealer is post-GA |
| K5: a dump plus the root key opens unattended environments and adapter credentials | KS1, KS9 | They also need use of one of the org's custody keys. BR8's rotation steps for "stolen with the root key" stay as a precaution |
| KS7: the hoster never shreds without the customer | OL3, and the owner on 2026-12-23 (OC10) | Except on the end-of-contract path and a legal deletion order. Since OC10 that path also follows when Hikyo closes the service or a region, for every org there |
| KS4, OL4: destruction is requested when the 7 days start, so the shred is final when they end | MB13† | On the end-of-contract path, only after the second confirmation. The owner accepted the two confirmations (OC3), and was not asked about this later moment. The provider's own delay comes on top |
| OL3: a contract end is never the staff's choice | Owner, 2026-12-23 (OC10, MB12) | Hikyo closing the service or a region is a third cause, and Hikyo's own choice. It applies to every org there, never to one, and only after at least 90 days' public notice. For one org, OL3 stands |
| OL15: self-hosted deletion is unchanged | SY7† | The path also exists on self-hosted instances with custody keys |
| KS5: worst case about 5,000 unwraps/s | LT20†, SY24† | 100 per second and provider at the test load of 1,000 orgs, twice a full instance |
| LT1 to LT5: 50 fetches a second from 1,000 orgs, tested at double | Owner, 2026-12-22 (SY24) | Half of both. The numbers that follow from it are calculated† |
| LT11: an alert at 35%, and closed at 50% | Owner, 2026-12-22 (SY22) | Both stay. The owner is also told at 50%, 75%, 85%, 90%, 95% and 100%, with reminders from 90%. How often is a detail† |
| L8: audit volume has no limit of its own | AS1 to AS5† | Hosted orgs get an audit allowance. Self-hosted unchanged |
| L9: a service account changes limits | MB6† | The hoster connection |
| L7: import can put an org over its limit | IM12† | An import is checked first, so "import" goes from the causes |
| L10: free limits are the registration defaults | LT9, SA8† | The numbers exist, and signup refuses to open without them |
| RB2: concurrent writers conflict and retry | LT8† | They queue |
| SS6: SCIM never attaches an existing account. SS20: `active:false` removes the org's grants | Addendum corrections† | An approved instance-provider binding still attaches. An agent drafted this. The part about `active:false` is overtaken by the next row |
| SS20 as corrected†, SY16†: grants given by hand survive `active:false` and `DELETE` | Owner, 2026-12-31 ([#1831](https://github.com/Hikyo-Org/Hikyo/issues/1831)) | Both end the person's access in that org, given by hand or by that binding, with the exceptions in [scim-provisioning.md](../adr/scim-provisioning.md) § 5.3. The account and access in other orgs stay, except where `DELETE` removes the account itself |
| BR9: first action on a hostile release | MV14 | Stop, revoke, change credentials, then abort, finalize, redeploy or ship a recovery release |
| BR1, BR6: a clean release computes the exposure report | MV15 | Only once the hostile release can no longer commit |
| BR2, OL17: the control plane holds contacts | MB9†, SY5† | The region holds them |
| MV7: old nodes go not ready after the raise | LT13† | They leave the balancer before it |
| MV8, MV9: a new error code | DU1 | A `reason` on `bad_request` |
| MV9: an envelope version retires after two releases and 90 days | SY9† | A broken version retires at once |
| Signup resolution: no captcha or proof of work | Owner, 2026-12-22 (SY25) | The owner: a captcha, in the form of an invisible check. The details†: a proof of work with ALTCHA, only for new orgs by email |
| SA4, SA6: no limit on orgs per inbox | Owner, 2026-12-22 (SY26) | At most 3 free orgs. `+alias` addresses stay accepted. How the cap counts is a detail† |
| DP6: an objection holds the change until the org is gone, day 81 or later | Owner, 2026-12-22 (SY23) | The change starts after day 30. The customer may leave |
| SA7: lookalike names are not blocked, and are handled after a report | Owner, 2026-12-22 (SY27) | Still not blocked, but people who are already in the org that is copied get a stop page. Hosted instances refuse a few names. How the names are compared is a detail† |
| SA9: four signals | Owner, 2026-12-22 (SY27) | A fifth one, for on-call only, comes with domain proof. What it carries is a detail† |
| SA5: 500 fresh orgs to start with | SY12† | About 300 at the ticket's figures, so that on-call keeps 5 days |
| Lifecycle ticket: the ledger replay adds to HA10's 4 hours | SY4† | It counts within them |
| G2: the honest statement changes in the same change | SY21† | In the same set |
| HA12: the backup provider holds only ciphertext | SY4† | Kept true by restoring elsewhere |
| HA3, HA17, OL7: a standby at the second site, where the backups are, as the first upgrade after GA | SY4† | At SY4's restore site, never at the backup provider |
| HA12: the backup key is held like the root key | Owner, 2026-12-22 (SY19) | Split in the same way, so the owner alone can rebuild it. The details†: at the same provider, but under another account and policy, with separate escrow |
| K8: the third escrow share is sealed offline | Owner, 2026-12-22 (SY19) | The owner keeps it, apart from their first share, and can rebuild the root key alone. A notary may take it over later, without a date |
| MK3: the fingerprint may be compared | Owner, 2026-12-22 (OC9, SY2) | It must be confirmed before an admin signs the key |
| MB6, SA10: one capability for billing, contract end and abuse | SY18† | Abuse has its own. Confirmations need the co-approver's key |
| MB15: a release lifts any billing suspension | SY10† | Only one for an overdue invoice |
| RG1: the customer sees only the region | IR1†, SY8† | The customer picks only the region. The address shows the instance |
| RG4: member identity never leaves the region | DP7† | Except mail, through EEA companies |
| RG5: the payment provider is a sub-processor | DP7† | Not for this DPA |
| RG7: backups at a second site in the country | HA11 | And at a different provider, write-once |
| SC7: "servers that identify as hosted" | IR12 (OC6) | Any origin under the hosted domain. The client decides |
| SC1: two people per deploy | IR3† | Also for DNS, registrar, certificate account and front page. The front page may also use the emergency path when an instance fills up while there is no co-approver (IR5) |
| KC12: no confirmation on the key origin | SC10 addendum, SY14† | A limit on what the app may ask |
| SS16: a binding that waits for approval refuses every request | Owner, 2026-12-22 (SY28) | It accepts a plain `active:false` and nothing else. The exact form of such a request is a detail† |
| SS27: removing a provider deletes accounts, with an alert | Owner, 2026-12-22 (SY28) | It waits for a person's confirmation when accounts of key holders in a Sealed org would go. The person who removes the provider confirms |
| BD12: the co-approver can read the whole evidence store | Owner, 2026-12-22 (SY29) | Not the names inside an org, free text or the names of contacts. How they are hidden is a detail† |
| OL6: audit copies seal actor, source IP and user agent | Owner, 2026-12-22 (SY29) | Also the names that an org gave to things inside it, and free text. How is a detail† |
| SC1, and GL68 before this change: one co-approver for every task | Owner, 2026-12-22 (SY29) | Two people may share the tasks, and a firm is allowed |
| IR12: the release recovery keys alone sign a new approver list | Owner, 2026-12-22 (SY31) | A co-approver or the reserve signs a list that replaces a co-approver. That this holds for every version, and how clients check it, are details† |
| SC7: both approvers sign a log entry, without saying whose keys count | Owner, 2026-12-22 (SY31) | The keys on the approver list |
| SC8: a named backup is a goal, not a gate | Owner, 2026-12-22 (SY31) | A reserve who can sign for a replacement is required before the first paying customer (GL177). For the other tasks a backup stays a goal |
| SC8: every org is told after 30 days without a co-approver | SY31† | At once when nobody is left who can sign a new approver list |
| SS1, SS18, SS21, SS22 | SS25 to SS28 | Default accepted list, floor, merge key and leftover accounts |
| CR4: extra audits at the customer's cost | DP10† | The basic audit right is free. Only the DORA extras are paid |
| Hosted-service decision 5: a schema publish needs keys for every environment | DU5 | Each environment adopts it later |
| Hosted-service decision 8: org-level restore | OL5 | After GA |
| AO3: order rows live as long as the org | AS11† | Proposed: collapse after 365 days. **Not decided, and not in the amendment set** |

## 8. The honest statement

This replaces the hosted-service ADR's honest statement when its amendment locks. It collects every wording change the tickets proposed. Sentences are numbered so that the gate on security claims (G5) and the reviewers can refer to them. The last column says what makes the sentence true. A sentence may be published only when that is built and its gate has passed.

### 8.1 Protected in a Sealed org

| No. | Statement | True because |
| --- | --- | --- |
| H1 | A stolen copy of our database or of a backup does not open your secret values, even together with our root key. | Slots need a holder key. ADR gate 1 |
| H2 | H1 holds for environments that never had unattended access, or that rotated their key since it was removed. A backup from before that rotation can still be opened by someone who also has our root key and the use of one of your org's custody keys. | Decision 11, KS1, KS9 |
| H3 | At rest, only you can open your personal values. If someone swapped your key before an admin signed it (H19), they could open the ones you save after that. | PV1, MK3, PV7 gate |
| H4 | Nobody at Hikyo can read your values by giving themselves access in the product. Instance grants, emergency access and support access open no values. | Decisions 5 and 6, S1. ADR gate 2 |
| H5 | If our authorization code wrongly lets one org reach another, the values still need a key that only the right org's key holders have. The exception in H2 applies here too. | K3, MK1. ADR gate 6 |
| H6 | These protections cover stored data and access through the product. They do not stop someone with production access who captures secrets while they are in use, or who tampers with our software or our stored data. | Owner acceptance, 2026-11-06 and 2026-11-13 |

### 8.2 Visible, but not prevented

| No. | Statement | True because |
| --- | --- | --- |
| H7 | You see every production shell session on your instance: who, why, and from when to when. You do not see what they did in it. We publish a list of the other ways into production that are not shown this way. | R8, BD14 |
| H8 | Every org admin is told when a key holder, an environment key, the signed policy, an admin role, an unattended destination or a support grant changes, and when someone tries to change the protection mode. No setting turns this off. | BD2 |
| H9 | We copy your audit events to write-once storage at another company within about a minute. Later changes to your trail are found by comparing with that copy. A change made before the copy may not be. The same person at Hikyo runs our service and this comparison, and could change how it works. You can check us by streaming your own audit trail. Our outside co-approver also sees the alerts. | BD5 to BD7, BD12 |
| H10 | Every hosted deploy needs two people and is recorded in a public deployment log. If an urgent security fix cannot reach the second person within 4 hours, one person may deploy it, and we publish that with the reason. Someone with production access could also deploy around these rules. Such a deploy would not be in the log. Our CLI, desktop app and Kubernetes operator accept a new second person only if a current second person or a named reserve has signed for it. For deploys, our CLI only warns (H11). If neither can sign, we tell you at least 30 days before we publish new client software that names another person, and older clients then stop working with our hosted service. Someone at Hikyo could still get around this by publishing new client software, with or without that notice, or by changing our servers. Browsers do not check it, and a client that has not seen the latest list may still trust a former second person or reserve. | SC1 to SC3, SY31 |

### 8.3 Not protected

| No. | Statement | True because |
| --- | --- | --- |
| H11 | A hostile Hikyo release, or a hostile dependency inside it, can read values and keys while it handles requests. Deploys are visible (H10), not prevented. Our CLI warns when a server reports a release that is not in the log. This checks our own record, not the code a server actually runs. During a hostile release, details about your org that the release itself reports cannot be trusted. | SC2, SC9, BR2 |
| H12 | One hostile release can leave a key that someone else knows. That key keeps working after we remove the release, until you replace every affected environment key, holder key and digest key. | BR8, BR10 |
| H13 | The web app runs code Hikyo serves. A hostile release, or a hostile dependency in the web app, can capture anything shown on the page or typed into it. | SC9 |
| H14A | *If branch A ships:* Member keys are used only on a separate key origin that loads none of the web app's packages. A hostile dependency in the web app cannot obtain them, but it can ask the key origin to open any value in an environment you have unlocked. A hostile release can still obtain them. | SC6, SC10, SY14 |
| H14A-wide | *If branch A ships without confirmations:* as H14A, but the hostile dependency can ask the key origin to open or change any value you can open or change while it is unlocked. | SC10 addendum |
| H14B | *If branch B ships:* Member keys are used by a small part of the web app that uses no outside packages, on the same origin as the rest. While your keys are unlocked, a hostile dependency in the web app can use them to open or change any value you can. A hostile release can also obtain the keys. | KC8 fallback |
| H15 | Someone with production access can capture values and keys from memory. Values in responses are visible to anything that records them after the encrypted connection ends. Some of this needs no code change. One captured key keeps opening everything it holds until you replace it. | Decision 12, addendum 2, MK1 |
| H16 | Keys and tokens your Hikyo clients send are encrypted to a key that we delete after about 3 hours, and that our backups never contain. Someone who records that traffic, and within that time also gets our live database and root key, can open it. A copy of our servers' disks can still hold a deleted key for longer. | K4, K6.4. ADR gate 11, GL18 and GL22. Until GL22 passes, the words about our backups are not proven |
| H17 | Someone who records a person's request together with its session can repeat that exact request within 30 seconds and get its response. For a service account the recorded request alone is enough. Someone who can also intercept the connection may be able to hold a request back and use it later than that. | Decision 12, DU7 |
| H18 | Sign-in sessions, SCIM credentials and our billing service's credential are sent as ordinary headers inside the encrypted connection. Someone who logs them can act as that session or provider until it ends. With the billing credential they can change limits and schedule or lift a billing suspension. None of them opens values on its own. | SY1, MB6 |
| H19 | Someone who can write to our database, but has none of our keys, cannot add a key holder or change the mode without being refused. They can swap the key of a person who has just registered, unless the admin who signs that key really compares its fingerprint. They can put older data back for about 1 minute after a security change, about 2 minutes after another change, and up to 1 hour while our evidence store is unreachable. We find that afterwards only if our evidence store had already received the newer data. A change that was replaced before it was copied there can go unnoticed. These time limits do not cover names, descriptions, schemas and ordinary permissions. Someone who can write to our database can change those or put them back at any time, and we may not notice. If you remove someone while our evidence store is unreachable, that removal can be undone until the store is back. None of this holds against someone with production access, who can use our signing keys. | BD8, RB2 to RB4, MK3, SY2 |
| H20 | After we restore an instance, two people at or for Hikyo sign which state counts. We tell every org. You cannot refuse it. | RB7 |
| H21 | Someone who takes over our domain name can show browser users a convincing copy of our site and capture sessions, and any values and keys used there. Our CLI, desktop app and Kubernetes operator refuse a forged key, so the keys and tokens they encrypt stay protected. But someone who passes their traffic on to our real servers can still read what is outside that encryption: sign-in sessions, tokens sent the ordinary way, and the values in responses. After a signing key is stolen as well, a CI job without a minimum sequence may accept a false site for at most 90 days. Someone who has our own offline keys and the key of a former second person or reserve can also make a client that has not seen our latest list accept a forged key (H10). | IR3, IR11, IR12, IR14, SY31 |
| H22 | We can read metadata: names, descriptions, schemas and audit details, including who did what and from which address. So can anyone who gets our database, or a backup and the key that opens it. Audit copies outside the instance have the person, address and browser fields encrypted with a key of your org. | Decision 2, OL6 |
| H23 | Anything already delivered to a workload or destination is out of our reach. A cut-off or shred cannot recall it. | KS12 |
| H24 | An environment with unattended access, and any destination credential you give us, can be opened by someone with our database, our root key and the use of one of your org's custody keys. Someone at Hikyo with production access can read it at rest. Anyone who can get a token for a bound identity, including its issuer or your CI, can fetch it. | Decision 11, KS1 |
| H25 | A person you remove still knows what they saw. Change tokens they saw can be used to test guesses until you replace that environment's digest keys. | RB5, ADR honest statement |
| H26 | If you lose every key holder of an environment, its values are gone, apart from what unattended access still delivers. If a person loses their only key, their personal values are deleted. We cannot recover either. | PV4, decision 8 |
| H27 | While your key is unlocked on a device, software running as you can use it. Where there is no system key store, protection depends on your passphrase. | KC5, KC6 |
| H28 | After an incident we tell you what to replace. We cannot check that you replaced a value at its source, and we cannot recall what was captured. If none of your contacts and admins respond, your org stays exposed. | BR2, BR10 |
| H29 | An import into a Sealed org encrypts the values at rest under keys that only your key holders have, unless you turn on unattended access. The server still sees values while it handles a request. Your old instance and its backups could read them. | IM9 |
| H50 | Another org on your instance can have the same name as yours, or a similar one. A name does not prove who is behind an org. When an account that is in your org is about to join an org whose name our rules find similar, we show a warning first, unless an admin of your org made that org. The person can go on anyway. We do not warn anyone else. | SY27, GL170 |
| H51 | Anyone who copies a service account token can use it until it expires, at most 90 days, or until you revoke it. It works from any network, unless you limit the networks for that service account. That limit does not stop someone inside an allowed network. | DU6, [allowed networks](../adr/machine-identities.md#amendment-allowed-networks) |
| H53 | If someone who may respond to incidents in your org has no password, authenticator or passkey here, whoever controls their OpenID Connect identity provider, or can sign in there as them, can open an incident as them and carry it out. As far as that person's permissions reach, that can block members, end sessions and machine credentials, and pause deliveries, and carrying it out cannot be undone. Nobody else has to approve. | [#1590](https://github.com/Hikyo-Org/Hikyo/issues/1590), [incident containment](../adr/incident-containment.md) |
| H54 | If you sign in with `hikyo login --local`, you type your password, and your authenticator code if you have one, into a terminal. Whoever controls that machine can capture both, and use the session you get. | [#1783](https://github.com/Hikyo-Org/Hikyo/issues/1783), [human authentication](../adr/human-auth.md) |
| H55 | One of our administrators who may change the public address of the instance your org is on, or someone who has that person's signed-in session, can change its hostname while the instance runs, with a fresh authenticator code. Passkeys then stop working until the old address is set back, and links in our emails go to the new hostname, with their one-time tokens. To change only the port, or `https` to `http`, a passkey is enough instead of the code, and passkeys and links follow that address too. | [#2290](https://github.com/Hikyo-Org/Hikyo/issues/2290), [human authentication](../adr/human-auth.md) |

### 8.4 What Hikyo can do to your org

| No. | Statement | True because |
| --- | --- | --- |
| H30 | We can limit your org, and make it read-only for an unpaid invoice. A contract can end for three reasons: an unpaid invoice, one of your admins ends it, or we close the service or a region. One admin alone can end it, and any other admin can stop that. If we close the service or a region, every contract there ends, and we announce that publicly at least 90 days before. After the contract ends we give at least 30 days' notice, cut off your keys, and at least 7 days later destroy them. This does not need your approval. The second person, from outside Hikyo, confirms both steps. Someone with production access could get around that check. H10 says how the second person can be replaced. A legal deletion order can skip the 30 days' notice. If your keys were already cut off, a payment or a stop does not switch them on again by itself: that takes two admins, or one with a recovery key. A payment or a stop after the second confirmation of the last step may come too late. | OL3, OL8, KS3, MB6, MB12 to MB15, SY18, SY31 |
| H31 | We can suspend your org for abuse. That stops your writes, your reads and your machine fetches. You can still take security actions, and the suspension itself does not stop you from exporting or deleting your data. A legal order can. Exporting values also needs your org's keys, so it does not work while your org is cut off. We decide from counts, outside reports and your answers, because we do not read your values for this. If someone reports a leaked token to us, we can look up which org it belongs to. | SA11 to SA16 |
| H32 | Under a legal order we can hand over what we can open: metadata, the audit trail, environments with unattended access, and what someone with production access can read in use. We tell you unless the law forbids it. | OL8 |
| H33 | One central billing service holds your legal name, address, VAT number, billing contact, plan, invoices and the usage levels an invoice is based on. It holds no org name, project name, member or secret. | MB9 |
| H43 | Your security and privacy contacts are kept outside the protection of your org's keys. We, and the system that sends alerts, can read them. | BR2, SY5 |
| H44 | A cut-off or shred stops everyone who has only our database or a backup. Until the key services have destroyed your org's keys, someone at Hikyo with production access can turn a cut-off key on again or use it. A key that someone copied from our servers' memory before then keeps working on our backups until those expire. | KS5, KS12, BD9 |
| H48 | One person at Hikyo holds two of the three pieces that rebuild our root key, and two of the three that rebuild the key that opens our backups. That person alone can rebuild both, outside our key service, and no log would show it. Someone they trust can reach one of their pieces of each key, for when they cannot act. Together with our outside second person, who holds the third piece, that someone could rebuild both as well. With a copy of our database or a backup, the rebuilt keys open the metadata (H22), our own system settings, and the keys with which our servers sign, so whoever rebuilt them could sign in the name of the instance. They do not open your secret values, with the exceptions in H2 and H24. We may hand one piece of each key to a notary later. We promise no date. | K8, HA12, SY19 |
| H48-later | *Replaces H48 when the handover in SY19 is complete:* Rebuilding our root key, or the key that opens our backups, takes two of three pieces. One person at Hikyo, one person outside it, and a notary or bank each hold one. The notary or bank releases its piece only when the other two have both signed. *Only if it is still so after the handover:* Someone that the person at Hikyo trusts can reach that person's pieces, and could rebuild both keys together with the person outside. Someone with production access can still read these keys from a running server (H15), and an org key copied before this change works until it is replaced. | SY19 |
| H52 | Someone at Hikyo with access to our servers and our root key can list the machine access that any person's account left behind in your org, and stop the scheduled rotations that run under that account. The product does not check a permission for that, and we do not have to ask your admins. Your audit trail shows a stopped rotation, but not the listing. The command never prints a value. | [#2313](https://github.com/Hikyo-Org/Hikyo/issues/2313), [tenant isolation](../adr/tenant-isolation.md) |
| H34 | An org with one admin that has lost its recovery key cannot undo a cut-off, even after paying. | KS3, MB13 |
| H35 | Support can read the metadata you select, after one of your admins approves, for at most 72 hours. It can change nothing. | S1 to S14 |
| H36 | If your org writes more audit records than its limit, for example because a token was stolen, each service account and member is held to their usual rate until the volume drops or the limit is raised. We never delete audit records early to make room. If the storage of an instance were ever completely full, it would stop working rather than act without an audit record. No secrets are then delivered, and sign-ins and cut-offs fail too, until we add storage. | AS4, AS6, SY22 |

### 8.5 Where data goes, and what stays

| No. | Statement | True because |
| --- | --- | --- |
| H37 | After your org is deleted we keep its ID and some records, which can hold its name, for fixed periods, listed in the DPA. Backups that contain it are normally gone 35 days later, and we send you a second receipt when they are. That takes longer if we need an old backup to recover the service. | OL4, OL10, DP9 |
| H38 | We do not know how long the key service companies keep a destroyed key in their own backups. | KS12, not verified |
| H39 | Your org's content, metadata and member details stay in your region's country, except email, which may pass through other EEA countries. Your org's custody keys may be held elsewhere in the EEA. Billing data (H33) is held centrally in the EEA, and the payment provider may process payments outside it. If the site is lost we continue at a second site in the same country, and the company that runs it can then see values in use. | RG4, RG10, MB8, MB10, DP7, SY4 |
| H49 | If we change a company that handles your data, we tell you at least 30 days before, or at least 72 hours before in an emergency. You can object and leave without a fee, but you cannot stop the change. To be sure that your org is gone before the new company starts, start deleting it yourself by day 23 after the notice, because deleting takes 7 days. The notice gives that date. That needs two admins, or one admin with a recovery key. In an emergency there is no time for that. Records we keep after deletion (H37) can still move. | DP6, SY23 |

### 8.6 When it stops working

| No. | Statement | True because |
| --- | --- | --- |
| H40 | When our evidence store, or both of your org's key services, cannot be reached, a Sealed org that was in use keeps working for at most an hour. One that was not in use stops at once, and a server that restarts during the outage serves none. No server can start while the key service that holds our root key is down. An instance stops while two of its three zones are down. | K2, RB4, KS5, KS6, HA8, HA15 |
| H41 | Losing a whole site can lose up to 5 minutes of changes. Everyone must then sign in and enrol again, and every machine and destination credential must be replaced. If we find that someone changed your org's records while its keys were cut off, the only repair we have is restoring the whole instance from a backup from before the change. That takes every org on it back to that moment, yours too if it happened to another org, and everyone must sign in and enrol again. People, admins and keys that were removed after that moment come back, and have to be removed again. We decide case by case whether to do that. Until then, or if no backup is that old, the org stays cut off. | HA10, BR16, OL5, SY30 |
| H45 | If we lose an instance and all its backups, your data is gone. Your recovery key does not bring it back. Keep an export of what you cannot lose. | OL7 |
| H46 | After a hostile release, the service can be down for hours while we build a clean one. Going back to the previous release can switch off checks that the new one had tightened, and one person can decide that. | MV14, MV16 |
| H47 | Our logs hold ids instead of names. Someone with both our logs and our database can match them. Our checks for this cover the paths that our tests run. | O1 to O3 |

### 8.7 Until the external review is finished

| No. | Statement | True because |
| --- | --- | --- |
| H42 | Outside cryptographers have reviewed the specification of our cryptography. Their review of the whole design is not finished yet. Until it is, our hosted service is a free beta. Do not store real production secrets in it. | SY17. Removed when ADR gate 9 passes, and replaced by a link to the report |

### 8.8 Never claimed

- **Zero knowledge.** The server sees plaintext during requests.
- **"We cannot access your data"** or **"staff cannot read".** Both are false at GA.
- **Post-quantum protection of the whole path.** Once the evidence for it exists, we may say that Sealed keys are wrapped with hybrid post-quantum encryption. The claim must also name what is outside it: classical TLS where a client or org allows it, the hosted service's public certificate, which is classical and is what vouches for responses, hops to outside systems (key services, adapters, identity providers), and Standard orgs, which are self-hosted only (CH9, DEC-23).
- **Keys as an access control between tenants.** Isolation is authorization first. In a Sealed org, keys add a second, independent requirement on values.

**Approved short wording, unchanged:** "sealed at rest; we store no key that opens your secret values, except for environments you enable or have enabled for unattended sync or workload identity, and the destination credentials you give us for them". The exception may not be dropped.

**Checked against the design, 2026-12-22.** These proposed sentences were not true and are changed here:

- SC9 said every hosted deploy needs two people. Its own emergency path is an exception, so H10 names it.
- The older text said a captured transit message opens "at any later time". K4 limits that to about 3 hours, so H16 says so.
- The proposed fallback sentence said a hostile dependency can ask for your passkey again and derive your member key. KC8's fallback uses no passkey output, so H14B says what it can do instead.
- H17 and H19 claimed slightly more than the protocol draft gives. The owner accepted one addition to H17 and two to H19 on 2026-12-22.
- An early draft of the routing ticket said Hikyo's clients withstand a domain takeover. They protect only what is in the envelope, so H21 says what a relay still sees.

H1 to H55 describe the finished design, except H42, which holds only until gate 9 passes, and H48, which holds until the handover in SY19. The numbers are labels, not an order. Until each part ships and passes its gate, the matching sentence must not be used.

## 9. Undecided, and not verified

### 9.1 Waiting for the owner

- Everything in the [owner confirmation list](./hosted-ga-owner-confirmations.md) that has no answer yet.
- **The person who can reach one of the owner's escrow shares of each key (SY19).** The owner accepted that there must be one, without close ties to the co-approver. The person is not chosen. Nor is it settled how a restore, which needs the owner's signature (RB7), can finish when the owner cannot act.
- **The passkey test** (section 3.3). It picks branch A, branch A without confirmations, or branch B. W8 cannot finish without it.
- **Does one region alone count as GA?** Nobody has verified that either country has all the suppliers of section 4.7. For the Netherlands, no second provider with write-once storage in the country has been found yet (HA11). For Germany, the three-zone site, the evidence store and the restore site are unchecked. A region that lacks one of them waits.
- **One on-call rota or two?** The person who declares incidents (BR4) and the deputy for vulnerability reports (CR3) could share one. Nobody has decided it.
- **What happens when the co-approver cannot be reached?** Deploys have an emergency path (SC1). A restore (RB7) has none, so the 4-hour restore target depends on one person. The reserve of SY31 does not solve that by itself. Their only fixed duty is to sign for a replacement, and the keys for a restore are pinned separately (RB8). Recommended: let the reserve hold a key for a restore too. A backup for restores before the first outside org stays a goal.
- **The reserve co-approver (SY31).** Required before the first paying customer. Nobody is chosen yet.
- **The hosted domain name.** Permanent once the first passkey exists.

### 9.2 Settled in the protocol specification (W1)

The [draft Sealed protocol specification](./sealed-protocol.md#2-the-open-points-of-section-92-answered) answers each point below under delegation. The owner accepted the answers on 2026-12-22 as a working draft, not as an approval to build on them. Outside cryptographers have not reviewed them and may still change them.

- Format of the signed org policy and the roster (SY2), and of the environment record and org checkpoint.
- Signing state changes while an org is cut off (SY13), and whether a client can verify BD8 signatures.
- How a federated token travels in the envelope (SY1).
- Whether the server's own row and checkpoint signatures (BD8) are a symmetric MAC or a hybrid signature.
- Whether Rekor accepts ML-DSA (SY6).
- Where an app reload leaves an unlocked key origin: prompt again, or store the unlocked state for the 8 hours.

### 9.3 Settled in the implementation ticket

- Who may withdraw a pending schema change in a Sealed org, whether it expires, and whether a key holder of the environment may refuse it. DU17 refuses writes while the change does not fit the values, so without an answer a member who may edit the schema, but holds no keys, can stop writes there for as long as they like. Answer this before the amendments to hosted-service and schema-model are final.
- The admission check and its fence (LT12), and the same-org write queue (LT8).
- **Hikyo's own key rotation per incident class.** The tickets decide what customers rotate. None decides when Hikyo rotates the root key, master key, org keys, epoch keys, instance signing key and database credentials. W9 writes that runbook, and the owner approves it.
- **A final evidence store entry for a deleted org**, so that the store never treats it as missing and alerts (OL14 with RB8).
- Where the billing service's code lives, and on which stack. It is not part of this repository's core (MB1). The owner chooses the payment provider.
- Metrics for finalize and abort, standby count, replication lag, age of the last archived log, and lease age (HA, MV).
- Deleting an org removes environments bound to adapters. That depends on the answer to [Adapter-bound environments and projects cannot be deleted][t1525] (OL14).
- An org-qualified address for the OIDC lifecycle endpoint (SS19).
- Whether a sign-in through an org's own provider passes the check that personal values need before a reveal.
- How an existing user creates a second org under SA1's rules.
- A metadata export of members and grants, which OL9 promises and nothing provides yet.

### 9.4 Open questions of the hosted-service ADR

| Item | State |
| --- | --- |
| 1. PostgreSQL row-level security | **Decided on 2026-12-22 and built.** Seven sensitive tables, after the database role split ([tenant-isolation amendment](../adr/tenant-isolation.md#amendment-row-level-security-as-a-second-layer)). It is not a GA gate |
| 2. A sync path the customer runs | **Still open.** Not GA |
| 3. Identity providers per org | Answered by SS1 to SS28 |
| 4. Unlocking in the browser | Answered by KC8, pending the passkey test |

### 9.5 Not verified

- Decrypt logs per key, purge time and rate limits at OVHcloud and Scaleway (BD9, KS12, LT20).
- Write-once storage that the account owner cannot shorten, at the candidate EU companies (BD7).
- Whether CloudNativePG can encrypt before upload and never take volume snapshots (HA12, HA16).
- Whether either country has every supplier in section 4.7, and whether the custody providers can cancel a destruction once requested (MB15).
- Whether people notice the stop page or click through it, and how often it appears for honest orgs (SY27).
- How long the signup check takes on a slow phone, and how it works with a screen reader (SY25). Nobody has built or tried it.
- **Whether the Sealed constructions withstand someone who tries to break them.** No attack review has been done. It is part of the outside cryptographers' assignment (SY17).
- What real directories send while a SCIM binding waits for approval, and whether they stop after a refused read (SY28). The owner accepted the rule, to be tested with a real directory.
- Whether a payment provider can give a login that shows only the number and state of an invoice (SY29).
- Commit latency across three zones. Every load number depends on it (LT7), so measure it first.
- Bytes per audit row (AS, LT19).
- **Whether 90 days' public notice, then 30 days and 7 days, is enough when Hikyo closes the service or a region** (OC10). Counsel has not looked at it.
- Whether the co-approver accepts their tasks (GL68), the two confirmations before a shred among them (OC3). The full list is in section 14 of the [gate list](./hosted-ga-gates.md#14-the-co-approvers-tasks).
- Whether the rule of SY31 can be got around on an unmodified client. It was worked out on paper only.
- Every legal reading in this set. None is legal advice, and no lawyer has reviewed it.

## 10. Build order

Each package becomes one or more tickets after this document merges. "Needs" lists what must be finished first. The [amendments](./hosted-ga-amendments.md) column names the ADRs whose amendment must be locked before the code ships in a release.

| Package | Builds | Needs | Amendments |
| --- | --- | --- | --- |
| **W0** Governance | The change to GOVERNANCE.md, then the amendment set. Also the CI check on security claims in customer text (G5, G11) | None | oss-mechanics |
| **W1** Sealed protocol specification | Formats, labels, signatures, epochs, org policy. The request to an external cryptographic reviewer goes out beside it (G3, G13). Finished when they have reviewed it (SY17, part 1) | None. Writing it can start now. The owner chooses and pays the reviewers | hosted-service, encryption-model |
| **W2** Declared pairs and audit order | MV admission first, shipped by full stop. Then AO in two releases | None to write the code. **Releasing** it waits for M1. The answer on AS11 changes the order table | audit-model, signed-upgrade-compatibility |
| **W3** Region infrastructure | Three-zone cluster, PostgreSQL, backups, image admission (SC3), deployment log, hybrid edge TLS (CH7, CH8), no CDN for JavaScript (SC2), a production access broker (the service that grants each production session) and its feed | None for the design. Encrypted backups need W4's backup key, and the TLS refusal per org needs W7. Spending needs the owner | hosted-service, ops-spec, stable-workflow-signing |
| **W4** Key hierarchy | Root key custody, escrow, org keys, custody keys, cut-off, shred, epoch keys | W1, W2. The owner opens the custody accounts | encryption-model |
| **W5** Evidence | Audit chain, evidence store, environment records, org checkpoint, floor, restore epoch | W1, W2, W4. The owner opens the evidence store account | audit-model, hosted-service |
| **W6** Member keys on devices | Seed, key store, agent, device transfer, envelope client, the client's memory of the last checkpoint (RB9), desktop | W1. Checking a hosted origin's keys needs W11 | hosted-service, compose-integration, system-architecture, desktop-app |
| **W7** Sealed core | Mode, slots, the signed org policy and its roster (SY2), every refusal of decision 5, personal values, schema adoption, reasons, guided rotation, the web value setting (R4), `hikyo mcp`. Several tickets | W4, W5, W6 | schema-model, flat-model, personal-values, api-cli-surface, mcp-server, machine-identities |
| **W8** Browser keys | Branch A or B | W1, W6, W7, W11 for the hosted domain, the passkey test | hosted-service |
| **W9** Operations | *In the product:* support grants, incidents, lifecycle with the end-of-contract path, erasure ledger, the export of members and grants (OL9), logs and traces. *At the evidence store's provider:* tamper detector, canaries, incident record. These are two tickets at least | W5, W7, W11 for the approver list. The non-payment path is not part of W9: W12 adds it | audit-model, permission-model, incident-containment, ops-spec |
| **W10** Sign-in per org | Org-bound OIDC, SAML and SCIM, session set, reach, and the two rules of SY28 | W7 (signed org policy) | human-auth, saml-sp, scim-provisioning |
| **W11** Addresses | Hosted domain, instance signing key, instance record, approver list with the rule of SY31, client checks, front page. Org names, the stop page and the refused names (SY27). [Domain proof](https://github.com/Hikyo-Org/Hikyo/issues/2144) is a ticket of its own, without a milestone | W1. The part on org names needs nothing first. Buying the domain needs the owner | hosted-service, k8s-integration, multi-instance. For org names: tenant-isolation, audit-model, human-auth |
| **W12** Limits and contracts | Limits, fetch units, audit allowance, usage, the owner's capacity alerts (SY22), hoster connection, the non-payment path on W9's lifecycle, signup with its check and the cap per inbox (SY25, SY26), DPA acceptance, contacts, sub-processor notices and objections (DP6). The billing service is a ticket of its own, needed for M3 only | W2, W9, W11 | hosted-service, permission-model, human-auth, mvp-boundary |
| **W13** Import | The `hikyo` source | W7, W11, W12 for the limits check | import-paths |
| **W14** Unattended access | Instance slots, federation, adapters in Sealed orgs | W7, W9. It ships only after ADR gate 10, its own acceptance test | hosted-service, machine-identities |
| **W15** Company and law | BV, counsel, DPA, CRA duties, named people | None. Only the owner can do most of it | oss-mechanics |
| **W16** Proof | *For M2:* the drills in the M2 rows of the gate list, and the outside penetration test (GL178). *For M3:* load test, upgrade test, zone and site drills, gate 9 closed. Two tickets at least | For M2: W1 to W12 without the billing service. For M3: all of W12 | none |

**Start now, in parallel:** W0's CI check, W1, the code of W2, the design part of W3, and W15. **Longest chain:** W1 with its outside review, and W2, then W4, W5, W7, W9, W12, W16. No package that changes a locked rule can be **released** before M1, which is mid-January 2027 at the earliest.

**Release order that must not change:**

1. The first release that understands declared pairs, by full stop.
2. The audit change: N, finalized, then N+1. N switches exports to positions at its finalize step, so it needs release 1 (MV1). A GA instance starts at N+1 or later (LT4).
3. The first Sealed release, after N is finalized, because the chain heads in the evidence store come from the new appender. So it is N+1 at the earliest. It is finalized before any Sealed org exists.
4. Org names that are not unique, with the stop page and the refused names (SY27), before signup opens on a hosted instance.

## 11. After GA

Attested unsealer with its release log, waiting period and no-shell image (R2, addendum 2). It supports AMD SEV-SNP and Intel TDX from the start, still works without either, and never lets a client silently accept less than the org expects ([hardware research][t1343]). A witnessed log per org (RB11). Customer-held custody keys (KS1). Restore of one org (OL5). A standby at SY4's restore site, then a tighter availability target, then dedicated instances (HA17). Cheaper storage for old audit rows (AS10). An optional signing-key pin for self-hosted instances (IR13). A maximum sign-in age per org (SS17). An org setting for the unlock window (KC11).

## 12. How the amendments get locked

Nothing in this pull request edits a locked ADR, reopens a ticket or posts a notice. The later sequence is:

1. This set freezes when this document is handed to the owner (G10). The owner's answers to the confirmation list may still change it. Each change gets its own review, so answer before the amendment pull requests open where possible. The answers of 2026-12-22 and 2026-12-23 (section 3.4), in four rounds, are such a change, and the amendment proposals say which of them they touch.
2. The governance change merges. Its public notice closes on 2027-01-05 at 00:00 UTC, so not before that. No GA amendment may lock earlier (G6). It merges by a deviation that is disclosed in its own record (G18): today's rule asks for a kind of review that is no longer available.
3. Each ADR's originating ticket is reopened, and each ADR gets **one** amendment pull request.
4. The set is reviewed together. The hosted-service ADR is reviewed as a whole, which replaces its earlier waiver (G8). A weakening amendment must update the honest statement in the same change (G2). That statement lives in the hosted-service ADR, so every other weakening pull request names the sentences (H numbers) it depends on, and the whole set locks together (SY21†).
5. One public notice of 14 days covers the set, linked from each ticket. This cannot be waived for a weakening amendment (G2).
6. Every substantive objection is answered in the record. Then the set locks.

An amendment added after the freeze gets its own review. It restarts the notice only if it is weakening (G10). A change to a proposal that could alter its class is classified again by a reviewer.

## 13. Research behind the decisions

These files record what was found on the date in each file. They are evidence, not decisions, and later tickets changed some of their recommendations.

| Topic | File |
| --- | --- |
| Gaps before GA, the starting brief | [hosted-ga-goldfish-brief.md](../research/hosted-ga-goldfish-brief.md) |
| Key services and customer-held keys | [hosted-key-custody.md](../research/hosted-key-custody.md) |
| How comparable products isolate tenants | [hosted-peer-isolation.md](../research/hosted-peer-isolation.md) |
| GDPR duties | [hosted-gdpr.md](../research/hosted-gdpr.md) |
| Forward secrecy for transit keys | [hosted-transit-forward-secrecy.md](../research/hosted-transit-forward-secrecy.md) |
| Decryption on the client and confidential computing | [hosted-client-side-and-confidential-computing.md](../research/hosted-client-side-and-confidential-computing.md) |
| PostgreSQL under many tenants | [hosted-postgres-contention.md](../research/hosted-postgres-contention.md) |
| Sign-in per org | [hosted-per-org-sso.md](../research/hosted-per-org-sso.md) |
| Regions | [hosted-multi-region.md](../research/hosted-multi-region.md) |
| Cause of the audit serialization failures | [hosted-serializable-audit-failures.md](../research/hosted-serializable-audit-failures.md) |
| Rollback of sealed state | [hosted-sealed-rollback.md](../research/hosted-sealed-rollback.md) |
| Trusted execution on several providers | [hosted-provider-agnostic-tees.md](../research/hosted-provider-agnostic-tees.md) |
| CRA and NIS2 | [hosted-cra-nis2.md](../research/hosted-cra-nis2.md) |
| DPA and sub-processor list. **Draft for counsel, no legal review** | [hosted-dpa-content.md](../research/hosted-dpa-content.md) |

<!-- links -->

[p2057]: https://github.com/Hikyo-Org/Hikyo/pull/2057
[r1311]: https://github.com/Hikyo-Org/Hikyo/issues/1311#issuecomment-6852241615
[r1312]: https://github.com/Hikyo-Org/Hikyo/issues/1312#issuecomment-6836284774
[r1312a1]: https://github.com/Hikyo-Org/Hikyo/issues/1312#issuecomment-6836446262
[r1312a2]: https://github.com/Hikyo-Org/Hikyo/issues/1312#issuecomment-6839230200
[r1314]: https://github.com/Hikyo-Org/Hikyo/issues/1314#issuecomment-6852355549
[r1315]: https://github.com/Hikyo-Org/Hikyo/issues/1315#issuecomment-6852869910
[r1316]: https://github.com/Hikyo-Org/Hikyo/issues/1316#issuecomment-6848086025
[r1317]: https://github.com/Hikyo-Org/Hikyo/issues/1317#issuecomment-6956469981
[r1318]: https://github.com/Hikyo-Org/Hikyo/issues/1318#issuecomment-7218866691
[r1318b16]: https://github.com/Hikyo-Org/Hikyo/issues/1318#issuecomment-7477188659
[r1319]: https://github.com/Hikyo-Org/Hikyo/issues/1319#issuecomment-6983565869
[r1320]: https://github.com/Hikyo-Org/Hikyo/issues/1320#issuecomment-7225622780
[r1321]: https://github.com/Hikyo-Org/Hikyo/issues/1321#issuecomment-7221855580
[r1321a]: https://github.com/Hikyo-Org/Hikyo/issues/1321#issuecomment-7374545407
[r1322]: https://github.com/Hikyo-Org/Hikyo/issues/1322#issuecomment-7218683979
[r1323]: https://github.com/Hikyo-Org/Hikyo/issues/1323#issuecomment-7218539378
[r1324]: https://github.com/Hikyo-Org/Hikyo/issues/1324#issuecomment-7929877381
[r1325]: https://github.com/Hikyo-Org/Hikyo/issues/1325#issuecomment-7479869255
[r1326]: https://github.com/Hikyo-Org/Hikyo/issues/1326#issuecomment-7218686545
[r1327]: https://github.com/Hikyo-Org/Hikyo/issues/1327#issuecomment-7225668252
[r1328]: https://github.com/Hikyo-Org/Hikyo/issues/1328#issuecomment-7929946361
[r1329]: https://github.com/Hikyo-Org/Hikyo/issues/1329#issuecomment-7478054935
[r1330]: https://github.com/Hikyo-Org/Hikyo/issues/1330#issuecomment-6971877865
[r1331]: https://github.com/Hikyo-Org/Hikyo/issues/1331#issuecomment-7218738089
[r1331a]: https://github.com/Hikyo-Org/Hikyo/issues/1331#issuecomment-7225634591
[r1332]: https://github.com/Hikyo-Org/Hikyo/issues/1332#issuecomment-6983658828
[r1333]: https://github.com/Hikyo-Org/Hikyo/issues/1333#issuecomment-7218717925
[r1333e1]: https://github.com/Hikyo-Org/Hikyo/issues/1333#issuecomment-7478032490
[r1333e2]: https://github.com/Hikyo-Org/Hikyo/issues/1333#issuecomment-7479804401
[r1334]: https://github.com/Hikyo-Org/Hikyo/issues/1334#issuecomment-7375657060
[r1339]: https://github.com/Hikyo-Org/Hikyo/issues/1339#issuecomment-6983576044
[r1345]: https://github.com/Hikyo-Org/Hikyo/issues/1345#issuecomment-6983566826
[r1431]: https://github.com/Hikyo-Org/Hikyo/issues/1431#issuecomment-7218722814
[r1613]: https://github.com/Hikyo-Org/Hikyo/issues/1613#issuecomment-7930019888
[r1614]: https://github.com/Hikyo-Org/Hikyo/issues/1614#issuecomment-7930880681
[r1619]: https://github.com/Hikyo-Org/Hikyo/issues/1619#issuecomment-7657333390
[r1620]: https://github.com/Hikyo-Org/Hikyo/issues/1620#issuecomment-7930155929
[r1621]: https://github.com/Hikyo-Org/Hikyo/issues/1621#issuecomment-7930292598
[r2053]: https://github.com/Hikyo-Org/Hikyo/issues/2053#issuecomment-7930452048
[r2058]: https://github.com/Hikyo-Org/Hikyo/issues/2058#issuecomment-7930938281
[t1301]: https://github.com/Hikyo-Org/Hikyo/issues/1301
[t1335]: https://github.com/Hikyo-Org/Hikyo/issues/1335
[t1343]: https://github.com/Hikyo-Org/Hikyo/issues/1343
[t1525]: https://github.com/Hikyo-Org/Hikyo/issues/1525
[t1614]: https://github.com/Hikyo-Org/Hikyo/issues/1614
