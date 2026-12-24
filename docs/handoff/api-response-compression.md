# API response compression

## Result

Five metadata reads are sent with gzip to clients that accept it: `listKeys`,
`listKeyGroups`, `listEnvironments`, `getEnvironmentSignals` and
`listRevisions`. Every other `/api/v1` response stays raw.

`compressListed` in `internal/server/compress.go` is the innermost middleware
of the API group. It looks up the contract operation that request validation
already attached in the closed list `gzipOperations`, so an operation that is
not on the list, including a new one, is not compressed. On a listed operation:

- only a 200 with a body of at least 1 KiB is compressed; refusals, small
  bodies, 204, 304 and HEAD stay raw;
- `Vary: Accept-Encoding` is added beside the existing `Cookie, Authorization`
  and `Origin`, and `Cache-Control: no-store` stays;
- a client that sends `identity`, `gzip;q=0` or no `Accept-Encoding` gets the
  same bytes as before. The desktop shell is such a client.

The event stream is not listed. The gzip writer has no `Flush` or `Unwrap`, so
listing a stream by mistake breaks it at once instead of buffering it.

## Measured

Response bodies from a real server on SQLite, one project with 200 keys and 5
environments, 160 `config` and 40 `secret` keys, 20 revisions per environment:

| Response | Before | After | Ratio |
|---|---|---|---|
| `listKeys` | 99,934 B | 6,420 B | 15.6x |
| `getEnvironmentSignals`, per environment | 31,430 B | 4,802 B | 6.5x |
| `listRevisions` | 19,860 B | 4,565 B | 4.4x |
| `listEnvironments` | 1,192 B | 345 B | 3.5x |
| `listValues`, per environment (not compressed) | 47,266 B | 47,266 B | 1.0x |
| Whole matrix load, 5 environments | 494,869 B | 267,372 B | 1.9x |

The fixture had no key groups, so `listKeyGroups` was below the threshold.

CPU per response on an Apple M2 Pro, fastest of three runs on a busy host, on
the bodies above:

| Body | Level 1, pooled (used) | Level 5, pooled |
|---|---|---|
| `listKeys` | 0.44 ms, 6,420 B | 1.24 ms, 5,928 B |
| `getEnvironmentSignals` | 0.25 ms, 4,802 B | 0.29 ms, 4,520 B |
| `listRevisions` | 0.30 ms, 4,565 B | 0.36 ms, 4,407 B |
| `listEnvironments` | 0.04 ms, 345 B | 0.05 ms, 335 B |

Without the pool, a `listKeys` response costs 1.86 ms and allocates 814 kB.

## Why these operations are safe

Compression can leak a secret when one body holds the secret and text an
attacker can influence, and the attacker can watch encrypted lengths (BREACH).
No member of these five responses is a value, credential, session or CSRF
artifact, receipt or token:

- Key names, descriptions, rules, groups and environment names are the
  definitions model, which the
  [secret-scanning ADR](../adr/secret-scanning.md) treats as public. An author
  can acknowledge a finding and still store a credential in a description. That
  credential is then already public to every reader and to a Git export.
- `listEnvironments` leaves out environments the caller may not open, so its
  length depends on the caller. What it holds is environment names and ids.
- `getEnvironmentSignals` reports write-presence only. `pending_version_id` and
  `pending_operation` describe the caller's own draft; the id grants nothing
  without `publish`.
- `listRevisions` is lineage only. The change token is on `getRevision`, which
  is not listed.
- `KeyList` shares the `Key` schema, whose `findings[].acknowledgement` is a
  token. Only the reclassification response sets it; `service.Key`, which
  `listKeys` renders, has no such field.

`TestOnlyReviewedOperationsAreCompressed` drives the middleware for every
operation in the contract. It fails when an operation is compressed without a
review, when a listed response changes shape, and when `service.Key` gains a
field. `TestPlaintextIsNeverCompressed` drives the public router, so it also
fails if another layer starts compressing the whole API.

## `listValues` stays raw: decision for the owner

`listValues` never carries `secret` plaintext, but it does carry `config`
plaintext, and all the conditions for the leak can be met:

- `config` can hold a real credential. The scanner warns about one and does not
  block it.
- Someone who cannot read those values can still write into the same body.
  `edit`, `publish` and `definitions-edit` are granted separately from `read`,
  and key names and the writer's display name are in the rows.
- The victim does not have to be lured. An open matrix refetches by itself
  after a publish.

The attacker also needs to see the victim's traffic lengths, so the risk is
narrow. The audit trail would show the attacker's writes, but not that a value
leaked.

- **A. Keep it raw (recommended).** The matrix load above stays at 267 kB.
- **B. Compress it.** The same load drops to about 66 kB (47,266 B to 6,922 B
  per environment), and accepts the leak above for `config` values.
- **C. Compress it with random padding.** Slows the attack and does not stop
  it, because padding averages out over repeated reads.

## Clients

- The CLI (`internal/cli/client.go`) uses a standard transport, so it asks for
  gzip and decodes it by itself. Its 8 MiB cap reads the decoded body.
- The operator's transport works the same way, but it calls none of the listed
  operations.
- Browsers decode gzip before `fetch` returns the body.

## Rules for later changes

- An `ETag` on a listed operation must be weak, because the gzip and raw bodies
  share it.
- A changed response shape on a listed operation needs a check for secrets
  before `reviewedGzipShapes` is updated.
