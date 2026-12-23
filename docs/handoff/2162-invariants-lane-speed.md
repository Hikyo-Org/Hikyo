# Invariants lane speed (#2162)

State on 2026-12-23. The PR body holds the final timings and check results.

## Result

`ci-invariants` took 13 to 34 minutes in twelve runs on 2026-12-22. In the two-job
layout three runs took 8.5, 11.0 and 9.9 minutes (run 51171310831, attempts 1 to
3; attempts 2 and 3 repeated only the lint job, which sets the wait). No test,
context, check or timeout was removed or changed, and no cache entry was added.

| Step | Before | After (five lint runs, three invariant runs) |
| --- | --- | --- |
| Prepare lint compiler cache, seed for other modules | 372 to 873 s | 172 to 254 s |
| Prepare lint compiler cache, seed matches | 37 s | not measured |
| `./internal/boundary ./scripts/ci` | 313 to 530 s | 230 to 317 s |
| `./internal/lint` | 295 to 592 s | 266 to 365 s |

The runner's own speed varies by about a factor of two between runs, so compare
ranges and not single runs. After runs: 51162761442 (two attempts, one job) and
51171310831 (three attempts, two jobs).

## Why the prepare step was slow

- The seed is built from main's modules. Dependency updates land on dev first, so
  dev's `go.mod` was ahead from 2026-12-18 19:31 to 2026-12-22 12:30 UTC. Every
  package above a changed module then compiles again.
- After a bump reaches main, the seed waits for the next daily `cache-seed-lint`
  run, about 11:30 UTC in practice.
- The step also compiled every test package in every context. Nothing imports
  those, so nothing read the result. That part is fixed here.

## What to know before changing this

- `go vet` puts every flag it passes to the tool in its cache key, including a
  flag the tool ignores. `lintvet` therefore answers `-flags` itself, without
  `-tags`.
- A flag that differs between two vet runs vets every dependency again. Tests that
  can share flags should.
- Naming `GOOS` for the host platform turns cgo off and compiles every dependency
  again.
- The wide vet settings apply only where `GITHUB_ACTIONS` is `true`. `CI=1` is also
  set on developer machines.
- A test in `scripts/ci` that asserts elapsed time must stay serial. A parallel
  test that writes a program and runs it must use `writeExecutable`.

## Owner decisions

- 2026-12-22: the lint run may use up to 2.5 GB on hosted runners only. Local runs
  keep `-p 2` and the 1.5 GB bound. A higher hosted peak needs a new decision.
- 2026-12-23: the rest of "Amendment: driver speed" in
  [the ADR](../adr/lint-analysis-driver.md) is accepted: shared `ui` results, the
  inventory check and the prepared exports.
- 2026-12-23: the lint seed stays as it is. A mismatch with dev's modules costs
  about two minutes on a typical runner. The options not taken were running
  `cache-seed-lint` several times a day, which does nothing while dev is ahead of
  main, and seeding dev as well, which adds about 1 GB to the 10 GB cache budget in
  [the CI guide](../development/ci.md).

## Known limits

- On a slow runner the lane can still pass 10 minutes.
- Local lint runs miss the 0.8 GB single-process bound (1.02 GB, down from
  2.26 GB). The bound was already missed before this PR.
