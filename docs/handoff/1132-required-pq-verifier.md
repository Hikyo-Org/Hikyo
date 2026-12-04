# #1132 handoff: SLH-DSA and the required PQ verifier (DEC-02, DEC-14 amended)

Follows [1132-release-verifiers.md](1132-release-verifiers.md). Where that file
says no shipping path calls the verifiers, this one supersedes it.

## Result

- SLH-DSA-SHA2-128s is a verify-only algorithm. The recovery set is exactly
  P-256, ML-DSA-65 and SLH-DSA; each release manifest set needs the release
  ML-DSA key and the pinned root SLH-DSA key.
- The pin is a local root file checked against a SHA-256 of the whole document.
- Strict trust (`HIKYO_RELEASE_TRUST=strict` or a pin) is applied by the upgrade
  gate (startup, migrate, preflight), the self-updater, the host and container
  upgrade paths, `install.sh` and the nightly bridge (digest only in the shell
  scripts).
- Without PQ evidence only an operator-approved `release-manifest.json` SHA-256
  is accepted, never moving the sequence backwards.

## Evidence

- Local: `go test` passes for `releasetrust`, `selfupdate`, `config`, `cli`,
  `cmd/hikyo`, `hostupgrade`, `upgradebundle`, `upgradegate`, and `internal/app`
  (split as CI splits it). `-race` passes for `releasetrust` (125 s) and
  `selfupdate`. `fast-feedback.sh --working-tree` and the installer script tests
  pass; the installer fixture ran against a stand-in `cosign`.
- Review: fresh-context review pending. Cross-provider review SKIPPED, not CLEAN.

## Remaining work

- Owner: ML-DSA and SLH-DSA recovery key custody (HOLD). No production key, root
  or signature exists.
- Offline signing tool.
- DEC-05 (amended) 180-day degraded diagnostics: only the startup and update
  warnings exist, because the effective date is not set.
- Helm chart values for the release-trust settings.
- Nightly PQ signer (E-15) and anchor bootstrap (E-11).
- `docs/security/pqc/qualification-packet.md` still records the earlier state; it
  is a point-in-time record.

## Next steps

1. Name custody, then follow the ceremony in
   [the runbook](../operations/pqc-release-signing-runbook.md).
2. Decide whether a separate SLH-DSA release key should replace the root key on
   release manifests.
