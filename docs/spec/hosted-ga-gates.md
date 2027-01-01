# Hosted service GA: gate list

Status: **2026-12-22. Every gate below is open. None has been passed.** This list belongs to the [GA specification](./hosted-ga.md).

## How to read this

- **Source** is the ticket that set the gate. "ADR" is the hosted-service ADR as proposed in the [amendments](./hosted-ga-amendments.md), not as it stands today. "New" marks a gate that the ADR does not have yet.
- **A dagger (†)** marks a gate that rests on a decision made under delegation and not confirmed by the owner. If the owner changes the decision, the gate changes too. The owner's [answers of 2026-12-22](./hosted-ga.md#34-answered-by-the-owner-on-2026-12-22) are worked in. A gate that rests on one of them keeps its dagger, because its details are still under delegation. The exception is SY1, which is confirmed as a whole.
- **Numbers** are labels, not an order. GL164 to GL177 were added with those answers and stand beside the gates they belong to. GL178 was added after them, in section 1a, and GL179 was added with the allowed networks decision of the same day. GL180 was added with the fair share of adapter sync capacity ([#2217](https://github.com/Hikyo-Org/Hikyo/issues/2217)). Eight gates for leaked tokens have no number yet. They stand in [section 7 of that proposal](./leaked-token-intake-proposal.md#7-proposed-amendment-text) and get one when the amendment lands.
- **Blocks** names the first [milestone](./hosted-ga.md#5-what-each-milestone-needs) that cannot be reached without the gate: M2 is the first outside org, free beta included. M3 is the first paying customer. M4 is general availability. The ADR blocks "paying customers" (M3). The tickets seldom name a milestone. Where they do not, this list assigns one, as part of SY15†.
- A gate that only a test can clear must pass before the code it covers ships in a release, whatever its milestone.

**Who can clear a gate**

| Label | Meaning |
| --- | --- |
| Test | An automated test in CI, checked by an independent reviewer (a person or an AI reviewer that took no part in the work and starts with fresh context, also when it is the same model as the author). Any maintainer can do the work |
| Drill | A run on hosted infrastructure with a written result. The owner clears it. Where two people are needed, the co-approver takes part |
| Owner | Only the owner. It needs money, a signature, an account or a decision |
| Co-approver | The outside person who approves production deploys. Section 14 lists every task |
| Counsel | A lawyer. Nobody has been engaged yet |
| Cryptographers | The external reviewers of gate 9: people outside Hikyo with no stake in it beyond the fee. Nobody has been engaged yet |
| Testers | An outside firm that wrote no part of Hikyo and has no stake in it beyond the fee. Nobody has been engaged yet |

## 1. The twelve gates of the hosted-service ADR

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL1 | A dump plus the root key gives no plaintext from a Sealed environment that never had unattended access, or that rotated its key since. No offline guessing through server-keyed digests. Every org's outer layer needs a custody key. Both engines | ADR gate 1, K6.1, KS11 | Test | M3 |
| GL2 | Instance grants, self-grants and emergency grants give no values and no org-owned metadata, except metadata under an approved, active support grant in the ticked scopes. Attempts show in the org's trail | ADR gate 2, [S1 to S14][r1316] | Test | M3 |
| GL3 | The keyring refuses project sealers and server-keyed digests for a Sealed org. The store refuses a mode change. Nothing creates an instance key holder without a holder key and an event. Database constraints on envelope kind and digests back this up, on both engines | ADR gate 3, [MV1][r1329] | Test | M3 |
| GL4 | Every refusal in decision 5 is a clear error with no partial effect. Each has its `reason` | ADR gate 4, [DU1][r1619] | Test | M3 |
| GL5 | Customer secrets never reach logs, audit payloads, metrics or error text. Log keys and trace attributes come from a closed list. A scan with planted org, project, environment and member names finds none in logs, traces, metrics or error bodies | ADR gate 5, [O5, O6, O11][r1431] | Test | M3 |
| GL6 | Moving a slot, inner wrap or ciphertext to another org, project, environment, key version, key holder or slot fails to decrypt, also for someone with the root key. An instance slot is outside the root-key part | ADR gate 6 | Test | M3 |
| GL7 | A load test on the real multi-zone, multi-org instance meets the target in section 9 below, with no cross-org audit failure | ADR gate 7, [LT1 to LT8, LT10, LT18, LT19, LT21][r1620]† | Drill. Costs money, so the owner approves it first | M3 |
| GL8 | A rolling upgrade across a declared pair completes under load in the three runs of LT15. Finalize, and abort, each at the test load G within 60 error-seconds. And an upgrade at the reference peak with a zone killed after the raise, within 2 minutes for the kill and 60 error-seconds for the rest | ADR gate 8, [LT13 to LT17][r1620]† | Drill | M3 |
| GL9 | The Sealed protocol specification exists. A review of it by outside cryptographers, and of decisions 3 to 5, 11 and 12 with the new primitives (org keys, custody wrap, hybrid key wraps and signatures, epoch keys, kill switch, chain heads, rollback protection), is complete and published in full. The review of the specification includes an attack review, in which the reviewers try to break the constructions. Every finding is fixed, or accepted in public and added to the honest statement. **Can never be waived.** AI review does not count | ADR gate 9, [G3, G4][r1333] | Cryptographers. The owner chooses and pays them | M3. Its first part, the review of the protocol specification, comes before the Sealed code (SY17, owner). It ends when the reviewers confirm in writing that every finding that changes the construction is fixed (†) |
| GL10 | Unattended access: an instance slot opens only for its listed consumers. Every change in decision 11 needs a holder key. A binding stops when its issuer's key source changes. A restored slot stays inert until confirmed again. A token signs in only to the org its request names. No instance-level issuer in a Sealed org | ADR gate 10 | Test | M4 |
| GL11 | A holder key or service-account token outside the envelope is refused, raw bearer tokens and MCP included. An envelope with another request, body or session, an expired or deleted epoch, or a timestamp outside the window fails. A client retries once after a deleted epoch. An outdated client gets `client_upgrade_required`. A capture after TLS ends contains no holder key or token | ADR gate 11, [K4][r1314], [MV8][r1329], SY1 | Test | M3 |
| GL12 | Until unattended access ships, a Sealed org refuses adapter targets, federation bindings and issuers, and no instance-level issuer can sign in to one | ADR gate 12 | Test | M3 |

## 1a. Outside penetration test

Gate 9 covers the cryptography. Keeping one org away from another also rests on authorization code, which gate 9 does not test. [SY32](./hosted-ga.md#6-synthesis-decisions) gives the reasons.

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL178 | An outside firm has tested a release candidate for M2 to the [test scope](./hosted-ga-pentest-scope.md), on a test instance with made-up data, never production. Every way found to read or change another org, to lock out its people, end their sessions or stop its machines is fixed, whatever its severity, and is never accepted instead. Behaviour that the specification states on purpose, such as an instance provider that attaches accounts across the instance (SS8), is judged by severity. Every other critical or high finding is fixed. A medium or low one is fixed, or accepted in writing by the owner with a reason and a date by which it is fixed under the security policy. The firm has retested every fix, and each fix that code can test has a regression test. Before the first outside org, the firm has reviewed the changes to authorization, sign-in, tokens and outgoing connections from the tested commit to the release that serves it, and has tested those it finds risky. The billing service (before M3), the `hikyo` import source and unattended access (before M4) get the same test before they serve an outside org | SY32 (owner for a test before the first outside org, † for the rest), new | Testers, and the owner for an accepted finding. The owner chooses and pays the testers | M2. For the billing service M3, for import and unattended access M4 |

## 2. Keys, custody and backups

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL13 | Every org has its own org key from its first write. No shared outer key is ever written in production | [K6.1][r1314], new | Test | M2 |
| GL14 | Every org has both custody keys before its first write. No org key is ever stored without that wrap | [KS11.1][r1315], new | Test | M2 |
| GL15 | The root key escrow exists, and a drill has rebuilt the root key from it, once with the co-approver's share and once with the owner's two shares alone. The owner's two shares are in two separate offline places. The runbook says that the owner alone can do this, and H48 is published | [K6.2, K8][r1314], SY19†, new | Drill, with the holders of the escrow shares | M2 |
| GL16 | The backup key is in another account, under another access policy and with escrow shares of its own. No place holds two shares of one key, and the owner keeps the shares of the two keys in separate places. A drill has rebuilt the backup key from its shares | [HA12][r1327], SY19†, new | Drill, with the co-approver, on the provider settings and the shares | M2 |
| GL164 | **The handover of the third shares to a notary or bank is written down as a ceremony:** new root key, master key and backup key, every other key under root custody replaced, one offline computer that both people watch and that is wiped afterwards, new shares, a rebuild test, the old shares destroyed while the co-approver watches, a signed record, and H48-later only after the last backup under the old keys has expired. It also decides whether the person the owner trusts can still reach the owner's share afterwards, because H48-later has to say so. A yearly reminder to the owner exists. Doing the handover is **not** a gate, and has no date | SY19†, new | Owner approves the runbook | M2 |
| GL172 | Someone the owner trusts can reach one of the owner's shares of the root key and one of the backup key, without the owner. They can never reach two shares of one key. They have no close ties to the co-approver (owner), so they hold no task of section 14 and do not work for a firm that does. Nor are they the reserve of GL177, who comes from outside the owner's circle (SY31). A drill shows that they get to both. No public text names them | SY19†, new | Owner, who chooses the person. Then a drill with that person | M2 |
| GL17 | Changing the root key, its access policy or a custody key policy needs the owner and the co-approver at the key service. One person alone is refused there. This gate does not cover the escrow, from which the owner alone can rebuild the root key (GL15) | [R3][r1312], new | Drill, with the co-approver | M2 |
| GL18 | An epoch key that was deleted cannot be read from the database, a backup or a replica. The files of the database are checked too, and H16 keeps its last sentence if a trace remains | [K4][r1314], new | Test, then by hand on the cluster | M2 |
| GL19 | A Sealed org refuses a classical TLS connection until an admin relaxes that, and the change is in the trail. The edge records the key exchange group | [CH7, CH8][r1332], new | Test on the cluster | M2 |
| GL20 | A cut-off needs fresh reauthentication and a holder key. The next request that needs the org key is refused on every node | [KS2][r1315], new | Test | M2 |
| GL21 | No key that opens a backup is deleted before that backup has expired, except in a deliberate shred | [K6.3][r1314], [KS11.3][r1315], new | Owner, by provider settings and runbook | M2 |
| GL22 | Backups leave out unlogged tables. The database never gets volume snapshots, and no replica starts from one | [K6.4][r1314], [HA12][r1327], new | Test on the cluster configuration, then a drill | M2 |
| GL23 | The restore drill opens a sampled org through each of its custody keys | [K6.5][r1314], [KS11.2][r1315], new | Drill | M2 |
| GL24 | Rate limits at both custody providers cover LT20's worst case, now 100 unwraps a second for each provider, or the cache design changes | [KS11.4][r1315], [LT20][r1620]†, SY24†, new | Owner, by asking the providers | M2 |
| GL25 | Both custody providers show each decryption per key in a log that BD9 can use | [BD9][r1317], new | Owner, by a trial at the providers | M2 |
| GL26 | Every keyring entry point that Sealed refuses names its behaviour. A caller without one fails the test | [PV7][r1322], new | Test | M2 |
| GL27 | A member key registered in one org opens no slot in another. Hikyo's own clients never send a secret that spans orgs | [MK1][r1319], new | Test | M2 |
| GL28 | No command reads a member key from an environment variable, a flag or a file path the user gives. The only file it reads is the passphrase-protected key file in its fixed place. A device transfer needs the short code, and passes on only the ticked orgs. A browser never stores an unwrapped seed. No client forwards passkey output | [KC1 to KC12][r1320], [SC6][r1331], new | Test | M2 |
| GL29 | Support approval refuses a key that holds no slot and is not the creator's | [KC4][r1320], new | Test | M2 |

## 3. Evidence, tampering and rollback

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL30 | Chain heads reach the evidence store at least every 60 seconds. A stalled stream fires the alert | [BD5][r1317], new | Test, then a drill | M2 |
| GL31 | Nobody can shorten the evidence store's retention, its account owner included | [BD7][r1317], new | Drill, with the co-approver: a trial at the provider | M2 |
| GL32 | **A region opens** with, in its own country: a production site with three zones, backups that are write-once at a company other than the production one, an evidence store separate from production and custody, and a named restore site | [HA3, HA11, HA15][r1327], SY4†, new | Owner, together with the co-approver | M2, per region |
| GL33 | The evidence store keeps working while one zone in the country is down | [HA15][r1327], new | Owner, by the provider's terms, then a drill | M2, per region |
| GL34 | A support grant forged in the datastore is refused when used | [BD8][r1317], new | Test | M2 |
| GL35 | The server refuses a key holder, sign-in provider or, later, unattended consumer that the signed org policy does not list, and a policy with a wrong signature or a lower version. An admin cannot sign a newcomer's key without confirming the fingerprint. When no admin can sign in, a recovery key can sign | [R6][r1312], SY2†, new | Test | M2 |
| GL36 | No setting or API turns off the fixed alerts | [BD2][r1317], new | Test | M2 |
| GL37 | The weekly drill fires every canary and a test tripwire value | [BD10][r1317], new | Drill | M2 |
| GL38 | An older checkpoint, security row, environment record, value row or pending row put back in the datastore is refused once the floor has passed it. Both engines | [RB2][r1345], new | Test | M2 |
| GL39 | A checkpoint from an abandoned timeline is refused after a restore epoch. After a restore without a two-person restore epoch, orgs stay refused. An org without a genesis entry is refused | [RB1 to RB7][r1345], new | Test, then a drill with the co-approver | M2 |
| GL40 | Every write under a key version older than the floor is refused. Removing a key holder makes the environment rotation due | [RB5][r1345], new | Test | M2 |
| GL41 | Without the evidence store, nodes serve for at most 1 hour. A node with no remembered floor for an org refuses it at once, one that restarts during the outage included | [RB4][r1345], new | Test | M2 |
| GL42 | A checkpoint that a node never sent reaches the store with the next batch. A forged one is never sent. Quiet orgs are written again before the store's retention ends. Moving the store without a carry-over record signed by two people is refused | [RB1 to RB8][r1345], new | Test | M2 |
| GL43 | The CLI refuses a lower value and reports two different states with the same number | [RB9][r1345], new | Test | M2 |
| GL44 | Three nodes on PostgreSQL cause no serialization failure across orgs, with the org checkpoint and the limit checks included. An export in one org does not slow writes in another. The appender's lag stays in target | [AO8][r1330], [RB][r1345], [L3][r1323], new | Test | M2 |

## 4. Availability, restore and upgrades

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL45 | Losing one zone under load: service is back within 2 minutes, with no acknowledged commit lost and no false alarm from the chain or the floor | [HA3, HA9][r1327], new | Drill | M2 |
| GL46 | Site restore from the off-site backups within 4 hours, losing at most 5 minutes, through a two-person restore epoch, at the declared storage limit, the replay of the database log and of the erasure ledger included | [HA10][r1327], [LT][r1620]†, new | Drill, with the co-approver | M2 |
| GL47 | The site restore ends on the same origin, with a valid certificate and an unchanged signing key | [IR16][r1328]†, new | Drill | M2 |
| GL48 | With no standby available, no commit is acknowledged, and requests fail with a clear error that can be retried | [HA8][r1327], new | Test | M2 |
| GL49 | Hikyo's own clients survive a commit with an unknown outcome without applying a change twice | [HA][r1327], new | Test | M2 |
| GL50 | A node that cannot read the evidence store or use a custody key never becomes ready | [HA15][r1327], new | Test | M2 |
| GL51 | Before finalize, the new release writes nothing that the old one cannot read or silently drops. Both engines, on every declared pair | [MV1][r1329], new | Test | M2 |
| GL52 | No transaction of the old release commits after finalize. The test covers a paused transaction and an old process that comes back. New nodes keep serving without a restart | [MV3][r1329], new | Test | M2 |
| GL53 | A node below the Sealed minimum refuses every Sealed transaction with a 503 and still serves Standard ones. The test covers a background writer and a transaction paused across the raise. A tighter Sealed check without its declaration fails CI | [MV4][r1329], new | Test | M2 |
| GL54 | An old node that restarts during the window, or after an abort, is admitted. Abort loses no data, and the same release can be admitted again | [MV2, MV5][r1329], new | Test | M2 |
| GL55 | Finalize covers rows the old release wrote during the window. A failed backfill leaves the feature off | [MV1][r1329], new | Test | M2 |
| GL56 | No Sealed org can be created before the first Sealed release is finalized | [MV][r1329], new | Test | M2 |
| GL57 | A revoked release is refused at admission and by the cluster. The previous image cannot come back after finalize, unless MV14's conditions hold. The exposure report is refused while a revoked release is admitted | [MV14, MV15][r1329], new | Test | M2 |

## 5. Releases and people with access

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL58 | The cluster refuses an image that is unsigned or not in the deployment log | [SC3][r1331], new | Test on the cluster | M2 |
| GL59 | `/api/v1/meta` returns the digest that is running. The CLI warns when that digest is not in the log, or when its entry is not signed by an owner key and a co-approver key on the approver list. It reports an emergency deploy as one. The reserve's key does not count (SY31†) | [SC2, SC9][r1331], SY31†, new | Test | M2 |
| GL60 | Every script a hosted origin serves is byte for byte the one in the logged image. No CDN or edge layer is in the path | [SC2][r1331], new | Test against the running service | M2 |
| GL61 | Every way into production is listed: shells, database consoles, port forwards, the hosting company's and the restore site's consoles. Each one either goes through the broker that grants access per use, or is on the published list of ways that are not recorded. The list also names the owner's two shares of each escrow, which open the keys without a production session, and says that someone the owner trusts can reach one of them (H48) | [R3, R8][r1312], [addendum 2][r1312a2], SY19†, new | Drill, with an independent reviewer | M2 |
| GL62 | Every production shell session appears in the feed of every org on the instance, with name, reason, start and end. Each deploy appears there too (SC2). The person using it cannot suppress or change the entry | [BD14][r1317], new | Test, then a drill with the co-approver | M2 |
| GL63 | No npm package can be reached from the key origin's bundle, or from the fallback chunk. Any Go module beyond the standard library and `golang.org/x/crypto` has a written justification | [SC5, SC6][r1331], new | Test at build time | M2 |
| GL64 | **The passkey test, part 1, has run, and the branch it selects is built.** It checks in Chrome, Firefox and Safari that a real passkey gives the same secret on the key origin each time, that the key origin can sign in to the API, and that the envelope can be bound to the session. If all pass, that is branch A. A failure in one of them selects branch B, and H14B replaces H14A. Either result clears this gate | [SC6][r1331], [prototype][r1614], new | Owner, with the test script in the prototype ticket | M2, for browser use of Sealed values |
| GL65 | **The passkey test, part 2.** For branch A, the owner has decided whether the number of confirmation prompts is acceptable, and that form is built. If it is not, branch A ships without them, and H14A-wide replaces H14A. Either answer clears this gate. Branch B does not need it | [SC10][r1331a], SY14†, new | Owner | M2, for browser use of Sealed values |
| GL66 | The app origin cannot create or use a passkey of the key origin. No server accepts a passkey for the bare hosted domain. Chrome, Firefox and Safari | [IR4][r1328]†, new | Test, and by hand in Safari | M2 |
| GL67 | A support grant gives no value or key and allows no write. None exists without an approval that carried a holder key. Expiry and revocation end access at the next request. At most one is active per org. Every object opened is in the trail | [S1 to S14][r1316], new | Test | M2 |
| GL68 | Each task in section 14 is accepted by a named person, who is never the owner. That is one person, or two who share the tasks. They may work for a firm, which then names at least two people | [SC1][r1331], SY29†, new | Co-approver, asked by the owner | M2 |
| GL175 | With everything the co-approver can open (the evidence store, alerts, copies of notices), a scan with planted names finds no name that an org gave to something inside it, no free text and no name of a contact. An org's name never appears there without its org id. Looking up an invoice shows its number and state only, so no company name | [BD12][r1317], SY27†, SY29†, new | Test, then a drill with the co-approver | M2. For invoices M3 |
| GL69 | Security claims in customer-facing text come only from copy in this repository. CI refuses banned phrases and requires the approved wording. The gate 9 reviewers confirm once that the wording matches the design | [G5, G11][r1333], new | Test, then Cryptographers | M2 for the test, M3 for the confirmation |
| GL70 | Until gate 9 passes, the signup page, the DPA and the honest statement say that the external review of the cryptography is not finished, and tell people not to store real production secrets in the beta (H42) | SY17 (owner, † for the three places), new | Test | M2 |
| GL179 | A service account can limit the networks it works from, in every org. A token or federation binding used from outside its list gets the same `401` as a revoked one, over REST and MCP, and the org's trail records it. If the trail cannot be written, the answer is a server error. Through the hosted ingress, the address Hikyo decides on is the caller's own, not a proxy's. That is checked again after every change to the ingress or the trusted proxy setting. Until this passes, H51 must not be used | [Allowed networks](../adr/machine-identities.md#amendment-allowed-networks) (owner, 2026-12-22), new | Test, then by hand through the hosted ingress | M4 |

## 5a. Sign-in per org

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL71 | An identity from an org's own provider reaches no other org, no account page and no instance function. Tested on every entry point | [SS1, SS5][r1321], [corrections][r1321a]†, new | Test | M2 |
| GL72 | No sign-in or SCIM call takes over an existing account. SCIM finds accounts only inside the org's own provider, or through an instance-provider binding that an instance admin approved | [SS6, SS8, SS16][r1321], [correction][r1321a]†, new | Test | M2 |
| GL73 | With enforcement on, the last admin who can sign in is never removed, by SCIM, by a provider removal or by themselves | [SS18][r1321], [SS26, SS27][r1321a], SY16†, new | Test | M2 |
| GL173 | A SCIM binding that waits for approval accepts a request that only sets `active` to `false`, and ends that person's access in the org, given by hand or by that binding, with the exceptions in scim-provisioning § 5.3. Every other request is refused with no effect: reads, `DELETE`, group changes, `active:true`, and a request that also changes something else. The org's last `manage-members` grant is kept. A binding whose provider is disabled or removed refuses `active:false` too | [SS16][r1321], SY28 (owner, † for the exact form), new | Test. Then once with a real directory, to see what it sends while the binding waits | M2 |
| GL174 | Removing a provider that would delete the account of a key holder in a Sealed org does nothing until the person who removes it has confirmed it, after seeing how many such accounts go per org id. A machine cannot confirm, and a removal that a machine starts waits for a person who may remove that provider. If more accounts are affected by then, it asks again. Disabling a provider works at once and deletes no account | [SS27][r1321a], SY28 (owner, † for the details), new | Test | M2 |
| GL74 | `active:false` ends the org's sign-ins and the person's access in the org, given by hand or by that binding, with the exceptions in scim-provisioning § 5.3. The org's last `manage-members` grant is kept. `DELETE` removes the account and all grants if it exists only through that provider. A merge keeps the existing account's key and drops the other one's slots | [SS20, corrected][r1321a]†, [SS28][r1321a], SY16†, new | Test | M2 |

## 6. Incidents and lifecycle

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL75 | An org cannot publish before it has a security contact. Contacts are confirmed every 6 months. A bounce alerts every org admin | [BR2][r1318], new | Test | M2 |
| GL76 | Notices contain no link and no request for credentials | [BR][r1318], new | Test on the templates | M2 |
| GL77 | Each incident class selects exactly the steps in its row, the two added classes† included. The guided rotation resumes after an interruption, and every step ends with an outcome | [BR8, BR10][r1318], SY9†, new | Test | M2 |
| GL78 | Environments marked by an incident refuse writes under the old key version | [BR12][r1318], new | Test | M2 |
| GL79 | Losing the whole datastore leaves the incident record and the notice statuses intact | [BR11][r1318], new | Drill | M2 |
| GL80 | The co-approver receives every customer notice, without the names that SY29† hides | [BR][r1318], new | Drill, with the co-approver | M2 |
| GL81 | A restore drill sends the restore notice to every org, and each person sees the message at sign-in | [BR16][r1318b16], new | Drill | M2 |
| GL82 | Every path refuses according to both the suspension and the key state. The stricter one wins. No suspension refuses a security action, but its rate limit per caller still applies | [OL1, OL2][r1325], new | Test on every path | M2 |
| GL83 | Ending a suspension never reopens a cut-off org | [OL][r1325], new | Test | M2 |
| GL84 | A restore replays the erasure ledger before serving. A deleted org, an erased member, an erased personal value, a suspension and a cut-off all survive it | [OL11][r1325], new | Drill | M2 |
| GL85 | After a shred, no audit copy of that org gives a personal field. The second receipt waits until no backup holds the org | [OL4, OL6, OL10][r1325], new | Test, then a drill | M2 |
| GL86 | Hikyo has a written runbook for rotating its own keys after each incident class | Section 9.3 of the specification, new | Owner approves it | M2 |

## 7. Addresses

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL87 | The owner has bought the hosted domain, a separate domain that the owner chose, and has chosen the registrar, DNS host and certificate authority. The holder meets the registry's conditions, and the runbook says how that stays so. No passkey page is served before the domain is bought. DNSSEC, CAA, HSTS, the watch on certificate logs and the registrar lock are verified. A test shows that one person cannot change the zone without both being alerted. The HSTS preload list and the Public Suffix List are separate owner decisions | [IR3][r1328]†, new | Owner, then a drill with the co-approver | M2 |
| GL88 | A cookie set from another host on the hosted domain cannot affect a sign-in, SAML included. A cross-origin request from another instance is refused | [IR][r1328]†, new | Test | M2 |
| GL89 | Before sign-in, neither content nor timing tells a known account from an unknown one, or an org without its own sign-in from an unknown org. On every path that creates **or renames** an org, neither content nor timing tells a taken name from a free one. An invitation leads with the inviter's verified address, and says how it was verified (GL176). The invitation shows the org id, says that the org chose its name, has a fixed subject, and stops at 30 an hour | [IR7][r1328], [SA7][r1613]†, SY27†, new | Test | M2, and always before public signup opens |
| GL170 | **Joining.** Someone cannot join an org that resembles one of theirs without passing the stop page, in the web app, the CLI and the API, nor link an account at that org's own sign-in. **Members.** When their org gets a name that resembles another org of theirs, or they were added to such an org without accepting, the server refuses the requests of their own session into that org until they confirm, which they can do in the web app, the desktop app and the CLI. Meanwhile service accounts, CI that uses them, the operator, adapters, SCIM and developer credentials keep working, and so do the emergency cut-off and every other security action, revoking access, the lists needed for that, and leaving. An account that is deleted after the rename locks nobody out. **Exception.** The page stays away only when the new org's creator, and the last person to rename it, are at that moment admins of the new org and of every org of the joining person that it resembles. For a member after a rename, only the person who renamed it counts. After a signup the creator is the person who signed up, and not the account behind the signup policy. An instance grant, a support grant or emergency access does not count, and making a real admin an admin of the new org changes nothing. **Silence.** The refusal and the confirmation are in the instance trail. No trail of an org, member list, usage figure, SCIM or other answer, mail, export or response time that the inviter or an admin of either org can see shows that a page appeared, a request was refused for it, or someone confirmed | SY27†, new | Test | M2, and always before public signup opens |
| GL171 | With the setting on, creating or renaming an org to a name that contains "hikyo" is refused, and so are the four bare names. That includes spellings that differ only in what SY27's first rule ignores, such as "H.i.k.y.o" and lookalike letters. The answer does not depend on which orgs exist. The org for Hikyo's own configuration still works. The setting is off by default, and on at every hosted instance. Whatever the setting, every instance refuses invisible characters in a new name, except those that a script needs | SY27†, new | Test | M2, and always before public signup opens |
| GL176 | An admin who signs in only through their org's own provider can invite by email after one confirmation. They reach that page with only that sign-in, and the address then counts only for that org. **Provider:** an address counts only with the setting on and the claim that SY27's table names. A missing, false or text value never counts, nor does Entra's `email` alone, a guest or a personal Microsoft account, nor a Google address outside Gmail without `hd`. An org's own provider has no such setting. When the provider states another address, the old one stops counting. **Mail:** the link works once, for 1 hour, and only for the signed-in account that asked. Opening it changes nothing. The mail holds no text that a person or an org wrote, and stops at its own limits. Signup mails to the same inbox do not use those up. The answer is the same, in the same time, for a known and an unknown address. **Use:** the address cannot sign in, link or find an account | SY27†, new | Test. Once with real accounts: Google with and without `hd`, and an Entra member, guest and personal account | M2, and always before public signup opens |
| GL90 | A full instance refuses a new org on every path that can create one, and still accepts an invited member | [IR8][r1328]†, [HA7][r1327], new | Test | M2 |
| GL91 | Before sending a key or token, every client refuses: an epoch key with a missing or wrong signature, a hosted origin without a record, an expired record, a lower sequence, a record for another origin, a record whose second signature is the reserve's key, and an approver list that is older, not signed by every release recovery key, or not signed by a co-approver or the reserve on the version before it. That last check covers each step from the newest list the client knows (SY31). Spelling variants of the domain do not skip the check | [IR11 to IR14][r1328]†, SY31†, new | Test | M2 |
| GL92 | A request sealed for one instance is refused by another. So is a federation token | [IR][r1328]†, new | Test | M2 |
| GL93 | The front page has no script. The front page and every hosted page load nothing from a third party | [IR5][r1328]†, new | Test | M2 |
| GL94 | A hosted instance refuses to enable remotes, pairings or workspace origins | [IR9][r1328]†, new | Test | M2 |
| GL95 | A drill replaces an approver's key, with a co-approver's signature on the new list, and then an instance signing key. Clients that were not upgraded keep working after both. A runbook covers the case that neither a co-approver nor a reserve can sign: a client release with a new starting list, tried out once, and a notice to every org at least 30 days before | [IR12][r1328]†, SY31†, new | Drill, with the co-approver | M2 |
| GL177 | **A reserve co-approver is on the approver list.** They come from outside the owner's circle, do not work for the co-approver's firm, and are not the person of GL172. They have accepted in writing to sign for a replacement. A drill replaces the co-approver's key with only the reserve's signature beside the release recovery keys, and clients that were not upgraded keep working | SY31 (owner, † for the details), new | Owner names them. Then a drill with the reserve | M3 |

## 8. Signup, abuse, billing and the audit allowance

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL96 | With the instance's mail budget for signup used up, federated signup, an org's own signup page, sign-in and the mail that confirms an inviter's address (GL176) still work. With the local new-org budget used up, federated signup still creates an org | [SA3][r1613]†, new | Test | M2 |
| GL97 | A signup request gives the same status and body for an address with an account, without one, and over its mail limit. A statistical test cannot tell the response times apart. The refused-domain answer is the same with or without an account, and so is the answer to a failed signup check. A `+alias` address is accepted | [SA4, SA6][r1613]†, SY25†, SY26†, new | Test | M2 |
| GL98 | A signup that failed any step leaves no custody key, org key or genesis entry | [SA1][r1613]†, new | Test | M2 |
| GL99 | Changing addresses inside one IPv6 /64 does not get past the limit. A request on one signup page leaves a link from another page working | [SA2, SA4][r1613]†, new | Test | M2 |
| GL100 | A hosted instance does not open signup while any default limit, the audit allowance included, is empty or zero | [SA8][r1613]†, [AS][r2058]†, new | Test | M2 |
| GL101 | The signup page makes no third-party request, the signup check included, and its content security policy enforces that without a new exception | [gate 7 of the signup ticket][r1613]†, new | Test | M2 |
| GL102 | No machine can set an abuse suspension. One needs a term, evidence and reasons. A sixth in 24 hours needs a second person. It stays in force during a contract-end notice and after a billing release. An account that has only `org-accounts`, the hoster connection or the co-approver cannot set one | [SA12 to SA16][r1613]†, SY18†, new | Test | M2 |
| GL103 | Signals carry only the listed fields. A scan with planted names finds none. The reply to an abuse report does not show whether its token matched | [SA9, SA11][r1613]†, new | Test | M2 |
| GL104 | Signup, with its check, meets WCAG 2.2 AA with a keyboard and a screen reader. The check says when it runs, is done or failed, and renews an expired challenge without losing what was typed | [SA][r1613]†, new | Maintainer, by hand | M2 |
| GL165 | With the signup check on, creating an org by email without a solved, unexpired and unused challenge is refused before any mail is sent or budget is charged. The same challenge used twice, on two nodes at once, passes once. Federated signup, an org's own signup page and sign-in ask for no check. The setting is off by default | SY25†, new | Test | M2 |
| GL166 | The time the check takes is measured on a slow phone, and the difficulty is set from that. ALTCHA's behaviour collection, image and audio codes, hosted service and logo link are absent from the build | SY25†, new | Test, then a maintainer by hand | M2 |
| GL167 | An inbox with 3 free orgs is refused a fourth, by email and by federated signup, also through `+alias` spellings and with two requests at once. The refusal appears only after the inbox is proven. Deleting an org, or raising its limits, gives a place back. No existing org is touched, and no trace of the inbox stays once its org is gone. The cap is off by default | SY26†, new | Test | M2 |
| GL105 | One abuse report runs from start to finish on a test org, appeal and reinstatement included | [SA15][r1613]†, new | Drill, with the second person | M2 |
| GL106 | **Public signup** opens only after gate 7 has passed and the instance cap is raised. Before that, an org needs an invitation | SY20†, new | Owner | M2, for public signup only |
| GL107 | Someone besides the owner is named to decide appeals and to approve one person's sixth abuse suspension within 24 hours | [SA14, SA15][r1613]†, new | Owner | M2 |
| GL108 | Nothing in the core names a plan, price, subscription, invoice or payment, and the core makes no call to a billing system. The hosted configuration sets no default limit to zero | [MB1][r1324]†, new | Test | M2 |
| GL109 | A script with only the public API and a self-hosted instance can read usage, set limits, schedule and release a billing suspension, and redeem an account link | [MB2][r1324]†, new | Test | M3 |
| GL110 | The hoster connection is refused on every endpoint outside its list and beyond every bound. A cut below current use waits 7 days | [MB6][r1324]†, new | Test | M3 |
| GL111 | The usage report and the account link never carry a planted name, email address or principal id | [MB5, MB7][r1324]†, new | Test | M3 |
| GL112 | The end-of-contract path does not advance without a second person, before its minimum periods, for a closure of the service or a region before 90 days have passed since the closure notice that the instance records, or for fewer than all orgs on the instance at once (an instance is in one region, so closing a region closes each instance there), after a release or withdrawal, or for non-payment while the hoster connection has been silent for 48 hours. An invoice for time under an abuse suspension cannot start it. No key destruction is requested until 15 minutes after the second confirmation, and a release ordered before that request always stops it. One org admin can end the contract, and any admin can stop that, the one who started it included (MB14) | [MB12 to MB15][r1324] (owner for the two confirmations, the admins and the 90 days, † for the rest), [SA16][r1613]†, SY18†, new | Test | M2 |
| GL113 | A confirmation without the co-approver's signature is refused, also from an instance administrator who made a second account, and so is one with the reserve's key. The server refuses a new approver list that no co-approver and no reserve on the version before it signed | [MB13][r1324]†, SY18†, SY31†, new | Test | M2 |
| GL114 | It is known for each custody provider whether a requested destruction can be cancelled, and for how long. The runbook and H30 match the answer | [MB15][r1324]†, new | Owner, by asking the providers | M2 |
| GL115 | A billing release never reopens a cut-off org, and never stops a path started by the customer, by closure or by law. It lifts only a suspension for an overdue invoice. A refund triggers no release | [MB15][r1324]†, SY10†, new | Test | M3 |
| GL116 | Forged, repeated and out-of-order payment events change nothing | [MB][r1324]†, new | Test | M3 |
| GL117 | No instance and no key origin loads a script from the payment provider or the billing service | [MB][r1324]†, new | Test | M3 |
| GL118 | With the billing service off for 72 hours, every org keeps working. After 48 hours of silence no scheduled suspension, limit cut or path for non-payment advances | [MB][r1324]†, new | Test, then a drill | M3 |
| GL119 | A restore keeps path stages, confirmations, scheduled suspensions and settlement ids | [MB][r1324]†, new | Drill | M3 |
| GL120 | An org held for 7 days at its audit allowance loses no row. Every operation has its event, and every refused request is in a summary, also after a node dies | [AS4, AS6][r2058]†, new | Test | M2 |
| GL121 | One account floods until the org is held. The other accounts work as usual for 7 days, one that works only on weekdays included | [AS4][r2058]†, new | Test | M2 |
| GL122 | 100 requests at once from a held caller, over all nodes, write no more than its balance plus one. Creating and deleting accounts gains nothing. Every security action works while held | [AS4, AS5][r2058]†, new | Test | M2 |
| GL123 | The counts match the rows in the trail, also after an appender restart and a site restore. Pruning keeps up, and removes nothing before its period ends. The counting keeps up with the row rate of the test load G. The 80% and 100% mails arrive, and nobody can turn them off | [AS][r2058]†, new | Test, then a drill | M2 |
| GL124 | A self-hosted instance with an empty limit behaves as before | [AS][r2058]†, new | Test | M2 |

## 9. Load

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL125 | The write latency across three zones is measured on the real database before anyone quotes a latency target | [LT7][r1620]†, new | Drill | M3 |
| GL126 | The test load G (50 fetches and 5 transit operations a second, from 1,000 orgs) for 60 minutes with three zones, and again with two. Then the step-up that finds the capacity C, the cross-org run, the phase with 30 junk orgs at their limits and audit allowance, and a phase with the instance cap switched on. Rows loaded beforehand are dated outside the 7-day window | ADR gate 7 in detail, [LT1 to LT6, LT10, LT21][r1620]†, [AS][r2058]†, SY20†, SY24† | Drill. Costs money, so the owner approves it first | M3 |
| GL127 | Closing a pair takes at most 60 seconds at the test load G, 20 times in a row, and never stalls a request for more than 1 second | [LT12][r1620]†, new | Drill | M3 |
| GL128 | The node with the appender is killed at the test load G. The backlog is gone within 40 seconds of takeover, with no evidence deadline missed | [LT18][r1620]†, new | Drill | M3 |
| GL129 | The appender keeps up with the row rate at the instance fetch cap. When it stops for 10 minutes, orgs with an allowance are held, and released once it catches up. One org flooding does not push another beyond its fetch target | [AS][r2058]†, [LT18][r1620]†, new | Drill | M3 |
| GL130 | The instance warns at 35% and closes to new orgs at 50%, for each measure | [LT11][r1620]†, new | Test. The values come from gate 7, so before M3 the operator enters low, provisional ones | M2 |
| GL168 | The owner gets a message at 50%, 75%, 85%, 90%, 95% and 100% of each measure, and reminders daily from 90%, every 4 hours from 95% and hourly at 100%, until the measure drops. Acknowledging one stops neither the reminders nor the next level. They arrive with the database stopped and its volume full | SY22†, new | Test, then a drill | M2 |
| GL169 | With the volume full, every audited operation is refused with a clear error, nothing is delivered or changed without its audit row, and nothing is pruned. The instance recovers once the volume grows | [AS6][r2058], SY22†, new | Test | M2 |
| GL131 | The instance forecasts its storage from the growth of the orgs it already has, and alerts 6 months before it passes the tested restore limit. It closes to new orgs on default limits at 80% of their shared half | SY20†, new | Test | M2 |
| GL132 | On-call has at least 5 days before junk orgs fill the free half, with the exempt security actions counted. The cap on fresh orgs is set from that | [AS][r2058]†, SY12†, new | Test on the configured numbers | M2, for public signup |
| GL133 | Bytes per audit row and per order row are measured on the final schema, and the sizes are computed again | [AS][r2058]†, [LT19][r1620]†, new | Test | M2 |
| GL134 | An import runs during the load mix | SY11†, new | Drill | M4 |
| GL180 | When every adapter sync of one org is slow, another org's sync still starts promptly, on one node and on three. With several slow orgs at once, no org waits behind another's whole backlog. At most one sync per target and four per org run, on both engines | [#2217](https://github.com/Hikyo-Org/Hikyo/issues/2217), ADR decision 10, new | Test | M4 |

## 10. Import

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL135 | A Standard and a Sealed source arrive byte for byte, multi-line and empty values, parameters, rules and key groups included. Round trips pass in all three directions | [IM][r2053]†, new | Test | M4 |
| GL136 | Nothing is left behind silently. A test covers every org-owned table, and every instance-owned one that an org uses, such as sign-in providers and federation issuers. It fails on one without an entry. A list the person may not read shows as "not checked" | [IM][r2053]†, new | Test | M4 |
| GL137 | No credential, personal value, draft, old revision or audit row reaches the new org. No value appears in the plan, manifest, report, logs, errors or on disk, also after a crash | [IM][r2053]†, new | Test | M4 |
| GL138 | With an invalid or missing instance record on a hosted side, no value and no holder key is sent | [IM][r2053]†, new | Test | M4 |
| GL139 | Stopping at any step and starting again gives the same result, with no overwrite. An unfinished project is reported as such | [IM][r2053]†, new | Test | M4 |
| GL140 | Machine credentials, instance grants and support grants are refused. So is an import with fewer than two key holders, a missing holder key or limits that are too low, before the first write | [IM][r2053]†, new | Test | M4 |
| GL141 | A change in the old org between plan and run stops that project, a change during the read included. The last check names every key that changed since | [IM][r2053]†, new | Test | M4 |
| GL142 | The new environments have no slot the instance can open. Required rules and protection are in force before a project counts as imported | [IM][r2053]†, new | Test | M4 |
| GL143 | The largest supported project finishes inside the 15-second transaction limit, the last definitions change included. Large values are split over several requests by size. The owner sets that largest size first, on the implementation ticket's proposal, since nobody has yet | [IM][r2053]†, new | Test | M4 |
| GL144 | The run refuses a project it did not create, and never reads a tripwire value. It does not say "done" while the re-create list has entries. `value.imported` shows its source as stated by the client | [IM][r2053]†, new | Test | M4 |

## 11. Company, law and contracts

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL145 | The company (BV) exists, and holds the trademarks and release control | [CR1, CR10][r1339], new | Owner | M2 |
| GL146 | A lawyer has confirmed the reading of the Cyber Resilience Act in CR1 | [CR1][r1339], new | Counsel | M2 |
| GL147 | Registration for reporting is done, the reporting runbook exists, and a deputy is named | [CR3][r1339], new | Owner | M2 |
| GL148 | The risk assessment and the mapping to Annexes I and II are published | [CR7, CR8][r1339], new | Owner, prepared by maintainers | M2 |
| GL149 | Counsel has reviewed the DPA and answered the questions in the draft, whether the shred agreed in advance holds as the customer's consent included, and whether an objection that does not hold a change satisfies GDPR Article 28(2) (SY23†). **The draft has had no legal review** | [DP][r1621]†, new | Counsel | M2 |
| GL150 | The BV has signed the DPA version in use | [DP2][r1621]†, new | Owner | M2 |
| GL151 | Every listed company has signed a contract with the same duties, and the clause that lets customers step in if the BV disappears | [DP][r1621]†, new | Owner, with counsel | M2 |
| GL152 | A region's list has real names and every field before its first org, the place of a site restore included | [DP7][r1621]†, SY4†, new | Owner | M2, per region |
| GL153 | No org exists without an accepted DPA and a privacy contact, on any plan. The stored hash matches the text the customer can download. A new version does not bind an org that has not accepted it | [DP3, DP5][r1621]†, new | Test | M2 |
| GL154 | A drill sends a sub-processor notice to every org in a region and records each as sent, delivered or bounced. The mail has no link | [DP6][r1621]†, new | Drill | M2 |
| GL155 | An objection shows that it ends the contract on day 44, and any admin can withdraw it. An objection by mail never ends a contract by itself, and lapses unless an admin confirms it by day 44. The product and the notice say, before the admin confirms, that the change goes ahead anyway | [DP6][r1621]†, SY23†, new | Test | M2 |
| GL156 | A change cannot be marked as started before day 30 has ended, or before 72 hours on the urgent path. An objection does not hold it. The notice gives the last day, day 23, on which an org can start deleting itself and be gone in time, because deleting takes 7 days, and says that this needs two admins, or one with a recovery key. The urgent notice says that there is no such day | [DP6][r1621]†, SY23†, new | Test | M2 |
| GL157 | Org ids disappear from incident records 5 years after the final report, unless a hold is set | [DP8][r1621]†, new | Test | M2 |
| GL158 | Every period in the DPA and the privacy notice equals the configured one. A check of the running service finds no other place that keeps an org id | [DP8, DP9][r1621]†, new | Test, then a drill | M2 |
| GL159 | Every security measure in the DPA is true on launch day and matches the honest statement | [DP][r1621]†, [G5, G11][r1333], new | Owner, with an independent reviewer | M2 |
| GL160 | The terms are settled: the periods in MB11 to MB14, notice of default, and whether consumers are accepted. So are the retention periods | [MB][r1324]†, new | Owner and counsel | M3 |
| GL161 | A payment provider is chosen and under contract | [MB][r1324]†, new | Owner | M3 |
| GL162 | Counsel confirms the terms of use, a suspension for abuse without an end date, and how the Digital Services Act applies | [SA][r1613]†, new | Counsel | M2 |

## 12. What the attested unsealer would have added

The operator trust boundary ticket set four gates. Two depended on an attested unsealer: that clients check its attestation against the public log, and that it refuses anything outside the signed org policy. GA launches without it ([addendum 2][r1312a2]), so they are **not GA gates**. They return with the unsealer after GA. The server now enforces the signed org policy, which GL35 tests. The other two stay: raw bearer tokens are refused (GL11), and the setting for values in the web app is chosen at signup, and every change is recorded and sent to every admin:

| Gate | What must hold | Source | Cleared by | Blocks |
| --- | --- | --- | --- | --- |
| GL163 | The web value setting is chosen at signup. A change to it is written to the trail and sent to every admin | [R4][r1312], SY3†, new | Test | M2 |

## 13. Areas without gates of their own

The tickets on hybrid cryptography, regions, sign-in per org, day-to-day use and vocabulary set no separate acceptance gates. Their behaviour is covered as follows: hybrid cryptography by GL9 and the TLS gate in section 2, regions by the launch gate in section 3 and the list gates in section 11, and day-to-day use by GL4 and GL11. The gates for sign-in per org in section 5a are new. This document wrote them, not the ticket.

## 14. The co-approver's tasks

This is the only full list. Other documents point here. One person may hold all of it, or two may share it, and they may work for a firm (accepted by the owner on 2026-12-22, SY29). Each task has one named person. They do not see the names inside an org, free text or the names of contacts, but may see an org's name, with its id beside it (SY27).

**The reserve** (SY31, accepted by the owner on 2026-12-22) is named on the approver list before the first paying customer (GL177). Their only fixed task is to sign the list that replaces the co-approver, when the co-approver cannot or will not. Their key counts for nothing but a new approver list (†). For the other tasks SC8 makes a named backup a goal, not a requirement.

| Task | From |
| --- | --- |
| Approve each deploy to hosted production, and sign its entry in the deployment log. Before that: check that the image is a signed release from `main`, and **read the changes since the last deployed release** in the security-related code (cryptography, sign-in, release trust, CI workflows and the web key code). Review each emergency deploy afterwards | [SC1, SC7, SC8][r1331] |
| Approve changes to the root key, its policy and the custody key policies at the key service | [R3][r1312] |
| Hold one of the three escrow shares of the root key, and one of the backup key. Each share has one holder, also when two people share the tasks (SY29†). This does not stop the owner, who holds the other two of each (SY19). If the owner cannot act, rebuild a key together with the person the owner trusts, who can reach one of the owner's shares. If the owner hands the third shares to a notary or bank later: make the new keys together, watch the old shares being destroyed, and from then on sign before a share is released | [K8][r1314] |
| Sign the restore epoch after an instance restore, and the record when the evidence store moves. There is no way round this if they cannot be reached | [RB7, RB8][r1345] |
| Close an incident together with the owner, receive every customer notice, and read the detector's alerts | [BR4][r1318], [BD12][r1317] |
| Approve changes to DNS, the registrar, the certificate account and the front page. Where a supplier cannot enforce two people, hold half of that login. Receive an alert for every such change | [IR3, IR5][r1328]† |
| During a restore at another site, approve the DNS change to that site, within the 4 hours of the restore | [IR3, IR16][r1328]†, [HA10][r1327] |
| Clear the opening of each region, together with the owner | GL32 |
| Take part in the drills: both escrows (GL15, GL16), key changes at the key service (GL17), the evidence store's retention (GL31), the restore epoch (GL39), the site restore (GL46), the production access feed (GL62), customer notices (GL80), a DNS change (GL87) and replacing an approver's key (GL95) | The gates named |
| Sign each instance record, every 30 days | [IR12][r1328]† |
| Sign each new version of the approver list. That includes the one that names the reserve, and the one that names their own successor. Without this signature or the reserve's, the list does not count | SY31 (owner for a list that replaces a co-approver, † for every other version) |
| Confirm the cut-off, and later the shred, at the end of a contract **and for a legal deletion order**. For non-payment, look the invoice up at the payment provider at that moment. Only its number and state are shown (SY29†) | [MB13][r1324] (owner for the two confirmations, OC3, † for the rest), [OL8][r1325] |
| Work from the EEA, sign the same duty of confidentiality as staff, and keep the copies of notices and alerts for 365 days and no longer | [DPA draft](../research/hosted-dpa-content.md), Clause 7.4(b) and sections 6.3 and 7† |

<!-- links -->

[r1312]: https://github.com/Hikyo-Org/Hikyo/issues/1312#issuecomment-6836284774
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
[r1327]: https://github.com/Hikyo-Org/Hikyo/issues/1327#issuecomment-7225668252
[r1328]: https://github.com/Hikyo-Org/Hikyo/issues/1328#issuecomment-7929946361
[r1329]: https://github.com/Hikyo-Org/Hikyo/issues/1329#issuecomment-7478054935
[r1330]: https://github.com/Hikyo-Org/Hikyo/issues/1330#issuecomment-6971877865
[r1331]: https://github.com/Hikyo-Org/Hikyo/issues/1331#issuecomment-7218738089
[r1331a]: https://github.com/Hikyo-Org/Hikyo/issues/1331#issuecomment-7225634591
[r1332]: https://github.com/Hikyo-Org/Hikyo/issues/1332#issuecomment-6983658828
[r1333]: https://github.com/Hikyo-Org/Hikyo/issues/1333#issuecomment-7218717925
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
