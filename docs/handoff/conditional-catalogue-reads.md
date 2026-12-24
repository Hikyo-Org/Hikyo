# Conditional catalogue reads

## Result

An open but idle matrix tab no longer downloads an unchanged key catalogue every
30 seconds. `listEnvironments`, `listKeys` and `listKeyGroups` send a weak `ETag`
and answer `304` without a body when `If-None-Match` names it.

The 30-second poll stays. The advisory stream is per node, so a healthy stream can
miss a write another node served.

## Measured

A real server on SQLite, bytes read from the TCP socket including headers, one
poll of all three listings with 5 environments:

| Keys | First read | Unchanged poll | Per hour before | Per hour after |
| --- | --- | --- | --- | --- |
| 200 | 103,266 B | 1,962 B | 11.8 MiB | 0.22 MiB |
| 1,000 | 503,867 B | 1,962 B | 57.7 MiB | 0.22 MiB |

The server still runs the full read on each poll, so this saves transfer, not
database work.

## Decisions

- **The validator is a digest of the encoded body.** `schema_revision` moves only on
  semantic declaration changes and would miss a description edit.
- **Only these three listings.** `catalogueResponse` in
  `internal/server/conditional.go` must not serve a body that carries values: a
  digest of values is a comparison oracle.
- **Authorization runs first, on every poll.** A revoked reader gets the uniform
  refusal, never a `304`.
- **The `ETag` on the `200` is described in prose, not declared.** `CheckFreeze`
  refuses `response-header-added`, and growing that allowlist is an owner decision.
  The `If-None-Match` parameter and the `304` are declared, which the freeze permits.
- **The API revision stays 22.** The client learns of support from the `ETag`, so no
  operation needs a higher minimum.
- **The web app holds the body itself** (`web/src/api/revalidatingFetch.ts`), because
  every API response is `no-store`. A held body belongs to its query cache entry and
  ends with it. A refusal drops it; a 429 or 5xx keeps it.
- **Mixed versions.** A remote that never supported this shows no readable `ETag`, so
  it is not sent the header. One that was rolled back fails the preflight, and the
  client asks again without the header.

## Bug found on the way

`hardenedWorkspaceFetch` copies each remote response. Browsers give a real `204` or
`304` an empty body rather than `null`, and the copy threw. Every remote `304` was
followed by a full download, because the retry for a rolled-back remote hid the
error. The same line made any `204` from a remote, such as a key deletion, report a
failure after it had succeeded. Both are fixed at that line.

## Repeated parameters

A parameter sent twice passes contract validation and fails in the generated
router, which answered plain text. `If-None-Match` is the first header parameter, so
this is now easier to reach. `writeBindingError` gives that refusal the contract's
error shape and names the parameter. On the SCIM wire it answers in the RFC 7644
shape, behind authentication.

## Evidence

- `TestCatalogueRevalidation` (SQLite and PostgreSQL): matching tag, an edit to each
  listing including a description-only edit, and revoked access.
- `web/src/api/revalidatingFetch.test.ts`: reuse, change, refusal, server failure,
  retired client, remote without support, rolled-back remote.
- `matrix.spec.ts` and `workspace.spec.ts`: `304` in Chromium, same-origin and
  cross-origin, with no full download after it.
- `workspaceClient.test.ts`: a remote `204` and `304` with an empty body.
- `TestProxyPassesConditionalReads`: the desktop proxy.
- `TestRepeatedParameterRefusal`: the refusal of a parameter sent twice.
- By hand, script receives the `304` in Chromium, WebKit and a WKWebView custom
  scheme. Firefox was not verified: it did not start on the test host.

## Remaining

- Owner decision, optional: allow `response-header-added` in `api/freeze.go`, then
  declare the `ETag` on the three `200` responses.
