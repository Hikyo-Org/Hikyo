---
id: US-OPS-06
title: "Deploy and upgrade on Kubernetes through Flux with Helm"
persona: "instance operator / platform engineer"
priority: P1
status: draft
surfaces: [operator, install]
targets: [dev]
criteria:
  - id: AC1
    text: "Default chart values reconcile under Flux and Argo CD without disabling features by hand."
    mode: todo
  - id: AC2
    text: "An upgrade that needs a migration waits for the documented approval, then completes; probes do not restart pods mid-migration."
    mode: todo
  - id: AC3
    text: "The chart does not install the cluster-wide operator unless asked, or the default is stated with its RBAC footprint (`values.yaml operator.enabled: true`; external feedback \"a cluster wide operator default can be an issue\")."
    mode: todo
  - id: AC4
    text: "An unattended upgrade path exists only behind an explicit flag and refuses when no local recovery custody is configured."
    mode: todo
---
As a platform engineer, I want to install and upgrade Hikyo through my GitOps repo with the signed Helm chart so that it is managed like every other workload on my cluster.

## Assumptions users bring

- `helm upgrade` with a new chart version migrates automatically; chart defaults are compatible with Flux/Argo; operator is optional.

## Journey

1. Add the OCI Helm repo and a HelmRelease (`install/gitops/flux.yaml`).
2. Set values (origin, PostgreSQL DSN secret, root key secret).
3. Reconcile; approve the migration step as documented.
4. Bump the chart version in Git to upgrade.
5. Watch Flux reconcile and check `/api/v1/meta`.
6. Optionally enable unattended container upgrades with an explicit flag.

## Clash notes

- The documented upgrade is a suspended-Flux maintenance procedure; continuous chart-version bumps in Git do not exist. The story covers a controlled GitOps install plus that maintenance upgrade.

## Hands-on result (2026-12-12)

- AC1: WORKS for the reported default: the security-maintenance coordinator now renders only when `upgrade.unattended.enabled=true`, and with `examples/singleton-manual.yaml` the chart lints clean and renders only NetworkPolicy, ConfigMap, Service and Deployment. CONFUSING: the cluster-wide operator is still on by default, and the GitOps generator refuses anything but `operator.enabled=false`, so the supported Flux path disables a default feature by hand.
- AC2: DECISION and NOT-TESTED. Migration is out of band, so the probes (startup `/readyz`, 30×5 s) never see it. There is no in-cluster "wait for approval" state.
- AC3: CONFUSING: the cluster-wide operator is on by default (`operator.enabled: true`, `namespaces: []`). That renders a ClusterRole with `secrets` get/create/update/patch cluster-wide and workload patch, and the only note is "Empty watches cluster-wide".
- AC4: WORKS at schema level: default `false`, and enabling it without `upgrade.stateExistingClaim` fails the schema. CONFUSING: enabling `upgrade.unattended.enabled=true` renders no coordinator, and the NOTES say the chart ships no feed trust root, so a source checkout cannot test the unattended path.
