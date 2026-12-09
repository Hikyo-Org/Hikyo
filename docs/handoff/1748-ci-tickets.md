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
- #1738: one per-pass `passReads` memo shares the ci.yml head read; dev worst case
  1,427/h (42.7%).
- #1744: Go packages contribute only the scripts their selected tests reach
  (`supply_chain_goexec_test.go`); undeclared exec sites fail the guard.
- #1735: consumed descendants of directory inputs are probed against the
  classifier.
- #1608: five paths fixtures only name stop triggering them. Trigger rate 34% of
  dev merges and 48% of main merges over 60 days to 2026-12-09, from 42% and 53%.

## Not done

- #1718: fixed by #1579; close once a seeded `go-feedback-v2` entry appears.
- #1725: the slow tests exist only on dev; needs a dev PR.
- #1607: watch-only.
- #1733: one-off missing macOS runner on 2026-12-08; closes on the next green night.
- #1729 / #1697: every `pull_request_target` workflow ends in startup_failure since
  2026-12-03. An org admin must read the startup error of run 48172432145 and the
  org audit log between 2026-12-01T12:53Z and 2026-12-03T10:32Z.
