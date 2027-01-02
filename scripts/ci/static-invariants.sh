#!/usr/bin/env bash
# Fast-feedback form of the static repository invariants. Each test below reads
# Go sources, the SQL query files or the authorization registry: none opens a
# database, starts PostgreSQL or runs an isolation fixture. The complete suites
# stay in ci-invariants.yml and the isolation shards; this only reports their
# static failures on the PR head, before merge. Run from the checkout under test with Go on PATH.
#
#   internal/boundary   whole package: TestForbiddenEdges and the import/package fences
#   internal/isolation  the numbered TestInvariant<N> suites (route/CLI classification,
#                       registry, cache discipline = invariant 12, pinning) plus
#                       TestCacheDeclarationFindings and TestPackageScopeNames; unnumbered
#                       ones such as TestInvariantAuditCompleteness stay in the full runs
#   internal/lint       TestVetDriverChangedPackages: the per-package analyzers (driver handles,
#                       fence, ...) in the default build context over the changed packages
#                       only, named in HIKYO_VET_PACKAGES. The whole-module parts and the other
#                       contexts (TestVetDriverRepo) stay in ci-invariants.yml and the full run.
set -euo pipefail

work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-static-invariants.XXXXXX")
trap 'rm -rf "$work"' EXIT
# An interrupted build can exit 1 like a compile error, after which the suites would still run.
trap 'exit 130' INT
root=$(pwd)

# One build graph for the three test binaries; they then run side by side. Go still writes the
# binaries that do compile when another one does not, and those run: a compile error in one
# package must not hide what the other suites find. The script fails either way.
status=0
go test -c -o "$work/" ./internal/boundary ./internal/isolation ./internal/lint || status=$?
printf 'static-invariants: test binaries built in %ss (exit %s)\n' "$SECONDS" "$status"

pids=()
run_in() {
	local dir=$1 binary=$2
	shift 2
	if [ ! -x "$work/$binary" ]; then
		printf 'static-invariants: %s was not built, so its checks did NOT run; fix the build error above first\n' "$dir" >&2
		[ "$status" -ne 0 ] || status=1
		return 0
	fi
	(cd "$root/$dir" && "$work/$binary" "$@" && printf 'static-invariants: %s finished at %ss\n' "$dir" "$SECONDS") &
	pids+=("$!")
}
run_in internal/boundary boundary.test
run_in internal/isolation isolation.test -test.run '^(TestInvariant[0-9]+.*|TestCacheDeclarationFindings.*|TestPackageScopeNames.*)$'
# A wide change would vet most of the module; the full run covers that.
max_vet_packages=25
read -r -a vet_packages <<<"${HIKYO_VET_PACKAGES:-}"
if [ "${#vet_packages[@]}" -gt "$max_vet_packages" ]; then
	printf 'static-invariants: more than %s changed packages; lint left to the full run\n' "$max_vet_packages"
	HIKYO_VET_PACKAGES=''
fi
# The 220 s feedback deadline is fixed. Vet of a wide scope took over 100 s after a cold 80 s
# build (#1881) and ran out the deadline, so lint runs here only with this much budget left.
# Local runs have no deadline and always lint. A scope is deferred only where a later step can take
# it: CI hands it to the step after fast feedback (vet_deferred in GITHUB_OUTPUT), which fails the
# job if vet fails. Without a writable GITHUB_OUTPUT the vet runs here, so it is never dropped.
min_vet_seconds=120
if [ -n "${HIKYO_VET_PACKAGES:-}" ] && [ -n "${GITHUB_OUTPUT:-}" ] && [ -w "$GITHUB_OUTPUT" ] && [[ ${FAST_FEEDBACK_DEADLINE:-} =~ ^[1-9][0-9]{0,10}$ ]]; then
	left=$((FAST_FEEDBACK_DEADLINE - $(date +%s)))
	if [ "$left" -lt "$min_vet_seconds" ]; then
		printf 'static-invariants: only %ss of the deadline left after the build (need %ss); scoped vet deferred to the next job step, which must pass before the check does\n' "$left" "$min_vet_seconds"
		printf 'vet_deferred=%s\n' "$HIKYO_VET_PACKAGES" >>"$GITHUB_OUTPUT"
		HIKYO_VET_PACKAGES=''
	fi
fi
export HIKYO_VET_PACKAGES
run_in internal/lint lint.test -test.run '^TestVetDriverChangedPackages$'
for pid in ${pids[@]+"${pids[@]}"}; do
	wait "$pid" || status=$?
done
exit "$status"
