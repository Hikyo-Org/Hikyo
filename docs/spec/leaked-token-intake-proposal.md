# Leaked tokens on the hosted service: amendment proposal

Status: **decided by the owner on 2026-12-23: 1B, 2C, 3C, 4B and 5A, each as recommended. The amendment is not locked, and no locked ADR has changed.** Section 7 says what the lock still needs, and section 9 lists the work in order. This document extends the [hosted GA specification](./hosted-ga.md) and its [amendment proposals](./hosted-ga-amendments.md), and follows the amendment procedure in the [oss-mechanics ADR](../adr/oss-mechanics.md) (Governance).

## 1. The decision

People commit tokens to public repositories by accident. GitHub scans for them and can report each match to the company that issues the token. Should the hosted Hikyo service receive those reports and act on them by itself?

| No. | Question | Options | Decided by the owner |
| --- | --- | --- | --- |
| **Q1** | Do we join and act automatically? | **A.** Keep it manual: a person looks up the org when someone reports a token (SA11). **B.** Join GitHub's program and act automatically | **B**, built once the first hosted instance runs. Building it blocks no milestone |
| **Q2** | How does a report reach the right instance? | **A.** Put an instance hint in new tokens. **B.** Send the token's hash to every instance. **C.** Publish the hashes in one list that every instance reads | **C** |
| **Q3** | What happens to a leaked token that an org owns? | **A.** Always revoke at once. **B.** Always warn only. **C.** The org chooses, and the default is revoke at once. **D.** The org chooses, and the default is warn, then revoke after 24 hours | **C** |
| **Q4** | What about tokens of self-hosted instances, which GitHub will also send us? | **A.** Discard them. **B.** Let any instance read the list, without the locations, off by default | **B**, in the same release |
| **Q5** | Can a leaked **recovery key** be recognised? | **A.** Yes: store its hash when it is made. **B.** No | **A**. The design must be settled before the Sealed protocol freezes (section 9) |

**What B costs.** One small extra service to run, changes to ten ADRs, and a dependency on GitHub accepting us. Hikyo would also receive live tokens of self-hosters (Q4). **What A costs.** A leaked token stays usable until a person notices, reports it, and an admin reacts.

The answers came before the GA amendment pull requests opened, so the change can share the set's one 14-day public notice.

## 2. What GitHub requires

Read on 2026-12-22 in GitHub's [partner program page][gh-partner]. The page describes the process. The **terms of participation are not public**: GitHub sends them after the first email, so nobody has checked them.

