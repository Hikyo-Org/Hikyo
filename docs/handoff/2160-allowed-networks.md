# Handoff: allowed networks for service accounts

Decision: [PR #2160](https://github.com/Hikyo-Org/Hikyo/pull/2160). Implementation: the pull request that adds this file, stacked on it.
Design and owner decisions: [machine-identities ADR, "Amendment: allowed networks"](../adr/machine-identities.md#amendment-allowed-networks).

## Result

A service account can carry up to 20 networks. Its tokens and federation bindings then authenticate only from them, over REST and MCP. It is set with `PUT .../service-accounts/{id}/allowed-networks` (API revision 24), `hikyo sa set-networks`, or the Machine access page.

## Where things are

| What | Where |
| --- | --- |
| List rules: parsing, matching, narrow or widen | `internal/domain/networks.go` |
| The check, last in authentication | `internal/authz/network.go` |
| Refusal counting, summaries, limits | `internal/store/authn/network_refusal.go`, table `network_refusals` |
| One write at a time for refusals | `internal/store/write_batcher.go`, used by `internal/store/tx/tx.go` |
| Changing the list, lockout confirmation | `internal/service/networks.go` |
| Summary sweep and its health | `internal/service/refusal.go` |
| Schema | migration `00110` on both engines |

## Two rules to keep

- **A refusal must never write a row that revocation or account deletion writes.** The first version did, and one refused token could make both fail on PostgreSQL. `TestAllowedNetworksFloodDoesNotBlockRevocation` covers it.
- **The last-used write must keep its age condition in the `UPDATE`.** Without it every request in flight writes the credential row, and a burst can fail a revocation.

## Upgrade notes

- `hikyo sa credential list` has two new columns at the end, and `sa list` has one. Scripts that read columns from the left keep working. Scripts that read the last column do not.
- Federation and MCP calls now record last use. Before, only tokens over REST did.
- Credentials have no known address until their first use after the upgrade, so a first list asks for confirmation.

## Remaining work

1. When this merges, close the reopened tickets [#15](https://github.com/Hikyo-Org/Hikyo/issues/15), [#24](https://github.com/Hikyo-Org/Hikyo/issues/24), [#25](https://github.com/Hikyo-Org/Hikyo/issues/25) and [#32](https://github.com/Hikyo-Org/Hikyo/issues/32), unless another open amendment uses one by then. Leave [#23](https://github.com/Hikyo-Org/Hikyo/issues/23) open until row-level security is implemented ([PR #2172](https://github.com/Hikyo-Org/Hikyo/pull/2172)). Leave [#17](https://github.com/Hikyo-Org/Hikyo/issues/17) open until the ticket step of the 2026-12-03 amendment in the machine-identities ADR is also done.
2. This is migration 00110. [PR #2163](https://github.com/Hikyo-Org/Hikyo/pull/2163) also adds a migration and must take the next free number when it merges second. Renumbering also means regenerating `internal/buildcompat/development.json` (`go run ./scripts/release/compatibility --development --out <new file>`), updating `removePostLegacyAdditionsFixture`, and the version check in `internal/store/authn/recovery_compat.go`. This is also API revision 24. [PR #2132](https://github.com/Hikyo-Org/Hikyo/pull/2132) claims 23, which `dev` already uses, so whichever merges second takes the next one in `api/spec.go`, `x-hikyo-min-revision` and this handoff.
3. When the `envelope_required` answer (SY1) is built, it must come after the network check.
4. The refusal events should feed the alerts of [#2095](https://github.com/Hikyo-Org/Hikyo/issues/2095) and [#1038](https://github.com/Hikyo-Org/Hikyo/issues/1038) when those exist. The first version sends no email.
