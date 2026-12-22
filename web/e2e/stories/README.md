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
pnpm --dir web build                                  # the SPA the server embeds
HIKYO_STORIES_POSTGRES_CONTAINER=hikyo-ci-postgres \
  pnpm --dir web run stories                          # all active stories; extra arguments go to Playwright
pnpm --dir web run stories:check                      # the catalogue check: format, and every runnable key in exactly one spec
pnpm --dir web run stories:check-issues               # every known gap's issue is still open (needs gh and a network)
docker container rm --force hikyo-ci-postgres         # when done
```

- `HIKYO_STORIES_POSTGRES_DSN` selects another PostgreSQL. It defaults to the DSN
  `start-ci-postgres.sh` provides and the run fails fast, naming that script, when
  nothing answers there.
- `HIKYO_STORIES_POSTGRES_CONTAINER` names the Docker container that runs that PostgreSQL (`hikyo-ci-postgres` for
  `start-ci-postgres.sh`). Restore criteria (US-OPS-04) create empty scratch databases beside the suite's one with the
  container's own `psql` (`docker exec`, as the DSN's role, which must be allowed to create databases) and drop them
  afterwards. Unset, those criteria are `assumption-unmet`; set but failing (`docker exec` or `psql` errors), they are
  `blocked`.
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
- `stories` is plain Playwright with `e2e/stories.config.ts`. Its global setup builds the server
  binary with Go (unless `HIKYO_E2E_BINARY` names a prebuilt `-tags ui` binary) and starts it, so the
  full suite needs Go, the built SPA, the Playwright browser and an empty PostgreSQL, as listed above.
  The `stories` CI job lands separately through `main` (#1872).
- `stories:check` is the vitest file `catalogue.test.ts`, which also runs in `pnpm --dir web test`, so
  fast-feedback CI covers it. It needs neither Go, a browser, an instance nor a network: it lists the
  specs with `playwright test --list`, which loads them without the global setup.
- `stories:check-issues` asks GitHub (through `gh`) for the state of every known gap's issue and fails
  when one is not open. It needs `gh` and a network, so no automatic check runs it: run it before
  closing a gap issue, and in review.

## Container and install lane

Install, Compose and production-boot criteria (US-EVAL-02, US-EVAL-04, US-OPS-01) need Docker, and some need a
signed release image. They are opt-in, so the default run is unchanged:

```sh
HIKYO_STORIES_CONTAINERS=1 \
HIKYO_STORIES_RELEASE_IMAGE=ghcr.io/hikyo-org/hikyo:nightly \
  pnpm --dir web run stories --grep 'US-EVAL-04/'
```

- Without `HIKYO_STORIES_CONTAINERS=1` these criteria are skipped as `assumption-unmet`; with it but no usable
  Docker they are `blocked`, which fails the run. Neither counts as passed.
- `HIKYO_STORIES_RELEASE_IMAGE` names a signed release image (a tag or digest). A source build cannot stand in:
  production boot refuses it by design (`binary has no bounded release compatibility declaration`, `no bounded
  production trust stamp`), and `server --dev` listens on loopback only. Without it, the production-boot criteria are
  `assumption-unmet`. Each such criterion boots `install/compose/server-unattended.yaml` from empty directories, and a
  first boot downloads the image's release bundle from GitHub (about 190 MB).
- With the lane on, global setup probes Docker once and builds a non-UI binary (`go build ./cmd/hikyo`). PostgreSQL 17
  comes from `postgres:17-alpine`.
- Host ports come from a block of 20 starting at `HIKYO_STORIES_CONTAINER_PORT_BASE`. `stories.config.ts` picks a free block per run; set the variable to pin one (the fallback without the config is 48971). The servers
  US-OPS-01 and US-OPS-04 start on the host for themselves use the same block, with or without the lane.
- Every container and network carries `owner=user-stories-lane` and `hikyo-stories-run=<run id>`; each spec removes
  its own, and global teardown removes whatever is left with this run's label. Nothing else is pruned.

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
| `known-gap` | Broken today; the test is expected to fail | `issue` (an open issue number) |
| `todo` | Not yet written, or an enhancement awaiting an owner decision | draft stories only |

`surfaces` lists where the user meets the product: `web`, `cli`, `api`, `mcp`, `operator`
(Kubernetes operator and chart), `compose`, `install` (release, installer, host) and `desktop`. The runner
drives only `web`, `cli` and `api`, so an executable spec asserts those parts of a story; the other surfaces
are documented journeys that a person or another suite covers.

A `draft` story is not run and has no spec. Promote it to `active` in the PR that adds
its spec; `todo` is then no longer allowed.

The Zod schema in `catalogue.ts` is the definition of this format: unknown fields and modes are
rejected, criterion ids are unique per story, and the file name starts with the story id.

## Spec

```ts
criterion('US-DEV-05/AC1', async ({ page }) => { /* ... */ });
```

`criterion` takes the full key and creates one test titled with that key. Import `criterion`, `test` and `expect` from `./story.ts`, not
from `@playwright/test`: its `test` adds the `story` and `setupOnce` fixtures. `criterion` throws when the
spec loads if the key is not in the catalogue or is not runnable (`manual`, `todo`, or in a draft story),
and the catalogue check fails on a runnable key that no spec, or more than one test, registers. A criterion
body can use `page`, `context`, `browser`, `story` and `setupOnce`; the wrapper sets all of them up, so
every criterion gets a page.

- `story.assume(cond, reason)` skips the criterion as `assumption-unmet` when the environment lacks a
  prerequisite that is not a defect (an opt-in lane that is off).
- `story.blocked(reason)` fails it as `blocked`: the environment should support the check but cannot.
- `criterion(key, { critical: true }, body)`: when this criterion fails or times out, in its body or
  its hooks (a failure, `blocked` or `gap-fixed`; an open gap, a skip or `assumption-unmet` does not
  count), the later criteria of its spec are skipped as `not-reached` (a marker file under the run's
  output directory, written by a fixture with its own timeout, so a restarted worker still sees it).

- Do not touch the instance at module scope: specs are loaded without the global setup, so the
  seed does not exist yet. Read it in `beforeAll`.
- Make each story its own persona and CLI home: `enrolledAccount(browser, label, 'org',
  false, { org: seed.org, storageState: STORIES_STORAGE_STATE })` and `newCliHome()`. Do not share
  accounts between stories. Remove the home and call `stopDeviceLogins()` in `afterAll`.
- `cli.ts` runs verbs without a terminal (`hikyo`) and runs `hikyo login` on a
  pseudo-terminal, which it requires by design (`startDeviceLogin`, using `script`).
  Secrets never go in argv: pass credentials with `--token-file`.

## Serial and independent criteria

Criteria are independent tests by default. Select with Playwright's own arguments: one story with
`pnpm --dir web run stories --grep 'US-DEV-05/'`, one criterion with `--grep 'US-DEV-05/AC3'`, or one
spec file by name. A spec
may use `test.describe.configure({ mode: 'serial' })` only when its criteria are steps of one
journey, each needing the previous step's state (sign in, then whoami, then logout). In a serial
spec a failed step makes the later ones skip, and a skip is not a verdict on those criteria: fix
the first failure and rerun. A `known-gap` criterion stays independent of that chain: do its setup in
`beforeAll` rather than in a serial step, so a failure upstream cannot masquerade as the expected one.

## Known gaps

`criterion` decides a `known-gap` criterion from how its body ends:

- The body throws an error with `known gap #<issue>` (this criterion's issue) in its message: the test
  passes with a `gap-open` annotation and is reported `gap-open`.
