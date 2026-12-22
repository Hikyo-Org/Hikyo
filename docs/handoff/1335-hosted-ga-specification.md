# Handoff: hosted-service GA specification and amendment proposals (1335)

Date: 2026-12-22. Ticket: [Synthesis: hosted-service GA specification and amendment proposals](https://github.com/Hikyo-Org/Hikyo/issues/1335), the destination of the [Wayfinder map: Hikyo hosted service at general availability](https://github.com/Hikyo-Org/Hikyo/issues/1301).

## Result

| File | Content |
| --- | --- |
| [hosted-ga.md](../spec/hosted-ga.md) | The specification: decision index, design by area, conflicts settled, honest statement, open points, build order |
| [hosted-ga-amendments.md](../spec/hosted-ga-amendments.md) | One proposal per locked ADR, with text, originating ticket and classification |
| [hosted-ga-gates.md](../spec/hosted-ga-gates.md) | Every gate, who can clear it, what it blocks |
| [hosted-ga-owner-confirmations.md](../spec/hosted-ga-owner-confirmations.md) | Every decision made under delegation that the owner has not confirmed |
| `docs/research/hosted-*.md` | 13 research files from the `research/hosted-*` branches, and the DPA draft for counsel, which has had **no legal review** |

No locked ADR, ticket or notice was changed.

## Next steps

1. The owner reads the [confirmation list](../spec/hosted-ga-owner-confirmations.md), first section first.
2. After this merges, file the implementation tickets for W0's CI check on security claims and for W1 to W16 in the [build order](../spec/hosted-ga.md#10-build-order). The Sealed protocol specification is first, with the request to an external cryptographic reviewer beside it. Sealed code waits for that review (SY17).
3. The governance change ([pull request 2057](https://github.com/Hikyo-Org/Hikyo/pull/2057)) merges, not before 2027-01-05 00:00 UTC.
4. Then the amendments follow the sequence in [section 12](../spec/hosted-ga.md#12-how-the-amendments-get-locked): one pull request per ADR, reviewed as a set, one 14-day notice.

## Blocked on the owner

The passkey test, the hosted domain, the co-approver's agreement, counsel, the external cryptographic review, providers, and the cost of the load test. Section 6 of the confirmation list has them all.

## Checks and reviews

The pull request records which checks and reviews ran, on which commit, and what was not reviewed again. The classification of each amendment is in the overview of the amendments file.
