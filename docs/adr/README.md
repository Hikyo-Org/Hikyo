# Architecture decision records

The locked design authority for Hikyo. Every non-trivial invariant in the
code cites one of these files by short name — "the encryption-model ADR",
"the permission-model ADR" — and the tests under `internal/isolation/` and
`internal/lint/` enforce the invariants the ADRs name. The ADRs were
synthesised on the `wayfinder-docs` branch and vendored here on 2026-08-19 so
the authority the code cites ships with the code; `docs/adr/` on `main` is the
canonical copy from that date. The frozen UI prototypes the ui-spec refers to
stay on that branch (`prototype/`), as do the research notes' images.

**The sanctioned store→transport alias seam.** `internal/service` exposes a
small set of Go aliases to store-owned types: `AdapterTarget`,
`AdapterConflictEntry`, `AdapterConflictArtifact`, `AdapterRecord`, and
`AdapterMove` in `adapters.go`, plus `RetentionConsequence` in `pins.go`. These
types are intentionally shared with transport mapping instead of restated as
service-owned views. The system-architecture ADR owns the import direction,
and `internal/boundary/boundary_test.go` mechanically forbids handlers from
importing `internal/store`; transport therefore cannot reach the datastore
directly. Piloting service-owned views remains a separate decision
([#516](https://github.com/Hikyo-Org/Hikyo/issues/516) option b).

Read every ADR **through its amendment banners**: the banner text wins over
the body below it. A change that contradicts a locked ADR reopens the ADR
(amendment banner, independent review and classification) rather than
diverging silently: the procedure is
[oss-mechanics.md](./oss-mechanics.md) § Governance. The
build-ready synthesis across these files is [`../spec/`](../spec/README.md);
`inheritance-model.md` is superseded in full by `flat-model.md` and is kept only
for its ripple register.

## Short name → file

| Cited as | File |
| --- | --- |
| action-approval ADR (proposed) | [action-approval.md](./action-approval.md) |
| api-cli-surface ADR | [api-cli-surface.md](./api-cli-surface.md) |
| audit-model ADR | [audit-model.md](./audit-model.md) |
| ci-coverage-cuts ADR | [ci-coverage-cuts.md](./ci-coverage-cuts.md) |
| compose-integration ADR | [compose-integration.md](./compose-integration.md) |
| database-role-split ADR | [database-role-split.md](./database-role-split.md) |
| deployment-adapter ADR | [deployment-adapter.md](./deployment-adapter.md) |
| design-tooling ADR | [design-tooling.md](./design-tooling.md) |
| desktop-app ADR | [desktop-app.md](./desktop-app.md) |
| encryption-model ADR | [encryption-model.md](./encryption-model.md) |
| flat-model ADR | [flat-model.md](./flat-model.md) |
| github-adapter ADR | [github-adapter.md](./github-adapter.md) |
| gitlab-adapter ADR | [gitlab-adapter.md](./gitlab-adapter.md) |
| hosted-service ADR | [hosted-service.md](./hosted-service.md) |
| human-auth ADR | [human-auth.md](./human-auth.md) |
| incident-containment ADR | [incident-containment.md](./incident-containment.md) |
| import-paths ADR | [import-paths.md](./import-paths.md) |
| inheritance-model ADR (superseded) | [inheritance-model.md](./inheritance-model.md) |
| k8s-integration ADR | [k8s-integration.md](./k8s-integration.md) |
| k8s-condition-reporting ADR | [k8s-condition-reporting.md](./k8s-condition-reporting.md) |
| lint-analysis-driver ADR | [lint-analysis-driver.md](./lint-analysis-driver.md) |
| transit ADR | [transit.md](./transit.md) |
| machine-identities ADR | [machine-identities.md](./machine-identities.md) |
| member-access-rules ADR | [member-access-rules.md](./member-access-rules.md) |
| mcp-server ADR | [mcp-server.md](./mcp-server.md) |
| multi-instance ADR | [multi-instance.md](./multi-instance.md) |
| mvp-boundary ADR | [mvp-boundary.md](./mvp-boundary.md) |
| ops-spec ADR | [ops-spec.md](./ops-spec.md) |
| oss-mechanics ADR | [oss-mechanics.md](./oss-mechanics.md) |
| permission-model ADR | [permission-model.md](./permission-model.md) |
| personal-values ADR (accepted) | [personal-values.md](./personal-values.md) |
| revision-model ADR | [revision-model.md](./revision-model.md) |
| saml-sp ADR | [saml-sp.md](./saml-sp.md) |
| schema-model ADR | [schema-model.md](./schema-model.md) |
| security-maintenance ADR (proposed) | [security-maintenance.md](./security-maintenance.md) |
| scim-provisioning ADR | [scim-provisioning.md](./scim-provisioning.md) |
| secret-scanning ADR | [secret-scanning.md](./secret-scanning.md) |
| source-of-truth ADR | [source-of-truth.md](./source-of-truth.md) |
| signed-upgrade-compatibility ADR | [signed-upgrade-compatibility.md](./signed-upgrade-compatibility.md) |
| system-architecture ADR | [system-architecture.md](./system-architecture.md) |
| generated-boundaries ADR (proposed) | [generated-boundaries.md](./generated-boundaries.md) |
| post-quantum-migration ADR (proposed) | [post-quantum-migration.md](./post-quantum-migration.md) |
| release-root-transition ADR (proposed) | [release-root-transition.md](./release-root-transition.md) |
| tenant-isolation ADR | [tenant-isolation.md](./tenant-isolation.md) |
| threat-model ADR | [threat-model.md](./threat-model.md) |
| workload-push-delivery ADR (proposed) | [workload-push-delivery.md](./workload-push-delivery.md) |
| vault-kv-adapter ADR | [vault-kv-adapter.md](./vault-kv-adapter.md) |

Background research the ADRs cite lives in [`../research/`](../research/).

- [Stable workflow signing and reviewed publication](stable-workflow-signing.md)
