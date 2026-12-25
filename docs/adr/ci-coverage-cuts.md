# CI coverage cuts (2026-11-25)

Status: **owner-approved on 2026-11-25** (cut 4 on 2026-12-19, extended to
`internal/upgradegate` on 2026-12-22). Cut 1 is
implemented by the `hotfix/desktop-to-nightly` pull request, cut 2 by
`hotfix/drop-duplicate-nonrace-tests`, cut 3 by `hotfix/floor-bench-off-queue`,
cut 4 by `hotfix/queue-race-without-sqlite` and its extension by
`dunky13/upgradegate-sqlite-helpers`. Each lands in its own pull request.
These are deliberate reductions of what blocks dev and the merge queue. They are not fixes, and each
names the coverage given up.

Evidence: the CI speed investigation of 2026-11-25 (dev and queue timings for the
last two weeks). The figures below were measured on real runs unless marked.

## Owner decisions

Cuts 1 to 3 were decided on 2026-11-25, cut 4 on 2026-12-19 and its extension to
`internal/upgradegate` on 2026-12-22.

1. **Desktop validation moves to nightly (implemented).** The `desktop` job
   leaves `ci.yml`, so it is no longer a `ci-dev` or merge-queue gate, and the
   `desktop` registry domain and plan key go with it. `nightly-desktop.yml` runs the
   same steps on macOS against the dev and main heads. A failure turns that run red and
   opens or updates one tracking issue, `ci: nightly desktop validation failing`; the
   next green night closes it. A desktop-only PR now gets an empty plan. Main's leg runs
   on Linux and covers only the boundary check until promotion brings the module to
   main. Until the main to dev backmerge let both branches drop `desktop` from the job
   registry, a shim in `ci-required` tolerated the missing job; it has since been
   removed (#1595). The nightly reported when it was dead in its own tracking issue,
   apart from the desktop one.
   - *Why:* the `macos-15` job was never acquired in 5 of 21 `ci-dev` attempts (24%).
     GitHub cancelled each after 15 to 46 minutes. Run 45653285809 needed a third
     attempt, so dev stayed red. When a runner was acquired it started within 8
     minutes. The merge queue's 17 `macos-latest` `scan-xplat` jobs had no failure.
   - *Coverage given up:* a desktop regression is found at the next nightly, not
     before a merge. The module boundary check (`check-desktop-deps.sh`) also moves
     there. Its classifier-coverage step no longer has a `desktop` domain to classify,
     so it now checks that `feedback-plan.sh` selects `desktop-compile` for every root
     package the shell compiles, and still runs nightly. Root changes that desktop imports no longer select any `ci.yml` job
     for desktop.
   - *Kept:* the `desktop-compile` fast-feedback check (Ubuntu, per PR head, only
     where `desktop/go.mod` exists) and the advisory `ci-advisory-golangci-desktop`
     lint. Neither is on the dev or queue path.
   - *Not changed:* promotion. `nightly-promote` and `nightly-release` read none of
     the nightly desktop results, so a red night does not block either. See
     [CI guide](../development/ci.md#desktop-shell-macos).

2. **Drop the duplicate non-race `internal/app` and `test_core` runs (implemented
   by `hotfix/drop-duplicate-nonrace-tests`).**
   `test_core_serial` and the non-race test step of `test_core` rerun packages that
   the race shards already cover (about 17 and 13 runner-minutes; the serial step's
   maximum was 33 minutes). *Coverage given up:* the non-race build and its timing
   signal.
   - *As implemented (2026-12-19):* only a merge group that plans race drops them:
     `test_core` skips its package pool step, and `test_core_serial` runs only its
     `lint` lane. Dev pushes have planned no race since #1999, so there these runs
     are the only package tests and stay, as do the weekly `ci-main` and other full
     runs. `internal/lint` keeps its non-race lane because the race shards exclude
     it (`raceExcluded`, golang/go#81122). The package selection fixture moved to
     its own unconditional step. Source proof accepts a queue run in either shape.
   - *Measured saving:* about 27 job-minutes per full queue run (pool step 12.9,
     `app` lane 8.1, `packaged` lane 5.7, averages over the last successful queue
     runs), and `test_core` drops from about 21 to about 8 minutes.

3. **Move floor-bench off the merge queue (implemented by
   `hotfix/floor-bench-off-queue`).** It becomes a post-merge or
   nightly check. The queue still requires benchmark smoke. *Coverage given up:* a
   floor regression is found after merge.
   - *As implemented (2026-12-19):* the registry gate `planned-off-queue` makes the
     checker require `floor-bench` wherever it is planned except in merge groups,
     where it must be skipped. No new workflow was needed for the post-merge check:
     dev pushes run it while `CI_QUEUE_FIRST` is not `true` (a main hotfix reaches
     dev through the backmerge; with `CI_QUEUE_FIRST=true`, `ci-dev` skips its
     whole validation job), and so do the weekly `ci-main` and the release
     workflow, which measures the exact tag.
     Nightly releases are no longer floor-gated per commit, and a change to
     `floor-bench.yml` or `scripts/bench/floor.sh` has no pre-merge execution.
     Source proof accepts a queue run with or without it, including the skipped
     caller record GitHub lists for the reusable workflow. A shim in `ci-required` lets a base that still
     gates it as `planned` accept only a skipped merge-group result; it switches
     itself off once the base registry carries the new gate. Follow-up: delete
     the shim and its predates-off-queue test cases once main and dev both carry
     the new gate.
   - *Measured saving:* about 12 job-minutes per full queue run (11.9-minute
     average over the last successful queue runs).

4. **Skip SQLite-engine tests under race in the merge queue and run them plainly
   (owner-approved on 2026-12-19).** In a merge group, `scripts/ci/test-race-packages.sh`
   (loaded from the base commit) races with `HIKYO_RACE_SQLITE=skip`. Tests routed
   through `SkipSQLiteUnderRace(t)` (`internal/upgradegate/testfixture`, an alias of
   `racesqlite.Skip` in the leaf package `internal/upgradegate/testfixture/racesqlite`)
   skip under the detector: the gate fixture for SQLite stores, the app `devConfig`
   helper (its PostgreSQL variants go through `engineDevConfig` and keep racing), the
   `internal/store/migrate` `Test*SQLite` tests and, since 2026-12-22, the
   `internal/upgradegate` `gateConfig` helper for SQLite stores (its PostgreSQL
   branch keeps racing). SQLite tests outside these helpers keep racing. Then
   the same shard runs exactly those tests without race (`HIKYO_RACE_SQLITE=plain`),
   from the skip markers in its own `go test -json` stream, one anchored `-run`
   pattern per package and subtest depth, so a test skipped whole runs with all its
   subtests (whose own markers count as covered by that ancestor). The shard
   fails unless the set the plain pass reaches equals the set the race pass
   skipped, if a plain test fails, if anything is skipped outside a merge group,
   or if the helper prints a `racesqlite:` line the base scheduler does not know.
   Their PostgreSQL twins still race. Every other event, including the daily
   `ci-dev-race` run and `ci-main`, races everything.
   - *Why:* the 19 race shards took 257 to 317 test-step minutes per queue run
     against about 25 for the same packages without race (9.4x over the pool
     packages in run 50489721084) and held 19 of the 20 runners. CPU profiles put
     at least 63.7% of `internal/store/migrate`'s race samples and 58.7% of an
     `internal/service` slice's inside `modernc.org/sqlite` and `modernc.org/libc`,
     the SQLite C engine translated to Go. Crypto was at most 0.25%.
   - *Rejected: compiling dependencies without the detector.*
     `-gcflags=<pattern>=-race=false` is unsound, and the race scheduler says so
     where someone would add it back.
     - Excluding every third-party module (trial run 50543858316) produced 63
       false reports through pgx, `Masterminds/semver` and `go-rpmutils`: an
       uninstrumented package's `sync/atomic` operations carry no race annotation,
       so the happens-before edges they build vanish. A handoff through a
       Prometheus gauge reproduced it every time once `client_golang` was excluded.
     - Excluding only `modernc.org` (trial run 50546204798) still failed shards 6,
       11 and 17 with 6 false reports inside `encoding/json/v2`'s arshaler cache.
       Locally, `TestReauthIntentDerivesCanonicalBinding`, which opens no
       database, gave 0 reports in 60 runs under full race and 5 with only
       `modernc.org/sqlite` excluded (`go test -race
       -gcflags=modernc.org/sqlite/...=-race=false -count=60 -run
       '^TestReauthIntentDerivesCanonicalBinding$' ./internal/service`; libc,
       memory or mathutil alone: 0).
     - Mechanism: the linker keeps one copy of each generic instantiation.
       `modernc.org/sqlite` uses a `sync.Map`, so its uninstrumented compile emits
       `internal/sync.HashTrieMap[any,any]` methods without race calls, and the
       linker kept those for the whole binary: `go tool objdump` of the
       `internal/service` test binary shows 2 race-instrumentation call sites in
       `HashTrieMap[...].Load` and `LoadOrStore` with the exclusion against 8
       without. Every `sync.Map` in the process lost its edges. Any excluded
       package that instantiates a std generic can do this.
     - Upstream: the same behaviour is [golang/go#83598](https://github.com/golang/go/issues/83598)
       ("building one package with -gcflags=<pkg>=-race=false makes sync.Map
       invisible to the race detector in the whole binary"), closed as not
       planned: "We don't support turning off race detector at package level."
       Go will not fix it, so the exclusion stays rejected.
   - *Measured (trial run 50569306241, all 19 shards in merge-group mode, against
     baseline run 50489721084):*
     - The race steps took 8,853 s in total (longest shard 884 s), against 19,023 s
       (longest 1,557 s). That includes 2,929 s of plain passes, mostly cold
       non-race compiles; restoring the shared `go-test-v2` cache read-only for
       the plain pass later cut it by about 70% (trial run 50922577981).
     - Package time under race fell from 19,004 s to 7,703 s: `internal/app` 6,563
       to 1,008, `internal/store` 3,180 to 278, `internal/service` 3,088 to 532 and
       `internal/store/migrate` 424 to 24. `internal/upgradegate` (1,885 in the
       baseline, 2,219 in the trial, unchanged code) then opened SQLite outside these
       helpers and still raced; the 2026-12-22 extension below covers it.
     - 495 SQLite tests were skipped under race and reached in the plain pass, and
       699 passing tests and subtests named for PostgreSQL still raced. There were
       0 data race reports, and every shard passed.
   - *Coverage given up:* data races in SQLite-engine code paths are no longer
     caught before merge: a race in Hikyo code reached only through a SQLite store
     (for example the single-writer settlement) is found by the daily dev race run
     instead. A test that the gate fixture skips also loses its race run when it
     opens a PostgreSQL store in the same test. The skipped tests still run, without
     the detector, in the same shard.
   - *Rollout:* the scheduler is loaded from the base commit, so this takes effect
     for merge groups whose base contains it. `race_count` (19) and the planner
     weights are unchanged until timings of the new shape are measured.
   - *Extension to `internal/upgradegate` (owner-approved on 2026-12-22):* the
     package's `gateConfig` test helper calls `racesqlite.Skip` on its SQLite branch,
     on the test's own goroutine, so its 44 SQLite tests and subtests skip under race
     in a merge group and run in the plain pass like the others.
     - *Measured (local, one machine, `agent-heavy`, the base scheduler in
       merge-group mode with a PostgreSQL DSN, all 37 top-level tests of the package,
       one warm-up then 3 alternating runs per side):* dev `b1465f9fa` (race pass
       only) took 1,071, 995 and 871 s wall; the extension (race pass plus plain pass)
       took 788, 568 and 528 s, of which the race pass was 441, 307 and 271 s and the
       27 plain invocations 188, 148 and 139 s. Median 995 to 568 s (43% less); every
       pair saved at least 283 s. All 6 runs passed with 0 data race reports, 44
       tests skipped and reached, and 42 PostgreSQL subtests raced.
     - *Coverage given up:* a race in Hikyo code reached only through a SQLite store
       in this package is found by the daily `ci-dev-race` run instead of before
       merge. None of the 44 opens PostgreSQL: every test that covers both engines
       runs each as its own subtest, so only the SQLite subtest skips and its
       PostgreSQL twin still races, and the 7 skipped tests not named for SQLite
       (for example `TestStrictReleaseTrustGatesStartupBeforeAnyWrite`) use SQLite
       only.

5. **Run the macOS scanner and file synchronization tests daily instead of in every
   run (written on 2026-12-23, implemented by `hotfix/macos-scan-daily`; merging that pull
   request is the owner's approval).** `scan-xplat` in `ci.yml` keeps only its Windows leg,
   required as before. `macos-scan.yml` runs the same two test steps the macOS leg ran,
   on GitHub's free `macos-latest` runner: every day on the main and dev heads, and on
   demand for one full commit SHA.
   - *Why:* a missing Mac failed merge groups, `ci-dev` runs and promotions whose code
     was fine. From 2026-12-17 to 2026-12-23, 118 macOS legs finished (69 in `ci-dev`, 47
     in merge groups, 2 in `ci-main`, re-run attempts included): 89 ran and all 89 passed;
     the other 29 (25%) never got a runner, and GitHub cancelled each after about 15 to 25
     minutes ("The job was not acquired by Runner of type hosted even after multiple
     attempts"). That failed one promotion twice (runs 51270121818 and
     51289829076), the second time with 62 other jobs passed.
   - *Owner decision:* no paid runners. The free Mac pool stays, so its gaps must not gate.
     Amended on 2026-12-25: GitHub stays the default. Only the third attempt of a run uses
     Blacksmith, normally after GitHub had no Mac twice
     ([Missing Macs](../development/ci.md#missing-macs)). That run also counts as the macOS evidence of a stable release.
   - *Coverage given up:* a macOS-only regression in the scanner, `internal/filesync`, the
     file synchronization commands or their SQLite end-to-end test is found by the next
     daily run, not before a merge. It can reach a nightly in between.
   - *Kept for stable releases:* `scripts/release/require-green-main.sh`, which every
     stable path calls (`ceremony.sh build`, the offline ceremony, `release-build`,
     `require-signed-tag.sh` in the build and in publication, and the security patch plan
     and its `recheck`), also requires the latest macOS run of exactly the released commit
     to have passed. `scripts/ci/source-proof --mode macos` binds that run to
     `macos-scan.yml` as it is on main, its two events, this repository, main's history,
     and the executed test steps. A missing, unfinished, cancelled, failed or other-commit
     run refuses the release and prints the dispatch command. Nightlies and promotions
     call the verifier without that mode.
   - *A daily run without a verdict:* it does not undo an earlier pass of the same commit.
     In each of its attempts the scan never got a runner, still waits for one, or passed
     while another job of the run failed or was cancelled. Any other or incomplete shape
     refuses, and so does a dispatched run without a pass. The daily run starts hours after
     its schedule and could otherwise stop a release that is under way.
   - *A run that works or failed, whenever it started:* runs are ranked by their start, but one
     that waited long for a Mac can test the commit after a newer pass. While the scan of any
     run of the commit works, the check refuses. A scan that did not pass counts unless the
     pass that decides ended after it; equal, missing or unreadable times count as "not
     after". Not seen: a run that GitHub does not list yet, a run that gets its Mac after the
     check because it waited or is rerun automatically, and runs of the same commit on dev.
   - *Failure owner:* a daily run without a pass opens one issue, `ci: daily macOS tests
     did not pass`, assigned to the repository owner. It says for each branch whether the
     tests failed or no Mac was available, gets a comment whenever a daily run ends while a
     branch has no pass, and closes when the newest daily runs of both branches passed.
   - *Differs from cut 1:* main's schedule does not check out dev. It dispatches the dev
     run on dev, so dev code runs only in dev's cache scope (#1605).
   - *Rollout:* source proof accepts a run without the macOS leg, and still requires the
     leg to have passed in a run that has it. `ci.yml` is a policy file, so dev source
     proof and promotion stay blocked until the main-to-dev backmerge and a green `ci-dev`
     run on dev. Until that backmerge, dev also has no `macos-scan.yml`, so the daily dev
     dispatch fails and the issue says so.

6. **Run only the docs checks for a docs-only dev push (written on 2026-12-22, implemented
   by `hotfix/dev-docs-only-plan`; merging that pull request is the owner's approval).**
   When only docs changed since the last complete green `ci-dev` run, a dev push plans the
   `docs` domain alone. `scripts/ci/plan-merge-group.sh` decides this with the merge
   queue's own path rule.
   - *Base of the comparison:* the newest earlier complete run, never the previous
     commit, because one run can cover several merges. Superseded pushes and narrowed
     runs are passed over, so their changes stay in the compared range.
   - *Full plan instead:* the newest earlier verdict is red, unfinished or a cancelled
     rerun; no complete run in the last 30; an API error; a base that is not an
     ancestor; any path outside the docs rule; a deleted or renamed document.
     "Re-run all jobs" is also always full.
   - *Coverage given up:* everything except the site build and docs checks, on those
     pushes. A test that reads a document missing from the classifier's executable-docs
     list fails only in the next full dev run or in the promotion's queue run. The list
     gained the six documents that Go and web unit tests read (`README.md`,
     `docs/development/ci.md`, `cli-reference.mdx`, `rotation.mdx`, `first-project.mdx`,
     `installation.mdx`). They and deletions now keep the queue on the full plan too.
   - *Red reruns:* if someone reruns a green run and it fails after a newer docs-only
     run went green, no issue opens, because the newer commit counts as green. The next
     dev push still runs the full graph.
   - *Not source proof:* `source-proof --mode dev --latest` passes over a narrowed run
     and takes the last complete one. Before this change it stopped at the newest green
     run, so promotion would have failed. Docs merged after that commit reach main with
     the next complete dev run.
   - *Replayed over the last 40 dev merges (2026-12-22):* 29 runs reached a verdict and
     4 of them narrow, saving 23.4 of 170.7 runner-hours. A narrowed run costs about
     0.07 runner-hours against 5.9. 8 of the 40 merges changed only documents no test
     reads: of the other 4, three followed code no green run had covered and one was
     superseded.

7. **Reuse dev's proof when a nightly promotion has the same tree (proposed 2026-12-22,
   #1989 item D3).** When the merge-group commit of a nightly promotion has exactly the
   Git tree of the dev commit it promotes, and that commit passed a complete `ci-dev`
   run, the queue runs `race`, `supply-chain-checks` and `web-go` and skips the other
   domains.
   - *Accepted only if all hold:* the PR is the nightly App's (user ID 320493937) from a
     `release/nightly-*` branch of this repository named after its head, without
     `ci:full`; the trees are equal; and `scripts/ci/source-proof` accepts the
     commit's latest `ci-dev` run: a `push` to `dev` of this repository, by
     `.github/workflows/ci-dev.yml`, with every required job and step executed and
     green, under definitions byte-identical to the queue base's. A `pull_request` run
     never counts. Anything else, including an API error, keeps the full plan.
   - *Which definitions must match (owner decision 2026-12-23):* `ci-dev.yml` and
     `source-proof`'s `policyPaths`: `ci.yml`, `floor-bench.yml` and the scripts that plan,
     schedule and check the graph. #1989 asked for every `ci*.yml` and `scripts/ci/**`, but
     the jobs a promotion skips take those others from the candidate, whose tree is the dev
     commit's, so they would run the same bytes again.
   - *Added in review:* `ci-merge-group.yml` and `source-proof` itself must match too.
     Nightly and stable prove the landed commit with its own `source-proof`, which requires
     the same `ci-merge-group.yml`, so a difference could leave the landed commit without a
     release proof. This only adds full runs. On 2026-12-24 the owner asked for the pull
     request to be merged and was then told about this rule. The owner has neither confirmed
     it separately nor reviewed the pull request on GitHub.
   - *What keeps that true:* two tests in `scripts/ci/promotion_reuse_test.go`. Every script
     `ci.yml` loads from the base must be pinned or belong to a job the promotion keeps, and
     must be pinned if that job steers others. No job whose dev result is reused may do less
     on a dev push, in `ci.yml` or in a program it calls that reads GitHub's event variables.
   - *What those tests do not see:* a script that calls such a program for a reused job, or
     that infers the event another way, such as from Git history; a file loaded from the queue
     base under a name such as `HEAD^1` or `FETCH_HEAD`; and an extra dev-only step that makes
     a later step do less. None was found on 2026-12-23, and no such file name in `ci.yml`
     on 2026-12-25. The planning jobs
     `changes` and `analysis_shards` depend on the event by design; source proof demands
     every job whatever they planned, and `analysis_shards_workflow_test.go` fixes the text
     of the shard planning step.
   - *Who decides:* the queue base's own `plan-merge-group.sh` and `source-proof`, once in
     `changes` and again in `ci-required`, which fails when the second answer differs.
   - *Why `supply-chain-checks` stays:* its module origin check (DEC-26) runs only in merge
     groups, so no dev run proves it.
   - *Why `web-go` stays (owner decision 2026-12-23):* it scans the shipped `ui` binary with
     `govulncheck`, so a vulnerability published after the dev run still blocks the
     promotion. Its three jobs took 18 to 22 job-minutes in the four promotions below. One
     after the other they need 15 to 18 minutes, less than the longest job kept anyway, so
     they add no wall time unless runners are short.
   - *Release proof:* the landed commit's queue run is then only half a proof.
     `source-proof --mode main` accepts it only together with the `ci-dev` run of its
     second parent, after checking the tree, both runs and the queue base's definitions
     again. It selects both runs once more at the end, so a rerun or newer run that starts
     meanwhile refuses the proof. The receipt names both runs.
   - *Coverage given up:* a second run of the same tests on the same bytes, so a flaky
     failure or a new fuzz input that only the second run would have hit.
   - *Older live data:* `test_core`'s `govulncheck` of the untagged build, the parity
     registry's open-issue check and the API freeze guard's newest stable tag count as of
     the dev run. In the last 12 promotions that run had started 1 to 22 hours before the
     queue run, and by owner decision nothing limits its age. A vulnerability that only the
     untagged build reaches therefore waits for the daily `reliability` scan, which covers
     main's tip, so after landing. `nightly.yml` and `release.yml` do not scan. If a stable
     release is tagged between the two runs, the next full run is the first to compare the
     API with it.
   - *Measured on the last four promotions (2026-12-23):* the queue used 8.6 to 11.6
     runner-hours each. The kept jobs account for 3.7 to 6.0 of those. Without the macOS
     leg, which has left the queue since (cut 5), a narrowed promotion saves 4.8 to 5.5.
     D3's target of under 10 minutes is not met: in #2143's run `supply-chain-checks` alone
     took 18 minutes (10 of them module origins) and the longest race shard 14, before any
     wait for a runner.
   - *Replayed on those four and on #2226 (2026-12-24):* #2143 and #1892 narrow. #1953,
     #1932 and #2226 contain a main hotfix their dev commit lacked, so the trees differ and
     they stay full.

8. **Race only what a CI-only `main` pull request can affect (owner-approved on
   2026-12-22, implemented by `hotfix/affected-race-fuzz`).** When a merge group changes
   only `scripts/`, `.github/`, docs and root Markdown files, and the packages whose code or
   embedded files it reaches are all under `scripts/`, the queue runs the race detector on
   those packages only. Every other domain runs in full, fuzzing included.
   - *No test is dropped.* Every Go test still runs at least once, without the detector:
     the pool step of `test_core` and the `app` and `packaged` lanes of
     `test_core_serial`, which cut 2 removed from merge groups that race everything, run
     again. `TestNarrowedRaceRunsEveryTestOfTheFullPlan` compares the full race plan's
     test names with what those lanes run.
   - *Difference from the plan shelved on 2026-12-19 (C6 in #1989):* that one skipped
     whole jobs, so it lost tests that read or run a changed script.
   - *Full race instead:* any other changed path (product code, `go.mod`, `go.sum`,
     `go.work`, `vendor/`, `web/`, `chart/`), a `package.json` or a lockfile; an
     affected package outside `scripts/`; a change to what decides what a merge group
     runs, sets up its race shards or makes source proof, such as `ci.yml`, the planner,
     the selector, the test runners, the PostgreSQL start scripts or `source-proof/`
     (`ci_only` in `plan-merge-group.sh` is the complete list); a `release/` head, a bot
     or the `ci:full` label; a queue base without a green queue run that ran tests, or
     with a red `ci-main` run; 5 `main` commits in a row that change only the paths this
     rule allows, even if one of them raced everything, until the next that does not;
     any selector or API error. A change to the PR gate (`pr-gate/`) or to another
     workflow can narrow: it changes neither what a merge group races nor source proof.
   - *Who decides:* the queue base's own `plan-merge-group.sh` and
     `go-affected-packages.sh`, once in `changes` and again in `ci-required`, which
     fails when the domains or the list of raced packages differ.
   - *Release proof:* the landed commit's queue run is then half a proof, as in cut 7. The
     other half is the queue run of its base. `source-proof --mode main` follows the bases
     back to a run that raced everything, checks every run on the way, accepts at most 5
     narrowed runs in a row, and names the last run in the receipt. If that is a narrowed
     promotion (cut 7), the promotion's `ci-dev` run must hold too. Every narrowed run
     must have used approved main's selector. It is not in `policyPaths`, because no dev
     push runs it and dev pull requests may then still change it. A nightly can therefore
     start from such a commit. It fails if one of those runs is rerun and is not green, or
     is rerun during the proof, if a later `ci-main` run on one of those bases is red or
     unfinished, or if GitHub no longer keeps a run; a full `ci-main` run restores the
     proof while the commit is still the tip of `main`, and a green "Re-run all jobs" of
     the red run does so later.
   - *Stable release (owner-approved on 2026-12-25):* accepts only a commit whose own run
     raced every package. A tag names one commit for good, so its proof must not depend on
     the runs of earlier commits, and `release.yml` makes the proof four times within an hour.
     A narrowed commit first needs a full `ci-main` run (about 40
     minutes) while it is the tip of `main`. The calculated worst hour of a stable release is
     1,814 requests with this rule and 2,398 without it, before its about 180 other requests.
     Each later daily macOS run of the commit without a verdict adds 18 to both, or 42 when it
     took three attempts. The question the owner answered did not name these figures.
   - *Coverage given up:* a second race run over product code the pull request did not
     change. A race appears only when the timing is right, so each extra run is another
     chance to see one that is already in the code. The selector also does not see tests
     that read repository files while they run: such a test runs without the detector,
     and is raced again only in the next full race run.
   - *How a race already on `main` is found then:* not by these queue runs. The daily
     `ci-dev-race` run finds it once the back-merge has brought the code to dev, and
     opens "Dev race run is red". That issue names the dev commit, not the change that
     brought the race. Promotions and the weekly `ci-main` race every package too
     (promotions without the SQLite tests of cut 4), but a red `ci-main` opens an issue
     only for a fuzz finding, not for a race. No daily run covers `main` itself. The
     daily run is late in practice: on 2026-12-22 the last three had started 24 and 27
     hours apart, 3 to 6 hours after their schedule. So such a race is found about a day
     after the back-merge, and later if the back-merge waits, the dispatch fails or the
     race is rare.
   - *Cost:* every merge group restores the Go module cache twice more, for the selector
     (5 seconds each, at most 17, in three recent queue runs). A release proof makes 30 to
     184 more reads of the GitHub API. The owner accepted the resulting calculated worst
     hour of 1,657 requests on 2026-12-25, for a nightly and
     before its about 440 other requests ([CI guide](../development/ci.md#merge-groups-that-race-only-affected-packages)).
   - *Replayed over the last 26 `main` merges (2026-12-24):* 6 narrow. 7 would, had every
     base landed through the queue: #2012 followed a commit that bypassed it. Of the other
     19, 16 change a file on the `ci_only` list, such as `ci.yml`, the planner or its
     weights, and 3 change product files, among them two promotions.
   - *Simulated saving for one eligible pull request* (list scheduling of queue runs
     51609025642 and 51551433179, 18 free runners): 408 to 318 runner-minutes and 29 to 23
     minutes. With 9 free runners, as beside a `ci-dev` run: 49 to 40 minutes. Not yet
     measured on a real queue run.
   - *Rejected for nightlies: a narrowed commit is no proof at all, and a release first runs
     `ci-main` on it.* It is less code, and every released commit would be raced in full. But
     a nightly on such a commit would wait about 40 minutes for another full run.
   - *Not included:* skipping fuzzing in these runs, which the owner did not approve and
     which would save about 10 more runner-minutes, and skipping race for the
     `scripts/ci` tests.

## Landing order

CI policy files must match between main and dev for source proof, so each cut lands
on main first (`hotfix/` branch) and reaches dev through the main-to-dev backmerge.
Until that backmerge merges, dev's policy bytes differ from main's and dev source
proof, and with it `nightly-promote`, cannot pass. The removal shim `ci-required`
carried for cut 1 was deleted once neither branch registered `desktop` (#1595).

## Review record

Cross-provider review: not run. This records owner decisions on measured evidence;
the implementation pull request carries its own review.
