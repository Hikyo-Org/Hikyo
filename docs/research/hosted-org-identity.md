# Hosted service: org identity and lookalike names

**Date:** 2026-12-22. **Ticket:** [Grilling: org identity and lookalike names](https://github.com/Hikyo-Org/Hikyo/issues/2136). **Status:** research, and the design is chosen. On 2026-12-22 the owner accepted option D and every recommended answer. Section 13 lists them. The comparison is kept as it was written before that choice. **Specification it bears on:** [hosted GA](../spec/hosted-ga.md), 4.7 and 4.13, and OC7 in the [owner confirmation list](../spec/hosted-ga-owner-confirmations.md).

**Codes.** IR: [routing](https://github.com/Hikyo-Org/Hikyo/issues/1328). SA: [signup abuse](https://github.com/Hikyo-Org/Hikyo/issues/1613). MK: [member keys](https://github.com/Hikyo-Org/Hikyo/issues/1319). KC: [key custody](https://github.com/Hikyo-Org/Hikyo/issues/1320). S: [support access](https://github.com/Hikyo-Org/Hikyo/issues/1316). SS: [per-org sign-in](https://github.com/Hikyo-Org/Hikyo/issues/1321). BR: [breach response](https://github.com/Hikyo-Org/Hikyo/issues/1318). MB: [metering and billing](https://github.com/Hikyo-Org/Hikyo/issues/1324). DP: [DPA](https://github.com/Hikyo-Org/Hikyo/issues/1621). OC, GL, SY and H codes are in the hosted GA specification and its gate and confirmation lists.

**Labels.** *Measured*: counted for this report, or in a cited study. *Documented*: stated by the source. *Judgement*: my estimate, with no measurement behind it.

## 1. The question and the short answer

IR7 and SA7 let two orgs have one name and do not block lookalikes. The owner questions that. Social engineering is growing, so the owner leans towards unique names with close copies blocked. This report tests that seriously.

1. **A unique name cannot do both jobs.** If the person who claims a name can tell that it was refused, held or changed because of someone else, the name reveals a customer. If they cannot tell, the copy exists. So the defence has to sit with the person being tricked, not with the person signing up.
2. **Blocking identical names is cheaper than SA7 assumed.** On open company data, a rule that ignores case, spacing, punctuation, lookalike letters and legal form would refuse about 0.2% of real companies on an instance of 5,000 orgs (measured, section 3).
3. **Blocking names does not stop the likely trick.** The same rule catches none of "Acme Support", "Acme IT Security" or a doubled letter (measured). It also gives the name to whoever comes first, and that can be the impostor.
4. **Recommendation: option D.** A name is only what an org calls itself. Hikyo, not the person, compares a new org with the orgs that person already belongs to. A close copy then meets a stop page in front of the people it targets, and nothing is revealed to whoever made it. This is the main defence and can be ready before signup opens. A domain that an org proves through DNS supports it, and may follow later.

**The owner chose option D on 2026-12-22.** It delivers most of the owner's aim: a close copy of an org you belong to is stopped. It does not give a register in which only one "Acme" exists.

## 2. The conflict: unique names reveal customers

Today the name must be unique (`internal/store/migrations/postgres/00001_orgs.sql:5`), and email signup answers "that name is already in use" (`internal/service/local_signup.go:394-395`). The comparison is byte for byte.

| Design | Does the claimant learn that the name exists? | Does a copy exist? |
| --- | --- | --- |
| Refuse at signup | Yes, at once | No, if it matches the rule |
| Accept, then refuse or hold it in private | Yes, a little later. The new org sees that it is held. Hiding this means holding every new org, and [#1613](https://github.com/Hikyo-Org/Hikyo/issues/1613) rejected a review queue | No |
| Accept, and give only the copy a changed name | Yes, from the change | No |
| Accept, and give every org a random tail ("Acme · k7mq") | No | Yes, with another tail that people must compare |
| Accept, and warn only people who already know the original | No | Yes, but the people it targets are stopped |
| Prove a domain | No. Someone who fails the DNS check learns only that they do not control the domain | A copy can exist, but not with the original's domain |

**One kind of refusal reveals nothing: a rule that uses only public facts.** Hikyo could refuse a name on a public list, for example of well-known brands, unless the claimant proves the matching domain. The answer depends on the list and not on who is a customer. It stops "Microsoft" and the large banks. It does not protect a customer who is not on the list, someone must keep the list up to date, and it needs a way out for a real company or a hobby project with the same name. Using a whole company register as the list would refuse far too much: LEI alone holds 1.7 million active EEA companies, about 7% of them with a twin in another country, and still covers only about 5% of EU enterprises. A short brand list can be added to any option below.

Three more points about the leak:

- **It is worth something to an attacker.** Knowing that a company keeps its secrets in Hikyo makes a Hikyo-themed lure believable. The size of that gain is a judgement.
- **Whatever holds for creating an org must hold for renaming one**, or the rule can be tested the other way.
- **A domain proof can leak too.** DNS is public. The IETF draft on domain validation warns that a record at a predictable name lets attackers list which services a domain uses. A long random label in the record's name "can make it harder to scan". A Hikyo record should therefore sit at such a label, and neither its name nor its value should contain the word "hikyo". That makes it hard to find, not impossible: passive DNS databases can record the lookup, and some signed zones can be listed. An org can remove the record after the check, at the cost of a weaker recheck. (The draft is documented, the rest is judgement.)

## 3. Close copies: what a rule can catch

### 3.1 How this was measured

- **Data.** The open LEI register (GLEIF golden copy, 2026-12-22, 3,536,038 records). Kept: active entities of category "general" with a legal address in the EEA, which is 1,667,199 names, 174,051 of them Dutch. Funds, branches and duplicate records were left out.
- **Method.** For each real name, count the other real names a rule treats as the same. From that, calculate the chance that a new company is refused on an instance that already holds a random 500, 5,000 or 50,000 others. The edit-distance rows use a random sample of 1,500 names.
- **"Same-as" rule.** Ignores case, accents, spacing, punctuation, legal form (BV, GmbH, Ltd and about 100 others) and lookalike letters through the Unicode confusables data. The UK register refuses names by a similar list, set in law.
- **Limits.** LEI holders are not Hikyo's customers. They are registered companies, mostly not tiny. Hobby names such as "test" or "homelab" would collide far more and are not in the data. Real customers also cluster by country and sector, which the Dutch figures show in part. Some twins belong to one group of companies.

### 3.2 False refusals

Share of real new companies that a rule would refuse (measured):

| Rule | 500 orgs, EEA / NL | 5,000 orgs, EEA / NL | 50,000 orgs, EEA / NL |
| --- | --- | --- | --- |
| Identical bytes (today) | 0.002% / 0.01% | 0.02% / 0.13% | 0.16% / 1.0% |
| Same-as rule | 0.02% / 0.02% | 0.17% / 0.23% | 1.0% / 1.7% |
| Existing name plus or minus trailing words | 0.08% / 0.08% | 0.7% / 0.7% | 4.7% / 5.0% |
| One letter different, names of 8 or more characters | 0.09% / 0.4% | 0.8% / 2.7% | 3.2% / 9.7% |
| One letter different, any length | 0.3% / 0.5% | 2.0% / 3.6% | 7% / 14% |
| Two letters different, any length | 3% / 5% | 9% / 16% | 19% / 34% |

Growing to 5,000 orgs, the same-as rule would wrongly refuse about 4 to 6 companies in total. At 2,000 orgs, the size of the load test in GL126, it is below 0.1% of signups. SA7's reason that a filter "turns away real customers who share a name" is therefore weak for this rule, and strong for the edit-distance rules.

### 3.3 Misses

Lookalikes made from 3,000 real names, and the share each rule caught (measured, on variants I made, so a real attacker will find others):

| Trick | Same-as rule | One letter different, on the lower-cased name |
| --- | --- | --- |
| Case, accents, punctuation, spacing, zero-width characters | 100% | 58% to 100% |
| Cyrillic lookalike letters | 100% | 23% |
| 0 for o | 100% | 89% |
| Capital I for l, and "rn" for m, in a name that keeps its capitals | 100% | 51% to 68% |
| The same two, in a name turned to lower case as well | 36% and 88% | 41% and 76% |
| Another legal form (BV to Ltd) | 100% | 100% |
| One letter changed | 7% | 84% |
| One letter doubled | 0% | 84% |
| "Acme Support", "Acme IT Security" | 0% | 0% |
| Words in another order | 0% | 0% |

- The 100% figures need the letters mapped both before and after lower-casing. With lower-casing first, the rule caught 9% of the Cyrillic copies and none of the capital-I copies. The refusal figures above are for both orders together.
- Even with both, a copy written in lower case with a capital I often passes: "acme Iogistics" for "ACME LOGISTICS". Treating i and l as one letter raises that row from 36% to 66%, and hardly changes the refusals.
- A one-letter rule built on both mappings would also catch everything the same-as rule catches. "One letter changed" counts a few changes inside the legal form, which is why the same-as rule catches 7%.
- A rule for added words would catch "Acme Support". It would also treat "Delta" and "Delta Logistics" as copies.
- **The missed tricks are the common ones.** A study of 468 billion DNS records found domains that join a brand with another word to be 100 times more common than misspelled ones (Kintis et al., 2017). Org names may differ from domains.
- No rule catches a translation, an abbreviation, a trade name, or "Acme" when the real customer registered as "A.C.M. Europe Holding".

### 3.4 Unicode rules

UTS #39 gives the skeleton method used above. It warns that its whole-script and mixed-script tests are "likely to flag a large number of legitimate strings". In the data, 13.7% of Greek and Cypriot companies have both Greek or Cyrillic and Latin letters in one name, against 0.17% in the EEA (measured). A ban on mixed scripts would shut out real Greek companies. Skeletons also change with each Unicode version, so stored ones must be recomputed.

### 3.5 What each rule is good for

| Rule | Refuse openly | Send to a person | Warn the person at risk |
| --- | --- | --- | --- |
| Zero-width and other invisible characters | Yes. It depends only on the text, so it reveals nothing | | |
| "Hikyo" in the name (section 6) | Yes, for the same reason | | |
| Same-as match with an existing org | No, it reveals a customer | Yes, as a private signal | Yes |
| Added words, or one letter different in 8 or more characters | No | Only against an org with a proven domain, and only when the new org invites people | Yes |
| Two letters different | No | No, too noisy | Yes, against the person's own few orgs. By the figures above, about 0.05% of unrelated company names would match one of five orgs. Short names need a minimum length, or "Team" matches "Test" |
| Mixed scripts | No | No | Only as part of a match |

The last column is why the comparison belongs with the recipient. A rule that is too noisy against 5,000 orgs is quiet against the five orgs one person belongs to.

## 4. Two real companies with one name

**How common (measured).** About 7% of EEA companies in the data share a same-as name with a company in another EEA country. About 5% of Dutch ones share it with another Dutch company. Some of these pairs are one group. A register that allows one "Delta" per instance has to refuse the others.

**The law does not make names unique either.** In the Netherlands, protection of a trade name holds only for the region where the business is active and known. Outside it, others may use the same name (KVK). The UK refuses "same as" names at its register, but handles "too like" names after a complaint.

| Evidence | What it proves | Cost and effort | Who can get it | How it is abused |
| --- | --- | --- | --- | --- |
| **Domain, through DNS** | Control of that domain at that moment. Not who the owner is | A record in DNS. Free with a domain | Anyone with a domain, hobby users included | Registering `acme-support.example`. Taking over a lapsed domain. A copied record when a domain changes hands |
| **Country and trade register number (KVK, EUID)** | That such a company exists. The number is public, so quoting it proves no link with the person who quotes it | KVK's API costs €6.40 a month, and €0.02 per basic profile. The basic EU company data is free through BRIS | BRIS covers limited companies. Sole traders and hobby users fall outside it | Quoting someone else's number |
| **LEI** | That a legal entity is registered under it. Also public | About €70 a year | Legal entities. The active Dutch ones in the data equal at most 7% of 2.4 million Dutch enterprises, the active EU ones about 5% of 34 million in the EU | As above |
| **D-U-N-S** | That Dun & Bradstreet lists the business | Free through Apple's form. Up to 5 business days, then up to 2 for Apple to receive it. Apple then checks separately that the person may bind the company | Legal entities. For its programme Apple does not accept trade names | Rests on a private database |
| **eIDAS qualified seal** | That a named legal person, with its register number, made this seal. The strongest of the five | From €30 a year (Disig) to about €1,180 (GlobalSign, through a reseller) | Legal persons only | A real company with a copied name gets a real seal |

**The Extended Validation warning, at the source.** Ian Carroll registered a company called "Stripe, Inc" in Kentucky. The payment company is registered in Delaware. A certificate authority then issued a valid Extended Validation certificate for that name. It took Carroll less than an hour of work and cost about $177. A browser that shows only the company name cannot tell the two apart. Both authorities that issued a certificate later revoked it. Carroll concluded that any method that ends in showing users a legal entity is "fatally flawed". Google later moved the company name out of Chrome's address bar, because it did not protect users as intended and could show "actively confusing company names".

**What follows (judgement).** A legal name, however well proven, is not something people can tell apart. A domain is unique by construction, cheap, and already known to colleagues. Country and register number belong in the contract, where DP3 already asks for the controller's name and country, and in disputes. They do not belong on the screen as proof.

A domain has real limits. People are poor at reading one: in a Google study they identified 58% of the addresses correctly, in a set that included confusing ones. So Hikyo must do the comparing, never show the domain as a green tick, and show international domain names in their plain ASCII form when scripts are mixed.

## 5. What the person sees at the moment of risk

**What the evidence says about noticing**

- Passive signs do not work. A Chrome field experiment found little evidence that removing the company name from the address bar changed what people did (Thompson et al., 2019).
- Full-page warnings work better, though not always. People clicked through 7% to 23% of the malware and phishing warnings in Firefox and Chrome, and through 33% to 70% of the certificate warnings (Akhawe and Felt, 2013). A redesign that made the safe choice the obvious one got nearly 30% more users to stay safe, although they still did not understand it (Felt et al., 2015).
- Comparing codes fails often. In a simulated attack people missed 6% to 72% of wrong fingerprints, depending on the format and the way of comparing. Hexadecimal was missed 21% of the time. Letting people pick the match from a list was the worst (Tan et al., 2017).
- Real services are already abused this way. Attackers put lure text in a Microsoft tenant's name, and Microsoft's own genuine mail then carried it in the subject. SA7's fixed subject closes that path for Hikyo's subject line. The name stays in the body, so a shorter limit on its length would close more.

| Moment | What an attacker tries | What the screen should show | What holds without a close look |
| --- | --- | --- | --- |
| **Joining from an invitation** | An org called "Acme" invites Acme's staff from the genuine Hikyo | First the inviter's verified address. Then the proven domain, or "has not proven a domain". The name last, marked as chosen by the org, with the org id | Hikyo compares the org with the person's own orgs and with their mail domain. A close copy gets a stop page, not a line of text |
| **Org sign-in (SSO)** | Sends the address of their own org's sign-in page on the genuine domain, which leads to a sign-in page they control | The proven domain, and the host the person is about to be sent to | The sign-in reaches only that org (SS1). A passkey does not work on another site. A typed password is not protected |
| **Switching orgs** | Gets the person into a second "Acme", or renames an org later to look like another | When two of your orgs have close names, both show their domain or id. A rename is announced to the members | The comparison runs again at each rename, and at a change of picture where it can. |
| **Comparing a fingerprint** | Someone who can write to the database swaps a newcomer's key (H19) | The words or digits to compare, and by which other channel | Typing part of what the other person reads out, instead of clicking "it matches". MK3 and SY2 already require the confirmation, not the form |
| **Approving support access** | Calls as "Hikyo support" and talks an admin through it | What S7 lists: staff person, ticket, scopes, end time, and that Hikyo never asks outside this screen | Only the customer can start it, it needs a key, it is read-only, and it ends (S1 to S4). This is strong already |
| **Adding a device** | Gets the person to approve the attacker's device by phone. Such device code attacks are in use against Microsoft and Salesforce customers | "This device will be able to read the secrets of these orgs", with the kind of device and where it is | Little. A code can be read out over the phone whichever device shows it. Scanning a picture code from one screen to the other is harder to do at a distance (judgement). The per-org trail (KC7) shows it only afterwards |
| **Pasting a secret into an org** | The goal of all the above: the victim stores a real secret where the attacker holds a key | Before a person's first secret in an org: who can read it, by address and domain | The first write in an org without a proven domain asks for a separate confirmation. The CLI takes an id, or an exact name among your own orgs, and stops when two match. So a script cannot drift to a close copy |

The last column of the fingerprint and device rows describes an alternative form of an existing decision. It is listed as a gap in section 10, not proposed here.

**What today's screens show.** The invitation mail carries the org name in its subject and body, and neither sender nor id (`internal/service/email_invitation.go:315-330`). The web and CLI acceptance pages show name, role and end date (`web/src/routes/InvitationAccept.tsx`, `internal/cli/access_invitations.go`). The API already returns the org id with the preview, but no inviter. The CLI prints id and name for orgs, and refuses a name that matches two of your orgs (`internal/cli/resolve_names.go`). The web switcher shows name and picture only, and an org admin can upload any picture.

## 6. Posing as Hikyo itself

- **Reserve the name.** On hosted instances, refuse any org name that contains "hikyo" after the same-as mapping, and the bare words "support", "security", "billing" and "admin". The refusal can be open, because it depends only on the text. The org that the product creates for its own configuration is called "Hikyo" and needs an exception. Google Workspace does the same: it refuses domains that contain "google" or "gmail".
- **Do not refuse "Acme Support".** Real departments use such names. The comparison in section 5 deals with it.
- **People's display names are free text too.** An invitation or an approval must lead with the verified address, never with a display name such as "Hikyo Support".
- **Pictures.** An org without a proven domain should show initials, not its uploaded picture, on the invitation and sign-in pages.
- **Mail.** Breach and suspension notices already carry no action links and never ask for credentials (BR6, SA15). Billing and deletion mail has no such rule that I found. One rule for all mail from Hikyo would be easier to teach.
- **Support.** S2 already says that Hikyo never asks for approval by email, chat or phone.

## 7. How existing products do it

All from the vendors' own documentation.

| Product | How an org is named | What is proven | Lesson |
| --- | --- | --- | --- |
| **GitHub** | One name space, first come. A renamed account's old name is free for anyone. A similar name "is not necessarily impersonation" | Domain through DNS TXT, shown as a "Verified" badge. The record may be removed afterwards | Unique names bring squatting and trademark rules, and near copies remain |
| **Google Workspace** | The domain is the identity | Domain through DNS. One managed account per domain. An applicant is told "This domain is already in use" | Unique because it is proven. Exclusive use reveals the customer |
| **Microsoft Entra** | Free display name, tenant id, and an `onmicrosoft.com` domain | Custom domain through DNS, in one tenant at a time | Guest invitations now name the inviter and the **primary domain** in the subject, and begin with a phishing warning |
| **Slack** | Name and address can change at any time, and an old address becomes free for others | Purple tick, given by Slack to paying customers it judges authentic. Slack "cannot fully guarantee" it. Separately, members can be limited to invitations from claimed domains | The limit protects without anyone looking. The tick needs staff |
| **Stripe** | Business verified before live use | Business and person details | Fits payments, where the law requires it. Too heavy for a free org |
| **Apple** | D-U-N-S for developers. Domain through DNS TXT for Apple Business, and a domain verified by another org is blocked | Legal entity, or domain | A dispute process is needed as soon as proof is exclusive |
| **Bitwarden** | I found no rule for org names | Claimed domain through DNS TXT, checked continually. Confirming a member shows a five-word phrase to compare, which can be switched off | Rechecks the proof. Leaves the comparison to people |
| **1Password** | I found no rule for account names | An admin confirms each new member | Same reliance on a person |

I found no report of a password manager's org invitations being abused with a copied name. That was one search, so treat it as weak evidence.

## 8. Four options

**A. As written now (IR7, SA7).** Names are free. The invitation and the acceptance page add org id and sender. Lookalikes are handled after a report.

**B. Unique names, close copies refused at signup.** The owner's lean, in its strictest useful form: the same-as rule refuses, and a person handles complaints about nearer copies.

**C. Unique names, settled in private.** Every org starts under a generated name. This extends the runner-up in OC7, where the admin simply changes the name later. Here the chosen name appears once a check or a person has cleared it. To reveal nothing, every new org has to wait, not only the conflicting ones.

**D. Proven domain, and Hikyo compares for the person.**

1. Names are free, and always marked as chosen by the org.
2. An org can prove one or more domains through DNS. The domain is then shown wherever the name matters. Hikyo checks it again on a schedule, bound to that org, and shows when a proof is lost.
3. Two orgs may prove the same domain, because whoever controls the domain agreed to both. The admins of the first org are told. If one objects, the newer proof does not count until a person has looked at it. Nobody else learns of it, except that after an objection the newer org sees its proof held for review. It can tell from this that another org has proven the domain.
4. Before a person joins, and when an org is renamed, Hikyo compares its name with the person's own orgs, using the broad rules. A match gets a stop page, with two exceptions. One is when the new org was created by someone who, at the time of the check, is an admin of every org of the person's that it matches, as with "Acme" and "Acme Staging". Being made an admin of the new org later does not count, or an impostor could give that role to a real admin and switch the page off for everyone. The other is when both orgs have proven the same domain and the newer proof is some days old. The page names the org the person already knows, the inviter's address and the org id, the domains if there are any, and has a button to report. Until the person joins, the inviter sees only a waiting invitation, whether or not a stop page appeared. Otherwise the page would reveal the match.
5. If the new org's name matches an org that has proven the person's own mail domain, the page says so too: "acme.example already has an organization here. This one has not proven that domain." The proven org has to switch this on, because anyone with a mailbox at `acme.example` can then learn that the company is a customer.
6. An org without a proven domain can still invite people. Its invitations lead with the inviter's verified address. All such orgs get the same treatment, so it tells nobody that a name was a match.
7. When an org without a proven domain invites people under a name that matches a proven org, on-call gets a private signal. A signal alone suspends nobody (SA13).
8. The reserved names in section 6 and invisible characters are refused openly.

D can be built in two stages. The **core** is steps 1, 4, 6 and 8, and needs no DNS. The **domain stage** is steps 2, 3, 5 and 7, and holds most of the work.

| | A | B | C | D |
| --- | --- | --- | --- | --- |
| Reveals a customer | No | **Yes** | Only if every org waits: no | No, except to people with a mailbox at the domain (step 5), to someone who finds the DNS record, and to someone who can write to the domain's DNS and meets an objection (step 3) |
| Exact copy of an org you belong to | Shown with another id | Refused | Refused | **Stop page** |
| "Acme Support" | Shown | **Missed** | Missed by a rule, seen by a person | **Stop page** for members of Acme |
| New hire who is not in the real org yet | Must notice the sender | Exact copy refused, others missed | As B | Core: must notice the sender. Domain stage: warned if their mail address is on the proven domain |
| Impostor registers first | Both exist | **Real company is refused**, until a person settles its complaint | A person decides | Both exist, one with the domain |
| Two real companies, one name | Both fit | Second is refused | Second is refused or altered | Both fit, told apart by domain |
| Hobby or free user without a domain | Fits | "homelab" is taken | Waits | Fits, shown as unproven |
| Holds without a close look | No | For exact copies | For exact copies | Core: for members. Domain stage: also for staff on a proven domain |
| Weekly work at Hikyo (judgement) | Reports only | Refused customers and trademark disputes | **Every new org** | Core: reports only. Domain stage: a few signals, objections to a proof, and help with DNS |
| Work to build (judgement) | Least | Small | Medium, plus staff | Core: medium (comparison and screens). Domain stage: most |
| Fits earlier decisions | Yes | Against IR7 and GL89 | Against "hold signups for review: never" in #1613 | Extends SA7 and SA9, keeps IR7 |

**What D does not stop.** Someone who joins with a private mail address and belongs to no org yet can still be led into "Acme" by `hr@acme-jobs.example`. The screen shows the address, and nothing forces them to read it. An org can also prove `acme-support.example`, so a proof must never look like approval by Hikyo. Someone who can write to the real domain's DNS, such as a former contractor or a thief of the DNS account, can prove it for a twin org. Only the notice in step 3 and the waiting time in step 4 stand in the way. Someone who takes over an admin account of the real org can create the copy from it, and then no stop page appears. And a stop page that appears too often teaches people to click through it. Most close names among one person's orgs are probably honest siblings (judgement, not measured), which is why the exception for the org's own admins matters before domains are proven. A company that has not proven its domain gets protection only for its existing members.

## 9. Recommendation, accepted by the owner

The owner accepted this recommendation on 2026-12-22. The reasons are kept as written.

**Choose option D. Have its core in place before public signup opens (GL106), and let the domain stage follow.** An instance that only takes invited orgs could start with option A's screens, because Hikyo knows each org there. Until the domain stage exists, a new hire who is not yet in the real org is protected only by reading the inviter's address.

**Why not B.** The owner's aim is right, and the cost to real customers is small. But the rule sits at the wrong place. It gives an attacker evidence of who is a customer, misses the most likely copies, and rewards whoever registers first.

**What would be a reason to look at the choice again**

- The owner deciding later that revealing a customer's name is acceptable after all. Then B's same-as rule could be added to D, as a brake on the crudest copies. It costs little if chosen before signup opens. Later, names that already exist twice would have to stay.
- Customers not proving their domains. If fewer than about half of paying orgs do so in the first months (the threshold is a judgement), step 5 protects too few people, and proof should become a condition for a paid plan.
- A test in which people click through the stop page as often as through certificate warnings. Then joining a close copy should need approval by an admin of the org the person already knows.
- Hosted orgs being invited by Hikyo one by one for good. Then a person can check each name, and C becomes affordable.

**These texts have to change to match the choice:** SA7 (lookalikes), SA9 (one more signal), OC7's row, #2106, GL89 (what an invitation shows), section 4.13 and GL103 (which signals exist and what they carry). To respect GL103 and the logging rules O1 to O6, the signal should carry the two org ids and a fixed code, never the names. Amendment proposal 4 still has to drop the unique rule, and has to say what D does about look-alike orgs. Proposal 12 still fixes the mail. The domain must never route a sign-in or link an account: SS11 and the human-auth ADR rule that out, and D does not need it.

## 10. Consequences

| Subject | Under option D |
| --- | --- |
| **Self-hosted instances** | The same software. Where only the instance admin creates orgs, that screen may still say "you already have an org with this name", because the admin can see all orgs. With open registration, a self-hosted instance has the same leak as a hosted one and should behave the same. Domain proof is optional there. The reserved names apply only on hosted instances |
| **Existing org names** | Nothing changes. They are unique today, so no org needs a new name |
| **Scripts that find an org by name** | The CLI looks only among the caller's own orgs, and stops with a list of ids when two match. So a script that uses a name can break after its account joins a second org with that name. It fails loudly, and does not pick the wrong one. The docs should recommend ids. Every other client that accepts an org name needs the same behavior before names stop being unique. They were not all checked |
| **Renames** | Free. The proven domain stays, the comparison runs again, and members are told |
| **Reuse of a deleted org's name** | Already possible today: uniqueness covers only live orgs. Under D the new org starts without a domain, so it cannot pass for the old one to anyone who relies on the domain |
| **Domain expires or changes hands** | The recheck normally removes the proof and tells the admins. The IETF draft warns that a new owner can copy the old record, which keeps the old proof alive, so the org should also have to prove the domain afresh from time to time. Each org gets its own token, so a new org cannot use an old one |
| **Free and beta users without a domain** | Full use, marked "has not proven a domain". Addresses at public mail providers never count as an org's domain |
| **Shared domains** | Domains on the Public Suffix List are refused, as the IETF draft advises for registry suffixes. For the private part, such as dynamic DNS names, only the customer's own name below it counts |
| **Disputes and trademarks** | Fewer than under B, because a name takes nothing away from anyone. A complaint about posing goes through SA11 to SA15. A trademark complaint without deception can be answered with "names are not exclusive here". Counsel should confirm that |
| **Weekly work (judgement)** | At 50 new orgs a week on an instance of 5,000, step 7's rules match at most 1 or 2 a week, and only those that invite people while the matched org is proven are signalled. Add some DNS questions. Under B, about one refused customer in ten weeks, plus disputes that need a person to judge who owns a name |

## 11. Signup addresses with `+alias`

**Owner's answer, 2026-12-22:** `+alias` addresses are allowed, throwaway domains are refused, and one inbox gets at most 3 free **orgs**. The count uses SA4's inbox key (lower case, without the `+tag`, and without dots for Gmail), so all aliases of one inbox share the limit.

One point for whoever builds it: refuse a fourth org only after the address is verified, by mail or on the page the mailed link opens. A refusal on the signup page would reveal that the inbox already holds orgs.

The research supports that answer. An org is what costs Hikyo money and what a lookalike needs. A limit on accounts as well is not needed for this: an account without an org can do little, and SA4 already limits the signup mails.

| Refusing `+` would stop | Refusing `+` would not stop |
| --- | --- |
| One person making many free orgs from one inbox, at providers that support tags. The limit of 3 per inbox does this too | Someone with their own domain, where every address works |
| | Dots in a Gmail address, which Gmail ignores |
| | Forwarding services, which SA6 deliberately allows |
| | Several free inboxes |
| | Any lookalike org: one address is enough for that |

It would also turn away careful users, who use tags to filter mail and to see who leaked their address. RFC 5233 leaves the separator to each mail system, so `+` can be an ordinary part of an address elsewhere. The account should keep showing the address as typed, as SA4 already says.

## 12. Other places that depend on a person noticing something

Gaps only. No redesign is proposed here.

| Where | What a person must notice | Covered by | Gap |
| --- | --- | --- | --- |
| Newcomer's key fingerprint | That two fingerprints differ | MK3, SY2, OC9, GL35 | The confirmation is required, but its form is open. A click can replace the comparison |
| Adding a device | That the check codes differ, and that the request is their own | KC7 | A caller can talk someone through it |
| Support access | That the caller is not Hikyo | S2, S7 | Little. S8's email with a one-click revoke is the only security mail with an action link, against BR6's habit |
| Mail from Hikyo | That a mail is genuine | BR6, SA15 | No single rule for billing, deletion receipts (OL10) and admin alerts (H8) |
| The web address | That the domain is Hikyo's | IR14, H21 | Browsers get no instance check. The CLI and desktop app do |
| Org sign-in page | That the org and its sign-in provider are the right ones | SS1, SS11 | No proof of who owns an issuer. The person sees no difference |
| First sign-in through an org | That linking an existing account is right for this org | SS6, SS28 | The person decides on an org name they cannot check |
| Changes in key holders, admins or policy | An alert among other alerts | H8 | Nothing happens if nobody reads it |
| Billing service | That the one-time link leads to the real service | MB7 | Another site to recognise |
| Abuse reports | That an org is posing, and its id | SA11 | The mail and page did not show an id. SA7 adds it to the mail |
| Creator of an org | That they may bind the company | DP3 | A tick box. Nothing checks it |

## 13. The owner's answers

Accepted by the owner on 2026-12-22, each as recommended. These are the design. Where an option in section 8 says more or something else, this table wins.

| | Question | Answer |
| --- | --- | --- |
| 1 | Is it acceptable that a signup can reveal that a company is a customer? | No |
| 2 | Which option? | D |
| 3 | A close copy of an org you belong to: a stop page you can pass, or no entry until an admin of the org you know allows it? | A stop page that you can pass |
| 4 | May an org without a proven domain invite people? | Yes. The invitation leads with the inviter's address |
| 5 | When is there no stop page for a close copy? | Only when the new org's creator is, at that moment, an admin of every org of yours that it resembles |
| 6 | May two orgs prove the same domain? | Yes. The first one's admins are told, and an objection suspends the newer proof |
| 7 | May a proven org have Hikyo tell people on its mail domain that another org is not theirs? | Yes. It is off until that org switches it on |
| 8 | Should on-call get a private signal when an unproven org invites people under the name of a proven one? | Yes |
| 9 | On hosted instances, refuse names that contain "hikyo", and the bare words "support", "security", "billing" and "admin"? | Yes, openly |
| 10 | What comes when? | The core (steps 1, 4, 6 and 8 in section 8) before public signup opens. Domain proof later |
| 11 | Also refuse a short public list of well-known brands? | Not at first |
| 12 | `+alias` addresses | Allowed. Throwaway domains are refused, and one inbox gets at most 3 free orgs, counted with SA4's inbox key so that aliases share the limit |

**One difference from section 8.** Step 4 there has a second exception, for two orgs that have proven the same domain. Answer 5 allows only the first exception, so the second is not part of the design. Whoever builds domain proof can ask the owner for it.

## 14. What was not verified

- The LEI figures come from one register, and the lookalike tests from variants I made. No figure comes from Hikyo's own users.
- How often people notice an unproven domain on a Hikyo page is unknown. No test was run.
- Extended Validation: the original page is offline. I read the Internet Archive's copy of 2019-01-02.
- KVK's explanation of the trade name law was read, not the text of the law in force.
- `dnb.com` refused the request, so D-U-N-S rests on Apple's pages.
- That a qualified seal's price fits every provider: two price lists only.
- Whether Microsoft Entra allows two tenants with one display name: I found no statement in its documentation.
- The desktop app and the Kubernetes operator were not checked for finding orgs by name.
- No lawyer has read this. The trademark and trade name points need counsel.

## Sources

All read on 2026-12-22.

| Subject | Source |
| --- | --- |
| Company names | [GLEIF golden copy](https://www.gleif.org/en/lei-data/gleif-golden-copy/download-the-golden-copy), LEI level 1 file of 2026-12-22. Enterprise counts for 2024: [Eurostat SBS_OVW_ACT](https://doi.org/10.2908/SBS_OVW_ACT) |
| Lookalike letters | [UTS #39](https://www.unicode.org/reports/tr39/) and its [confusables data](https://www.unicode.org/Public/security/latest/confusables.txt) |
| Added words in domains | Kintis et al., [Hiding in Plain Sight](https://securitee.org/files/combosquatting_ccs2017.pdf), CCS 2017 |
| Extended Validation | Ian Carroll, [Extended Validation is Broken](https://web.archive.org/web/20190102181046/https://stripe.ian.sh/) (archived). Chromium, [EV UI moving to Page Info](https://chromium.googlesource.com/chromium/src/+/HEAD/docs/security/ev-to-page-info.md) |
| Whether people notice | Thompson et al., [The Web's Identity Crisis](https://www.usenix.org/system/files/sec19-thompson.pdf), USENIX Security 2019. Akhawe and Felt, [Alice in Warningland](https://www.usenix.org/system/files/conference/usenixsecurity13/sec13-paper_akhawe.pdf), USENIX Security 2013. Felt et al., [Improving SSL Warnings](https://research.google/pubs/improving-ssl-warnings-comprehension-and-adherence/), CHI 2015 (abstract). Tan et al., [Can Unicorns Help Users Compare Crypto Key Fingerprints?](https://joshktan.com/papers/chi17.pdf), CHI 2017. Reynolds et al., [Measuring Identity Confusion with URLs](https://research.google/pubs/measuring-identity-confusion-with-uniform-resource-locators/), CHI 2020 (abstract) |
| Attacks in use | [Abnormal](https://abnormal.ai/blog/system-notification-abuse-microsoft-phishing) and [Fortian](https://fortian.com.au/blog/phishing-from-microsofts-own-mail.html) on tenant names. Google, [voice phishing for data theft](https://cloud.google.com/blog/topics/threat-intelligence/voice-phishing-data-extortion). Microsoft, [Storm-2372](https://www.microsoft.com/en-us/security/blog/2025/02/13/storm-2372-conducts-device-code-phishing-campaign/) |
| Domain proof | IETF [draft-ietf-dnsop-domain-verification-techniques-14](https://datatracker.ietf.org/doc/draft-ietf-dnsop-domain-verification-techniques/), a draft, sections 3, 8, 9.8, 9.9 and 9.11 |
| Netherlands | KVK on [trade names and brands](https://www.kvk.nl/starten/wat-is-het-verschil-tussen-handelsnaam-en-merknaam/) and its [name checker](https://www.kvk.nl/starten/naamchecker/). [Business.gov.nl](https://business.gov.nl/regulations/company-name/). [KVK API prices](https://developers.kvk.nl/pricing) |
| United Kingdom | [SI 2015/17, Schedule 3](https://www.legislation.gov.uk/uksi/2015/17/schedule/3/made). [Companies House guidance](https://www.gov.uk/government/publications/incorporation-and-names/incorporation-and-names). [Companies Act 2006, s. 67](https://www.legislation.gov.uk/ukpga/2006/46/section/67) |
| EU registers and seals | [Directive (EU) 2017/1132](https://eur-lex.europa.eu/eli/dir/2017/1132/oj/eng). [Implementing Regulation (EU) 2021/1042](https://eur-lex.europa.eu/eli/reg_impl/2021/1042/oj/eng), EUID. [Regulation (EU) 910/2014](https://eur-lex.europa.eu/eli/reg/2014/910/oj/eng), Art. 35 and Annex III. Prices: [Disig](https://eidas.disig.sk/en/qualified-certificates/pricelist/), [FairSSL for GlobalSign](https://www.fairssl.dk/en/products/globalsign-qualified-seal/), [RapidLEI](https://rapidlei.com/lei-price/) |
| GitHub | [Username policy](https://docs.github.com/en/site-policy/other-site-policies/github-username-policy), [impersonation](https://docs.github.com/en/site-policy/acceptable-use-policies/github-impersonation), [username changes](https://docs.github.com/en/account-and-profile/concepts/username-changes), [domain verification](https://docs.github.com/en/organizations/managing-organization-settings/verifying-or-approving-a-domain-for-your-organization) |
| Google Workspace | [Verify a domain](https://knowledge.workspace.google.com/admin/domains/verify-your-domain-for-google-workspace), [domain already in use](https://knowledge.workspace.google.com/admin/support/troubleshooting/cant-sign-up-my-domain-for-a-google-service) |
| Microsoft Entra | [Custom domain](https://learn.microsoft.com/en-us/entra/fundamentals/add-custom-domain), [tenant id](https://learn.microsoft.com/en-us/entra/fundamentals/how-to-find-tenant), [invitation email](https://learn.microsoft.com/en-us/entra/external-id/invitation-email-elements) |
| Slack | [Name and URL](https://slack.com/help/articles/201663443-Change-your-workspace-or-org-name-and-URL), [verified organizations](https://slack.com/help/articles/360057439733-Verified-organizations), [claimed domains](https://slack.com/help/articles/5513043606547-Claim-and-verify-email-domains) |
| Stripe | [Account set-up](https://docs.stripe.com/get-started/account/set-up) |
| Apple | [D-U-N-S](https://developer.apple.com/help/account/membership/D-U-N-S/), [enrolment](https://developer.apple.com/programs/enroll/), [Apple Business domains](https://support.apple.com/guide/business/add-and-verify-a-domain-axm48c3280c0/web) |
| Bitwarden, 1Password | [Claimed domains](https://bitwarden.com/help/claimed-domains/), [managing users](https://bitwarden.com/help/managing-users/), [fingerprint phrase](https://bitwarden.com/help/fingerprint-phrase/). [1Password team members](https://support.1password.com/add-remove-team-members/) |
| Mail addresses | [RFC 5233](https://www.rfc-editor.org/rfc/rfc5233). [Dots in Gmail](https://support.google.com/mail/answer/7436150) |
