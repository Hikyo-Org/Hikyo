# User stories

A story is one user goal with acceptance criteria, written as Markdown with YAML
front matter, and checked by a Playwright spec that drives the real product the way
that user would: a browser page, the CLI binary, and the API. The runner starts one
server with `server --dev` on PostgreSQL, seeds an organisation, and runs each
story as its own persona. The flow suite covers the same product on SQLite; stories
add the PostgreSQL path and the cross-surface journeys.

## Run

```sh
./scripts/ci/start-ci-postgres.sh                     # disposable PostgreSQL on 127.0.0.1:5432
pnpm --dir web run e2e:install                        # once: the browser
pnpm --dir web run stories:install                    # the assero helper (needs a token, see below)
pnpm --dir web build                                  # the SPA the server embeds
pnpm --dir web run stories:typecheck                  # the specs, which web's own typecheck leaves out
pnpm --dir web run stories                            # all stories through assero; add --story US-DEV-05, --priority P0 or --issue 1234
pnpm --dir web run stories:check                      # assero check: catalogue, and every runnable key in exactly one spec
docker container rm --force hikyo-ci-postgres         # when done
```

The specs import `@dunky13/assero-playwright` from GitHub Packages, which needs a token even to read.
It is its own package here (`package.json`, `pnpm-lock.yaml` and `.npmrc` in this directory), so the
rest of `web/` installs without one. Create a classic token with only `read:packages`, export it as
`NODE_AUTH_TOKEN`, and add this line to your user `~/.npmrc` (pnpm does not expand variables in a
repository's own registry credentials):

```ini
//npm.pkg.github.com/:_authToken=${NODE_AUTH_TOKEN}
```

`@playwright/test` is linked to `web/`'s copy, so install `web/` first; the helper and the specs then
share one Playwright. `web/tsconfig.json` leaves out the specs and the helpers that import the helper's
types (`helpers-deva.ts`, `tenant.ts`); a new file that imports it must join that list, and is checked by
`pnpm --dir web run stories:typecheck`.

- `HIKYO_STORIES_POSTGRES_DSN` selects another PostgreSQL. It defaults to the DSN
  `start-ci-postgres.sh` provides and the run fails fast, naming that script, when
  nothing answers there.
- The database must be empty. A run bootstraps the instance and creates a root key
  in a fresh state directory, so a second run against the same database cannot
  start. Remove the container between runs (it is started with `--rm`).
- `HIKYO_E2E_BINARY` runs a prebuilt `-tags ui` binary instead of building one.
- `HIKYO_E2E_PORT` and `HIKYO_E2E_PORT_OPERATIONAL` move the instance beside a flow run.
  Stories keep their administrator session in their own `.auth/stories-state.json`, so the two runs
  do not overwrite each other. Known limit: stories have no `refreshSharedSession`, so a story that
  grants or revokes the administrator's own access leaves that session dead for later stories.
- The instance runs hermetically, as the security suite does: the datastore, state directory
  and CLI socket are set, plus the per-IP pre-auth allowance raised to 2000 per minute: personas share one
  loopback address, and enrolling the second persona's TOTP hit a 429 at the default of 10. Criteria about
  rate limits or admission caps (for example US-OPS-08 AC1, US-MCP-01 AC6) therefore need their own instance
  or a lowered override, or they would pass or fail wrongly here. The flows' fake adapters and disabled
  budgets are not used.
- `stories` and `stories:check` run the pinned assero (`scripts/ci/assero-version`, through
  `scripts/ci/run-go-tool.sh assero`; Go and network on first use). Assero owns the catalogue
  validation, verdicts and run log; both scripts forward extra arguments, so
  `pnpm --dir web run stories:check --issues` also fails when a known-gap issue is closed. That needs
  `gh` and a network, so it is a manual check (run it before closing a gap issue). No CI lane runs
  `stories:check` on `dev` yet: the `stories` CI job, with an `assero check` step, lands separately
  through `main` (#1872).

## Story file

`US-<AREA>-NN-<kebab-slug>.md`, for example `US-DEV-05-publish-a-value.md`, with a
spec of the same stem, `US-DEV-05-publish-a-value.spec.ts`. IDs are never reused.

```markdown
---
id: US-DEV-05
title: Publish a value in the web UI and read it from the CLI
persona: app developer
priority: P1                 # P0 | P1 | P2
status: active               # draft | active
surfaces: [web, cli, api]
targets: [dev]            # the one deployment the suite provisions for itself
criteria:
  - id: AC1
    text: A staged value appears as a draft in the environment matrix.
    mode: auto
  - id: AC2
    text: The value is readable from a phone-sized viewport.
    mode: manual
    reason: covered by the mobile flow project
  - id: AC3
    text: <behaviour that is broken today>
    mode: known-gap
    issue: 1234
---
As a <persona>, I want <goal>, so that <benefit>.

## Context
```

| `mode` | Meaning | Needs |
| --- | --- | --- |
| `auto` | A test in the spec asserts it | a `criterion('US-XXX-NN/ACn', ...)` |
| `manual` | A person verifies it elsewhere | `reason` |
| `known-gap` | Broken today; the test must fail | `issue` (an open issue number) |
| `todo` | Not yet written, or an enhancement awaiting an owner decision | draft stories only |

`surfaces` lists where the user meets the product: `web`, `cli`, `api`, `mcp`, `operator`
(Kubernetes operator and chart), `compose`, `install` (release, installer, host) and `desktop`. The runner
drives only `web`, `cli` and `api`, so an executable spec asserts those parts of a story; the other surfaces
are documented journeys that a person or another suite covers.

A `draft` story is not run and has no spec. Promote it to `active` in the PR that adds
its spec; `todo` is then no longer allowed.

## Spec

```ts
criterion('US-DEV-05/AC1', async ({ page }) => { /* ... */ });
```

`criterion` takes the full key, written literally (assero's source scan needs it), and creates one
test titled with that key. It comes from `@dunky13/assero-playwright` with `test` (import both from there, not from `@playwright/test`; `expect` is the same). `assero check` rejects a key that is unknown,
duplicated, `manual`, `todo` or in a draft story, and a runnable key no spec mentions. The package is a web
devDependency pinned to its GitHub release tarball (GitHub Packages needs a token); a criterion body destructures
only the fixtures it needs, and `browser` is not typed there, so use `browserOf(context)` from `tenant.ts`.

- Do not touch the instance at module scope: specs are loaded without the global setup, so the
  seed does not exist yet. Read it in `beforeAll`.
- Make each story its own persona and CLI home: `enrolledAccount(browser, label, 'org',
  false, { org: seed.org, storageState: STORIES_STORAGE_STATE })` and `newCliHome()`. Do not share
  accounts between stories. Remove the home and call `stopDeviceLogins()` in `afterAll`.
- `cli.ts` runs verbs without a terminal (`hikyo`) and runs `hikyo login` on a
  pseudo-terminal, which it requires by design (`startDeviceLogin`, using `script`).
  Secrets never go in argv: pass credentials with `--token-file`.

## Serial and independent criteria

Criteria are independent tests by default. Select one story with `pnpm --dir web run stories --story US-DEV-05`; a single criterion runs directly through Playwright, `pnpm --dir web exec playwright test -c e2e/stories.config.ts --grep 'US-DEV-05/AC3'`. A spec
may use `test.describe.configure({ mode: 'serial' })` only when its criteria are steps of one
journey, each needing the previous step's state (sign in, then whoami, then logout). In a serial
spec a failed step makes the later ones skip, and a skip is not a verdict on those criteria: fix
the first failure and rerun. A `known-gap` criterion stays independent of that chain: do its setup in
`beforeAll` rather than in a serial step, so a failure upstream cannot masquerade as the expected one.

## Known gaps

A `known-gap` test fails normally while the behaviour is broken (assero contract section 3: tests never
invert their result). Assero reads the issue number from the failure message and reports `gap-open`;
when the behaviour works, the test passes, assero reports `gap-fixed` and fails the run. That is the
cue to change the criterion to `auto` and close the issue in the same PR.

A failure of any kind would be read as the gap, so the test must only be able to fail for the reason
the issue names:

1. Do all setup outside the criterion body: `beforeAll`, helpers, or earlier criteria.
2. Make the gap the last and only assertion in the body, with a short timeout, and put
   `known gap #<issue>` at the start of its message, for example
   `await expect(row, 'known gap #1234: the row is missing').toBeVisible({ timeout: 2_000 })`.

Anything that breaks in setup would otherwise count as the expected failure.

## Assero

The catalogue format (front matter fields, `mode`, `targets`, the `US-<AREA>-NN/ACn` keys) is
[assero's](https://dunky13.github.io/assero/): it owns the catalogue, verdicts and the run log while
tests stay in Playwright. `web/assero.yaml` configures it: one target `dev` and one suite `stories`
that runs this Playwright config with a JUnit reporter (its output path is set by the suite's `env:`
map). The version is pinned in `scripts/ci/assero-version` and built by `run-go-tool.sh` like the
other pinned Go tools.

```sh
./scripts/ci/start-ci-postgres.sh                 # from the repository root; an empty database, as above
pnpm --dir web run stories:check                  # assero check --config assero.yaml
pnpm --dir web run stories                        # assero run --config assero.yaml --target dev
```

- The suite provisions its own instance (global setup), so `dev` is `provisioned: true` and has no `baseURL`.
- Results and the run log are written to `web/assero-results/<run>/` (self-ignored); `web/.assero/` is the record cache.
- `spec.ts` file names must match their story file; `pairing.test.ts` checks it because `assero check` pairs keys, not files.
- A failing test makes Playwright restart its worker, which runs `beforeAll` again, and under assero every
  open known gap fails. Two rules keep that cheap: declare `known-gap` criteria after the `auto` ones in
  each spec (Playwright runs in declaration order), and make setup run once per run. The package's worker-scoped
  `setupOnce` fixture (ids only, kept in `$ASSERO_CACHE`, else `.assero/cache/local.json`) does that; use `test` from the
  package and destructure it in `beforeAll`. `tenant.ts` wraps it: `storyAccount` resumes a persona, `signInOnce` resumes
  a browser session, and `setupValue` returns what a spec's setup built (projects, CLI results) instead of building it
  again, which would repeat its publishes and hit the product's rate limit. Each validates the cached id against the
  API, so a cache left by an earlier run never leaks into a fresh database. Per-worker resources (the CLI home and its
  device login) stay in `beforeAll`. Keep a known gap out of a
  `serial` group, where its failure would skip the steps after it (US-DEV-03 is therefore not serial).
- Select with `--story`, `--priority` or `--issue` on `pnpm --dir web run stories`; the suite's `select`
  maps them onto Playwright's `--grep`.

## Catalogue

Most stories are `draft`: the journey, the criteria and the result of a hands-on pass are written down,
with `known-gap` criteria pointing at the open issue for each broken or missing behaviour. `draft` stories
do not run. `pnpm --dir web run stories:check` validates the whole catalogue (`assero check`), and
`pnpm --dir web run stories` runs the active ones.

## Adding a story

1. Pick the next free `US-<AREA>-NN` (IDs are never reused) and write the `.md` (see Story file).
2. For `active`, add the same-stem spec with one `criterion` per `auto` and `known-gap` criterion.
3. Give the story its own persona and CLI home (see Spec); declare known-gap criteria last and keep them
   out of serial groups (see Serial and independent criteria, Known gaps).
4. `pnpm --dir web exec vitest run --project unit e2e/stories`, then `pnpm --dir web run stories:check`.
5. Start PostgreSQL and run it: `pnpm --dir web run stories --story US-<AREA>-NN`.
