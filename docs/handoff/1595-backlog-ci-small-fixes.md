# Backlog CI small fixes (#1595, #1631, #1599, #1393)

Main-first hotfix on `hotfix/backlog-ci-small-fixes`.

## Done

- #1595, #1631: removed the `ci-required` desktop-removal shim and its migration test.
- #1599: new `go-mod-tidy` fast-feedback check (`go mod tidy -diff` at the root and
  in `desktop/`), selected by a change to either module's `go.mod` or `go.sum`.
  Tidied main's stale `desktop/go.sum`.
- #1393: the Windows `scan-xplat` leg runs the four named `internal/app` tests and
  requires each `--- PASS:` line. Only hosted CI can prove they pass on Windows.

## Dev follow-up

`desktop/go.sum` is stale on dev too (checked at `89daae2a6`). The main-to-dev
backmerge brings the check to dev, so tidy there: run `go -C desktop mod tidy` in a
dev PR before the backmerge, or while resolving the backmerge. A backmerge from a
branch other than `main` runs the check on its own head.

## Not done

- Auto-closing issues on dev merges: GitHub leaves `closingIssuesReferences` empty
  for pull requests into a non-default branch (0 of the last 100 merged dev PRs), so
  the requested query cannot drive it. Needs an owner decision: parse the closing
  keywords from the PR body, or leave it manual. A workflow would need
  `pull_request_target` to write issues for fork PRs.
- The `shim` job in `nightly-desktop.yml` now only reports `gone`; it can be removed
  with its report handling and tests.
- The optional Dependabot auto-tidy from #1599.
- A cold-cache `go mod tidy -diff` took about 150 s for the root module on a local
  machine. Watch the four-minute `ci-feedback` budget on root `go.mod` bumps.
