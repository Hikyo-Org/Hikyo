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
may be amended only by reopening its originating ticket, running an independent
adversarial review, and recording the amendment in the ADR itself. Amendments to
this governance document follow that procedure.

**Independent review.** Independent means a reviewer that took no part in
deciding or writing the amendment and starts with fresh context. The reviewer gets
the text and the spec, not the author's conclusions. An AI reviewer may be the same
model as the author. The record names the author and the reviewer, with the model of
each that is an AI. It says "same-model" when the reviewer is the author's model, and
"same-provider" when it is another model of the author's provider. Review by another
model or another provider is optional.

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
