#!/usr/bin/env bash
# Keep the app's database-drop checks out of concurrent package migrations:
# DROP DATABASE waits for the shared PostgreSQL checkpoint/fsync queue.
# Run repository analysis separately: its cross-platform compiler loads must
# not compete with all runtime suites for CPU and memory. Every test runs once.
# Only internal/lint needs the compiled lint matrix; internal/boundary just runs
# `go list -json` (no export data) and internal/isolation is sharded elsewhere,
# so the pool skips the multi-minute prepare-lint-cache compile.
#
# Modes (default pool, which the frozen test_core step invokes without arguments):
#   pool    every package except isolation, app and lint, concurrently
#   serial  prepare the lint cache, then internal/app and internal/lint, alone,
#           in the one test_core_serial job of a pull request or push
#   app, packaged, lint  the three serial commands, one per test_core_serial
#           lane of a merge group (lint alone when the group plans race, whose
#           shards run internal/app); only app and packaged need PostgreSQL and
#           only lint needs the lint cache
# All modes run the same inventory checks, so a package cannot drop out of both.
set -euo pipefail
mode=${1:-pool}
case "$mode" in
  pool | serial | app | packaged | lint) ;;
  *)
    echo "test core: unknown mode '$mode' (want pool, serial, app, packaged or lint)" >&2
    exit 2
    ;;
esac
# Compile the lint matrix before Go's package-test alarm starts, in serial mode
# only (the sole consumer is internal/lint, which runs alone on its own runner).
if [[ "$mode" == serial || "$mode" == lint ]]; then
  go run ./scripts/ci/prepare-lint-cache
fi
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/hikyo-test-core.XXXXXX")
trap 'rm -rf "$work"' EXIT
isolation_package=$(go list ./internal/isolation)
app_package=$(go list ./internal/app)
lint_package=$(go list ./internal/lint)
go list ./... >"$work/all"
if [[ "$isolation_package" == "$app_package" ]] ||
  [[ $(grep -Fxc "$isolation_package" "$work/all" || true) != 1 ]] ||
  [[ $(grep -Fxc "$app_package" "$work/all" || true) != 1 ]] ||
  [[ $(grep -Fxc "$lint_package" "$work/all" || true) != 1 ]] ||
  [[ -n $(sort "$work/all" | uniq -d) ]]; then
  echo 'test core: package inventory is missing or duplicates an expected package' >&2
  exit 1
fi
if ! grep -Fvx -e "$isolation_package" -e "$app_package" -e "$lint_package" "$work/all" >"$work/concurrent" ||
  [[ ! -s "$work/concurrent" ]]; then
  echo 'test core: concurrent package inventory is empty' >&2
  exit 1
fi
status=0
if [[ "$mode" == pool ]]; then
  # scripts/ci alone can pass Go's 10 m package alarm.
  xargs go test -count=1 -timeout=20m <"$work/concurrent" || status=1
else
  # Run lint even if app failed, preserving useful coverage on red runs.
  # internal/app's packaged-binary tests link cmd/hikyo or a signed coordinator
  # about ten times (~20 s each), which together with the rest crossed Go's 10 m
  # package alarm. -skip and -run take the same pattern, so every test runs
  # exactly once; a renamed test falls into the first invocation, never out.
  packaged='Packaged|^TestActualDefaultDevCLIStartsAndRestarts$'
  if [[ "$mode" == serial || "$mode" == app ]]; then
    go test -count=1 -skip "$packaged" "$app_package" || status=1
  fi
  if [[ "$mode" == serial || "$mode" == packaged ]]; then
    go test -count=1 -run "$packaged" "$app_package" || status=1
  fi
  # The vet driver compiles and analyzes every context; measured 331 s on a
  # hosted runner after the lint cache is prepared (invariants run
  # 44714758733, head 2ad5ad17f; 461 s in the earlier run 44694008741), so
  # 20 m is 2.6x to 3.6x headroom without hiding a hang.
  if [[ "$mode" == serial || "$mode" == lint ]]; then
    go test -count=1 -timeout=20m "$lint_package" || status=1
  fi
fi
exit "$status"
