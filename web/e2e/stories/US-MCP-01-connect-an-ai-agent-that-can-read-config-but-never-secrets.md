---
id: US-MCP-01
title: "Connect an AI agent that can read config but never secrets"
persona: "AI agent (and the developer configuring it)"
priority: P1
status: draft
surfaces: [mcp, install]
targets: [dev]
criteria:
  - id: AC1
    text: "With MCP disabled, `/mcp` returns a clear \"MCP disabled\" error, not a 404 or bare 503."
    mode: known-gap
    issue: 1824
  - id: AC2
    text: "Config values are visible to the agent; secret values are reported as present/absent only."
    mode: todo
  - id: AC3
    text: "The agent cannot see projects or environments outside the credential's scope."
    mode: todo
  - id: AC4
    text: "Agent calls appear in the audit with the service account name."
    mode: known-gap
    issue: 1825
  - id: AC5
    text: "Docs give copy-paste setup for at least Claude Code and Codex."
    mode: todo
  - id: AC6
    text: "Exceeding admission caps returns a named \"too many concurrent requests\" error."
    mode: todo
---
As a developer using Claude Code or Codex, I want to connect my agent to Hikyo with a scoped credential so that it can list environments and inspect config, see which secrets exist, and never see a secret value.

## Assumptions users bring

- `claude mcp add <url>` with a token; enabled from the UI; audit shows agent reads.

## Journey

1. Enable MCP in instance settings (managed configuration), set allowed origins and apply.
2. Create a read-only service account for the agent.
3. Add the MCP server to the agent with `Authorization: Bearer`.
4. Agent calls `hikyo_list_environments`, `hikyo_list_definitions`, `hikyo_inspect_configuration`.
5. Agent asks for a secret value.
6. Review agent reads in the audit trail.

## Hands-on result (2026-12-12)

- AC1: BROKEN vs AC: `POST /mcp` and `/mcp/codex` → `404 {"error":{"code":"not_found","message":"not found"}}`. Docs list 404 as the expected symptom. (gap: #1824)
- AC2: WORKS: `hikyo_inspect_configuration` returns `value` for config keys and only `set: true` for `DB_PASSWORD`; canary absent from all frames.
- AC3: WORKS: another project and a nonexistent project both → `isError: true, "Hikyo operation refused"` (uniform).
- AC4: MISSING for reads: successful `list_environments`/`inspect_configuration` produced no audit row; only `grant.denied` (origin `mcp`) and write-tool rows exist, actor as `mch_…` id. Name rendering in the audit UI NOT-TESTED (bootstrap admin has no audit-read; project audit page says so). (gap: #1825)
- AC5: Codex WORKS (`/mcp/codex` 2025-06-18 initialize + tools/list verified). Claude Code CONFUSING: doc example points at `/mcp` and calls Claude Code "not verified … incompatible"; a standard `initialize` (2025-06-18 or 2025-11-25) to `/mcp` is refused with "native Codex clients must use /mcp/codex", and `/mcp/codex` refuses 2025-11-25 outright instead of negotiating down to 2025-06-18.
- AC6: WORKS in substance: 150 parallel calls → 138 × `429 Too Many Requests`, `Retry-After: 60`. Body is plain text, not a JSON-RPC error (minor).
