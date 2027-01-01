# Dev red after the transit custody change (#2476)

## Cause

Merge `97f8c1119` removed `transit.Software.Keyring`. The service now passes the
project's sealer on each `transit.Target`, so the software provider holds no
keys. The merge updated every caller on its own branch. The ML-DSA drills in
`internal/isolation/transit_mldsa_ops_test.go` came to `dev` through #2353, were
not on that branch, and still set the field. Git reported no conflict, and
`internal/isolation` stopped compiling.

Every failed job except the aggregate `ci-required` compiles or vets that
package. `test_core_serial` shows only a truncated vet command, not the compile
error.

## Fix

#2480 builds the drills' provider as `&transit.Software{}`, as
`internal/app/generation.go` does. No production code changed.

## Validation

On macOS the `internal/isolation` suite passed on SQLite and PostgreSQL 18. Tests
that need external providers, such as the AWS emulators, Vault and OpenBao, were
skipped. `internal/lint` and the client skew check passed too.

The kind-based `k8s-e2e` job and the floor benchmark were not run locally and are
unproven for this fix. The `ci-dev` run after the merge has to pass them.

## Left open

The merge reached `dev` without a passing full CI run on the merged tree.
#2480 does not change how such merges are checked.