| Topic | Requirement |
| --- | --- |
| Joining | Email `secret-scanning@github.com`, receive the details, agree to the terms |
| Per token type | A unique name, a precise regular expression, the endpoint's URL, and a **test account** for the service |
| Recommended format | A unique prefix, high entropy, a 32-bit checksum. Hikyo's `hik_` tokens have all three |
| Endpoint | Public, takes an HTTP `POST` with a JSON array. Must handle many matches without timing out |
| Each match | `token`, `type`, `url` (may be empty) and `source`, such as `commit`, `gist_content`, `npm` or `action_logs` |
| Signature | ECDSA P-256 with SHA-256 over the **raw** body, in `Github-Public-Key-Signature`. The key is chosen by `Github-Public-Key-Identifier` from [GitHub's public key list][gh-keys]. GitHub "strongly recommends" checking it. We would require it |
| Answer | No required response body is documented. Reporting back whether a match was real is **optional** |
| Action | Up to us. GitHub recommends treating every reported secret as "public and compromised" |

What gets reported: matches in public repositories and public npm packages. A match in a private repository goes to that repository's admins, not to us.

**Not documented, so ask GitHub:** whether a failed delivery is retried, the normal timeout (30 seconds applies to partners who send feedback), the largest batch, whether old commits are scanned when a pattern is added, and whether a small provider is accepted.

**What others do.** GitHub [revokes its own tokens][gh-revoke] when they reach a public repository or gist, and cannot restore them. AWS attaches a [policy that denies certain actions][aws] and leaves the key in place. That half measure does not fit Hikyo: reading secrets is all that a leaked workload token is good for.

## 3. The design (1B with 2C)

```text
GitHub --signed POST--> intake --> list of hashes <--reads-- instance eu-nl-1 --> match? act
                        (forgets the token)       <--reads-- instance eu-de-1 --> no match, discard
```

1. **Receive.** A small **intake** service, run in the EEA outside every instance, checks GitHub's signature on the raw body. Without a valid signature it refuses, before parsing anything.
2. **Hash.** It checks each token's checksum offline and drops failures. For the rest it computes the SHA-256 of the whole token. That is exactly the **check value** an instance already stores (`ArtifactVerifier` in `internal/crypto/bearer.go`).
3. **List.** It stores the check value, type, source, location and time, for 30 days. Then it answers GitHub with an empty `200`. The token exists only in memory.
4. **Read.** Every hosted instance fetches new entries once a minute, with a read-only credential of its own.
5. **Match.** The instance looks for the check value among its own live credentials. On a match it acts (section 4). Otherwise it discards the entry.

The intake never learns whether a token matched, or where. An instance that was down reads what it missed. A restore needs nothing extra for tokens, because every restored token is dead for good ([machine-identities ADR](../adr/machine-identities.md)). Recovery keys do survive a restore, so the instance then reads the whole list again.

### Why a list (Q2)

| | A. Hint in new tokens | B. Send the hash to each instance | C. A list that instances read |
| --- | --- | --- | --- |
| Works for existing tokens | No | Yes | Yes |
| Changes the token format | Yes, and every client that parses it | No | No |
| Tells a finder which instance to attack | Yes | No | No |
| Instance is down when a report arrives | The intake must queue and retry | The same, per instance | Nothing to do. It catches up |
| New way into each instance | Yes, a write endpoint | Yes, a write endpoint | **None** |
| Can later serve self-hosters | No | No | Yes |

Instances still share nothing with each other. The list is one-way, and holds no org, no member and no answer. [IR1][r1328] rejected a shared front door because it would see every request and know which org is where. This does neither.

**Also rejected:** passing GitHub's signed request on to every instance. Nobody could forge a report, not even the intake. But the plaintext token would travel to every region, and a missed delivery could not be queued without storing the token.

## 4. What happens on a match (Q3)

**Decided: revoke at once by default, and let an org choose to be warned only.** Four reasons:

- The token is public and still opens secrets. An attacker needs minutes. An admin may be asleep.
- There are no lookalikes. The check value matched a live credential, so this is that token.
- Values that a workload already holds keep working. What breaks is its **next** fetch, for example at a restart. That can still take production down, which is why the choice exists.
- The repair is an ordinary new token. An admin with the usual rights can make one at once.

An org admin changes the setting after fresh reauthentication, and every admin is told. Option D is the runner-up. It avoids a surprise outage, but leaves production secrets open for a day by default.

| Token | On a match | Why |
| --- | --- | --- |
| Service account: `wl`, `au` | The org's setting. Default: revoke | Opens the environments it holds. In a Sealed org it is also a key holder |
| SCIM: `scim` | The org's setting. Default: revoke | Can add and remove people. Until it is replaced, the provider's removals do not arrive, and the notice says so |
| CLI session: `cli` | Always revoke, with the developer credentials it issued, and tell the person | One person's sign-in, which may reach several orgs. They sign in again |
| Developer credential: `dev` | Always revoke, and tell the person | Lives 8 hours by default |
| Recovery key: `rk` (Sealed draft, SP15) | **Warn only.** Repeat daily until it is replaced | Alone it opens nothing: it also needs a signed-in session of the org, or a stolen database plus the outer keys. **But together with one admin's key it can undo a cut-off or start a shred** (KS3, KS4), and the notice says so. Removing it automatically could leave the org without its last way back. Needs the 5A design (section 9) |
| Hoster connection (type not fixed yet) | Revoke, and alert Hikyo's on-call | Hikyo's own credential, not an org's |
| Browser and workspace sessions (`br`, `ws`), bootstrap (`bs`), recovery codes (`rc`), and the one-time values `ei`, `su`, `st`, `ob`, `cs`, `hs`, `hc` | Not registered with GitHub | Short-lived, single-use, or never handled by hand. The report form (SA11) still takes them |
| Instance connection: `ic` | Not registered with GitHub | Off on hosted instances (IR9). Elsewhere it reads only names and counts of orgs and projects |

**In a Sealed org, revoking has a second effect.** The token was a key holder. The [protocol draft](./sealed-protocol.md) (section 11.2, RB5) then marks each environment it opened as **rotation due**. Reads and other deliveries continue. New writes wait until a key holder rotates the environment key. That is right, because the leaked token could open a stolen copy of the database, but the notice must say it.

**Two rules have to give way.** Both are in decision 6 of the [hosted-service ADR](../adr/hosted-service.md):

- *Removing a key holder needs a holder key.* The automatic path has none.
- *Removing one is refused when fewer than two would remain* (DU9). A leaked token must be revocable anyway. If too few holders remain, publishing waits until one is added, as already happens when a member is removed (SS4).

While an org's keys are cut off, the token stops working at once. Deleting its slots and marking the environments wait until the cut-off is undone, as the protocol draft already says for a revoked token.

**The notice** goes to every org admin and security contact, by email and in the app. It says which token, what was done, what it could read, and to **replace those values**, because revoking does not undo a copy already taken. The email holds no token and no link. The app shows the reported location.

## 5. Preventing misuse

| Risk | Answer |
| --- | --- |
| A forged report | Only GitHub's signature is accepted. Even a forged one can hit only a token whose check value the sender knows |
| Someone steals a database, which holds check values, and takes over the intake to revoke them all | It takes both. More than 20 matches in an hour on one instance alerts on-call, who takes the intake offline if it was taken over. Choosing 1B accepts the rest of this risk: see "What remains". There is no automatic limit, because one org could then use it up with its own tokens and leave another org's token open |
| The answer reveals whether a token is live (GL103) | The intake answers before any instance looks, and cannot know. It sends GitHub no feedback, and offers no live check |
| The token ends up in a log | No request-body logging in the intake or its proxy. Only the check value is stored. Errors carry a fixed code. A test plants tokens and searches logs, traces, storage and crash output |
| The reported location is hostile | It is never fetched. It is shown as text, with any `hik_` token in it redacted |
| The same report is sent again | Nothing happens. The signature has no timestamp, but revoking twice changes nothing |
| Huge or malformed requests | Limits on body size and match count, checked before parsing. GitHub's keys are cached and refreshed at most once a minute, from one fixed address |
| Someone reads the list | It names public leaks, so the locations need the instance credential. A check value cannot be turned back into a token |

**What remains.** The intake briefly sees live tokens from every region. They are already public. Someone who controls it could hide a report, and customers would be no worse off than today. **Someone who controls it and also has an instance's database could revoke that instance's tokens within about a minute.** In orgs on "warn", only service-account and SCIM tokens would be spared. An alert would probably come too late, and every token would have to be made again. That is an outage, not a disclosure. While the intake is offline, reports may be lost, because GitHub does not document retries. Leaks outside GitHub and npm are not covered, and SA11 stays for those.

## 6. Does this fit the limits on the hoster?

Not without an explicit rule. No text today lets the service end an org's credential by itself, and two rules forbid it for a key holder (section 4).

| Rule | Fits? |
| --- | --- |
| Support can never change anything (S1) | Yes. No support person is involved |
| The hoster can look up only the org id of a leaked token (SA11) | Yes. The automatic path shows the hoster no org. On-call sees one count per instance |
| The hoster connection cannot touch keys (MB6) | Yes. The intake is not that connection and holds no write access |
| Only a person can suspend an org (SA12, GL102) | Yes. Revoking one token is not a suspension |
| Nothing an outsider can cheaply set off may trigger a cut-off (BD4) | Yes, by the same standard. An outsider needs the token itself, and only that token is affected |
| **What the hoster can do to an org (decision 6, H30, H31)** | **No.** Needs the new rule in section 7 |
| **Instances share nothing (decision 1)** | **Needs a sentence** for the one-way list |
| **Data stays in its region (RG4)** | **Unclear.** A location can contain a GitHub user name, and every region would receive it. Counsel should check this before the amendment locks, and it belongs in the privacy notice and the [DPA draft](../research/hosted-dpa-content.md) |
| **The [fully-open pledge](../../GOVERNANCE.md#fully-open-pledge)** | Yes, with 4B: self-hosted instances can read the list too |

**Self-hosted tokens (Q4).** Every Hikyo token looks the same, so GitHub will also send us live tokens of self-hosted instances. We cannot tell whose they are. With 4A we would know that someone's token leaked and say nothing. With 4B a self-hosted instance can read a public version of the list, which has no locations and needs no credential, and check for itself. Reading it solves the binding problem that made the [secret-scanning ADR](../adr/secret-scanning.md) defer this, and it keeps the pledge that hosted customers get no exclusive capability. That is why both belong in one release. The code for both sides ships in this repository either way.

**Recovery keys (Q5).** The [protocol draft](./sealed-protocol.md) (SP15) says the client never sends a recovery key anywhere, so no instance can recognise a leaked one. The fix is small now: when the key is made, the client also registers its SHA-256. The key has 256 random bits, so the hash gives nothing away. After the format freezes, existing recovery keys would stay unrecognisable.

## 7. Proposed amendment text

For 1B, 2C, 3C, 4B and 5A, as decided. **The lock is open.** It still needs:

1. The [governance change](https://github.com/Hikyo-Org/Hikyo/pull/2057) merged, not before 2027-01-05 at 00:00 UTC.
2. An independent review of the amendment by a fresh reviewer. The review of this proposal (`claude-opus-5-6`, the same model as the author) called the amendment weakening. That review read this proposal, not the text that each amendment pull request will lock, so the lock needs its own review.
3. The ADRs' originating tickets reopened (hosted-service has none, so the owner first opens one), and a 14-day public notice if the class is weakening.

**The new rules apply only once the code ships.** Each amended ADR must say so. Otherwise the honest statement would promise a revocation that does not exist yet.

**Class:** expect *weakening*, because it touches the honest statement and adds a power over an org. The independent reviewer of the amendment decides that, not this document. If it is weakening, it needs a 14-day public notice and cannot be waived, under the pending [governance change](https://github.com/Hikyo-Org/Hikyo/pull/2057).

| ADR (ticket) | Proposed text |
| --- | --- |
| [secret-scanning](../adr/secret-scanning.md) ([39][t39]), section 1 | "The leaked-token intake is no longer deferred. Reports go to one intake, which publishes only check values. Each instance compares them with its own credentials, so the token needs no issuer binding and its format does not change. The push-protection API stays deferred: it would reveal whether a token is live." This section says that both deferrals are rows in section 4 of the [MVP boundary](../adr/mvp-boundary.md). No such row exists, so the amendment also corrects that sentence |
| [hosted-service](../adr/hosted-service.md) (none recorded), decision 1 | "Instances share nothing with each other. Each may read one published list of leaked-token check values. The list receives nothing back." |
| hosted-service, decision 6 | "**Leaked tokens.** When a report signed by a code host shows that a token is public, the instance revokes that one token without a person, unless the org chose to be warned only. Sessions and developer credentials are always revoked. Recovery keys never are. The product gives nobody at Hikyo a way to start this for a chosen org or token, and Hikyo is not shown which org was affected. It is not a suspension. For a service-account token that is a key holder, this needs no holder key and is not refused below two key holders. Publishing then waits until a second holder is added. A person who receives a report by another route looks up the org and informs it, and does not revoke." |
| hosted-service, honest statement, H31 | Add: "If GitHub reports that one of your tokens is public, your instance revokes it by itself, unless your admins chose to be warned only. This can interrupt a workload. We do not see leaks that are not reported to us." |
| [tenant-isolation](../adr/tenant-isolation.md) ([23][t23]) | Register one system operation that finds a credential by check value across orgs, revokes it, and returns only a count |
| [audit-model](../adr/audit-model.md) ([24][t24]) | New event `credential.leak_reported` in the org's trail, with a system actor, the credential id, source, location and action. For a CLI session it goes to the instance trail. The revocation itself uses the event each token type already has, with the cause `leak_reported`. None holds the token or its check value |
| [permission-model](../adr/permission-model.md) ([15][t15]) | The system may revoke a credential on a leak report. No principal holds this as a capability. Changing the org's setting needs `manage-members` on the org and fresh reauthentication |
| [scim-provisioning](../adr/scim-provisioning.md) ([38][t38]) | A leak report may revoke a SCIM credential without `manage-members`. `scim.credential_revoked` gains the cause |
| [developer-credentials](../adr/developer-credentials.md) ([807][t807]) | A leak report revokes the credential. A leak report on a CLI session also revokes the developer credentials it issued, as other security revocations do. `identity.developer_credential_revoked` gains the cause |
| [machine-identities](../adr/machine-identities.md) ([17][t17]) | A leak report revokes a credential without `manage-identities`. The type list gains `rk`, as SP15 already asks |
| [ops-spec](../adr/ops-spec.md) ([32][t32]) | List read every minute, entries kept 30 days, on-call alerted above 20 matches per instance per hour |
| [api-cli-surface](../adr/api-cli-surface.md) ([25][t25]) | One org setting, `leaked_tokens: revoke` or `warn`. Default on hosted instances: `revoke`. Self-hosted instances do not read the list unless the operator turns it on |

The [threat-model ADR](../adr/threat-model.md) needs no new text: revoking still stops only future fetches. The Sealed protocol draft gains the recovery key's hash (Q5). SA11 and ticket [2122](https://github.com/Hikyo-Org/Hikyo/issues/2122) stay as they are.

**New gates.** Each is a test, and gets its number when the amendment lands:

1. A request without a valid GitHub signature, or with a changed body, is refused and leaves no entry.
2. The answer to GitHub is identical for a live, revoked, self-hosted and unknown token.
3. Planted tokens appear in no log, trace, stored row, error or email.
4. A leaked token on the second of two instances is revoked there, and nothing changes on the first.
5. Each row of the table in section 4 behaves as written, also when the token is one of the last two key holders.
6. An instance that was down catches up from the list. A restored one finds a leaked recovery key again.
7. A flood of one org's own tokens alerts on-call and does not delay or change what happens to another org's token.
8. An org on "warn" keeps its token, and every admin is told when the setting changes.

## 8. What Marc must do for GitHub

The owner chose 1B, so step 1 can be done now. No agent has contacted GitHub, and none should.

**Step 1. Ask for the terms.** This commits to nothing. Do it early, because the terms could change the design. Send this from an address at the company, to `secret-scanning@github.com`:

```text
Subject: Secret scanning partner program: Hikyo

Hello,

We build Hikyo, an open-source secrets manager with a hosted service in
preparation. Our tokens have a fixed prefix (hik_), 256 random bits and a
32-bit checksum. We would like to join the secret scanning partner program.
The hosted service is not running yet, so we would submit our patterns and
endpoint later.

Could you send us the terms of participation, and answer these questions?

1. Are failed deliveries retried, and for how long?
2. What are the request timeout and the largest number of matches per request?
3. Do you scan existing public content when a pattern is added?
4. Self-hosted Hikyo instances issue tokens in the same format, so some
   matches will not belong to our hosted service. Is that acceptable?
5. We would like to publish the SHA-256 hash of each reported token, without
   the token or its location, so that self-hosted instances can check for
   their own. Do the terms allow that?
6. May we show the reported location to the customer whose token it is?
7. Can the patterns also be used for push protection and user alerts?
8. Is there a minimum size for a provider?

Kind regards,
```

**Step 2. Read the terms.** Check for duties on response time, revocation and data use. Have counsel read them if they bind the company. Agree only if they fit section 7.

**Step 3. Submit, once the amendment is locked and the intake is live.** Reply in the same thread with:

- The endpoint's URL, on a name you choose outside the hosted domain. That domain is for instances and the front page only (IR3).
- A test account on a hosted instance, in an org made for this, with no real data. Send the password as GitHub asks, not in the first email.
- These patterns:

| Name | Pattern |
| --- | --- |
| `hikyo_service_account_token` | `hik_1_(wl\|au)_[0-9A-Za-z]{46,49}` |
| `hikyo_scim_token` | `hik_1_scim_[0-9A-Za-z]{46,49}` |
| `hikyo_cli_session_token` | `hik_1_cli_[0-9A-Za-z]{46,49}` |
| `hikyo_developer_credential` | `hik_1_dev_[0-9A-Za-z]{46,49}` |
| `hikyo_recovery_key` (once it exists) | `hik_1_rk_[0-9A-Za-z]{46,49}` |

In the table, `\|` stands for a plain `|`. The combined pattern found all of 200,000 tokens minted with the repository's own code, all of type `wl`. The other types use the same function. Shorter tokens are possible, at well under one in a million.

**Step 4. Test.** Ask GitHub how to run a test. Then make a token in the test org, commit it to a public repository of your own, and check that it is revoked, that the notice arrives, and that the token is in no log.

**Step 5. Do not sign up for false-positive feedback.** It would tell GitHub which tokens are real.

## 9. What happens next

**Settle 5A first. It is the only part with a technical deadline.** It changes a format in the [Sealed protocol draft](./sealed-protocol.md), so it must be in the text before the outside cryptographers review it ([#2077](https://github.com/Hikyo-Org/Hikyo/issues/2077)), and that review is what freezes the format. The owner decided that the hash is registered. How is not designed yet: [section 15.1](./sealed-protocol.md#151-recovery-key-string) lists the open points.

**Nothing is built yet.** Steps 1 to 3 are text. Step 4 starts only when the amendment is locked **and** the first hosted instance runs.

| Order | Work | Waits for |
| --- | --- | --- |
| **1** | **5A:** design how a recovery key's hash is registered, in the protocol draft ([#2076](https://github.com/Hikyo-Org/Hikyo/issues/2076)) | Nothing. Must be done before the outside review reads the draft |
| **2** | **GitHub's terms:** the owner sends the email in section 8. Compare the answer with sections 3 to 7, above all whether 4B may publish hashes | The owner. Best before step 3, because the terms can change the text |
| **2b** | **Reported locations:** counsel checks whether every region may receive them (RG4, section 6) | Counsel. Before step 3, because a "no" changes the text |
| **3** | **Lock the amendment** (section 7) with the GA set ([#2081](https://github.com/Hikyo-Org/Hikyo/issues/2081)). The rows join each ADR's one pull request. Secret-scanning and developer-credentials are not in that set yet, so each needs a pull request of its own. **The GA set does not wait for this.** If steps 2 or 2b take too long, these rows lock later, with their own notice if weakening | [#2057](https://github.com/Hikyo-Org/Hikyo/pull/2057), then the review and notice described in section 7 |
| **4a** | **Instance, acting on a match:** find a credential by check value, revoke it, the audit event and cause, the org setting, the notices | Step 3 and the first hosted instance |
| **4b** | **Intake and lists:** check GitHub's signature, hash, forget the token. One list for hosted instances, and one without locations for everyone | The same. Can run beside 4a |
| **4c** | **Reading the list:** on for hosted instances, off by default for self-hosted ones, in the same release (4B) | 4a and 4b |
| **4d** | **Gates and texts:** the gates of section 7, with gate 5 for every token type outside Sealed orgs and gate 6 without recovery keys. Also the operator guide, the privacy notice and the DPA | 4a to 4c |
| **4e** | **Sealed orgs:** revoking a token that is a key holder, also one of the last two. Recovery keys: warn every day until replaced, and read the whole list again after a restore. With their parts of gates 5 and 6 | Step 1, 4c and the Sealed code. If Sealed orgs exist before step 5, the key-holder part must be done before step 5 |
| **5** | **Join GitHub's program:** steps 2 to 4 of section 8 | Step 2, and 4a to 4d. The recovery-key pattern follows after 4e |

The implementation ticket opens when step 4 can start, and follows [2122](https://github.com/Hikyo-Org/Hikyo/issues/2122). Until step 5 is done, SA11 applies as it stands: a person looks up the org.

**Not verified:** GitHub's terms, whether it accepts us, retries, batch size, and the legal reading of the reported location. The numbers (once a minute, 30 days, 20 an hour) are proposals and have not been measured.

<!-- links -->

[aws]: https://docs.aws.amazon.com/aws-managed-policy/latest/reference/AWSCompromisedKeyQuarantineV3.html
[gh-keys]: https://api.github.com/meta/public_keys/secret_scanning
[gh-partner]: https://docs.github.com/en/code-security/secret-scanning/secret-scanning-partnership-program/secret-scanning-partner-program
[gh-revoke]: https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/token-expiration-and-revocation
[r1328]: https://github.com/Hikyo-Org/Hikyo/issues/1328#issuecomment-7929946361
[t15]: https://github.com/Hikyo-Org/Hikyo/issues/15
[t17]: https://github.com/Hikyo-Org/Hikyo/issues/17
[t23]: https://github.com/Hikyo-Org/Hikyo/issues/23
[t24]: https://github.com/Hikyo-Org/Hikyo/issues/24
[t25]: https://github.com/Hikyo-Org/Hikyo/issues/25
[t32]: https://github.com/Hikyo-Org/Hikyo/issues/32
[t38]: https://github.com/Hikyo-Org/Hikyo/issues/38
[t39]: https://github.com/Hikyo-Org/Hikyo/issues/39
[t807]: https://github.com/Hikyo-Org/Hikyo/issues/807
