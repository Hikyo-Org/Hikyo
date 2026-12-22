# Research: Paddle or Stripe Managed Payments as merchant of record for the hosted service

> Research input for the [hosted-service GA specification](../spec/hosted-ga.md). It decides nothing. The owner chooses the payment provider (gate GL161). This is not legal or tax advice.

**Date:** 2026-12-22. **Map:** [Hikyo-Org/Hikyo#1301](https://github.com/Hikyo-Org/Hikyo/issues/1301).

**Method.** Every provider page linked here was read on 2026-12-22, without an account and without contacting anyone. "Not answered" means that the public pages read for this note do not say. "My reading" marks an interpretation. Prices exclude VAT unless stated.

**Terms.** A **merchant of record** sells to the customer in its own name, charges VAT and sends the invoice. **SMP** is Stripe Managed Payments. The legal entity behind it is Sold through Link, LLC, in the United States. The "billing service" is Hikyo's own service that talks to the provider ([MB7 to MB10][mb]).

## 1. Recommendation

**Paddle, used mainly through its invoices, on condition that it confirms four points in writing before Hikyo signs.** If it refuses the first or the second, fall back to plain Stripe with Hikyo's own VAT administration, not to SMP.

Why Paddle over SMP:

1. **Business customers need an invoice with payment terms and a bank transfer.** Paddle has both, and an overdue state. SMP has neither, does not support one-off invoices, and starts a subscription only through Checkout or Payment Links ([overview][smp]). Its card subscriptions can follow Hikyo's unpaid process, but only with the right setting, as with cards at Paddle.
2. **Paddle leaves an overdue invoice alone.** It does not retry, pause or cancel, so Hikyo's own clock of 14, 60, 30 and 7 days can run.
3. **The transfer is simpler to document, by a small margin.** The Paddle company that contracts with a Dutch seller is in the United Kingdom, which has an EU adequacy decision until 27 December 2031. SMP is a US company that Stripe's Data Privacy Framework policy does not name. Both groups send data on to the US, and an Irish Stripe company may be the controller for EU buyers (section 4.5), so this point decides nothing alone.
4. **It costs less on invoices:** 3.5% by bank transfer, against about 5.7% plus €0.25 for SMP on a card.

**The four points to get in writing from Paddle:**

1. Hikyo may send its own reminders, show the invoice on its account page, and suspend an org for an unpaid Paddle invoice. Clause 10.1(i) of [Paddle's agreement][pmsa] says "you shall not issue any invoice or make any demand for payment to any Buyer in a Transaction". Its [developer documentation][pinv] tells sellers to "build your own workflow to follow up".
2. Hikyo may end its own contract with a customer over a debt that is legally owed to Paddle, and Paddle will not refund or cancel an invoice in that process without telling Hikyo.
3. A sample invoice to a Dutch and a German business with a VAT number, showing the selling company, its VAT number and the reverse-charge text.
4. Paddle accepts this product, and accepts a later move of the account from a sole trader to a BV.

**The strongest argument against Paddle.** Hikyo's design assumes that the customer owes Hikyo money. With Paddle, the customer buys from Paddle and owes Paddle. Reminders, "non-payment ends the contract", refunds and the co-approver's check all then depend on another company's contract. Plain Stripe meets more of Hikyo's rules and costs less than half as much by bank transfer. If nearly all customers are EU businesses with a VAT number, the VAT work that a merchant of record removes is also modest: reverse-charge invoices, and a periodic listing of EU sales. The recommendation holds only if the owner values not running that administration more than owning the customer's debt.

**What would change the recommendation:** Paddle refusing point 1 or 2. SMP adding invoices with bank transfer. Or an accountant saying that own VAT handling is small work for this customer base.

## 2. Hikyo's rules

These are the rules a provider is measured against. Many are still unconfirmed by the owner, as the last column shows. "Open" without a number means that the rule has no row of its own in the [confirmation list][oc]. The owner accepted OC19 and the answer to CQ5 (section 4.8) on 2026-12-22, and that list does not show either yet.

| No. | Rule | Source | Owner |
| --- | --- | --- | --- |
| R1 | The core knows no plan, price, invoice or payment. A separate billing service maps a plan to limits | MB1, MB2, [GL108][gates] | OC53 open |
| R2 | **An invoice may rest on levels** (counts of projects, environments, keys, members and so on), not on activity such as fetches | [MB4][mb] | open |
| R3 | One org is one billing customer. Two orgs get two invoices | [MB9][mb] | open |
| R4 | **Unpaid invoice:** reminder on the due date and on day 7, read-only on day 14, contract end no earlier than day 74, cut-off no earlier than day 104, key destruction no earlier than day 111 | MB11, MB12, [spec 4.12][spec] | OC21 open |
| R5 | A card that expires before anything is due, a provider outage, or the end of a plan never starts a suspension | [MB11][mb] | open |
| R6 | For non-payment, the outside co-approver looks the invoice up **at the provider** before the cut-off and again before the shred | [MB13][mb] | OC3 open |
| R7 | An invoice is settled when it is paid, credited or waived. A partial payment does not settle. A chargeback starts a new overdue invoice | [MB14][mb] | open |
| R8 | After an objection to a sub-processor, prepaid money goes back without a fee. A refund lifts no suspension | DP6, [SY10, SY23][spec], [GL115][gates] | OC16 answered |
| R9 | **OC19:** no customer established outside the EEA, unless the country has an adequacy decision, until counsel clears the transfer annex. Such a customer cannot create an org | DP3, [DPA draft][dpa] section 1 | OC19 accepted 2026-12-22 |
| R10 | Card and bank details are entered only on the provider's own pages. No payment script on an instance or key origin | [MB10][mb], [GL117][gates] | open |
| R11 | The provider gets a billing customer number, never the org ID or any org content | [MB10][mb], [DPA draft][dpa] section 6 | open |
| R12 | Signed events. Hikyo ignores repeats and reads the invoice state back before it acts. Forged, repeated or out-of-order events change nothing | MB10, [GL116][gates] | open |
| R13 | The provider never cancels a contract or changes a plan by itself | [MB10][mb] | open |
| R14 | Customer and payment records can be exported, so that Hikyo can change provider | [MB10][mb] | open |
| R15 | The provider is established in the EEA, or used under a documented GDPR Chapter V transfer | MB10 (RG5), [H39][spec] | OC61 open |
| R16 | The payment provider is not on the DPA's sub-processor list. The privacy notice names it. The 30-day sub-processor notice therefore does not apply to it | [SY8][spec], [DPA draft][dpa] section 6 | OC61 open |
| R17 | The provider's downtime never stops an org | [MB8][mb], [GL118][gates] | OC53 open |
| R18 | The customer can always settle: the account page works through a suspension, a cut-off and the shred-pending window | [MB7][mb] | OC52 open |
| R19 | A payment wins only if the release arrives before the destruction request. **A bank transfer still under way may come too late** | [SY18][spec] | OC25 open |

**Not settled by Hikyo itself:** whether consumers are accepted (GL160), prices and plans, and what happens when a provider refunds an invoice on its own initiative (section 6).

## 3. Comparison

The last column is the baseline: ordinary Stripe, where Hikyo is the seller and handles VAT itself.

| Question | Paddle | Stripe Managed Payments | Plain Stripe, own VAT |
| --- | --- | --- | --- |
| Who sells | Paddle, as reseller | SMP is merchant of record, but its terms say it is "not the seller of record" | Hikyo |
| Dutch sole trader | Yes, no business check, only website and identity | Netherlands supported, subject to a review. Sole trader not stated | Netherlands supported |
| Invoice with payment terms | **Yes** | **No** | Yes |
| Bank transfer | Yes, on invoices | No. SEPA Direct Debit is in private preview | Yes |
| Reverse charge for EU businesses | Yes | Yes | Yes, Hikyo's own work |
| Billing on levels (R2) | Yes, as quantities or custom lines | Quantities, yes. Extra invoice lines, no | Yes |
| Leaves unpaid invoices alone (R13) | Yes for invoices. Cards need a setting | Setting for cards | Yes, by setting |
| Enforces OC19 (R9) | No | No | No |
| Data role | Separate controller, UK | Controller for the sale. Which company is unclear, Ireland or US | Processor and controller, Ireland and US |
| Payout | Monthly, by the 15th | Rolling, 3 business days (7 days at first) | The same as SMP |
| Fee on €200, business with VAT number | €7.00 by transfer, €10.47 by card | €11.65 by card | €3.40 by transfer, €5.65 by card |

## 4. The eight questions

### 4.1 Acceptance

**Paddle.** Individuals and sole traders [skip the business check][pver] and go through an [identity check][pid]: often automatic, otherwise a government ID and proof of address through a company called Sumsub. A company gives registration documents and owners above 25% ([business verification][pbiz]). Paddle also approves the website where the checkout or the default payment link lives, so a live site is needed first. [What Paddle refuses][paup] includes services that are mainly human work. B2B SaaS is named as its core market.

**SMP.** The Netherlands is a [supported business location][smpelig], and software as a service for business use has an eligible tax code. Access follows an "eligibility review that considers factors such as business type and geography". The product must be "fully automated", with no human service in it. SMP's [terms][smpterms] also ask a seller whose product is an ICT service under DORA, and who sells into the EU, to "comply with organizational resilience requirements".

**Not answered:** whether either provider has a problem with a secrets manager. Whether SMP accepts a sole trader, and whether it needs a VAT number from one that uses the Dutch small-business scheme (KOR). Its terms say the seller "must provide" its VAT number.

**Sole trader to BV.** Paddle's agreement cannot be transferred without its consent, which it may not unreasonably withhold (clause 18.3), and asks for 30 days' notice of a material change (9.5). How Stripe handles this is not answered.

### 4.2 VAT and invoices

**Paddle.** Paddle [charges and pays the VAT][pvat]. A business in another country that enters a valid VAT number pays no VAT and accounts for it at home. Because the seller is Paddle, a Dutch customer is also a cross-border customer. A number can be [added later][padj], and Paddle then refunds the VAT. The buyer has [60 days][pbuyer] to ask. Hikyo sells to Paddle and [charges it no VAT][pchg], and Paddle writes the ["reverse invoice"][pstmt] for that sale.

**SMP.** SMP [handles the VAT][smptax] in every EU country, for domestic Dutch sales too, and sends the invoice in its own name. A [business-to-business reverse charge][smpzero] exists. Hikyo gets a monthly [self-billed invoice][smpinv]. The setting for collecting a customer's tax number is [not available to the seller][smpupd], because SMP controls it.

**Can a Dutch or German company book the invoice?** My reading: yes, as a service bought from a supplier outside the EU, with the VAT shifted to the customer. In the Netherlands that goes in [box 4a][nl4a] of the VAT return. It must carry the data that the [tax authority lists][nlfac], including the supplier's VAT number, and the customer's own number when VAT is shifted. In Germany the duty to send e-invoices covers only sales [between two businesses established in Germany][de]. So neither a UK, a US nor a Dutch seller would fall under it.

**Not answered by both:** a sample EU business invoice. Which VAT number it shows, and whether it carries the required reverse-charge text. The public pages describe the treatment, not the document.

**Plain Stripe.** Hikyo would charge 21% to Dutch customers, shift the VAT for EU businesses and report those sales in a listing (opgaaf ICP), and check VAT numbers. For consumers in other EU countries, Dutch VAT is allowed up to [€10,000 a year][nl10k]. Above that Hikyo needs the One Stop Shop scheme, or local registrations.

### 4.3 Amounts, periods and unpaid invoices

**Amounts based on levels.** Paddle bills [quantities, custom lines and one-off charges][pai] on a subscription. Its own usage metering is on test accounts only, with a waiting list for live use. Hikyo does not need it, because R2 bills counts that Hikyo already has. One clause matters: the seller may not charge for use beyond what was bought unless the buyer "has first agreed to the applicable price and terms during an additional Transaction" (10.1(ii)). My reading: automatic overage without earlier agreement is out, and a customer buys the higher level first. That fits Hikyo's limits. But the same agreement defines usage data as covering "any overage" billed in arrears, and Paddle's guide says overage can be billed at once, so ask Paddle if Hikyo ever wants it.

SMP cannot attach extra [invoice items][smp] to a subscription. Changing the quantity of a subscription is possible. Whether metered prices work with SMP is not answered.

**Yearly plans.** Both support them.

**Bank transfer and one-off invoices.** Paddle: [invoices][pinv] in euro, with payment terms in days, a purchase order number, and [bank details unique to each customer][pwire]. SMP: neither. Its [list of payment methods][smphow] has cards, wallets, Link and some local methods. iDEAL is not on it.

**Failed payments against R4:**

| Hikyo's rule | Paddle invoice | Paddle card | SMP card |
| --- | --- | --- | --- |
| Day 0: due, first reminder | Paddle sends the invoice. No reminder is documented | Payment fails, subscription is `past_due` | Payment fails |
| Day 1 to 14 | `past_due` 24 hours after the due date. [Paddle does nothing more][pdun] | Up to 7 retries, and an email after each of the first 4 | Stripe retries on a [schedule that can be set][sdun] |
| Day 14: read-only | Hikyo does this | Hikyo does this | Hikyo does this |
| Day 30 | Nothing | **Cancelled by default**, on a monthly plan one day before the next billing date. Must be set to "stay past due" | Cancel, mark unpaid or leave past due, by setting |
| Day 74 to 111 | The invoice stays open | If the subscription is cancelled, Paddle also [cancels the unpaid transaction][psim]. It can then no longer be paid there, which breaks R18 | Depends on the setting |

So the Paddle invoice fits R4 and R5. The card route fits on both only with the right setting, and Hikyo must keep its own clock. Paddle's emails come from Paddle (for an account opened now) and SMP's from Link, so customers get messages from two senders. With bank transfers, R19 also matters: the co-approver should ask Paddle or the customer about a transfer under way before the last confirmation.

**Ending on the customer's side.** Both give the customer a page and an email link to cancel the paid subscription. For Hikyo that is the end of a paid plan, not of the contract, which only an org admin can end inside the instance (MB12).

**Refunds.** Paddle must approve most refunds. It does so automatically up to [$400][padj], but not for bank transfers. A yearly refund under R8 can therefore wait on Paddle. Paddle may also refund a buyer who asks within 14 days (10.2). SMP may refund [within 60 days][smpterms]. By default it [approves eligible requests][smphow] without contacting the seller. If that is switched off, it may still refund when the seller does not answer a question within 48 hours. Whether Paddle returns its own fee on a refund is not answered. Clause 10.4 makes the seller repay the full amount and Paddle's costs of the refund. At SMP, the seller also bears VAT that Stripe cannot get back. Stripe [does not return][sref] its processing fee.

### 4.4 Limiting sales by country

**Neither can enforce OC19.** The rule is about where the customer is established, and a payment page sees only an address, a card or an IP address.

- **Paddle** blocks sanctioned countries. No seller setting for a list of allowed countries was found in the [country pages][pcty]. With invoices, Hikyo creates the customer and the address itself, so it can refuse first.
- **SMP** can block countries [outside its tax coverage][smpblock] on request. A custom list needs a paid Radar plan, and Stripe says it "isn't a guaranteed country restriction".

Hikyo must check at signup, before an org exists (R9). Free orgs never reach a payment provider at all. The check should record the country of establishment that the customer states and compare it with the VAT number and billing address. It should also stop the billing service from creating an invoice for any other country.

### 4.5 Data protection

**Paddle is a separate controller,** and so is Hikyo ([clause 14.2][pmsa], [data sharing addendum][pdsa]). For a Dutch seller with buyers outside the US, the contracting company is Paddle.com Market Limited in London. The EU [adequacy decision for the UK][ukadeq] covers that transfer until 27 December 2031. Paddle passes data on to other countries under standard clauses ([privacy notice][ppriv]). A buyer who completes the purchase in the US deals with Paddle.com Inc.

**SMP: a controller for the sale, but which company is not answered.** The [Link privacy notice][lpriv] says that "Stripe" is the controller for "Sold through Link" orders. For people in Europe it names Stripe Technology Company, Limited, in Ireland. The seller's agreement is with Sold through Link, LLC, a [US affiliate][ssvc]. Stripe's [data processing agreement][sdpa] gives Stripe both roles, depending on the task, and says that data goes to the US. Stripe, LLC is certified under the EU-US Data Privacy Framework, but its [policy][sdpf] names only Stripe, LLC. Which transfer basis covers Sold through Link, LLC is not answered. The data processing agreement contains standard clauses as a second basis.

**A deletion risk with SMP.** When a customer asks Link to delete their data, SMP [cancels their subscriptions][smphow] and deletes the customer's data from the customer, invoice and payment records, in the seller's account too. That breaks R13 and R14, and Hikyo would need its own copy of every invoice.

**What it does to Hikyo's texts.** My reading, for counsel:

- **The DPA and its sub-processor list do not change.** The provider sees Hikyo's billing data, not content that Hikyo processes for a customer (R16).
- **The privacy notice must name the provider** as a separate controller and seller, with the country and the transfer basis.
- **H33 and H39 in the honest statement need a second look.** H33 says one central billing service holds the legal name, address and VAT number. A merchant of record holds them as well, as seller, and for its own retention period.
- **Hikyo's terms must say** that the customer buys from the provider and gets the service from Hikyo.

### 4.6 Payouts, reserves, closure and leaving

| | Paddle | SMP |
| --- | --- | --- |
| Payout | Once a month, [by the 15th][ppaid] of the next month, above €100. Then up to 3 working days | [3 business days][spay] after the payment once the account qualifies, 7 calendar days before that. The first payout usually takes 7 to 14 days |
| Holding money back | May keep what it needs for possible refunds and chargebacks, and set off without notice (8.1 to 8.4) | May [set a reserve][smpterms] on its own terms, after notice |
| Normal end | 30 days' notice by either side (16.1) | SMP may suspend or end its service "at any time" |
| Immediate end | Many grounds, some "in Paddle's sole discretion" (16.3) | The same in effect |
| After the end | May hold money until six months later, or until the last subscription expires if that is later (17.4) | Until Stripe finds the risk gone |
| Chargeback | Up to €20 each, and changes may be asked for above [0.65%][pcb] | A fee for each dispute. The amount for the Netherlands was not found on the price pages read |

A yearly prepaid customer makes the Paddle hold longer: the last subscription may expire almost a year after the end.

**Leaving.** Invoices paid by bank transfer are the easiest to move, because there is no stored card. The customer pays the next invoice to someone else. Card customers are harder:

- **Paddle** says there is [no lock-in][pprice] and that data can be migrated. The process and terms for moving stored cards are not answered.
- **SMP** lets the seller take subscriptions over. The seller must tell the customers and have its own right to charge them. It may not charge a stored card on SMP's authorisation (3.7(b)). The Stripe account itself can stay.

Paddle's reports export as CSV. Hikyo's billing service should keep its own copy of every invoice, credit note and settlement from the first day (R14).

### 4.7 Cost for three invented customers

One payment a month in euro. Percentages are of the price without VAT.

**A business with a valid VAT number, so no VAT on the invoice:**

| Route | €20 | €200 | €2,000 |
| --- | --- | --- | --- |
| Paddle invoice, bank transfer: 3.5% | €0.70 (3.5%) | €7.00 (3.5%) | €70.00 (3.5%) |
| Paddle card: 5% + $0.50 | €1.47 (7.3%) | €10.47 (5.2%) | €100.47 (5.0%) |
| SMP, standard EEA card: 1.5% + 3.5% + 0.7% + €0.25 | €1.39 (7.0%) | €11.65 (5.8%) | €114.25 (5.7%) |
| SMP, premium EEA card: 2.8% + 3.5% + 0.7% + €0.25 | €1.65 (8.3%) | €14.25 (7.1%) | €140.25 (7.0%) |
| Plain Stripe, bank transfer: 0.5% (at most €5) + 0.7% + 0.5% | €0.34 (1.7%) | €3.40 (1.7%) | €29.00 (1.5%) |
| Plain Stripe, standard EEA card: 1.5% + 0.7% + 0.5% + €0.25 | €0.79 (4.0%) | €5.65 (2.8%) | €54.25 (2.7%) |

**A Dutch customer without a VAT number, so 21% VAT is added.** The percentage then also runs over the VAT:

| Route | €20 | €200 | €2,000 |
| --- | --- | --- | --- |
| Paddle invoice, bank transfer | €0.85 | €8.47 | €84.70 |
| Paddle card | €1.68 | €12.57 | €121.47 |
| SMP, standard EEA card | €1.63 | €14.04 | €138.19 |
| Plain Stripe, bank transfer | €0.41 | €4.11 | €34.04 |
| Plain Stripe, standard EEA card | €0.90 | €6.78 | €65.59 |

**Where the numbers come from.** Paddle: clause 3.2 of [its agreement][pmsa]. That the fee runs over the amount with VAT follows from the [worked example in its API reference][ptx]: 5% of $652.15 plus $0.50 is the $33.11 shown. SMP: [its pricing article][smpprice] and the [Dutch price list][sprice]. Plain Stripe: the same list, with 0.7% for subscriptions, 0.5% for Tax Basic, and the [bank transfer price][slpm]. $0.50 is €0.47 at the [ECB rate][ecb] of 21 December 2026, $1.0707.

**Not in the tables:** VAT on the fees themselves, currency conversion (2% or more at Paddle for a sale outside the account currency), chargebacks, and an accountant. That last one is the real price of plain Stripe. For comparison, 100 customers at €200 would pay €700 a month to Paddle by transfer and €340 to Stripe by transfer. The difference of €360 a month is the budget for own VAT administration.

**Small amounts.** With one customer at €20, Paddle pays out only when the balance passes €100, so after about six months.

### 4.8 Webhooks and what Hikyo builds

| | Paddle ([verification][psig], [delivery][pwh]) | Stripe, both variants ([webhooks][swh]) |
| --- | --- | --- |
| Signature | HMAC-SHA256 over timestamp and body, one secret per destination | HMAC-SHA256 over timestamp and body, one secret per endpoint |
| Age check | 5 seconds by default in the SDKs | 5 minutes by default in the libraries |
| Retries | Up to 60 in about two days | Up to three days |
| Order and repeats | Not guaranteed. Compare `occurred_at`, drop a repeated `event_id` | Not guaranteed. Track event IDs, and do not rely on `created` |
| Source addresses | Published list | Published list |
| Secret rotation | "May" come later | Two secrets valid for up to 7 days |

Both can meet R12. Both signatures use a shared secret, so anyone who steals it can forge events. That is why Hikyo reads the state back from the API before it acts.

**R10 differs.** Stripe Checkout runs on Stripe's own page. Paddle's checkout is [a script on the seller's page][pcheck] that opens Paddle's form, and its fully hosted page is for Mac and iOS apps only. That script may run on the billing service's account page. It may never run on an instance or key origin. Whether this still counts as "the provider's own pages" is for the owner. An invoice paid only by bank transfer avoids the question, although Paddle still asks for a default payment link.

**To build for either one, in the billing service and not in the core:**

1. Billing customers with a random number. That number, and never the org ID, goes to the provider.
2. The country check of section 4.4.
3. The mapping from plan to limits, and the invoice amount from the daily usage report.
4. The webhook receiver: signature, age, repeats, order, and reading the state back.
5. Hikyo's own clock for R4, with pause for a dispute. The provider's status is input, never the trigger.
6. Reminders on day 0 and day 7, if the provider allows them.
7. The settlement record and the release call to the instance (MB15).
8. A daily comparison with the provider, and an own copy of every invoice and credit note.
9. An alert to a person when the provider refunds, cancels or deletes something by itself.

**Extra with Paddle:** invoices through the API, the "stay past due" setting for cards, and the approved website. **Extra with SMP:** the Checkout session, a replacement for due dates, and protection against deleted records. **Extra with plain Stripe:** VAT number checks, invoice texts, VAT returns and the EU sales listing.

**The co-approver (R6).** The owner accepted on 2026-12-22 that customers' project names and contact names stay hidden from the co-approver ([CQ5][ocs]). Paddle's [Finance role][pteam] therefore does not fit as it stands. It can view transactions, customers, subscriptions and adjustments, and has full access to reports, so it shows customers' contacts. One of these is needed instead, and neither was checked with Paddle:

- **A small page in the billing service** that shows only the number and state of an invoice. The co-approver then relies on Hikyo's service and no longer looks "at the payment provider itself", as MB13 asks.
- **An API key that reads only transactions,** held by the co-approver. Whether its answers leave out every contact detail has to be tested.

**A customer's company name is not clearly covered.** The question in CQ5 names only project names and the names of customers' contacts. Its background notes that an invoice lookup can show "a customer's name and billing contact", and its recommendation is to "show only the number and state of an invoice", which would hide the company name too. The owner should say whether that is meant.

## 5. Rules that neither can fully meet

| Rule | Why | What Hikyo can do |
| --- | --- | --- |
| **R9 / OC19**, country of establishment | Providers see payment data, not establishment | Check at signup |
| **R13**, never cancels by itself | Both may cancel or refund in their own judgement, and both let the customer cancel | Treat it as an event to look at, never as a contract end |
| **R15**, established in the EEA | Paddle's company is in the UK, the contracting SMP company in the US | Use the second half of the rule: a documented transfer |
| **R8**, refunds in Hikyo's hands | Only the seller can pay back. Paddle approves larger ones, SMP can refund alone | Allow time for it in the terms |
| **R4, the reminders** | Neither sends Hikyo's reminders. Paddle's terms may even forbid Hikyo to | Ask Paddle in writing (point 1) |

Plain Stripe meets R4, R8 and R13 in full, because Hikyo is the seller. It shares the problem with OC19. For R15 it is half better: the contract is with a [Stripe company in Ireland][sssa], but data still goes to the US.

## 6. Open questions

**For a lawyer:**

1. With a reseller, the customer owes the provider. Can Hikyo's contract still end for non-payment, and who gives the notice of default? SMP's terms point the other way: Hikyo stays the seller, and SMP acts as its undisclosed agent.
2. Under Paddle's clause 10.1(i), is a reminder from Hikyo a "demand for payment", and does showing a copy of the invoice count as issuing one?
3. Who tells customers about the second controller, and is the wording of H33 and H39 still right?
4. Does the adequacy decision for the UK count as the "documented Chapter V transfer" that MB10 asks for? And which Stripe company is the controller for an EU buyer at SMP?
5. If consumers are accepted (GL160): the 14-day right to withdraw, and the refund rules of the provider.
6. Does the DORA clause in SMP's terms, or in a customer's contract, bring duties with it?

**For an accountant:**

1. How a Dutch sole trader books sales to a UK reseller or a US agent, with and without the small-business scheme (KOR).
2. Whether the self-billed invoice is enough for Dutch records, and how long each record must be kept. The 10-year period in MB9 is for One Stop Shop sales, which Hikyo would not report itself with a merchant of record.
3. Whether a sample invoice of the provider can be booked in the Netherlands and Germany.
4. What own VAT administration would cost a year with mostly business customers. This decides whether a merchant of record is worth its price.

**For the owner:**

1. Businesses only, or consumers too? Businesses only makes plain Stripe much more attractive.
2. Is bank transfer on invoice enough at the start, with cards later? That avoids most of the trouble in this note, but suits yearly plans better than €20 a month.
3. What should happen when a provider refunds an invoice by itself? MB14 covers a chargeback, but not this. SY10 covers only refunds that Hikyo starts.
4. May the co-approver see a customer's company name on an invoice? CQ5 does not clearly say (section 4.8).

## 7. Limits of this note

- Nobody tested an account, and nobody asked a provider anything. Documentation and contracts can differ from practice, as clause 10.1(i) shows.
- Stripe's legal pages opened partly in Dutch. The Managed Payments terms (28 September 2026) and the general terms were read in English. Stripe's data processing agreement and the Link terms were read in Dutch.
- Four Stripe support articles (prices, invoices, zero tax, country blocking) were read through a tool that summarises, not in the original text. An independent reviewer later read them in full. The end date of the EU decision on the UK was seen only in search results.
- Paddle's agreement was last updated on 3 December 2026, and changes apply to existing sellers after 30 days. Read it again before signing.
- Other merchants of record were not compared. Shopify was ruled out before this research.

<!-- links -->

[mb]: https://github.com/Hikyo-Org/Hikyo/issues/1324#issuecomment-7929877381
[spec]: ../spec/hosted-ga.md
[gates]: ../spec/hosted-ga-gates.md
[oc]: ../spec/hosted-ga-owner-confirmations.md
[ocs]: ../spec/hosted-ga-owner-confirmations.md#7-open-questions-about-the-co-approver
[dpa]: ./hosted-dpa-content.md
[pmsa]: https://www.paddle.com/legal/terms
[pdsa]: https://www.paddle.com/legal/data-sharing-addendum
[pbuyer]: https://www.paddle.com/legal/buyer-terms
[ppriv]: https://www.paddle.com/legal/privacy
[pprice]: https://www.paddle.com/pricing
[pver]: https://www.paddle.com/help/start/account-verification/what-is-account-verification
[pid]: https://www.paddle.com/help/start/account-verification/what-is-identity-verification
[pbiz]: https://www.paddle.com/help/start/account-verification/what-is-business-verification
[paup]: https://www.paddle.com/help/start/intro-to-paddle/what-am-i-not-allowed-to-sell-on-paddle
[pvat]: https://www.paddle.com/help/sell/tax/how-paddle-handles-vat-on-your-behalf
[pchg]: https://www.paddle.com/help/manage/get-paid/should-i-charge-paddle-vattax-for-payouts
[pstmt]: https://www.paddle.com/help/manage/get-paid/what-statements-will-i-receive
[ppaid]: https://www.paddle.com/help/manage/get-paid/when-and-how-do-i-get-paid
[pcb]: https://www.paddle.com/help/manage/risk-prevention/understanding-chargebacks-with-paddle
[pteam]: https://www.paddle.com/help/start/set-up-paddle/can-i-invite-members-of-my-team
[pinv]: https://developer.paddle.com/build/invoices/create-issue-invoices
[pwire]: https://developer.paddle.com/concepts/payment-methods/wire-transfer
[pdun]: https://developer.paddle.com/build/retain/configure-payment-recovery-dunning
[psim]: https://developer.paddle.com/webhooks/simulator/subscription-canceled
[padj]: https://developer.paddle.com/build/transactions/create-transaction-adjustments
[pai]: https://developer.paddle.com/get-started/how-paddle-works/ai-companies
[pcty]: https://developer.paddle.com/concepts/sell/supported-countries-locales
[pcheck]: https://developer.paddle.com/concepts/sell/self-serve-checkout
[ptx]: https://developer.paddle.com/api-reference/transactions/get-transaction
[psig]: https://developer.paddle.com/webhooks/about/signature-verification
[pwh]: https://developer.paddle.com/webhooks/about/respond-to-webhooks
[smp]: https://docs.stripe.com/payments/managed-payments
[smphow]: https://docs.stripe.com/payments/managed-payments/how-it-works
[smpelig]: https://docs.stripe.com/payments/managed-payments/eligibility
[smptax]: https://docs.stripe.com/payments/managed-payments/tax-compliance
[smpupd]: https://docs.stripe.com/payments/managed-payments/update-checkout
[smpterms]: https://stripe.com/legal/managed-payments
[smpprice]: https://support.stripe.com/questions/stripe-managed-payments-pricing-and-payment-methods
[smpinv]: https://support.stripe.com/questions/which-invoices-will-i-receive-for-managed-payments-transactions
[smpzero]: https://support.stripe.com/questions/why-is-there-no-tax-on-my-managed-payments-transaction
[smpblock]: https://support.stripe.com/questions/block-payments-from-tax-unsupported-countries-using-radar
[lpriv]: https://link.com/privacy
[sssa]: https://stripe.com/legal/ssa/NL
[sdpa]: https://stripe.com/legal/dpa
[sdpf]: https://stripe.com/legal/data-privacy-framework
[ssvc]: https://stripe.com/legal/service-providers
[sprice]: https://stripe.com/en-nl/pricing
[slpm]: https://stripe.com/en-nl/pricing/local-payment-methods
[spay]: https://docs.stripe.com/payouts
[sdun]: https://docs.stripe.com/billing/revenue-recovery/smart-retries
[sref]: https://docs.stripe.com/refunds
[swh]: https://docs.stripe.com/webhooks
[ukadeq]: https://eur-lex.europa.eu/eli/dec_impl/2025/2574/oj/eng
[nl4a]: https://www.belastingdienst.nl/wps/wcm/connect/bldcontentnl/belastingdienst/zakelijk/btw/zakendoen_met_het_buitenland/zakendoen_buiten_de_eu/aangifte_doen_als_u_zakendoet_buiten_de_eu/aangifte_doen_als_u_diensten_afneemt_van_leveranciers_uit_niet_eu_landen
[nlfac]: https://www.belastingdienst.nl/wps/wcm/connect/bldcontentnl/belastingdienst/zakelijk/internationaal/btw_voor_buitenlandse_ondernemers/btw_administratie/verplichte_gegevens_op_uw_factuur
[nl10k]: https://www.belastingdienst.nl/wps/wcm/connect/nl/btw/content/btw-diensten-particulieren
[de]: https://www.bundesfinanzministerium.de/Content/DE/FAQ/e-rechnung.html
[ecb]: https://www.ecb.europa.eu/stats/policy_and_exchange_rates/euro_reference_exchange_rates/html/index.en.html
