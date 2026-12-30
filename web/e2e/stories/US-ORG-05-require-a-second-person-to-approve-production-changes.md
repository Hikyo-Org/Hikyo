---
id: US-ORG-05
title: "Require a second person to approve production changes"
persona: "org admin"
priority: P1
status: draft
surfaces: [web, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "A publish to a covered environment becomes a request, not a publish."
    mode: todo
  - id: AC2
    text: "The approver sees display names and the keys changed (values masked), not IDs."
    mode: todo
  - id: AC3
    text: "Self-approval is refused unless the policy allows it."
    mode: todo
  - id: AC4
    text: "Bypass needs a reason, is audited and cannot change the policy."
    mode: todo
  - id: AC5
    text: "Copy, import, bulk set and multi-environment publish into a covered environment are refused with a named reason."
    mode: todo
  - id: AC6
    text: "A request expires after the policy TTL and says so."
    mode: todo
---
As an org admin, I want production publishes to need another person's approval, with a logged emergency bypass, so that no single person can change production alone.

## Assumptions users bring

- Like GitHub environment reviewers.

## Journey

1. `hikyo approval policy create --min-approvals 1 --covers <production-environment-id> --approver principal:<id> --bypasser <on-call-principal-id>`: the bypasser is the on-call engineer who requests the urgent fix in step 4.
2. A developer publishes a production change; a request is created.
3. The approver opens `/change-approvals`, reviews and approves; the requester merges.
4. The on-call engineer (the named bypasser) requests an urgent fix and uses `approval request bypass <id> --reason R`.
5. The developer tries `values copy` into production.

## Clash notes

- Scheduled rotation is refused in environments under an approval policy, so this story and US-SEC-03 exclude each other until #1834 lands.

## Hands-on result (2026-12-12)

- AC1: WORKS (`202 … state:open`, "Submitted for approval in production")
- AC2: WORKS (vote list shows an ID ending, minor)
- AC3: WORKS, but message misleading. #1833 hides Approve on one's own request and says why.
- AC4: WORKS (reason required, `approval.bypassed` with reason); "cannot change policy" NOT-TESTED.
- AC5: BROKEN (refused, reason not named). Fixed by #1833: the multi-environment publish refusal names the covered environment.
- AC6: BROKEN. Fixed by #1833: a request past its lifetime is listed and refused as expired.
