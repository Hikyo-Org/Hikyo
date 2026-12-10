# CI tickets (#1748 and its follow-up)

Two main-first PRs for the open `ci` tickets, plus a manual main-to-dev backmerge.

## Done in #1748 (merged as dae862c)

- #1743: invariant 12's cache sweep runs as the `cache-sweep` fast-feedback check
  and fails closed when a PR drops the sweep its merge base has.
- #1721: `scripts/ci/check-go-imports.sh` backs the `go-imports` feedback check,
  ci.yml preflight and the pre-push hook.
- #1612: pr-gate reads each feedback workflow definition once per process.
- #1730: cache headroom sizes a lane with no main entry from dev, then
  `refs/pull/*`, and warns when no entry exists.
- #1669: `config-rollout-rehearsal.yml` rehearses strict enrollment nightly on dev
  and on dispatch; `release.yml` and `stable-ceremony.sh build` require a green
  main rehearsal of the release commit. By owner decision (2026-12-09) this blocks
  stable releases until #1662's strict harness reaches main.
- #1629: Apple fixtures run as four parallel shards; hosted `go test ./scripts/ci`
  took 184 s.
- #1692 (part): main has 70/70 server-variable coverage rows and the
  `self-config-report` check.

## Backmerge to dev

`backmerge/main-into-dev-1748` merges main into dev and adds what dev has and main
lacks: coverage rows for dev's 11 extra server inputs (keeps the self-config check
green) and the three inputs of `recovery-bridge-rehearsal.sh` in
`supply-chain-fixture-inputs.txt` (keeps the #1606 list guard green). Close #1692 by
hand once it lands: `dev-close-issues.yml` runs on `pull_request_target`, which the
#1697 startup outage breaks.

## Follow-up PR

- #1736: the supply-chain fixtures job restores the seeded Cosign and Helm entries
  before the replay; `fetch-pinned-tool.sh` still verifies the checksum and
  downloads on a miss. A hosted cache hit is unconfirmed until the first run.
- #1738 (part of; stays open, the owner widened it on 2026-12-08): one per-pass
  `passReads` memo shares the ci.yml head read, so the dev worst case is 1,427/h
  (42.7%), within the ~1,430/h interim ceiling the owner accepted on 2026-11-27; the
  owner accepted the priced figures on 2026-12-08. The memo key is a controller field; a mutant
  test serves the wrong revision and each refusal must turn into an admission.
- #1744: Go packages contribute only the scripts their selected tests reach, plus
  the data files they read or glob (`supply_chain_goexec_test.go`); undeclared exec
  sites fail the guard. Opaque sites now include `exec.Cmd` literals,
  `os.StartProcess` and `syscall.Exec`; `go` is trusted only for passive
  subcommands; two `-run` flags on a line are refused; Fuzz targets are selected like
  tests. Every workflow is an input (`.github/workflows/` directory entry), because a
  selected test globs all 52; `ci-dev-gate.yml` and `ci-feedback-retarget.yml` were
  missing before.
- #1735: consumed descendants of directory inputs are probed against the
  classifier.
- #1608: five paths fixtures only name stop triggering them. Each exemption is tied
  to a checked fact (`TestSupplyChainExemptionsHoldStructurally`).
- Re-review fixes (#1744, #1608, #1735): the derivation now reads directory literals,
  `//go:embed` patterns, package `testdata/`, const paths, helpers of any depth, methods,
  `Sprintf` formats, `ioutil` and `template.ParseFiles`, and an unresolved path in a read
  must be declared (`supplyChainGoUnresolved`); `install-corepack.sh` is no longer a
  text-only exemption (superseded: the fail-closed follow-up below makes it text-only again); `verify-docs.sh` mentions are checked in every derived input.
- Trigger rates, one window (first-parent commits 2026-10-10 through 2026-12-09 inclusive, dev 435,
  main 257, defined in `docs/development/ci.md`): 42% / 53% on the #1744 list, 34% /
  48% after #1608, 36% (157) / 53% (137) with every workflow derived, and 44% (192) /
  59% (152) on the 240-entry list that also derives the directory, embed and
  testdata reads (`web/e2e/flows/`, two `testdata/` directories) and the corepack
  reads, then 44.8% (195) / 59.9% (154) on the 234-entry list of #1750 that makes every
  directory a derived script names an input (`chart/hikyo/` among them), then 44.1% (192) /
  59.1% (152) on the 227-entry list of the fail-closed follow-up below, current main's 335-entry list 50.3% (219) / 62.3% (160) measured the
  same way. All are first-parent commit rates (of first-parent dev commits and main commits),
  not merge rates. Not accepted by the owner; main is above the accepted 58%.

- Fail-closed round (nine fail-opens in the supply-chain derivation): the parity check rejects
  `"$checker" ""` and `''`; a leading `/` of a joined Go path is trimmed instead of
  rejected; directory-mention exemptions are decided per occurrence, not per line; the
  `executed` walk is replaced by one fail-closed mention rule (shell, Python and Go exec
  arguments, including helpers such as `gateCommand`), which makes `k8s-e2e.sh` and
  `install-corepack.sh` text-only and removes seven list entries (227 left; `web/` and
  `clients/ts/` stay off the list); the pre-push and storybook exemptions rest on
  `check-commit-signatures_test.sh`; `cd`, `pushd`, `--dir`, `-C`, `--prefix`,
  `grep -r` and `rg` count as bare-directory readers; `supplyChainGoUnresolved` is keyed per
  literal. Failing closed on a dynamic reader-helper argument flags about 750 sites, so
  that limit stays documented (`shortcut:` in `supply_chain_goexec_test.go`).
- Targeted re-check of that round: three spellings still passed and are closed with
  mutation tests: `$checker ""` and `"${checker}" ""`; `FOO=1 ./x.sh`, a run closing a
  subshell (`./x.sh)` outside a case arm) and `printf ... | sh`; `find web/`, `ls web/` and
  `CDPATH= cd web`. The signature fixture may copy only single tracked files.
- CodeRabbit round on #1759: the pinned-tool restores alone set `continue-on-error`; the
  derivation now follows grep command substitutions, quoted `//go:embed` patterns, bare
  directory arguments of Go readers, shell-fallback directories and for-loop variables,
  refuses an expanded `-run` filter and a parity argument that may be empty, probes one data
  file per directory input (`supplyChainConsumedData`), and takes the embedded files of every
  package the job compiles from `go list` (`supply_chain_embeds_test.go`). Owner decision
  2026-12-10: embeds of imported packages are treated like their Go source, so the guard
  requires the classifier to send them to the test job instead of listing them. Listing them
  (eight entries, 235) measured 52.9% (230) / 63.4% (163); the owner chose this rule instead.
  Declined: Python variables sharing
  a spelling across scopes stay rejected (fail-closed, no current file triggers it).
  A targeted re-check closed three more spellings: `-run $'...'`, `$"..."` and a backslash the
  shell removes; a parity variable must be bound by an unindented stand-alone assignment before
  the call (prefix, conditional, subshell and later assignments fail); and a data helper defined
  as `function expect_plan {` is seen. CodeRabbit then showed an unindented conditional
  assignment after `: "${x:=}"` still passed, so a parity argument must now carry a literal path
  part itself (`"$work/parity.yaml"`); variables are no longer followed.
  CodeRabbit's second round on `ef4b5310d`: eight fixed (every checker call on a line, one
  `go test` per `-run` line, `all:` embed directories, imported embeds that are also inputs keep
  the Go routing, a Go file cannot be a data sample, and three doc wordings); five in code the
  round did not change are #1761.

## Not done

- Record the hosted job's actual file reads once (`strace -f -e trace=openat,execve`) and diff
  them against the list, to ground the static derivation.
- Reads the static derivation does not see (noted by the targeted re-check, not fixed): a
  variable copied from another (`b=$a; $b`), a hook run through `core.hooksPath`, and
  `git diff -- <dir>` reading the working tree.
- #1738 (remaining, owner-widened 2026-12-08): the full priced model, pagination of
  the gated lanes, and the measured main figure.
- #1718: fixed by #1579; close once a seeded `go-feedback-v2` entry appears.
- #1725: the slow tests exist only on dev; needs a dev PR.
- #1607: watch-only.
- #1733: one-off missing macOS runner on 2026-12-08; closes on the next green night.
- #1729 / #1697: every `pull_request_target` workflow ends in startup_failure since
  2026-12-03. An org admin must read the startup error of run 48172432145 and the
  org audit log between 2026-12-01T12:53Z and 2026-12-03T10:32Z.
