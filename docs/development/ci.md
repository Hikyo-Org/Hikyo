# CI guide

Feature PRs target **dev** and receive automatic **ci-feedback**. Required
**ci-dev-required** admission verifies the exact head's three feedback lanes,
signatures/DCO, author vouch (every PR, not only fork PRs) and trusted workflow authority. Dev has no full merge
queue. Each merged dev SHA requests **ci-dev** integration validation, full unless
[only docs changed](#docs-only-dev-pushes): one active run finishes, with only the
newest pending run retained.

Frozen release candidates target **main** and enter its mandatory single-entry
queue. **ci-queue-required** admits the exact PR head and then requires complete
current-base merge-group proof. Branches under `release/` select all 16
domains, except a nightly [promotion with a proven tree](#promotions-with-a-proven-tree). A
[CI-only pull request](#merge-groups-that-race-only-affected-packages) races fewer packages. Dev movement never cancels a fixed candidate's validation.

Stable consumers and signed nightlies can reuse authenticated complete proof for
the identical landed commit. Nightlies are built and signed from main as before.
**nightly-promote** lands the last complete green dev commit on main through the
queue first, so every main commit has queue proof. See the [branching guide](branching.md)
for activation, promotion and operator commands.

## Choose a task

| What you need | Actions workflow | What it does |
| --- | --- | --- |
| Check each pushed commit | `ci-feedback` | Selected formatting, compilation, lint, package tests, workflow and docs checks on the exact PR head. Four-minute runner deadline includes setup; queue time is separate. It has no author or label condition: for a fork, GitHub's fork-run approval decides whether the run starts, and gate-dev and gate-queue recheck the vouch live from main. They treat a run in which every job was skipped as no evidence, so admission stays pending and never falls back to an older success. A Go, `go.mod`/`go.sum`, or `internal/store/` change also runs the source-only static invariants (`scripts/ci/static-invariants.sh`) on the `tooling` runner, in parallel with the application lane: `internal/boundary` and the numbered `internal/isolation` invariants (`TestInvariant` and a number, including the invariant 12 cache registry) with `TestCacheDeclarationFindings` and `TestPackageScopeNames`; unnumbered ones such as `TestInvariantAuditCompleteness` stay in the full runs. They need no database. A failing check does not stop the later checks of its lane, and a package that does not compile does not stop the other static suites: the log names each one that failed or did not run. The same step runs `TestVetDriverChangedPackages`, the driver-handle and fence analyzers over only the packages the push changed in the default build context (more than 25 changed packages skips it with a notice). The whole-module `TestVetDriverRepo` across all four contexts, the CI policy suite and the isolation shards stay in the advisory and full runs: that vet pass does not fit the runner deadline. The test binaries are built from the compact feedback cache. The `tooling` entry of the dev family seeded by `cache-seed-feedback-backend` holds their compiled dependencies, so the build restores them instead of compiling cold; without a current dev seed the build compiles cold (about 115 s) and the tooling job can approach its deadline. A base retarget runs the same lanes through `ci-feedback-retarget.yml`, whose runs are also named `ci-feedback`. The supply-chain fixtures job is the one dated exception below. A change to `api/openapi.yaml` or anything under `clients/ts/` also regenerates the TypeScript client on the `frontend` runner (`scripts/ci/check-client-generated.sh`) and fails when `clients/ts/src/generated` differs, so a stale client is reported before the slower `client` job in `ci.yml`; typecheck, the round-trip tests and the skew check stay there. A PR whose merge changes a `go.mod` line of sqlc, its parser modules, oapi-codegen, `kin-openapi`, `jinzhu/inflection` or `golang.org/x/tools` also regenerates the sqlc and OpenAPI code in the `go` lane, after fast feedback and outside its deadline (8 minutes), and fails on stale output. It selects on the merge but generates on the PR head, so a query added to the base after the PR branched is not regenerated; a change to `sqlc.yaml`, queries or the OpenAPI document alone does not select it. |
| Rerun feedback after a base retarget | `ci-feedback` (file `ci-feedback-retarget.yml`) | Starts on `edited` only, never on opened, synchronize or reopened, so its suites are never the oldest on a head. The job runs for a genuine base retarget and is skipped for every title or body edit, and each skipped run still starts a `requested` callback in `gate-queue` and `gate-dev` (priced in the hourly model; the `completed` callback of a skipped run is dropped by both). Label events start no feedback run: the gates recheck the vouch live, and `gate-dev-unvouched` (next rows) reassesses a dev PR at once when its label is removed. Adding the label to a same-repository PR whose author is not in `VOUCHED.td` takes effect at the next gate pass (`gate-queue` every 15 minutes, `gate-dev` hourly), or at once with `gh workflow run ci-queue-gate.yml -f pr_number=N` for a main PR or `gh workflow run ci-dev-gate.yml -f pr_number=N` for a dev PR. It calls `ci-feedback.yml`. It shares the name `ci-feedback` because the gates select callbacks by name; they tell the two files apart by path. |
| Route the advisory checks by changed path | `ci-advisory` | `opened`, `synchronize` and `reopened`, with no author condition. One `route` job (about 10 s) checks out main's `scripts/ci`, reads the PR's changed-file list through `scripts/ci/advisory.py` against `scripts/ci/advisory-paths.json`, and outputs the lanes to call; a missing or incomplete list runs them all. Each advisory suite is a `workflow_call` of the router, so none is a required context. The rules are a trusted copy from main: a PR cannot narrow its own advisories. |
| Merge routine dependency bumps | `ci-routine-bot` | After a successful `gate-dev` run on main, only with `CI_ROUTINE_BOTS=true`, in the `nightly-release` environment. Merges one Dependabot Go minor-or-patch head whose `ci-dev-required` is green, whose commit is authored by the bot and committed by `web-flow` with a valid GitHub signature, and whose `go.mod`/`go.sum` diff bumps only same-major versions of non-sensitive modules; `go.sum` lines may name only modules the `go.mod` diff bumped. It refuses a PR with a `hold` label or a reviewer whose latest decisive review requests changes, and rechecks both just before the merge. Candidate detection runs in a job without the environment and with read-only `actions` and `pull-requests`; only the merge job enters `nightly-release`, builds main's publisher (bounded by a step timeout) and mints the App token, so the token exists only once a candidate does. A `gate-dev` success that finds no candidate, or whose merge job fails, is not retried: rerun that `gate-dev` run. |
| Reassess a dev PR after its vouch is removed | `gate-dev-unvouched` (file `ci-dev-unvouched.yml`) | `pull_request_target` `unlabeled` on a PR that targets dev, only for the label `vouched`. Holds `actions: write` and nothing else, checks nothing out and dispatches `ci-dev-gate.yml` for that PR number through its existing `pr_number` input, from the default branch, with one `POST` to the dispatches endpoint (1 request), so `ci-dev-required` is evaluated against the live vouch without waiting for the next sweep. A main PR has no such dispatch: `gate-queue` reassesses it on its next event, or by hand with `gh workflow run ci-queue-gate.yml -f pr_number=<n>`. Priced in the hourly model. A `pull_request_target` run reads this file from the PR's base branch, so dev needs it through a backmerge. If a run is missed, the hourly :19 `gate-dev` sweep reassesses the PR, or `gh workflow run ci-dev-gate.yml -f pr_number=<n>` does at once. |
| Refresh the bounded feedback compiler caches | `cache-seed-feedback-backend` | A push to main that changes `go.mod`, `go.sum` or `scripts/ci/go-tool-modules.txt` also dispatches it (`cache-seed-feedback-modules`, `actions: write` only, no checkout), so a toolchain or module bump does not leave fast feedback cold until the daily run. Compiles the feedback lanes' Go exports without DWARF into fresh dedicated directories, checks each entry's size and file count against the existing bound, and publishes version-2 entries: three per family, each under the existing 1,610,612,736 byte and 12,000 file bound: `application` (`internal/app`) and `cli` (`internal/cli`), both restored by the go lane, and `tooling` (`scripts/ci`, `internal/boundary`, `internal/isolation`, `internal/lint` and the pinned `actionlint`), restored by the tooling lane. The whole graph is about 1.6 GB, so no single entry can hold it. Two trust families, named in every key: `main` (daily or manual, from main; the key ends in `<commit>-<UTC day>` so a day on which main did not move still saves, which keeps the seed recently accessed) is read only by feedback runs on PRs that do not target dev; `dev` (a push to dev, at most one seed per UTC day, or a manual run on dev) is read only by runs on PRs that target dev. The reader picks its family from the PR's base branch and its entry from the lane's Go scope, and neither restore prefix matches the other family. Seeds publish only from those two refs, from the immutable pushed commit with a read-only token; pull requests, including their edited workflows' own runs, never publish. What separates the families is GitHub's ref scoping: a PR reads entries saved on its base branch and on the default branch, nothing else, and only trusted refs can write. The family string in the key and prefix keeps the prefixes honest and covers prefix fallbacks, but it is not the boundary: GitHub's `==` on strings ignores case, so a base branch named `DEV` takes the `dev` family string, finds no dev-saved entries in its own ref scope, and builds cold. Go does not re-hash a restored object: it looks up an action ID and checks that the output exists with the right size (only `GODEBUG=gocacheverify=1` re-hashes), so the guarantee is that only trusted refs can write, not content verification. After a successful seed a separate `prune` job (`actions: write` only, no checkout, no repository code, same trusted guard) deletes the superseded entries of the same ref, family and entry by exact key prefix and cache id, keeping the entry just saved and the newest one, and treating a 404 as done; the compiling job keeps a read-only token. Steady-state footprint (compressed): the 2026-11-25 measurement is two main `go-feedback-v2` entries of 306 MB each (a 0.20 ratio on the roughly 1.54 GB they hold); applied to the measured raw sizes this is an estimated 0.69 GB for the main family and 0.76 GB for the dev family, about 1.45 GB for both, replacing the old 0.3 to 0.6 GB single entry. Within one runner image (ABI) each family holds one set once its prune has run; a set exists twice only between a save and its prune. After a runner image change that no longer holds: the seed prune's prefix contains the ABI, so it never sees the old image's set (about 0.7 GB per family), and the hourly prune does not list `go-feedback-v2`. The old set stays until a headroom run needs room (it is then the first thing deleted, as an older feedback entry), until GitHub evicts it by least recent access, or until it expires; the 1.45 GB estimate below does not count it. Repository usage was measured at 10.59 GB over 37 entries, already above the 10 GB budget before this change; the repository's limit setting is not readable with the workflow token (HTTP 402), so 10 GB is the documented default, not a measurement. The two old unfamilied `go-feedback-v2-<os>-<arch>-<abi>-<hash>-<sha>` entries (612 MB) match neither family's prune prefix and expire or are evicted on their own; deleting them after the first main seed frees that space. Until the backmerge, dev's old reader prefix also matches the new main-family entries (it names no family), so dev PRs restore a main entry; after it, dev PRs build cold until the first dev push seeds. The go lane restores two entries (`application` and `cli`, about 2.4 GB and 18,500 files expanded): read their hosted restore times from the first warm run (`gh run view <run> --json jobs`, the two restore steps) and the tooling lane's from its own, instead of the 4 to 5 s of the old single 321 MB entry. The seed workflow runs from the pushed ref, so a change to it reaches dev through a backmerge before dev pushes seed. Dispatch it manually (`--ref main`, `--ref dev`) after the workflow changes or a `go.mod`/`go.sum` change lands. |
| Refresh the shared race compiler cache | `cache-seed-race` | Daily or manual, trusted main only. Compiles every race-instrumented package and test dependency without running tests, then publishes the single cache that all merge-group race shards and the reliability race suite restore. It is also the daily second writer of `go-mod-v2` (restore, `scripts/ci/populate-go-module-cache.sh` on a miss, save from trusted main only; `ci.yml` runs the same script, so the two writers save the same contents), so an evicted module cache refills within a day instead of at the next Sunday `ci-main` run. Run it manually after a `go.mod`/`go.sum` change lands. |
| Refresh the lint driver compiler cache | `cache-seed-lint` | Daily or manual, trusted main only. Prepares the lint matrix compiler cache and runs the `internal/lint` tests in a fresh cache, then publishes one entry per ISO week that `test_core_serial` and `ci-advisory-invariants` restore by prefix. Its key follows `go.mod`, `go.sum`, the tool modules, the runner toolchain and the week, so a seed is at most a week stale. Expect up to two seeds during a weekly rotation, plus one per module change; superseded seeds go idle and age out after seven days. Run it manually after a dependency or toolchain change on main. |
| Refresh the pinned tool downloads | `cache-seed-tools` | Daily or manual, trusted main only. Downloads each checksum-pinned release file (ShellCheck, kind, Cosign, Node, Helm, the Calico manifest) with bounded backoff and publishes one entry per `scripts/ci/pinned-tools/<name>.pin`. `lint`, `supply-chain-checks`, `k8s-e2e`, reliability and `ci-feedback` restore it so a GitHub release outage does not fail them. Dispatch it manually after a pin file changes. |
| Prune the repository cache | `cache-prune` | Hourly, manual, or minutes after a cache writer finished on main (CodeQL, `ci-main`, the tool seed; the race and lint seeds call it themselves right after their save), trusted main only, `actions: write` and nothing else, no checkout. Deletes the superseded entries of the regenerable cache families, idle pull-request entries, and pull-request copies of an entry main holds, so the 10 GB repository limit does not evict live entries; see Repository cache budget below. When no `go-race-v2` entry is left on main, no race or lint seed run is queued or running, and the last race seed attempt did not fail within six hours, it also dispatches `cache-seed-race` on main (see "Race seed eviction" below). |
| Refresh the dev feedback seed | `cache-refresh-dev-seed` | Daily (cron 03:44 UTC, which in practice runs hours later, see the budget section) or manual, trusted main only, `actions: write` and nothing else, no checkout: runs `gh workflow run ci-feedback-backend-cache.yml --ref dev`. Schedules run on the default branch only, so dev has no cron; without this the dev seed is last used on the Friday before a quiet weekend and is the first entry the Monday lint driver rollover evicts. The dispatched run is a dev run in every respect (it checks out dev, the key carries the dev family and the UTC day, only the dev ref can save it), so the trust families stay apart. A run takes about 3.6 minutes when it compiles (measured on the main seed) and 0.2 when the day already has a seed. |
| Run repository invariants before queueing | `ci-advisory-invariants` | Advisory, per PR push touching Go code, the golangci-lint config, workflows, Git hooks, scripts, release policy, or the store, lint fixture and web e2e inputs those suites read. Two jobs on the exact PR head: `internal/boundary` with `scripts/ci`, and `internal/lint` with its cache preparation. They share no work beyond setup, so a pull request waits for the longer one (lint) and not for their sum, at the cost of a second job slot. Not a required context; the queue still runs everything. Slower than the 2 to 3 minute feedback path, so it stays advisory; `ci-feedback` catches its boundary and registry failures, and the driver-handle and fence findings in changed packages, earlier. |
| Cross-check new Go module pins | `ci-advisory-module-origins` | PRs that change any `go.mod` or `go.sum`. Fetches each new or changed module version from its VCS origin and compares hashes. Not a required context; the merge queue repeats the check as a blocking step. See [build input cross-checks](#build-input-cross-checks). |
| Run the Storybook suite before merge | `ci-advisory-storybook` | Advisory, per PR push touching `web/`, `clients/ts/`, `.nvmrc`, the root `package.json`, `docs/site/scripts/test-csp.mjs`, `scripts/ci/storybook-suite.sh` or the workflow's setup helpers (`install-corepack.sh`, `export-pnpm-cache.sh`). Runs the same commands as the `storybook` job in `ci.yml` (story tests in both palettes, production build, theme and docs checks, static demo) on the exact PR head in the Playwright container. The pre-push hook runs the same script locally. Not a required context; `ci-dev` and the queue still run the job. |
| Run the supply-chain fixtures before merge | `ci-feedback` jobs `select supply-chain fixtures` and `supply-chain fixtures` | Required on dev through `ci-dev-required`. The selection job runs the base commit's copy of `scripts/ci/select-supply-chain-fixtures.sh` against the base commit's `scripts/ci/supply-chain-fixture-inputs.txt` and the PR's diff: a listed path (an entry ending in `/` selects its tree) or a change to the steps of the `ci.yml` `supply-chain-checks` job selects the fixtures. The PR cannot rewrite the rule that judges it, and the selection does not use the path classifier. A PR whose base is neither dev nor main, such as an upper layer of a stack, always runs the fixtures: the gate judges it over `dev...head`, and its own diff leaves out what the lower layers changed. Only when the base's `ci-feedback.yml` has no selection job yet (the PR that introduces it) does the step skip the selector and run the fixtures; a base with the job but no selector fails the step. That bootstrap branch goes once main and dev both carry the selector. The fixtures run as four lanes, `replay (chart)`, `replay (trust)`, `replay (policy)` and `replay (release)`, behind the aggregator `supply-chain fixtures`, which fails unless every lane succeeded. Each lane builds `scripts/ci/run-job-steps` from the immutable `feedback-tools` checkout into `$RUNNER_TEMP` before that checkout is removed, and replays the `run:` steps of that `ci.yml` job for its lane against the PR head (honouring step timeouts, skipping the cache-preparation steps and any step gated exactly on `github.event_name == 'merge_group'`, which GitHub skips in a pull request run too), so a fixture added to the job runs here too. Each lane restores the Go module cache like the feedback lanes, the `go-test-v2` test build cache that `ci.yml` seeds (restore only, never a writer; a miss only lengthens the compile) and the seeded Cosign and Helm entries read-only (the replayed job fetches both; `fetch-pinned-tool.sh` still verifies the checksum and downloads on a miss), the lanes run in parallel with them and each keeps its own 20-minute timeout. The gate (`scripts/ci/pr-gate`) does not trust the selection job, which executes the PR's own merge commit: it requires both jobs by name, exactly once each, and when the fixtures job was skipped it recomputes the selection from the base list and the PR's changed files (plus the list, the selector, `ci-feedback.yml` and the `ci.yml` job steps) and refuses admission if the fixtures were required. The feedback lanes keep their existing baseline: they run the merge commit's own tooling. Two contract tests guard the inputs independently: `TestSupplyChainInputListCoversEveryInput` (`supply_chain_guards_test.go`) requires the list to cover every input derived from the job, including the data files its scripts read, and `TestSupplyChainFixtureInputsSelectTheJob` (`supply_chain_inputs_test.go`) requires the classifier to select the job for each of them (merge queue and `ci-dev`). Exception to the four-minute feedback deadline (2026-11-26, #1587, which changed `.githooks/pre-push`, passed PR CI and then broke `check-commit-signatures_test.sh` on dev): a PR that selects the fixtures waits for this job, whose duration is pending measurement from the first hosted run of `ci-feedback`. Over the 60 days to 2026-11-26, the exact inputs select 45% of first-parent merges to dev (171 of 382) and 58% of those to main (130 of 226); that was measured on the 217-entry list of that day, before script-directory and `__file__` references were resolved. Re-measured on 2026-12-09 with the one window defined in "Supply-chain fixture inputs" (dev 435 commits, main 257): the 335-entry list of the previous commit selected 50% of first-parent dev commits (219 of 435) and 62% of first-parent main commits (160 of 257), the 253-entry list after #1744 selected 42% (184 of 435) and 53% (137 of 257), the 248-entry list after #1608 selected 34% (150 of 435) and 48% (124 of 257), the 235-entry list that derives every workflow the selected Go tests read selected 36% (157 of 435) and 53% (137 of 257), the 240-entry list that also derives directory, embed and `testdata` reads and the corepack reads selected 44% (192 of 435) and 59% (152 of 257), and the current 227-entry list selects 44.1% of first-parent dev commits (192 of 435) and 59.1% of first-parent main commits (152 of 257). See "Supply-chain fixture inputs" for the per-fixture figures. The owner accepted the 45% and 58% figures only; the later figures are first-parent commit rates, measurements and not acceptances, and the latest main figure is above the accepted one. A merge-group change that touches only a supply-chain-data path such as `docs/operations/security-maintenance.md` also selects `supply-chain-checks`, so it takes full validation instead of the docs fast path. A Go package that the job runs through `go test` (`scripts/ci`, `scripts/ci/pr-gate`, `scripts/release` and the others in `supplyChainGoPackages`) is no longer scanned wholesale (#1744): the scripts under it are inputs only when a test that the job's `-run` filter selects can run them, or when a fixture reads them as data (`verify-docs.sh`, which `check-cache-policy_test.sh` greps without running it). `supply_chain_goexec_test.go` reads the package's Go sources, follows the selected tests (plus `TestMain`, `init`, `Example*` and call-bearing package initializers) through the package-level names they mention, and takes every tracked script that a string literal in that closure names. An `exec.Command` whose program is built at run time, or a shell or Python call that names no tracked script, hides what it runs, so it must be declared in `supplyChainGoExecs` with the scripts it can run; `TestSupplyChainGoExecsAreDeclared` fails on an undeclared site, a stale declaration, a `go test` line the package set does not match, and a repository package imported by those packages that names a script. A data file is an input too when a selected node reads it: a path-shaped literal inside the arguments of a read primitive (`os`, `filepath`, `fs`, `ioutil`, `template.ParseFiles`) or of a package-level function or method that reads, at any depth of helpers, names a tracked file, a glob (a `Sprintf` format reads as one) or a directory (a whole-path argument such as `WalkDir("../../web/e2e/flows")` selects every file under it; a directory joined to a variable selects the files that the node's other literals name under it). Every file a `//go:embed` pattern matches in any file of a package the job runs, and the package's own `testdata/` directory, are inputs whatever `-run` selects, because an embed breaks the build of every test and `"testdata/" + name` is built at run time. A path literal in such an argument that names nothing tracked must be declared in `supplyChainGoUnresolved` with a reason, so a new unresolved read fails instead of passing silently. A file embedded by a package the job compiles but does not test (`api/openapi.yaml`, the store migrations) is not an input: it is treated like that package's Go source, and `supply_chain_embeds_test.go` fails unless the classifier sends it to the test job (owner decision 2026-12-10). Not covered: a path that reaches a reader through a local variable of a node that reads nothing itself, and an absolute path. `TestPullRequestTargetCannotReachValidationGraph` globs every `.github/workflows/*.yml`, so every workflow is an input and the list holds the `.github/workflows/` directory entry; `ci-dev-gate.yml` and `ci-feedback-retarget.yml` were missing before. A node that only names a path (planner samples such as `docs/adr/*.md`, API paths) adds nothing. Beyond the scripts, `exec.Cmd` literals, `var c exec.Cmd`, `new(exec.Cmd)`, a `.Path` or `.Args` assignment next to an exec call, `os.StartProcess` and `syscall.Exec` are opaque sites (an aliased `os`, `syscall`, `path/filepath` or `os/exec` import is refused), `go` is trusted only with a literal `list`, `env`, `build`, `mod`, `version` or `vet`, and Fuzz targets are selected like tests. As a result `scripts/ci/check-oss-policy_test.sh`, which a Go test only stubs, and the docs files it copies (`docs/adr/oss-mechanics.md`, `docs/adr/system-architecture.md`, `docs/site/public/.well-known/security.txt`, `docs/site/src/content/docs/docs/installation.mdx` and `meta.json`, plus `README.md`, `GOVERNANCE.md`, `SECURITY.md`, `SUPPORT.md` and `TRADEMARK.md`) are no longer inputs, and a docs-only edit to them no longer runs the fixtures. `LICENSE` stays an input through `prepare-image-root.sh`, and the classifier guard accepts the docs plan for it. For a directory input the classifier guard also probes the code files the job consumes under it (`test_render_gitops.py` under `scripts/deploy`, for instance), not only `dir/probe` (#1735), and one data file it reads there (`supplyChainConsumedData`, for instance `chart/hikyo/templates/networkpolicy.yaml`). Earlier measurements: the first list of code files alone selected 21% and 34%, the changed-path class trigger 62% and 74%. Unselected PRs pay only the short selection job. |
| Lint new Go code | `ci-advisory-golangci` | Advisory, per PR push touching Go files, `go.mod`, `go.sum`, `.golangci.yml`, `.golangci-strict.yml`, `scripts/ci/golangci-lint-new.sh`, its version pin or `scripts/ci/run-go-tool.sh`. Runs golangci-lint (version in `scripts/ci/golangci-lint-version`, rules in `.golangci.yml`: errcheck, errorlint, noctx, staticcheck `SA*` except `SA4006`/`SA4009`, `QF1001`/`QF1003`, gosec G115/G204/G306 outside tests) and reports only issues on lines changed since the merge base, so the existing baseline of those rules is not enforced. A second strict pass runs wastedassign, unused and staticcheck `SA4006`/`SA4009` (`.golangci-strict.yml`) on every whole changed package (a moved file counts for both packages), because those rules hold at zero across the repo. Run it locally with `scripts/ci/golangci-lint-new.sh <base>`; the pre-push hook runs it too (`HIKYO_PREPUSH_GOLANGCI=skip` opts out). Lints only the default build (not other-OS files or `ui`, `k8se2e`, `floor*` tags); type errors are always reported in full. Restores caches only, saves none. Not a required context and in no required job or fast-feedback lane. |
| Lint the desktop module | `ci-advisory-golangci-desktop` | Advisory, per PR push touching `desktop/`, `.golangci.yml`, `.golangci-strict.yml`, `scripts/ci/golangci-lint-version`, `scripts/ci/run-go-tool.sh` or the workflow itself. Pinned `golangci-lint` over the whole nested module on macOS; a Linux pre-job skips the macOS job where `desktop/go.mod` does not exist. The strict pass runs only where `.golangci-strict.yml` exists. |
| Validate integrated development | `ci-dev` | Read-only graph for the merged dev SHA without the race detector (its plan has `race: false`, and `ci-required` accepts a skipped `race_shard` only for dev pushes, docs-only merge groups and CI-only ones that affect no Go package); finishes one active run and coalesces pending work. A full run first [waits for main's queue](#dev-runs-wait-for-mains-queue). [Docs-only pushes](#docs-only-dev-pushes) run only the docs checks. Source proof for dev does not expect the 19 race shards; `ci-main` and the queue still demand them, except for a [CI-only PR](#merge-groups-that-race-only-affected-packages). |
| Run the race detector on the dev tip | `ci-dev-race` | Daily on the dev tip (cron 19:30 UTC, which can fire hours late: it is not ordered against the nightly promotion, and the promotion's own queue run, always with race, protects main independently). Main's schedule runs `dispatch-dev` (`actions: write`, no checkout), which dispatches the workflow on dev, and then `report-dispatch` (`issues: write`, checkout of the default branch). The dispatched run refuses unless it started on `refs/heads/dev`, then calls `ci.yml` with `race_only: true` and `development: true`: the plan has only `race` set, `race_shard` takes the dev cap of 7, `ci-required` accepts exactly that plan, and the run is never source proof (it is not the `ci-dev` producer) and publishes no required context. Since dev source proof has no race, a race regression on dev holds promotion until it is fixed or reverted: the nightly promoter fails on each run and the dev race issue names the commit (see [branching](branching.md)). Runs on dev, so dev code stays in dev's cache scope. A run started with the workflow token triggers no `workflow_run` reporter here, so the workflow reports itself: its `report` job (`issues: write`, run only after the guard passed) opens or updates "Dev race run is red" on a red race run (not for a commit older than the last green race run, which a rerun can bring back) and closes it on green (a cancelled run only adds one comment per attempt to an open red issue, and never opens or rewrites one), and `report-dispatch` (`issues: write`, runs on main after every scheduled dispatch) is the only writer of "Dev race run could not be dispatched": it opens or updates it on a failed dispatch and closes it on the next successful one, while the dev run's `report` writes only the red race issue. Both reporters run the default branch's `report-dev-race-status.sh` (checkout of the default branch, no credentials), never dev's copy: the dev SHA reaches it as data. |
| Prove queued release candidates | `ci-merge-group` | Queue `checks_requested` runs the complete graph, including benchmark smoke and all 16 domains (fewer for a docs-only PR or a [promotion with a proven tree](#promotions-with-a-proven-tree); fewer race shards for a [CI-only PR](#merge-groups-that-race-only-affected-packages)), except the native floor measurement: `floor-bench` (registry gate `planned-off-queue`) runs on dev pushes, the weekly `ci-main` and the release workflow, not in merge groups ([coverage cuts](../adr/ci-coverage-cuts.md), cut 3). Trusted `ci-queue-required` publication authorizes only the exact current group. |
| Validate all of main | `ci-main` | Weekly or manual full graph, including development snapshot artifacts. The schedule is the automatic writer of main-scoped compile caches. |
| Run maintenance checks | `reliability` | Choose `security`, `gitlab`, `reporting`, `race`, `channel`, or `all`. Original schedules run their matching suites. |
| Prove release hardware/restore acceptance | `release-acceptance` | Choose `backup-restore`, `operator`, or `all`. Existing custody secrets stay confined to the backup step. This does not publish a release. |
| Run operations-floor acceptance | `release-ops-floor` | Native ARM64/AMD64 operator diagnostics; also runs for relevant PR changes. |
| Measure performance | `perf-codspeed` or `perf-control` | Measurements preserve the paid-run budget. Required benchmark smoke does not use paid runners. |
| Run the macOS scanner and file synchronization tests | `macos-scan` | Daily at 05:11 UTC on main's head; the same schedule dispatches a run of dev's head on dev. Manual for one commit: `gh workflow run macos-scan.yml --ref main -f revision=FULL_SHA` (the commit must be on the selected branch). Not required by dev, the queue or nightlies, because GitHub does not always have a Mac. A stable release requires a passed run on main of exactly its commit ([coverage cuts](../adr/ci-coverage-cuts.md), cut 5). A daily run without a pass keeps one issue open, `ci: daily macOS tests did not pass`, which says whether the tests failed (fix them) or no Mac was available ([retried automatically](#missing-macs)). |
| Validate desktop nightly | `nightly-desktop` | Daily at 03:41 UTC or manual on main. Runs the macOS desktop validation against the main head and, in a run it dispatches on dev, the dev head, and keeps one `ci: nightly desktop validation failing` issue open until a green night. Advisory: not required by dev or the queue. |
| Promote dev to main for the nightly | `nightly-promote` | Daily at 22:17 UTC or manual on main. The repository variable `NIGHTLY_PROMOTION_PAUSED=true` pauses only the promotion ([branching](branching.md#nightlies)). First back-merges main into dev through a `backmerge/auto-*` PR with auto-merge when dev lacks real main commits (also right after each merged same-repository PR into main whose head is not `release/nightly-*`, so fork PRs wait for the next run; stuck after 6 hours or a conflict fails the run; a hand-made `backmerge/*` PR takes precedence). Then opens a `release/nightly-*` PR for the last complete green dev commit when main lacks it and queues it. A merged promotion starts the nightly. With the repository variable `CI_QUEUE_FIRST=true` it also starts from a `ci-dev` push on dev and promotes the live dev tip (checked only for being a candidate) before it has validation, so the merge group is the first full proof; an armed healthy promotion finishes before its successor, an unarmed one (a failed merge group disarms and dequeues it) is replaced, and an armed same-repository `hotfix/*` PR takes precedence only while it can still land: past three hours or with a refused or unreadable `ci-queue-required` check it is reported as stuck and the run fails, which turns promotion-health red. The three hours count from the hotfix PR's creation, not from arming, so an old armed hotfix fails every promote run until it lands, is closed or loses auto-merge. A merge group that fails dequeues and disarms its promotion and wakes nothing: the next promotion starts at the next `ci-dev` push on dev or the 22:17 schedule. The back-merge and the nightly dispatch stay on the schedule. |
| Make vouch labels durable | `vouch-sync` | When a `vouched` label is added or removed, or manually; the hourly schedule is only a backup, because GitHub starts it hours apart. The label event only starts it on the default branch through a `relay` job, so a pull request event never reaches the `nightly-release` environment, in a concurrency group of its own so another label's run cannot replace a pending sync. A read-only `plan` job compares by content, and only when something differs does `sync` (environment, App token) rebuild one branch per labeled fork author, `automation/vouch/<login>`, from main with one App-signed commit adding that author to `.github/VOUCHED.td` (left on an older main unless its PR conflicts, so one merge does not restart the others), and keep exactly one PR per author to main (never auto-merged; closed and deleted once the author is listed on main or no longer vouched). `dispatch` starts `gate-queue` or `gate-dev` for open labeled PRs. Never executes PR code. |
| Tidy desktop/ on Dependabot Go PRs | `dependabot-desktop-tidy` | Half-hourly or manual on main. A `tidy` job without the App token runs `go -C desktop mod tidy`, with an allowlisted environment (no token or ambient Go or Git settings except the workflow's `GOTOOLCHAIN=auto`; modules from proxy.golang.org only, checked against sum.golang.org, `GOVCS` off), on the head of each open same-repository Dependabot `go_modules` PR into dev, because a root bump changes desktop's graph through `replace => ../` and Dependabot never tidies across directories (#1962). Only when that changes something does `push` (environment, App token) add one App-signed, signed-off commit holding `desktop/go.mod` and `desktop/go.sum` through `createCommitOnBranch`, which writes only while the branch head is exactly the one tidied. A PR whose head moved since the tidy is skipped for the next run. One that cannot be tidied, or whose branch moves between that check and the commit, fails the run after the others are handled. Security updates into main are left for a manual tidy, because `security-patch-plan` qualifies a PR only while every commit is Dependabot's. Dependabot stops rebasing a PR after that commit; comment `@dependabot recreate` to rebuild it, and the next run tidies again. Never executes PR code. |
| Publish nightly builds | `nightly-release` | Scheduled publication or the repository-dispatch path, built and signed from main after complete verified source proof of that exact commit. A commit that is already published is skipped. The independent `promotion-health` job fails the run when the latest scheduled or manual `nightly-promote` run did not succeed or none completed in 36 hours, without blocking publication. While `NIGHTLY_PROMOTION_PAUSED` is `true` it warns instead of reporting a healthy promotion. |
| Check compatibility before tagging | `release-compatibility-check` | Manual, on main, read-only. For a given `X.Y.Z` it generates the upgrade-compatibility declaration at main's tip and compares it with the highest earlier stable release's signed declaration, and requires the reviewed release-source edge from that release (see [online signing](../release/online-signing.md)). It tags and publishes nothing and `release-build` does not depend on it. Dispatch works only from main, so it goes live when a promotion lands it there. |
| Prepare the security patch tag | `security-patch-plan` | Every push to main, hourly, or manual on main. Read-only plan job, then an issue job that writes the one issue "Security patch release: maintainer action needed" with the exact tag and ceremony commands for a merged Dependabot security update, or closes it. Tags and publishes nothing (see [online signing](../release/online-signing.md)). Its triggers run only from main, so it goes live when a promotion lands it there. |
| Publish stable releases | `release-build` | Signed tag pipeline consuming exact-source full proof; artifact acceptance remains fresh. |
| Tag a published release in the registry | `release-oci-tags` | Starts when the maintainer publishes a stable release or prerelease, from the released tag. Verifies the public release, then adds the version tag to the image and chart digests that `release-build` pushed and signed. `contents: read` and `packages: write` only ([version tags](../release/online-signing.md#version-tags)). |
| Publish documentation | `docs` | Main-push Pages/Storybook build, deployment, and public-site verification. |

New PR heads need fresh admission evidence. Main movement, membership changes,
or queue reordering invalidate old group proof; GitHub may rebuild the group.
The queue removes failed or conflicting entries. Resolve the cause and request
queue admission again; never promote stale green proof.

From the repository root with authenticated GitHub CLI access, after the
consolidated maintenance workflows reach main:

```sh
gh workflow run reliability.yml --repo Hikyo-Org/Hikyo --ref main -f suite=security
gh workflow run release-acceptance.yml --repo Hikyo-Org/Hikyo --ref main -f suite=operator
gh workflow run ci-main.yml --repo Hikyo-Org/Hikyo --ref main
```

These commands request runs; they do not prove success. Inspect the jobs and
artifacts. Use the Actions suite selector for other choices. Backup/restore
requires the existing custody secret configuration.

## The complete workflow map

The source contains 63 YAML workflow files. GitHub's sidebar also contains
provider-generated and historical entries; deleting YAML does not erase history.

| Responsibility | Files | Why they remain separate |
| --- | --- | --- |
| Validation | `ci-feedback.yml`, `ci-feedback-retarget.yml`, `ci-dev.yml`, `ci-dev-race.yml`, `ci-main.yml`, `ci-merge-group.yml`, `ci.yml` | Fast per-commit feedback and full validation have different costs. Event entry points share a complete graph. PR code executes outside privileged controller contexts. |
| Advisory PR checks | `ci-advisory.yml`, `ci-dependency-compatibility.yml`, `ci-golangci.yml`, `ci-golangci-desktop.yml`, `ci-invariants.yml`, `ci-module-origins.yml`, `ci-storybook.yml`, `ops-floor.yml` | The router calls the suites, so the path rules live in `scripts/ci/advisory-paths.json` on main, not in each workflow. Read-only early signals for dependency bumps, new-code static analysis, repository-invariant suites that otherwise fail only in the serial queue, and the Storybook suite that otherwise runs only after merge to dev. None is a required context. |
| Vouch upkeep | `ci-routine-bot.yml`, `ci-dev-unvouched.yml` | Both run main's tooling or no repository code, never PR code. The first merges verified routine dependency bumps. `gate-dev-unvouched` (`ci-dev-unvouched.yml`) dispatches `gate-dev` for one dev PR when its vouch is removed. The first name follows the `ci-` prefix because it acts on validation runs; the second follows `gate-` because it triggers merge admission. |
| Vouch labels and desktop tidy | `vouch-sync.yml`, `dependabot-desktop-tidy.yml` | Both run only the default branch's scripts and mint the GitHub App token only when there is something to write (see the first table). |
| Trusted gates | `ci-dev-gate.yml`, `ci-queue-gate.yml`, `ci-queue-worker.yml`, `ci-queue-retry.yml` | Trusted callbacks publish dev admission and queue admission/group proof; the retry workflow reruns a failed head publisher or group job (see [Queue publisher head leases](#queue-publisher-head-leases)). Queued checks do not hold a polling runner; only a completed merge group whose GitHub job metadata lags, or whose reads fail transiently, is re-read for a bounded window. |
| Retired checks | `ci-check-retirement.yml` | Trusted asynchronous cleanup of authenticated unfinished synthetic records, with the existing writer leases and live-role checks. Never grants merge proof. |
| Superseded runs | `ci-run-retirement.yml` | Bounded asynchronous cancellation of authenticated obsolete merge-group runs. Preserves active PR/group/default-branch roles and verifies terminal readback. |
| Security feed freshness | `security-feed-freshness.yml` | Reads what installations read, on its own schedule and credentials, because the publisher cannot be trusted to report its own staleness. Inert until `HIKYO_SECURITY_FEED_ENABLED` is `true`. |
| Dev issue closing | `dev-close-issues.yml` | After a merge into dev, closes the open issues the PR body names with a closing keyword and a bare `#N` (GitHub does this only for the default branch). Keywords in code or HTML comments, linked numbers and Dependabot PRs are ignored. Runs on the push each merge makes into dev and reads the PR merged as exactly that commit, because GitHub's default event policy blocks `pull_request_target` in public repositories (#1697); a push with no such PR, or one whose description was edited after the merge, fails the run. No checkout; the only write is `issues`. |
| Reporting | `dco-report.yml`, `fuzz-report.yml`, `startup-report.yml` | Write-capable reports run separately from PR validation: `dco-report.yml`, `fuzz-report.yml` and `startup-report.yml` execute trusted code, while `ci-dev-race.yml`'s `report` and `report-dispatch` jobs check out the default branch and run its copy of the script, never dev's. The `report` job's own definition is dev's, since it runs in the dispatched run, whose workflow file is dev's: a change to it reaches `issues: write` only through dev admission, where changes to `.github/` need maintainer exact-head approval. `fuzz-report.yml` also keeps the one issue open while dev is red (the daily dev race run reports itself from `ci-dev-race.yml`). `startup-report.yml` keeps one issue open while a workflow's latest `pull_request_target` run failed to start or cannot be read, which otherwise posts no check, and closes it once they all start again. Alert issues count only those `github-actions[bot]` opened, because anyone can open an issue with the same title. |
| Queue diagnostics | `ci-queue-report.yml` | Mirror merge-group progress onto the PR head (title shows failures and progress; the summary links the run). Neither grants merge authority. |
| Auto-retry | `ci-auto-retry.yml`, `ci-auto-requeue.yml` | Opt-in checkbox comment on each PR; once a maintainer ticks it, trusted main tooling reruns failed PR checks, and requeues the PR when the merge queue removed it for failed checks (see [Automatic CI retry](#automatic-ci-retry)). Neither runs PR code; the requeue is its own file, triggered only by `dequeued`. |
| Performance | `benchmark-control.yml`, `pr-benchmark.yml`, `codspeed.yml`, `matrix-performance.yml`, `floor-bench.yml` | Budget control, PR measurement, main measurement, browser measurement, and native floor enforcement retain distinct trust/hardware contracts. |
| Daily macOS tests | `macos-scan.yml` | The macOS half of `scan-xplat`, outside the validation graph. Its run title carries the tested commit, and `scripts/ci/source-proof --mode macos` reads it for `require-green-main.sh`: the latest run for the commit must have passed with main's current definition of the workflow; a later daily run without a verdict does not undo a pass, and a run of the commit that works on a Mac, or whose tests failed after the pass, refuses. Dev code runs only in dev's cache scope. The report job runs main's copy of `scripts/ci/report-macos-scan-status.sh` with `issues: write`. |
| Nightly desktop | `nightly-desktop.yml` | Advisory macOS validation of the dev and main heads (owner decision 2026-11-25), kept off the dev and queue critical paths. Holds the only `issues: write` permission in its own report job. |
| Maintenance | `reliability.yml` | Original daily security and weekly integration/race/channel checks, plus one manual menu. |
| Config-rollout rehearsal | `config-rollout-rehearsal.yml` | Nightly strict-authority enrollment and rollout of the dev head on a disposable kind cluster; main's schedule dispatches it on dev, so dev code runs only in dev's cache scope. Dispatched on main with `revision` for the release commit; `release-build` and `ceremony.sh build` require its latest run for that commit to be green. Until dev's strict enrollment (#1662) reaches main, every run dispatched on main fails its strict step and stable releases from main, including security patch releases, are blocked (owner decision 2026-12-09). |
| Compiler cache seeds | `ci-race-cache.yml`, `ci-lint-cache.yml`, `ci-main-headroom.yml`, `ci-dev-seed-refresh.yml`, `ci-feedback-seed-modules.yml` | Trusted-main-only producers of Go build entries (`ci-main-headroom.yml` writes none: it only frees room for ci-main's weekly saves, see "Headroom before the save"; `ci-dev-seed-refresh.yml` and `ci-feedback-seed-modules.yml` write none either: they check nothing out and only start `ci-feedback-backend-cache.yml`). (`ci-feedback-backend-cache.yml` is the one trusted-branch producer that also publishes from dev; see the first table.) PR feedback, source-artifact validation, race shards, the reliability race suite, `test_core_serial` and the advisory invariants jobs only read them. One shared race entry replaces twelve per-shard entries that could not fit the 10 GB repository cache budget together. |
| Pinned tool seed | `ci-tool-cache.yml` | Trusted-main-only producer of the pinned release-file entries. Every other workflow only restores them, and the helper verifies each file's SHA-256 before use, so a poisoned or stale entry cannot run. |
| Cache prune | `ci-cache-prune.yml` | Scheduled, manual, and after a named writer workflow completed on main (`workflow_run` of `CodeQL`, `ci-main`, `cache-seed-tools`, filtered to `branches: [main]`; the job guard also requires that run's head branch to be main in this repository, and nothing else is read from it). It is also a reusable workflow (`workflow_call`): `ci-race-cache.yml` and `ci-lint-cache.yml` call it in a separate `prune` job (`needs: seed`, `actions: write` only, no checkout) right after their save, so the superseded generation of those seeds lives for seconds. Its concurrency group sits on the job, after the guard, and carries the calling workflow's name, so a skipped run cannot replace a pending real prune. Holds `actions: write`, checks nothing out and runs no repository code. A `workflow_run` job is the only way to give those writers a post-save prune without `actions: write` in a job that runs PR code (`ci-main` reuses `ci.yml`) or in a workflow that is not ours (CodeQL default setup). Superseded: of the listed regenerable families (`go-mod-v2`, `go-test-v2`, `go-race-v2`, `go-lint-v2`, `go-lintdriver-v2`, `go-generated-v2`, `go-k8s-e2e-v2`, `go-fuzz-v2`, `go-feedback-v1`, `pinned-tool-v1`, `pnpm-store-v2`, the CodeQL `overlay-base-database`, `dependencies` and `trap` entries), every entry on `refs/heads/main` or `refs/heads/dev` except the newest of its ref and lane (the key without its trailing hash, commit, attempt or week, the runner image, the tool version and the config hash, so an image or CodeQL bump retires the old lane at once). Pull request: entries on `refs/pull/*` not accessed for 24 hours, and copies whose key and cache version both equal an entry on main that this run does not delete as superseded and that is not a `go-feedback-v2` seed (every pull-request run can restore main's). Deletes go by cache id, and a listing that fails deletes nothing. The `go-feedback-v2` seeds are not listed: the backend seed's own prune keeps the newest set per family and entry. Other refs and unlisted families are never touched. One to two listing calls and at most 100 deletes per run, then the race re-seed step: two run listings and one cache listing, and only when no race entry is on main, one more run listing and one dispatch of `cache-seed-race` on main. Each `gh` run listing or dispatch costs two calls, because it looks the workflow up first, while a workflow has fewer than 100 runs in 31 days. That is at most 111 calls a run against the shared 1000 an hour, with 24 scheduled runs a day plus a few per writer. |
| Release preparation | `release-compatibility-check.yml`, `security-patch-plan.yml` | Both are read-only and tag nothing. The compatibility check is a manual pre-tag comparison; the planner keeps one issue with the commands for the signed tag. Both need the default branch, so they go live at promotion. |
| Release acceptance | `release-acceptance.yml`, `ops-floor.yml` | Manual secret-bearing acceptance is separate from PR-capable operations validation. |
| Publication | `nightly-promote.yml`, `nightly.yml`, `nightly-manual.yml`, `release.yml`, `release-oci-tags.yml`, `apple-release-recovery.yml`, `security-release.yml`, `security-feed.yml`, `docs.yml` | Promotion, nightly, stable tags, the security feed, and Pages retain separate credentials and gates. Promotion opens its PR as the nightly App, because a PR opened with the workflow token starts no CI. |
| Missing Macs | `ci-macos-retry.yml` | Reruns a run whose macOS job never got a runner; see [Missing Macs](#missing-macs). Holds `actions: write`, checks nothing out and runs no repository code. |
| Blacksmith runners | `ci-blacksmith-watchdog.yml` | Holds the Blacksmith org token (in a job with no GitHub token permissions) and `actions: write` (in another), so neither reaches `ci.yml`, which runs merge-group candidate code. Reports Blacksmith availability and rescues runs stuck in its queue; see [Blacksmith runners](#blacksmith-runners). Checks nothing out. |

### Blacksmith runners

The slowest `ci.yml` jobs (`race_shard`, `test_core`, `isolation_shard`, `k8s-e2e`,
`release-snapshot` and `web`) run on `blacksmith-4vcpu-ubuntu-2404` when Blacksmith is available,
and on `ubuntu-latest` otherwise (owner decision 2026-12-18, enabled without a measurement gate).
This supersedes the all-GitHub-hosted recommendation in
[CI cache and runner strategy](../research/ci-cache-runner-strategy.md). The reason is queueing:
full runs had jobs waiting up to about 20 minutes for a GitHub runner (`web` shards in `ci-main`
run 49212430134, `test_core` about 9 minutes in run 38074450244), and Blacksmith has no
concurrency cap. Every other job stays on `ubuntu-latest`. `check-cache-policy_test.sh` allows
exactly this pair, for exactly these six jobs, through the `changes` job's `linux` output, refuses Blacksmith in any other workflow except the
macOS fallback in [Missing Macs](#missing-macs), and pins
the step and artifact names the two workflows share.

GitHub has no runner fallback. A job on a Blacksmith label that Blacksmith never accepts (spend
limit reached, credits gone, outage) stays queued, and queue time does not count toward
`timeout-minutes`. So the label is picked before the jobs queue, and a watchdog clears what still
gets stuck:

1. The last step of `ci.yml`'s `changes` job (GitHub token, `actions: read`, no repository code)
   picks Blacksmith only when `vars.CI_BLACKSMITH` is `on`, no `blacksmith-pause` artifact is
   younger than 24 hours, and
   the latest `ci-blacksmith-watchdog` run on main, at most 45 minutes old, ran its
   `Blacksmith available` step. The CI run's own start also starts a watchdog run, so the step
   waits for that verdict, up to about three minutes and 18 requests (usually about a minute and
   seven), then checks for a pause again. Runs no watchdog follows always take `ubuntu-latest`: the daily `ci-dev-race` run, a run
   started with the workflow token (it sends no `workflow_run`), and every rerun. A failed-jobs
   rerun keeps the first attempt's `changes` output, so each job's `runs-on` checks the attempt
   itself. Any other state, any API error, or a rate limit near the
   merge-group reserve picks `ubuntu-latest`. Anyone can upload a `blacksmith-pause` artifact,
   but here it can only force GitHub-hosted runners; the watchdog reruns only runs recorded in
   pause artifacts uploaded on main (item 3).
2. `ci-blacksmith-watchdog.yml` runs when a `ci-dev`, `ci-main` or `ci-merge-group` run starts
   (`workflow_run`), then every 11 minutes until a scan finds none active and no rerun owed: its
   `next` job waits on one GitHub-hosted runner and dispatches the next tick, retrying each minute
   for about an hour if that fails. A tick with one active run costs about six requests, so about
   33 an hour and only while full CI runs. The
   hourly schedule only restarts a broken chain. A schedule cannot carry this alone: between
   2026-12-19 and 2026-12-21 GitHub started the earlier ten-minute schedule 172 to 510 minutes
   apart, so a verdict was fresh about 15% of the time. The trigger always runs main's copy, checks
   nothing out and refuses runs a pull request started, and the scan ignores such runs too.
   `blacksmith_watchdog_test.go` pins its triggers and every job's guard, permissions and secrets.
   Its `limits` job (only when the switch is
   `on`, no GitHub token permissions) reads `blacksmith usage limits` for the `total` and
   `runners` groups and reports available only when at least one spend limit exists and every
   one reports `blocked: false` and a numeric `percent_used` under 90. No spend limit, a changed output shape or a
   missing `BLACKSMITH_TOKEN` keeps CI on GitHub-hosted runners. The CLI is pinned inline by
   version and SHA-256 rather than through `scripts/ci/pinned-tools`, because the job checks
   nothing out; it uses the helper's bounded backoff.
3. Its `rescue` job (`actions: write`) finds `ci-dev`, `ci-main` and `ci-merge-group` runs with a
   Blacksmith job queued for over ten minutes, uploads `blacksmith-pause`, cancels each run and
   reruns it in full, so the rerun's `changes` job sees the pause and picks GitHub-hosted. The
   queue gate reconciles a rerun `trusted-merge-ci` run on `in_progress`; if the queue already
   dropped that group, the rerun fails and its pull requests must be queued again. A run that is
   cancelled but cannot be rerun fails the job with an error naming it. Just before cancelling,
   it rereads the run and skips it if the stuck job started or a newer attempt exists. The pause
   artifact also records each run and attempt the tick may cancel. After its scan, every tick
   for the next 23 hours (inside the 24-hour pause, so a rerun still starts GitHub-hosted)
   rereads and reruns a recorded `ci-dev`, `ci-main` or `ci-merge-group` run that is still
   cancelled on that attempt, so a rescue killed or timed out between cancel and rerun, or a
   cancel slower than its two-minute wait, still ends in a rerun. A tick that replays one uploads
   a fresh pause recording it again, so the rerun starts inside a new 24-hour pause. That copy
   does not extend the replay: a run stays eligible only for 23 hours after it was cancelled. It reads only pause artifacts uploaded on
   main in this repository and skips unreadable ones; if GitHub fails to
   return one, or a recorded run, the chain keeps ticking to retry it. It cannot tell who cancelled a recorded
   run: one that a person or `tidy-runs` cancels within the window is rerun once (the new
   attempt no longer matches the record). A run still cancelled after the window is left for a
   manual rerun; the watchdog log names every run it cancels. Detection takes 10 to 25 minutes,
   more if the chain breaks and has to wait for the schedule.

Turn it on: create an org token (`blacksmith org-token create --label hikyo-ci-watchdog`, org
admins only), store it as the repository secret `BLACKSMITH_TOKEN`, set a Blacksmith spend limit
on the dashboard, confirm cross-branch cache sharing is off there (see below), set the repository
variable `CI_BLACKSMITH` to `on`, then dispatch `ci-blacksmith-watchdog` on main. Turn it off by
setting `CI_BLACKSMITH` to `off`: new jobs stay on GitHub-hosted runners and the rescue keeps
clearing runs already routed to Blacksmith and rerunning the ones it cancelled. An empty
Blacksmith queue is not enough to stop it: a job can still be waiting on its dependencies with
a Blacksmith label, and a cancelled run can still be waiting for its rerun. Delete the variable
to stop the watchdog only after 24 hours on `off` with no `ci-dev`, `ci-main` or
`ci-merge-group` run started while it was `on` still in progress.

Effects to expect:

- A rescue reruns the whole run, so every upload in `race_shard`, `release-snapshot` and `web`
  sets `overwrite: true`: the run-scoped artifact names already exist from the first attempt.
  `floor-bench.yml` names its measurement `floor-bench-<revision>-<attempt>` instead, so a rerun
  keeps the earlier attempt's evidence. Every other upload a `ci.yml` run makes carries
  `run_attempt` in its name or already overwrites.
  A failed-jobs rerun now also replaces the failed jobs' own uploads (`race-timings-*`, traces,
  server logs) instead of failing on the name; successful shards neither rerun nor upload.

- Blacksmith's VMs run GitHub's runner image but register as self-hosted runners named
  `blacksmith-*`. `scripts/ci/prepare-go-cache-disk.sh` and `scripts/ci/configure-docker-mirror.sh`,
  which act only on disposable Linux runners, accept exactly that pair besides `github-hosted`.

- Blacksmith keeps its own Actions cache, so moved jobs do not see the GitHub-side seeds. The
  `go-test-v2` and `go-k8s-e2e-v2` entries reach Blacksmith's store only when a trusted `ci-main`
  run on Blacksmith saves them; while that happens, the GitHub-side copies are not refreshed, so
  a fallback run can also build cold. `go-race-v2` is saved only by `ci-race-cache.yml` on
  `ubuntu-latest`, so race shards on Blacksmith always build cold. The same holds for the
  `pnpm-store-v2-playwright` entry that `web` saves from `ci-main`: while `web` runs on
  Blacksmith, the GitHub-side copy that `ci-storybook.yml` restores is not refreshed. Keep Blacksmith's
  cross-branch cache sharing off: branch scoping is what keeps merge-group entries away from main.
- The race shard weights, and the isolation shard weights and budget in
  `scripts/ci/analysis-shards-go/main.go` (`isolationShardBudgetSeconds`, which assumes 3 to 4
  minutes of setup and compile), come from GitHub-hosted timings. Per-test durations differ by
  hardware, and a cold Blacksmith cache adds compile time before the isolation deadline. Regenerate
  both from Blacksmith runs, and derive the budget from the slower runner profile.
- Every job on the `changes` runner needs a `timeout-minutes` of at most 60, because a hang bills
  until GitHub's 360-minute default (`check-cache-policy_test.sh` enforces both). `test_core` has 45
  and `release-snapshot` 40, against 1725 s and 1404 s at the slowest of 41 recent successful
  GitHub-hosted runs. No Blacksmith run has been measured yet: re-measure both after the first
  Blacksmith runs, because a cold build cache adds compile time to `test_core`.
- `release-snapshot` publishes the public `hikyo-development-<commit>` artifact only in `ci-main`
  runs (its weekly schedule and manual dispatch on main). Every schedule or dispatch run on main,
  `ci-dev-race` included, stays on `ubuntu-latest`, so no published snapshot byte is built on
  Blacksmith. The other callers of `ci.yml`, `ci-merge-group` and `ci-dev` (pushes to dev), use the
  `changes` runner, where the snapshot can build on Blacksmith but nothing is uploaded.
- The free tier is 3,000 2-vCPU minutes a month. The moved jobs took 298 and 416 wall minutes in
  runs 38074450244 and 49212430134 on GitHub, about 600 to 830 free-tier minutes on these 4-vCPU
  runners, so after three to five full runs Blacksmith is paid until the spend limit stops it.
- API budget: like every job that does not gate a merge-queue head, both read the free
  `rate_limit` endpoint first and spend nothing while it is unreadable or the shared window is
  near the 502 kept for merge-group jobs (see "API reserve for merge-queue groups"). The `changes`
  job's step checks again before each poll. The rescue
  checks again before every page it lists and before each run it rescues. Above it, the `changes` job's step costs
  about seven reads per `ci.yml` run (18 at most) and each tick about three run listings, one artifact
  listing and one jobs listing per CI run older than ten minutes. The `next` job's dispatch does not
  check the reserve: deferring it would end the chain and could strand a merge group.

### Missing Macs

GitHub cancels a macOS job it finds no Mac for after about 15 minutes ("The job was not acquired
by Runner of type hosted even after multiple attempts") and fails the run, although no test ran.
From 2026-12-08 to 2026-12-25 every failed macOS job was one of these, and they stopped ten
nightly runs. `ci-macos-retry.yml` reruns the failed jobs of such a run:

| Attempt | `macos-scan`, `nightly-desktop`, `ci-advisory` (desktop lint) | `nightly-release` |
| --- | --- | --- |
| 1 | GitHub | GitHub |
| 2 | GitHub | GitHub |
| 3 | Blacksmith, `blacksmith-6vcpu-macos-15` or `-latest` | GitHub |
| 4 to 6 | Manual only, GitHub | GitHub |

- It acts only when a macOS job was cancelled with no runner and no steps. A run whose macOS jobs
  all got a Mac is never rerun, whatever its tests did. The rerun repeats every failed job of the
  run, so when one desktop leg fails its tests while the other gets no Mac, both run again. A
  person who reruns a run twice also reaches attempt 3.
- `nightly-release` signs with the Apple Developer ID key, so it never leaves GitHub. The stable
  `release.yml` is not retried at all: rerun its failed jobs by hand.
- It starts on `workflow_run`. A run started with the workflow token (`macos-scan` on dev, a manual
  nightly) sends none (the dispatched `nightly-desktop` dev run is rerun by `dev-run` instead), and a callback near the API reserve defers. A schedule therefore also checks
  the newest daily run of `macos-scan` on dev and on main, and the newest `nightly-desktop` and `nightly-release` run. GitHub
  starts it hours apart, so those runs wait longer. A deferred `ci-advisory` run is not picked up.
- Only the newest run is retried (for `macos-scan`, the newest of its commit), so an old nightly does
  not push a newer one out of the queue. A run that starts in the moment between that check and the
  rerun can still be cancelled: run it again by hand.
- Cost: a macOS minute counts as 20 of the 3,000 free Blacksmith minutes a month, so the free tier
  holds about 150. These jobs took about 2 minutes each there (run 51808750723), or 40 free minutes. This does not depend on
  `vars.CI_BLACKSMITH`, which moves the Linux jobs and stays off to save those minutes.
- Limit: `ci-blacksmith-watchdog.yml` does not watch these runs. If Blacksmith takes no job either
  (spend limit reached, outage), attempt 3 stays queued until GitHub drops it after 24 hours, and
  the next daily run of the same workflow waits behind it: cancel the stuck run and rerun it, since
  attempt 4 is back on GitHub. Nothing required
  waits for it, except a stable release that needs that `macos-scan` run. Past the free minutes
  Blacksmith is paid until its spend limit stops it, so keep a limit set on its dashboard.

### Repository cache budget

GitHub documents a default limit of "10 GB" per repository and does not say whether that is 10^9 or 2^30
bytes, so everything below is given for both: 10.00 GB and 10 GiB (10.74 GB). The limit can be raised
in the repository's Actions settings, with usage beyond 10 GB billed; the storage-limit endpoint
answers 402 to the workflow token, and the limit is not raised, by owner decision, and no setting is changed here. Past the limit GitHub saves the new
entry and then evicts by least recent access, whatever the entry is. Enforcement is lazy in practice:
the repository sat at 10.646 GB, over the limit, in two listings 12 hours apart with entries from 11-10
still present. `ci-cache-prune.yml` removes the dead entries first, so the model below, which evicts at
the instant of the save, is the worst case.

**Before this round the budget did not fit.** Everything is measured unless marked estimated. The
version-1 feedback seed (`go-feedback-v1`) has since been retired (#2061): it had published nothing
since 2026-11-28, so the figures below leave its entry and its daily save out. The demand is under the
limit without it, but the weekday and Monday peaks are still over it and the newest dev seed is still
lost on Monday.

| Demand once the prune has run (the low point) | GB | Source |
| --- | --- | --- |
| 25 entries from the 2026-11-25 listing after the rules and the by-hand deletion, without the retired `go-feedback-v1` entry | 7.92 | measured |
| `pnpm-store-v2-host` and `-playwright`, 0.205 each | 0.41 | host measured (zstd, macOS arm64), playwright estimated equal |
| Main and dev feedback seeds | 1.45 | estimated: 0.69 and 0.76 from 306 MB per entry measured; one set per family, an old runner image's set (about 0.7 GB per family) is not counted |
| Total | 9.78 | margin +0.22 GB at 10.00 GB, +0.96 GB at 10 GiB |

**Adopted:** DWARF off in the k8s-e2e and lint driver compiles, `go-mod-v2` archiving `cache/download`
only, the prune also right after each writer, and a daily dev seed refresh. Measured on macOS arm64
with a fresh build cache and `tar | zstd -3`; the live figures apply the measured ratio to the 11-25
entry, so they are estimated.

| Measure | Measured | Live entry (estimated) | Cost |
| --- | --- | --- | --- |
| `GOFLAGS=-gcflags=all=-dwarf=false` in the k8s-e2e job; key suffix `-nodwarf` | 898 to 755 MB (x0.84) | 1.62 to 1.36 GB (-0.26) | none for a run; the binaries lose DWARF |
| The same flag in `internal/lint` `BuildContext.Env` (`loaderGOFLAGS`, replacing the cleared `GOFLAGS`); weekly key suffix `-nodwarf` (both replaced since, see "Cache footprint") | 1135 to 905 MB (x0.80) | 1.71 to 1.37 GB (-0.35); also the weekly overshoot | the seed re-saves at its next run; readers fall back to the old entry until then |
| `go-mod-v2` archives `~/go/pkg/mod/cache/download` in the two writer steps (`ci.yml` and `ci-race-cache.yml`, both filled by `scripts/ci/populate-go-module-cache.sh`) and the 25 restores | 663 to 372 MB (x0.56; 791 to 437 with a toolchain in the tree, x0.55) | 1.03 to 0.58 GB (-0.45) | see below |
| Prune after each writer (`workflow_run`, and a direct call in the race and lint seeds) | n/a | window in which two generations coexist drops from up to 60 minutes to about 2 (seconds for the race and lint seeds) | none; on a weekday the replay peaks at 9.48 GB with it and 10.00 GB without, on a rotation day at 10.00 GB it evicts 3 entries with it and 11 without, on Monday and Sunday it changes nothing because the model evicts at the instant of the save |
| Daily dev seed refresh (`cache-refresh-dev-seed`) | main seed run 3.6 min (measured) | keeps the dev seed the newest-accessed entry before the Monday rollover | one 0.76 GB save and one prune a day |

Cost of the module cache change, measured on the same macOS arm64 host at load average 10 to 15 (so
the absolute times are pessimistic and the Linux runner is not measured): restoring the download
archive takes 3 s and the first `go list -deps -test ./...` then extracts what the module needs in 16 s
wall (26 s CPU); a full `go mod download` extracts everything in 23 s wall (49 s CPU). Restoring
today's whole-tree entry takes 185 s wall (134 s CPU) on this host (many small files). Extraction cost
replaces untar cost, so the adoption is judged small: at most the 16 to 23 s above per job, against
a restore that is not smaller on this host. The new entry (a different path, so a different cache
version) is saved by the existing writer on its next miss, and the old whole-tree entry of the same key
is the older one of its lane, so the prune removes it.

Panics and stack traces keep file:line: DWARF and the pc-line table are separate, so
`-gcflags=all=-dwarf=false` and `-ldflags=-w` leave `main.boom ... main.go:5` and `main.go:9 +0x5c`
unchanged in a test program's runtime panic (checked with go1.27.4 by building with each flag and
reading the trace; the binary shrinks from 2.13 MB to 1.72 MB with the compile flag and to 1.47 MB with
`-w`, and only `-w` removes the debug sections).

Eviction model (`scripts/ci/cache_eviction_model_test.go`, `go test -run TestReuseBudgetModel -v ./scripts/ci/`):
the 2026-11-25 listing (`testdata/cache-listing-2026-11-25.json`: real keys, sizes, creation and
access times), the prune workflow's own jq at :47 hourly and two minutes after each writer, the measured
CodeQL overlay creation times, least recently accessed first, a tie against the seeds. Not in the listing
and assumed: entries the listing shows touched within 90 minutes are touched hourly on a weekday and
the others (overlays, kind, buildx) only when created; on a quiet weekend nothing is touched after
Friday 20:30 except what a schedule saves; the old lint driver entry was looked up when the lint run
started, two minutes before it saves.

**A cron time is not a run time.** Scheduled runs on 2026-11-22 to 2026-11-25 (one `gh api` call on
the schedule-event runs; `run_started_at` to `updated_at`) started 8 to 10.5 hours after their cron minute:

| Workflow | Cron (UTC) | Started (UTC), 11-22 to 11-25 | Took |
| --- | --- | --- | --- |
| `cache-seed-feedback-backend` (main seed) | 03:32 | 11:46, 13:26, 14:04, 13:18 | 0 to 4 min |
| `cache-seed-race` (race and `go-mod-v2`) | 03:41 | 11:58, 13:39, 14:15, 13:29 | 1 to 7 min |
| `cache-seed-lint` (lint driver) | 04:11 | 14:46 (ended 14:57), 14:12 | 2 to 11 min |
| `ci-main` (Sunday) | 13:23 | 20:24 on 11-22, cancelled at 21:07 | n/a |

The order (main seed, race, lint) held on every observed day; the gaps did not. The model
replays the saves at the run ends of 2026-11-25 (main seed 13:22, race 13:36, lint
14:14, Sunday `ci-main` 20:31); the dev refresh is not deployed, so its time is assumed to follow the main
seed (13:26). Earlier revisions of this section used the cron minutes (03:41, 04:11), which were never
observed. The `ci-main` run of 11-22 was cancelled, so whatever only it writes was not refreshed that week.

| Scenario | Plan | Demand | Peak at 10.00 GB / 10 GiB | Evicted live entries at 10.00 GB / 10 GiB | Newest seeds |
| --- | --- | --- | --- | --- | --- |
| Weekday | before | 9.78 | 10.67 / 10.99 | 14 / 3 | both survive |
| Weekday | adopted | 8.72 | 9.48 / 9.48 | 0 / 0 | both survive |
| Monday lint driver rollover (14:14) after a quiet weekend | before | 9.78 | 11.49 / 11.49 | 4 / 0 (shellcheck, helm, cosign, `go-mod-v2`) | **dev seed evicted** at both limits |
| Monday lint driver rollover | adopted | 8.72 | 10.08 / 10.08 | 4 / 0 | both survive |
| Sunday 20:31 fuzz rollover | before | 9.78 | 10.02 / 10.23 | 0 / 0 | **dev seed evicted** at 10.00 GB |
| Sunday 20:31 | adopted | 8.72 | 9.16 / 9.16 | 0 / 0 | both survive |
| go.mod/go.sum change day, observed times | adopted | 8.72 | 10.06 / 10.08 | 3 / 0 | both survive |
| same, race at 14:14 and lint three minutes later (the shared concurrency group) | adopted | 8.72 | 10.06 / 10.08 | 3 / 0 | both survive |
| same, race at 11:59 and lint three minutes later | adopted | 8.72 | 10.06 / 10.08 | 3 / 0 | both survive |
| same, without the shared group, both saves at 14:14 | adopted | 8.72 | 11.35 / 11.37 | 12 / 9 | both survive |
| same, without the shared group, both at 11:59 | adopted | 8.72 | 11.34 / 11.37 | 9 / 6 | both survive |
| Sunday 20:31 `ci-main` after a go.sum change (every save at once) | adopted | 8.72 | 12.02 / 12.02 | 7 / 5 | both survive |
| Monday after a quiet weekend, main key by commit alone (before the daily key component) | adopted | 8.72 | 10.08 / 10.08 | 0 / 0 | **main seed evicted** at 10.00 GB, none at 10 GiB |
| Sunday `ci-main` after a go.sum change, main key by commit alone (every minute of the sweep) | adopted | 8.72 | 12.02 / 12.02 | at most 7 / 6 | **main seed evicted** at every minute of the sweep, both limits |

New low point 8.72 GB (before 9.78): margin +1.28 GB at 10.00 GB and +2.02 GB at 10 GiB. Peaks 9.48
(weekday), 9.16 (Sunday fuzz) and 10.08 (Monday), against 10.67, 10.02 and 11.49 before. Verdict for
the three ordinary scenarios: the newest main and dev seeds survive a weekday, the Sunday fuzz rollover
and the Monday rollover at both limits. The one residual of those three is at exactly 10.00 GB on
Monday: for the instant in which the old and new lint driver entries coexist (until the prune two
minutes later) the model evicts the four least recently used idle entries (three pinned tools and
`go-mod-v2`); at 10 GiB nothing live is evicted. Without the dev refresh the dev seed is lost again on
Monday at 10.00 GB; without the shrinks the Monday peak is back at 11.49 GB and seven entries go. The
prune after a writer lowers the weekday peak from 10.00 to 9.48 GB, where neither evicts, and on a
rotation day at 10.00 GB it takes the evictions from 11 entries to 3 (the test pins all of these). On
Monday and Sunday the prune after a writer changes nothing, because the model evicts at the moment of
the save; it shortens the window in which two generations coexist, which matters if GitHub's eviction
is lazy, as the 12-hour observation suggests.

**The main seed is saved every day (review finding M1).** The main feedback key used to end in the
commit alone and the save runs only on a miss, so on a day on which main did not move (5 of the last 37
days) nothing was saved: over a quiet weekend the main seed kept its Friday access time and, when a
Sunday `ci-main` run saved 3.3 GB after a go.sum week, it was the least recently accessed live entry. The
key now ends in `<commit>-<UTC day>` (the dev key in `dev-<UTC day>`, as before one per day), so the daily
seed run misses and saves every day, and the seed workflow's own prune keeps the entry just saved and the
newest one (`suffix=<commit>-<day>`; a same-commit entry of an earlier day is superseded). This does not
rely on whether a `lookup-only` hit updates `last_accessed_at`, which GitHub does not document. The cost
is one more save of the main family (an estimated 0.69 GB, three entries) on a day main did not move,
about 5 days in 37; it is deleted by the next day's prune. The steady-state demand does not change: the
model already assumed one main save a day, and two sets coexist only between a save and the seed's own
prune job (seconds). With the old key the model loses the main seed on every sampled Sunday go.sum minute
at both limits and on the Monday rollover at 10.00 GB (rows above, pinned by the `main key without the
day` subtests, which fail if the daily component stops being load-bearing).

**Days that rotate keys are not covered by the first three scenarios.** `go.mod` or `go.sum` changed on
main on 7 of the last 30 days (committer date, `origin/main` at 2026-11-25). Then the daily race seed
(with `go-mod-v2`) and the lint driver seed each save next to the old generation. With the observed run
ends the day peaks at 10.06 GB and takes three idle entries at 10.00 GB, none at 10 GiB, and both seeds
survive.

Four things keep the newest seeds alive on such a day. The first three are the situation without the
fourth (the headroom delete, below), which is what makes survival independent of traffic.

1. The race and lint seed workflows prune their own superseded entries in a separate `prune` job
   straight after the save (`ci-cache-prune.yml` called as a reusable workflow, `actions: write` only,
   no checkout), and they are not in that workflow's `workflow_run` list, so the direct call is the only
   prune path for them. Its concurrency group carries the calling workflow's name, so the hourly prune
   can never replace a pending prune of a seed run (which would show that seed run as cancelled). In
   reality the old generation lives for seconds. The model does not take that credit: it still evicts at
   the instant of the save, which is the worst case.
2. The race and lint seeds share one concurrency group (`ci-cache-seed-writers`, `cancel-in-progress:
   false`), so a running run is never cancelled and the second run starts only when the first, its prune
   included, has finished: two rotated generations never coexist. GitHub keeps one pending run per
   group: a third run queued meanwhile (a manual dispatch, say) replaces the pending one, which is then
   reported as cancelled. The replaced run's save is not lost for good: the next scheduled run (the
   cron fires daily) saves what it would have saved. The model replays that as the lint save three minutes after the race save. Saves in
   one minute (the case without the shared group, kept as a contrast) peak 0.6 to 0.8 GB higher.
3. **Without the headroom delete (item 4) the survival rests on an assumption: the newest main and dev
   seeds are restored by every feedback run on a weekday**, so
   their last access is always recent. The listing shows the newest main seed accessed 5 minutes before it
   was taken. The rates differ by base, and they are the weak point for main: the review counted 24 pull
   requests to main against 80 to dev in 8 days (not re-measured here), and the tooling and cli entries
   are restored only by specific lanes. A family or lane that nobody uses can therefore lose its seed. If
   feedback runs get slow, check that each family's newest seeds still exist and, if one is missing, run
   `cache-seed-feedback-backend` manually on its branch (main or dev). Otherwise the daily re-save brings it
   back within about 27 hours (see the paragraph that starts "How long a lost seed stays lost", under the
   tables below). The survival below rests on this assumption; the sensitivity shows what is left
   without it. The model's busy entries are all touched at one fixed offset (25 minutes before the
   hour), the same for every entry and not a function of the key; ties go against the seeds.

4. **Headroom before the save** (review finding F1). The newest seed is an LRU entry like any other, so
   under the assumption above it is safe only while it is touched more recently than the entries the
   save pushes out. The writers therefore make room first. `scripts/ci/cache-prune.sh` is the one
   selector (the hourly prune workflow carries its text verbatim, a test pins them byte-equal, because
   that workflow has no checkout). Run with `HEADROOM_PREFIXES` naming the lanes about to be saved, it
   deletes, after the usual superseded and idle entries, whatever is needed until
   `total + incoming <= 9.75 GB`, in this order: older feedback seeds (not the newest of their ref),
   entries of pull-request refs, entries idle for more than three days, then the least recently used
   entries that are not seeds. It never deletes the newest main or dev entry of any seed family
   (`go-race-v2`, `go-lint(driver)-v2`, `pinned-tool-v1`, `codeql-dependencies`, the familied `go-feedback-v2`), never touches
   the two unfamilied `go-feedback-v2` entries, and deletes at most 100 entries a run.
   * Cap: only the deletes that run under the 100-a-run cap are credited against the deficit. A deficit they
     leave uncovered (protected entries, or more victims than the cap) is a `::warning::` with its bytes on
     stderr, never a failure.
   * **Where it runs.** `actions: write` never sits in a job that builds, tests or runs PR code (a security
     review finding on the first version, which put the step in the seed jobs next to `go run` and `go test`).
     The only repository files a headroom job runs are `scripts/ci/export-runner-cache-abi.sh` and
     `scripts/ci/cache-prune.sh`, from its checkout of trusted main. (Other write-capable jobs, such as the
     `ci-queue-gate.yml` dispatcher running `scripts/ci/pr-gate`, run their own code from trusted main.)
     The race and lint seed workflows each get a `headroom` job before `seed` (`needs: headroom`):
     `contents: read` plus `actions: write`, a checkout of the immutable main commit without
     credentials, the runner ABI step and the script, nothing else; `seed` keeps the read-only token and
     is pinned so by the workflow tests. The job is best effort (`continue-on-error`), so the seed never
     waits on its success. It makes one script call: for the race,
     module lanes and the unsized-save reserve together (race; two calls would each judge their own save against room the
     other still needs, and overshoot together by up to the smaller one), or for the lint driver lane (lint, with
     `HEADROOM_SKIP_KEY` set to the exact key the seed is about to look up: on an exact main hit the script frees no extra room
     for a save. No save follows only if the seed's later lookup hits too: an eviction between the listing and that
     lookup makes it miss, as does an image rollout that runs the two jobs on different runner images, and the seed then saves without reserved room, a lost reservation rather than a correctness break; it still deletes the superseded and idle entries, as the hourly prune does). The lint seed saves under the generation (ISO week) its headroom job selected and
     published as a job output; it computes its own only when that output is empty, so a week rollover between the
     two jobs cannot split them, and an empty output never fails or skips the seed. The weekly `ci-main`
     writers are jobs of `ci.yml`, which runs pull-request code, so none of them can hold the token;
     and `ci-main.yml` is a promotion-proof producer whose job inventory `scripts/ci/source-proof`
     checks, so a job added there would fail the next proof. Option (b) was taken: a separate workflow,
     `ci-main-headroom.yml` (one job, same permissions and checkout, one step for the two pnpm stores, below, then one for all six Go
     lanes, whose skip keys are the exact module, test, lint, generated and k8s-e2e keys of the current files),
     scheduled 45 minutes before ci-main's cron (12:38 on Sunday). `source-proof` is untouched, and
     `ci-main.yml` is byte-identical to before, which a test pins (one job, read-only permissions).
     **`ci.yml` is a policy file of the source proof** (`policyPaths` in
     `scripts/ci/source-proof/resolve.go`), and this change edits it (the module-cache paths, the
     k8s-e2e `GOFLAGS` and its `-nodwarf` key). It is main-first, so main itself is fine, but the dev
     source proof and the nightly promotion stay blocked until a main-to-dev backmerge carries the change;
     that backmerge is a landing step, not a side effect. A manual ci-main run is covered by a `workflow_run`
     trigger of the same workflow (`workflows: [ci-main]`, `types: [requested]`, `branches: [main]`):
     `requested` is the earliest event GitHub offers, before any job of the run. The trigger runs the file
     as it is on main, at main's latest commit, with a write-capable token. Every script it runs comes from
     the checkout of `github.sha`. A step then picks the commit whose files the skip keys hash: the triggering
     run's `head_sha` when `compare/{head_sha}...{github.sha}` reports `github.sha` `ahead` of it or `identical`
     (so `head_sha` is an ancestor of main; a head branch named `main` does not prove that), `github.sha` otherwise and always for a schedule or
     a dispatch, and it logs which and why. That commit is checked out a second time under `triggering/` (no
     credentials, sparse, only the files the skip keys hash) and is data: no step runs, enters or uses anything
     from it, which a test pins. The job guard is the one of
     `ci-cache-prune.yml` (event branch and repository, `github.ref`) plus the run's workflow path, which GitHub
     reports as `.github/workflows/ci-main.yml` for ci-main runs on main (checked on this repository's
     schedule and dispatch runs), and it takes its concurrency group at
     job level, after that guard, so a run the guard skips cannot replace a pending trusted one. What the
     documentation says: `workflow_run` supports `requested`, `in_progress` and `completed`, and
     `requested` does not occur on a re-run; it does not say whether `requested` fires for a run started
     by `workflow_dispatch`. Observed for `completed`: `fuzz-report` ran two seconds after each of five
     dispatched ci-main runs on 2026-10-31. Whether `requested` fires for a dispatched ci-main run is
     therefore **unverified until the first manual run after the merge**; the landing steps check it, and
     until then dispatching `ci-main-headroom` first is the fallback. The race between the headroom job
     and the writers' first saves is modelled below.
   * Weekly pnpm stores (`pnpm-store-v2-host-` and `-playwright-`, 0.41 GB together): the validation job
     saves them when a lockfile or the Node pin changed, which `go.mod` and `go.sum` do not show, so the
     go-lanes skip key never sizes them on its own. The headroom must count them together with the go
     lanes: the first design gave them a step of their own that sized only the stores, so on a day with
     both changes each step left room for its own save and not for the other's, short by the smaller one
     (0.41 GB). The model loses a newest seed at 10.00 GB with it (114 of 721 minutes, peak 10.56 GB; kept as a mutation, the
     test asserts the loss). The go step now names `pnpm-store-v2-` as well, so the room covers 3.7 GB at
     once; the pnpm step stays for a day on which only a lockfile changed (the go skip keys all hit and the
     go step does nothing). The pnpm step runs first, because it may delete a go lane's entry: the go step then
     sees that miss and makes room for the replacement too. The go step skips only when main holds the keys of
     all five lanes, because one hit says nothing about the others: an entry can be evicted alone, and on a
     manual run the writers save while the headroom job starts. A single missing key makes it size every lane,
     as in the race seed's call. `go-fuzz-v2` is not in the skip keys: its key carries the ISO week and
     misses every Sunday, so its 0.44 GB save stays unsized when the other keys hit (see "Restated steady state"). Cost: on a go.sum-only day the go step counts 0.41 GB that is not saved, a
     conservative extra deletion (the model includes it). The stores' keys carry the Node ABI, which needs
     Node and so repository tooling the job must not run, so the pnpm step's skip keys end in the
     lockfile hash and leave the ABI as a star (the script matches one `*` as a start and an end, and skips
     only when every key hits a main entry). The star is safe because the ABI cannot change while the hash stays
     the same: its Node part is fixed by `.nvmrc` (an exact version) and its pnpm part by `web/package.json`'s
     `packageManager` (`install-corepack.sh` installs that version, refuses mismatched pins and checks
     `pnpm --version`), and both files are in the hash. If that ever broke, the star would match the old-ABI
     entries and the save would go unsized, not conservatively sized; `TestCIMainHeadroomWorkflow` pins the hash inputs. The model asserts that a lockfile
     change on the same day as go.sum loses no newest seed at either limit (sampled by default, every minute in the full sweep).
   * Margin 0.25 GB = 250,000,000 bytes (budget 9,750,000,000 bytes, decimal). It is about 18 MB below the
     largest single CodeQL overlay (0.268 GB), so it does not by itself cover one concurrent overlay save when
     the limit is exactly 10 x 10^9 bytes; GitHub does not say whether its "10 GB" is 10 x 10^9 or 10 x 2^30 bytes (see above),
     and at 10 GiB (10,737,418,240 bytes) the margin is about 0.99 GB and covers one. The model asserts the
     seeds survive at both limits.
   * Incoming size: the sum, over the lanes named, of the size of the newest main entry of that lane
     (the fallback below when main has none; compressed archive bytes, which is what the new generation will be about the size of). `du` is not
     used: the headroom job has no build cache, and `du` of the uncompressed tree overestimates the
     archive by about 2 to 3 times, which would delete live entries every day. A lane with no main entry is
     sized from its newest entry on dev, then on a pull-request ref (`refs/pull/*`; no other ref counts), since the room
     its eviction freed may already be taken by other saves. A pull-request entry is written by pull-request code, so its
     size is an accepted estimate: it only shifts how much the headroom job frees, bounded by the 9.75 GB budget and by
     main and dev entries always taking priority. A lane with no entry on any ref takes the byte count after its
     prefix's `=` (`go-race-v2-<os>-<arch>-=800000000`, see "Race seed eviction" below). Without one it has no estimate:
     the script prints a `::warning::` naming it and saying its save is unreserved, and sizes it as nothing. A count
     that is not a number fails the call (`TestReusePruneHeadroom` pins the fallbacks and the warning, each with a mutant; `TestReuseModelAbsentLaneIsSized`
     asserts that the newest seeds survive that call at both limits). The warning is skipped when the skip keys all hit main (the save is a hit).
     A lane prefix names the lane without the runner image or the ABI (`go-race-v2-<os>-<arch>-`):
     a prefix that named the image (`...-ubuntu26-`) would match no entry on the first run after an image
     bump, whose entries carry the old image, so the lane would look empty and the save would be sized as
     nothing; the exact-key skip, which must match, keeps the image. A test runs the script on entries of
     an older image.
   * Module cache (`go-mod-v2`, race seed): the race headroom call skips only when main holds both the exact race
     key and the exact module key, because the run saves whichever of the two is missing. Until 2026-12-21 it had no skip key and sized
     all three lanes every day, saves or not (see "Cache footprint"). GitHub also matches the cache version,
     which includes the cached path, and the headroom job cannot compute it: after a change of a cached path that
     keeps the key, the first save is unreserved, so change the key with the path. When either key is missing the
     call sizes both lanes and the reserve for unsized saves.
   * Window: the headroom job runs before the seed's compile, so the room is made minutes before the
     save, not seconds: the race seed ran 1 to 7 minutes on the observed days (its job limit is 30; the
     model takes 20), the lint seed 2 to 11 (the model takes 11, and less behind the race run in the
     shared group, which it cannot precede), and `ci-main` 45 minutes on the Sunday cron. The model plays
     these leads, and a test ties the lanes it names to the workflows' own.
   * **Reserve for unsized saves: `unsized-saves=270000000`.** The race, lint and `ci-main` go-lane calls
     pass this token, which is not a lane: the script always takes the byte count after its `=` as incoming
     (270,000,000 bytes), whenever the call reserves anything at all. It covers saves no lane sizes, which
     can land between the headroom job and the seed's save. The retired `go-feedback-v1` lane held about
     that much (259,166,194 bytes in the 2026-11-25 listing) in the race and lint calls and covered those
     saves as a side effect; without the reserve in the race or `ci-main` call the model loses a newest seed; in the lint call it only lowers the peak. The script reserves these bytes whatever the cache lists, so no entry with that name can replace them or add to them. The `ci-main` call never
     named that lane and needs the reserve too. The pnpm-only step has none. The workflow tests pin the
     reserve in all three calls and the model reads the calls from the workflows.
     A short peak that evicts one idle entry remains possible and is accepted.
   * Cost: the headroom deletes live entries the cache would not yet have evicted. The model shows 4 to 8, usually 5 or 6
     live least-recently-used entries freed per rotation day and 3 on Monday; they are rebuilt by the
     next run that needs them.
   * Residual: the CodeQL saves (`codeql-trap`, `codeql-dependencies` and the overlays, about 12 saves
     a day) run in `github/codeql-action` and cannot carry the step. A CodeQL save larger than the
     0.25 GB margin and the 0.27 GB reserve together that lands in the window between the delete and the seed
     save can push the total over the limit. At exactly 10 x 10^9 bytes only `codeql-dependencies` (0.755 GB) is
     that large, and it passes the limit by about 0.24 GB; the largest overlay (0.268 GB) fits. The pnpm step has
     no reserve, so when the go step skips, an overlay of that size passes the limit by about 19 MB. At 10 GiB the
     margin alone covers either. In each case an eviction needs the newest seed to be the least recently used entry, which the order
     and the daily restore make unlikely. Estimated, not measured: on the order of 1 to 2 percent of
     days, a little more than before the move out of the seed job because the window is now minutes.
Sweep, every minute (`seed survival at every minute`): the race seed saves at every minute from 10:59
to 16:59 on a rotation day with the lint seed three minutes later (361 minutes; the observed seed runs
ended 11:25 to 14:57), and the Sunday `ci-main` after a go.sum change saves at every minute from 10:59 to
22:59 (721 minutes; cron 13:23, observed 20:31). By default the test samples every third hour (rotation, from 10:59) and every sixth hour
(Sunday), because each replay runs the prune's jq about thirty times and the package has the hosted 600 s
budget. The headroom sweeps (rotation day with headroom at 10.00 GB) also replay every minute at which an
event the sweep moves (the seed saves, the headroom before them) passes an event it does not (the day's
other saves and deletes), derived from the model's own event list (`sweepMinutes`). The outcome of a
replay is constant between two such crossings, so a seed lost over ten minutes is found at the crossing
that opens them and the minute after it (events that tie at the crossing sort either way), wherever the
coarse samples fall; the hourly prune and touch recur every hour and are
left to the coarse samples and the full sweep. The sensitivity sweeps at 10.00 GB replay the crossings
too: their losing minutes all fall between the three-hour samples. Default-mode `TestReuseBudgetModel`: about 13 s (measured,
quiet host, 4 cores); `HIKYO_CACHE_SWEEP_FULL=1 go test -run TestReuseBudgetModel ./scripts/ci/` runs
every minute (several minutes) and is how the tables below were measured.

| Sweep (adopted plan, live seeds) | Limit | Minutes with a newest seed lost | Worst peak | Most live entries evicted |
| --- | --- | --- | --- | --- |
| Rotation day, race then lint (shared group), **no headroom** | 10.00 GB | 0 of 361 | 10.74 GB | 17 |
| Rotation day, race then lint (shared group), **no headroom** | 10 GiB | 0 of 361 | 10.84 GB | 6 |
| Rotation day, both saves in one minute (no shared group) | 10.00 GB | 0 of 361 | 11.36 GB | 18 |
| Rotation day, both saves in one minute (no shared group) | 10 GiB | 0 of 361 | 11.64 GB | 9 |
| Sunday after a go.sum week | 10.00 GB | 0 of 721 | 12.02 GB | 8 |
| Sunday after a go.sum week | 10 GiB | 0 of 721 | 12.02 GB | 7 |
| Sunday after a go.sum week, main key by commit alone | 10.00 GB | 721 of 721 | 12.02 GB | 7 |
| Sunday after a go.sum week, main key by commit alone | 10 GiB | 721 of 721 | 12.02 GB | 6 |

With the headroom jobs (measured per minute, `HIKYO_CACHE_SWEEP_FULL=1`; the seed
jobs' headroom leads are 20 minutes (race) and 11 minutes or less (lint), ci-main's 45 minutes unless a
row says otherwise):

| Case (with headroom) | Limit | Minutes with a newest seed lost | Worst peak | Most live entries evicted |
| --- | --- | --- | --- | --- |
| Rotation day, observed traffic (main 4, dev 10 restores a day) | 10.00 GB | 0 of 361 | 10.26 GB | 1 |
| Rotation day, observed traffic | 10 GiB | 0 of 361 | 10.26 GB | 0 |
| Rotation day, sparse traffic: no restore between the daily saves | 10.00 GB | 0 of 361 | 10.26 GB | 1 |
| Rotation day, sparse traffic | 10 GiB | 0 of 361 | 10.26 GB | 0 |
| Monday rollover, no restore between saves | 10.00 GB | 0 | 9.48 GB | 0 (headroom freed 3) |
| Sunday ci-main after a go.sum week | 10.00 GB | 0 of 721 | 9.48 GB | 0 |
| Sunday ci-main after a go.sum week | 10 GiB | 0 of 721 | 9.48 GB | 0 |
| Manual ci-main on a weekday after a go.sum change (headroom workflow dispatched 45 minutes ahead) | 10.00 GB | 0 of 721 | 9.48 GB | 0 |
| Manual ci-main on a weekday after a go.sum change (same) | 10 GiB | 0 of 721 | 9.48 GB | 0 |
| The same, headroom started by the run's request, listing taken 1 / 3 / 5 / 10 minutes after it | 10.00 GB | 0 of 721 each | 9.48 / 9.70 / 9.70 / 10.14 GB | 0 / 0 / 0 / 2 |
| The same, 1 / 3 / 5 / 10 minutes | 10 GiB | 0 of 721 each | 9.48 / 9.70 / 9.70 / 10.14 GB | 0 |
| The same, 20 minutes after the request | 10.00 GB | 589 of 721 | 10.63 GB | 8 |
| The same, 20 minutes after the request | 10 GiB | 6 of 721 | 11.42 GB | 3 |

The same cases without the headroom, which is what the headroom is for: sparse traffic on a rotation day
loses a newest seed at 292 of 361 minutes at 10.00 GB (peak 10.74 GB, 5 evicted); a manual ci-main run
on a weekday after a go.sum change at 687 of 721 minutes at both limits (peak 12.28 GB, 11 and 9
evicted, because every entry but the saved ones is touched hourly). Two mutations of the script the model
must see: a selection that may delete a newest seed loses it at 361 of 361 minutes, and one that frees
nothing at 292. The cost: at 10 GiB the manual weekday case shows the headroom freeing entries GitHub
would not have evicted; the Monday rollover frees 3 live entries.

The on-request rows are the race between the headroom job and the writers' first saves (finding F-B): the
saves land at 2 minutes (lint, 40 MB), 2.5 (generated, 182 MB), about 7 (fuzz), 14 (go-test, 707 MB), 16
(module) and 24 (k8s-e2e, 1.6 GB) after the request (offsets measured from the 2026-11-22 run; the
request-to-listing delay is not measured, 1 to 3 minutes is expected on a hosted runner). A listing up to
10 minutes after the request loses nothing; at 20 minutes the go-test save has landed unsized and a seed
is lost.

Sensitivity (review finding L1): if a weekday run touched a seed no more often than any other busy entry
(the hour mark, a tie going against the seeds), the rotation day with the serialised saves loses a seed
at these minutes of 361:

| Seed treated as an ordinary entry | At 10.00 GB | At 10 GiB |
| --- | --- | --- |
| main only | 71 | 0 |
| dev only | 75 | 2 |

Before the daily key and the shared group the same case lost a seed at 327 of 361 minutes at 10.00 GB and
326 at 10 GiB. What remains is at 10.00 GB, and 2 minutes for dev at 10 GiB, when the day's peak (up to
10.74 GB, 10.84 at 10 GiB) passes the limit and the hourly-touched entries tie with a seed; short peaks
that evict other entries are ordinary LRU behaviour and accepted, the acceptance test being that the
newest main and dev seeds survive under the stated assumption. The assumption therefore still carries the
survival without headroom: if it is wrong for main, a rotation day at exactly 10.00 GB can lose it when no
headroom job runs; the with-headroom rows above show the sparse-traffic case, which is what the headroom
is for, losing none.
The cost is below. An earlier revision of this section said the seeds are lost only when the saves
coincide at 11:59; that was an artefact of per-key offsets in the model and a labelling slip (the case
named 14:14 had actually moved the lint save to 13:36), both removed.

**Restated steady state after M1.** Demand once the prune has run (the low point) is 8.72 GB: margin
+1.28 GB at 10.00 GB and +2.02 GB at 10 GiB. Peaks at 10.00 GB / 10 GiB: weekday 9.48 / 9.48, Monday
10.08 / 10.08 (4 / 0 live entries evicted), Sunday fuzz 9.16 / 9.16 (the weekly fuzz rollover, 0.44 GB, is not sized by any headroom job on a Sunday
without a go.sum change, where main holds the go lanes' exact keys and the step skips; its peak stays under
the 9.75 GB budget in the model, with no eviction at either limit, which `adopted/sunday fuzz rollover`
pins), rotation day 10.06 / 10.08 at the
observed times and at most 10.74 / 10.84 with the saves serialised, Sunday after a go.sum week 12.02 /
12.02. The daily main save of M1 is already inside the 8.72 GB demand.

How long a lost seed stays lost: the main and dev seeds are re-saved daily (main by its day key, dev by
its refresh); the main-seed saves ended 11:46 to 14:07 (2.35 hours apart) on the observed days, and the
worst gap between two saves is about 26.4 hours, so a lost seed is back after about 27 hours at most, an observed estimate: delayed or skipped runs can take longer.
The cost is cold feedback builds in that window (the main seed compile took 3.6 minutes in the measured
run). The same checks are selected, uncached, but a cold job can reach fast feedback's 220-second deadline before
they finish, and that is failed feedback, not only slower feedback. The daily
`cache-seed-tools` run (14:16 to 14:49) is not modelled.

Sunday after a go.sum week. Only the weekly `ci-main` writes the test, lint, generated, k8s-e2e and
fuzz entries, so on every Sunday after a week with a `go.mod` or `go.sum` change it saves about 3.3 GB at
once: module, test, lint, generated, k8s-e2e and fuzz entries, with the old ones restored and so freshly
accessed. That is the usual Sunday after such a week, not a rare one: 3 of the last 4 Sundays followed a
week with a change (the weeks ending 11-01, 11-08 and 11-15; not 11-22). The model evicts 7 live entries
at 10.00 GB and 5 at 10 GiB (peak 12.02 GB), both seeds survive, and the evicted entries are idle ones:
`buildx-dl-bin` (next Docker build), three CodeQL overlays, `codeql-dependencies` and, at 10.00 GB only,
`codeql-trap` (next CodeQL run on main) and `go-lintdriver-v2` (the weekly seed
saves it again on Monday, so lint runs without the driver cache until then). `ci-main` saves over its
run, not at one instant, and it was cancelled on 11-22, so the figure is a worst case. Its superseded
entries are removed by the existing prune on `workflow_run` of `ci-main`, so the two generations coexist
for the rest of the `ci-main` run after its last save and the time the prune takes to start (not
measured here).

What an eviction costs. An evicted entry is a cache miss and never drops a check from the selection: the job that
would have read it rebuilds from source. A job with a tight deadline, fast feedback above all, can run out of time
on that rebuild and fail before its checks complete. Only the weekly `ci-main` writes
`go-test-v2`, `go-lint-v2`, `go-generated-v2`, `go-k8s-e2e-v2` and `go-fuzz-v2`, so an evicted one of
those is missing until the next Sunday `ci-main`, up to six days, and the jobs that read it run cold in
the meantime. The others return sooner: `go-mod-v2` at the next race seed run, `go-race-v2` at the seed run
the next standalone prune dispatches (see "Race seed eviction" below), `go-lintdriver-v2` at its seed run, the pinned tools at the next job that pins them, CodeQL's
entries at its next run on main.

Race seed eviction. Only the merge-queue race shards, reliability race isolation and the daily seed's lookup
read `go-race-v2`, so it is the least recently used live entry for most of a day, and GitHub's eviction takes
it first when another writer pushes the total past the limit. On 2026-12-19 no prune or headroom run deleted
it (every delete is logged as `deleted <key> (<ref>)`, and none names it). The daily seed found it at 09:42
(run 50471739334, lookup only), and the race shards of queue run 50470503948 last restored it at 10:09. The
entries alive then summed to about 9.7 GB, so a single CodeQL save on main was enough to pass the limit. From
10:22 to 10:35 ten CodeQL runs on main started, one per merged commit, and each saved three
`codeql-overlay-base-database` entries of about 0.56 GB in total. The prunes that follow CodeQL queued 9 to 20
minutes, for a runner and behind each other in their concurrency group. At 10:44 one prune deleted five
superseded overlay generations (14 entries, about 2.5 GB), and more followed at 10:59, 11:10 and 11:19. The
race shards of queue run 50483369844 missed the same key at 12:06, and those of 50489721084 missed again at
13:04. The race seed used to come back only at the next daily run, which the cron fires hours late, so the
queue ran cold for about a day, at about 50 race job-minutes a queue run. CodeQL default setup writes those
entries, and no headroom job can size them, so the fix does not try to prevent every eviction. It shortens the
gap and reserves the refill instead:

* After its prune step, `ci-cache-prune.yml` checks for any `go-race-v2` entry on main. If none is left, it
  dispatches `cache-seed-race` on main, the run the cron would start. Prunes run after every CodeQL,
  `ci-main` and tool seed run on main, and hourly. The seed is back one prune and one seed run
  after the eviction: the seed job took 5 to 7 minutes on the observed days, plus the runner queue.
* The re-seed step runs only in the standalone prune (`github.workflow == 'cache-prune'`). A seed's own
  `workflow_call` prune skips it, so a lookup error cannot fail that seed's run after its save succeeded.
* It holds back while a race or lint seed run is queued or running, among each workflow's runs created in the
  last 31 days (GitHub re-runs a run only up to 30 days after it started). Such a run would lose its pending
  place in the shared `ci-cache-seed-writers` group, and a running one saves anyway. The writers are checked
  before the cache, so a seed cannot publish between the cache lookup and the dispatch. GitHub offers no way
  to reserve the group's place, so a seed run queued in the seconds between the listing and the dispatch can
  still be replaced; the next cron run recovers it. A count that is not a number fails
  the step instead of skipping it.
* `actions/cache/save` warns and succeeds when its upload fails, so the race seed looks its exact key up
  again after its saves and fails the run when the key is not there. A seed run that did not publish is a
  failed run, which the cooldown below sees.
* The race seed's headroom names its lane as `go-race-v2-<os>-<arch>-=800000000`. When the lane has no entry
  at all, the save reserves 0.8 GB (the 2026-12-18 seed was 762,747,939 bytes) instead of a warning that the
  save is unreserved. The headroom then deletes in its own order (older feedback seeds, pull-request entries,
  idle entries, then the least recently used entries that are not seeds), so the refill does not evict a
  newest seed the way GitHub's eviction would, as long as the headroom covers it (at most 100 deletes, a
  shortfall is a warning) and no other save lands during the compile. Raise the figure when the seed grows past it.

The re-seed step does not dispatch while the last finished `cache-seed-race` attempt failed within the last six
hours (a compile broken by a `go.mod` change, say, or a save that did not publish). The attempt is the completed
run updated last, so a rerun of an old run counts from when it failed. The step warns instead, so a broken seed costs one failed run per six
hours of prunes plus the cron run, not a runner at every prune. A runner-image bump leaves the old image's race entry
in place until the daily seed replaces it, and that entry counts as present. Confirm on hosted runs by
checking that the merge-group race shards log `Cache hit for` or `Cache restored from key: go-race-v2-` across
a whole day, and that any `no go-race-v2 entry on main` warning from the prune is followed by a
`cache-seed-race` run.

Cache footprint. The listing of 2026-12-20 held 32 entries and 10.27 GB, over the limit, before any new save (rows are rounded):

| Lane | GB | Writer |
| --- | --- | --- |
| `go-lintdriver-v2` | 2.52 | `cache-seed-lint`, weekly and per module change |
| `go-feedback-v2` (main 0.84, dev 0.84) | 1.68 | `cache-seed-feedback-backend` |
| `go-k8s-e2e-v2` | 1.41 | `ci-main`, weekly |
| `codeql-dependencies` | 0.89 | CodeQL default setup, main and pull requests that miss |
| `go-test-v2` | 0.78 | `ci-main`, weekly |
| `go-race-v2` | 0.76 | `cache-seed-race` |
| `codeql-overlay-base-database` | 0.56 | CodeQL default setup, every merge to main |
| `go-mod-v2` | 0.56 | `cache-seed-race`, `ci-main` |
| `go-fuzz-v2`, `pnpm-store-v2`, `go-generated-v2`, the rest | 1.13 | `ci-main` and the tool seeds |

Three changes at the source, each with its effect on the steady state:

| Change | Effect |
| --- | --- |
| The lint contexts compile with `-linkobj=` to the null device (`loaderGOFLAGS`, key marker `-exportonly`). The loaders read export data and never link, so the object code was dead weight | 1.30 to 0.49 GB (x0.37), measured on macOS arm64 with `tar \| zstd -3 --long=30` after the seed's own two commands. The hosted entry goes from 2.52 to about 0.94 GB if the ratio holds there (estimated). `TestVetDriverChangedPackages` keeps the feedback seed's flags, so that lane still reuses its seed |
| The race seed's headroom does nothing when main holds both keys | Nothing smaller, but live entries stay: on seven of the twelve days from 2026-12-10 to 12-21 it freed room for a save that did not happen. On 12-20 that was about 3 GB, `codeql-dependencies` and `go-k8s-e2e-v2` included |
| Main's `codeql-dependencies` entry is protected from the headroom, and the prune deletes a pull request's copy of an entry main holds | 0.9 GB for each pull request that missed. Of 221 pull-request runs from 2026-12-03 to 12-21, 13 missed and saved a copy; those from 12-09 to 12-17 followed a headroom delete of main's entry |

Expected steady state for the same set of entries: 10.27 GB before, about 8.7 GB after (estimated from the lint
ratio), which leaves about 1.3 GB under the limit. A new cache for the race shards has to fit in that together with
one overlay generation (0.56 GB) that waits for its prune.

CodeQL's default setup has no input to restore without saving, and this repository forbids a checked-in CodeQL
workflow, so the copies are prevented by keeping main's entry and pruned when they appear anyway.
When main later saves a new generation, a pull request that still has the old `go.sum` has lost its exact entry, like any
pull request that never saved a copy: its next CodeQL run starts from another entry or cold, and may save a copy again.

Residual: every merge to main saves about 0.56 GB of overlays before the prune removes the previous set, and
19 CodeQL runs started on main on 2026-12-19. A burst can still pass the limit for minutes; the re-seed above covers the
race entry then. Overlays can only be turned off for the whole repository (the `github-codeql-disable-overlay`
property), which would slow pull-request scans from about 4 to about 11 minutes. That is the owner's call and is not
done here.

Module cache. `go-mod-v2` has two writers, the daily `cache-seed-race` and the weekly `ci-main` run;
25 restores read it. Before the daily writer, a Monday eviction (the residual above) meant every restore
missed for about six days. Now the entry is lost until the next race seed run, under 27 hours: every job
downloads its modules from the proxy in that time (`go mod download` of the repository and the pinned
tools took 23 s wall on the loaded macOS host above, so a few seconds to a minute a job is the
estimated cost, not measured on a runner).

Removing the Monday instant for real would need the lint driver seed to delete the old week's entry
before it saves, with a cold lint cache until the new one lands; that is the owner's call and is not
done here. CodeQL's overlay and dependency entries are
written by default setup, so their prune is the `workflow_run` trigger on `CodeQL`; GitHub fires
`workflow_run` for that workflow by name, which is not checked here until the first run on main.

Delivery order. The dev refresh does nothing until the backmerge to dev: dev still has the old
main-only guard on the feedback seed, so a dispatched run on dev would not save. Every `go-mod-v2`
restore misses until a writer saves the new `cache/download` entry (the key is unchanged but the path
is part of the cache version); `ci-main` is dispatched by hand after the merge, and the daily race seed
saves it at its next run at the latest. The old whole-tree entries of the same key are the older ones
of their lane, so the prune removes them when the new entry saves.

Files live in [`.github/workflows/`](../../.github/workflows/). Display names may
differ from filenames. `ci.yml` and `matrix-performance.yml` are reusable graphs.

GitHub sorts its sidebar by display name, so a prefix groups each responsibility:

| Prefix | Meaning |
| --- | --- |
| `ci-`, `trusted-merge-ci` | Runs validation. `ci-advisory-` entries never block a merge. |
| `gate-` | Publishes merge admission. Runs no PR code. |
| `release-`, `nightly-`, `docs` | Publishes or accepts a release. |
| `security-` | Publishes the security feed (`security-feed`), or checks that installations still see it fresh (`security-feed-freshness`). |
| `perf-` | Measures performance. |
| `report-` | Writes comments and issues about other runs. |
| `tidy-`, `cache-seed-` | Housekeeping and compile cache writers. |

Do not rename `ci`, `ci-main`, `ci-dev`, `ci-feedback`, `trusted-merge-ci`,
`nightly-release` for tidiness. Source proof and release consumers match those
exact names, including on runs that already happened. CodeQL, Dependabot Updates and
Dependency Graph are provider entries that the repository cannot rename or remove.

Historical workflow entries can remain in GitHub even after source consolidation.

Scheduled triggers are best effort. Between 12 and 19 October 2026 GitHub
delivered each 15-minute control-plane schedule (`pr-gate`, `queue-gate`,
`check-retirement`) about seven times per 24 hours, and the 02:00 UTC nightly
started between 06:21 UTC
([run 39009622432](https://github.com/Hikyo-Org/Hikyo/actions/runs/39009622432))
and 08:39 UTC
([run 38370804480](https://github.com/Hikyo-Org/Hikyo/actions/runs/38370804480)).
Treat scheduled repair and cache seeding as hours-scale, not minutes-scale;
dispatch the workflow manually when a fresher result matters.
Between 16 October and 3 November 2026 the 15-minute `queue-gate` schedule ran
100 times in 17.7 days: gaps of 109 minutes at the shortest, 253 at the median
and 623 at the longest. A repair that waits for it is not a repair.
Other periods fare no better: between 18 and 22 December 2026 the ten-minute,
15-minute and hourly schedules measured ran about 3 to 10 hours apart.

The `gate-queue` sweep stays a backup on purpose. From 19 to 22 December its 16
scheduled runs unblocked no PR to `main`, because PR events, feedback results and each
push to `main`, which starts the same sweep, had settled the checks first.

## Automatic CI retry

`ci-auto-retry.yml` keeps one comment per PR (hidden marker `<!-- hikyo-ci-auto-retry enabled_by=<login> requeues=<n> -->`) with the checkbox "Automatically retry failed CI". It is posted on `pull_request_target` (opened, reopened, synchronize) when absent and never rewritten by that path; run the workflow manually with `pr_number` (or empty for every open PR) to backfill.

- **Who may toggle:** ticking is honored only when the editor has `admin`, `maintain` or `write` permission (the `collaborators/<login>/permission` check `perf-control` uses). Otherwise the box is reverted. The comment shows "Enabled by @login"; unticking disables. Only the hidden state authorizes retries, so an unverified tick does nothing.
- **Reruns:** a failed `pull_request` run of `ci-feedback` or `ci-advisory` (the caller of the reusable `ci-golangci`, `ci-invariants` and sibling workflows, which produce no runs of their own; `rerun-failed-jobs` reruns only its failed called jobs) gets `rerun-failed-jobs` when the PR is open, the run's head is the PR's current head, and `run_attempt` is below 3 (two retries). Cancelled runs and `perf-pr` are ignored; the `gate-*` workflows keep `ci-queue-retry.yml`. A first job, `locate`, finds the opted-in PR (a fork's by head owner and branch, checked on repository ID and SHA), so the rerun job shares the concurrency group of that PR's comment writers.
- **Requeue:** `ci-auto-requeue.yml` runs on `pull_request_target: dequeued`. It cannot hang off the failed `trusted-merge-ci` run: that run completes about a minute before GitHub ejects the PR, which waits for `ci-queue-required`. It queries the PR timeline and requeues only when the PR's latest merge-queue event (add or removal) is a `RemovedFromMergeQueueEvent` with reason `failed_checks`, so a lagging read that still shows an older removal is not trusted (GitHub's record, not the webhook's undocumented `reason`), so a maintainer's manual dequeue or a merge is never undone. It enqueues exactly the head the event carries (`expectedHeadOid`) and, when the live head differs, logs that and does nothing. It also requires the PR to be open, unmerged, not currently queued, and fewer than two requeues recorded. The slot is written to the comment before the enqueue, so a failed comment write cannot leave an enqueue uncounted, and a failed enqueue still uses its slot. GitHub starts no `merge_group` run for an entry enqueued with `GITHUB_TOKEN`, so only the enqueue uses a token from a dedicated GitHub App (variable `CI_RETRY_APP_CLIENT_ID`, secret `CI_RETRY_APP_PRIVATE_KEY` in the `ci-retry-app` environment, which only `main` and `dev` may deploy from; repository permissions Contents and Pull requests read and write, and allowed by main's ruleset to merge). Without the app the job fails and writes "no merge-queue app token" into the comment without using a requeue slot; if GitHub refuses the enqueue the error is written the same way and the slot stays used; a failed token mint is non-fatal so it cannot fail every PR's dequeue. The comment logs the removal and run; a re-run of the job acts on no other removal.
- **State line:** only the toggle path changes `enabled_by` and only the bot changes `requeues`; if an editor rewrites the hidden line, the toggle restores the previous one and logs "State line restored".
- **Dev PRs:** `pull_request_target` runs the base branch's workflow file, so PRs into `dev` get the comment (and the requeue) only once `dev` carries these workflows (the main-to-dev merge-back); until then use the manual backfill, which also runs from main.
- **Reserve:** the jobs, except the one that handles the checkbox, defer below the API reserve (see "API reserve for merge-queue groups"). A deferral is dropped, not replayed: a deferred rerun or requeue does not happen. The checkbox is always handled, because a dropped untick would leave the authorization in force. The manual backfill re-checks the reserve before each PR and stops when it runs out. A re-run of an old toggle run judges the live box, not the old event; only when that event had changed the hidden state line does it restore the line from before that edit. The gates answer the callbacks of an automatic rerun like those of any other rerun, so its result reaches the required check without another step.
- **Status:** the comment keeps the last five actions. Writes re-read the comment and recompute if a user edited it meanwhile; a tiny window between that read and the write remains. A job reads at most 1,000 comments, and the backfill at most 1,000 open PRs; past that the backfill fails visibly, and so does a job that has not found its comment. One run deletes at most 10 duplicate comments.

## Coverage and trust rules

Fast feedback selects inexpensive checks and reports a verdict for each distinct
pushed head. It does not run every integration, race, or fuzz test. Changed Go
files must pass gofmt (`go-format`) and goimports grouping (`go-imports`, the
same `scripts/ci/check-go-imports.sh` that `preflight` runs on the whole tree and
the pre-push hook runs on a push's changed files). Go feedback
compiles changed package owners, without a reverse-importer scan; a completely
deleted package can leave broken imports that only full validation exposes.
A change to a `.go` file outside `desktop/`, a nested module, also runs the invariant 12 cache sweep
(`cache-sweep`, Go lane, application scope) when the sweep's file exists at the PR's merge base: `go test internal/isolation/cache_discipline_test.go`, that
file alone, so an unregistered cache-shaped declaration fails required admission
before the PR is enqueued. The file must stay self-contained.
The runner timeout includes checkout, dependency setup, and execution. A timeout
is failed feedback, not proof of a completed check. Shared hosted runner queue
capacity prevents a universal five-minute promise without measured capacity.

The `docs-impact` feedback check (Go lane, application scope) fails a PR that
changes `internal/cli/testdata/help.txt`, `api/openapi.yaml` or
`internal/config/variables.go` without changing user docs under
`docs/site/src/content/docs/` or `docs/operations/`. A `Docs-Impact: none -
<reason>` trailer in the final trailer block of a non-merge commit in the PR
range opts out. On failure, the check names the page that usually needs the
update. Feedback tooling comes from the PR's integration merge, so the check
applies to a PR once the check is on that PR's base branch.

The `docs-impact` check also covers the desktop shell: a change to
`desktop/internal/shell/shellroutes.go` (the `/__shell` routes) or
`desktop/main_darwin.go` (the launch environment) needs a change to
`docs/spec/desktop-shell-protocol.md` or `desktop/README.md`, or the same opt-out
trailer. User docs under `docs/site/src/content/docs/` also satisfy it.

`scripts/ci/check-self-config-report.sh` regenerates the self-configuration
inventory and report and fails when `build.mjs` throws (a server input without a
row in `server-variable-coverage.json`), when a committed output is stale, or when
the report directory has untracked files. It runs as the `self-config-report`
feedback check (Go lane, application scope, applying once it is on the PR's base
branch) and as a `preflight` step of `ci.yml` under the `generated` plan key.
Feedback selects nothing on a `main` to `dev` backmerge. Dev's 11 extra server
inputs (`HIKYO_ADMIN_LOOPBACK_IS_HOST`, `HIKYO_ADMIN_PUBLIC_CHANNEL`,
`HIKYO_PQ_EVIDENCE_DIR`, `HIKYO_PQ_ROOT_FILE`, `HIKYO_PQ_ROOT_SHA256`,
`HIKYO_RELEASE_APPROVED_SHA256`, `HIKYO_RELEASE_TRUST`, `HIKYO_TLS_PQ_CERT_FILE`,
`HIKYO_TLS_PQ_KEY_FILE`, `HIKYO_UPGRADE_REVOCATION_CHECK`,
`HIKYO_UPGRADE_REVOCATION_URL`) are already on dev, and the backmerge brings this
check to it. The backmerge into dev must carry a coverage row for each of them, or
`ci-dev` turns red after it merges.

### Docs-only dev pushes

`ci-dev` runs only `changes`, `preflight`, `docs` and `ci-required` when every change
since the last complete green `ci-dev` run is documentation
([cut 6](../adr/ci-coverage-cuts.md)). `scripts/ci/plan-merge-group.sh` decides, with the
same path rule as the merge queue, and the `changes` job summary gives the reason. The
plan stays full when the newest earlier verdict is red or unfinished, when the API
fails, when code sits in a superseded push, or when a document was deleted or renamed.

A narrowed run is green but is not source proof: promotion uses the last complete run.
To prove a docs commit itself, choose **Re-run all jobs** on its `ci-dev` run, or run
`gh run rerun RUN_ID --repo Hikyo-Org/Hikyo`. A rerun of all jobs is always full.

When any test or script outside the `docs` job starts reading a document, add that path to the executable
documents in `scripts/ci/classify-changed-paths.sh`, or a docs-only push skips the test.

### Dev runs wait for main's queue

All workflows share 20 concurrent GitHub-hosted jobs, and a merge-queue run beside a dev run
takes about a third longer than one that has them to itself. No pull request waits on a dev
run. So a full `ci-dev` or `ci-dev-race` run waits in its `changes` job, before any other job
starts, while main's merge queue is testing an entry.

- **Signal:** GitHub creates a `gh-readonly-queue/main/*` branch one or two seconds before
  each queue run and deletes it one to three minutes after the run ends. `git ls-remote`
  reads it every 30 seconds, which spends none of the shared API requests.
- **It only delays.** The run starts anyway after about 45 minutes, or after three unreadable
  answers in a row. Nothing is cancelled, so source proof works as before.
- **Cost:** one runner while waiting, and a later dev result. A newer push stays pending behind
  a waiting run as behind any other, docs-only pushes included, and can then wait itself.
- **Not covered:** a dev run that already started keeps its runners when a queue run begins.
  Between two queue entries the branch can be missing for a minute or two; a dev run that
  looks at that moment starts and runs beside the next entry.
- **To skip the wait,** for example before a promotion: cancel waiting `ci-dev` runs until the
  newest one is the one that waits, cancel that too, then choose **Re-run all jobs** on it. A
  rerun never waits. Rerunning an older run can replace the pending run of a newer push.

A docs-only plan, merge groups, `ci-main` and releases skip the wait.

### Promotions with a proven tree

A nightly promotion whose merge-group tree is exactly the tree of the dev commit it
promotes reuses that commit's complete `ci-dev` run
([cut 7](../adr/ci-coverage-cuts.md)). The queue then runs only `changes`, `preflight`,
`analysis_shards`, the race shards, `supply-chain-checks`, the three `web-go` jobs (for a
fresh vulnerability scan of the shipped binary) and `ci-required`. The `changes`
job summary shows `Mode: promotion` and the `ci-dev` run; when a promotion stays full, the
log of its `Classify changed paths` step gives the reason.

The nightly and stable source proof of such a commit combines both runs, so it fails if
the `ci-dev` run is rerun and is not green, or if either run is rerun during the proof. A
green rerun of all jobs of that `ci-dev` run restores the proof. So does a full `ci-main`
run, but only while the commit is still main's tip, because `ci-main` always tests the tip.
To force the full queue graph, add the `ci:full` label before its queue run starts.

A job whose dev result is reused must not do less on a dev push than in the queue.
`scripts/ci/promotion_reuse_test.go` fails when such a job depends on the event or the
queue base, or when a new program reads GitHub's event variables.

Each proof reads the API 41 times and runs in `changes` and in `ci-required`, so a narrowed
promotion adds about 84 reads to its merge group. They come from the requests reserved for
merge-group jobs and are not in the sizing table under "API reserve for merge-queue
groups". Both proofs in main's worst derived hour would take it from about 1,390 to 1,474
requests, under the accepted 1,488 before the file-list pagination that section adds. Any
other PR whose merge-group tree equals its head adds one read per planner run. The nightly
or stable proof of a narrowed promotion reads the API 73 times instead of 35. Those 38 extra
reads in the same hour would make it 1,512, 24 over that figure because of [auto-retry](#automatic-ci-retry). The table has no row
for an ordinary proof either, so its 35 reads come on top, as they did before promotions
reused anything. `TestReleaseProofReadsArePinned` counts them on fixtures.

### Merge groups that race only affected packages

A merge group that changes only `scripts/`, `.github/`, docs and root Markdown files runs
every Go test without the race detector and races only the packages under `scripts/` whose
code or embedded files the change reaches ([cut 8](../adr/ci-coverage-cuts.md)). A test that
reads a changed file while it runs is not raced for that. The other domains run in full. The
`changes` job summary shows `Mode: affected`. When race stays full, the log of its `Classify
changed paths` step gives the reason.

The plan of such a group has `race: false`, so `test_core` and `test_core_serial` run the
plain tests that a fully raced merge group skips. `changes` passes the packages to race as
`race_packages`; the race shards run when either is set, and `analysis_shards` plans as few
of them as the budget allows. Source proof knows a full race run by its last shard, so a
narrowed one always has fewer. A new script that decides what a merge group runs, or that
source proof depends on, must be added to `ci_only` in `scripts/ci/plan-merge-group.sh`, so
that changing it keeps the full plan. A test does this check for the scripts that the race
shards run.

A stable release refuses such a commit (see below). The nightly source proof also needs the
queue runs of its bases, back to one that raced everything (`race_commit` in the receipt).
If that one is a [promotion with a proven tree](#promotions-with-a-proven-tree), it needs
the promotion's `ci-dev` run too, and what that section says about it applies. If a queue
run, or a later `ci-main` run on such a base, is red, run full `ci-main` while the landed
commit is still the tip of `main`, or choose **Re-run all jobs** on the red run. Rerunning
only the failed jobs of a narrowed run stays red after the merge. The proof selects every
queue run again at its end, so a rerun that starts before then refuses it. A `ci-main` run
that turns red on the base while the merge group runs fails its `ci-required`; queue the
pull request again to get the full plan. To force the full queue graph, add the `ci:full`
label before its queue run starts.

The plan reads the API up to 6 times, before retries, and runs in `changes` and in
`ci-required`, so a narrowed merge group adds up to 12 reads. Two groups with three attempts
each add 72 to main's worst derived hour of about 1,390. A source proof reads the API 65
times for one narrowed run and 29 times more for each further one, and 38 times more again
when the chain ends at a narrowed promotion (or once more when it ends at a `ci-main` run). With one such proof in that same hour:

| Narrowed runs in a row | The chain ends at a full run | It ends at a narrowed promotion |
| --- | --- | --- |
| 1 | 1,527 | 1,565 |
| 2 | 1,556 | 1,594 |
| 5, the most | 1,643 | 1,681 |

The owner accepted a calculated worst hour of 1,657 requests on 2026-12-25, and of 1,681 on
2026-12-26 for [opt-in auto-retry](#automatic-ci-retry), which adds 24 (#2028). It covers a
nightly, which makes one such proof. It includes all 219 reads of the longest proof, so also
the 35 that any release proof makes, which the 1,488 accepted before leaves out. Like the
1,390, it is before file-list pagination, and it counts no promotion merge group in the same
hour. It also leaves out what a nightly requests besides its proof: about 440, mostly to
download the files of earlier nightlies, which the earlier figures left out too. When the
requests run out, a proof or a merge group fails; none passes without its evidence.
`TestReserveSizingIsPinnedAndDocumented` keeps the sum at or under 1,681, and the tests of
`source-proof` pin the reads on fixtures.

A stable release accepts only a commit whose own run raced every package:
`require-green-main.sh`, which every stable path uses, passes `--full-race`, and so does the
proof that `release.yml` keeps. A tag names one commit for good, and the lost run of an
earlier commit could leave it without proof. If the queue run was narrowed, run full `ci-main`
on the commit while it is main's tip ([release guide](../release/online-signing.md)). The owner
accepted this rule on 2026-12-25; the question did not name the figures below.

`release.yml` makes the main proof four times and the macOS proof three times within an hour.
A macOS proof reads the API at most 24 times, 2 more for each macOS run of the commit and 2
more for each attempt of every such run. A daily run that it passes over because it had no
verdict costs another 2 for each attempt, and a run that still waits for a Mac another 2. It
lists the runs of a year, scheduled and dispatched ones apart, so each further 100 of either
kind add 2 more:

| macOS runs of the commit | Reads of the release | Calculated worst hour | If it followed chains |
| --- | --- | --- | --- |
| One pass | 4 x 73 + 3 x 28 = 376 | 1,838 | 2,422 |
| One pass, then one daily run without a verdict | 4 x 73 + 3 x 34 = 394 | 1,856 | 2,440 |
| The same two runs, each [retried](#missing-macs) up to attempt 3 | 4 x 73 + 3 x 46 = 430 | 1,892 | 2,476 |

Each further daily run without a verdict adds 18, or 42 with three attempts, and nothing limits
how many there are. These figures leave out about 180 other requests of a stable release, and
those of `ci-macos-retry.yml`: up to 20 for a scheduled sweep, which does not start near the
API reserve.

### Desktop shell (macOS)

`desktop/` is a nested Go module (the Wails shell, #1215). Wails, cgo and WebKit
must never reach the root build, so the root lanes and the root module never load it; they cannot
(`go list ./desktop/...` from the root is an error) and `golangci-lint-new.sh`
lints it from inside `desktop/` instead.

**Owner decision 2026-11-25** ([ci-coverage-cuts ADR](../adr/ci-coverage-cuts.md)):
desktop validation is not part of `ci.yml`, so it gates neither `ci-dev` nor the
merge queue. The `macos-15` job was not acquired in 5 of 21 `ci-dev` attempts and kept
dev red. `nightly-desktop.yml` owns it instead, daily at 03:41 UTC or by manual
dispatch on main. Dev code runs only in dev's cache scope (#1605): the main run tests
main, and its `dev-run` job dispatches the same file on dev (`actions: write`, no
checkout) and waits for that run through the API. A dispatched run sends no event to
`ci-macos-retry.yml`, so `dev-run` reruns a dev run whose Mac never arrived itself,
up to attempt 3. A failed poll is retried; 15 in a row fail the job.

1. A `heads` job pins the dev and main commits and picks each leg's runner: `macos-15`
   (paid minutes) where `desktop/go.mod` exists at that commit, `ubuntu-latest` where
   it does not (main before promotion), so a boundary-only leg cannot fail on macOS
   capacity. Attempt 3 of a macOS leg uses Blacksmith ([Missing Macs](#missing-macs)). `desktop-dev` (dev-ref run only) and `desktop-main` (main-ref run only) each check out their exact commit, with
   no cache restored or written and `CGO_CFLAGS` and `CGO_LDFLAGS` set to
   `-mmacosx-version-min=13.0`. A leg step fails when the module exists on a
   non-macOS runner.
2. Each runs `scripts/ci/check-desktop-deps.sh`. It keeps Wails and its platform
   bindings out of the root `go.mod` and `go.sum` and refuses a `go.work` or a root
   requirement on `desktop/`. Where `desktop/` exists it also requires `replace
   github.com/Hikyo-Org/hikyo => ../` in `desktop/go.mod`, and its third check keeps
   `feedback-plan.sh` honest: every root package that `desktop/` compiles must select
   the `desktop-compile` fast-feedback check.
3. Where `desktop/go.mod` exists: `go test -race ./...`, a `-tags probe` build, a
   release build, and the driven WKWebView lane, `go run ./probes/driven`, which
   opens the probe shell against a fake instance (Playwright cannot drive WKWebView).
   Main before the shell lands runs only step 2, on Linux, so until promotion brings
   the module to main, the main leg covers only the boundary check.
4. A `report` job in the main run runs with `issues: write` and `actions: read` only, no checkout and no repository code.
   When either leg is not `success` (a runner that is never acquired is reported as
   `cancelled`), it looks the issue up by the `ci-nightly-desktop` label plus an exact title, marker and
   bot-author match, then opens or comments on the one issue titled `ci: nightly desktop
   validation failing` with the run link and each branch's head SHA and result, then
   fails, so the run stays red. It runs only on main, and takes dev's result from `dev-run`. A later green night closes the issue with a comment, but only from the newest
   nightly run on main: a re-run of an older run reuses its attempt's results and must not
   close an issue a newer red night keeps open (one `gh run list` read per closing issue).
   A `shim` job (no checkout, API reads only) checks whether the former desktop-removal
   shim in `ci.yml` is dead. The shim was removed (#1595), so on a main head without it
   the job reports `gone`, which is healthy. While a shim was present, the report kept its
   own issue, `ci: desktop-removal shim check (#1595)` (label
   `ci-desktop-removal-shim`), opened, with the actual state in its body, when the shim is dead or its check cannot
   read a file, and closed once it is healthy. The desktop issue follows only the two legs, so
   a dead shim never hides a desktop failure; either failing keeps the run red.
   Each night costs two issue-list calls, plus one write per issue when its failure
   repeats (a comment) or it closes, and two when it is first opened (the label, then
   the issue). Closing adds one `gh run list` read per issue closed, up to 2 a night.
5. Lint is advisory, like the root ratchet, and the root `golangci` names must stay
   out of `ci.yml`: `ci-advisory-golangci-desktop` runs the pinned `golangci-lint`
   over the whole module on macOS, and `golangci-lint-new.sh` lints `desktop/` from
   inside it, new code and then the strict rules on the whole module, for the
   pre-push hook and `ci-advisory-golangci`.

Nothing requires `nightly-desktop`, and `nightly-promote` and `nightly-release` read
none of its results. A red night therefore does not stop promotion or publication; it
only keeps the issue open. Desktop edits select no `ci.yml` job: `desktop/*` is a
known path with an empty plan, so a desktop-only PR gets an empty plan, and the
root packages it imports select only their own domains. A root `go.mod` or `go.sum` change, a workflow change and every unknown path
still select the full plan. Fast feedback keeps `desktop/` out of the root compile
(`go-compile`) and compiles it with its own `desktop-compile` check, `go -C desktop
test -c`, only where `desktop/go.mod` exists; that Ubuntu check stays on the PR
admission path. A change to either module's `go.mod` or `go.sum` also selects
`go-mod-tidy`, which runs `go mod tidy -diff` at the root and in `desktop/` (#1599). `dependabot-desktop-tidy` adds the desktop tidy that root Dependabot bumps miss (#1962). The frozen conservation baseline is exact again: `desktop` is not a
domain.

Every merge group selects all domains from the trusted
[job registry](../../scripts/ci/ci-job-registry.json), using the immutable current
base's [classifier](../../scripts/ci/classify-changed-paths.sh). All previous test,
race, fuzz, web, integration, docs, native-floor, supply-chain, and release
snapshot checks remain mandatory, except the owner-approved
[coverage cuts](../adr/ci-coverage-cuts.md) that each name what they give up. The
frozen conservation baseline rejects removed or weakened execution; exact additive demo and benchmark steps are
checked separately. Benchmark smoke exercises every benchmark in the same five
packages once, inside `test_core`; a failure fails that required job.
`internal/app` and `internal/lint` (database drops and cross-platform compiler
loads that must not contend with the concurrent package pool) run alone, app
then lint, in the parallel required job `test_core_serial` via
`scripts/ci/test-core-packages.sh serial`; `test_core` runs every other package.
In a merge group `test_core_serial` fans out into the lanes `app`, `packaged` and
`lint` (jobs `test_core_serial (app)`, `(packaged)` and `(lint)`), and `k8s-e2e` into
`operator`, `chart` and `replacements`; elsewhere each runs once, as `serial` and
`all`. PostgreSQL starts in every lane but `lint`, and only `serial` and `lint` read
the lint-driver cache. A merge group that races every package (every full one) runs only the
`lint` lane and skips `test_core`'s non-race package pool, because its race shards
run those packages, `internal/app` included, against the same PostgreSQL setup.
`internal/lint` is not raced (`raceExcluded` in the shard planner), so its lane
stays. Dev pushes plan no race and merge groups can
[race only some packages](#merge-groups-that-race-only-affected-packages), so they keep both runs
([coverage cuts](../adr/ci-coverage-cuts.md), cut 2). Source proof accepts a queue
run in either shape; one with only one of the two `internal/app` lanes is incomplete.
Each of the two `internal/app` invocations in that job has Go's 10 m package
alarm. A slow `internal/app` test therefore calls `t.Parallel()` when it shares
no process state that another test can change. A parallel test may touch a
process-wide setting only if the setting is safe to write concurrently and every
parallel test writes the same value. The one known case is `Boot`, which calls
`debug.SetMemoryLimit` with a value derived from the container memory limit when
`GOMEMLIMIT` is unset. A test that sets the environment, the working directory,
the default logger or a package variable stays sequential. So does a test that:

- holds a sub-second or otherwise short lease or deadline against the shared
  database, or asserts within a short wall-clock bound;
- listens again on a port it released;
- asserts on a process-wide counter or setting, such as `remotefetch.Dials()` or
  the memory limit.

Go finishes every sequential test before any parallel one resumes, so the two
kinds do not overlap.

In `internal/isolation`, `forEngines` and `forDistinctEngines` call `t.Parallel()`
for a top-level test, so such a test must not call it again. A test that calls them
from its own subtests calls `t.Parallel()` itself. The rules above decide which
tests call `forEnginesSequential` instead. There they also cover a test that:

- installs a query, mutation or SCIM phase observer, or reads
  `remotefetch.Dials()` or a shared counting SQLite driver;
- asserts refusal accounting, whose budget (`service.RefusalDeadline`) is 100 ms;
- must see a lock wait or a scheduler step within a few seconds.

Every fixture owns its PostgreSQL database, but `pg_locks` and `pg_stat_activity`
cover the whole server. A parallel test filters them on its own database or on a
known process ID.

The trusted queue publisher binds repository, merge-group workflow, run, attempt,
exact group head, and live main. PR-controlled artifacts are not executable policy. Workflow byte identity normally matches trusted
main; the existing explicit exact-head workflow-change approval policy remains
the sole exception. Revoked or stale approval does not authorize a later head.
An admission result is neither source review nor full merge proof. Author vouching (every PR, writers and bots included) and
GitHub's fork-run approval remain separate admission boundaries. `ci-feedback`, `ci-advisory` and `pr-benchmark` carry no author condition: a contributor run that starts is still refused by the gates when the author is not vouched.

GitHub branch rules match a required check name and, when configured, its app;
they do not identify the producer workflow. The generic GitHub Actions app is
shared by workflows. The controller's source/provenance checks do not establish
stronger platform enforcement against another workflow publishing a same-name
check. Maintainers must inspect the exact trusted publisher and merge-group
provenance before merging; this existing platform limit is not solved by the
split. The controller refuses a conflicting native same-name check, leaves it
untouched, and creates its own queued barrier. That barrier is not a guarantee
of GitHub's behavior for ambiguous same-name checks.

Main-push publication and security checks retain their triggers. Full main
validation is manual recovery plus a weekly cache-writing run. Stable releases
and nightlies reuse exact-commit full source proof; a nightly is built from main,
never from dev. Preserve pins, signatures, cache
ownership, native runners, budget admission, and protected publication.

## Build input cross-checks

DEC-26 in the [post-quantum register](../adr/post-quantum-migration.md) assumes
that a classical signer, including the Go checksum database, can be forged.
Existing `go.sum` SHA-256 pins still hold. Two checks cover what they do not.

### Module origins

[`verify-module-origins.sh`](../../scripts/ci/verify-module-origins.sh)
`BASE_COMMIT` collects the lines that any tracked `go.sum` has and no `go.sum` at
the base had. For each it runs `go mod download` from an empty directory with a
fresh module cache, `GOPROXY=direct`, `GOSUMDB=off`, no Git global or system
config and an allowlisted environment (`env -i`), so `GIT_*`, proxy and CA
variables never reach `go` or Git, and requires the origin's `h1:` hash to equal
the pin. A host that reaches the network only through `HTTPS_PROXY` therefore
fails the check closed. A mismatch, a malformed line, a
`go.sum` that is not a regular file (in the working tree or at either commit) or
an origin that stays unreachable after three attempts fails the run.

`GOPROXY=direct` alone does not guarantee a VCS origin: a `go-import` meta tag
with VCS `mod` sends `go` to whatever module proxy it names (`lookupDirect` in
`cmd/go/internal/modfetch`), and `GOVCS` always allows that. The `Origin` field of
`go mod download -json` cannot show it, because for such a fetch it is the
proxy's own `.info` answer. The check therefore runs `go` with `-x` and refuses
any logged module protocol request (`# get .../@v/...` or `.../@latest`). `go`
rejects `file` repository roots in meta tags, so every such proxy is reached over
a logged HTTP request. `module_proxy_test.go` pins that log line against the real
toolchain.

| Where | Base | Effect |
| --- | --- | --- |
| `ci-advisory-module-origins`, PRs changing `go.mod` or `go.sum` | PR merge commit's first parent | Visible on the PR, including dev feature PRs. Not required. |
| `supply-chain-checks` in `ci`, merge group only | merge group base | Blocks the queue. Runs directly after `setup-go`, using the base commit's copy of the script. A candidate that changes only the script is judged by the base copy; edits to `ci.yml` or the path classifier are caught only by review. |

It is outside `ci-feedback` because origin clones are slow: a 12-update
Dependabot group (50 new pins) took over seven minutes locally. Neither place
restores or saves a cache.

Reproduce locally with `./scripts/ci/verify-module-origins.sh origin/dev`. A
mismatch means the origin and the pin disagree. Treat it as an incident, not a
flake: a moved upstream tag and a forged checksum database answer look the same
until someone compares the source. Do not replace the pin to make the check pass.

Limits: the check trusts the origin host's TLS, which is also classical, so it
needs an attacker to forge two independent parties instead of one. It does not
review the code. It does not cover the Go toolchain download (only the stable
rebuild pins that), npm packages, container images, or Go tools run by
`go run module@version` from `scripts/ci/go-tool-modules.txt`, which have no
`go.sum`. `desktop/go.mod` and
`desktop/go.sum` select `supply-chain-checks` for this purpose only; no root
lane builds the desktop module.

### Independent release rebuild

`release` job `rebuild-verify` runs on its own runner after `build-artifacts`. It
checks out the tag again, rebuilds the embedded WebUI, rederives the release
candidate and compatibility declaration (both digests must equal the publisher's),
and runs the same pinned GoReleaser recipe. It restores no cache and downloads no
artifact. All six archives and eight native packages must be byte-identical.
`apple-sign` waits for it and compares the unsigned Darwin archives before it
imports the signing identity. `build-signed-draft` requires the Linux and Windows
archives, native packages and installer verifiers to match before it publishes
the image or chart or signs anything. `desktop-draft` waits for it too, although
the desktop app itself is not rebuilt.

It does not use `setup-go` or the module proxy.
[`install-pinned-go.sh`](../../scripts/ci/install-pinned-go.sh) installs the
`go.mod` toolchain from `scripts/ci/pinned-tools/go-linux-amd64.pin`, only when
go.dev's published checksum and the downloaded archive both match the pin. It then
runs [`prefetch-release-modules.sh`](../../scripts/ci/prefetch-release-modules.sh),
which fetches the modules of the release packages for every released platform into
an empty `GOMODCACHE=$RUNNER_TEMP/modcache` with `GOPROXY=direct` and
`GOSUMDB=off` under the same allowlisted environment, and refuses a `mod` origin
the same way the module origin check does. Every later step runs with `GOPROXY=off`, so a module the prefetch missed
fails the build instead of being fetched unchecked. A new `go run` package or
release platform in the rebuild must be added to the prefetch. `go.sum` and
`-mod=readonly` still enforce the pins. A Go version bump must update the pin in
the same change. An origin that is unreachable fails the rebuild (the prefetch
prints the fetch error and the build then stops on `GOPROXY=off`); rerun the
failed jobs once it answers. An origin that no longer serves a pinned version
blocks the release until the owner decides how to treat that module.

Reproducibility inputs: the `go.mod` Go version, `.nvmrc`, the pnpm lockfiles,
GoReleaser `v2.17.1`, `-trimpath`, and the commit timestamp for binary, archive
and package times. `.goreleaser.yaml` also fixes archive owners and modes and the
RPM build host. Go's build ID is derived from content, so it needs no override.

On a mismatch the release stops before signing. Find the nondeterminism (compare
the two jobs' digest lists, then rebuild twice locally from separate clones) or
treat the publisher runner as compromised. Never drop an artifact from the list.

Not covered: signed and notarized macOS archives and disk images (the unsigned
Darwin archives are compared, the signature step is not repeatable), the desktop
app, SBOMs, the container image and the Helm chart. Both runners use
the same hosted image family, and these inputs are not independent: Node, the
GoReleaser binary, pnpm via Corepack, the npm packages and the PostgreSQL image.
`build-artifacts` takes its Go toolchain from `setup-go` and its modules from the
proxy; only the rebuild's copies are pinned and origin-fetched, and both go.dev
and the origins are reached over classical TLS. The rebuild therefore detects a
tampered or nondeterministic build, not a compromised shared input.

`nightly-release` job `rebuild-verify` repeats the byte comparison for all 14
nightly artifacts, with the same pinned toolchain and origin-fetched modules, to
collect cross-runner evidence between stable releases. It is advisory: no job
needs it, so a mismatch turns the run red and annotates it while publication
continues. It is less independent than the stable rebuild, because it downloads
the publisher's retained inputs, builds with the publisher's compatibility
declaration (which depends on authenticated predecessor releases and is checked
against the publisher's digest) and compares with the publisher's unsigned
`dist`. Investigate a red nightly rebuild before the next stable tag.

## Supply-chain fixture inputs

The `supply-chain-checks` fixtures run in PR CI only when a diff touches an exact input (`scripts/ci/supply-chain-fixture-inputs.txt`). #1608 lowers how often that happens by making fixtures read less, never by loosening the trigger. A file stays an input when a fixture exists to validate that real file.

Rate window, used for every rate of this kind in the repository's docs (the 2026-11-26 figures of the dated exception predate it and use their own): the first-parent commits of `origin/dev` and `origin/main` committed from 2026-10-10 00:00 UTC through 2026-12-09 23:59:59 UTC (61 days, both ends included), merges and direct commits alike (dev 435 at `465c2320e`, main 257 at `dae862c7b`); a commit counts when `git diff --name-only <commit>^1 <commit>` contains a path equal to a list entry or under an entry ending in `/`. No script produces it. Because direct commits count, every figure in this window is a first-parent commit rate, not a merge rate.

| Input | Fixture that named it | Reads the real file? | Dev | Main | Result |
| --- | --- | --- | --- | --- | --- |
| `api/openapi.yaml` | `check-api-freeze_test.sh`, `check-api-freeze.sh` | No: the fixture clones the repository and overwrites the spec with its own `base.yaml` and `revised.yaml` before any run; the script names the real file as its production default | 40 | 18 | removed |
| `api/parity.yaml` | `check-parity-issues.sh` | No: the fixture always passes its own registry; the real file is the unused default | 22 | 10 | removed |
| `CONTRIBUTING.md` | `report-dco.sh` | No: a link inside the comment text the script posts | 18 | 16 | removed |
| `clients/ts/package.json`, `scripts/mcp-conformance/package.json`, `k8s-native-registry.sh`, `unattended-*.sh`, `unattended-kind-render.py` | `install-corepack.sh`, `k8s-e2e.sh` | No: `k8s-e2e.sh` is reached only as data of the classifier fixture, and no step, derived script or selected Go test runs it or `install-corepack.sh`, so the job reads neither body | 3 + 3 | 2 + 3 | removed (the first #1608 pass removed them, the re-review restored them through a walk of executed scripts, the single mention rule removes them again) |
| `web/package.json`, `docs/site/package.json` | `check-cache-policy_test.sh` | Yes: compares the real `@playwright/test` pins with the workflow image digest | 13, 10 | 12, 9 | kept: the fixture validates these files |
| `web/e2e/fixtures/instance.ts`, `mail.ts` | `check-build-artifact-reuse_test.sh` | Yes: requires the real fixtures to read the binary env vars | 10 | 9 | kept: validates the real files |
| `go.mod`, `go.sum` | every `go test` step, `go run` in `check-api-freeze_test.sh` | Yes: dependency changes alter what compiles and passes | 34, 31 | 18, 16 | kept: no fixture can compile against a copy |
| `.github/workflows/` (all 52 files, one directory entry) | the workflow-policy Go tests (`TestPullRequestTargetCannotReachValidationGraph` globs every `*.yml`, the glob names `ci-dev-gate.yml`) and `check-*_test.sh` | Yes: they parse and assert on the real workflows | any workflow 81, `ci.yml` 36, `nightly.yml` 19, `release.yml` 18, others fewer | any workflow 93, `ci.yml` 44, `nightly.yml` 20, `release.yml` 19, others fewer | kept: they exist to validate the workflows; the entry covers every workflow because the derivation finds each one read by a selected test (earlier lists named 16 of the 52) |

`supplyChainNamedNotRead` (`supply_chain_inputs_test.go`) lists the four scripts and the paths they name without a fixture reading them, and `supplyChainTextOnly` holds `verify-docs.sh`, `k8s-e2e.sh` and `install-corepack.sh`. `TestSupplyChainExemptionsHoldStructurally` checks the fact behind each entry (every `$checker` call passes a registry that cannot be empty, the freeze fixture overwrites the spec before any guard run that reads it, `CONTRIBUTING.md` appears in `report-dco.sh` only inside a URL, and one rule decides it for every text-only script (and for the never-run directory exemptions): each mention of its name in a step, in a derived shell or Python input and in a selected Go test must be a form that cannot run it (a case pattern, classifier data, a file test, a grep operand, quoted message text), and anything unrecognized, a wrapper, a Go `exec.Command` argument or a helper such as `gateCommand` included, counts as a run; the freeze fixture touches the spec only as a copy destination, a stage or a quoted expectation). `TestSupplyChainNamedNotReadIsCurrent` fails when such a script stops naming the path, when the path is still an input through another script, or when an entry has no reason. If a fixture starts reading one of these files, delete its entry and list the path.

Rates, same window as above: the 248-entry list after #1608 selected 34% of first-parent dev commits (150 of 435) and 48% of first-parent main commits (124 of 257), against 42% (184 of 435) and 53% (137 of 257) for the 253-entry list after #1744. Deriving the data files the selected Go tests read (#1744 follow-up) replaces 15 named workflows with the directory entry (`ci-feedback.yml` stays as a declared extra) and adds `web/playwright.config.ts`: the 235-entry list selects 36% of first-parent dev commits (157 of 435) and 53% of first-parent main commits (137 of 257). That is the cost of the accurate input set: every workflow edit, 81 dev and 93 main commits in the window, runs the fixtures, because a selected test reads all of them.

The re-review of that list found reads it missed: `web/e2e/flows/` (a `WalkDir` of a directory literal, 45 dev and 27 main commits), `scripts/ci/testdata/` (embedded fixtures and package testdata, 12 and 13), `scripts/ci/pr-gate/testdata/` (1 and 1) and, through `k8s-e2e.sh`, `clients/ts/package.json` and `scripts/mcp-conformance/package.json` (3 and 2, 3 and 3). With them the 240-entry list selects 44% of first-parent dev commits (192 of 435) and 59% of first-parent main commits (152 of 257), same window. These are measurements, not owner acceptances, and the main rate is above the 58% the owner accepted. `web/e2e/flows/*` now also selects the job in the classifier (`supply-chain-data`).

A directory a derived script names is an input as a whole (#1750). `check-chart.sh` renders `chart/hikyo` (`chart=${1:-chart/hikyo}`), so a change to `chart/hikyo/templates/networkpolicy.yaml` alone selects the fixtures; only `values.yaml` and one example were listed before. The derivation now takes a directory from a path token (including a `${var:-default}` default and an assigned value), a `$dir/x` variable reference and a Python path expression, and the list guard expands each directory input to its files so a missing entry names the template. Four directory entries replace ten file entries: `chart/hikyo/` (9 dev and 7 main commits in the window), `release/trust/` (4 and 3; `ceremony.sh` copies the whole tree and the nightly assembly fixture reads it), `install/gitops/` (1 and 1; `render_gitops.py`) and `api/testdata/freeze/delete-deprecated-endpoint-fails/` (0 and 0; its `verdict` file was unlisted). A mention that cannot read the tree does not count: case patterns, grep patterns, quoted messages and expectations, `mkdir`, existence and string tests, and Go tool package arguments (compiled Go code, scoped to the test domain by the classifier, which the guard probes). Files embedded by imported compiled packages are covered the same way, by owner decision 2026-12-10: the guard takes them from `go list -deps` and fails unless the classifier sends each to the test job, while the embeds and `testdata` of the tested packages stay list inputs. Eight scripts name directories the job does not read through them and are declared with a checked reason in `supplyChainDirNamedNotRead`: `web` and `clients/ts` (the pre-push hook's `find` runs in its fixture's own tree; `build-spa.sh` and `check-client-skew.sh` have no mention in the job that could run them, and `storybook-suite.sh` is reached only through the signature fixture, which creates neither tree), `install/compose/demo` (`compose-demo.sh` is not executed), `scripts/ci`, three Go packages and two changed-path prefixes (a git pathspec and package tables). `web/` and `internal/` are not listed and not silently exempt: each mention is classified, and the structural test fails if a mention that could run a script reading them appears. The rule is a static derivation, not a trace: a mention of an exempt script in a form it does not recognize counts as a run, but some reads are not seen: a read through a variable or table field of a Go test (`shortcut` in `supply_chain_goexec_test.go`), a variable copied from another (`b=$a`), a hook run through `core.hooksPath`, and `git diff -- <dir>`. With these and the text-only scripts above, the 227-entry list selects 44.1% of first-parent dev commits (192 of 435) and 59.1% of first-parent main commits (152 of 257), same window, against 44.8% (195) and 59.9% (154) on the 234-entry list before the single mention rule. Current main's 335-entry list measured the same way selects 50.3% (219 of 435) and 62.3% (160 of 257). These are measurements, not owner acceptances: the dev rate is within the accepted 45%, the main rate (59.1%) exceeds the owner-accepted 58%.

## Pinned tool downloads

GitHub release downloads return transient 504s that outlast a short retry, so
tools that CI installs from a release are pinned in one place and fetched by one
helper. Each `scripts/ci/pinned-tools/<name>.pin` holds exactly two lines,
`url=<https url>` and `sha256=<64 lowercase hex>`; change a tool by editing its pin.
The ShellCheck, `kind-linux-amd64`, Cosign and `helm-linux-amd64` pins replaced
downloads that the frozen full-suite inventory fingerprints, so
`frozenToolPins` in `scripts/ci/pinned_tool_reuse_workflow_test.go` locks their
exact content. Bumping one of them is a reviewed coverage change: update its
`frozenToolPins` entry in the same PR, keep the restored frozen steps and the
baseline hashes unchanged, and confirm `go test -timeout 40m ./scripts/ci` still
passes.

`scripts/ci/fetch-pinned-tool.sh <name> <output>` reads the pin beside itself,
uses `${PINNED_TOOL_CACHE:-$HOME/.cache/hikyo-pinned-tools}/<name>/<sha256>` when
that file's checksum matches, and otherwise downloads with curl's exponential
backoff (no `--retry-delay`, so it waits 1, 2, 4 seconds and on, bounded by
`--retry-max-time 300`). A download that does not match its pin fails closed and
is never cached or written. `--prefetch <name>` only fills the cache. It also
works outside CI, with the default cache directory.

Readers that may use caches (`ci.yml` `lint`, `supply-chain-checks` and
`k8s-e2e`, `reliability.yml`, `ci-feedback.yml`) add a restore-only
`actions/cache/restore` step before the helper. Its path
`~/.cache/hikyo-pinned-tools/<name>` and key
`pinned-tool-v1-${{ runner.os }}-<name>-${{ hashFiles('.../pinned-tools/<name>.pin') }}`
must be byte-identical to the seed's, because the entry version derives from the
path string; `TestPinnedToolReuseDrift` enforces this, including that each restore
runs before the step that first fetches its tool. A missed or failed restore
falls through to the download, with one exception: the `ci-feedback.yml` restore
keeps the one-minute step limit of its other restores, so a hung cache service
fails that lane (as the existing frontend restore does) instead of falling through.
The `replay` lanes behind `supply-chain fixtures` (#1736) restore Cosign and Helm the same way,
keyed over the immutable `feedback-tools` pins and placed before the tooling
checkout is removed; the replayed `ci.yml` steps still verify the checksum and
download on a miss, and the test treats the replay step as the consumer.
Lanes that forbid caches (`floor-bench.yml`, `release-acceptance.yml`) and the
privileged release, nightly and security jobs call the helper with backoff only.
`kind-linux-arm64` and `helm-linux-arm64` are therefore not seeded. Helm is also
installed from its pinned archive instead of `azure/setup-helm`, which checks
nothing it downloads.

## Documentation prerequisites

Local documentation verification and the main-policy validator require `jq` in
addition to the pinned Node/pnpm toolchain. Install `jq` with your system package
manager before direct `pnpm --dir docs/site run verify` or local policy commands.
For example, macOS uses `brew install jq`; Ubuntu uses its `jq` package.

The shared `scripts/ci/verify-docs.sh` bootstrap is used by both full CI and
Pages. It provisions missing `jq` through Ubuntu APT only in the recognized
root GitHub Actions Ubuntu 24.04 container, before Corepack or verification.
Outside that context it fails with the local prerequisite instead of escalating
privileges. Installation failure stops verification. Policy validation never
installs packages, accesses the network or changes system settings.

## Queue policy and protected recovery

The canonical [main policy](../../release/repository/main-ci-gate.json) requires
`ci-queue-required`, mandatory `ALLGREEN` queue, build concurrency one, merge
limits one, zero minimum wait, `MERGE`, and a 120-minute check-response timeout (raised from 60 by #1371; the live ruleset 20539346 is already at 120, and the policy files in this repository only state what is live: nothing is raised here).
Strict branch-up-to-date checking is false only alongside mandatory queue and
that distinct context. This delegates current-base integration to the queue;
it does not waive signatures, DCO, stale-review dismissal or resolved threads.
Build concurrency limits group dispatch, not runner capacity or all redundant
reruns. A universal five-minute queue-to-feedback guarantee is not claimed.

The source is bootstrapped on main. Protected activation and the actual minimal
workflow-token empty-queue API probe passed on main `21773f333b4c37cac61b650baf2bf2c154263e9a`
in [run 38230781293](https://github.com/Hikyo-Org/Hikyo/actions/runs/38230781293).
That verifies the forced active-policy queue-read path, not populated membership
or full-group merge acceptance. The legitimate policy/guide follow-up provides
that first hosted acceptance; do not call queue delivery complete before its
actual group, all 16 domains, trusted publication and landed tree are verified.

For an authorized main-only reconciliation with authenticated administrator
access, run from the repository root:

```sh
scripts/release/configure-repository.sh --main-only Hikyo-Org/Hikyo
```

Expected result: `repository policy: mandatory queue main policy verified`.
This path refuses absent/duplicate owning rulesets, redacted actors, weakened
source policy, API errors and readback drift. It preserves unrelated live rules
and PR parameters, including an explicit required-check `integration_id`.
Unspecified absent/null bindings compare equivalently on readback; a changed
or lost concrete binding is refused. A live linear-history requirement is
preserved, but blocks reconciliation to the fixed `MERGE` queue before any PUT.
The tool does not delete that protection or silently switch merge methods.
Discovery validates every 100-result page
and stops without writing if still incomplete after 20 pages. It does not
configure tags, releases, CodeQL, Actions
permissions or git refs. The broad command still configures those settings;
do not use it for an isolated queue transition. Neither command proves hosted
queue acceptance or replaces the actual-token capability staging.

If capability, membership or full proof fails, leave merges blocked and repair
the queue. Never remove the required context, fabricate success or relax
protection to recover.

The strict legacy rollback (`ci:full`, `ci-required-next`, its ruleset and
publisher) was retired. It lives in Git history: find the removal with
`git log --all -- .github/workflows/ci-candidate.yml` and restore from its parent
if that policy is ever needed again. `plan-merge-group.sh` still treats a
`ci:full` label on a queued docs-only PR as a request for the complete plan.

[GitHub queue semantics](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue)
explain why the group is a different SHA and why main movement or reordering can
require rebuilds. The trusted publisher retains lifecycle/completion callbacks
and scheduled repair; metadata movement of unrelated open PRs remains pending
rather than making main publication fail.

## Queue publisher head leases

The direct PR/feedback publisher and full-group callbacks share a
repository-ID/head-SHA concurrency key with the fixed maintenance worker.
The head is a routing hint; fresh current metadata and expected-head guards
remain required before every owned check write. Read-only main/schedule/manual
discovery dispatches complete validated head batches and has no check-write
permission. Workers have no workflow-dispatch permission.

The gate workflows follow the `ci-feedback` (and, for the queue, `trusted-merge-ci`)
callbacks on `requested`, `in_progress` and `completed`. GitHub documents that the
`requested` activity type does not occur when a workflow is re-run
([events that trigger workflows](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows),
`workflow_run`), so a rerun of an exact-head feedback run sends no callback at its
start, and attempt 1's success would keep admitting a merge until the rerun completes.
Each attempt is therefore reconciled once at its start: a first attempt on
`requested`, a rerun on `in_progress`. Every gate job that takes these callbacks has
`github.event.action != 'in_progress' || github.event.workflow_run.run_attempt > 1`,
so a first attempt's `in_progress` is skipped, which costs no API calls. The
reconcile reads the live, unfinished run and publishes pending
(`TestFeedbackRerunNeverLeavesAStaleSuccess`); `completed` settles the verdict. The
event sequence per attempt is pinned by `TestGateCallbacksFollowTheRealEventSequencePerAttempt`.

The per-head publisher groups (`queue-check-...`, `dev-check-...`) keep one running and
the newest pending reconcile (no `queue: max`), because every reconcile rereads live
state. That is lossless only while one open PR has the head: a replaced
`pull_request_target` publish reassesses only its own PR, so another open PR on the same
head waits for a later feedback callback or worker, which can be replaced too. That is
an accepted residual. `ci-check-retirement.yml` shares the head lease and keeps
`queue: max`, which does not protect it: GitHub does not document mixed settings in one
group, and a publisher in default mode may replace a pending retirement job. The
publishers reassess the head live and retire stale records themselves.

Targeted publisher execution is limited to one minute from the authenticated
current job start, including checkout, setup and compilation. Controller work
uses 45 seconds and reserves the remaining absolute budget for a fresh blocking
publication. A verdict whose checks finished before the 45 seconds may spend three
more seconds on its write, because a write cut off after GitHub applied it would make
the run replace its own pass with a barrier. Feedback lanes retain their four-minute job limit (the supply-chain fixtures job has its own 20-minute limit); maintenance
and full-group jobs retain ten minutes. These active execution limits do not
guarantee push-to-eligibility wall time when GitHub queues or APIs are delayed.
Startup or terminal transport failure remains a failure, never a green fallback.
The initial job lookup tolerates GitHub briefly reporting that same executing
job as pending, queued or in progress. One complete bounded Jobs API read must
match its run, attempt, source head, unique job ID and original start timestamp,
and that read gets one retry. The absolute deadline is retained without polling or
another execution budget.

The budget pays for setup first, so setup stays small. The publishers check
out only `scripts/ci` and root files: a full tree costs 8 to 30 seconds or more. `pr-gate`
must not import `net/http`, which adds 86 packages to its cold compile on Linux. A test
pins that, the sparse checkout, its packages and the scripts it runs by name; it cannot
see a direct file read outside the tree.

A changed `ci-dev-gate.yml` lands on `main` first, and the publisher contract then refuses
every open dev PR until `main` is merged back into `dev` and `dev` into each PR, or `main` is
merged directly into the PR (a head that contains main's current head and whose copy equals main's is admitted over dev's older copy). That is a
verdict, not a failed run: the record says what to merge, and another attempt would find
the same bytes.

`ci-feedback.yml` needs history for its merge base, so it keeps a full-depth fetch but
leaves old blobs behind, under the same one-minute step limit. In 129 runs from 2026-12-08 to
2026-12-30 (mostly failed ones, where a timeout would show) that step took a median of 6 s
and a 95th percentile of 7 s. One of the 399 such checkouts reached the limit (run 52180789321), because `git
checkout` hung after a normal fetch, so the limit stays. `fast-feedback.sh` fetches
the blobs its whitespace check needs in one batch, anonymously. That relies on this
repository being public, and a lane fails if GitHub refuses anonymous fetches at that moment.

Setup, checkout and compilation can still take most of the 45 seconds on a slow
runner, so a pass can run out of them on a healthy head. That
is a flake, not a verdict. While the run attempt (`GITHUB_RUN_ATTEMPT`) is below
three, the reserve publishes a blocking, non-terminal "PR validation pending"
record in place of the terminal refusal, and the run still fails.
`ci-queue-retry.yml` then reruns the jobs of that run (each a new job,
so a new sixty-second budget) whose reconcile step failed, including a job its
one-minute timeout then cancelled. GitHub refuses a rerun of another job while the
run is active again (403, "the workflow run containing this job is already running"),
so at most one rerun is requested per run per pass. Several failed jobs of one run go
together through the run-level endpoint (`rerun-failed-jobs`, which reruns every failed
and cancelled job) only when the run's failed and cancelled set is exactly the wanted
set and all of one kind and, for non-group jobs, their combined cost (45 requests each) still leaves the reserve (`remaining - n x 45 >= 502`). Two or more non-group jobs that are the run's whole failed set and fit one by one but not together are all held (`exhausted=true`, no request) and handed to the wait, which reruns the set once the window has reset and the set's full cost fits above the reserve; rerunning only one would strand the rest, because the next attempt lists only its own jobs. The wait gives a run-level entry no special treatment: it is released only when its full cost fits above the floor, and otherwise held like any job. A run-level entry cut down to one job after a newer run takes some of its heads carries one job's cost. Known limits, routed to #1598 together: a set whose full cost exceeds what any fresh window gives non-group work (n x 45 above 498 on a 1000-request window: 12 or more publishers; 11 x 45 = 495 still fits) never fits and stays held, and the operator must act; a set of 10 or 11 can also be held, because the sweep's own listings and other callers spend after the reset and 11 x 45 needs 997 left; and a run that also failed another job takes the single-job path below, which strands its siblings. Otherwise the highest-priority job (a group job first) is
rerun by job id and the rest are left for that rerun's own completion, which fires the
retry again within the attempt bound. A pending reconcile that a newer one replaced
ends cancelled without running a step and is never wanted, so it keeps the run-level
endpoint off. Worker group jobs share the publisher's name and get the same reruns, so
do the queue gate's own `group-<sha>` jobs, and so does a failed setup, because
reconcile always runs. Before listing the jobs, and again after when a job qualifies (the
listing spends core requests, so the decision uses the balance it left), it reads `rate_limit` (which is not
counted; the core and graphql buckets are separate, and the one with the fewest
requests left decides, the absolute count the Go gate checks per bucket) and, while less than a tenth of the budget is left, reruns
nothing and hands the run to the `rerun-after-reset` job. Group jobs are rerun first,
and any other job is rerun only while its expected cost (45 requests) still leaves the
reserve (see "API reserve for merge-queue groups" below), which is also the threshold
below which the job defers itself (it defers when `remaining - 45 < 502`, in either
bucket); the others are held and handed straight to the wait, so a deferral costs
no attempt it cannot recover. That job is a designed wait: it sleeps
until the window's reset plus 5 seconds (refusing a reset more than 61 minutes away),
re-reads `rate_limit`, then reruns, group jobs first, every qualifying failed
job of the last three hours from the three publisher workflows, under the same trust
rule and attempt bound. It pages through every failed and cancelled run of that period
(status and `created` filters, `--paginate`), with no fixed run count, and requests one
rerun per run as above. A window that has already recovered when the job starts (a reset
passed in between, or the sleeper queued behind another) skips only the sleep; the sweep
still runs. If a non-group job then does not fit above the reserve (remaining between 502
and 546, say), the job waits for the reset once and releases the held set once; a hold
that only group jobs suffer also waits for the reset once and releases the held group jobs, newest run per job name first (job names carry the kind and head, `group-<head>` for a group worker job and `publish-<head>` otherwise, so a group job is classified as a group job). The wait never sleeps past 66 minutes from its start (the second sleep is capped at the time left minus the 65 seconds the budget read after it can back off) and names the held jobs when the reset is later. The reruns are spaced 15 seconds apart. A released rerun spends only after
it starts, so the live `rate_limit` does not show it yet: each is counted at its expected
cost (34 for a group job, 45 otherwise) against the live remaining minus every rerun released so far
(part of that cost may already show in the live balance, so the sweep holds more, never less). A second pass after the
reset keeps that released total when the last release was under 120 seconds earlier, and starts from zero otherwise.
A run-level entry of an older run is cut to one job of a head no newer run has, so a head is not rerun twice; its other unseen heads are held and named with the operator command, since a run takes one rerun per pass. The job stops starting reruns when that projection
would cross a fifth of the window (a non-group job: the reserve), and sends no rerun request after 66 minutes (the job is then held, not reported refused), and
names what it held, so a burst cannot re-exhaust the window it waited for. A held job keeps its pending check. Nothing
completes it automatically unless another failed gate run starts a new wait, so the
operator command `gh workflow run ci-queue-gate.yml -f pr_number=<n>` is the completer
for a merge-group head. A jobs or runs listing that fails is retried with the same
backoff; one that still fails is named and skipped, and the job fails visibly at the
end instead of abandoning every other rerun. A refused rerun request is an
idempotent re-request, not a gate write, so it is retried with backoff (the `rerun` job
twice more within its two minutes, the wait job three more times, 65 seconds at most)
before the job is reported not rerun. Its 70-minute `timeout-minutes` is one primary window plus the sweep and is the
only deliberately long timeout in these workflows; the merge-queue timeout is
unchanged. One repo-wide concurrency group (`queue-retry-after-reset`, no cancel) lets
one sleeper run with one behind it, so a burst of failures costs at most one waiting
runner. A merge-group head gets no later event, so this wait, not the cron, completes
its `ci-queue-required` check after a rate-limited group or publish job; a window that
is still spent after the wait fails the job visibly. A refused rerun of one job does not stop the others; the
step names each job or run not rerun and fails. A secondary limit is not detected and
is rerun like any other failure, bounded by the attempt count. The run attempt is the only loop bound: attempt 3 publishes
the terminal refusal, unless the PR, its base, the rules or the feedback attempt
moved during it, and is never rerun, the retry workflow does not follow
itself, and it holds only `actions: write`, checks nothing out and runs no
repository code. It follows only the three publisher workflows by path, and only
their real triggers on `main` or `dev`, or `pull_request_target`, which runs the
base branch's file. A pass that already published its verdict keeps it when the
work clock ends a moment later. A pending record blocks like any other; the rerun,
not the cron, settles it. The record stays pending (blocking) until the next event
or discovery run if the retry workflow is disabled, if a runner is lost so reconcile
never fails, if the PR, its base, the rules or the feedback attempt moves during
attempt 3, or if setup fails on attempt 3, which publishes nothing.

#### API reserve for merge-queue groups

Merge CI takes 36 to 73 minutes (measured) and the `group-<sha>` job starts only after
it, so a merge-queue head cannot afford to lose the shared window to everything else:
a wait of up to 60 minutes plus the rerun would exceed the 120-minute queue timeout.
Within option A (the repository's `GITHUB_TOKEN`, no App token) the root fix is a
reserve of 502 requests of the 1,000 per hour. Every job that does not gate a
merge-queue head (dev publishers, queue PR-admission publishers and head workers, the
retirement jobs, the retry reruns of such jobs, the scheduled dev sweep, and the opt-in auto-retry jobs `ci-auto-retry.yml` and `ci-auto-requeue.yml`) first
reads `rate_limit`, which costs nothing, and defers while either the core or the
graphql bucket would be left with fewer than 502 after the job's own expected cost
(45 requests), that is, below 547: it does no admission work and writes nothing (a dev callback has read the PR list by then), its Reconcile
step fails, and the retry and wait workflows rerun it after the reset (the auto-retry jobs are the exception: they exit successfully and drop the work, which is not replayed). A retirement
job (`tidy-checks`) is not one the retry follows: its deferral is completed by the next
hourly discovery, a push or a manual dispatch, which is acceptable because it only
retires records of heads that are no longer active and so gates no merge. To a
contributor a deferral looks like a red gate job whose log says "deferred: ... too few to
leave the 502 kept for merge-group jobs after this job's own 45; this job wrote nothing and
is rerun after the reset"; the
retry hands it to the wait job, which reruns it after the reset. The last run attempt
spends instead of deferring, since nothing reruns after it; a spent window there ends as
the rate-limited final attempt, which stays pending. For a non-group job that is a
residual too: nothing completes it automatically, and the operator command
`gh workflow run ci-queue-gate.yml -f pr_number=<n>` (or, for a dev PR, a new push or the
next sweep) does. A group job
(plain `--queue`, `--head-worker group`, the group repair and the worker dispatch) may
spend into the reserve and is rerun first. The number is the measured group cost times two overlapping merge groups (`max_entries_to_build` is 1, and merge CI of
36 to 73 minutes lets at most two finish in one window) times three attempts, plus the 232 requests an hour that nothing can defer
(event discovery 102, retry listings about 30, other workflows about 100). A group pass is 31 reads for a
label-vouched member and for a listed author alike (a non-group pass is priced at 45 requests), counted on the
fixtures by `TestGroupPassReadsArePinnedForTheRetryBudget`: a group pass vouch-checks every member in its initial and
its final proof. Since 2026-12-19 (#1598) the final proof reuses what cannot change within a pass: the workflow
contents it read at fixed SHAs and the ancestry compare between the same two fixed SHAs, which took the pass
from 45 (41) reads to 40 (36). Since 2026-12-20 a pass reads file contents at fixed SHAs through one batched GraphQL query
per phase instead of one REST read per file, which took the group pass from 40 (36) to 37 (33). Since 2026-12-22 a PR is read with its live base ref in one GraphQL query, and the trust list, label history and collaborator permissions in another, which took it from 37 (33) to 31 (31). Two rare cases read REST as well: the permission of a labeler outside the first 100 collaborators, one request per vouch check, and the merge commit of a fork PR while GitHub recomputes its mergeability, one request per fork feedback run each time it is evaluated. `group_cost` is 34: those 31 reads, 1 more when main moved after the group was built, and the 2 writes of a completed pass. The reserve stays 502, now 66 above the 2 x 3 x 34 + 232 = 436 its derivation gives. The reserve is 502, raised from 480 by the owner on 2026-12-17: it was derived from the listed-author cost (2 x 3 x 41 = 246, plus 232 is 478, rounded to 480), and at the label-vouched 45 the same sum is 270 + 232 = 502. This is the
original derivation, which assumed nothing else spends; the honest bound, which exceeds 502, is the sizing
table of the interim exception below. It lives in `groupReserve` (`scripts/ci/pr-gate/reserve.go`),
`reserve=502` in `ci-queue-retry.yml` and `scripts/ci/discover-dev-prs.sh`. A deferred
job writes nothing, so a record already on the head stays as it is until the rerun; a
feedback rerun's pending barrier can therefore be delayed by up to one window. A group
job is rate-limited much less often, not never. The reserve covers the completed
passes of two overlapping groups (2 x 3 x 34 = 204). On top of that come the pass on a
group's `requested` callback (measured on the fixtures: 17 reads and 1 write, about 18, with or without a vouch label, because it returns before any member is read, so
about 36 more for two groups), the worker dispatch (a group job, which never defers),
the other workflows (under about 100 an hour, which do not check the reserve) and
concurrent non-group jobs that all pass the check together and then spend 45 each. Group
demand alone can exceed 502 within an hour, and so can the overshoot of those others.
The sizing is in the interim exception below. The residual is
completed by
`gh workflow run ci-queue-gate.yml -f pr_number=<n>`, which also completes a group
job that reached attempt 3 rate-limited (nothing reruns it automatically). The dispatch
job is deliberately not made to defer: a failed dispatch is not a job the retry follows,
so deferring it would leave group work undispatched until the next cron.

#### Interim exception to the delay-only rule (2026-11-26, ends when #1598 lands)

The accepted rule is that an overage delays a merge group and never drops it. The interim
exception, decided by the owner on 2026-11-26, is that a merge group can occasionally be
dequeued and re-queued when ungated spend exceeds the reserve: the group's check then
waits for the reset (up to about 61 minutes after a 36 to 73 minute merge CI) and can pass
the 120-minute response timeout, which the live ruleset 20539346 already has. No App token
exists, so the reserve is R = 502 (defer below 547) and the exception ends when the
separate token of #1598 (https://github.com/Hikyo-Org/Hikyo/issues/1598) lands.

Sizing, per hour (M measured, E estimated; the incident hour is 2026-11-23 21:00-22:00 UTC):

| Spender | Requests | Basis |
| --- | --- | --- |
| Event-driven dev discovery | 102 | M: 34 discovers x 3 reads. An upper bound since 2026-12-22: a PR event no longer reads the list to route, and a callback reads it once |
| Retry first pass | 75 | M: 75 executed retry runs x at least one jobs listing |
| Two groups, three attempts | 204 | M: 2 x 3 x 34 (31 reads, 1 more when main moved, 2 writes; 240 at 40 on 2026-12-20; reads only: 240 at 40 on 2026-12-19, 270 at 45 before) |
| `requested` passes of two groups | 36 | M: about 18 each (fixtures) |
| Gated concurrency margin | 176 | E: 4 lanes x 44 requests (200 at 50 on 2026-12-20, 208 at 52 before). A label-vouched backmerge uses 39 reads before success, including ancestry and two live vouch checks of one GraphQL read each (list, label history, collaborators), 3 confirmation reads and 2 writes. The retry threshold leaves one extra request. |
| **Measured total** | **593** | 653 on 2026-12-20, 661 on 2026-12-19, 691 before |
| Retry wait sweeps | at least 62 | E: 2 sweeps x (6 run listings + jobs listing per failed run in 3 h) |
| Attempt-3 bypass of a pass with an unconfirmable success | 89 per job | M: counted on the dev fixture of a backmerge pass with the supply-chain fixtures skipped. Since 2026-12-20 (#1598) `devPolicyRefusal` reads every changed `devPolicyPaths` file at main and at head in one batched GraphQL query, so the pass costs base + 1 at any k >= 1 (when the batch succeeds; a failed batch falls back to one read per file, and a revision of a file over 512,000 bytes adds one REST read, though the largest is about 223 KB): plain pass 86 at k = 0, 88 at k = 1, 4 and 11 (each with `ci.yml`, whose base copy adds 1); backmerge path 87 and 89. The worst, 89, is the figure the sizing pins. The worst is 84 reads and 5 writes; at most about 88 on main, an upper bound that includes the `devPolicyRefusal` and `supplyChainRefusal` reads only the dev check pays, derived, not measured. A backmerge carries main's copies, so all 11 `devPolicyPaths` files can match; the head copy of `ci.yml` is shared with `supplyChainRefusal` through the per-pass contents memo. With the real `supply-chain-fixture-inputs.txt`, `ci.yml` is a listed input, so a PR editing it selects the fixtures; the skipped-fixtures `ci.yml` reads are therefore a conservative upper bound, not observed on the real list. #1738 shares one per-pass contents memo (path and revision keyed, never reused across passes). Without any policy-file reads it is 82 reads and 5 writes: the pass 39 + 2 (38 + 2 on main, a derived upper bound that includes the one read of the base supply-chain input list; only the dev check pays it, because `supplyChainRefusal` runs inside `devPolicyRefusal`), the confirmation listing 12, the fail-closed POST with its fail-safe re-list and re-POST (`queue_refresh.go`) 6 + 2, and the admission-reserve refusal phase (`withAdmissionBudget`, `refuseAdmission`) 24 + 1, plus the 1 ancestry read. Each feedback workflow definition is read once per process (#1612), so the retarget source adds no reads of its own beyond its run listing, which is already inside those counts. The last attempt spends instead of deferring, which is why it is ungated there; such a pass costs that on every attempt, not only attempt 3. The worst was 97 until 2026-12-22; before 2026-12-20 each policy file cost 2 requests and it was 120 |
| Ungated in-repo workflows (`perf-control`, `ci-feedback`, `report-dco`, `tidy-checks`, `pr-benchmark`, advisory jobs, queue report; the router's `advisory.py` reads the file list and head (two requests plus a page per 100 files), `ci-routine-bot` reads one listing per `gate-dev` success and about 12 requests per candidate (the reviews are read twice and the vouch check rereads the PR), none of the feedback or advisory jobs reads the API for an author check) | 60 to 550 | E: about 55 runs an hour at 1 to 10 calls; per-run calls are not logged |
| Retarget feedback callbacks and the unvouch dispatch (`ci-feedback-retarget`, `ci-dev-unvouched`) | 40 | E: 8 retarget runs an hour, each paying its `requested` callback, plus 1 of them paying a `completed` callback too (the other 7 conclude skipped and both gates drop that callback) = 9 callbacks x 4 ungated reads (3 for the gate-dev discovery, 1 for the gate-queue setup jobs read; since 2026-12-22 gate-dev needs 2, its own setup jobs read and one PR list read) = 36, plus 1 unvouch dispatch an hour x (1 write + 3 discovery reads) = 4. The callback passes themselves are gated (below) |
| First revocation pass (`dev-revoke`) | 70 | E: 7 events x (3 + 7 heads); 7 push runs in the busiest hour of the last 100, 7 open dev PRs; never deferred |
| **Honest lower bound** | **874** | measured plus the lower estimates; 942 on 2026-12-20, 973 on 2026-12-19, 1003 before |

Since 2026-12-22 (#1598, PR, vouch and permission reads through GraphQL: group pass 37 to 31 reads, non-group cost 51 to 45, attempt-3 bypass 97 to 89) R = 502 is below 874. With 629 allowed to gated work (1000 - 547 + 176), the pinned
worst case at the lower bound is 629 + (874 - 176) = 1,327 requests, 32.7% over the window (main: 629 + 697 = about 1,326, 32.6%, derived); with the retarget callbacks below, the honest bound is 914, dev 1,367/h (36.7%) and main about 1,366/h, 121 under the owner-accepted 1,488/h ceiling. Current pagination and gated-lane bound (derived): 29 more for the attempt-3 pass gives 1,396/h, 2 more in each of 4 lanes whose PR changes policy files gives 1,404/h, and gated-lane pagination, 4 x 29, gives 1,520/h, 32 above that ceiling; it replaces the 1,477, 1,569 and 1,685 figures below. The group passes are priced at 34 requests: 31 reads, 1 more when main moved after the group was built, and 2 writes, which the reads-only figures before left out. On 2026-12-20 (file contents read through batched GraphQL: non-group cost 53 to 51, attempt-3 bypass 120 to 97) the figures were 1,389/h, and 1,429/h with the callbacks. On 2026-12-19 (group pass 45 to 40 reads) the figures were 1,418/h, and 1,458/h with the callbacks. The figures in the rest of this section are the history before those changes, repriced when the #1598 migration completes. Before it: R = 502 is below 1003, and the pinned
worst case at the lower bound is 653 + (1003 - 208) = 1,448 requests, 44.8% over the window (main: 653 + 794 = about 1,447, 44.7%, an upper bound that includes dev-only reads, derived, not measured). That is
above the 25% over-window the owner accepted for the exception (Q2), by 19.8 points. For main's figure (about 1,447): the
coordinator accepted this figure on 2026-11-26 only in its earlier, smaller form, as part of the dated interim exception, which ends when #1598 lands. The owner accepted 1,396 (39.6%) for the #1598 interim; on 2026-11-26 the coordinator accepted figures up to a ceiling of about 1,420 requests an hour (42%). The dev-publisher backmerge admission hotfix adds 5 requests (1 ancestry read in each of 4 lanes, 1 in the attempt-3 bypass). The retarget feedback source took dev to ~1,425/h (42.5%), above that 1,420 ceiling, and the owner accepted it on 2026-11-27 as an interim exception, ceiling ~1,430/h; follow-up #1612 reads each feedback workflow definition once per process, which takes 2 reads off a pass and 6 off the attempt-3 bypass and removes the retarget term, removed by #1598. The one read of the base supply-chain input list that a skipped fixtures job costs adds 1 request to the attempt-3 bypass on dev. The attempt-3 pass is base + 2k, k <= 11 changed `devPolicyPaths` files (2 requests each, 3 reads of `ci.yml` in all when it is among them, the head read shared): k = 4 measures 106 on the backmerge path (105 on the plain pass), k = 11 measures 120 (119). Priced at k = 11 the sizing is the honest bound 1003 and the true dev worst case is 1,448/h (44.8%), 18 above the ~1,430/h interim ceiling and within the owner-accepted interim ceiling of 1,470/h (accepted 2026-12-17 together with raising the reserve from 480 to 502), with main at about 1,447/h (44.7%, derived). Before the raise the same sizing gave 1,470/h; the 24 requests over the earlier 1,446/h are the group pass of a label-vouched member (45 reads instead of 41, 6 passes an hour), which main also pays for a label-vouched fork member, and raising R by 22 took 22 of them back. #1738 restores headroom with one shared per-pass contents memo: the two label-vouched checks (3 reads each) now exceed the remaining headroom. Priced components: 1,448/h (44.8%) is the base, for a backmerge whose file list fits one page (≤99 files, because a page of exactly 100 makes `pullFiles` read a second one) with k ≤ 11 policy files; recent backmerges touched 3 to 79 files. Pagination adds 29 requests per pass for a list of up to 30 pages, so the bound is about 1,477/h (653 + (1003 + 29 - 208), 47.7% over the window): 120 with 11 files, 121 with 101 files, and 149 at 2,901 to 2,999 files, while at exactly 3,000 files all 30 pages are full, the list is incomplete and the pass refuses before reading policy files. The gated margin (4 lanes x 52) assumes k = 0; each gated lane pays 2k+1 more per attempt when k policy files change (k ≤ 11), up to +23 per lane, so the bound is about 1,569/h (1,477 + 4 x 23 = 1,569, 56.9% over the window). Not priced: gated-lane pagination, +29 requests per lane, which could reach about 1,685/h (1,569 + 4 x 29 = 1,685, 68.5% over the window) and is in #1738's scope. The 2026-12-08 acceptance covered the previous figures. The revised estimates need owner review under #1738. Main's figure is an upper bound that includes dev-only reads: `devPolicyRefusal` and `supplyChainRefusal` run only for the dev check, so main never pays them; a measured main figure is in #1738's scope. `TestDevAttempt3PolicyFilePassCostIsPinnedForTheSizing` and its backmerge twin build the k = 11 fixture from `devPolicyPaths`, so adding an entry breaks the pin until the sizing is redone. Any further request per pass needs the owner.

Retarget feedback callbacks (2026-12-18). Every `ci-feedback-retarget` run, which includes the run that a title or body edit leaves skipped, starts a `workflow_run` callback in gate-queue (main PRs) and gate-dev (dev PRs): once when the run is `requested`, once when it `completed`. Both gates now drop the completed callback of a run whose conclusion is `skipped` (`publish.if` in `ci-queue-gate.yml` and, since 2026-12-22, in `ci-dev-gate.yml`, where it was `discover.if`): such a run proves nothing and changes no admission. Hosted evidence: of the last 100 `ci-feedback-retarget.yml` runs, 94 concluded `skipped` (job `retarget` skipped, run completed within about 2 seconds), 1 succeeded. The requested callback cannot be dropped: the `workflow_run` payload is the run object (`conclusion` is null then, and it carries no action, only `display_title`, `pull_requests`, `actor` and the like), so only a completed callback can be told apart. The reads below are measured on the label-vouched fixtures by `TestRetargetCallbackPassCostsArePinnedForTheHourlyModel`: gate-queue 29 on `requested`, 34 on a completed skipped run (title or body edit, now avoided), 32 on a completed run with lanes (a base retarget); gate-dev 40, 51 (avoided) and 49 (34, 43 and 41 since 2026-12-22, with file, PR and vouch reads through GraphQL). A skipped run therefore costs one requested pass, 34 on dev and 29 on main, where it cost 91 and 73. `TestSkippedRetargetRunIsIgnoredNotPendingInBothGates` proves that a skipped retarget run, even the newest by ID and even while its run is in flight, is set aside in both gates and admission binds the earlier feedback run; an in-flight retarget run that GitHub has not listed a job for yet stays pending (`TestRetargetRunWithoutJobsYetStaysPending`), because it could still be a base retarget, and the next sweep (`gate-dev` hourly at :19, `gate-queue` every 15 minutes) or `gh workflow run` completes it. The pass is held back by the reserve (`heldBackByReserve`: targeted queue admission and dev admission), so it is gated work inside the 653 and adds nothing to the ungated bound; its cost is competition with other gated work. The ungated part is the 4 reads per callback in the table row. Assumed event rate, an estimate: 8 retarget runs an hour, 1 of them not skipped. Basis: `gh api repos/Hikyo-Org/Hikyo/issues/events` for 2026-12-04 to 2026-12-17 counts 36 `labeled` and 7 `renamed` events on pull requests (about 3 a day) with a busiest hour of 4; body edits are not in that feed, so the assumption doubles the busiest hour to 8. Priced that way plus one unvouch dispatch an hour, the honest lower bound is 1003 + 36 + 4 = 1043, the dev worst case is 653 + (1043 - 208) = 1,488/h (48.8%) and main's derived figure is about 1,487/h. That is 18 above the 1,470/h ceiling accepted on 2026-12-17, and the owner accepted 1,488/h dev (about 1,487/h main) as the interim ceiling on 2026-12-18; the figure is within the owner-accepted interim ceiling of 1,488/h. A label event starts no retarget run, so the 8 runs an hour are a conservative upper bound (the 36 `labeled` events no longer feed it). It stays above 1,470/h because every retarget run still pays its requested callback (4 ungated reads: gate-dev's 3-read discovery and gate-queue's setup read run for every callback, whichever base the PR has) and the unvouch dispatch adds 4. One candidate not taken: the callback payload carries `pull_requests[].base.ref` (checked on a hosted run), so each gate could skip a callback for a PR on the other base; that would cut the 4 reads to 3 on dev, which prices to about 1,479/h and is still above, and it changes behavior for every `ci-feedback` callback, so it needs its own decision.

Opt-in auto-retry (2026-12-26). The jobs of `ci-auto-retry.yml` and `ci-auto-requeue.yml` read `rate_limit` first and defer below
the reserve, so their own reads are gated work. Only the checkbox job does not defer: a person starts it, and it makes about 5 requests,
which count as an in-repo workflow. Each rerun they start sends an `in_progress` and a `completed` callback, 3 ungated
reads each (2 in gate-dev, 1 in gate-queue). At an estimated 6 reruns an hour that is
6 x 2 x 3 = 36, less 12 counted too high above, so 24 more: 1,391/h dev and 1,390/h main. The 12: since 2026-12-22 the 9 retarget
callbacks cost 3 reads and are priced at 4, and 3 of the 34 discoveries of the incident hour were pushes to a PR, which now cost 2 reads
instead of 3. The current pagination figures above rise by the same 24. With the [narrowed race runs](#merge-groups-that-race-only-affected-packages) main's worst hour is 1,681, which
the owner accepted on 2026-12-26 (#2028). Not priced, as for other reruns: the jobs listing `ci-queue-retry.yml` reads when a
callback's pass defers, and the 2 reads `ci-routine-bot.yml` makes after a successful `gate-dev` run (off today, `CI_ROUTINE_BOTS` is unset). A rerun or requeue that defers below the reserve is dropped, not replayed.

Every feedback listing lists the runs of both sources, because only the list shows whether a head has
retarget runs; GitHub can also list one late. Only the workflow definitions are read once per
process. These counts come from a head without retarget runs. A title or body edit leaves a
skipped retarget run, and each one newer than the selected feedback run costs one jobs read in every listing,
which no row here counts. The post-write
confirmation listing is gated spend, inside the dev pass after the reserve check, so it is in
the margin (43 per pass, 44 on the backmerge path) and not an ungated row: a created-record pass that confirms costs 41 + 2
requests (42 + 2 when it takes the backmerge exception) and fits. The bound counts one attempt-3 bypass per hour. A pass whose confirmation
never catches up costs up to 88 on dev (89 with the backmerge ancestry read; at most about 87 and 88 on main, upper bounds that include dev-only reads) on every attempt, ungated at attempt 3 (counted on the fixture), and a lane that lags costs
that, not 43, in the margin as well. Attempts 1 and 2 of such a pass are gated like any pass;
under sustained listing lag on a fan-out, each of N heads can spend 88 ungated at attempt 3
(N x 88, or 89 each on the backmerge path), and N lagging lanes cost 88 (89) each in the margin. That is disclosed here, not counted:
it needs a sustained GitHub listing outage at the same time. A listing is only needed when the
pass created its record with a POST (a PATCH in place keeps a lower ID than any later
revocation), so 43 (44 on the backmerge path) is a ceiling for the normal case, not the usual cost. The
retirement fan-outs of `ci-check-retirement.yml` are not capped and not counted (hourly
discovery, small). Expected drop frequency (an estimate): ungated spend near the incident
level while a merge group is in flight. Over the last seven days 25 of 168 hours (15%) had
both a merge-queue run in flight (43 hours, from 31 merge-group runs) and at least 195
runs created (half the incident hour's 390; 45 hours); that is an upper bound on the share
of hours at risk, from run counts as a proxy for spend, and only a rate-limited group whose
wait then passes the timeout is dropped. `TestReserveSizingIsPinnedAndDocumented` pins the
numbers above and fails if R ever covers the bound, so the exception cannot outlive it.

##### Revocation is not queued behind the throttle

A push to `main` or `dev`, or a dispatch for every PR, can make every earlier
`ci-dev-required` success stale. The `publish` matrix reconciles heads at most
`max-parallel: 2` at a time, so on its own a head at the end of a large matrix would keep
its stale success for many waves. The `dev-revoke` job of `ci-dev-gate.yml` therefore runs
first, outside the matrix: one job runs `pr-gate --dev --dev-revoke` on the discovered
work and writes a blocking pending record on every routed head that is still open on `dev`
at that head. It never reads the rate limit and is never deferred. `publish` needs it but
runs even when it fails or is skipped (`!cancelled()`). A head the first pass cannot
confirm (moved, closed, retargeted) is left to its own publisher run or retirement.

Cost of the first pass: the repository, the open PR list and the dev tip are read once, and
each head costs one record create, so 3 + N requests for N routed heads (N up to 100 per
page); the sizing table counts 7 events an hour at N = 7. The alternative, exempting push
and dispatch from `max-parallel`, costs nothing extra but removes the throttle on exactly
the events that fan out, which is the large-fan-out margin the throttle exists for, so it
was not chosen.

The first pass is never rerun. GitHub reruns a job together with every job that needs it,
and every dev publisher needs `dev-revoke`, so a rerun would cost one reconcile per head
(about N x 45, and at attempt 3 the reserve bypass applies to all of them). The structure
prevents it: the job has `continue-on-error: true`, so a failed first pass does not fail the
job. The publisher itself is cut at two minutes, inside a four-minute job timeout; the checkout
and the build of the publisher sit outside that cut, so a slow or failed checkout or build, or the
job timeout, can still end the job as failed or cancelled: in that case the job reports
`failure` or `cancelled`, which is why the retry must handle it (below). `ci-queue-retry.yml` counts `dev-revoke` in the failed total of both
filters but never qualifies it, so a cancelled one is never rerun and forces job-level
reruns of any failed publishers beside it (the run-level rerun skips the per-job reserve
gating); a failed first pass announces itself with an `::error::` annotation and a step
summary (the last step of the job, `if: failure() || cancelled()`, because a job timeout is a cancellation), since `continue-on-error` hides it from
the run's conclusion; and the jobs the retry does reorder or rerun by id
(`publish`, `group`) have no dependents. `TestDevRevokeRerunCannotCascadeIntoThePublishers`
models GitHub's dependent rerun on the three workflows, and
`TestQueueRetryWaitNeverRerunsAFailedDevRevokeOrTakesTheRunLevelPath` runs the wait job against a
run whose revoke failed beside failed publishers. Assumption, unverified against GitHub's
documentation: a `continue-on-error` job that fails reports `conclusion == "failure"` in the
jobs API, so the retry's filters see it and count it in the run total. If it reported
`success` instead, it would not be in the total at all and a run-level rerun of failed publishers
would be the normal path, which is the case without a revoke and is not harmful: the revoke
would not be among the failed jobs that rerun selects.

The revocation sticks. The record carries the title `PR validation revoked`.
- A publisher that began before it (its authenticated job start is more than 3 seconds
  before the record's `started_at`) never rewrites it in place: not with a success, and not
  with a pending or refusal result, which would lose the title. It ends as stale work. The
  3 seconds absorb the difference between a job start and an API write, both GitHub's
  clocks; the reconcile the same event queued starts after the revoke job ended, tens of
  seconds later, and a stale pass began before the event that preceded the revocation by a
  discovery job, a checkout and a build, so neither lands in that margin. A record whose
  start cannot be read fails the pass (it is retried) rather than ending it quietly.
- A pass that created its own record with a POST (it listed the checks while the newest
  record was completed or absent, or created its pending barrier) can end with a record whose ID
  is above a revocation written between its listing and the creation. After a success write the
  pass therefore lists the head's checks once more (the suite-aware listing and bounded waits every
  other write confirmation uses, 3 reads, counted in the 43 per pass of the sizing table, 44 on the backmerge path) and acts
  only on a listing that shows the exact success it wrote as completed; a listing with the right
  ID in another status is not a confirmation. If the listing is absent, older, in another status or
  an error, the pass fails closed: a blocking record is written over the success it cannot
  confirm and the pass fails (it is retried). That failure is an unconfirmed success, and like a
  rate-limited one it never becomes a terminal refusal on the last attempt: the record stays
  pending. The proof is finished at that point, so the listing and the fail-closed write run
  under the write context the work clock cannot cancel, not under the work context that may
  already have expired; the listing and its backoff stop 1.5 s before that context ends, so the
  fail-closed write always has time. If a revocation newer than the pass sits below its record, a fresh
  blocking record that keeps the revocation's start replaces it. The stale success is on top
  for the time between its write and that listing, a second or two; the queued reconcile then
  proves the head again. A record found and patched in place keeps its ID, so a revocation
  written after it stays above it and no listing is needed; and a revocation already in the
  listing a pass reads before writing a success, below another pass's barrier, ends the pass as
  stale work instead of turning that barrier green.
- The final phase of every pass already rereads policy, dev tip, feedback, DCO and roles
  before a success is written.

`TestDevRevocationSticksAgainstAnOlderPassSuccessWrite` pins the boundary (equal to the
margin is older, one second more is newer), `TestDevRevocationSurvivesAnOlderPassThatListedACompletedRecord`
the completed-newest interleaving, and `TestDevRevocationIsNeverRewrittenByAnOlderPass` the
pending and refusal rewrites, and `TestDevPostWriteListingFailsClosedWhenItCannotConfirmTheSuccess` the
lagging, absent and failing listings, `TestDevPostWriteListingWithOurIDAtAStaleStatusIsNotAConfirmation` the
listing that holds the written ID at a stale status, `TestDevPostWriteConfirmationSurvivesAnExpiredWorkContext`
the work clock expiring right after the success write, `TestDevUnconfirmedSuccessStaysPendingOnEveryAttemptIncludingTheLast`
the final attempt, `TestDevRevocationWrittenAfterAnInPlaceSuccessStaysOnTopWithoutAListing` the in-place
write that needs no listing, and `TestDevRevocationBelowAnotherPassBarrierBlocksAnOlderPassSuccess`
the barrier above a revocation.

Residual. The first pass can fail or be cut for reasons other than an exhausted window: a
transient API error, a bad dev ref, a failed build of the publisher, a failed checkout, the
two-minute cut of the publisher or the four-minute job timeout. It cannot write then, and when
the window is exhausted the publishers defer for the same reason. A head the first pass did not
block keeps its stale green until its own publisher runs: about N/2 minutes for N routed heads
at `max-parallel: 2`, or, if that publisher defers, until `rerun-after-reset` reruns it, up to
about 61 minutes after the reset plus the sweep. A head whose first pass succeeded stays blocked
while its reconcile defers; a head whose first pass failed does not. No token other than
`GITHUB_TOKEN` exists until #1598, and the first pass is the cheapest write that can revoke.

Sibling matrices. `ci-queue-worker.yml` has the same `max-parallel: 2`. Its `publish`
workers write PR-head queue admissions, and a stale one only lets a head enter the queue:
the merge group is judged by its own full proof, which never reuses an earlier success, so
a delayed revocation there cannot merge a stale head. `ci-queue-retry.yml` only reruns
failed jobs and publishes nothing, and `ci-check-retirement.yml` only retires unfinished
records. `TestDevGateRevokesEveryRoutedHeadBeforeThrottledWork` pins the dev ordering and
`TestDevRevokeBlocksEveryRoutedHeadWithoutThrottledWork` pins that every routed head gets a
blocking record without any verifier work.

The pending and refusal records say only that the publisher did not finish (it
failed or ran out of its budget) and that merging stays blocked. They name no
cause, because every error reaches them, and the refusal says to fix an error that
persists. A rerun is promised only while attempts remain; the records name what
reassesses the head: a new push to this PR, a feedback result, a push to `main`, the
schedule, or `gh workflow run gate-dev -f pr_number=N` (`gate-queue` for queue
admission). A push to `dev` is not named: it reassesses nothing unless it changed the
dev publisher, or reassesses only the release app's PRs into `dev` when it changed
other `.github/` files, to revoke a stale back-merge waiver. A trace whose feedback or
protection read never returned has nothing to compare there, so that is not movement
and attempt 3 publishes the refusal. A protection read that returned disabled, or a
queue that is off in the reserve, is a different case and is judged as before. A dev
PR that reaches the queue gate gets no budget refusal from here: its pending record is retired by the
next pass, and retirement skips completed records. The last attempt can still leave a
pending record when the budget ends before a trace exists, when the reserve can
neither read nor write, or when the tuple truly moved. That record keeps the text of
the last write that reached it, so it can be the plain fail-safe text, which names
nothing that reassesses the head. #1194 narrows the case of a verdict whose
write lands after the work clock.

`gate-dev` does not run on PR `edited` events. On #1167 and #1173, GitHub filed
every `ci-dev-required` record in the oldest Actions check suite on the head,
whichever workflow owned it, and judged the required check only by the newest
suite of each workflow. A `gate-dev` run for a title or body edit on the same
head therefore hid the record and left the merge waiting for an "expected" check
until a new head arrived. On #1374 the record sat in `ci-feedback`'s suite, and a
body edit started a skipped `ci-feedback` run that hid it the same way. A
workflow that runs when a head first gets suites therefore does not run on
`edited`. Edits start `ci-feedback-retarget.yml` instead, which never runs on
opened, synchronize or reopened, so it never hosts a record. For a base retarget
it calls `ci-feedback.yml` and its lanes are named `retarget / feedback (go)`; a
title or body edit leaves one skipped `retarget` job. The workflow is named
`ci-feedback`, so the existing `gate-dev` and `gate-queue` callbacks reassess the PR
(both accept this workflow's path, see below), and the publisher reads both
workflows' runs and uses the newest useful one. Each title or body edit starts this workflow and leaves a skipped `retarget` run;
each of those runs starts a `requested` callback pass, priced
in the hourly model (both gates drop the `completed` callback of a run that concluded
`skipped`).
The shared name assumes GitHub supersedes suites per workflow file, not per name.
That is unverified: the evidence only shows that other workflows, which had both
another file and another name, did not hide a record. If edits still hide a record
that `ci-feedback` hosts, the fallback is a distinct name in the `gate-dev`
callback filter and the publisher's source list; the `gate-dev` edit needs the
backmerge first.
When the retarget run does not start, because the PR conflicts with its new base
or a fork run awaits approval, the hourly schedule reassesses it.
`scripts/ci/dev_gate_workflow_test.go` refuses any other pull request trigger
type than `closed` on such a workflow, except `perf-pr`'s `ready_for_review` and `gate-queue`'s
`edited`, which remain known exposures. Closing and reopening a PR still reruns
the workflow that hosts the record, so a reopened PR needs a new head. So does a
head that got two suites of one workflow at once, as when a stack's base and head
were force-pushed in the same second on #1375. See the
[handoffs](../handoff/dev-gate-stale-required-check.md)
and [the #1374 follow-up](../handoff/dev-required-check-edited-suite.md).

GitHub judges every PR of a stack by the rules of the stack base, so each layer of
a stack based on `dev` waits for `ci-dev-required` (#1245 to #1247 and #1137 on
2026-11-07), although its own base is a lower layer's branch. The dev publisher
reads the `stack` field GitHub adds to such a PR: `stack{baseRefName}` in GraphQL, while
discovery reads the REST field. If GitHub withdrew the GraphQL field, every PR read would
fail and nothing would be admitted until the query changed. A layer whose stack base is
`dev` is discovered, assessed and published like a dev PR, against the live `dev`
tip. The PR keeps its real base for everything GitHub itself identifies: the
`ci-feedback` run association, role matching and movement checks. The result binds
to the real base as well as the `dev` tip, so retargeting the layer to `dev` is a
new tuple. A stack on `main` or any other branch gets nothing from dev admission.
A malformed `stack` field makes dev admission refuse that PR, and discovery does not
select a PR through its stack, so one bad stack affects neither other PRs nor the
main queue.

A layer's own file list starts at the layer below, so it would hide a lower layer's
CI definition edits that the layer carries into `dev`. For a stacked layer, both the
dev CI-definition check and the `.github/` maintainer-review gate read the compare of
the resolved `dev` tip against the head instead. The publisher passes that tip to
`scripts/ci/check-fork-validation.sh` as `PR_GATE_FILES_BASE`, so both judge one
tuple. A compare that omits its file list, or lists 300 files or more, fails closed,
and the BDFL exemption applies unchanged. Direct dev PRs keep the pull request file list. The DCO and
publisher-contract checks cover the same `dev...head` range. Signature
verification belongs to the GitHub ruleset, not to this gate.

Discovery lists every open PR and selects those whose base or stack base is `dev`.
The `gate-dev` `publish` job still skips `pull_request_target` events for these
PRs, because the publisher contract requires the head's copy of that workflow file to equal
main's (the base's copy may differ only for a backmerge head), so a PR cannot change it. The `ci-feedback`
callback, the hourly schedule and manual dispatch run main's tooling and assess the
stacked heads. A stacked PR that shares its head with another PR is ambiguous,
exactly as two dev PRs would be.

#### One runner wait for a PR event or a feedback callback

Every job waits for its own runner, and the organization's plan runs 20 jobs at once. On
#2147 (2026-12-22) `gate-dev` waited 13.7 minutes for `discover` and then 7.6 minutes for
`dev-publish-<sha>`, so `ci-dev-required` came 18.6 minutes after the feedback run completed.
An event that names its head therefore starts `dev-publish-<sha>` directly:

| Event | Runner waits before | Runner waits now |
| --- | --- | --- |
| PR opened, reopened or closed | 2 | 1 |
| PR synchronize (the new head and the replaced head, side by side) | 2 | 1 |
| Feedback requested, completed or rerun, also for a fork PR, a retarget and a head of two PRs | 2 | 1 |
| Feedback callback for a head without an open dev PR | 1 | 1 |
| First-attempt `in_progress`, a title or body edit that completed, a stacked layer's PR event | 0 | 0 |
| Push to `main`, a push to `dev` that routes PRs, dispatch for every PR (`discover`, `dev-revoke`, `publish`) | 3 | 3 |
| Schedule, dispatch for one PR (it names no head, and the lease needs one) | 2 | 2 |

`TestDevGateRoutesEachEventWithItsRunnerWaits` evaluates the workflow's own expressions for
these events, and `TestDevCallbackFindsItsPRInTheLiveList` covers the head without a dev PR. A push to a dev PR now takes at most 4 runner jobs instead of 7. A pass judges
live state after it gets its runner, so whichever pass gets one after feedback turned green
publishes. The rules for a success are unchanged.

The split between discovery and the writing job stays, in another form. Only head SHAs and the
PR number of the event reach the writing job, and it checks the SHA before use. A callback
does not always name its PR (GitHub lists none for a fork), so the workflow passes `pr` 0 and
the trusted publisher takes the lowest-numbered open dev PR on that head, as
`discover-dev-prs.sh` does. The publisher already read that same list under the same token to
detect a shared head, so no new code parses PR data beside `checks: write`, and no shell does.
`executeDev` then proves the repository, the callback, the PR and the head as before. Routing
runs before the reserve check, so a head without a dev PR ends there and is not deferred. If
the list cannot be read, the job fails and is rerun, and a head that has a `ci-dev-required`
record gets a blocking one first, so an earlier success does not outlive the failure. The
same holds when the work clock runs out before the pass reads anything. That write respects
the reserve: below it the job defers and writes nothing, like any dev pass. If the head's
check list cannot be read either, nothing is written, as before.

Not changed, with the reason:

- `requested` stays. It is the start-of-attempt revocation (#1553). The PR event's own pass
  can read the run list before GitHub shows the new run, and on a head that was green before
  it would then keep the old success until `completed`. In a busy pool a `requested` pass
  usually waits in the head's lease, uses no runner there, and is replaced by `completed`.
- `runs-on` stays `ubuntu-latest`. The one-CPU `ubuntu-slim` runner
  ["follow[s] the same concurrency model as other GitHub-hosted standard runners"](https://docs.github.com/en/actions/reference/runners/github-hosted-runners#single-cpu-runners),
  so it shares the 20 jobs. Only larger runners have
  [their own limit](https://docs.github.com/en/actions/reference/limits#job-concurrency-limits-for-github-hosted-runners),
  and they need a Team or Enterprise plan. GitHub Support can raise the limit on request.
- `ci-queue-gate.yml` needs no such change: its `publish` and `group` jobs already start from
  the event's head. Only its push, schedule and manual runs dispatch workers first.

Residuals:

- A callback for a head without a dev PR now enters that head's lease. It can replace a
  pending pass that would have retired an unfinished `ci-dev-required` record on a closed or
  replaced head. That record stays pending on a commit no open dev PR has, so it admits nothing.
- When the API window is spent, such a callback fails on its list read and is rerun after the
  reset, where a failed `discover` was not. The rerun counts at the full cost of a publisher.
- The blocking record after a failed list read can land on a head whose PR has left dev, where
  nothing retires it. Main does not require `ci-dev-required`, so it blocks no merge there.
  On a dev PR it stays pending after the last attempt, with a message that does not name what
  reassesses the PR: a new event, a push to `main`, the schedule or a dispatch.

`gate-queue` treats a stacked PR like a dev PR. Only main has a queue, so the
`ci-feedback` callback publishes no `ci-queue-required` record on a head whose PR
targets any other branch, and it retires a pending record left by an earlier pass.
Such a PR holds no queue role: it neither protects a queue record from retirement
nor makes a main PR on the same commit ambiguous. A refusal that an older publisher
left on a stacked head stays until the next push, because retirement skips
completed records. A stack's later retarget to main reaches `gate-queue` through its `edited`
event, which admits the PR afresh.

The `gate-queue` publisher and `gate-dev` both answer callbacks whose run path is
`.github/workflows/ci-feedback.yml` or `.github/workflows/ci-feedback-retarget.yml`
(event `pull_request`, an exact open PR head); any other path is refused.
`ci-feedback-retarget.yml` shares the name `ci-feedback` so that the gates select it,
and the path tells the two files apart. The publisher's job condition and its Go
check (`isFeedbackPath`) accept the same two paths (the condition additionally drops
the callback of a retarget run whose conclusion is `skipped`), so a retarget callback is never a
foreign callback and leaves no red run on the default branch's tip, which was the
reason the earlier filter excluded it. A test keeps the condition equal to the paths
the Go check accepts, so a backmerge that teaches the check a new path fails until
the condition follows. A retarget to main also reaches `gate-queue` through its
`edited` pull request event. Such a callback run belongs to the default
branch commit, not the PR head, so it cannot supersede the suite hosting
`ci-dev-required`.

Discovery on a push to `dev` selects no PR, unless the push changed `.github/`. A green
`ci-dev-required` stays valid when `dev` moves: the check is not strict about the base,
and GitHub itself refuses a merge that now conflicts. A push that changed other
`.github/` files reassesses only the release app's open PRs into `dev`, because a
back-merge's workflow-edit waiver requires dev's tip to hold its dev-side `.github/`
files (`check-fork-validation.sh`); the revoke pass blocks them until re-proved. It
reassesses every open PR when the push changed `.github/workflows/ci-dev-gate.yml`,
since the publisher contract compares the base's copy against main's and a backmerge
that repairs it must release PRs refused earlier.
The head's copy must always equal main's. The base's copy may differ
only for a same-repository head that is main's current head or contains it, which the
gate checks through the compare API against the `main` ref it reads from the base
repository (one extra read, spent only on that path). A head containing only an older
main is refused, and every push to main revokes and re-judges open heads, so a backmerge
must contain main's current head. The push's `before` and `after` are compared through the compare
API. A zero or missing `before`, a force push, an invalid SHA, a failed compare, a
range that is neither ahead nor identical, an ahead range with no listed files or a
file list at GitHub's 300-file limit all reassess every PR. A push to `main`, feedback callbacks, manual
dispatch and PR events are unchanged. The schedule re-proves at most five
open dev PRs per run (`DEV_SWEEP_CAP`). The window rotates on a cursor that advances
once per executed run: the number of `gate-dev` schedule runs (one REST read of the
workflow's run list, `event=schedule`, `total_count`), because the real schedule runs
6 to 12 hours apart and a clock cursor repeats windows. PRs are sorted by number and
the start is count x 5 mod open. It reads no check record and writes no state, because
records are rewritten by events and by re-proofs that change nothing, and an order
based on them can starve a PR. Every open PR is re-proved within ceil(open/5)
consecutive runs; a PR opened or closed in between shifts the windows by at most one
cycle. A run that fails or is deferred still advances the count, so within one 30-day epoch the window it skipped
is reached within the next ceil(open/5) consecutive undeferred runs; an epoch boundary restarts the sequence at an arbitrary offset, which can add one more cycle. Deferrals can delay it further: two deferrals one cycle apart skip the same window twice, and a deferral on every k-th run, with k a multiple of the cycle length, skips it each time. A gate run that defers writes no check record, so the event that started it leaves the check as it was; the retry path reruns the deferred or failed publisher job within its attempt bound, and a spent window on the last attempt, or a held check, stays pending until another gate run or the operator command `gh workflow run ci-queue-gate.yml -f pr_number=<n>`. For a PR with no further event the sweep is then the only automatic path to its check. GitHub
returns at most 1,000 results for a filtered list, and retention can delete old runs, so
the count is taken within the current 30-day epoch only (`created` at or after the epoch
start, at most 720 runs) and the epoch number is added as a stable offset: windows are
consecutive within an epoch and the sequence restarts at an arbitrary offset once per
epoch, a shift of at most one cycle (a `shortcut:` in the script; a persisted cursor would
remove it and needs a write the job does not have). If the count cannot be read the clock hour stands in. Unless a bucket can afford
one publisher above the reserve (547) the sweep selects nothing. The cap delays drift detection and recovery of a
missed event by up to that many hours; it removes neither, and no correctness depends
on it, because events and the retry path settle checks first. An empty selection leaves the run green and
skips the publisher job.

A dev publisher whose final checks see `dev`, the rules, the feedback attempt, the
author vouch or the verifier result change publishes its pending barrier and fails, so
the retry reassesses that head within minutes. A moved head instead leaves the job
green, since the new head's own event reassesses it. When only the verifier or vouch
changed, the reserve replaces the barrier with its pending record, and on attempt 3
with the terminal refusal. Any other pending record, or a refusal that a later dev
commit would clear, including one from a transient verifier failure on the first pass,
waits for the next PR event, feedback callback, `main` push, scheduled run or dispatch. GitHub throttles
the schedule to hours, so dispatch when it matters:
`gh workflow run ci-dev-gate.yml --ref main -f pr_number=N`.

The final authority reads of an admission (policy verifier, author vouching, DCO,
feedback) run at once and are judged in their former order; the final role
inventory is still read last. None of them is skipped or reused. The feedback run
lists are read again; only the two feedback workflow definitions (ID, path, name)
are read once per process, and each listed run is checked against them.

The first pass overlaps its independent reads the same way. Once the policy is
live, feedback, the role inventory, the main route check and the dev publisher
contract run together and are judged in their former order; the policy verifier
still starts only after the feedback and role inventory are judged, so a failed
read, a stale head or a group collision spends no verifier run. A read the serial
order would have skipped can still hang until the work deadline and replace a
refusal with the budget message, which blocks just the same. Dev reads main's tip
and publisher bytes beside the ruleset discovery, reads the three publisher copies
together and runs its CI-definition check beside DCO (DCO is judged first). Both
gates read the final PR beside the final policy (a failed or closed PR is judged
first). Dev admission starts from the PR
its routing already read; the final phase re-reads the PR and compares it with
that observation, so the proof is unchanged. Measured locally in dry-run, a dev
admission took about 25 s before and 17 s after on an 83-file PR with workflow
edits, and about 22 s before and 13 s after on small PRs. Runners read faster, so
the hosted saving is smaller, and a slow setup can still overrun and rely on the
rerun. The policy verifier (2.0 s, or 3.6 s when the PR edits workflows) runs twice
and is now the largest remaining cost. Its repeated PR reads are deliberate re-proofs and stay.

Queue publishers retry GitHub reads that fail with HTTP 429, 500, 502, 503 or
504, or with a `gh` failure that reports no status (except authentication and
cancellation): three attempts with 1 and 3 second backoff, never past the
invocation deadline. Writes are never retried. Discovery dispatch, retirement
discovery keep single-attempt reads. After its own check-run write, any publisher
invocation may re-list or re-read while GitHub still trails that write (0.5, 1
and 1.5 s). The barrier and failure confirmations of one pass share one 3 s
budget, and each retirement readback has its own. A different record or a spent
budget refuses as before.

The full-group callback and the group worker are the only invocations that
wait.
- When a successful merge-group run's proof jobs are still listed as
  unfinished or missing, they poll that run's jobs every 20 seconds, then
  repeat the complete reassessment once.
- When other reads keep failing transiently, the full reassessment repeats
  after 20, 40, 80 and then 120 seconds.
- A primary rate limit (HTTP 403 or 429 with the core, or for GraphQL the graphql,
  budget spent) is waited out once when its reset plus 5 seconds fits the job's
  budget (`PR_GATE_DEADLINE`, five minutes from the group step's start); otherwise
  the read fails naming the reset time. A secondary limit ends waiting at once.
  GitHub's GraphQL docs say a primary limit answers HTTP 200 and a secondary one
  200 or 403
  ([GraphQL rate limits](https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api));
  both shapes are handled: an `errors` entry of type `RATE_LIMITED` (the docs name no
  type; GitHub sends this one) or whose message names the rate limit, and a 403 or 429
  whose gh stderr names it.
- A pass that ends on a rate limit never publishes a terminal refusal, even on the
  last run attempt: it leaves the check blocking and pending for a later window.
  Nothing reruns attempt 3 automatically, so a merge-group head in that state is
  completed by the operator command `gh workflow run ci-queue-gate.yml -f pr_number=<n>`;
  the reserve is what makes a group job reaching it rare. A rate limit counts when any
branch of a joined error is one: the work error is joined before the block error, and
the first match alone would miss it.

If GitHub stays incomplete or unreadable for 6 minutes, the publisher writes
the distinct terminal refusal "Merge group proof metadata unavailable", so the
PR can be re-queued instead of waiting for the queue's 120-minute timeout. The
exception is when no pass ever proved the merge group's identity: then the
record stays pending, as before. See the
[transient read handoff](../handoff/queue-proof-transient-reads.md).

Queue jobs run only when `QUEUE_HEAD_WORKERS_ENABLED` is enabled. Before a
new source generation is enabled, drain old unleased compiled publishers and
verify its actual trusted-main lifecycle using the reviewed cutover. Preserve
mandatory queue protection throughout; enabling a variable does not replace
hosted admission and full-group acceptance.

PR [#898](https://github.com/Hikyo-Org/Hikyo/pull/898) landed as `f1022b9c` after
all 16 domains passed in 24m 51s. Trusted-main version-2 probe
[38371444282](https://github.com/Hikyo-Org/Hikyo/actions/runs/38371444282) passed
independent receipt and both-canary neutral-cleanup verification. Guarded
activation enabled workers at 08:51:48 UTC on 13 October 2026; exact source and
mandatory queue protection were unchanged. Ordinary deployed PR admission
within five minutes and a new complete queued group still require measurement.
See the [policy handoff](../handoff/merge-queue-policy.md) for evidence and limits.

The lifecycle probe that gated this activation has been removed now it has served
its purpose. Before re-enabling `QUEUE_HEAD_WORKERS_ENABLED` after any rollback,
restore `ci-check-lifecycle-probe.yml`, `scripts/ci/pr-gate/check_lifecycle.go`, its
`lifecycleName` allowance in `queue_publication.go` and the `--check-lifecycle-probe`
flag together from Git history, and require a passing probe first. The staged publication
hold preserves mandatory queue protection; old unleased templates refuse before
publication and new production writers stay skipped while unset/false.

A complete fresh reconciliation repeats current policy, workflow authority,
author vouch, DCO, source attempt, role/member and historical collision checks.
Only then may an identical terminal binding and outcome require no mutation.
Changed bindings or verdicts create one new queued generation; authenticated
nonterminal generations can be reused. A failed initial owned-history scan
remains an error, but a separate successful recovery scan can authenticate the
current owned record and authorize publication. The original error is retained;
recovery must verify the effective blocking state within the existing reserve.
If that recovery scan also fails, it authorizes no new queue mutation and cannot
establish an effective blocker. An uncertain creation is not retried. When safe creation
fails, a freshly authenticated effective owned record may receive a genuine
failure. This fallback is for an error, never routine pending.
No terminal check is reset, foreign checks are not patched, and complete
historical scans and their existing bounds remain. These final mutable reads
are not an atomic GitHub authority transaction.

In a merge group, `test-race-packages.sh` races with `HIKYO_RACE_SQLITE=skip`, so
tests routed through `gatefixture.SkipSQLiteUnderRace` (the gate fixture for SQLite stores, the app
`devConfig` helper, the `internal/store/migrate` `Test*SQLite` tests and the
`internal/upgradegate` `gateConfig` helper) skip
under the detector (cut 4 of
[CI coverage cuts](../adr/ci-coverage-cuts.md)). The same shard then runs exactly
those tests without race (`HIKYO_RACE_SQLITE=plain`), one anchored `-run` pattern
per package and exact parent path taken from the skip markers in its `go test -json`
stream (so `TestBoth/sqlite` and `TestEscape/with.dot` get separate patterns), and fails unless the tests the plain pass reaches equal the tests the race
pass skipped. The plain pass's JSON stays out of the race timings. In a merge
group the race shard also restores the shared `go-test-v2` entry read-only (the
disk reservation before it runs on every event), so the plain pass reuses
non-race objects instead of compiling them cold: in trial run 50922577981 it took
55, 102 and 74 s instead of 245, 325 and 192 s on race shards 0, 2 and 10, and in
queue run 50968619745 the 19 plain passes took 1,056 s against about 3,060 s
before, for 371 s of restore. It writes no cache. Full race runs have no plain
pass and skip the restore. Every other
event races the SQLite tests too. Do not narrow instrumentation with
`-gcflags=<pattern>=-race=false` instead: a package compiled without the detector
can supply the binary's only copy of a generic like `sync.Map`'s, stripping
instrumentation from std and Hikyo code (see the cut).

Race weights come from the `race-timings-*` JSON artifacts of full race runs whose
race invocations all passed (their timings check may be red), named by
`raceWeightsSource` in the planner (currently `ci-dev-race` run 53199887768 on dev
ac77a8d5c, applied over `ci-dev-race` run 52649622481 on dev 2fb9ef982 and `ci-main` run
52152795974 on main 643b33609, all 19 shards).
The main run supplies the test that only main still has: targets a later run does not
observe keep their weights, so a few entries are older than all three runs. When main's
tests are slower than dev's, dev's run would drop targets that stay slow on main, so
then apply a main run last. `internal/store/migrate` used to break the 600-second
invocation budget below in that order: it ran as one package and took 671 to 705 seconds
in the four full runs from 2026-12-26 to 2026-12-29. It is a split suite now, so either
order fits. Applying dev last leaves some targets that took over a second in the main run
without a weight, because they took at most one second in the dev run. The dev run
races every test, SQLite ones included; the merge queue's shards, which skip
SQLite-engine tests under race, finish below these weights.
Regenerate them with the planner itself, never by hand:

```sh
timings=$(mktemp -d)
gh run download RUN_ID --pattern 'race-timings-*' --dir "$timings"
go run ./scripts/ci/analysis-shards-go race-weights --root . --timings "$timings" \
  --source 'ci-dev run RUN_ID on dev SHA (DATE)'
```

It sums package elapsed across shards, takes the top-level targets of split
suites above one second, quarters paused targets, keeps unobserved prior
weights, and refuses a run with any failed or unfinished invocation, or unless
it holds exactly `race-timings-0` through one below ci.yml's `race_count`, so
regenerate before changing `race_count` (the 19th shard was added after
regenerating from an 18-shard run). The planner
still weighs targets missing from its tables at one second, so each race shard
ends with a `Check race timings against planner weights` step that runs
`check-race-timings` under `always()`. It fails when one invocation spends more
than 60 seconds beyond the one-second fallback in untimed targets, or in an
untimed package, listing them with the
regenerate command. It also fails when the stream ends with no package result while
untimed work was still running, because nothing says how long that ran (#1758). The scheduler streams `go test -json` to the timings file as
it runs, so a shard cancelled at its job timeout is checked too (#1746). With
these weights, 19 shards schedule at most 784 seconds on main's tree and 813 on dev's,
1295 and 1340 seconds with the margin below. Complete target discovery and database serialization are unchanged.
The planner prefers shards where each package's modelled `go test` invocation
stays within a 600-second budget, half of the 20-minute `-timeout`, before it
balances shard totals. The budget is a preference, not a guarantee: when no
shard fits, `bestRaceShard` places the unit on the cheapest shard. The planner
test fails if the repository's plan has any invocation over the budget, and it
schedules every shard the way `test-race-packages.sh` runs it (two `xargs`
lanes in shard order, then the filtered app and service suites one at a time),
requiring 1.5 times that wall plus 120 seconds of job overhead to fit the
30-minute job limit. The race shard count went to 18 because a
merge group plans with the base branch's planner but takes the shard count from
the merge ref. Main's previous planner put race shard 6 at the job limit in
merge groups 45168962693 and 45175593611, at least about 1.2 times its
scheduled wall (the app suite was cancelled 287 seconds in). At 18 shards that
planner schedules at most 1101 seconds, 1772 seconds with margin, only about 28
seconds under the limit. Its greedy placement is sensitive to the inventory:
adding one 1-second package to main's tree moved its worst 18-shard plan to
1189 seconds, 1903 seconds with margin. That residual risk lasts until this
planner lands on main, because the ceiling test checks only the current
planner.
This model is not hosted latency proof. Merge groups plan with the base
branch's planner, so the new weights take effect after they land on main and
are backmerged to dev.

Trusted-main probes demonstrated that omitting terminal reset fields retains
completed/success and that the explicit-null candidate is rejected. Those
canaries were cleaned up to neutral; neither protocol authorized activation.
The immutable-verdict protocol instead uses creation and nonterminal updates;
its actual workflow-token acceptance was independently verified before activation.
The legacy `ci-required-next` publisher is retired. The hourly sweep cancels
unfinished records on recent main commits. Those on closed or superseded PR heads
stay queued until someone dispatches that exact head. None are required checks.

## Reading historical check results

PR-head checks and the tested merge group are different identities; the landed
main commit can be the exact tested group SHA. Historical pending
`ci-required-next` and `ci-queue-required` records are synthetic verdicts, not
allocated runners or running tests. Closed and obsolete callbacks retire only
authenticated unfinished records after complete live-role checks. Successful
and failed terminal verdicts remain immutable. Retirement records `cancelled`,
which can leave a historical commit's aggregate badge red; it does not turn
unvalidated history green.
Compare the exact SHA, context, App and source binding with actual job steps and
runner assignment before diagnosing capacity or test failure.

Historical third-party review and optional performance-measurement results
remain separate evidence from the required all-16 suite. Required benchmark
smoke and floor enforcement still run; an optional paid measurement's skip or
failure does not remove them. Likewise, failed non-required diagnostics
record diagnostic failures, even after product validation passes. A green main
summary or a neutral canary does not erase an earlier failed result, and a stale
merged-head placeholder does not authorize a later merge. Inspect the current
required proof and resolve actual failures without deleting or bypassing checks.

Useful feedback and dependency checks supersede earlier revisions of the same
PR. Irrelevant metadata events have separate concurrency groups.

Run retirement is asynchronous and never supplies validation. It authenticates
the trusted merge-group workflow, repository, branch, attempt and complete live
roles, and requires the original group ref to be missing or moved. It rereads
that evidence before cancellation and verifies terminal state afterward. The
sweep has 120-second, 180-API-call and ten-cancellation bounds; incomplete
inventory or ambiguous state fails closed. Neither retirement workflow removes
required domains or adds a full suite after merge.

Check retirement has an hourly fallback and input-free manual backlog sweep.
Discovery reads the newest 1,000 main commits without holding a writer lease,
then routes effective pending contexts to the existing context-specific leases.
The logged `history_scope` distinguishes complete ancestry from a limited recent
window, including its immutable snapshot, scanned count and continuation cursor.
Older history uses exact-head backfill.

Discovery does not read a commit whose rollup state is `SUCCESS`. The history
query also reads each commit's check run counts by state, and the latest and
finished run counts of its oldest `github-actions` suite. A commit with at most 900
suites is not read further when both show only finished runs. The oldest suite is
counted because the rollup leaves out suites of `workflow_run`, `schedule` and
similar events, and GitHub puts the runs a publisher creates in the oldest suite.
That placement is observed, not documented by GitHub.

REST lists a commit's runs from only
its newest 1,000 check suites, so a candidate with more than 1,000 latest check
records or more than 900 suites (counted in the history query, with a margin for
suites added before REST reads it) is read differently: a GraphQL scan of its
`github-actions` suites compares each suite's latest and finished run counts,
and REST reads only the suites where they differ. Suite status is not used;
GitHub reports a suite completed while a synthetic run in it is still queued.
The retire and reporter owners read the same way: past 900 suites (a count read
before every listing) they list a check's runs only in the `github-actions`
suites that hold runs of its name, one REST listing per suite, so a context on an
oversized commit is routed, retired and found by the reporter like any other.
Queue admission lists a head's checks at least three times inside its 45-second
read budget and each listing repeats the scan (about 1.4 s per 100 suites for the
owners' scan). Past 900 suites admission may time out; at 1,000 the scans alone
take about 42 s. It then fails closed and the PR needs a new head.
Because those reads open only `github-actions` suites, the owners also list the
name by commit and refuse another app's same-name record there, as a listing by
commit alone did, each by its own rule. The queue verdict refuses any other
app's same-name record. The controller and retirement refuse one only when its
external ID carries the controller prefix or it has the `github-actions` app ID
or slug. The reporter refuses one only when its external ID matches the
report's. A head may gain suites during a scan: the scan is complete when it saw as
many suites as its last page counts, and refuses otherwise. The
controller and the queue verdict refuse a `github-actions` record the listing by
commit shows but the suite inventory lacks, instead of treating it as absent,
whether or not its external ID carries the controller prefix; the reporter
compares only records with the report's external ID. At 900 suites or fewer each
owner reads the commit listing, then counts every app's suites again and
refuses if the count has passed 900, since REST could then have left an older
suite out of the listing. Retirement discovery does the same after its commit
read and then reads by suite instead of refusing.
Both use the shared `scripts/ci/checksuites` reader. A suite inventory that
cannot be completed, a run reported by two suites, or a check in more than 100
suites refuses instead of listing partially. Discovery refuses all targets on
API failures, incomplete pages, more than 10,000 `github-actions` suites or 100
unfinished suites on a candidate, more than 1,000 records in one suite's listing
or more than 100 target heads. When a commit gains checks while REST lists them,
discovery scans its suites instead. All commits that need reading share one pool
of four workers, so oversized commits overlap.
Discovery has a five-minute deadline. On 2026-12-23 a full window took about three
minutes, nearly all of it for the 108 suite pages of four oversized commits. The
largest had 5,522 suites, and one commit's pages run one after another at about
2 to 3 s each. So the deadline, not the suite cap, still bounds oversized commits.
Running out of time after suite pages reports how many pages and history pages
were read. Window completion is not
evidence that all history was cleaned.
Legacy observer heads run in batches of at most ten unique heads concurrently
under their one global lease and compiled executable. Every child is awaited,
then failures are reported together. This bounds batch duration by the slowest
controller rather than ten sequential deadlines without adding runner jobs.
Targeted manual dispatch accepts one full `head` SHA.
See the [repair handoff](../handoff/ci-retirement-2026-10.md) for measurements,
historical limitations and verification commands.
