---
id: US-PLAT-04
title: "Spin up and tear down a per-PR preview environment"
persona: "platform engineer / CI pipeline"
priority: P2
status: draft
surfaces: [cli, api]
criteria:
  - id: AC1
    text: "The clone reports which keys it carried; it never carries values the CI credential could not deliver."
    check: todo
  - id: AC2
    text: "Changes in staging after cloning do not affect the preview, and the clone output says it is a snapshot."
    check: todo
  - id: AC3
    text: "Teardown removes the environment and its credential bindings; a leftover adapter binding blocks with a named reason (#1525)."
    check: todo
  - id: AC4
    text: "Cloning or deleting an environment that widens someone's access asks for `--confirm-widening` naming the principals."
    check: todo
  - id: AC5
    text: "Enhancement, owner decision: preview environments are visually separated from long-lived ones in the matrix."
    check: known-gap
    issue: 1821
---
As a platform engineer, I want each pull request to get a throwaway environment cloned from staging with a few overrides so that preview deploys have correct config and disappear when the PR closes.

## Assumptions users bring

- Branching inherits from the parent; teardown is one call.
- Previews need a database-mode project and a project-scope reveal grant.

## Journey

1. CI with a scoped automation credential runs `hikyo env create --name pr-123 --clone-from staging`.
2. Sets overrides (`values set` + publish) or public parameters (`env param add`).
3. `hikyo values export --env pr-123 --format dotenv` in deploy.
4. On PR close, `hikyo env delete pr-123`.

## Clash notes

- Clone is a snapshot, not a live branch. **Decision: (a)** state it at clone time.

## Hands-on result (2026-12-12)

- AC1: WORKS in JSON (`"copied": ["LOG_LEVEL","DB_PASSWORD"], "uncopied_secrets": []`)
- AC2: Isolation WORKS: staging `LOG_LEVEL=error` published, pr-124 still `warn`
- AC3: WORKS: env deleted and the env-scoped `read` grant for the workload SA removed
- AC4: NOT-TESTED
- AC5: MISSING (enhancement, DECISION) (gap: #1821)
