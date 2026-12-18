# Rekor shard rotation hotfix

## Result

Nightly publication failed after the 2026-12-11 rotation with `nightly checkpoint identity or
tree size differs from pinned evidence`. Public Rekor v1 had rotated its active
shard from `rekor.sigstore.dev - 1193050959916656506` to
`rekor.sigstore.dev - 4550998590437189948` under the unchanged log key
`c0d23d6ad406973f9559f3ba2d1ca01f84147d8ffc5b8445c224f98b9591801d`.

This hotfix:

- re-authorizes trust through recovery (metadata 4, catalog 6, re-signed stable
  policy) with a nightly policy pinned to the new shard, keeping the previous
  nightly policy authorized;
- makes the Go verifier and `install/upgrade-nightly.sh` accept any
  `<pinned host> - <tree ID>` shard of the pinned log key, so v1.0.0 and v1.1.0
  keep verifying and later same-key rotations need no re-signing;
- freezes the last workflow-signed trust (v1.1.0) as the bootstrap test fixture.

See the [trust record](../../release/trust/BOOTSTRAP.md#rekor-shard-rotation-2026-12-11).

This bundle also carries the intent of two earlier drafts. #1873 (pin the new
nightly shard) and #1882 (a compiled list of frozen shards) are superseded by
the any-shard check; their Rekor evidence, handoff note and real v1.0.0 and
v1.1.0 manifest tests are kept. A compiled shard list is not used: it would
need a code change for every rotation and contradicts the any-shard check.

## Evidence

- `nightly preflight` and `stable preflight --trust release/trust` authenticate
  the recovery-signed trust.
- `install/upgrade-nightly_test.sh`, `internal/releasetrust`, `recoverybridge`,
  `selfupdate`, `upgradebundle`, `upgradeassembly` and `scripts/release` pass.
- `TestRealReleases*` passes with the real v1.0.0 and v1.1.0 public proofs
  (`HIKYO_BRIDGE_EVIDENCE`), which CI does not provide.
- Reverting to an exact origin check fails 153 `internal/releasetrust` tests.

## Remaining work

1. After merge, run `gh workflow run nightly-manual.yml` (or wait for the
   schedule) and confirm publish succeeds. Until a new-shard nightly exists, the
   upgrade bootstrap refuses the latest (old-shard) nightly.
2. Confirm the docs deploy serves the matching bootstrap. Trust goes live on
   merge: `install/upgrade-nightly.sh` reads `release/trust` from
   `raw.githubusercontent.com/.../refs/heads/main`, while `hikyo.app` serves the
   script from the last Pages deployment. Until `docs.yml` deploys the merged
   script, the old `hikyo.app/upgrade-nightly.sh` refuses the rotated policy, and
   nothing gates `nightly.yml` on that deployment. The `docs.yml` deploy job
   detects a mismatch after the fact and fails; it does not prevent the window.
   The security-feed publisher replaces the script in a re-served build with
   main's copy, so it cannot restore a stale one. Check by hand, which prints `1`:

   ```sh
   curl -fsS "https://hikyo.app/upgrade-nightly.sh?$(date +%s)" | grep -c 'rekor.sigstore.dev - 4550998590437189948'
   ```
3. Publish the next stable release soon: until then `install.sh` refuses fresh
   stable installs with `metadata: trust rollback refused`. Stable 1.1.x
   installations upgrade once with the manual procedure.
4. Plan the Rekor v2 migration separately. It needs a TSA in the policy and
   changes the integrated-time contract in this profile.
