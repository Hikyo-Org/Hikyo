# Release root transition (#2006)

Issue: [#2006](https://github.com/Hikyo-Org/Hikyo/issues/2006). Design and threat model:
[release root transition ADR](../adr/release-root-transition.md) (Proposed).

## Result

- A binary that pins another release root than an installation records can upgrade it
  only with a recovery-signed `hikyo.dev/recovery-bridge/v3` statement that names both
  roots, the exact release and the engine. The new root is recorded in the transaction
  that starts the upgrade.
- Unattended upgrades, preparation, maintenance, restore, recovery and resume never
  change the root.
- Authoring: `recovery-bridge.sh author ... NOT_AFTER PREVIOUS_ROOT`. Checking:
  `verify-recovery-bridge.sh unsigned|proposal ... PREVIOUS_ROOT_SHA256`.
- Sigstore key rotation is a separate problem with its own issue:
  [#2062](https://github.com/Hikyo-Org/Hikyo/issues/2062).

## Where it lives

| Part | File |
|---|---|
| Statement rules | `internal/releasetrust/bridge.go` |
| Route planning | `internal/upgradecompat/plan.go` (`PlanRouteFromRoot`) |
| Bundle and offline drill | `internal/upgradebundle/bundle.go` |
| Who may cross | `internal/upgradegate/gate.go` (`mayCrossRoot`) |
| Atomic acceptance | `internal/store/upgrade/acceptance.go` (`rootAccepted`), `state.go` |
| Operator commands | `internal/app/upgrade_gate.go`, `backup_upgrade.go`, `automatic_release.go` |
| Statement derivation | `internal/recoverybridge/derive.go` |

## Evidence

- `internal/upgradegate/root_transition_test.go`: refusals and the accepted path, an
  interrupted transition, and export plus offline drill, on SQLite and PostgreSQL.
- `internal/store/upgrade/root_transition_test.go`: acceptance rules, and a process
  killed before and after the commit.
- `internal/upgradecompat/root_transition_test.go` and
  `internal/releasetrust/root_transition_test.go`: planner and statement rules.
- `scripts/release/recovery-bridge-rehearsal.sh`: authoring, signing, verification and
  refusals of the v3 form with throwaway keys.

## Remaining, owner only

1. Maintainer security review of the pull request.
2. Accept the ADR and its proposed amendments to the two locked ADRs through
   [GOVERNANCE.md](../../GOVERNANCE.md#amendment-procedure).
3. Release this code in the first release that pins `recovery-2`, or earlier, then run
   the [ceremony](../operations/recovery-bridge-ceremony.md) once per source release still
   in use (v1.0.0 and v1.1.0 at least).

## Follow-ups

- No tool authors a non-legacy recovery bridge for a nightly source, so an enrolled
  nightly installation cannot cross yet.
- When a later root is retired, add its recovery key to `bridgeDeniedSigners` in the
  release that pins its successor.
