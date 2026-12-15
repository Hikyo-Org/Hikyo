---
id: US-MCP-02
title: "Let an agent propose a change that a human publishes"
persona: "AI agent / developer"
priority: P1
status: draft
surfaces: [mcp, web]
targets: [dev]
criteria:
  - id: AC1
    text: "Without the write flag, write tools are not listed."
    mode: todo
  - id: AC2
    text: "No MCP tool can publish or reveal."
    mode: todo
  - id: AC3
    text: "Staged drafts show the agent identity as author."
    mode: known-gap
    issue: 1800
  - id: AC4
    text: "An invalid change is refused by validate with the rule shown."
    mode: todo
  - id: AC5
    text: "A staged secret value is accepted write-only and never echoed back."
    mode: todo
  - id: AC6
    text: "A human can publish or discard the agent's staged change."
    mode: known-gap
    issue: 1800
---
As a developer, I want my agent to stage a config change and validate it, then let me review and publish it so that agents help without being able to change production on their own.

## Assumptions users bring

- Agent writes go through a review step; the human sees who proposed it.

## Journey

1. Operator enables `HIKYO_MCP_WRITE_ENABLED`.
2. Agent calls `hikyo_validate_change` then `hikyo_stage_change`.
3. Agent calls `hikyo_list_pending_changes` and reports.
4. Human opens the matrix and should see the draft attributed to the agent's identity.
5. Human publishes or discards the agent's staged change.

## Clash notes

- Drafts are per principal, so "a human publishes the agent's draft" is impossible by design today; the journey follows the model chosen in #1800.

## Hands-on result (2026-12-12)

- AC1: WORKS (instance 1: 5 read tools only).
- AC2: WORKS (7 tools with flag on; none publishes/reveals).
- AC3: MISSING: matrix cell says only "another editor has a draft here"; `hikyo values pending` shows `OTHERS PENDING yes`; no author, no value, no version id. (gap: #1800)
- AC4: WORKS: e.g. `value is not one of the 3 declared enum members`, `above the declared max of 65535`, `shorter than the declared min_length of 8`; `valid:false`.
- AC5: WORKS: stage returns version id only; `list_pending_changes` omits the secret value; canary absent.
- AC6: BROKEN: a human running `hikyo values publish --versions <the agent's pcv_…>` is refused with `the current state of this resource refuses the request`. Drafts are per principal and nobody else can merge another person's staged drafts (`values-workflows.mdx:79-80`). (gap: #1800)
