# Delivery fetches may decline offline receipts (PR #2178)

## Result

`fetchDelivery` accepts `omit_snapshot_receipts` (API revision 23, default `false`).
The Kubernetes operator, machine `values export` and `hikyo run` without a config send
it. Clients that save an offline snapshot do not: `hikyo run` with a config,
`compose render`, `compose sync` and file sync. Authorization, the cursor, the change
token and the audit records are unchanged.

The owner accepted the amendment text in the
[compose](../adr/compose-integration.md) and [audit](../adr/audit-model.md) ADRs on
2026-12-23, and waived the cross-model review and reopening #18 and #24.

## Evidence

- Full fetch of 200 keys, real server: 151,294 bytes with receipts, 34,526 without
  (SQLite); 150,289 to 150,693 bytes with receipts, 34,526 without (PostgreSQL). An
  unchanged poll stays 409 bytes.
- The v1.0.0 and v1.1.0 operator clients received all 200 values from the new server on
  both engines.
- The new operator client got HTTP 200 from the v1.0.0 and v1.1.0 routing, contract
  validation and delivery handler. The service behind that handler was a stub.
- `TestDeliveryOmitsSnapshotReceipts` and the existing Compose and file-sync offline
  reconciliation tests pass on both engines.

The sizes and the version checks came from a throwaway harness that is not committed.

## Remaining work

- `compose doctor` keeps no snapshot either, but still receives receipts when it finds
  drift. Left as is: it is a manual command that shares the Compose fetch.
- #2132 also claims API revision 23. Whichever merges second resolves `api/spec.go`. If
  a nightly shipped 23 in between, the second one takes 24. For this PR that also means
  the parameter text in `api/openapi.yaml`, both generated clients,
  `kubernetes-operator.mdx` and the revision named above.