- The body completes: the test fails with `gap-fixed: known gap #N now passes; flip ... to auto and
  close #N`. That is the cue to change the criterion to `auto` and close the issue in the same PR.
- The body throws anything else, or times out: an ordinary failure, reported `failed`. Errors from
  hooks (`afterEach`, `afterAll`) and fixtures are outside the body, so they fail the test and are
  never taken for the gap.

An open gap is a passing test, so it does not restart the worker or re-run `beforeAll`. The body must
still only be able to fail for the reason the issue names:

1. Do all setup outside the criterion body: `beforeAll`, helpers, or earlier criteria.
2. Make the gap the last and only assertion in the body, with a short timeout, and put
   `known gap #<issue>` at the start of its message, for example
   `await expect(row, 'known gap #1234: the row is missing').toBeVisible({ timeout: 2_000 })`.

Anything that breaks in setup would otherwise count as the expected failure.

## Runner and verdicts

The runner is in this directory: `catalogue.ts` reads and validates the stories, `story.ts` binds
criteria to Playwright tests, and `reporter.ts` prints, after Playwright's `list` output, one verdict
line per criterion and a summary line:

| Verdict | Meaning |
| --- | --- |
| `passed` | An `auto` criterion passed. |
| `gap-open` | A `known-gap` criterion's body threw its `known gap #<issue>` error; the test passed (the issue is shown). |
| `gap-fixed` | A `known-gap` criterion's body completed: flip it to `auto` and close the issue. Fails the run. |
| `failed` | Any other failure. Fails the run. |
| `assumption-unmet` | `story.assume` skipped it (the reason is shown). |
| `blocked` | `story.blocked` failed it (the reason is shown). Fails the run. |
| `not-reached` | It was skipped: after a failed `critical` criterion, after a failed step of a `serial` spec, or because the run stopped. |

The exit status is Playwright's. Playwright's own output, traces and the setup cache are written to
`web/test-results/stories/`, which Playwright empties at the start of every run. UI mode and the
VS Code extension keep that directory between runs, so a stale `not-reached` marker or setup cache can
survive there: delete `web/test-results/stories` to reset.

- A failed test makes Playwright restart its worker, which runs `beforeAll` again. Make setup
  run once per run: destructure the worker-scoped `setupOnce` fixture in `beforeAll`. It caches ids only,
  in `web/test-results/stories/setup-cache.json` (0600). `tenant.ts`
  wraps it: `storyAccount` resumes a persona, `signInOnce` resumes a browser session, and `setupValue`
  returns what a spec's setup built (projects, CLI results) instead of building it again, which would
  repeat its publishes and hit the product's rate limit. Each validates the cached id against the API,
  so a cache from another database is never trusted. Per-worker resources (the CLI home and its device
  login) stay in `beforeAll`. Declare `known-gap` criteria after the `auto` ones in each spec
  (Playwright runs in declaration order), and keep a known gap out of a `serial` group, where an
  unexpected failure would skip the steps after it (US-DEV-03 is therefore not serial).

## Catalogue

Most stories are `draft`: the journey, the criteria and the result of a hands-on pass are written down,
with `known-gap` criteria pointing at the open issue for each broken or missing behaviour. `draft` stories
do not run. `pnpm --dir web run stories:check` validates the whole catalogue, and
`pnpm --dir web run stories` runs the active ones.

## Adding a story

1. Pick the next free `US-<AREA>-NN` (IDs are never reused) and write the `.md` (see Story file).
2. For `active`, add the same-stem spec with one `criterion` per `auto` and `known-gap` criterion.
3. Give the story its own persona and CLI home (see Spec); declare known-gap criteria last and keep them
   out of serial groups (see Serial and independent criteria, Known gaps).
4. `pnpm --dir web exec vitest run --project unit e2e/stories` (includes the catalogue check).
5. Start PostgreSQL and run it: `pnpm --dir web run stories --grep 'US-<AREA>-NN/'`.
