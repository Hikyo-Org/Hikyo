---
id: US-DEV-11
title: "Rename or retire a key and remove an environment safely"
persona: "app developer / org admin"
priority: P0
status: active
surfaces: [cli, web]
targets: [dev]
criteria:
  - id: AC1
    text: "A deprecated key is flagged where values are delivered: `values export` (and `run`) print a deprecation warning."
    mode: known-gap
    issue: 1805
  - id: AC2
    text: "Rename states which consumers and adapter targets reference the old name."
    mode: known-gap
    issue: 1805
  - id: AC3
    text: "Deleting an adapter-bound environment is refused, naming the blocking adapter (#1525)."
    mode: manual
    reason: "needs a deployment adapter, which the story instance cannot create: adding one validates against a live Forgejo, GitHub or GitLab origin"
  - id: AC4
    text: "Project delete states that it is irreversible (key shredded) and needs the typed name."
    mode: auto
  - id: AC5
    text: "Deleting an environment asks for confirmation naming what is lost."
    mode: known-gap
    issue: 1805
  - id: AC6
    text: "A deprecated key's declaration page, opened from the matrix, says that it is deprecated and why."
    mode: auto
  - id: AC7
    text: "A deprecated key is marked in the matrix grid itself."
    mode: manual
    reason: "gap tracked in #1868: the matrix grid shows no deprecation marker (hands-on 2026-12-12); the browser assertion is not written yet"
---
As a maintainer cleaning up, I want to rename or deprecate a key and delete an environment or project so that the matrix reflects reality, without breaking consumers or losing data by surprise.

## Assumptions users bring

- Delete is undoable or soft; rename updates consumers.

## Journey

1. `hikyo key update API_URL --deprecated --deprecation-note "use API_HOST"`.
2. `hikyo key rename OLD --name NEW`.
3. `hikyo env delete qa`.
4. `hikyo project delete legacy --confirm legacy`.

## Hands-on result (2026-12-12)

- AC1: MISSING (delivery): `key update <id> --deprecated` works; `run`, `values list`, `values export` show nothing. The web key editor already warns (`MatrixRowEditor.tsx`, `KeyDeclarationDetail.tsx`); AC1 names the delivery output (`values export`, `run`) and AC6 the web UI. The matrix grid itself carries no deprecation marker. (gap: #1805)
- AC2: MISSING: `key rename <id> --name CACHE_REDIS_URL` is live immediately, no warning, `run` now delivers only the new name. (gap: #1805)
- AC3: NOT-TESTED: No adapter set up.
- AC4: WORKS: `deleting a project is irreversible: it shreds the project key. Re-run with --confirm <project-name>`.
- AC5: BROKEN: `hikyo env delete <id>` deletes an environment with its values and history and no confirmation or warning, unlike `project delete --confirm`. (gap: #1805)
