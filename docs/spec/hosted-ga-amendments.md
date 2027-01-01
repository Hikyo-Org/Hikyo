# Hosted service GA: amendment proposals

Status: **proposals, 2026-12-22. No locked ADR has been changed by this set.** They belong to the [GA specification](./hosted-ga.md). Section 12 there describes how they get locked: the governance change first, then one pull request per ADR, reviewed as a set, with one 14-day public notice.

## How to read this

- **One proposal per ADR.** Each names the ADR's originating ticket, the decisions behind the change, who decided them, the text now, and the proposed text. Codes such as KS1 link to their resolution in [section 3 of the specification](./hosted-ga.md#3-decision-index).
- **Who decided.** Decisions with codes MB, IR, SA, LT, DP, IM, AS and SY were made **under delegation and await owner confirmation**. So were the corrections in the addendum of the sign-in ticket (SS1, SS5, SS6 and SS20 as corrected, except that the owner decided on 2026-12-31 that access given by hand goes too). All other codes were decided by the owner. A dagger (†) marks a change that rests on an unconfirmed decision. On 2026-12-22 the owner [answered a number of points](./hosted-ga.md#34-answered-by-the-owner-on-2026-12-22), in three rounds, and separately on org names (OC7). On 2026-12-23 the owner accepted four more as recommended (OC2, OC3, OC4 and OC10). They are worked in, with "owner" beside the part that the owner decided. The details around it keep their dagger. SY1 and SY13 are confirmed and have none. IR11†, IR12† and SY6† keep theirs for their details. The owner also decided who signs an approver list that replaces a co-approver (CQ1, SY31).
- **Classification.** Under the governance proposal (G2, G9), an amendment is **weakening** if it reduces a customer protection. It starts as weakening when it touches the honest statement, an acceptance gate, a refusal, or a control behind one of the five hard requirements. The author does not classify. The proposal asks for a reviewer of a different model, with fresh context, who gives the reason (G7, G9). The [procedure in force](../../GOVERNANCE.md#amendment-procedure) allows the reviewer to be the same model as the author. All 27 start as weakening. That is only the default until the review, and the line "Why it starts as weakening" in each proposal explains the default. The class that counts is the one in the "Reviewer" column: 20 are weakening and 7 are not. "Reviewer" in the table is the finding of `claude-opus-5-5`, in the third and last round. The author was `claude-opus-5-6`. Both are from the same company, so no cross-provider review ran. That reviewer read the text as it stood just before the last corrections. Those corrections state more of what a proposal gives up, or correct a fact, and none was meant to change a class. No reviewer has read them. In row 6 a clause that rested on a wrong sentence is left out of the reason. A later change to a proposal needs a new classification if it could alter the class.
- **Classified again.** The owner's answers changed proposals 1, 2, 3, 4, 6, 8 and 12. All seven were weakening before. A fresh reviewer (`claude-opus-5-5`, high effort, 2026-12-22) classified them again: **all seven are still weakening**. The new reasons are that one person can rebuild both keys alone (1, 2, 3 and 8) and that an objection does not stop a new sub-processor (1). Holding back the org-name text took one reason away from proposal 4, and its support grant still makes it weakening. Nothing that the answers added to 6 and 12 weakens anything, and their older reasons stand. The changed rows of section 28 (social sign-in and the glossary) are not weakening. The reviewer is of the same provider as the author, and the set review under G7 still has to confirm the classes.
- **Classified a third time.** The second round of answers changed the substance of proposals 1, 2, 3, 6, 8, 12 and 14. Another fresh reviewer (`claude-opus-5-5`, high effort, 2026-12-22) compared them with the locked ADRs: **all seven are still weakening**, and no class changed. Proposals 1, 2, 3 and 8 have a new reason: the co-approver and someone the owner trusts can rebuild both keys together without the owner. Proposal 1 has another: a request can be used later than 30 seconds by someone who intercepts the connection (H17). In proposal 14, accepting `active:false` takes away part of the old reason. In 6 the older reasons stand. In 12 they stand too: the person who removes the provider confirms, and the org has no say. Proposal 1 now also names the repair after tampering, and 1 and 2 name the data that no checkpoint covers (H19). The reviewer saw no new reason in the H19 gap. The words about the repair were added afterwards, from one of the reviewer's findings. In 11, 17 and 25 only a dagger went. The reviewer is of the same provider as the author, and the set review under G7 still has to confirm the classes.
- **Classified for the org names.** The answer on org names (OC7, SY27) gave 4 and 12 their final text on that subject, and added a row to 6. Another fresh reviewer (`claude-opus-5-5`, high effort, 2026-12-22) classified them, before the third classification above was merged in: **all three are weakening**. In proposal 4 the org-name text is a weakening of its own, beside the support grant: today the database refuses a second org with the same name. In proposal 6 the new row is a small one of its own: the org's admins do not see a request that the stop page refused. So 6 has a new reason, beside the older ones named above. In proposal 12 the org-name text adds none, and the older reasons stand. In section 28 the social sign-in row is now weakening, as in proposal 4, and the email invitations row is not. Small corrections followed that no reviewer had read when this was written, among them the rule for an inviter without a verified address. None was meant to change a class. A last reviewer of the same kind read the text after the merge and confirmed every class above. That text still hid an org's name from the outside co-approver. The owner then decided that they may see it, which changed 2 and took that text out of 3 and 6. A reviewer of that change found that 2, 3 and 6 are still weakening, and that it adds a reason to 2. The owner then also decided who may invite by email. That gave 12 two rows, on the inviter's address and on the mail that confirms it, and changed the email invitations row in section 28. One more reviewer of the same kind found that 12 is still weakening for its older reasons, and that neither new row nor the email invitations row is. For the second row that holds because an address confirmed with only an org's own sign-in counts only for that org, a limit that this reviewer asked for. The exception for that page in "Sessions and assurance" and the mail limits in 8 were added after that. The reviewer is of the same provider as the author, and the set review under G7 still has to confirm the classes.
- **Classified a fourth time.** The third round of answers changed the text of proposals 1, 2, 3, 4, 6, 12, 14, 15, 17 and 18, and the glossary row in section 28. Another fresh reviewer (`claude-opus-5-5`, high effort, 2026-12-22) compared them with the locked ADRs: **no class changed**, and the change adds no reason to any of them. The rule on replacing a co-approver (SY31) adds a control that the ADRs do not have today. Its last resort and a former co-approver's or reserve's key only limit that new control. The new sentence in H19 describes a gap in tamper protection that is itself new. HPKE and the transit envelope are already in the hosted-service ADR's supersession register, and the rejection of HPKE as a backup container stands. Corrections from that review and from two reviews of the whole change were added afterwards. They state more of what the new rule does not stop, and none was meant to change a class. The reviewer is of the same provider as the author, and the set review under G7 still has to confirm the classes.
- **Classified a fifth time.** The answers of 2026-12-23 (OC2, OC3, OC4 and OC10) changed proposal 1 only, in 1.6 and 1.14. A fresh reviewer (`claude-opus-5-5`, high effort, 2026-12-23) found that it is **still weakening** for its older reasons, and that this change adds none: today an instance-scope grant can delete a Sealed org without a notice, a quorum or a second person. The reviewer is of the same provider as the author, and the set review under G7 still has to confirm the class.
- **The five hard requirements** are listed in the governance change. (1) Orgs on a shared instance are isolated cryptographically as well as by authorization, with no single key whose loss or leak affects every org. (2) Org owners control their own keys and who may help them. (3) The hoster helps an org only after its owner approves, and access to values is visible and auditable. That is the form for GA without a trusted execution environment, set by addendum 2. The text of the governance change says "can never read its secrets". (4) Leaked data is unusable, through external key custody, a cut-off per org and tripwires. (5) The hoster assumes supply-chain compromise, theft of the full datastore and backups, and insider access.
- **Quotes.** Text in quotation marks under "Now" is copied from the ADR as it stands at the head of `dev` on 2026-12-22.
- **Leaked tokens are kept apart.** The owner decided on 2026-12-23 how leaked tokens are handled. That text is in [section 7 of its own proposal](./leaked-token-intake-proposal.md#7-proposed-amendment-text), not below. Whoever opens the amendment pull requests adds its rows to proposals 1, 4, 5, 6, 8, 11, 14 and 15. The secret-scanning and developer-credentials ADRs are not among the 27, so each needs a pull request more. The rows have no counting class yet: the only review that classified them (`claude-opus-5-6`, the same model as the author) read the proposal, not the text that the amendment pull requests will lock.

## Overview

| No. | ADR | Originating ticket | Reviewer | Reason |
| --- | --- | --- | --- | --- |
| 1 | [hosted-service](../adr/hosted-service.md) | None recorded. The ADR arrived in pull request [1202][p1202] | **Weakening** | Drops the refusal of schema changes made without every key. Widens what the hoster can do and see. Serves for an hour without custody or the evidence store. Withdraws the restore of one org, also as a repair after tampering. One person can rebuild the root key and the backup key alone, and the co-approver and someone the owner trusts can do so together without the owner. The corrected retry lets someone who intercepts the connection use a request after the 30 seconds (H17). A customer's objection does not stop a new sub-processor. Replaces the honest statement |
| 2 | [threat-model](../adr/threat-model.md) | [8][t8] | **Weakening** | Fetches turned away under the audit allowance are counted per caller, not logged with the token's identity. The backup key moves to the same key service that wraps the root key. One person can rebuild both keys from their escrow, and so can the co-approver together with someone the owner trusts. The co-approver can read the names of customers' orgs, also after an org is deleted, until the entry expires |
| 3 | [encryption-model](../adr/encryption-model.md) | [14][t14] | **Weakening** | Each org key rests on two outside custody keys, with no fallback copy. Losing both, or one person who controls both accounts, destroys the org and its backups. The ADR rejected that dependency. One person holds enough escrow shares to rebuild both the root key and the backup key, and the co-approver and someone the owner trusts together can reach enough too |
| 4 | [tenant-isolation](../adr/tenant-isolation.md) | [23][t23] | **Weakening** | A support grant lets someone at instance scope read chosen org metadata. Org names stop being unique, so an exact copy of a customer's name becomes possible, and the stop page protects only people who are already in the copied org. The check for that page reads one person's grants in other orgs |
| 5 | [permission-model](../adr/permission-model.md) | [15][t15] | **Weakening** | A machine gets an instance capability that can suspend an org for billing. One person can suspend up to five orgs a day for abuse |
| 6 | [audit-model](../adr/audit-model.md) | [24][t24] | **Weakening** | Requests turned away under the audit allowance are only counted. An hourly event names just the 50 busiest callers. A request that the stop page refuses does not appear in the org's own trail |
| 7 | [signed-upgrade-compatibility](../adr/signed-upgrade-compatibility.md) | [638][t638] | **Weakening** | Admission accepts two releases. The expand step skips durable maintenance. A migration from an aborted release stays accepted, even when that release was revoked as hostile |
| 8 | [ops-spec](../adr/ops-spec.md) | [32][t32] | **Weakening** | Hosts the backup key at the same key service as the root key, and lets one person, or the co-approver together with someone the owner trusts, rebuild both from their escrow. That weakens the separate custody of the two keys that open the instance's own configuration in a backup. No customer org there is Standard. Lets self-hosters change rate limits that are fixed today |
| 9 | [schema-model](../adr/schema-model.md) | [12][t12] | **Weakening** | Someone without keys can queue a schema change, a declassify or delete included. A key holder's next use of the environment then applies it |
| 10 | [flat-model](../adr/flat-model.md) | [40][t40] | **Weakening** | Environments of one project can sit on different schema generations, so a stricter classification can stay unapplied |
| 11 | [machine-identities](../adr/machine-identities.md) | [17][t17] | **Weakening** | Fetches turned away under the allowance lose their own durable record. An instance-owned machine without multi-factor sign-in is added |
| 12 | [human-auth](../adr/human-auth.md) | [16][t16] | **Weakening** | Removing an instance provider deletes accounts left without a login, those of key holders included. For key holders in a Sealed org the person who removes it confirms first, and the org has no say. Linking, or removing a provider, can leave an environment with fewer than two key holders |
| 13 | [saml-sp](../adr/saml-sp.md) | [37][t37] | Not weakening | Uniqueness relaxes only for org-bound providers, whose identities reach only their own org. Instance providers keep today's rule. Pin changes end sign-ins, which adds a control |
| 14 | [scim-provisioning](../adr/scim-provisioning.md) | [38][t38] | **Weakening** | A SCIM `DELETE` can remove an account. Until an instance admin approves an existing binding, it accepts only a plain `active:false`, so someone removed by a `DELETE` or a group change keeps access until then |
| 15 | [api-cli-surface](../adr/api-cli-surface.md) | [25][t25] | Not weakening | Reasons appear only after authorization. A retry needs that nothing was applied. Hosted origins get one more check, and a new approver list needs one more signature. The rest adds commands and refusals |
| 16 | [import-paths](../adr/import-paths.md) | [34][t34] | **Weakening** | Keys imported from another Hikyo org keep their old classification instead of arriving as `secret` |
| 17 | [k8s-integration](../adr/k8s-integration.md) | [19][t19] | Not weakening | Both rows add refusals |
| 18 | [desktop-app](../adr/desktop-app.md) | [1215][t1215], still open | **Weakening** | The app may keep member keys in the operating system's key store for 8 hours. Today it holds no keyring |
| 19 | [multi-instance](../adr/multi-instance.md) | [35][t35] | Not weakening | It only removes reach between hosted instances |
| 20 | [incident-containment](../adr/incident-containment.md) | [1039][t1039], still open | **Weakening** | On-call alone can stop a Sealed org's writes until it rotates. That is a hoster action that decision 6 does not list |
| 21 | [oss-mechanics](../adr/oss-mechanics.md) | [33][t33], still open | Not weakening | These rows add patches, end dates, an equal email channel and legal duties. Today only the latest minor is supported. The governance change itself is weakening, and has its own notice |
| 22 | [personal-values](../adr/personal-values.md) | [1235][t1235] is the implementation ticket. The ADR says a reopening is still owed | **Weakening** | A personal value that no current key opens is deleted at once, not after 14 days. Project rotation and shred do not cover it |
| 23 | [mvp-boundary](../adr/mvp-boundary.md) | [26][t26] | **Weakening** | It narrows the rule against billing hooks, so usage counts and a billing suspension can enter the core. It touches the conformance gate for self-hosters |
| 24 | [stable-workflow-signing](../adr/stable-workflow-signing.md) | None confirmed. Added in pull request [714][p714] | Not weakening | Under the locked text one maintainer approves everything. This adds a two-person hosted deploy and signing before the push. The emergency, abort and revocation paths for one person relax only that new rule, and proposal 1 carries them as weakening |
| 25 | [mcp-server](../adr/mcp-server.md) | [627][t627] | Not weakening | `hikyo mcp` holds nothing the client did not already hold. Sealed orgs gain a refusal of raw tokens. The rejection had no stated security reason |
| 26 | [compose-integration](../adr/compose-integration.md) | [18][t18] | **Weakening** | Reverses the rule against a resident client agent. Any process running as that user can use unlocked member keys for up to 8 hours |
| 27 | [system-architecture](../adr/system-architecture.md) | [22][t22] | **Weakening** | Same as 26 |

Section 28 lists changes to text that is not a locked ADR. ADRs 1 and 24 have no originating ticket, so the owner needs to open one for each before the amendment pull request.

## 1. hosted-service

**Decisions:** almost all of the set. **Why it starts as weakening:** it touches the honest statement, the gates, refusals and decision 6.

### 1.1 Introduction and decision 1 (topology)

| Now | Proposed |
| --- | --- |
| "Billing remains undecided, and stays out of the core." | Billing stays out of the core. The core has no plan, price, invoice, payment or outbound call to a billing system. A separate billing service acts through the hoster connection (decision 7). MB1† |
| "starting with 2 to 3 server nodes on one database cluster" | with at least 3 server nodes, one per zone, sized so that any 2 zones carry peak load, and PostgreSQL as 3 instances, one per zone, where a commit waits for one standby and never falls back to asynchronous. It survives losing a zone without a restore. HA3, HA4, HA6, HA8 |
| "When an instance nears its ceiling" | An instance closes to new orgs when any measured use reaches 50% of what the load test and the restore drill proved, and warns at 35%. The owner is told at 50%, 75%, 85%, 90%, 95% and 100%, with reminders from 90% (owner, SY22†). At a really full volume, every audited operation fails, deliveries included, rather than run without its audit row. HA7, LT11†, AS6 |
| "Directing a new customer to an instance means sending them to that instance's public signup." | Each instance has a permanent origin, `https://<region>-<n>.<hosted domain>`, on a domain used for nothing else: a separate domain, chosen by the owner, whose name is recorded once it is bought (owner, OC1). A static front page lists them and links to their signup. A name is never reused. IR1 to IR5† |
| *absent* | **Region.** A customer chooses a region when creating an org. It is one country and never changes. Org content, audit trails, metadata and member identity stay in it. Backups stay in it. TLS ends only there. Staff with production access and support work from inside the EEA. A company that can see plaintext is an EEA company not subject to non-EEA law. Mail may pass through EEA companies outside the country (DP7†). The evidence store and the detector's copy of contacts stay in it too (RG8). RG1 to RG11 |
| *absent* | **Site loss.** Restore at a named second site in the country, never run by the backup provider, within 4 hours and losing at most 5 minutes. The origin does not change. HA10, IR16†, SY4† |
| *absent* | No dedicated instances and no org moves at GA. HA1, IR15† |
| *absent* | **A region opens** only with, in its own country: a production site with three zones, a different company for backups, an evidence store across several zones that is separate from production and custody, and a named restore site. HA3, HA11, HA15, SY4† |

### 1.2 Decision 2 (protection mode)

| Now | Proposed |
| --- | --- |
| "or writing to the live datastore to forge the mode or a key holder's public key, and waiting for the customer's next write, grant or rotation" | Keep it for someone with **production access**, who can also use the signing keys. Then narrow it for someone who can **only write to the datastore**: the server refuses a row that decides who holds a key, who is an admin, the mode or the org policy unless it is signed and committed to by the org checkpoint. Four things remain open to that person. They can swap the key of a newcomer until an admin compares the fingerprint and signs it. They can put back older state for about 1 minute after a security change and 2 after another. They can do that for up to 1 hour while the evidence store is unreachable. And they can change names, descriptions, schemas and ordinary grants, or put them back, at any time, because no checkpoint covers those, and nobody may notice (H19). BD8, RB2 to RB4, MK3, SY2† |
| "Sealed protects data at rest and against application-level access. It does not stop capture from production or tampering." | Keep, and add: production shell sessions are granted per use, recorded where staff cannot erase them, and shown to every org. Ways into production that are not recorded are listed publicly. R3, R8, BD1, BD14 |
| "A customer who wants a different mode creates a new org and imports, which re-encrypts every value." | Add: an import carries projects, environments, definitions, parameters, protected settings and current values. It moves no credential, member, grant, personal value, old revision or audit trail. Sealing does not reach back to the old instance or its backups. IM1 to IM9† |

### 1.3 Decision 3 (keys and slots)

| Now | Proposed |
| --- | --- |
| "A new tier-3 `sealedSlotKey` with its own purpose, wrapped by the master key, forms the outer layer of every slot." | Each org has its own tier-3 **org key**. It is wrapped by the master key, and that result is wrapped separately by two custody keys at two EU providers. Either opens it. It is the outer layer of every slot, personal slot and adapter credential of that org. K3, KS1, KS9 |
| "Losing it destroys every slot in the instance." | Losing it destroys every slot in that org. Destroying both custody keys does so on purpose, backups included. |
| "To an X25519 public key." and "To the member's X25519 public key." | To a hybrid X25519 and ML-KEM-768 public key (HPKE `MLKEM768-X25519`). A member has one key per org, and nothing that spans orgs reaches the server. CH1, MK1 |
| "The private key is unlocked on the member's device by a passkey PRF or a generated member key" | The key comes from a random seed made on the member's first device, and is held on each enrolled device under the local key store or in a passphrase file. In a browser, a passkey may protect the stored seed but never derives it. KC1, KC5, KC8 |
| *absent* | **Signed org policy.** An allowlist, signed by an org admin's key or a recovery key: the keys that may be key holders, the mode, accepted sign-in methods with provider pins, and from decision 11 the consumers, destinations and issuer bindings. Taking access away needs no signature. An admin confirms a newcomer's fingerprint before signing. R6 as settled in SY2 (owner: OC9 and OC12, † for the details) |
| *absent* | **The key record.** It is created when a member first registers a key, and deleted when their last grant goes. A member replaces their own key with the old key and fresh reauthentication. A member without one shows as "no key yet". MK4 to MK6 |
| "To the member's X25519 public key." | Add: browser cryptography runs as Go code compiled to WASM, not as a separate JavaScript library. CH5 |
| *absent* | **Org checkpoint.** Every write moves a signed checkpoint forward. It commits to each environment's key version, key holder set, slot set, snapshot pointer, rotation-due flag, value rows and pending rows, to a hash of its other key material (transit, SSH CA and digest keys), to every signed security row and to the signed org policy. The server signs it with a key derived from the org key. Whether that is a symmetric MAC or the hybrid signature is settled in the protocol specification. RB2, BD8, SY2†, SY6† |

### 1.4 Decision 4 (decryption during the request)

| Now | Proposed |
| --- | --- |
| "Nothing is cached across requests, shared between nodes or written to the datastore, so nodes stay stateless." | Two things are kept in node memory: the opened org key for at most 60 seconds, or up to 1 hour while neither provider can be reached, dropped at once on a cut-off or a provider refusal, and the org's rollback floor, cached 60 seconds with an in-memory highest value. If both custody providers, or the evidence store, cannot be reached, nodes serve for at most 1 hour and then refuse. No holder key is cached. KS5, KS6, RB2, RB4 |
| "unlocked on the key holder's device" | Add: Hikyo's clients take a holder key only from the local store or `hikyo agent`, never from an environment variable, a flag or a file path, and a member key never reaches CI. KC3, KC6 |

### 1.5 Decision 5 (what a Sealed org does and refuses)

| Now | Proposed |
| --- | --- |
| "**Need keys for every affected environment in one request, or are refused.**" and "**Schema behavior is unchanged.**" | The change is accepted once and each environment adopts it separately. An environment for which the caller presents no key becomes **schema pending** and keeps serving its current snapshot. The next time a key holder presents a key there, or runs `definitions adopt --env`, the server validates and applies it. That key holder does not decide on the change itself, a declassify or delete included. A write to a schema-pending environment applies the pending schema first, in the same request. If existing values fail, the write is refused and the failing keys are listed. Until someone fixes the values or withdraws the change, every key holder's write there is refused, so a member without keys can stop writes there. No decision says who may withdraw a change, whether it expires, or whether a key holder may refuse it. That is settled before this text is final ([specification, section 9.3](./hosted-ga.md#93-settled-in-the-implementation-ticket)). An unattended key holder never adopts. Only a person does. A stricter classification does not reach an environment that nobody adopts. The same holds for key delete, rename, reclassify, declassify and group change. DU5, DU17, DU24, DU25 |
| "Works with a service-account token" (MCP) | Works through the local `hikyo mcp` server, which seals the token. A raw bearer token is refused. R5, SY1 |
| "A restore drill must prove `sealedSlotKey` by opening a sampled slot's outer layer" | Replace that sentence. The rest of the row stays, the canary org and the "unverified" rule included. The drill opens a sampled org through each of its custody keys, rebuilds the root key from its escrow, exercises the restore epoch, and replays the erasure ledger before serving. Backups are encrypted before upload, kept write-once at a different in-country provider, exclude unlogged tables, and are never volume snapshots. The backup key is at the same key service as the root key, but under another account and access policy than the root key, with escrow shares of its own. So one provider holds both. Each escrow has three shares, any two rebuild the key, and the owner holds two of each. **So the owner alone can rebuild both keys** (H48). Someone the owner trusts, other than the co-approver, can reach one of the owner's shares of each key. With the co-approver's shares, those two can rebuild both keys without the owner. A handover of one share of each to a notary or bank is described, without a date (owner, SY19, † for the details). The weekly drill also fires the canaries. K6, KS11, RB7, HA11, HA12, SY19†, OL11, BD10 |
| *absent* | **Personal values.** Work with the owner's member key only. Never through unattended access. The rule of two key holders covers environment keys only. PV1, PV2, PV5, PV6 |
| *absent* | **Values in the web app.** The org chooses at signup whether the web app may show values. A change is recorded and sent to every admin. R4, SY3† |

### 1.6 Decision 6 (the hoster's reach)

| Now | Proposed |
| --- | --- |
| "its existence, plan, limits, usage totals, suspension and deletion" | its existence, limits, usage totals, four content-free abuse signals, suspension, the end-of-contract path, and a lookup from the stored check value of a leaked token to the org id it belongs to. The core does not know a plan. MB2†, SA9†, SA11† |
| "They do not cover its members, projects, environments, keys, names, values, audit trail or settings." | Add two exceptions, both given by the org for this purpose: its security contacts and its privacy contact with the DPA acceptance record. They stay in the org's region. Security contacts are erased once the last deletion receipt is sent. BR2, OL17, DP5†, SY5† |
| "**Support access** is a time-limited support grant approved by an org administrator, and mirrored to the org's audit trail. It conveys no key." | Support access is a read-only, metadata-only grant to one named person. Only the customer starts it. One admin approves with fresh reauthentication and a presented holder key, which must hold a slot or be the creator's registered key (KC4). It lasts 24 hours by default and 72 at most, cannot be renewed, and any admin ends it at once. One is active per org. Every admin is told, and every object opened is in the org's trail. S1 to S14 |
| *absent* | **Two operator roles.** The instance administrator uses the product. The production operator deploys and has production access, which at GA is the owner alone, through access granted per use. Deploying, changing the root key, its policy or a custody key policy, restoring an instance, moving the evidence store, and changing DNS, the registrar, certificates or the front page need two people: the owner and an outside co-approver. Two people may share the co-approver's tasks, and they may work for a firm. The names inside an org, free text and the names of contacts are hidden from them (owner, SY29, † for how). **Replacing a co-approver** needs an approver list signed by all release recovery keys and by a co-approver or the reserve on the version before it. Before the first paying customer, that list names a reserve from outside the owner's circle and the co-approver's firm. Only signatures from keys on the list count for a deploy (owner, SY31, † for the details). The owner alone can also name another one through a new client release. The owner promises to do that only if neither can sign, and to tell every org at least 30 days before. No code enforces either (SY31†). Rebuilding the root key or the backup key from its escrow does **not** need two people: the owner can do that alone (SY19). **Two exceptions,** each published with its reason and reviewed afterwards. The owner alone may deploy an urgent security fix when the co-approver cannot be reached within 4 hours. The owner alone may change the front page when an instance fills up and there is no co-approver (IR5†). Customers cannot pin, delay or veto a release. R1, R3, R8, R9, SC1, SC8, RB7, RB8, IR3† |
| *absent* | **Suspension and contract end.** A billing suspension refuses writes only. An abuse or legal suspension also refuses reads and machine fetches. No suspension refuses a security action. Their rate limit per caller stays. Export and deletion work too, unless a legal order forbids them. Hikyo deletes a Sealed org only through the end-of-contract path: 30 days' notice, cut-off, 7 days, shred. A contract ends for three reasons only: the customer ends it, non-payment, or Hikyo closes the service or a region. One org admin can end it, and any other admin can stop that (owner, OC4). Closing the service or a region ends every contract there, and needs at least 90 days' public notice before the 30 days start (owner, OC10). A legal deletion order starts the same path without a contract end, and may skip the 30 days' notice. The outside co-approver confirms before the cut-off and again before the shred (owner, OC3), signed with their key on the approver list (SY18†). On this path the custody keys stay disabled during the 7 days, and their destruction is requested only after the second confirmation, so the provider's own delay comes on top (†). An invoice for time under an abuse suspension cannot start it. OL2, OL3, OL8, MB12†, MB13†, SA16†, SY18† |
| *absent* | **Abuse.** Only a person can suspend an org for abuse, with a term, evidence and reasons, and a second person hears the appeal. Abuse is not a contract end. An abuse or legal suspension stays in force during a notice. SA12 to SA16† |
| *absent* | **Kill switch.** Any one admin can cut off the org's keys, after fresh reauthentication and with a presented holder key. Two admins, or one with a recovery key, undo it or start a shred, which is final after 7 days. Until then, someone with production access can still turn a cut-off key on or use it. KS2 to KS4, KS12 |
| "publishes to the affected environments are blocked and org administrators are alerted" | Name the channel: email and in the app. A bulk removal gives one alert. SS4, SS13 |
| "Paired remote instances do not see Sealed org names." | Remote pairing is off on hosted instances. IR9† |

### 1.7 Decision 7 (signup and limits)

| Now | Proposed |
| --- | --- |
| "The hosted control plane changes them after a purchase, using a documented instance-scope API." | The billing service changes them through the **hoster connection**, a machine credential that can read usage, set limits, schedule a billing suspension with notice and release it. It cannot set a limit below the hosted defaults or to zero, cannot suspend for abuse, and cannot touch keys. A cut below current use waits 7 days. MB6† |
| "enforced in the write transaction" | Object counts are checked in the write transaction. Rates are charged on a shared counter before it. Storage is checked against a measurement made every few minutes. L3 to L5 |
| "projects, members, environments, keys, service accounts, federation issuers, storage and rates" | Add adapter targets and the **audit allowance**: 100,000 audit rows in any 7 days by default on hosted instances. Over it, each caller is held to their own usual rate. The allowance never refuses a security action, and no row is removed early (owner, OC5). L2, AS1 to AS6† |
| "Instance-wide signup rates become configurable." | Signup needs a verified email address, an accepted DPA and a privacy contact, and passes limits per source network and per inbox, with separate budgets for mail and new orgs. Known throwaway mail domains are refused, and `+alias` addresses are accepted. One inbox can have at most 3 free orgs on an instance (owner, SY26†). Creating an org by email also needs a proof-of-work check that the instance hosts itself (owner, SY25†). Both are general settings that are off by default. A hosted instance with an empty default limit does not open signup. Until counsel clears the transfer annex, customers are in the EEA or a country with an adequacy decision (owner, OC19). SA1 to SA8†, SY25†, SY26†, DP3†, DP5† |

### 1.8 Decision 8 (key loss, removal and restore)

| Now | Proposed |
| --- | --- |
| "The product prompts the org to rotate the environment key and the secrets themselves." | The environment becomes **rotation due**: every write that would seal under the old key version is refused until a key holder rotates. This follows removing a key holder, removing unattended access, replacing a leaked key, a restore, and an incident that exposed the key. RB5, RB6, BR12 |
| "It opens nothing without that instance's `sealedSlotKey`" | It opens nothing without that org's org key |
| "A customer who wants one uses `values export`" | Add: `values export` fills in parameters, so it is a limited offline copy and not a full backup. IM1† |
| "An org-level restore also brings back removed members' slots and retired key versions, so it must prompt rotation." | Remove. GA has no restore of one org. Recovery is an instance restore, signed by two people as a restore epoch, followed by a replay of the erasure ledger. OL5, OL11, RB7 |

### 1.9 Decision 9 (rolling upgrades)

| Now | Proposed |
| --- | --- |
| "Admission accepts the declared pair, not only one exact schema." | At most two releases are admitted, one pair at a time. Finalize closes the pair, and abort returns to the previous release. A gated feature or new stored state turns on only at finalize. A Sealed minimum release is raised once enough new nodes are ready to carry peak load. Old nodes leave the load balancer before the raise (LT13†). The first release that supports pairs arrives by full stop, at least one release before Sealed. MV1 to MV6 |
| *absent* | The admission check costs one database round trip and gives a read no transaction ID. Closing a pair stalls no request for more than 1 second and completes within 60 seconds. Finalize follows a 24-hour soak, or 30 minutes for a security fix. LT12†, LT17† |

### 1.10 Decision 10 (data and audit at scale)

| Now | Proposed |
| --- | --- |
| The first bullet: the tenant trail's commit order becomes per org, with a throughput figure for a lock per org | Writers only insert. One leased appender per trail assigns positions and chain hashes after commit, in an append-only order table. An export's cutoff is a position. The figure is removed, because measurements showed that a lock per org alone brings cross-org failures back. AO1, AO2, AO5 |
| "One org can be exported and restored without affecting the others" | One org can be exported and imported without affecting the others. OL5 |
| *absent* | No row that every request writes may hold its lock while a commit waits for a standby. Nodes reserve the instance budget in blocks. Orgs on default limits share at most half of it. Writes in one org queue. Large publishes do their work before the transaction opens. LT8†, LT10†, SY11† |

### 1.11 Decision 11 (unattended access)

| Now | Proposed |
| --- | --- |
| Adapter credentials are sealed under `sealedSlotKey` | They are sealed under the org key. K3 |
| *absent* | Consumers, destinations and issuer bindings are entries in the signed org policy. Bindings last at most 90 days. An incident or removal makes the environment rotation due. R6, SY2†, DU23, RB5 |
| "It ships after launch, as phase 2. The hosted service may launch without it." | Keep for the first launch. General availability includes it. Map destination, SY15† |

### 1.12 Decision 12 (keys encrypted to the instance)

| Now | Proposed |
| --- | --- |
| "Each epoch's key pair is derived by HKDF from a new tier-3 `holderTransitKey`, wrapped by the master key, with the epoch in the info." | Each epoch's key pair is random, wrapped by the master key, and stored in an unlogged table. It is deleted when epoch e+2 begins. Standbys do not hold that table, and a crash empties it. After a failover the new primary has no epoch keys, so the nodes make new ones there. The KEM is HPKE `MLKEM768-X25519`. A client that meets a missing epoch fetches the key again and retries once. K4, CH1 |
| "**No forward secrecy.** Every epoch key can be derived again from `holderTransitKey`." | A capture can be opened for about 3 hours by someone who also has the live datastore and the root key. After that it cannot be opened from a backup or a logical copy that leaves out that table, as Hikyo's backups must. A dump that does include it keeps the key for as long as the dump exists. The database's own files can keep a deleted key longer, until its deletion is proven to reach them (H16). K4, K6 |
| "or any component terminating TLS, including a CDN, that replaces the published public key" | Each epoch key is signed by the instance signing key. Hikyo's own clients refuse an unsigned key, and refuse any origin under the hosted domain without a valid instance record signed by two people. Those two are on an approver list, and each new version of it needs the signature of a co-approver or the reserve on the version before it (owner, SY31, † for the details). The remaining exposure is browsers, self-hosted instances, and, after the instance signing key is stolen, a client without a minimum sequence, for up to 90 days. A client that has not seen the newest approver list can also be misled by someone with the release recovery keys and a former co-approver's or reserve's key (H10, H21). IR11 to IR14† |
| "The server refuses a timestamp outside a window of 30 seconds." | Add: the refusal carries the server's time, and a client makes one corrected retry. So someone who can intercept the connection may send a false time, hold back the request that follows, and use it later than 30 seconds (H17). DU7 |
| "A raw bearer token stays accepted, so that existing CI keeps working." | A Sealed org refuses a raw service-account token with `envelope_required`. R5, SY1 |
| "MCP clients send the raw token to the server, so decision 12 does not protect MCP traffic." | MCP traffic goes through the local `hikyo mcp` server, which seals. R5, SY1 |

### 1.13 New sections

- **Detection.** BD1 to BD16: chain per org, copies in an evidence store at another EU provider that nobody can shorten, tamper detector there, fixed alerts, canary orgs, honeytokens, opt-in tripwire values, custody log matching, weekly drills, production access feed.
- **Incident response and notification.** BR1 to BR16, with MV14 as the first action on a hostile release, MV15 on the exposure report, and the two classes of SY9†.
- **Supply chain.** SC1 to SC10, the rule that no CDN or edge layer serves or rewrites JavaScript (SC2) among them. The cluster refuses a revoked release as well as an unlisted one (SC3, MV14). The deployment log also holds instance records (IR12†) and each version of the approver list (SY31†), and the raise, finalize, abort and revocation of a release. One deploy approval covers admission, raise and finalize. Abort and revocation need one person (MV14, MV16).
- **Browser keys.** SC6, SC10, KC8 and KC11, in the branch the passkey test selects.
- **DPA and sub-processors.** DP1 to DP12†. A customer can object to a new sub-processor and leave (owner, OC16). Leaving costs no fee, and the change starts after day 30 anyway. An org that wants to be gone first starts deleting itself by day 23, because deleting takes 7 days (SY23†).

### 1.14 The honest statement

Replaced by [section 8 of the specification](./hosted-ga.md#8-the-honest-statement), H1 to H55, with H42 until gate 9 passes. H42 tells people not to store real production secrets in the free beta (owner, OC2). H30 says that one admin can end the contract, and that closing the service or a region ends every contract there. H10 says how the second person can be replaced, and what that does not stop. H48 says that one person can rebuild the root key and the backup key alone, and that the co-approver and someone the owner trusts can do so together. H41 says that repairing one org after tampering can take back every org on the instance. H48-later locks with it and replaces it when the handover of SY19 is complete, so that no second amendment is needed. H52 to H55 carry over four entries that came with weakening amendments to tenant-isolation (#2313), incident-containment (#1590) and human-auth (#1783, #2290). The owner accepted one addition to H17 and two to H19 on 2026-12-22: a request can be held back by someone who intercepts the connection, the time limits do not cover names, descriptions, schemas and ordinary permissions, and a removal can be undone for as long as the evidence store is unreachable. Several of them rest on unconfirmed decisions†. Their source column names the codes. The sentence "Hikyo's documentation and hosted marketing MUST state this, and may not imply more." stays, and gains its source (every claim comes from copy in this repository, G11) and its check (G5).

### 1.15 Rejected alternatives, author resolutions, open items

| Now | Proposed |
| --- | --- |
| "**Signed key holder lists against datastore tampering.**" | Move to adopted, as the signed org policy and the org checkpoint. R6, RB2 |
| "**Confidential VMs as the baseline.**" | Stays rejected for GA. An attested unsealer is a planned upgrade after GA. Addendum 2 |
| Author resolution 8: "Need keys for every affected environment, or are refused." | Each environment adopts the change. DU5 |
| "It stays available to anyone, since an org can have an instance to itself." | It stays available to a self-hoster. Hikyo offers no dedicated hosted instance at GA. HA1 |
| Open items 3 and 4 | Closed by SS1 to SS28 and by KC8 |

### 1.16 Supersession register

- encryption-model row: `sealedSlotKey` becomes the org key with custody keys. `holderTransitKey` becomes stored epoch keys. X25519 becomes the hybrid KEM.
- tenant-isolation row: the entry "No per-org backup" waits for the restore of one org, after GA (OL5).
- audit-model row: the order comes from the order table, not from a commit sequence per org.
- schema-model row: "Nothing." becomes "Atomic publish across environments, for Sealed orgs" (DU5). A flat-model row is added.
- multi-instance row: remotes, pairings and workspace origins are off on hosted instances (IR9†).
- New rows: scim-provisioning, saml-sp, personal-values, desktop-app, compose-integration, import-paths, stable-workflow-signing, incident-containment, mvp-boundary, oss-mechanics.

### 1.17 Acceptance gates

| Gate | Proposed change |
| --- | --- |
| 1 | Add: and every org's outer layer needs a custody key. K6.1, KS11 |
| 2 | Except the metadata read under an approved, active support grant in the scopes the admin ticked. S1 to S14 |
| 3 | Add the database constraints on envelope kind and server-keyed digests, on both engines. MV1 |
| 5 | Name the lint rule, the planted-name scan, the ingress field list and the trace attribute list. O5, O6, O11 |
| 7 | "a declared target" is LT1 to LT8, LT10, LT18, LT19 and LT21†, plus the phase with junk orgs at their audit allowance (AS)† |
| 8 | "a declared error budget" is LT13 to LT17†, at most 60 error-seconds per rollout |
| 9 | The reviewer is an external cryptography firm or named independent cryptographers. "Independent" means no financial stake beyond the fee, a published scope, and freedom to publish disagreement. The scope is what gate 9 names today, plus: org keys, wrapped by the master key and by two custody keys; epoch keys for transit forward secrecy; cut off and shred; the per-org audit chain and its chain heads; rollback protection for Sealed state; and the hybrid holder wraps and org signatures, Hikyo's own signatures (SY6†) included. The review includes an attempt to break the constructions (owner, SY17). A primitive changed after the review is reviewed again. The full report is published, with the resolution of each finding. "Resolved" means fixed, or accepted in public and added to the honest statement. Unfixed findings are held back for at most 90 days. AI review is preparation only. Gate 9 can never be waived, and changing it is a weakening amendment. G3, G4, and both errata |
| 11 | Remove "except a service-account token sent as a raw bearer" and "apart from MCP traffic". Add the retry after a deleted epoch, and that an outdated client gets `client_upgrade_required` with the minimum release. R5, SY1, K4, MV8, DU1 |
| New | Every gate marked "new" in the [gate list](./hosted-ga-gates.md), the check on security claims in copy (G5, G11) among them |

### 1.18 Review record

- "[GOVERNANCE.md](../../GOVERNANCE.md) requires both and has no waiver clause" becomes outdated when the governance change merges. Add a dated note: *GOVERNANCE.md has had a bounded waiver clause since that change. It is not retroactive.*
- The review of the whole ADR under the new rule replaces the 2026-11-04 waiver (G8).

## 2. threat-model

**Ticket:** [8][t8]. **Decisions:** addendum 2, BD12, BD14, K8, KS1, HA12, AS4†, MB6†, SY19, SY27†, SY29†, SY31. **Why it starts as weakening:** it describes what a customer is protected from.

| Now | Proposed |
| --- | --- |
| "the instance operator" is trusted, as narrowed by the hosted-service ADR | For a hosted instance, name two operators. The instance administrator is not trusted with a Sealed org's values. The production operator can still read values in use. Each production shell session is recorded where staff cannot erase it, and is shown to every org and to an outside co-approver. The owner runs both production and the tamper detector |
| *absent* | The co-approver's read access to the evidence store does not show the names inside an org, free text or the names of contacts. SY29 (owner, † for how). It may show an org's name, with the org id beside it. SY27 (owner, † for how) |
| *absent* | New assets: custody keys and their provider accounts, the evidence store account, the instance signing key, the hoster connection's credential†, and the hosted domain† |
| *absent* | New attacker: someone who can write to the datastore but has no key. Tampering is refused or detected, except within the windows in RB3 and RB4, except for swapping a newcomer's key before an admin compares its fingerprint (MK3), except for names, descriptions, schemas and ordinary grants, which no checkpoint covers, and except for a removal made while the evidence store is unreachable, which can be undone until the store is back (H19) |
| *absent* | **Who can replace the co-approver.** The owner cannot do it alone on an unmodified client: a co-approver or the reserve on the older list has to sign the new one. Someone with production access, or who publishes changed client software, gets around that. So does someone with the release recovery keys and a former co-approver's or reserve's key, against a client that has not seen the newer list. The owner alone can also name another one through a new client release. The owner promises to do that only if neither can sign, and to announce it to every org at least 30 days before. No code enforces either. SY31 (owner, † for the details) |
| "every fetch audit-logged with token identity" | Unchanged for every fetch that succeeds. A fetch turned away **because of the audit allowance** is counted per caller instead. An hourly event names the 50 busiest callers and gives one total for the rest. This is weaker than today. AS4† |
| "additionally age-encrypted to a backup identity that is DISTINCT from the root key and stored separately" | Unchanged for self-hosted instances. On hosted instances the backup identity stops being an age identity. It becomes a key at the same key service that wraps the root key, under another account and policy, with escrow shares of its own. So one provider then holds both keys that open the system org in a backup, the only Standard org on a hosted instance. The owner holds two of three shares of each key, so the two keys no longer fail separately if that person is hostile or loses all four places. HA12, SY19 (owner, † for the same key service) |
| *absent* | **The owner alone can rebuild the root key and the backup key** from their escrow, outside the key service, without a log that anyone else sees. With a copy of the database, the root key opens the system org and the signing keys under root custody. It does not open Sealed values. That lasts until a notary or bank takes over a share of each key, for which there is no date. **Two other people can do it together without the owner:** the co-approver, and someone the owner trusts who can reach one of the owner's shares of each key. K8, SY19 (owner) |

## 3. encryption-model

**Ticket:** [14][t14]. **Decisions:** K2 to K8, KS1 to KS12, CH1 to CH6, PV1, HA12, OL4, OL6, MB13†, SY13, SY19, SY25†, SY26†, SY29†, and decision 12 of the hosted-service ADR. **Why it starts as weakening:** it changes key custody and erasure, which serve requirements 1 and 4.

| Now | Proposed |
| --- | --- |
| "**External KMS is interface-reserved, not implemented, in v1.**", and the reason an outside key service was rejected: "it makes the KMS a hard availability dependency for restore" | On hosted instances an EU key service wraps the root key, and two custody keys at two providers wrap each org key. The wrapped-key record gains a provider and a key reference, in a new format version. Self-hosted instances may use the same seam. **What this gives up:** an org key has no fallback copy. If both custody keys are lost or destroyed, the org is lost, backups included. The provider's own delay before it destroys a key is the only brake on someone who controls both accounts. No server starts, and no instance restore runs, while the key service that wraps the root key cannot be reached. An org key copied from a server's memory before both custody keys are destroyed still removes the outer layer of that org's slots in every backup until it expires (H44). K2, KS1, KS4 |
| "Per-project routing through an external KMS is explicitly NOT promised" | Stays true per project. Per-org custody exists for Sealed orgs. |
| § Erasure: key destruction "cannot retroactively protect a backup" | For a hosted Sealed org it does: destroying both custody keys makes the org's **values** and its other sealed data unreadable in every backup, final when the later window closes. Metadata and audit details in a backup are not sealed, and go when the backup expires. At the end of a contract the destruction is requested only after a second confirmation (MB13†). How long a provider keeps a destroyed key in its own backups is not verified. Moving the **root** key to a key service shreds nothing, and that key is kept as long as the oldest backup. KS4, KS12, K6.3 |
| Primitives and envelope kinds | Add to the primitives: **HPKE** (the key schedule of RFC 9180, base mode) from an established implementation, with the hybrid KEM `MLKEM768-X25519` (from an Internet-Draft, CH6), HKDF-SHA256 and ChaCha20-Poly1305. It wraps keys to a holder's public key, seals the transit envelope, and seals audit copies while an org is cut off (SY13). The ADR's rejection of HPKE as a **backup container** stands. Add to the envelope kinds: **the transit envelope**, which carries the holder keys and machine tokens of one request to the instance. It is a message and is never stored. It has a version of its own, and it is not the existing stored kind `transit` (kind byte 8). Also add: hybrid signature `ed25519+mldsa65`, slot kinds, a personal slot kind beside kind 9, unlogged transit epoch keys, a backup key purpose that encrypts backups before upload, at the same key service but under another account and access policy than the root key, with escrow shares of its own (SY19, † for the same key service), and a per-org audit key wrapped by the custody keys. That key seals the personal fields of each audit copy, and also every name that the org gave to something inside it and every free-text field (owner, SY29, † for how). CH1, CH2, PV1, K4, HA12, OL6 |
| "The threat model requires backup identity and root key to fail separately, which is a **custody** requirement" | On hosted instances each of the two keys has a 2-of-3 escrow, and the owner holds two shares of each, in four separate places. That separates them against a stolen account or one leaked place. It does not separate them against the owner, who can rebuild both alone, or against the co-approver together with the person who can reach one of the owner's shares of each. A handover to a notary or bank is described, with new keys and a rebuild test, and has no date. K8, HA12, SY19 (owner, † for the details) |
| "Any future per-purpose key follows the same rule" | Two new purposes: a key that signs the challenges of the signup check, and a key for the digest that counts free orgs per inbox. "The envelope package is the only caller of a cryptographic primitive" stays, with one possible exception by name: the check's Go library calls PBKDF2 and HMAC itself. The other way is to implement its documented format in the envelope package. The implementation ticket chooses. SY25†, SY26† |
| *absent* | **Two erasure clocks on hosted instances.** The live copy is gone after 7 days. Backups are gone normally 35 days later, and a second receipt confirms it. OL4, OL10 |

## 4. tenant-isolation

**Ticket:** [23][t23]. **Decisions:** S1 to S14, SS1, SS5, IR6†, IR7, SA7†, SY27†, OL5. **Why it starts as weakening:** it adds exceptions to an isolation rule, and lets two orgs have one name.

| Now | Proposed |
| --- | --- |
| The rule that a lookup by identity never resolves across an org boundary. The key itself, `(issuer, subject)`, is set in human-auth (proposal 12) | An identity from an org's own provider is keyed `(kind, issuer, subject, org)` and reaches only that org. Identities from instance providers are unchanged. SS1, SS5 |
| *Not in the ADR.* Org names are unique across an instance today, through a database constraint only | **Org names are not unique** (owner, OC7). The org id identifies an org, in every address and API call. Creating or renaming an org never shows that another org has the name. So an org can carry the same name as another, or a close one, and a name proves nothing about who is behind it. H50 says so. IR6†, IR7, SA7† |
| *absent* | **A stop page before joining an org that resembles one of the person's own** (owner). There is none only when the new org's creator is, at that moment, an admin of every org of the joining person that it resembles (owner). The last person to rename the org must be one too (owner), and both must still be admins of the new org. People who are not in the copied org get no page. SY27† |
| *absent* | **The same page for a member** when their org gets a name that resembles another org of theirs (owner), or when they were added to such an org without accepting (†). Until they confirm, the server refuses the requests of their own session into that org. Machines and developer credentials are not affected. The emergency cut-off and every other security action, revoking access, the lists needed for that, and leaving always work. After a rename, only the person who renamed the org counts for the exception. SY27† |
| *absent* | **A named read across orgs, for that check only.** The server compares names across the orgs of one person. It also reads whether the creator or the last person to rename the org holds `manage-members` on each of them, through a valid grant on that org itself. Only that one person sees the result. SY27† |
| *absent* | An approved, active support grant may read the metadata scopes an admin ticked. It is a named exception. S1 to S14 |
| "No per-org backup" as superseded | The supersession waits until restoring one org exists, after GA. OL5 |

## 5. permission-model

**Ticket:** [15][t15]. **Decisions:** S1 to S14, SS3, SS18, SS26, MB6†, SA10 to SA14†. **Why it starts as weakening:** it adds an instance capability to a machine and touches the lockout rule.

| Now | Proposed |
| --- | --- |
| "No machine principal may hold `manage-members`, `manage-projects`, `project-settings`, or any instance capability in v1", with one named exception | Add a second named exception: the **hoster connection** holds exactly one new instance capability, `org-accounts`, and every endpoint outside its list refuses it. It reads usage, sets limits within bounds, schedules a billing suspension and releases it. MB6† |
| *absent* | People may hold `org-accounts`, with multi-factor sign-in. An abuse suspension needs a second new capability, `org-abuse`, that no machine and no co-approver holds. One person can suspend at most 5 orgs in 24 hours without a second person. Confirming a cut-off or shred needs the co-approver's signature, not a capability. SA10†, SA13†, SA14†, SY18† |
| The 2026-11-04 tenant-isolation amendment: SCIM, break-glass and restore as exceptions | Add the support grant. An org admin may grant a named instance-scope person read access to chosen metadata, with fresh reauthentication and a holder key. S3 |
| The lockout rule: the last holder of `manage-members` in an org is protected | While an org enforces its own provider, its last admin with an instance login is protected as well. A removal through SCIM turns into lockout retention. SS18, SS26 |

## 6. audit-model

**Ticket:** [24][t24]. **Decisions:** AO1 to AO9, BD5, OL6, OL14, O1 to O3, MB6†, SA12†, SA15†, IM10†, AS1 to AS6†, SY13, SY27†, SY29†. **Why it starts as weakening:** the hold turns away some requests, and those are counted instead of recorded one by one. The chain and the evidence store strengthen it.

| Now | Proposed |
| --- | --- |
| "**No hash chain and no external sink ship in v1.**" | The open-source server keeps a hash chain per org and one for the instance trail. On hosted instances every event is copied to a write-once evidence store, with a chain head every 60 seconds. A self-hoster may configure a store. BD5, BD15 |
| `seq` as the order within a table | An append-only order table gives each row its position in the org's trail after commit, on every engine. One leased appender per trail writes it. It is the chain's serialization point. AO1, AO3, AO9 |
| Export completion receipt: the cutoff | The cutoff is an end position. The retention guard is per org. AO2, AO3 |
| The design with one commit order across all orgs and both trails, and its export barrier | Retired over two releases. AO5 |
| *absent* | **Order rows** stay until the org is deleted. AO3. (AS11 would collapse them after 365 days. It is not decided, so it is **not in this set**.) |
| *absent* | Copies in the evidence store seal actor, source IP and user agent under the org's audit key, and also every name that the org gave to something inside it and every free-text field (owner, SY29, † for how). While the org is cut off they are sealed to a public key (SY13). The instance trail keeps lifecycle events with the org id only. OL6, OL14 |
| "Operational logs are not the audit trail": names allowed in logs | On hosted instances, logs carry ids only, and no raw error text. Self-hosted instances keep names by default. O1 to O3 |
| "Denial volume needs no new valve", and one event for every denial | **Audit allowance.** On reaching it, callers are held to their usual rate. The hold turns a request away before authorization. So a denial above the caller's usual rate is counted, and not recorded as its own event as § Denials requires today. Requests turned away are counted per caller and operation, and an hourly event names the 50 busiest callers, with one total for the rest. Callers in that total are not named. Rows are never removed before their period ends, also when storage runs out (owner, OC5). When a volume is really full, every audited operation fails instead, a cut-off included. AS4 to AS6†, SY22† |
| § Denials: a refusal in a scope that exists goes to that org's trail | **One exception.** A request that the stop page refuses is recorded before the answer, but in the instance trail only, with the org id, the person, the operation they tried and a fixed code. Passing the page is recorded there too. The org's own trail does not show it, because it would tell the org's admins that this person belongs to an org with a similar name. SY27† |
| *absent* | New events: support grant lifecycle, cut-off, shred, suspension, contract end, limit changes, raise, finalize and abort. Also hoster connection use (MB6†), signup refusals and abuse steps (SA12†, SA15†), and `value.imported` with a source stated by the client (IM10†). |

## 7. signed-upgrade-compatibility

**Ticket:** [638][t638]. **Decisions:** MV1 to MV16, LT12†, LT13†. **Why it starts as weakening:** it loosens admission from one exact release to two. The review of the MV ticket also named two of its other proposals as weakening: breach response, and the scope of SC1. They are in proposals 1 (1.6 and 1.13) and 24 here.

| Now | Proposed |
| --- | --- |
| § Applied-release and migration state: one applied-release record | An admitted set of at most two releases, plus the vouched schema state and the signed successor metadata. The **vouched schema state** is the schema that the declared pair says it can both work with. A migration it covers is not an unknown applied migration, during the window and after an abort, also when the aborted release was revoked. MV2, MV5 |
| § Maintenance and HA: every schema-changing route "uses durable maintenance" | A declared pair's expand step is the exception. It runs under the migration lock only. MV2 |
| "admitted with an exact release identity and generation at boot" | Admitted when the release is in the admitted set, the schema state is declared and the generation matches. The Sealed minimum release is checked in the same place. MV2, MV4 |
| *absent* | Finalize, abort, and one open pair at a time. A revoked release is refused. When no clean release can join the pair, a full stop and a **recovery release** with a higher version follow. After an abort, checks that only the new release had stop applying. MV3, MV5, MV6, MV14 |
| *absent* | Database constraints as a backstop: fixed mode, Sealed envelope kind, no server-keyed digest in a Sealed org. MV1 |

## 8. ops-spec

**Ticket:** [32][t32]. **Decisions:** HA3 to HA15, OL4, OL11, L5, LT9 to LT11†, LT19†, SA2 to SA5†, DP8†, DP9†, AS3 to AS10†, MB3†, MB15†, SY19†, SY20†, SY22†, SY24† to SY27†, DU6, DU23. **Why it starts as weakening:** it sets retention and refusals. All values are for hosted instances unless marked.

| Section | Proposed |
| --- | --- |
| 2, backups | Hosted: a backup that holds a deleted org is normally gone 35 days after the shred. That is not a promised deadline. If an old backup is needed for recovery, it stays longer, the second receipt waits until it is gone, and the customer is told why. The ADR's own erasure correction does not promise one either. Self-hosted keeps the 180-day ceiling and its recovery exception. OL4 |
| 2, audit retention | Hosted: 90 days for `access` and 365 for `security`, equal to the number in the DPA. These are today's defaults, since the declared amendment of 2026-09-05. Today a host may set 1 to 3650 days. On a hosted instance the periods are fixed. The evidence store keeps both kinds for 365 days. No early removal. DP9†, AS9† |
| 2, recipient hygiene | Self-hosted: "exactly one age identity per retention class" stays. Hosted: still one key per retention class. On hosted instances the backup identity stops being an age identity. It becomes a key at the same key service that wraps the root key, under another account and policy, with escrow shares of its own. So one provider then holds both keys that open the system org in a backup, the only Standard org on a hosted instance. The owner holds two of the three shares of each key and can rebuild both alone. The co-approver and someone the owner trusts can rebuild both together without the owner. HA12, SY19 (owner, † for the details) |
| 2, sizing | Hosted: 1.9 to 2.3 KB per audit row with indexes and order row, **estimated**, instead of about 350 bytes per event. Measure on the final schema. AS† |
| 2, new retention | Activity totals 13 months. Erasure ledger until no older backup is left. Receipts, DPA acceptance and notices 5 years, and org ids in incident records 5 years, so these outlive the org by up to 5 years. Source networks at signup 30 days. Unfinished signups 24 hours after their last link expires. People who report abuse 90 days after the decision. Abuse case records 12 months after the case closes. The account link code 5 minutes. The erasure ledger also holds path stages, confirmations, scheduled suspensions and settlement ids (the billing service's reference that a debt is settled, which stops the path to a shred). Usage is read daily. MB3†, MB7†, MB15†, DP8†, DP9† |
| 4 and 10, signup | Split the budget: 100 signup mails an hour from the hosted page, 30 an hour per org page and 300 for all org pages. 10 new orgs an hour with local email, 20 per outside provider. 5 requests an hour per IPv4 address or IPv6 /64, 5 new orgs a day per IPv4 address or /48, 3 mails per inbox in 24 hours, a cap on fresh orgs, with an alert at 80%. The cap starts at 500 or at what SY12's rule allows, whichever is lower (about 300 at the ticket's figures, SY12†). Today's default cap is 100 per registration policy, so this raises it. Security mail uses its own sending domain. Two new settings, both off by default and on for hosted instances: the signup check with its difficulty (SY25†), and the cap of 3 free orgs per inbox (SY26†). The mail that confirms an inviter's address has its own limits: 100 an hour, 5 a day for each account and 10 per inbox in 24 hours (SY27†). SA2 to SA5† |
| 5, lifetimes | Sealed orgs, self-hosted included: a service-account token or federation binding lasts at most 90 days, and `indefinite` is refused. Existing longer ones are listed before the limit applies. DU6, DU23 |
| 10, rates | Hosted defaults per org and minute: 120 fetch units, 120 transit, 30 publishes, 30 adapter syncs, 10 audit exports. One unit per started 20 delivered values, and one when nothing changed. The instance cap stays at 1,000 a minute until gate 7 passes, then becomes the measured capacity. The load test asks for 3,300 units a minute (SY24†). Orgs on default limits share half of it, and the instance closes to more of them at 80% of that half (SY20†). Self-hosted constants become defaults that can be changed. So a self-hoster can raise limits that are fixed today, the 300 requests a minute per session among them. L5, LT9†, LT10† |
| 10, readiness | `/readyz` also needs one evidence store read and one custody key unwrap since start. HA15 |
| 10, full level | Warn at 35% and close to new orgs at 50% of the proven capacity. Tell the owner at 50%, 75%, 85%, 90%, 95% and 100% of each measure, and repeat it daily from 90%, every 4 hours from 95% and hourly at 100%. The declared storage limit is below the volume size. LT11†, SY22† |
| 2, growth | Forecast storage from existing orgs, order rows included, and alert 6 months before the tested restore limit. SY20† |
| 10, instance trail | Limits per caller and source for events that belong to no org. Over the limit the request is refused. No event that should be written is dropped. SY12† |
| 11, restore | Hosted: a zone fails over in 2 minutes or less without data loss. A site restore loses at most 5 minutes and takes at most 4 hours, the ledger replay included. Today's target is under 30 minutes for one restore, so a site loss may take longer than that. The erasure ledger is replayed automatically before serving. HA9, HA10, OL11. This changes decision inventory row 19, "Backup/restore". The ticket names row 18, which is "Runtime" |
| 13, HA | The current RTO stays for losing a node. Zone and site values are added. HA9, HA10 |

## 9. schema-model

**Ticket:** [12][t12]. **Decisions:** DU5, DU17, DU24, DU25. **Why it starts as weakening:** it changes a refusal.

| Now | Proposed |
| --- | --- |
| "A schema publish validates every environment in the project", and an invalid one aborts the whole publish | In a **Sealed** org, a schema change is accepted once and each environment adopts it the next time one of its key holders presents a key there. That person does not decide on the change, a declassify or delete included. Until then it is schema pending and serves its last valid snapshot. A write to a schema-pending environment applies the pending schema first, in the same request, and validates that environment's values against it. If they fail, the write is refused and the failing keys are listed. Until someone fixes the values or withdraws the change, every key holder's write there is refused, so a member without keys can stop writes there. Who may withdraw it is still open, as in proposal 1. An unattended environment stays pending until a person adopts the change. A stricter classification does not reach an environment that nobody adopts. Standard orgs are unchanged |

## 10. flat-model

**Ticket:** [40][t40]. **Decisions:** DU5. **Why it starts as weakening:** it changes an all-or-nothing rule.

| Now | Proposed |
| --- | --- |
| "Mixed generations remain impossible" | In a Sealed org, environments of one project may be on different schema generations while adoption is pending. Each environment is always on exactly one. A publish of **values** to several environments stays all-or-nothing |

## 11. machine-identities

**Ticket:** [17][t17]. **Decisions:** DU6, DU23, AS4†, MB6†. **Why it starts as weakening:** it adds a machine class. The shorter lifetimes strengthen it.

| Now | Proposed |
| --- | --- |
| § Lifetime: `allow_indefinite`, and bindings on the same terms | A Sealed org refuses `indefinite` and allows at most 90 days, for tokens and bindings. Turning this on lists what would be cut before it applies |
| "**Every fetch is recorded, and no successful fetch is ever aggregated.**" and "requires the record durable **before** the operation completes" | Every fetch that succeeds is recorded on its own, one that delivers nothing new included. One turned away because of the audit allowance is counted per caller, and an hourly event names the 50 busiest. The count is written to the database, so a refusal stays counted after a node dies. The threat-model row in proposal 2 changes with it. AS4† |
| *absent* | The hoster connection: owned by the instance, its own scannable token type, exempt from multi-factor sign-in like the instance connection. MB6† |
| Bearer use of a token | In a Sealed org the token travels only inside the envelope. R5, SY1 |

## 12. human-auth

**Ticket:** [16][t16]. **Decisions:** SS1 to SS28, SA4 to SA7†, SY16†, SY25†, SY26†, SY27†, SY28, MB6†. **Why it starts as weakening:** it lets an org register a provider, which the ADR kept to the instance on purpose.

| Now | Proposed |
| --- | --- |
| Providers are instance-scoped | A provider is instance-scoped or **org-bound**. An org-bound one is registered through the signed org policy with pins, is accepted only by that org, and its links are keyed `(kind, issuer, subject, org)`. SS1, SS12, SS22, SS23 |
| § "The identity key is `(issuer, subject)`" | Unchanged for instance providers |
| § Lockout and the local floor | An org may require its own provider. Its admins keep a bypass with an instance login and reauthentication, recorded and announced to every admin. While that is on, the last such admin cannot be removed. SS3, SS15, SS18, SS26 |
| § Sessions and assurance | A session holds a set of sign-ins, each with its method and time. Reach is decided per org at the operation. A session with no instance sign-in has no account pages, except to enrol factors and devices for its own org, and to confirm the address it shows on invitations into that org (SY27†). SS1 and SS5 as corrected†, SS10 |
| Registration policy | An org's policy may name its own providers. An invitation claim must use a method the org accepts. An address stated by an org-bound provider never verifies an address for the instance. SS24 |
| Directory events from a customer's directory | They reach only that org's links and sign-ins. SS19 |
| Linking and merging | At the first sign-in through the org's provider, a person may link to an existing account by signing in to it. An existing key record stays, the placeholder's slots are dropped, and an environment can then have fewer than two key holders, with an alert. An email match never links. SS6, SS28 |
| *absent* | **Switching enforcement on** cuts off every sign-in and developer credential that did not come through an accepted method, except the bypass. SS9 |
| Local signup | A refused mail domain gets a named answer, the same with or without an account. The fourth mail in 24 hours is not sent, and the answer does not change. The answer goes out before the mail. A signup is pending per page. A `+alias` address is accepted. Where the instance turns it on, creating an org by email needs a solved challenge before any mail is sent. A failed one gets the same answer for every address. Where the instance sets a cap, someone who has proven an inbox that already has 3 free orgs is refused another, by email and through a provider. A name that another org already has is accepted, and nothing says so (owner, OC7). A hosted instance refuses a few names, the same for everyone (owner, OC7). SA4†, SA6†, SA7†, SY25†, SY26†, SY27† |
| The amendment of 2026-09-03: `accounts.email` is "set only by verified sign-up, never by a federated path", and a provider's verified-email claim is "a quality bar on the identity, not an ownership claim" | Both stay, and signup does not change. **New beside them: the inviter's address.** Hikyo keeps it apart from `accounts.email`, only to show who invites, with how it was verified. It never signs in, links or finds an account. It can come from a provider of the instance, when the instance admin has that setting on and the provider's answer has the claim that SY27's table names (owner, † for how). That is stricter than the bar for signup: Google's caveat is enforced here, and for Entra only `xms_edov` counts. SY27† |
| The same amendment calls local signup "the one ceremony for which mail is *required*" | **A second one:** a signed-in person confirms an address through a mailed link, to be able to invite. An address from an org-bound provider counts only after that (SS24 stays). The link works once, for 1 hour, and only for the signed-in account that asked. Confirmed with only an org's own sign-in, the address counts only for invitations into that org. It is never a way to sign in or to recover an account. SY27† |
| Inviting an existing account by email, in the amendment of 2026-11-06 with [its contract](./email-invitations.md) | **Invitations.** The mail has a fixed subject. The mail and the acceptance page lead with the inviter's address (owner), which must be verified, and with how it was verified. Someone without one confirms an address first. Mail and page show the org id, and say that the org chose its name. When the org resembles one that the person already belongs to, the server accepts the invitation only after an explicit confirmation on a stop page. The same holds for linking an existing account at the first sign-in through that org's provider. The exception for the org's creator is in proposal 4. Neither the inviter nor either org is told that the page appeared. SA7†, SY27† |
| *absent* | A new org's accepted list holds only the instance logins that exist at that moment. Accounts left without any login after a provider is removed are deleted, with an alert, except the last admin (SY16†). That includes accounts of key holders in a Sealed org when an **instance** administrator removes an instance provider, so it is one more way the hoster can affect an org's membership. If accounts of key holders in a Sealed org would go, the removal waits until a person confirms it (owner). That is the person who removes the provider (owner, SY28). They see how many such accounts each org id has (†). Disabling a provider needs no confirmation and deletes nothing (SY28†). An org-bound-only account also goes when its last grant does. Deleting an org deletes its providers, links and such accounts. If the admins lose their instance login through a change on the instance side, a recovery key can sign the policy (SY2†). SS20, SS25 to SS27 |

## 13. saml-sp

**Ticket:** [37][t37]. **Decisions:** SS1, SS12. **Why it starts as weakening:** it relaxes a uniqueness rule.

| Now | Proposed |
| --- | --- |
| "One active provider per `(kind, issuer)`" | Per `(kind, issuer)` for instance providers, and per `(org, kind, issuer)` for org-bound ones. The OIDC and OAuth2 indexes follow. An org-bound provider's signing certificates are pinned in the signed org policy, and a pin change ends every sign-in made through it. Each org-bound provider has its own service provider entity ID and audience, so an assertion for one org is not valid for another. For OIDC the identity provider assigns the client ID, so Hikyo cannot give each org its own audience. There the pair of issuer and client ID of an org-bound provider is unique across the instance, and a token whose audience belongs to another org's provider is refused† (OC65 in the [confirmation list](./hosted-ga-owner-confirmations.md)) |

## 14. scim-provisioning

**Ticket:** [38][t38]. **Decisions:** SS6, SS8, SS16, SS18, SS20, SS26, SS28 with the addendum's corrections†, SY16†, SY28. **Why it starts as weakening:** deletion gets a wider effect than the ADR allows.

| Now | Proposed |
| --- | --- |
| A binding refers to a provider the instance configured | It refers to an org-bound provider, or to an instance provider the org accepts. An existing binding stops in the **binding attention state** until an instance admin approves it. In that state it accepts one kind of SCIM request: one that does nothing except set `active` to `false` for a user it already has. That works as in an approved binding and can only take access away. Every other request is refused, reads and `DELETE` included (owner, SY28, † for the exact form of such a request). So someone whose directory sends anything else, such as a group change or a `DELETE`, keeps access until the approval or until an org admin removes them. A binding whose provider is disabled or removed still refuses every request. SS8, SS16 |
| Attach | Through an org-bound provider, it finds identities only inside that provider's own namespace and never attaches an account outside the org's own links. Through an instance provider whose binding an instance admin approved, it still attaches across the instance, as today. SS6 as corrected†, SS8 |
| § 5.3, deprovisioning is limited to the org's grants | Stays for `active:false`, which ends the person's access in the org, given by hand or by that binding, but keeps the org's last `manage-members` grant and the other exceptions of § 5.3 (owner, 2026-12-31), blocks the org-bound link and ends its sign-ins (SS20 as corrected†). `DELETE` of an account that exists only through that org's provider deletes the account and all its grants. An account that also has an instance login stays, without access in that org except for the same exceptions (owner, 2026-12-31). SS20, SY16† |
| § 2.4, lockout retention | Also covers the last admin with an instance login while enforcement is on. SS18, SS26 |

## 15. api-cli-surface

**Ticket:** [25][t25]. **Decisions:** DU1, DU7, DU11, DU30, MV7, MV8, IR10†, IR12†, SY31, MB6†, IM2†, O7. **Why it starts as weakening:** it adds client retries and refusals.

| Now | Proposed |
| --- | --- |
| Error contract | An error may carry `reason`, an enum that can grow, only after the caller is authorized in the org. The `code` and exit codes keep their meaning. An outdated client gets `client_upgrade_required` on `bad_request` with `minimumRelease`. An admission that ended gives a retryable 503. Every error has a request id. DU1, MV7, O7. The values are listed below |
| No write is retried | Three exceptions, each only where nothing was applied: one retry after correcting the clock, backoff for 60 seconds during an outage, and one retry after a stale key version. DU7, DU11 |
| Two TLS trust modes | Hosted origins use `system-ca`. Any origin under the hosted domain must also present a valid instance record, or the client refuses before sending a key. A CI trust bundle may carry a minimum sequence. The rejection of server-signed identity rotation stands, since two people sign the record and not the server. A client accepts a new approver list from a server only with the signature of a co-approver, or of the reserve, on the version before it. A newer client release may bring a newer built-in list, which replaces the stored one with a visible warning (owner, SY31, † for the details). IR10†, IR12† |
| Commands | Add `member-key register`, `unlock`, `lock`, `agent`, `device add`, `device approve`, `guided-rotation`, `definitions adopt --env`, `status`, `mcp`, and `import --from hikyo`. Add the endpoints of the hoster connection with matching commands. DU30, IM2†, MB6† |
| *absent* | The CLI sends its version in the User-Agent. MV8 |

**Values of `reason`:** `key_required_no_key`, `key_required_not_added`, `rotation_due`, `stale_key_version`, `cut_off`, `shred_pending`, `shredded`, `suspended`, `key_service_unavailable`, `evidence_store_unavailable`, `client_upgrade_required`, `envelope_required`, `clock_skew`, `hybrid_tls_required`, `support_approval_needs_key`, `key_holders_needed`, `removal_below_two_key_holders`, `token_lifetime_exceeded`, `schema_rejects_values`, `audit_allowance_held` (AS4†), `state_rolled_back`. The last one reports a checkpoint below the floor, with no detail. This document chose the names `audit_allowance_held` and `state_rolled_back`†.

## 16. import-paths

**Ticket:** [34][t34]. **Decisions:** IM1 to IM13†. **Why it starts as weakening:** it relaxes three rules, for one new source only.

| Now | Proposed, for the `hikyo` source only |
| --- | --- |
| "every import, in every mode, authors artifacts and stops" | The CLI reads values from the old instance and writes them to the new one during the run. No value reaches the plan, a manifest, a log or the disk. IM2† |
| "Import never creates an org or a project" | One plan creates each project as a named line. It never writes into a project it did not create, except to resume its own run. IM3† |
| "Every imported key defaults `secret`, from every source" | Each key keeps its classification from the old org. IM5† |
| Collisions: import "refuses to modify a declaration" | Definitions go in without required rules. The rules are added in a second change, after the values. The CLI does not report a project as imported before that. IM5† |
| *absent* | Only a signed-in person can run it. The plan and report use three lists: carried, re-create by hand, left behind. IM4†, IM10† |

Other sources keep every rule.

## 17. k8s-integration

**Ticket:** [19][t19]. **Decisions:** IR12†, IR13†, SY1, SY31, MV8. **Why it starts as weakening:** it adds a refusal.

| Now | Proposed |
| --- | --- |
| *absent* | For an origin under the hosted domain, the operator refuses to send a token without a valid instance record. The `HikyoInstance` status keeps the highest sequence seen. The operator accepts a new approver list from a server only with the signature of a co-approver, or of the reserve, on the version before it, and the status also keeps the number and fingerprint of the newest list it accepted. A newer operator release may bring a newer built-in list, which replaces the stored one with a visible warning (owner, SY31, † for the details). IR12† |
| The bootstrap Secret holds a token sent to the server | In a Sealed org the operator sends it inside the envelope, and reports `client_upgrade_required` as a condition. SY1, MV8 |

## 18. desktop-app

**Ticket:** [1215][t1215]. **Decisions:** KC5, KC9, IR12†, SY31. **Why it starts as weakening:** it changes a stated limit of the app.

| Now | Proposed |
| --- | --- |
| D1: the app contains no keyring and installs no background agent | The app may keep its own user's member keys in the operating system's key store, for the 8-hour unlock window. It still has no server, datastore or instance keyring, and no launch item or background agent. KC5, KC9, KC11 |
| *absent* | The app is enrolled as its own device and shares nothing with the CLI. It checks the instance record of a hosted origin, and accepts a new approver list from a server only with the signature of a co-approver, or of the reserve, on the version before it. A newer app release may bring a newer built-in list, which replaces the stored one with a visible warning (owner, SY31, † for the details). KC9, IR12† |

The member key ticket says KC9 needs no amendment, because it fits D3. This proposal still lists D1, because the day-to-day use ticket found that holding keys conflicts with its wording.

## 19. multi-instance

**Ticket:** [35][t35]. **Decisions:** IR9†. The ADR's amendment of 2026-10-20 names another ticket, #71, as its origin. That holds for the amendment. The ADR itself comes from [35][t35], so that one is reopened. **Why it starts as weakening:** it touches decision 6 of the hosted-service ADR. It only removes reach.

| Now | Proposed |
| --- | --- |
| The directory and workspace tiers | Remotes, pairings and workspace origins cannot be enabled on a hosted instance. IR9† |

## 20. incident-containment

**Ticket:** [1039][t1039]. **Decisions:** BR10 to BR12. **Why it starts as weakening:** it serves requirement 5.

| Now | Proposed |
| --- | --- |
| The incident record is inside the instance | On hosted instances the record and the status of each notice are kept outside the instance, beside the evidence store and in the region's country, so losing the datastore does not lose them. They are not inside the store, because they change and the store is write-once. BR11 |
| O5 ledger outcomes | They also drive the guided rotation inside an org. This gives nobody new authority. BR10 |
| *absent* | On-call (the person on duty at Hikyo) can declare an incident alone. When a declared incident exposed environment keys, Hikyo marks the affected environments as rotation due. Writes under the old key are then refused until a key holder rotates. Reads and machine fetches go on. The mark is in the org's trail, with the incident. So one person at Hikyo can stop an org's writes until it rotates, which is a new reach under decision 6. It gives Hikyo no access. BR4, BR12 |

## 21. oss-mechanics

**Ticket:** [33][t33]. **Decisions:** CR3, CR5, CR6, CR10, BR3, BR6, and G1, G2, G7, G9, G12, G15 through the governance change. **Why it starts as weakening:** the governance part (#2057) adds a waiver clause (G1, G15): for one named amendment that an independent reviewer has classified as not weakening, a waiver may skip the full Standards and Spec review and the reopening of the originating ticket. It also adds classification and a stricter tier for weakening amendments (G2, G9). It has its own notice. The owner removed the cross-model review separately on 2026-12-31, without a notice: see the first banner of the [ADR](../adr/oss-mechanics.md). The rest is a separate, later amendment.

| Now | Proposed |
| --- | --- |
| A security fix "may require a feature-bearing minor upgrade" | Every security fix ships as a security-only patch on the latest minor. A customer on an older minor moves to the latest one free of charge, and that minor's end date applies to it only if the move would force extra cost. Each minor states an end date five years after its release. No release may force extra cost on users unless the old line is maintained until its end date. Each release note says whether it is a substantial modification, and why. Release artefacts are kept for 10 years. CR5, CR6 |
| Security disclosure: GitHub reporting first, email as fallback | Email is an equal channel. Add the company's postal address, the reporting duty under Art. 14 of the Cyber Resilience Act and its notice to users, the public advisory page, and the deadlines of BR3. CR3, CR10, BR6 |

## 22. personal-values

**Ticket:** [1235][t1235]. **Decisions:** PV1 to PV7, OL16. **Why it starts as weakening:** it changes when a value is deleted.

| Now | Proposed, for Sealed orgs |
| --- | --- |
| Envelope kind 9: "server must be able to decrypt" | Does not hold. Each value is wrapped to its owner's member key for that org, under the org key. Rotating the project key and shredding a project do not cover it. Deleting a project deletes its personal values as rows, and backups lose them when they expire. PV1 |
| "regaining access within the window restores values" | Except when the owner's key is lost or changed. A value that no current key can open is deleted at once, with a removal notice. PV4 |
| "What this guarantee is", and the text shown where a value is entered | At rest, only the owner can open it. While the owner uses it the server sees it, so production access or a hostile release could capture it. PV clarification of 2026-11-27 |

## 23. mvp-boundary

**Ticket:** [26][t26]. **Decisions:** BD5, MB1†, MB5†, CR3, CR5. **Why it starts as weakening:** the self-hoster checklist is a conformance gate.

| Now | Proposed |
| --- | --- |
| "Audit hash chain + external sink" is out | The chain is in the open-source server. The external store is an option there, and required on hosted instances. BD5, BD15 |
| "Hosted SaaS control plane" is out | Stays out of the core. The billing service is a separate system that uses only the public API. MB1†, MB8† |
| The rule against billing hooks and seat counting | No counting for licensing. Counts exist only for usage and for limits, which are unlimited by default. Define a billing hook as MB1 does. MB1†, MB3† |
| Rows O4 and O6 | Follow the disclosure and support text in proposal 21. CR3, CR5 |

## 24. stable-workflow-signing

**Ticket:** none confirmed. **Decisions:** SC1, SC3. **Why it starts as weakening:** it is a supply-chain control under requirement 5. The reviewers disagreed in earlier rounds, and the third round settled it as not weakening.

| Now | Proposed |
| --- | --- |
| "One maintainer may approve their own work" | Stays for publishing a release. Deploying one to hosted production needs two people, except the published emergency path for an urgent security fix (SC1). One approval covers admission, raise and finalize. Abort and revocation need one person. SC1, MV16 |
| *Not in the ADR.* Images are signed after the push today | Sign before the push, so that the cluster can refuse an unsigned image. SC3 |

## 25. mcp-server

**Ticket:** [627][t627]. **Decisions:** R5, DU30, SY1. **Why it starts as weakening:** it reverses a rejection.

| Now | Proposed |
| --- | --- |
| A local stdio server is rejected, and clients send a service-account bearer token | Add `hikyo mcp`, a local stdio server in the CLI. It holds no policy and no data. It seals the token and forwards calls to the same server endpoint. A Sealed org accepts MCP traffic only this way. A Standard org is unchanged |

## 26. compose-integration

**Ticket:** [18][t18]. **Decisions:** KC6. **Why it starts as weakening:** it reverses a rejection.

| Now | Proposed |
| --- | --- |
| "Rejected: a local agent daemon generally", and "MUST NOT introduce a resident client-side agent" | Allow one: `hikyo agent`. It keeps a person's unlocked member keys in memory for at most 8 hours, on a socket that only processes running as that user can open. Any such process can use the keys. It never fetches, caches or delivers a value, and never runs in CI. Every other resident client stays rejected. KC6 |

## 27. system-architecture

**Ticket:** [22][t22]. **Decisions:** KC6. **Why it starts as weakening:** same rule as proposal 26.

| Now | Proposed |
| --- | --- |
| The rule against a resident client-side agent | The same single exception as in proposal 26 |

## 28. Text that is not a locked ADR

| Text | Change | Reviewer |
| --- | --- | --- |
| [post-quantum-migration](../adr/post-quantum-migration.md), ticket [1124][t1124], status **Proposed** | DEC-05, as amended on 2026-12-04: new Sealed primitives are hybrid on every instance, with no profile that turns this off (CH1, CH2, CH4). DEC-06: add a row for the hosted edge, which prefers `X25519MLKEM768` and records the group used, with a refusal per org that is on by default for Sealed orgs (CH7, CH8). DEC-23: name hosted origins as a separate case. They use a public certificate (IR10†), so the hybrid-signed instance record authenticates the keys a client seals to. It does not authenticate responses. H21 says what a relay can read, and section 8.8 names this as outside any post-quantum claim (IR11†, IR12†) | **Weakening**. Responses of hosted origins are not authenticated with a post-quantum signature. The ADR is only Proposed, so the notice rule does not bind it |
| [Social sign-in specification](./social-signin.md) | The signup changes of proposal 12 (SA4†, SA6†, SA7†, SY25†, SY26†, SY27†). Its rule that a taken `org_name` is "the single loud exception" goes: a taken name is accepted. That is the same change as in proposal 4. Its fog disposition on SCIM says a create attaches an existing account. That stays true only for an instance provider's approved binding (proposal 14) | **Weakening**. The taken name, as in proposal 4. The rest is not |
| [Email invitations](./email-invitations.md), the contract that four ADRs refer to | The mail gets a fixed subject. The mail and the page show the inviter's verified address and the org id, and say that the org chose its name. The preview returns both. They also say how the address was verified. Someone without a verified address is asked to confirm one before the invited address is read, and can then send. An invitation that passes every check today can still be refused, with a reason of its own, until the person confirms the stop page (SA7†, SY27†) | Not weakening |
| [Self-hoster checklist](./self-hoster-checklist.md) | The definition of a billing hook (MB1†). | **Weakening**. It records a conformance gate |
| [Glossary](../../GLOSSARY.md) | New terms. MV12: declared pair, admitted set, finalize, abort, Sealed minimum release, downgrade, recovery release, revoked release. OL: suspended, deleted, erasure ledger, deletion receipt, end-of-contract path, per-org audit key. MB†: billing service, hoster connection, usage report, account page, contract end, settlement, refund, billing release (not "release", which means a software version). IR†: hosted domain, front page, instance signing key, instance record, key origin. DP†: privacy contact. IM†: import plan, import report. AS†: audit allowance. LT†: fetch unit. SY†: signed org policy, roster, approver list, reserve, release recovery keys, signup check, free org, stop page. The entry for a **full** instance says it takes no new signups. It should say it takes no new orgs, because an invited person may still sign up (IR8†) | Not weakening |
| Limits model, before it lands | Hosted instances get AS1 to AS5†, and "import" is removed from the causes of being over a limit (IM12†) | **Weakening**. The audit allowance, as in proposal 6. The import part is stricter |
| API values that use old words | `encrypted-webhook` and `instance-admin` in API v2, and the old names removed ([vocabulary ticket][r1334]). Pull request [1622][p1622] already changed the wording of several ADRs in one go. That departed from one pull request per ADR (G10), and the hosted-service record should say so (G8). A reviewer still has to confirm that its wording changes are not weakening (G9) | Not weakening for the API values. The wording of pull request 1622 is **not classified** |

<!-- links -->

[p1202]: https://github.com/Hikyo-Org/Hikyo/pull/1202
[p1622]: https://github.com/Hikyo-Org/Hikyo/pull/1622
[p714]: https://github.com/Hikyo-Org/Hikyo/pull/714
[r1334]: https://github.com/Hikyo-Org/Hikyo/issues/1334#issuecomment-7375657060
[t1039]: https://github.com/Hikyo-Org/Hikyo/issues/1039
[t1124]: https://github.com/Hikyo-Org/Hikyo/issues/1124
[t12]: https://github.com/Hikyo-Org/Hikyo/issues/12
[t1215]: https://github.com/Hikyo-Org/Hikyo/issues/1215
[t1235]: https://github.com/Hikyo-Org/Hikyo/issues/1235
[t14]: https://github.com/Hikyo-Org/Hikyo/issues/14
[t15]: https://github.com/Hikyo-Org/Hikyo/issues/15
[t16]: https://github.com/Hikyo-Org/Hikyo/issues/16
[t17]: https://github.com/Hikyo-Org/Hikyo/issues/17
[t18]: https://github.com/Hikyo-Org/Hikyo/issues/18
[t19]: https://github.com/Hikyo-Org/Hikyo/issues/19
[t22]: https://github.com/Hikyo-Org/Hikyo/issues/22
[t23]: https://github.com/Hikyo-Org/Hikyo/issues/23
[t24]: https://github.com/Hikyo-Org/Hikyo/issues/24
[t25]: https://github.com/Hikyo-Org/Hikyo/issues/25
[t26]: https://github.com/Hikyo-Org/Hikyo/issues/26
[t32]: https://github.com/Hikyo-Org/Hikyo/issues/32
[t33]: https://github.com/Hikyo-Org/Hikyo/issues/33
[t34]: https://github.com/Hikyo-Org/Hikyo/issues/34
[t35]: https://github.com/Hikyo-Org/Hikyo/issues/35
[t37]: https://github.com/Hikyo-Org/Hikyo/issues/37
[t38]: https://github.com/Hikyo-Org/Hikyo/issues/38
[t40]: https://github.com/Hikyo-Org/Hikyo/issues/40
[t627]: https://github.com/Hikyo-Org/Hikyo/issues/627
[t638]: https://github.com/Hikyo-Org/Hikyo/issues/638
[t8]: https://github.com/Hikyo-Org/Hikyo/issues/8
