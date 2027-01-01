# Lint analysis driver

Status: accepted. Decision date: 2026-11-20. The owner accepted every
recommended option below. Follows
[#1453](https://github.com/Hikyo-Org/Hikyo/pull/1453).

## Context

The repository analyzers in `internal/lint` load the whole module with
`go/packages` (syntax and full type information) under each analysis context
in `lint.Contexts`, cache every load for the test process, and run each check
over all packages at once. After #1453 the four cached loads still peak at
about 3.9 GB footprint and 2.2 GB max RSS, and the suite takes about 21
minutes.

A spike ran two analyzers as `golang.org/x/tools/go/analysis` passes through
`go vet -vettool` (unitchecker). Each package was analyzed in its own process
from export data, and the build cache replays results for unchanged packages.
Per context, the largest process peaked at 0.4 to 0.6 GB, the whole process
tree at about 0.5 GB with compiles cached, and a warm rerun took about 6 s.
The spike also established that:

- vet analyzes the in-package test variant (`P [P.test]`). The `flatten`
  helper keeps the production variant, so most current checks never see
  in-package `_test.go` files; vet found 33 such findings.
- vet cannot skip test files. The windows reason for `ProductionOnly`
  (`internal/upgradecustody/local_test.go`) no longer applies; that file is now
  unix-tagged.
- Analyzer flag values are part of the vet cache key. Non-Go files an analyzer
  reads from disk are not, so editing them replays a stale result.
- Facts propagate along imports, but declaring a fact type makes vet analyze
  stdlib and third-party dependencies too.

## Decisions

1. **Driver.** Analyzers become `analysis.Analyzer` values, built into one vet
   tool under `internal/lint/cmd/`. `go test ./internal/lint` stays the single
   entry point: a test builds the tool, runs `go vet -json -p 2` once per
   context with that context's environment and overlay flag, decodes the JSON
   output into typed structures, and fails on diagnostics. CI workflows and the
   analysis shard configuration keep invoking `go test ./internal/lint`.
   (Amended by the driver speed amendment below: `-p 4` on hosted runners.)
2. **Non-Go inputs.** Each analyzer that reads non-Go files (`.sql`, pin JSON,
   migrations) declares them. The driver hashes the declared inputs and passes
   the digest as an analyzer flag, so any edit changes the vet cache key. The
   analyzer reads those inputs only through a helper that rejects an undeclared
   path and a digest mismatch, so a stale or incomplete declaration fails
   closed instead of replaying an old result.
3. **Whole-repository checks.** Checks that need every package at once (stale
   or absent RawSQL pins, service-seam and fence coverage, target-package
   presence) emit per-package summaries as diagnostics in a reserved category.
   The driver separates them from findings and aggregates them per context.
   Facts are used only for information that follows imports, such as RawSQL
   helper dependencies.
4. **Test variants and hidden violations.** Analyzers judge the files of the
   package variant they are given, test files included. A rule such as "this
   package handles `authz.Proof`" is decided from those files. Violations that
   become visible are fixed in the port PRs, not allowlisted.
   (Amended in step 1: `handles` and `redactfmt` diagnostics in the
   `_test.go` files of in-package test variants are deferred under the
   checked-in ceiling `internal/lint/testdata/deferred_sites.json`, tracked by
   #1488 and #1468; see the
   [deferred test sites handoff](../handoff/lint-vet-driver-pr1-deferred-test-sites.md).
   Production files, external test packages and every other analyzer stay
   strict.)
   (Amended by #1468: `redactfmt` no longer reads the receiver of a selection
   whose result is plain data, so a field or method of a harness struct that
   holds a `crypto.Keyring` is not flagged when only an int or similar is
   formatted. The rule was narrowed, not exempted. Still flagged: a pinned
   receiver, including a named struct type whose underlying type is identical
   to a pinned struct's (`type evAlias audit.Event`); an `any`, interface, func,
   chan or type-parameter field or method result; a selection promoted from an
   embedded pinned type; a receiver's call arguments and literal elements; and
   any method whose result carries text, bytes or numbers at any depth
   (`string`, `[]byte`, `[]rune`, a byte array, `[]string`, `*string`, a map
   with text keys or values, a struct with a string field, a slice, array or
   map of integers or floats such as `[]uint16` or `[4]uint64`, a map with
   number keys or elements, a `math/big` value), because a holder method such as `h.reveal()` may build that value
   from the key material it holds. The differential test
   `TestRedactFormatNarrowingDifferential` pins every dropped diagnostic.
   `redactfmt` left `strictDeferred` (#1468).
   Named limits that remain: reflection and custom serializers are not seen;
   in-package extraction is not seen; a plain-typed field a holder fills from
   key material (`h.secretText` of type string) is read as plain data; a
   scalar numeric result (a `uint64` derived from key material), a struct of
   numeric fields and a `[]bool` are plain data; a renamed `audit.Payload`
   (`type payAlias audit.Payload`, a map type) is not recognised as pinned;
   the zone name and instant of a `time.Time` result are not inspected
   (`time.FixedZone(h.keyring.String(), 0)`); an indexed holder
   (`h.items[0].seq`) stays flagged, which only over-reports.)
   (Amended by #1488, owner decision 2026-11-23, option 1: the in-package
   `_test.go` sites of `handles` are covered by a reviewed per-file inventory of
   harness test files, the `driverFiles` allowlist in
   `internal/lint/handle_positions.go`, each entry with a one-line
   justification and no inline exemption markers. A test file outside the
   inventory is reported like a production file; the `badhandle` fixture
   (`harness_test.go`) pins that. The one exception is `externalTestFiles` in
   the same file: the reviewed inventory files whose package clause is
   `<pkg>_test` may use their entry under the external test package, and every
   other external test file stays strict. With both analyzers clean, `strictDeferred`,
   the driver test's deferred-site bookkeeping and `deferred_sites.json` were
   removed: every diagnostic in every file is now strict.)

   Owner decision (2026-11-20): no inline exemption markers. A nil
   `authz.Proof` is spelled only in `internal/authz`, which forgeguard exempts
   with its tests. Store-boundary tests present a real but invalid proof (for
   example one captured from a finished transaction), and test helpers that
   seed an isolated fixture database seal through `internal/testutil/sealfixture`
   instead of carrying an exemption in `internal/service`. forgeguard's stated
   limits: an unassigned local `Proof` passed on, an omitted `Proof` struct
   field, a naked named return and a generic zero value each still yield a nil
   proof that the guard does not see; the store refuses it at runtime, which is
   the enforcement.
5. **Rollout.** A stack of PRs, each runs both harnesses for the analyzers it
   moves until every old finding is also reported by the new driver. The parity
   leg runs the same analyzer core through the old loader, so it detects only
   loader and variant differences (what the go/packages walk sees against what
   vet sees); it is not an independent check of the analyzer logic, which the
   `// want` fixtures cover:
   1. driver, summary aggregation, and the per-package analyzers (including
      `recoverylookup` and `containmentsetters`, the name-confinement checks
      that arrived on `dev`: they read only Go syntax of the package they are
      given, and their stale-allowlist and target-presence results travel as
      summaries);
   2. input hashing and the analyzers that read non-Go inputs: `containmentgates`
      (with its `sqlscope` scanner), `sqlpredicate`, `reencryptcoverage`,
      `stablecopies`, `appendonly`, `grantlock`, `denialwriter` and `jsonv1`.
      RawSQL stays in step 3. See the step 2 amendment below;
   3. RawSQL with facts and summaries (see the step 3 amendment below);
   4. removal of `LoadRepo`, `flatten`, and the old harness, including the
      `internal/isolation` callers.

   Negative fixtures keep their packages under `testdata/` and run through the
   same vet driver, with expected diagnostics written as `// want "regexp"`
   comments. analysistest is not used, because it loads every dependency from
   source, which is the cost this decision removes.
6. **Interim.** `flatten` is not changed on its own; the port closes the gap.

## Consequences

- The memory and wall-time reduction lands when the old harness is removed
  (PR 4 of the rollout). Until then `LoadRepoIn` still caches all four
  contexts for the process and the vet driver runs on top of it, so PRs 1 to 3
  raise the peak memory and wall time of `go test ./internal/lint` compared
  with the base, and the CI budgets are sized for that interim cost. The stack
  (PRs 1 to 4) merges to `dev` together, once PR 4 is green.
- Acceptance for the final stack: the full `go test ./internal/lint` stays
  green, and its measured peak whole-tree RSS stays under 1.5 GB with no single
  process above 0.8 GB. (Amended by the driver speed amendment below: 2.5 GB
  whole-tree on hosted runners.)
- All four contexts analyze test files. `ProductionOnly` stays only while the
  boundary test or `prepare-lint-cache` need it.
- The race shard exclusion for `internal/lint` stays until the old harness is
  removed.
- A changed vet tool binary invalidates every cached result, so analyzer
  changes still pay one full run.

## Amendment: step 2 (input hashing)

**Status.** Only the `jsonv1` hybrid, which deviates from decision 3's
pure-summary shape, is an owner decision. Every other bullet of this amendment
(the `-root` rule, the `jsonwire.go` declaration, symlink handling, the
per-analyzer shapes) is an implementation note for the step 2 PR, not an
owner-accepted decision, and is open to review.

Owner decision (2026-11-20): the `jsonv1` hybrid is accepted as written in its
bullet below, with its known limits (the unanalyzed-file check runs only when
every context ran, and it runs in the test process, not as a vet result).

- **Helper.** `internal/lint/inputs.go`. An analyzer declares `InputSpec`s
  (a file, or a directory with extensions, optionally recursive) relative to a
  root. The driver hashes them and passes `-<analyzer>.root` and
  `-<analyzer>.inputs`. The analyzer snapshots the declared files once, refuses
  unless the digest equals the flag, and serves reads only from the snapshot, so
  a file edited after hashing cannot change what it sees. An undeclared path,
  a missing flag and a digest mismatch are refusals, reported as findings at
  the anchor's package clause (not as a vet error, so `// want` can state
  them). A declared file that is absent hashes as absent and reads as not-exist.
- **Declare only files the anchor package's action ID does not cover.** Vet
  flags are part of every package's action ID, so any edit to a declared input
  re-vets every package of the context. The anchor's own Go sources are keyed by
  vet already, and a dependency's sources reach its ID only through export data,
  so declared inputs are the files vet does not key on: `.sql`, the
  generated query packages' unexported SQL text (`sqlitegen`, `pggen`), the
  `scripts/ci` programs and the test files that `reviewed_pins.json` cites for
  scoped queries (read by `sqlpredicate`; an edit to one of them re-vets the
  context, which is the cost of that check's old behavior). One declared file is
  the anchor's own: `internal/jsonwire/jsonwire.go`, the original `stablecopies`
  compares against. It is declared, not read from `pass.Files`, because the
  fixture keeps its original under its root rather than in its anchor package
  and the old harness reads it by path, so one reader serves both. The cost is
  that an edit re-vets every package of the context; undeclared, an edit would
  re-vet only `jsonwire` and the packages whose export data changed.
  (Superseded by the step 4 amendment in part: the old harness is removed, so
  the fixture layout alone keeps the file declared.)
- **A declared directory is absent, a directory, or irregular, and its state is
  hashed.** An absent directory reads as an error wrapping `fs.ErrNotExist`, a
  symlink or non-directory is refused, and none of the three hashes like an empty
  directory. Snapshot reads go through `os.OpenRoot(root)`: a symlink in any
  parent directory of a declared path (the root itself aside) is irregular, and a
  non-regular file is refused before it is opened. A symlink or other irregular
  entry inside a declared directory fails the snapshot instead of being skipped,
  so an untracked symlink there (an editor lock file, say) fails a local run
  with an error naming the path.
  The old-harness reader
  (`osSource`) has no root to confine reads to, so it still follows a symlinked
  parent and skips a symlinked subdirectory; it goes with the old harness in PR 4.
  (Superseded by the step 4 amendment: `osSource` is kept, for the exported
  helpers outside the vet driver and `checkUnanalyzedGoFiles`.)
- **`-root` must contain the anchor package's files, or the analyzer refuses**
  (file-input analyzers, checked by `os.SameFile` along each file's parent
  directories; test: `TestVetDriverRefusesBadInputs`, case "foreign root with a
  matching digest"). A directory that encloses the repository also contains the
  anchor and passes; its inputs are then read at its own paths, normally
  absent and so reported, unless that directory is itself a checkout (for
  example one holding a nested worktree), which the driver never passes.
  `grantlock` and `denialwriter` have no anchor, so the tie
  does not apply to them. Their `-root` is bound only by the digest: it must
  equal the hash of the declared query files under that root. A root other than
  the repository's with matching digest flags is analyzed as that root; the
  driver is the only caller that supplies the flags, and a hand-run vet tool is
  trusted.
- **File-input analyzers run once, on an anchor package** (`internal/store`,
  `internal/jsonwire`) and report a target summary, so a renamed anchor is a
  finding. `grantlock` and `denialwriter` are per-package analyzers that open
  the declared query files only in packages that can reach a generated query
  package (`grantlock`) or are the resolution surface (`denialwriter`).
- **`appendonly` splits.** Its `.sql` side is a declared input; the
  `synchronous_commit` ban over Go files runs per package on the package's own
  files (vet keys on them), and Go files no analyzed package contains are
  judged by the test-process check below.
- **`jsonv1` deviates from decision 3's pure summary shape.** Each analyzed
  package judges its files' imports and reports a `gofile` summary per file;
  the package allowed to import `encoding/json` reports an `exception` summary.
  `CheckUnanalyzedGoFiles` runs in the test process after every context: it
  parses the Go files of the repository that no context analyzed (excluded by
  build tags in every context, lone programs), applies the jsonv1 and
  `synchronous_commit` rules to them, and reports a stale exception when no
  context saw it import. It runs on every test run, so it is never a replayed
  vet result. The check only runs when every context ran.
- `Check.OnDisk` builds the same analyzer reading straight from disk, for the
  old harness and the parity leg; the registered analyzers refuse without the
  driver's flags. (Superseded by the step 4 amendment: `OnDisk`, the old harness
  and the parity leg are removed.)

## Amendment: step 3 (RawSQL)

**Status.** Proposed, not accepted by the owner, except the production-only
scope below, which the owner accepted. Every other bullet is an implementation
note for the step 3 PR.

Owner decision (2026-11-20): RawSQL's production-ownership scope is accepted.
RawSQL keeps excluding `_test.go` files and generated sqlc files. The exclusion
keeps about 1,100 raw-SQL-shaped call sites in about 212 test files (in-package and external)
out of scope (a grep estimate and an upper bound, not a typed count), as well as
those files' references to restricted protocols and the SQL-outside-a-named-
function check. The exclusion pre-dates the vet driver: the old harness skipped
them too. This is a deviation from decision 4 (analyzers judge test files of the
variant they are given) that the owner accepted for RawSQL only.

- **Facts are self-contained object facts.** vet gives a package the facts of its
  direct imports and of methods only; package-level object facts and package
  facts of deeper imports are not re-exported. So each production function
  another package can name (an exported function or method) carries an object
  fact: its owner key (`file:Name` relative to the root), its body hash and the
  helpers it reaches, cut at reviewed protocol owners. An owner in package P
  resolves a helper two imports away through the closure its direct import
  exported. The check judges what follows imports from those facts alone, so
  the whole-module declaration table of the old harness is no longer needed.
  Declaring a fact type makes vet run the analyzer on the standard library and
  dependencies too; the analyzer returns at once outside the module.
- **Summaries.** An owner no package declares, a reviewed caller nothing
  references, and a helper dependency pin that is absent or no longer reached
  are summary diagnostics (`rawowner`, `rawcaller`, `rawhelper`,
  `rawunreached`) that `RawSQLSummaryFindings` aggregates per context, in the
  old harness's wording. The aggregate reads the pins through the same verified
  inputs the passes used.
- **Inputs and context.** The analyzer declares `reviewed_pins.json` and the
  query directories (generated-source detection). The driver passes
  `-rawsql.context` per context: the cache key, `BuildHelpers`,
  `BuildDependencies` and `build_contexts` depend on it. (Amended by the
  driver speed amendment: `ui` passes `default` while no pin tells them apart.)
  GOOS-specific protocol
  expansion follows the host through `runtime.GOOS`, as before.
- **`_test.go` files stay excluded (owner-accepted, see above).** The port keeps
  the "production ownership" rule, using the on-disk file name so a `//line`
  directive cannot move a production file out of scope. Judging in-package test
  files would be a new rule with its own pin policy for test fixtures, not a
  port.
- **Cache costs.** Every module package opens the declared inputs, so an edit to
  `reviewed_pins.json` or a `.sql` query changes flags that apply to every
  package and re-vets every package of the context, standard library and
  dependencies included, in all four contexts. Editing the body of any
  production function in some exported function's helper closure (an exported
  method's own body included) changes its package's facts; the re-vet then
  spreads to transitive importers whenever their own facts change, and always
  for methods, whose facts every importer re-exports.
- **Registration.** RawSQL is registered in `Analyzers()` but not in `Checks()`,
  because `RunOver` cannot supply facts. Its parity
  leg is inside `TestVetDriverParity` (`requireRawSQLParity` on the repository
  and the `badrawsql` fixture's `oldIn`, under every context). (Superseded by
  the step 4 amendment: `RunOver` and the parity leg are removed.)

## Amendment: step 4 (old harness removed)

Proposed, not owner-accepted: this records what the removal changed. The rollout
is complete once this step merges.

- **Rollout.** Step 4 of the rollout (removal of `LoadRepo`, `flatten` and the old
  harness, including the `internal/isolation` callers) is done, so the interim in
  Decision 6 is over and the memory and wall-time reduction in Consequences has
  landed; the old harness no longer loads the module through `go/packages`. The
  stack (PRs 1 to 4) merges to `dev` together.
- **Removed.** `LoadRepo`, `LoadRepoIn`, `Load`, `LoadIn`, the per-context caches,
  `flatten`, `RunOver` and `Result`, every `Check*` entry point and its `OnDisk`
  variant, `diskInputs`, `ProductionOnly` (nothing needs a production-only load any
  more), and the parity legs
  (`TestVetDriverParity` and `requireRawSQLParity`). `Check` is now an analyzer
  and its required targets. `Contexts` and the `BuildContext` helpers stay: the
  vet driver and the fixtures use them. `osSource` stays for the exported helpers
  outside the vet driver and for `checkUnanalyzedGoFiles`, which runs in the test
  process (see the step 2 amendment).
- **Renamed.** With no caller outside the package left, two names the earlier
  amendments use are unexported: `CheckUnanalyzedGoFiles` is
  `checkUnanalyzedGoFiles` (step 2), and `RawSQLSummaryFindings` is merged into
  `rawSQLSummaryFindings` (step 3).
- **Tests.** The whole-repository tests were `Test*Repo` loops over the loaded
  module; `TestVetDriverRepo` replaces them (every analyzer, every context, target
  presence, deferred ceilings, the RawSQL aggregate, the redaction pins and the
  unanalyzed Go files). Negative fixtures run through the vet driver with
  `// want` lines. The jsonv1 and appendonly fixtures also assert the findings the
  test process adds (`wantAggregate`), which only the parity leg compared before.
  Tests that need a few type-checked packages (the typed driver-handle and RawSQL
  protocol cases) load them with `go/packages` in test helpers only, never the
  repository.
- **`internal/isolation`.** The proofsig, sqlpredicate, handles, forgeguard,
  txresult, appendonly and redaction invariants are asserted by `TestVetDriverRepo`
  under every context, so their isolation wrappers are removed rather than
  duplicated. The cache-discipline sweep (invariant 12) walks the module with
  `go/parser`, over every file whatever its build constraints, so it no longer
  loads packages.
- **Reviewed-pin updater.** `TestUpdateReviewedPins` runs the vet tool with
  `-rawsql.dump` and `-rawsql.native=linux` and reads the owner, caller and
  helper hashes from `rawdump` summaries, then verifies the result with
  `rawSQLSummaryFindings`. `checkReviewedPinAuthorities` and its refusal to widen
  authority are unchanged.
- **CI definitions.** The `race-analyzers` group in `reliability.yml` was the set
  of isolation tests that called `LoadRepo`. Its members are now the tests that
  reach `packageScopeNames`, directly or through the package's own functions,
  which `scripts/ci/race_isolation_workflow_test.go` discovers with a
  syntactic heuristic: the invariant 12 sweep and the sweep's own temp-tree
  test, which is cheap, so listing it keeps the detector from missing a
  whole-module sweep.
  The race-shard exclusion for
  `internal/lint` (the Consequences bullet that keeps it until the old harness is
  removed) is not lifted here: it lives in `scripts/ci/analysis-shards-go/main.go`,
  which dev admission refuses to take before `main` (`devPolicyPaths`), so lifting
  it is a proposed follow-up through a `main` hotfix, as is retiring the
  `race-analyzers` job for a sweep that no longer needs `GOMAXPROCS=1`.
- **Measured memory.** The process tree of one queued
  `go test -count=1 -timeout 40m -p 2 ./internal/lint/` was sampled every 0.5 s
  and summed (peak tree RSS, largest single process). Cold means a freshly built
  vet tool, so no cached vet result applied; the compiler cache was warm. At
  `a16abc2bc`: cold 347 s, 826 MiB tree, 527 MiB largest (the vet tool); warm
  90.7 s, 537 MiB tree, 472 MiB largest (the test binary). A first cold run at
  `133567358` measured 897 MiB and an 825 MiB test binary, over the
  single-process bound; one test cached five type-checked module slices and was
  fixed (851 to 271 MiB). Re-measured at `e4459ab65` after the review fixes
  (the cold run's vet tool carried a throwaway one-line nonce to defeat the vet
  cache): cold 317.8 s, 781 MiB tree, 530 MiB largest (the vet tool); warm
  75.0 s, 544 MiB tree, 470 MiB largest (the test binary). The acceptance bounds
  (1.5 GB tree, 0.8 GB single process) are met. Method and per-run detail:
  `docs/handoff/lint-vet-driver-pr4-cleanup.md`.

## Amendment: driver speed

The suite was among the longest jobs of a merge group and about a third of the
advisory invariants lane. No check, context or test is dropped, and no timeout
changes.

### Hosted runner settings (owner-accepted, 2026-12-22)

- **Parallelism (decision 1).** Where `GITHUB_ACTIONS` is `true`, `go vet` runs
  with `-p 4` and with `GOGC=off GOMEMLIMIT=512MiB`, which also reach the `go`
  command and the compiles it starts. The limit is soft: a package that needs
  more still grows. Everywhere else, the pre-push hook included, it keeps `-p 2`
  and Go's own collector settings.
- **Memory bound.** The whole lint run may use up to 2.5 GB on GitHub's hosted
  runners. Everywhere else the 1.5 GB bound stays. A hosted peak above 2.5 GB is
  not covered and needs a new decision.
- **Measured memory.** Hosted `ubuntu-latest`, 4 vCPU and 16 GB. In
  four suite runs under these settings (two each in runs 51148299442 and
  51158958965) the runner's memory in use rose by 2.07 to 2.30 GB (`free`, so the
  whole machine and not a process-tree sum), with a largest process of 701 MB,
  inside the 0.8 GB bound. The vet tests under the local settings raised it by
  1.35 GB with a largest process of 1.02 GB (run 51161840242), which misses the
  0.8 GB bound; before this change it was 2.26 GB (run 51137032455).
- **Measured time.** Run 51143967594 ran `TestVetDriverRepo/default` in variants
  on one runner, cold vet cache: 71.4 s at `-p 2`, 61.0 s at `-p 4`, 60.9 s at
  `-p 2` with `GOGC=400`, and 46.9 s with the settings above. With no compiler
  cache at all, as in the seed job, run 51158958965 took 482 s to prepare and
  310 s for the suite.
- **Same findings.** Run 51161840242 ran the vet tests under both settings on one
  runner, each with a cold vet cache, and compared every finding and summary: 889
  findings in 15,874 lines, byte for byte the same, in 120 s and 183 s.

### Less repeated work (owner-accepted, 2026-12-23)

- **Shared results across contexts.** Each flag given to the tool is in the vet
  cache key, so `ui` repeated `default`'s work on every package the tag leaves
  alone. The driver now passes `ui` the name `default` in `-rawsql.context` while
  no reviewed pin tells the two apart (`pinContext`), and the tool no longer
  lists the `-tags` flag it ignores. A package the tag changes is still vetted
  under `-tags=ui`, and the aggregate is still judged as `ui`.
- **Inventory check.** `TestDriverFilesAreAllUsed` no longer loads the harness
  packages itself. The handles analyzer reports a `handlefile` summary for each
  `driverFiles` entry that permitted a raw handle, and the test reads them from
  the run `TestVetDriverRepo` judges.
- **Prepared exports.** `prepare-lint-cache` lists without `-test`, which compiled
  every test package in every context. Vet needs 161 of the module's 517 package
  variants compiled. The test variants among those, and the roughly 200
  third-party packages only tests import, now compile inside the lint test.

### Results shared between checkouts (owner-accepted, 2026-12-31)

Checkouts on one developer machine share their vet results. This weakens no
required check; the local run carries the accepted limit below.
`claude-opus-5-6` wrote the change and `claude-opus-5-5` reviewed it: another
model of the same provider. No other provider was available.

- **Problem.** The vet cache key held the checkout's directory: in the compile
  action of every package, in the vet tool's own build and in the literal
  `-root` flags. Every new worktree therefore vetted the whole module cold.
- **Decision.** Outside GitHub Actions the contexts build with `-trimpath`, and
  the driver passes the repository's own root as `-<analyzer>.root=env` with the
  path in `LINTVET_ROOT`, which vet does not key on. GitHub Actions checks out at
  one path and shares its seeds with plain builds, so it keeps its build flags
  and its literal roots.
- **Why a shared result is still valid.** What the analyzers read under the root
  stays in the key: Go files through the package, declared inputs through the
  `-inputs` digest. The driver always sets `LINTVET_ROOT`; an analyzer that reads
  the root refuses without it. A root inside `testdata` stays literal, so the
  foreign-root refusal is tested as before.
- **Accepted limit.** Go hashes a source file before the vet tool reads it, so
  a file edited during a run can store its result under the earlier content's
  key. That was already so within one checkout; now other local checkouts with
  the earlier content would replay it too. GitHub Actions never shares a cache
  with a developer machine, so the required checks are not affected.
- **Reported paths.** `gofile` summaries are relative to the root. A finding
  replayed from another checkout is reported at this checkout's path, in its
  position and in its message, when it lies in its package's directory: the
  package path tells where that checkout is. A `//line` directive that points
  elsewhere keeps the other path; the repository has none outside `testdata`.
- **Same findings (local, measured at `731fff272`).** The previous driver and the
  one of that commit reported the same 15,385 findings and summaries over the four contexts, byte
  for byte, and so did a second worktree that replayed the first one's results. A planted `encoding/json`
  import was reported in both, each at its own path.
- **Measured time (same commit).** On a loaded 12-core laptop, the four contexts took 1,596 s
  (1,736 s of CPU) in the first worktree and 64 s (35 s of CPU) in the second.
