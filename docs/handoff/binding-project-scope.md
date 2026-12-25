# Handoff: project-scoped federation bindings

Decision: owner, 2026-12-23. Design: [machine-identities ADR, "Amendment: bindings are unique per project"](../adr/machine-identities.md#amendment-bindings-are-unique-per-project).

## Result

An external identity can be bound once in each project. A federated token resolves only through the binding of the project the request names.

## Where things are

| What | Where |
| --- | --- |
| Schema: org and project on `machine_credentials`, composite foreign key, unique index | migration `00115` on both engines |
| Lookup | `FederatedBindingByIdentity`, `internal/authz/federation.go` |
| The scope handed to the lookup | `authorize` and `authorizeKey` in `internal/service/service.go` |
| Refusal event with the claimed scope | `RecordBindingRefusal` in `internal/service/federation.go` |
| Tests | `internal/isolation/federation_binding_scope_test.go`, `internal/store/migrate/binding_project_scope_test.go` |

## Rule to keep

**A path that a federated caller can reach must resolve it through `authorize` or `authorizeKey`.** They hand the addressed scope to the lookup. A direct `actor.resolve` has no scope and refuses every federated caller. That is safe, but it breaks the operation.

**The pre-upgrade drill runs the new code on the old schema.** It mints a trial credential in a copy of the database before any migration, so that insert has a variant without the new columns (`RecoveryInsertMachineCredentialBeforeBindingScope`).

## Also changed

- The file-target report and the entry check of offline records now record a refused federated caller, like the other delivery operations.
