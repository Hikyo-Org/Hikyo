# Handoff: macOS scanner and file synchronization tests run daily

Branch `hotfix/macos-scan-daily`, into `main`. Decision record:
[coverage cuts](../adr/ci-coverage-cuts.md), cut 5. It is approved by merging the pull request.

## Result

- `scan-xplat` in `ci.yml` has only its Windows leg, required as before. A missing Mac can no
  longer fail a merge group, a `ci-dev` run or a promotion.
- `macos-scan.yml` runs the two steps of the former macOS leg daily on main's head, dispatches
  the same run of dev's head on dev, and takes a dispatch for one full commit SHA.
- `scripts/release/require-green-main.sh` also requires the latest macOS run of exactly the
  released commit to have passed. Every stable path calls it.
- One issue, `ci: daily macOS tests did not pass`, says for each branch whether the tests failed
  or no Mac was available.

## After the merge

1. Merge the main-to-dev backmerge and wait for a green `ci-dev` run on dev. `ci.yml` is a
   policy file of the source proof, so no promotion can work before that.
2. Until that backmerge, dev has no `macos-scan.yml`. The daily dev dispatch then fails and the
   issue reports it. That is expected and clears itself. Main's daily run is red as a whole on
   those days, so it is no release evidence: only a dispatched run is.
3. Dispatch one run to prove the workflow on GitHub (it cannot be dispatched before it is on
   main): `gh workflow run macos-scan.yml --repo Hikyo-Org/Hikyo --ref main -f revision=$(git rev-parse origin/main)`,
   then `scripts/release/require-green-main.sh Hikyo-Org/Hikyo $(git rev-parse origin/main)`.
4. Once no commit with the old shape can still be released or promoted, remove the macOS leg
   from `expectedJobs` in `scripts/ci/source-proof/inventory.go`, with `macOSLeg` and its test.

## Limits

- The latest run decides, and a pass needs the whole run. A newer daily run for the same commit
  does not undo an older pass while it waits for a Mac, when it got no Mac, or when only its
  dev dispatch or report job failed or was cancelled. A newer run that lists no jobs, and a
  newer dispatched run that did not pass, refuse the release.
- Whenever it started, a run of the commit that works on a Mac refuses the release, and so does
  one whose tests did not pass, unless the pass that decides ended after it.
- `scripts/ci/release-admission` still lists the macOS leg. It is hash-pinned history of the
  issue 158 acceptance series, run only by its own unit suite, and was left as it is.
