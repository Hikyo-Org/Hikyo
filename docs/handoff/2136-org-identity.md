# Handoff: org names and lookalike orgs (2136)

Date: 2026-12-22. It follows [the owner's first](./1335-hosted-ga-owner-answers-1.md) and [second answers](./1335-hosted-ga-owner-answers-2.md), where OC7 was still under investigation. Ticket: [Grilling: org identity and lookalike names](https://github.com/Hikyo-Org/Hikyo/issues/2136).

## Result

The owner chose option D of [the research](../research/hosted-org-identity.md) and accepted every recommended answer. Section 13 there lists them.

| Text | What changed |
| --- | --- |
| [Specification](../spec/hosted-ga.md) | SY27 is new. IR7 is confirmed, and SA7 and SA9 get additions. Sections 3.4, 4.7, 4.13, 7, 9 and 10 follow. The honest statement gains H50 |
| [Gate list](../spec/hosted-ga-gates.md) | GL89 covers renaming too. GL170 (stop page), GL171 (refused names) and GL176 (the inviter's address) are new |
| [Confirmation list](../spec/hosted-ga-owner-confirmations.md) | OC7 is answered. OC7a holds the details that the owner has not confirmed |
| [Amendment proposals](../spec/hosted-ga-amendments.md) | Proposals 4 and 12 have their text on org names. Proposal 2 says that the co-approver may see an org's name. Proposal 6 has a row for the refusal that the org's trail does not show. Email invitations are new in section 28 |
| [DPA draft](../research/hosted-dpa-content.md) | One row for the data that the stop page needs |

The second answers left one point to this change: whether the co-approver sees an org's name. The owner decided on 2026-12-22 that they may, and only the org's own name. The names of projects and contacts stay hidden (SY29). The org id always stands beside it.

The owner also decided on 2026-12-22 who may invite by email: a provider's address counts when the provider is configured for it, and an org's admin can always invite, also through the org's own provider. How that works is part of OC7a. SY27 has the table with each provider's own documentation.

No locked ADR and no product code was changed.

## Next steps

1. The owner confirms or changes OC7a. Its largest part is the refusal after a rename.
2. [Hosted GA W11: org names that are not unique](https://github.com/Hikyo-Org/Hikyo/issues/2106) can be built. It must ship before public signup opens on a hosted instance, and no release may contain it before proposals 4, 6 and 12 lock and the change to the social sign-in specification (section 28 there) is accepted.
3. [Hosted GA W11: prove an org's domain](https://github.com/Hikyo-Org/Hikyo/issues/2144) comes later. It has no milestone and no amendment text yet. It switches on the signal to on-call.

## Not taken over from the research

Two suggestions there are not part of the design: telling all members about a rename (the stop page reaches only members of an org that the new name resembles), and a separate confirmation before a person's first secret in an org without a proven domain.

## Not verified

- Whether people notice the stop page, and how often it appears for honest orgs.
- That the comparison and the refusals can run without a difference in response time. Nobody has built them.
- Which clients besides the CLI and the Kubernetes operator accept an org name. #2106 starts with that.
