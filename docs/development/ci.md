# CI guide

Feature PRs target **dev** and receive automatic **ci-feedback**. Required
**ci-dev-required** admission verifies the exact head's three feedback lanes,
signatures/DCO, fork vouch and trusted workflow authority. Dev has no full merge
queue. Each merged dev SHA requests full **ci-dev** integration validation:
one active run finishes, with only the newest pending run retained.

Frozen release candidates target **main** and enter its mandatory single-entry
queue. **ci-queue-required** admits the exact PR head and then requires complete
current-base merge-group proof. Branches under `release/` always select all 16
domains. Dev movement never cancels a fixed candidate's validation.

Stable consumers and signed nightlies can reuse authenticated complete proof for
the identical landed commit. Nightlies are built and signed from main as before.
**nightly-promote** lands the last fully green dev commit on main through the
queue first, so every main commit has queue proof. See the [branching guide](branching.md)
for activation, promotion and operator commands.

## Choose a task

| What you need | Actions workflow | What it does |
| --- | --- | --- |
| Check each pushed commit | `ci-feedback` | Selected formatting, compilation, lint, package tests, workflow and docs checks on the exact PR head. Four-minute runner deadline includes setup; queue time is separate. A base retarget runs the same lanes through `ci-feedback-retarget.yml`, whose runs are also named `ci-feedback`. The supply-chain fixtures job is the one dated exception below. |
| Refresh the bounded feedback compiler cache | `cache-seed-feedback-backend` | Daily or manual, trusted main only. Compiles application, CLI and CI tooling exports without DWARF in a fresh dedicated directory, checks its size and file count, then publishes the version-2 seed that the application and tooling feedback lanes read. Dispatch it manually after this workflow changes or a `go.mod`/`go.sum` change lands. |
| Refresh the production-fixture compiler cache | `cache-seed-feedback` | Daily or manual, trusted main only. Publishes the version-1 CLI/CI seed with default compiler flags. Only `source-artifact-security` in the full suite reads it; feedback no longer does. |
| Refresh the shared race compiler cache | `cache-seed-race` | Daily or manual, trusted main only. Compiles every race-instrumented package and test dependency without running tests, then publishes the single cache that all merge-group race shards and the reliability race suite restore. Run it manually after a `go.mod`/`go.sum` change lands. |
| Refresh the lint driver compiler cache | `cache-seed-lint` | Daily or manual, trusted main only. Prepares the lint matrix compiler cache and runs the `internal/lint` tests in a fresh cache, then publishes one entry per ISO week that `test_core_serial` and `ci-advisory-invariants` restore by prefix. Its key follows `go.mod`, `go.sum`, the tool modules, the runner toolchain and the week, so a seed is at most a week stale. Expect up to two seeds during a weekly rotation, plus one per module change; superseded seeds go idle and age out after seven days. Run it manually after a dependency or toolchain change on main. |
| Refresh the pinned tool downloads | `cache-seed-tools` | Daily or manual, trusted main only. Downloads each checksum-pinned release file (ShellCheck, kind, Cosign, Node, Helm, the Calico manifest) with bounded backoff and publishes one entry per `scripts/ci/pinned-tools/<name>.pin`. `lint`, `supply-chain-checks`, `k8s-e2e`, reliability and `ci-feedback` restore it so a GitHub release outage does not fail them. Dispatch it manually after a pin file changes. |
| Run repository invariants before queueing | `ci-advisory-invariants` | Advisory, per PR push touching Go code, the golangci-lint config, workflows, Git hooks, scripts, release policy, or the store, lint fixture and web e2e inputs those suites read. Runs the `internal/boundary`, `internal/lint` and `scripts/ci` suites on the exact PR head. Not a required context; the queue still runs everything. |
| Cross-check new Go module pins | `ci-advisory-module-origins` | PRs that change any `go.mod` or `go.sum`. Fetches each new or changed module version from its VCS origin and compares hashes. Not a required context; the merge queue repeats the check as a blocking step. See [build input cross-checks](#build-input-cross-checks). |
| Run the Storybook suite before merge | `ci-advisory-storybook` | Advisory, per PR push touching `web/`, `clients/ts/`, `.nvmrc`, the root `package.json`, `docs/site/scripts/test-csp.mjs`, `scripts/ci/storybook-suite.sh` or the workflow's setup helpers (`install-corepack.sh`, `export-pnpm-cache.sh`). Runs the same commands as the `storybook` job in `ci.yml` (story tests in both palettes, production build, theme and docs checks, static demo) on the exact PR head in the Playwright container. The pre-push hook runs the same script locally. Not a required context; `ci-dev` and the queue still run the job. |
| Run the supply-chain fixtures before merge | `ci-feedback` jobs `select supply-chain fixtures` and `supply-chain fixtures` | Required on dev through `ci-dev-required`. The selection job runs the base commit's copy of `scripts/ci/select-supply-chain-fixtures.sh` against the base commit's `scripts/ci/supply-chain-fixture-inputs.txt` and the PR's diff: a listed path (an entry ending in `/` selects its tree) or a change to the steps of the `ci.yml` `supply-chain-checks` job selects the fixtures. The PR cannot rewrite the rule that judges it, and the selection does not use the path classifier. Only when the base's `ci-feedback.yml` has no selection job yet (the PR that introduces it) does the step skip the selector and run the fixtures; a base with the job but no selector fails the step. That bootstrap branch goes once main and dev both carry the selector. The fixtures job replays the `run:` steps of that `ci.yml` job with `scripts/ci/run-job-steps` (honouring step timeouts, skipping the cache-preparation steps and any step gated exactly on `github.event_name == 'merge_group'`, which GitHub skips in a pull request run too), so a fixture added to the job runs here too. It restores the Go module cache like the feedback lanes, runs in parallel with them and keeps its own 20-minute timeout. The gate (`scripts/ci/pr-gate`) does not trust the selection job, which executes the PR's own merge commit: it requires both jobs by name, exactly once each, and when the fixtures job was skipped it recomputes the selection from the base list and the PR's changed files (plus the list, the selector, `ci-feedback.yml` and the `ci.yml` job steps) and refuses admission if the fixtures were required. The feedback lanes keep their existing baseline: they run the merge commit's own tooling. Two contract tests guard the inputs independently: `TestSupplyChainInputListCoversEveryInput` (`supply_chain_guards_test.go`) requires the list to cover every input derived from the job, including the data files its scripts read, and `TestSupplyChainFixtureInputsSelectTheJob` (`supply_chain_inputs_test.go`) requires the classifier to select the job for each of them (merge queue and `ci-dev`). Exception to the four-minute feedback deadline (2026-11-26, #1587, which changed `.githooks/pre-push`, passed PR CI and then broke `check-commit-signatures_test.sh` on dev): a PR that selects the fixtures waits for this job, whose duration is pending measurement from the first hosted run of `ci-feedback`. Over the 60 days to 2026-11-26, the exact inputs select 45% of first-parent merges to dev (171 of 382) and 58% of those to main (130 of 226); that was measured on the 217-entry list of that day, before script-directory and `__file__` references were resolved, so the 331-entry list selects more and the rates are unmeasured until re-run (no script produces them). A merge-group change that touches only a supply-chain-data path such as `docs/operations/security-maintenance.md` also selects `supply-chain-checks`, so it takes full validation instead of the docs fast path. A docs-only edit to `docs/adr/oss-mechanics.md`, `docs/adr/system-architecture.md`, `docs/site/public/.well-known/security.txt` or `docs/site/src/content/docs/docs/installation.mdx` or `meta.json` also runs the fixtures: the job names `scripts/ci` as a Go-package directory (`go test ./scripts/ci -run …`), so the input derivation scans every script there, including `check-oss-policy_test.sh`, which copies those files but which the job never runs; narrowing that scan is #1744. Earlier measurements: the first list of code files alone selected 21% and 34%, the changed-path class trigger 62% and 74%. Unselected PRs pay only the short selection job. |
| Lint new Go code | `ci-advisory-golangci` | Advisory, per PR push touching Go files, `go.mod`, `go.sum`, `.golangci.yml`, `.golangci-strict.yml`, `scripts/ci/golangci-lint-new.sh`, its version pin or `scripts/ci/run-go-tool.sh`. Runs golangci-lint (version in `scripts/ci/golangci-lint-version`, rules in `.golangci.yml`: errcheck, errorlint, noctx, staticcheck `SA*` except `SA4006`/`SA4009`, `QF1001`/`QF1003`, gosec G115/G204/G306 outside tests) and reports only issues on lines changed since the merge base, so the existing baseline of those rules is not enforced. A second strict pass runs wastedassign, unused and staticcheck `SA4006`/`SA4009` (`.golangci-strict.yml`) on every whole changed package (a moved file counts for both packages), because those rules hold at zero across the repo. Run it locally with `scripts/ci/golangci-lint-new.sh <base>`; the pre-push hook runs it too (`HIKYO_PREPUSH_GOLANGCI=skip` opts out). Lints only the default build (not other-OS files or `ui`, `k8se2e`, `floor*` tags); type errors are always reported in full. Restores caches only, saves none. Not a required context and in no required job or fast-feedback lane. |
| Lint the desktop module | `ci-advisory-golangci-desktop` | Advisory, per PR push touching `desktop/`, `.golangci.yml`, `.golangci-strict.yml`, `scripts/ci/golangci-lint-version`, `scripts/ci/run-go-tool.sh` or the workflow itself. Pinned `golangci-lint` over the whole nested module on macOS; a Linux pre-job skips the macOS job where `desktop/go.mod` does not exist. The strict pass runs only where `.golangci-strict.yml` exists. |
| Validate integrated development | `ci-dev` | Complete read-only graph for the merged dev SHA; finishes one active run and coalesces pending work. |
| Prove queued release candidates | `ci-merge-group` | Queue `checks_requested` runs the complete graph, including benchmark smoke and all 16 domains. Trusted `ci-queue-required` publication authorizes only the exact current group. |
| Validate all of main | `ci-main` | Weekly or manual full graph, including development snapshot artifacts. The schedule is the automatic writer of main-scoped compile caches. |
| Run maintenance checks | `reliability` | Choose `security`, `gitlab`, `reporting`, `race`, `channel`, or `all`. Original schedules run their matching suites. |
| Prove release hardware/restore acceptance | `release-acceptance` | Choose `backup-restore`, `operator`, or `all`. Existing custody secrets stay confined to the backup step. This does not publish a release. |
| Run operations-floor acceptance | `release-ops-floor` | Native ARM64/AMD64 operator diagnostics; also runs for relevant PR changes. |
| Measure performance | `perf-codspeed` or `perf-control` | Measurements preserve the paid-run budget. Required benchmark smoke does not use paid runners. |
| Validate desktop nightly | `nightly-desktop` | Daily at 03:41 UTC or manual on main. Runs the macOS desktop validation against the dev and main heads and keeps one `ci: nightly desktop validation failing` issue open until a green night. Advisory: not required by dev or the queue. |
| Promote dev to main for the nightly | `nightly-promote` | Daily at 22:17 UTC or manual on main. First back-merges main into dev through a `backmerge/auto-*` PR with auto-merge when dev lacks real main commits (also right after each merged same-repository PR into main whose head is not `release/nightly-*`, so fork PRs wait for the next run; stuck after 6 hours or a conflict fails the run; a hand-made `backmerge/*` PR takes precedence). Then opens a `release/nightly-*` PR for the last green dev commit when main lacks it and queues it. A merged promotion starts the nightly. |
| Publish nightly builds | `nightly-release` | Scheduled publication or the repository-dispatch path, built and signed from main after complete verified source proof of that exact commit. A commit that is already published is skipped. The independent `promotion-health` job fails the run when the latest scheduled or manual `nightly-promote` run did not succeed or none completed in 36 hours, without blocking publication. |
| Check compatibility before tagging | `release-compatibility-check` | Manual, on main, read-only. For a given `X.Y.Z` it generates the upgrade-compatibility declaration at main's tip and compares it with the highest earlier stable release's signed declaration, and requires the reviewed release-source edge from that release (see [online signing](../release/online-signing.md)). It tags and publishes nothing and `release-build` does not depend on it. Dispatch works only from main, so it goes live when a promotion lands it there. |
| Prepare the security patch tag | `security-patch-plan` | Every push to main, hourly, or manual on main. Read-only plan job, then an issue job that writes the one issue "Security patch release: maintainer action needed" with the exact tag and ceremony commands for a merged Dependabot security update, or closes it. Tags and publishes nothing (see [online signing](../release/online-signing.md)). Its triggers run only from main, so it goes live when a promotion lands it there. |
| Publish stable releases | `release-build` | Signed tag pipeline consuming exact-source full proof; artifact acceptance remains fresh. |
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

The source contains 48 YAML workflow files. GitHub's sidebar also contains
provider-generated and historical entries; deleting YAML does not erase history.

| Responsibility | Files | Why they remain separate |
| --- | --- | --- |
| Validation | `ci-feedback.yml`, `ci-feedback-retarget.yml`, `ci-dev.yml`, `ci-main.yml`, `ci-merge-group.yml`, `ci.yml` | Fast per-commit feedback and full validation have different costs. Event entry points share a complete graph. PR code executes outside privileged controller contexts. |
| Advisory PR checks | `ci-dependency-compatibility.yml`, `ci-golangci.yml`, `ci-invariants.yml`, `ci-storybook.yml` | Read-only early signals for dependency bumps, new-code static analysis, repository-invariant suites that otherwise fail only in the serial queue, and the Storybook suite that otherwise runs only after merge to dev. None is a required context. |
| Trusted gates | `ci-dev-gate.yml`, `ci-queue-gate.yml`, `ci-queue-worker.yml`, `ci-queue-retry.yml` | Trusted callbacks publish dev admission and queue admission/group proof; the retry workflow reruns a failed head publisher or group job (see [Queue publisher head leases](#queue-publisher-head-leases)). Queued checks do not hold a polling runner; only a completed merge group whose GitHub job metadata lags, or whose reads fail transiently, is re-read for a bounded window. |
| Retired checks | `ci-check-retirement.yml` | Trusted asynchronous cleanup of authenticated unfinished synthetic records, with the existing writer leases and live-role checks. Never grants merge proof. |
| Superseded runs | `ci-run-retirement.yml` | Bounded asynchronous cancellation of authenticated obsolete merge-group runs. Preserves active PR/group/default-branch roles and verifies terminal readback. |
| Security feed freshness | `security-feed-freshness.yml` | Reads what installations read, on its own schedule and credentials, because the publisher cannot be trusted to report its own staleness. Inert until `HIKYO_SECURITY_FEED_ENABLED` is `true`. |
| Dev issue closing | `dev-close-issues.yml` | After a merge into dev, closes the open issues the PR body names with a closing keyword and a bare `#N` (GitHub does this only for the default branch). Keywords in code or HTML comments and Dependabot PRs are ignored. `pull_request_target` with no checkout; the only write is `issues`. |
| Reporting | `dco-report.yml`, `fuzz-report.yml`, `startup-report.yml` | Write-capable reports execute trusted code separately from PR validation. `fuzz-report.yml` also keeps the one issue open while dev is red. `startup-report.yml` keeps one issue open while a workflow's latest `pull_request_target` run failed to start or cannot be read, which otherwise posts no check, and closes it once they all start again. Alert issues count only those `github-actions[bot]` opened, because anyone can open an issue with the same title. |
| Queue diagnostics | `ci-queue-report.yml` | Mirror merge-group progress onto the PR head (title shows failures and progress; the summary links the run). Neither grants merge authority. |
| Performance | `benchmark-control.yml`, `pr-benchmark.yml`, `codspeed.yml`, `matrix-performance.yml`, `floor-bench.yml` | Budget control, PR measurement, main measurement, browser measurement, and native floor enforcement retain distinct trust/hardware contracts. |
| Nightly desktop | `nightly-desktop.yml` | Advisory macOS validation of the dev and main heads (owner decision 2026-11-25), kept off the dev and queue critical paths. Holds the only `issues: write` permission in its own report job. |
| Maintenance | `reliability.yml` | Original daily security and weekly integration/race/channel checks, plus one manual menu. |
| Compiler cache seeds | `ci-feedback-backend-cache.yml`, `ci-feedback-cache.yml`, `ci-race-cache.yml`, `ci-lint-cache.yml` | Trusted-main-only producers of Go build entries. PR feedback, source-artifact validation, race shards, the reliability race suite, `test_core_serial` and the advisory invariants job only read them. One shared race entry replaces twelve per-shard entries that could not fit the 10 GB repository cache budget together. |
| Pinned tool seed | `ci-tool-cache.yml` | Trusted-main-only producer of the pinned release-file entries. Every other workflow only restores them, and the helper verifies each file's SHA-256 before use, so a poisoned or stale entry cannot run. |
| Release preparation | `release-compatibility-check.yml`, `security-patch-plan.yml` | Both are read-only and tag nothing. The compatibility check is a manual pre-tag comparison; the planner keeps one issue with the commands for the signed tag. Both need the default branch, so they go live at promotion. |
| Release acceptance | `release-acceptance.yml`, `ops-floor.yml` | Manual secret-bearing acceptance is separate from PR-capable operations validation. |
| Publication | `nightly-promote.yml`, `nightly.yml`, `nightly-manual.yml`, `release.yml`, `apple-release-recovery.yml`, `security-release.yml`, `security-feed.yml`, `docs.yml` | Promotion, nightly, stable tags, the security feed, and Pages retain separate credentials and gates. Promotion opens its PR as the nightly App, because a PR opened with the workflow token starts no CI. |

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

## Coverage and trust rules

Fast feedback selects inexpensive checks and reports a verdict for each distinct
pushed head. It does not run every integration, race, or fuzz test. Go feedback
compiles changed package owners, without a reverse-importer scan; a completely
deleted package can leave broken imports that only full validation exposes.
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

### Desktop shell (macOS)

`desktop/` is a nested Go module (the Wails shell, #1215). Wails, cgo and WebKit
must never reach the root build, so the root lanes and the root module never load it; they cannot
(`go list ./desktop/...` from the root is an error) and `golangci-lint-new.sh`
lints it from inside `desktop/` instead.

**Owner decision 2026-11-25** ([ci-coverage-cuts ADR](../adr/ci-coverage-cuts.md)):
desktop validation is not part of `ci.yml`, so it gates neither `ci-dev` nor the
merge queue. The `macos-15` job was not acquired in 5 of 21 `ci-dev` attempts and kept
dev red. `nightly-desktop.yml` owns it instead, daily at 03:41 UTC or by manual
dispatch on main:

1. A `heads` job pins the dev and main commits and picks each leg's runner: `macos-15`
   (paid minutes) where `desktop/go.mod` exists at that commit, `ubuntu-latest` where
   it does not (main before promotion), so a boundary-only leg cannot fail on macOS
   capacity. `desktop-dev` and `desktop-main` each check out their exact commit, with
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
4. A `report` job runs with `issues: write` and `actions: read` only, no checkout and no repository code.
   When either leg is not `success` (a runner that is never acquired is reported as
   `cancelled`), it looks the issue up by the `ci-nightly-desktop` label plus an exact title, marker and
   bot-author match, then opens or comments on the one issue titled `ci: nightly desktop
   validation failing` with the run link and each branch's head SHA and result, then
   fails, so the run stays red. It runs only on main; a manual run from another ref skips
   it. A later green night closes the issue with a comment, but only from the newest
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
`go-mod-tidy`, which runs `go mod tidy -diff` at the root and in `desktop/` (#1599). The frozen conservation baseline is exact again: `desktop` is not a
domain.

Every merge group selects all domains from the trusted
[job registry](../../scripts/ci/ci-job-registry.json), using the immutable current
base's [classifier](../../scripts/ci/classify-changed-paths.sh). All previous test,
race, fuzz, web, integration, docs, native-floor, supply-chain, and release
snapshot checks remain mandatory. The frozen conservation baseline rejects
removed or weakened execution; exact additive demo and benchmark steps are
checked separately. Benchmark smoke exercises every benchmark in the same five
packages once, inside `test_core`; a failure fails that required job.
`internal/app` and `internal/lint` (database drops and cross-platform compiler
loads that must not contend with the concurrent package pool) run alone, app
then lint, in the parallel required job `test_core_serial` via
`scripts/ci/test-core-packages.sh serial`; `test_core` runs every other package.

The trusted queue publisher binds repository, merge-group workflow, run, attempt,
exact group head, and live main. PR-controlled artifacts are not executable policy. Workflow byte identity normally matches trusted
main; the existing explicit exact-head workflow-change approval policy remains
the sole exception. Revoked or stale approval does not authorize a later head.
An admission result is neither source review nor full merge proof. Fork vouching and
GitHub's fork-run approval remain separate admission boundaries.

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
leaves old blobs behind, under the same one-minute step limit. `fast-feedback.sh` fetches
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
set and all of one kind and, for non-group jobs, their combined cost (42 reads each) still leaves the reserve (`remaining - n x 42 >= 480`). Two or more non-group jobs that are the run's whole failed set and fit one by one but not together are all held (`exhausted=true`, no request) and handed to the wait, which reruns the set once the window has reset and the set's full cost fits above the reserve; rerunning only one would strand the rest, because the next attempt lists only its own jobs. The wait gives a run-level entry no special treatment: it is released only when its full cost fits above the floor, and otherwise held like any job. A run-level entry cut down to one job after a newer run takes some of its heads carries one job's cost. Known limits, routed to #1598 together: a set whose full cost exceeds what any fresh window gives non-group work (n x 42 above 520 on a 1000-request window: 13 or more publishers) never fits and stays held, and the operator must act; a set of 12 is usually held too, because the sweep's own listings and other callers spend after the reset and 12 x 42 needs about 984 left (an 11-set tolerates about 58 requests spent); and a run that also failed another job takes the single-job path below, which strands its siblings. Otherwise the highest-priority job (a group job first) is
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
and any other job is rerun only while its expected cost (42 reads) still leaves the
reserve (see "API reserve for merge-queue groups" below), which is also the threshold
below which the job defers itself (it defers when `remaining - 42 < 480`, in either
bucket); the others are held and handed straight to the wait, so a deferral costs
no attempt it cannot recover. That job is a designed wait: it sleeps
until the window's reset plus 5 seconds (refusing a reset more than 61 minutes away),
re-reads `rate_limit`, then reruns, group jobs first, every qualifying failed
job of the last three hours from the three publisher workflows, under the same trust
rule and attempt bound. It pages through every failed and cancelled run of that period
(status and `created` filters, `--paginate`), with no fixed run count, and requests one
rerun per run as above. A window that has already recovered when the job starts (a reset
passed in between, or the sleeper queued behind another) skips only the sleep; the sweep
still runs. If a non-group job then does not fit above the reserve (remaining between 480
and 521, say), the job waits for the reset once and releases the held set once; a hold
that only group jobs suffer also waits for the reset once and releases the held group jobs, newest run per job name first (job names carry the kind and head, `group-<head>` for a group worker job and `publish-<head>` otherwise, so a group job is classified as a group job). The wait never sleeps past 66 minutes from its start (the second sleep is capped at the time left minus the 65 seconds the budget read after it can back off) and names the held jobs when the reset is later. The reruns are spaced 15 seconds apart. A released rerun spends only after
it starts, so the live `rate_limit` does not show it yet: each is counted at its expected
cost (41 reads for a group job, 42 otherwise) against the live remaining minus every rerun released so far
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
reserve of 480 requests of the 1,000 per hour. Every job that does not gate a
merge-queue head (dev publishers, queue PR-admission publishers and head workers, the
retirement jobs, the retry reruns of such jobs, and the scheduled dev sweep) first
reads `rate_limit`, which costs nothing, and defers while either the core or the
graphql bucket would be left with fewer than 480 after the job's own expected cost
(42 reads), that is, below 522: it spends and writes nothing, its Reconcile
step fails, and the retry and wait workflows rerun it after the reset. A retirement
job (`tidy-checks`) is not one the retry follows: its deferral is completed by the next
hourly discovery, a push or a manual dispatch, which is acceptable because it only
retires records of heads that are no longer active and so gates no merge. To a
contributor a deferral looks like a red gate job whose log says "deferred: ... too few to
leave the 480 kept for merge-group jobs after this job's own 42; this job spent nothing and
is rerun after the reset"; the
retry hands it to the wait job, which reruns it after the reset. The last run attempt
spends instead of deferring, since nothing reruns after it; a spent window there ends as
the rate-limited final attempt, which stays pending. For a non-group job that is a
residual too: nothing completes it automatically, and the operator command
`gh workflow run ci-queue-gate.yml -f pr_number=<n>` (or, for a dev PR, a new push or the
next sweep) does. A group job
(plain `--queue`, `--head-worker group`, the group repair and the worker dispatch) may
spend into the reserve and is rerun first. The number is the measured group cost (about 41
calls) times two overlapping merge groups (`max_entries_to_build` is 1, and merge CI of
36 to 73 minutes lets at most two finish in one window) times three attempts: 246, plus the 232 requests an hour that nothing can defer
(event discovery 102, retry listings about 30, other workflows about 100): 478, rounded to 480. This is the
original derivation, which assumed nothing else spends; the honest bound, which exceeds 480, is the sizing
table of the interim exception below. It lives in `groupReserve` (`scripts/ci/pr-gate/reserve.go`),
`reserve=480` in `ci-queue-retry.yml` and `scripts/ci/discover-dev-prs.sh`. A deferred
job writes nothing, so a record already on the head stays as it is until the rerun; a
feedback rerun's pending barrier can therefore be delayed by up to one window. A group
job is rate-limited much less often, not never. The reserve covers the completed
passes of two overlapping groups (2 x 3 x 41 = 246). On top of that come the pass on a
group's `requested` callback (measured on the fixtures: 17 reads and 1 write, about 18, so
about 36 more for two groups), the worker dispatch (a group job, which never defers),
the other workflows (under about 100 an hour, which do not check the reserve) and
concurrent non-group jobs that all pass the check together and then spend 42 each. Group
demand alone can exceed 480 within an hour, and so can the overshoot of those others.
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
exists, so the reserve stays at R = 480 (defer below 522) and the exception ends when the
separate token of #1598 (https://github.com/Hikyo-Org/Hikyo/issues/1598) lands.

Sizing, per hour (M measured, E estimated; the incident hour is 2026-11-23 21:00-22:00 UTC):

| Spender | Requests | Basis |
| --- | --- | --- |
| Event-driven dev discovery | 102 | M: 34 discovers x 3 reads |
| Retry first pass | 75 | M: 75 executed retry runs x at least one jobs listing |
| Two groups, three attempts | 246 | M: 2 x 3 x 41 |
| `requested` passes of two groups | 36 | M: about 18 each (fixtures) |
| Gated concurrency margin | 200 | E: 4 lanes x 50 (a dev pass is the gate's 42 plus the 3 reads of its post-write confirmation listing plus the 1 ancestry read of the backmerge exception, spent only where dev's publisher copy differs from main's, plus the 4 reads of dev's retarget feedback source; main counts 46 per lane, 184); `max-parallel: 2` on the dev publisher and head-worker matrices now bounds it per run, runs can overlap |
| **Measured total** | **659** | |
| Retry wait sweeps | at least 62 | E: 2 sweeps x (6 run listings + jobs listing per failed run in 3 h) |
| Attempt-3 bypass of a pass with an unconfirmable success | 121 per job | M: counted on the dev fixture of a backmerge pass with the supply-chain fixtures skipped. The pass costs base + 2k, k <= 11 (`len(devPolicyPaths)`): `devPolicyRefusal` reads every changed `devPolicyPaths` file at main and at head (2 requests per file), and a backmerge carries main's copies, so all 11 can match. `ci.yml` among them adds 2 more (`supplyChainRefusal` at base and head). Plain pass: 96 at k = 0, 100 at k = 1 (`ci.yml` only), 106 at k = 4 (`ci.yml`, `ci-dev.yml`, `ci-job-registry.json`, `plan-merge-group.sh`), 120 at k = 11. Backmerge path (1 ancestry read more): 97, 101, 107 and 121. The worst, 121 (116 reads, 5 writes), is the figure the sizing pins; at most about 113 on main, an upper bound that includes the `devPolicyRefusal` and `supplyChainRefusal` reads only the dev check pays, which does not list the retarget feedback source, derived, not measured. With the real `supply-chain-fixture-inputs.txt`, `ci.yml` is a listed input, so a PR editing it selects the fixtures; the skipped-fixtures `ci.yml` reads are therefore a conservative upper bound, not observed on the real list. #1738 shares one per-pass contents memo. Without any policy-file reads it is 92 reads and 5 writes: the pass 43 + 2 (39 + 2 on main, a derived upper bound that includes the one read of the base supply-chain input list; only the dev check pays it, because `supplyChainRefusal` runs inside `devPolicyRefusal`), the confirmation listing 12, the fail-closed POST with its fail-safe re-list and re-POST (`queue_refresh.go`) 6 + 2, and the admission-reserve refusal phase (`withAdmissionBudget`, `refuseAdmission`) 30 + 1 (26 + 1 on main), plus the 1 ancestry read. The 8 extra reads are the retarget feedback source, 2 reads (run list, workflow) in each of the 4 feedback listings: 4 in the pass, 4 in the refusal phase. The last attempt spends instead of deferring, which is why it is ungated there; the 121 is what such a pass costs on every attempt, not only attempt 3 |
| Ungated in-repo workflows (`perf-control`, `ci-feedback`, `report-dco`, `tidy-checks`, `pr-benchmark`, advisory jobs, queue report) | 60 to 550 | E: about 55 runs an hour at 1 to 10 calls; per-run calls are not logged |
| First revocation pass (`dev-revoke`) | 70 | E: 7 events x (3 + 7 heads); 7 push runs in the busiest hour of the last 100, 7 open dev PRs; never deferred |
| **Honest lower bound** | **972** | measured plus the lower estimates |

R = 480 is below 972. With 678 allowed to gated work (1000 - 522 + 200), the pinned
worst case at the lower bound is 678 + (972 - 200) = 1,450 requests, 45.0% over the window (main: 662 + 764 = about 1,426, 42.6%, an upper bound that includes dev-only reads, derived, not measured). That is
above the 25% over-window the owner accepted for the exception (Q2), by 20.0 points. For main's figure (about 1,426): the
coordinator accepted this figure on 2026-11-26 only in its earlier, smaller form, as part of the dated interim exception, which ends when #1598 lands. The owner accepted 1,396 (39.6%) for the #1598 interim; on 2026-11-26 the coordinator accepted figures up to a ceiling of about 1,420 requests an hour (42%). The dev-publisher backmerge admission hotfix adds 5 requests (1 ancestry read in each of 4 lanes, 1 in the attempt-3 bypass). Dev's ~1,425/h (42.5%) exceeds that 1,420 ceiling; the owner accepted it on 2026-11-27 as an interim exception, ceiling ~1,430/h; the extra 4 reads per pass come from dev's retarget feedback source; follow-up #1612; removed by #1598. The one read of the base supply-chain input list that a skipped fixtures job costs adds 1 request to the attempt-3 bypass on both branches, moving dev to 1,426/h (42.6%), within that ~1,430/h ceiling; the coordinator accepted this on 2026-12-08. The attempt-3 pass is base + 2k, k <= 11 changed `devPolicyPaths` files (2 requests each, 4 reads of `ci.yml` in all when it is among them): k = 4 measures 107 on the backmerge path (106 on the plain pass), k = 11 measures 121 (120). Priced at k = 11 the sizing is the honest bound 972 and the true dev worst case is 1,450/h (45.0%), temporarily over the ~1,430/h interim ceiling, owner-accepted 2026-12-08 pending #1738, with main at about 1,426/h (42.6%, derived). #1738 restores headroom with one shared per-pass contents memo. Priced components: 1,450/h (45.0%) is the base, for a backmerge whose file list fits one page (≤99 files, because a page of exactly 100 makes `pullFiles` read a second one) with k ≤ 11 policy files; recent backmerges touched 3 to 79 files. Pagination adds 29 requests per pass for a list of up to 30 pages, so the bound is about 1,479/h (678 + (972 + 29 - 200), 47.9% over the window): 121 with 11 files, 122 with 101 files, and 150 at 2,901 to 2,999 files, while at exactly 3,000 files all 30 pages are full, the list is incomplete and the pass refuses before reading policy files. The gated margin (4 lanes x 50) assumes k = 0; each gated lane pays 2k+2 more per attempt when k policy files change (k ≤ 11), up to +24 per lane, so the bound is about 1,575/h (1,479 + 4 x 24 = 1,575, 57.5% over the window). Not priced: gated-lane pagination, +29 requests per lane, which could reach about 1,691/h (1,575 + 4 x 29 = 1,691, 69.1% over the window) and is in #1738's scope. The owner accepted the priced figures on 2026-12-08, and the full model moves to #1738. Main's figure is an upper bound that includes dev-only reads: `devPolicyRefusal` and `supplyChainRefusal` run only for the dev check, so main never pays them; a measured main figure is in #1738's scope. `TestDevAttempt3PolicyFilePassCostIsPinnedForTheSizing` and its backmerge twin build the k = 11 fixture from `devPolicyPaths`, so adding an entry breaks the pin until the sizing is redone. Any further request per pass needs the owner. The post-write
confirmation listing is gated spend, inside the dev pass after the reserve check, so it is in
the margin (49 per pass on dev, 50 on the backmerge path; 45 and 46 on main) and not an ungated row: a created-record pass that confirms costs 45 + 2 on dev (41 + 2 on main)
requests (46 + 2 when it takes the backmerge exception; 42 + 2 on main) and fits. The bound counts one attempt-3 bypass per hour. A pass whose confirmation
never catches up costs up to 120 on dev (121 with the backmerge ancestry read; at most about 112 and 113 on main, upper bounds that include dev-only reads) on every attempt, ungated at attempt 3 (counted on the fixture), and a lane that lags costs
that, not 49 (45 on main), in the margin as well. Attempts 1 and 2 of such a pass are gated like any pass;
under sustained listing lag on a fan-out, each of N heads can spend 120 ungated at attempt 3
(N x 120, or 121 each on the backmerge path), and N lagging lanes cost 120 (121) each in the margin. That is disclosed here, not counted:
it needs a sustained GitHub listing outage at the same time. A listing is only needed when the
pass created its record with a POST (a PATCH in place keeps a lower ID than any later
revocation), so 49 (50 on the backmerge path) is a ceiling for the normal case, not the usual cost. The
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
(about N x 42, and at attempt 3 the reserve bypass applies to all of them). The structure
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
  other write confirmation uses, 3 reads, counted in the 49 per pass of the sizing table, 50 on the backmerge path) and acts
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
reassesses the head: a new push to this PR, a
feedback result, a push to `main`, the schedule, or `gh workflow run gate-dev -f
pr_number=N` (`gate-queue` for queue admission). A push to `dev` is not named: it
reassesses nothing unless it changed the dev publisher. A trace whose feedback or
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
`ci-feedback`, so the existing `gate-dev` callback reassesses the PR (the
`gate-queue` publisher's filter skips this callback, and a retarget to main reaches
it through its `edited` event), and the publisher reads both workflows' runs and
uses the newest useful one.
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
reads the `stack` field GitHub adds to such a PR. A layer whose `stack.base.ref` is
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
The `gate-dev` `discover` job still skips `pull_request_target` events for these
PRs, because the publisher contract requires the head's copy of that workflow file to equal
main's (the base's copy may differ only for a backmerge head), so a PR cannot change it. The `ci-feedback`
callback, the hourly schedule and manual dispatch run main's tooling and assess the
stacked heads. A stacked PR that shares its head with another PR is ambiguous,
exactly as two dev PRs would be.

`gate-queue` treats a stacked PR like a dev PR. Only main has a queue, so the
`ci-feedback` callback publishes no `ci-queue-required` record on a head whose PR
targets any other branch, and it retires a pending record left by an earlier pass.
Such a PR holds no queue role: it neither protects a queue record from retirement
nor makes a main PR on the same commit ambiguous. A refusal that an older publisher
left on a stacked head stays until the next push, because retirement skips
completed records. A stack's later retarget to main reaches `gate-queue` through its `edited`
event, which admits the PR afresh.

The `gate-queue` publisher answers only callbacks whose run path is
`.github/workflows/ci-feedback.yml`. `ci-feedback-retarget.yml` shares the name
`ci-feedback` so that `gate-dev` selects it, but a run of it is not feedback: the
publisher's job condition skips it, where its controller would refuse it as a foreign
callback and leave a red run on the default branch's tip. A test keeps that list
equal to the paths the Go check accepts, so a backmerge that teaches the check a new
path fails until the condition follows. A retarget to main still
reaches `gate-queue` through its `edited` pull request event. `gate-dev` has no
`edited` trigger, so its discovery and publisher accept a callback from either
`ci-feedback.yml` or `ci-feedback-retarget.yml` (event `pull_request`, an exact open
dev PR head); any other path is refused. Such a callback run belongs to the default
branch commit, not the PR head, so it cannot supersede the suite hosting
`ci-dev-required`.

Discovery on a push to `dev` selects no PR. A green `ci-dev-required` stays valid
when `dev` moves: the check is not strict about the base, and GitHub itself refuses
a merge that now conflicts. It reassesses every open PR only when the push changed
`.github/workflows/ci-dev-gate.yml`, since the publisher contract compares the
base's copy against main's and a backmerge that repairs it must release PRs
refused earlier. The head's copy must always equal main's. The base's copy may differ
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
one publisher above the reserve (522) the sweep selects nothing. The cap delays drift detection and recovery of a
missed event by up to that many hours; it removes neither, and no correctness depends
on it, because events and the retry path settle checks first. An empty selection leaves the run green and
skips the publisher job.

A dev publisher whose final checks see `dev`, the rules, the feedback attempt, the
fork vouch or the verifier result change publishes its pending barrier and fails, so
the retry reassesses that head within minutes. A moved head instead leaves the job
green, since the new head's own event reassesses it. When only the verifier or vouch
changed, the reserve replaces the barrier with its pending record, and on attempt 3
with the terminal refusal. Any other pending record, or a refusal that a later dev
commit would clear, including one from a transient verifier failure on the first pass,
waits for the next PR event, feedback callback, `main` push, scheduled run or dispatch. GitHub throttles
the schedule to hours, so dispatch when it matters:
`gh workflow run ci-dev-gate.yml --ref main -f pr_number=N`.

The final authority reads of an admission (policy verifier, fork vouching, DCO,
feedback) run at once and are judged in their former order; the final role
inventory is still read last. None of them is skipped or reused.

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
fork vouch, DCO, source attempt, role/member and historical collision checks.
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

Race weights are recalibrated from all twelve `race-timings-*` JSON artifacts of
ci-dev run 44901528773, attempt 1, on dev 4c7d11f6c; all twelve race shards
passed. Complete target discovery and database serialization are unchanged.
The planner prefers shards where each package's modelled `go test` invocation
stays within a 600-second budget, half of the 20-minute `-timeout`, before it
balances shard totals. The budget is a preference, not a guarantee: when no
shard fits, `bestRaceShard` places the unit on the cheapest shard. The planner
test fails if the repository's plan has any invocation over the budget, and it
schedules every shard the way `test-race-packages.sh` runs it (two `xargs`
lanes in shard order, then the filtered app and service suites one at a time),
requiring 1.5 times that wall plus 120 seconds of job overhead to fit the
30-minute job limit. Twelve shards schedule up to 1196 seconds on the Linux
inventory, 1914 seconds with that margin. The race shard count is 18 because a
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
The current planner schedules at most 801 seconds at 18 shards, 1321 seconds
with margin.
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
Older history uses exact-head backfill. REST lists a commit's runs from only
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
report's. They refuse when the `github-actions` suite total changes during a
scan, so a head still gaining suites can refuse until a later attempt. The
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
API failures, incomplete pages, more than 5,000 `github-actions` suites or 100
unfinished suites on a candidate, more than 1,000 records in one suite's listing
or more than 100 target heads. A commit still gaining checks, such as a busy main
head, can change its totals mid-scan and refuse until the next run. A full window
takes about three to four minutes, so discovery has a five-minute deadline. Each
100 suites scanned adds about 2 s and history pages run one after another, so the
deadline, not the suite cap, bounds oversized commits: about 40 more suite pages
per window than today's 36. Running out of time after suite pages reports how many
pages and history pages were read. Window completion is not
evidence that all history was cleaned.
Legacy observer heads run in batches of at most ten unique heads concurrently
under their one global lease and compiled executable. Every child is awaited,
then failures are reported together. This bounds batch duration by the slowest
controller rather than ten sequential deadlines without adding runner jobs.
Targeted manual dispatch accepts one full `head` SHA.
See the [repair handoff](../handoff/ci-retirement-2026-10.md) for measurements,
historical limitations and verification commands.
