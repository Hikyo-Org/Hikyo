# Hikyo governance

Hikyo uses an honest benevolent dictator for life (BDFL) model. The current
maintainer set has one member, Marc Went, who is that BDFL. If the maintainer
set grows, the BDFL retains final decision authority.

## Roles and powers

The maintainer set jointly holds merge authority, release authority,
security-response authority, and authority to amend this document. Release
authority and signing-key custody are one responsibility and are never split.

Maintainers are invited after sustained, high-quality contributions. Acceptance
includes organization 2FA and the review duties in [`CONTRIBUTING.md`](./CONTRIBUTING.md). A
maintainer may leave voluntarily or be removed by the BDFL for cause, including
security negligence or a breach of project trust.

## Continuity

Twelve consecutive months without maintainer response and without a designated
successor is abandonment. In that case, the stated intent is to archive the
repository instead of implying continued maintenance. The MPL-2.0 license and
this project's pledge allow a renamed fork to continue.

When a successor is designated, `GOVERNANCE.md` names them. Succession transfers
organization and disclosure-channel ownership. Signing authority moves by
re-keying under the recovery root, or by the documented out-of-band trust
bootstrap if that recovery root is unavailable. Plaintext private keys are never
handed to a successor.

No successor is currently designated.

## Conflicts of interest

A maintainer with a personal stake in a decision, including employment, a
competing or hosted offering, or paid work on a contribution, discloses it in
the issue or pull request before deciding. With one BDFL there is no honest
recusal quorum; disclosure in the permanent record is the control.

## Amendment procedure

A locked architecture decision record (ADR), including the OSS mechanics
decision that governs this document,
may be amended only by reopening its originating ticket, passing the
classification and review below, and recording the amendment in the ADR itself.
Amendments to this governance document follow that procedure. A waiver, within the
limits below, is the only exception. The copy of this rule in the
[OSS mechanics ADR](./docs/adr/oss-mechanics.md) changes together with it.

**Independent review.** An amendment locks only after an independent adversarial
Standards and Spec review. Independent means a different model from the
author's, with fresh context. The reviewer gets the text and the spec, not the
author's conclusions. The record names the model. Cross-provider review is
optional, and the record says "same-provider" when that is what ran.

**Classification.** The independent reviewer, not the author, classifies each
amendment as weakening or not weakening. A weakening amendment is one that
weakens a customer protection. An amendment is weakening by default if it touches
[the honest statement](./docs/adr/hosted-service.md#the-honest-statement-documentation-requirement),
an acceptance gate, a refusal, or a control that serves one of these five hard
requirements:

1. Orgs on a shared instance are isolated cryptographically as well as by
   authorization, with no single key whose loss or leak affects every org.
2. Org owners control their own keys and who may help them.
3. The hoster helps an org only after its owner approves, and can never read its
   secrets.
4. Leaked data is unusable, through external key custody, a per-org cut off and
   tripwires.
5. The hoster assumes supply-chain compromise, theft of the full datastore and
   backups, and insider access.

The reviewer may classify such an amendment otherwise and records the reason.
This list only decides the classification. It is not a statement of what Hikyo
protects; the honest statement is.

**Weakening amendments.** A weakening amendment:

- is labelled as weakening;
- is posted for a 14-day public notice before it locks;
- updates the honest statement in the same change;
- can never be waived.

The notice is posted on the reopened ticket and linked from the [public notices
page](https://github.com/Hikyo-Org/Hikyo/blob/dev/docs/governance-notices.md).
Every substantive objection is answered in the record before the amendment
locks; the BDFL keeps the final say, and the record shows the answer. An
amendment that keeps or strengthens a protection needs no notice. These rules
cover locked text only: the ADRs, the honest statement, the acceptance gates and
this document.

**Waivers.** A waiver covers one named amendment. It may skip only two steps: the
full Standards and Spec review, and reopening the originating ticket. Before any
waiver applies, an independent reviewer records the amendment as not weakening. A
skipped step is recorded as "did not run, not CLEAN". Classification, a weakening
amendment and
[acceptance gate 9](./docs/adr/hosted-service.md#acceptance-gates), the
independent cryptographic review, can never be waived. Acceptance gates change
only by amendment, never by waiver.

**Earlier amendments.** This procedure is not retroactive. Earlier waivers stay
as recorded history, and each ADR comes under this procedure the next time it is
amended.

Repository branch and tag protections are enforced and auditable. Organization-wide
2FA enforcement and repository ownership are operational controls whose current
verification lives under `OBL-REPOSITORY-TRANSFER` in the machine-checked
[implementation-status ledger](./docs/status/README.md#obl-repository-transfer). The immutable transfer
record remains in the [historical handoff](./docs/handoff/github-org-transfer.md).

## Fully-open pledge

Every capability required to run Hikyo in production is and will remain open
source; there is no enterprise-edition (`/ee`) directory and there will never be
one.

This includes every functional and administrative outcome: running,
configuring, backing up, restoring, upgrading, and operating Hikyo, including
everything a hosted tenant could see or do. A future hosted service may schedule
and operate released open-source artifacts through documented public
interfaces. It may not contain an exclusive capability, policy engine, API,
recovery mechanism, tenancy control, or data transformation.

The MPL-2.0 license keeps modifications to existing files open. The pledge and
this public amendment procedure govern the wider no-open-core commitment.
