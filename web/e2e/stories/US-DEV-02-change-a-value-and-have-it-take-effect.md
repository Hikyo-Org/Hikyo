---
id: US-DEV-02
title: "Change a value and have it take effect"
persona: "app developer"
priority: P0
status: active
surfaces: [web, cli, api]
targets: [dev]
criteria:
  - id: AC1
    text: "Draft vs published state is impossible to miss in the matrix and is never color-only."
    mode: auto
  - id: AC2
    text: "In a non-protected environment, `values set` prints the version id and the exact publish command, and the matrix offers an \"N unpublished edits\" action that opens the publish sheet."
    mode: auto
  - id: AC3
    text: "A consumer fetching before publish gets the old published value; `values pending` lists the unpublished drafts."
    mode: auto
  - id: AC4
    text: "Every write command states whether its change is staged or live: `values set` and history restore stage; `values copy`, `values import`, `values declare` and environment clone write live."
    mode: known-gap
    issue: 1801
  - id: AC5
    text: "Publishing an environment with a required key missing is refused and names the key."
    mode: auto
  - id: AC6
    text: "A value failing its validation rule is refused at save with the rule shown."
    mode: known-gap
    issue: 1799
  - id: AC7
    text: "CLI value outputs show that a draft is pending when one exists (for example `values get`)."
    mode: known-gap
    issue: 1801
  - id: AC8
    text: "Draft vs published state is impossible to miss in MCP output."
    mode: manual
    reason: "MCP is disabled under server --dev, which the stories instance runs; stories drive only web, cli and api."
---
As a developer, I want to edit a value and have my app see it the next time it starts so that config changes are as quick as in Doppler.

## Assumptions users bring

- Saving is publishing; there is no separate draft state; only protected environments might need approval.

## Journey

1. Edit a cell in the matrix and save.
2. See the cell marked as draft, with a visible publish call-to-action.
3. Publish the single change from the cell or the publish sheet.
4. Restart the app via `hikyo run` and see the new value.
5. CLI path: `hikyo values set KEY --stdin`, `hikyo values pending`, `hikyo values publish --versions <id>`.
6. Try publishing a production change and get a ceremony.

## Clash notes

- Almost every peer saves straight to live. **Decision: (a)** keep drafts and make the state and next step obvious; PRODUCT.md makes understanding drafts a success criterion. A "save and publish" shortcut for unprotected environments would be (b); no owner rejection was found, but nothing asks for it either, so it is an owner decision, not a story assertion.

## Hands-on result (2026-12-12)

- AC1: CONFUSING: Draft is an icon plus "unpublished draft" accessible text and a "N unpublished edits · Publish drafts" button (good). But a staged clear on a required key replaces the visible value with "required · absent" while the published value is still set. MCP output NOT-TESTED (`mcp_enabled=false` in `--dev`).
- AC2: CONFUSING: CLI works: `staged LOG_LEVEL (set); publish it with: hikyo values publish --versions pcv_…`. Web needs 2 (open sheet, "Publish selected").
- AC3: WORKS: `run` returned `LOG_LEVEL=debug …` until publish, then `info`. `values pending` lists every key, drafts marked by version.
- AC4: CONFUSING: `set` and restore say staged; `import`, `copy`, `declare` never say published/live.
- AC5: WORKS: `key "NODE_ENV" is required_in environment env_… and resolves to absent: publish is vetoed` (env shown as ID only). Web sheet: `BLOCKED Publish blocked: NODE_ENV in development`.
- AC6: BROKEN: CLI stages `PORT=abc` with no warning; refused only at publish. Web shows "Enter a base-10 integer." but Save stays enabled and stages the draft. (gap: #1799)
