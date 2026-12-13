# Small fixes batch: #1683, #1688, #1650

## Done

- #1683: the pairing identity probe, the native anchor filter and redemption now
  share `remotefetch.ASCIIHost`. Regression: the dual-chain listener case in
  `internal/app/pairing_identity_test.go` with a fullwidth spelling of
  `localhost`.
- #1688: shell `case` classes are spelled out in `scripts/release/`,
  `scripts/lib/release.sh` and `install/install.sh.in`. Regression in
  `scripts/release/create-manifest_test.sh`; it can only fail where `/bin/sh` is
  bash 3.2 and the `en_US.UTF-8` locale exists.
- #1650: comment wording only.

## Not changed

- Range classes remain in `scripts/ci/` and `scripts/acceptance/`.

## Deferred (overlap with open pull requests)

| Issue | Waits for | File |
| --- | --- | --- |
| #1536 | #1551 | `internal/lint/appendonly.go` |
| #1649 | #1538 | `internal/service/rotation_executor.go` |
| #1660 | #1538 | `internal/cli/credential_rotation.go`, `web/src/api/rotations.ts` |
| #1667 | #1561 | `internal/app/automatic_upgrade.go` and the other upgrade call sites |

Note for #1667: the nightly bridge (`install/upgrade-nightly.sh`) reads
`release-trust-installed.json` from root's CLI state directory and
`HIKYO_STATE_DIR`, not from the native host's upgrade state directory. "Write the
mark the way `hikyo update` does" therefore needs a choice of path.
