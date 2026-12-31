---
id: US-PLAT-04
title: "Spin up and tear down a per-PR preview environment"
persona: "platform engineer / CI pipeline"
priority: P2
status: draft
surfaces: [cli, api]
targets: [dev]
criteria:
  - id: AC1
    text: "The clone reports which keys it carried; it never carries values the CI credential could not deliver."
    mode: todo
  - id: AC2
    text: "Changes in staging after cloning do not affect the preview, and the clone output says it is a snapshot."
    mode: todo
  - id: AC3
    text: "Teardown removes the environment and its credential bindings; a leftover adapter binding blocks with a named reason (#1525)."
    mode: todo
  - id: AC4
    text: "Cloning or deleting an environment that widens someone's access asks for `--confirm-widening` naming the principals."
    mode: todo
  - id: AC5
    text: "Enhancement, owner decision: preview environments are visually separated from long-lived ones in the matrix."
    mode: todo
---
As a platform engineer, I want each pull request to get a throwaway environment cloned from staging with a few overrides so that preview deploys have correct config and disappear when the PR closes.

## Assumptions users bring

- Branching inherits from the parent; teardown is one call.
- Previews need a database-mode project and a project-scope reveal grant.

## Journey

1. CI with a scoped automation credential runs `hikyo env create --name pr-123 --clone-from <staging-env-id> -o json` (`--clone-from` takes an environment ID, read once from `hikyo env list -o json`) and keeps the generated environment ID (`<pr-env-id>`) from the response; later steps address the environment by that ID, not by name.
2. Sets overrides (`values set` + publish) or public parameters (`env param add`).
3. `hikyo values export --env <pr-env-id> --format dotenv --reveal --output-file <protected-path>` in deploy (without `--reveal` secrets such as `DB_PASSWORD` are omitted; the file is created 0600 and never overwritten).
4. On PR close, `hikyo env delete <pr-env-id> --confirm <pr-env-name>`.

## Clash notes

- Clone is a snapshot, not a live branch. **Decision: (a)** state it at clone time.

## Hands-on result (2026-12-12)

- AC1: WORKS in JSON (`"copied": ["LOG_LEVEL","DB_PASSWORD"], "uncopied_secrets": []`). CONFUSING in table mode, which prints only the environment row.
- AC2: Isolation WORKS: staging `LOG_LEVEL=error` published, pr-124 still `warn`. "Says snapshot" is MISSING.
- AC3: WORKS: env deleted and the env-scoped `read` grant for the workload SA removed. The adapter block names the ids but is permanent (#1525).
- AC4: NOT-TESTED. No name-selecting access rules were set up.
- AC5: MISSING (enhancement, DECISION). Environments carry no preview or ephemeral attribute.
