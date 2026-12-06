# Backlog CI small fixes (#1595, #1631, #1599, #1393)

Main-first hotfix on `hotfix/backlog-ci-small-fixes`.

## Done

- #1595, #1631: removed the `ci-required` desktop-removal shim and its migration test.
- #1599: new `go-mod-tidy` fast-feedback check (`go mod tidy -diff` at the root and
  in `desktop/`), selected by a change to either module's `go.mod` or `go.sum`.
  Tidied main's stale `desktop/go.sum`.
- #1393: the Windows `scan-xplat` leg runs the four named `internal/app` tests and
  requires each `--- PASS:` line. Only hosted CI can prove they pass on Windows.
- Auto-closing issues on dev merges: #1704 adds `dev-close-issues.yml`, which
  closes the open issues a merged non-Dependabot dev PR names with a closing keyword
  directly before each bare `#N`. GitHub leaves `closingIssuesReferences` empty for
  non-default bases, so it reads the keywords from GitHub's own render of the PR
  body, outside code and comments. Each issue needs its own keyword: `Closes #1, #2`
  closes only #1. Issues named only by Dependabot PRs, or as `owner/repo#N` or a
  URL, need closing by hand.

## Dev follow-up

Done: #1700 tidied `desktop/go.sum` on dev, so the main-to-dev backmerge brings the
check to a tidy dev.

## Not done

- The `shim` job in `nightly-desktop.yml` now only reports `gone`; it can be removed
  with its report handling and tests.
- The optional Dependabot auto-tidy from #1599.
- A cold-cache `go mod tidy -diff` took about 150 s for the root module on a local
  machine. Watch the four-minute `ci-feedback` budget on root `go.mod` bumps.
