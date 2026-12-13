---
id: US-MCP-02
title: "Let an agent propose a change that a human publishes"
persona: "AI agent / developer"
priority: P1
status: draft
surfaces: [mcp, web]
criteria:
  - id: AC1
    text: "Without the write flag, write tools are not listed."
    check: todo
  - id: AC2
    text: "No MCP tool can publish or reveal."
    check: todo
  - id: AC3
    text: "Staged drafts show the agent identity as author."
    check: known-gap
    issue: 1800
  - id: AC4
    text: "An invalid change is refused by validate with the rule shown."
    check: todo
  - id: AC5
    text: "A staged secret value is accepted write-only and never echoed back."
    check: todo
---
As a developer, I want my agent to stage a config change and validate it, then let me review and publish it so that agents help without being able to change production on their own.

## Assumptions users bring

- Agent writes go through a review step; the human sees who proposed it.

## Journey

1. Operator enables `HIKYO_MCP_WRITE_ENABLED`.
2. Agent calls `hikyo_validate_change` then `hikyo_stage_change`.
3. Agent calls `hikyo_list_pending_changes` and reports.
4. Human opens the matrix, sees the draft attributed to the agent's identity.
5. Human publishes or discards.

## Clash notes

- Drafts are per principal, so "a human publishes the agent's draft" is impossible by design today; the journey follows the model chosen in #1800.

## Hands-on result (2026-12-12)

- AC1: WORKS (instance 1: 5 read tools only)
- AC2: WORKS (7 tools with flag on; none publishes/reveals)
- AC3: MISSING: matrix cell says only "another editor has a draft here" ... (gap: #1800)
- AC4: WORKS:
- AC5: WORKS: stage returns version id only; `list_pending_changes` omits the secret value; canary absent
