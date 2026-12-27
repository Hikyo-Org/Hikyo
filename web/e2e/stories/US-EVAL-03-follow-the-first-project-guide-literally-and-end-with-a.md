---
id: US-EVAL-03
title: "Follow the first-project guide literally and end with a published value"
persona: "evaluator"
priority: P0
status: active
surfaces: [cli, web]
targets: [dev]
criteria:
  - id: AC1
    text: "Every command in the first-project guide succeeds in order on a fresh instance; any required extra step (TOTP, step-up, re-login, key declaration) is in the doc where it is needed."
    mode: auto
  - id: AC2
    text: "For an account without an enrolled factor, `org create` names `hikyo account factor enrol-totp`."
    mode: known-gap
    issue: 1853
  - id: AC3
    text: "When the session ends after org creation, the CLI says why and how to continue."
    mode: auto
  - id: AC4
    text: "The guide gives a copy-paste minimal declaration for a plain string key; a malformed declaration is refused with the failing JSON location."
    mode: auto
  - id: AC5
    text: "After `values set` without publish, `values get` shows the value as a draft."
    mode: known-gap
    issue: 1801
  - id: AC6
    text: "The CLI reference documents the `login` / `context create` trust flags, including those the guide uses (`--local`, `--socket`, `--trust-file`) (#1677)."
    mode: auto
  - id: AC7
    text: "After `values set` without publish, the `values set` output names the version id and the `values publish --versions` command, and the matrix shows the value as a draft."
    mode: auto
  - id: AC8
    text: "After publishing, `values get`, `values diff` and the matrix show the value as live in development and absent in production."
    mode: auto
---
As an evaluator, I want to copy the README / getting-started commands top to bottom and end with a value that `hikyo values get` and the UI both show as live so that I trust the docs and understand the model.

## Assumptions users bring

- Quick-start commands run as written; `set` means saved and live; creating an org does not log me out; a key is created by setting it.

## Journey

1. `hikyo login http://localhost:8080` (browser handoff via `/login/cli`).
2. `hikyo account factor enrol-totp`, `hikyo account factor confirm-totp`, `hikyo account factor step-up`.
3. `hikyo org create --name acme` (session ends; log in again).
4. `hikyo project create --name web`, then `hikyo env create --name development` and `--name production`.
5. `hikyo context create dev --instance <ref> --org acme --project web --env development`.
6. `hikyo key create --name LOG_LEVEL --classification config --declaration '<minimal declaration from the guide>'`.
7. `hikyo values set LOG_LEVEL --value-file level.txt`, `hikyo values pending`, `hikyo values publish --versions <id>`.
8. `hikyo values diff --left development --right production` shows LOG_LEVEL set in development and absent in production.
9. Open the project's matrix from the organisation list and see the same state.

## Hands-on result (2026-12-12)

- AC1: BROKEN. (gap: #1784)
- AC2: NOT-TESTED: could not get an MFA-less session once TOTP was enrolled, because local login refuses it.
- AC3: BROKEN. (gap: #1780)
- AC4: WORKS (syntax); CONFUSING (semantic)
- AC5: `set` CONFUSING; `get` BROKEN; matrix WORKS. (gap: #1801)
- AC6: MISSING (#1677 open). Fixed 2026-12-26: the CLI reference has a "Server trust flags" section.

## Activation notes (2026-12-13)

- The spec runs the guide's commands as written on this branch (`first-project.mdx`), answering the prompts the guide leaves implicit (record trust, password, authenticator code), with the instance origin and CLI socket of the stories instance. The first command that fails is the guide's own re-login after `org create` (`--local` is refused once TOTP is enrolled), recorded under AC1. A corrected guide (`localhost` origins, a `login --device` re-login) is followed too: the walker rewrites any local origin to the stories instance, allows only `hikyo` lines plus `export PATH`, `cd`, `printf > file` and `rm`, and approves a device login in a browser; against that guide AC1 passes, so it flips. AC1 is narrowed to the first-project guide: the README and getting-started pages are not followed (follow-up).
- `HIKYO_STORIES_GUIDE_PAGE=<path>` points the walk at another copy of the page, to prove that flip; the unit test `helpers-guide.test.ts` pins the command list of both versions.
- To continue past that failure the spec signs in by device approval, which the CLI error itself recommends, then follows steps 3 to 6 unchanged.
- AC2 is a known gap (#1853): for an account with no factor, `hikyo org create` prints only `hikyo: not found`.
- AC5 is narrowed to `values get` (#1801). AC7 and AC8 hold what already works: the `values set` hand-over line, the matrix draft marker, and the published state in `get`, `diff` and the matrix.
- The matrix URL uses ids (`/orgs/<org>/projects/<project>/matrix`), not names.
