# #1962: tidy desktop/ on Dependabot Go pull requests (PR #1965)

## Result

`.github/workflows/dependabot-desktop-tidy.yml` runs `scripts/ci/dependabot-desktop-tidy.sh`
every 30 minutes on main, or on demand. For each open same-repository Dependabot
`go_modules` PR into dev:

1. A read-only `tidy` job runs `go -C desktop mod tidy` on the PR head.
2. Only when that changes something, `push` (in the `nightly-release` environment) adds
   one App-signed, signed-off commit holding `desktop/go.mod` and `desktop/go.sum`. It
   writes it through GraphQL `createCommitOnBranch` with `expectedHeadOid`, so it lands
   only while the branch head is exactly the one tidied.

The `mod tidy -diff` feedback check is unchanged. Option 2 (multi-directory groups) is
already configured and still produced the root-only #1946; the evaluation is in PR #1965.

## Evidence

- Replaying #1946's Dependabot commit `0632b7ae` with the tidy reproduces the manual fix
  `2c6e1981` byte for byte.
- `TestDependabotDesktopTidyFixture` and `TestDependabotDesktopTidyWorkflowContract`
  in `scripts/ci/` pass, along with the full `scripts/ci` package.

## Remaining work

- The PR targets dev: `ci-queue-required` sends a new workflow outside the dev policy
  paths there, so "main-first" in the issue does not apply. The workflow runs only from
  the default branch, so it goes live once a nightly promotion lands it on main.
- Runtime proof: after it reaches main, wait for an open Dependabot Go PR into dev on
  which `go -C desktop mod tidy` changes `desktop/go.mod` or `desktop/go.sum` (its
  `feedback (go)` reports a tidy diff, not a module resolution error). An already-tidy
  PR skips `push`, and one with a resolution error fails the tidy job without a commit;
  neither proves the write path. To start a run at once,
  run `gh workflow run dependabot-desktop-tidy --repo Hikyo-Org/Hikyo --ref main`.
  Expect `push` to add a `fix(deps): tidy the desktop module for the Go bump` commit
  that GitHub shows as Verified, authored by the release App's bot user with a matching
  `Signed-off-by`, and `feedback (go)` to go green.
- Security updates into main are deliberately skipped, because `security-patch-plan`
  qualifies only all-Dependabot commits. Those PRs still need a manual
  `go -C desktop mod tidy`.
- After the App commit, Dependabot stops rebasing the PR. Comment `@dependabot recreate`
  to rebuild it, and the next run tidies it again.
- If a third script needs the App-commit sequence that `vouch-sync.sh` and this script
  share, extract it into a shared helper.
