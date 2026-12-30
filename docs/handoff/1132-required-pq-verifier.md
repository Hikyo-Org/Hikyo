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

## Review repairs on PR #1663

- Compose coordinators read release trust from the deployment's
  `environment_file`; ECS and host-run Kubernetes coordinators refuse to prepare
  a release until their environment states a posture; `run` logs the compat
  warning. The shipped unit loads `/etc/hikyo/security-maintenance.env`.
- The nightly bridge reads the managed server's environment file and checks the
  remembered installed releases; `install.sh` honours `HIKYO_STATE_DIR` and the
  PQ floor.
- A PQ-signed release can no longer go below the installed one, and a missing
  `HIKYO_PQ_EVIDENCE_DIR` is refused.
- Native and Compose coordinators refuse release trust variables in their own
  environment, and coordinator child processes never inherit them.
  `security-maintenance.env` must be root-owned, mode 0600.
- Not done:
  - (a) Resolved by #1886 (#1665): the chart's `releaseTrust` values configure
    the server and the coordinator.
  - (b) Resolved by #2356 (#1666): an ECS or host-run Kubernetes coordinator
    refuses when it is weaker than what the server's workload declares.
  - (c) `sudo hikyo upgrade` writes no installed-release mark (#1667).
  - (d) `install.sh`, self-update and the PQ floor do not serialize their writes
    (#1668).
  - The DEC-05 and DEC-14 ADR wording is left to the parent task.

## CI and second review repairs on PR #1663

- `internal/config` carries the release trust settings unparsed again as a leaf
  package; `cmd/hikyo` validates them at load. `tool_paths` covers
  `internal/filedurability`.
- Without PQ evidence, an approved digest at the PQ-verified sequence admits only
  the installed or running release (gate, self-update, `install.sh`, nightly
  bridge). R-17 stays registered for two PQ-signed manifests at one sequence.
- The nightly bridge checks the PQ floor under a pin and refuses an oversized
  configuration or environment file. Coordinators refuse a release trust value
  containing `$`.
