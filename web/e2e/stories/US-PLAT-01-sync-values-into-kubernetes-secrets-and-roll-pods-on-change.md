---
id: US-PLAT-01
title: "Sync values into Kubernetes Secrets and roll pods on change"
persona: "platform engineer"
priority: P1
status: draft
surfaces: [operator]
targets: [dev]
criteria:
  - id: AC1
    text: "A published change appears in the Secret within the documented interval."
    mode: todo
  - id: AC2
    text: "Rollout triggers restart the target workload without Reloader."
    mode: todo
  - id: AC3
    text: "Failures (auth, trust, missing reveal grant) appear as `HikyoSecret` conditions with a reason."
    mode: todo
  - id: AC4
    text: "An unpublished draft never reaches the Secret."
    mode: todo
  - id: AC5
    text: "Docs state the ESO status and map ExternalSecret fields to HikyoSecret."
    mode: todo
  - id: AC6
    text: "An operator-only install (Hikyo running elsewhere) needs no dummy server values."
    mode: known-gap
    issue: 1818
---
As a platform engineer, I want published values to land in a Kubernetes Secret and my Deployment to roll when they change so that apps get new config without manual restarts.

## Assumptions users bring

- I can use ESO with a Hikyo provider; `refreshInterval`; pods do not restart unless I add Reloader.

## Journey

1. Install the operator with the chart.
2. Create a `HikyoInstance` pointing at the server, with workload identity.
3. Create a `HikyoSecret` selecting project/environment and target Secret name.
4. Publish a change in Hikyo.
5. See the Secret update and the Deployment roll via rollout trigger.
6. Check `HikyoSecret` conditions on failure.
7. Try ESO: no surface found for an ESO provider.

## Clash notes

- Kubernetes users expect an ESO provider instead of another operator; Hikyo ships its own operator only.

## Hands-on result (2026-12-12)

- AC1: WORKS. `LOG_LEVEL` publish reached `shop-env` in 10 s (`resyncInterval: 1m`).
- AC2: WORKS. Deployment annotated `hikyo.dev/secrets: shop-env`, pod template got `stamp.hikyo.dev/shop-env: v1:<hex>`, new pod rolled.
- AC3: WORKS for missing reveal (`Delivery=False UndeliveredSecrets` naming `DB_PASSWORD` and the exact remedy) and no scope (`AuthorizationWithdrawn`). CONFUSING for auth and trust. BROKEN for the documented credential path.
- AC4: WORKS. Staged `DB_PASSWORD=draft-only`; the Secret kept `s3cret-2`.
- AC5: CONFUSING. `kubernetes-operator.mdx:787-789` says it is a "future direction". There is no ExternalSecret to HikyoSecret migration mapping.
- AC6: BROKEN: `helm lint chart/hikyo` with defaults fails on `database.existingSecret`, `rootKey.existingSecret`, `externalOrigin`, `upgrade.existingClaim` and `upgrade.stateExistingClaim`. An operator-only install against an external Hikyo needed `replicaCount: 0` plus dummy Secret and claim names, which still renders a server Deployment, Service and NetworkPolicy. (gap: #1818)
