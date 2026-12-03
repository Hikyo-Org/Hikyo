# MCP go-sdk v1.9.0 review (#1638)

#1636 moved `github.com/modelcontextprotocol/go-sdk` from v1.8.0 to v1.9.0. The
exact-pin test still named v1.8.0, so `dev` went red in
[run 46593490253](https://github.com/Hikyo-Org/Hikyo/actions/runs/46593490253).
`TestOfficialSDKIsPinnedExactly` was the only failing test. The owner chose to
upgrade properly instead of reverting.

## Result

- The pin stays exact, now at v1.9.0. No other dependency changes.
- The ADR's policy does not change.
- Three SDK changes would have changed behaviour. They are fixed here, with tests.
- The owner accepted three remaining differences on 3 December 2026.

## How it was reviewed

- Source: the [v1.9.0 release notes](https://github.com/modelcontextprotocol/go-sdk/releases/tag/v1.9.0).
- The v1.8.0 to v1.9.0 source diff of the server, streamable HTTP, header, tool,
  JSON, JSON-RPC and protocol code. OAuth, SSE-only and stdio code was not
  reviewed line by line, because Hikyo does not use it.
- A throwaway test sent the same 58 requests through Hikyo's handler under both
  versions, and an independent review sent 895. No HTTP status changed. The
  differences that remain are listed under "Remaining differences".

## The three fixes

| SDK change | What broke | Fix | Test |
| --- | --- | --- | --- |
| The header check now decodes `Mcp-Name` (#1242) | Hikyo also wrote the decoded name back, so a name that looks encoded was decoded twice. It got `-32020` instead of `-32602 unknown tool`. No tool ran. | Hikyo passes the header on as sent and keeps its own check | `TestEncodedLookingToolNameIsDecodedOnce` |
| Tool arguments keep the client's number spelling (#1239, #1462) | `page_size` `1.0` or `1e1` was refused, although the advertised schema says integer, which includes them | `page_size` accepts every whole-number spelling | `TestPageSizeAcceptsEveryWholeNumberSpelling` |
| An empty `Mcp-Name` is accepted (#1289) | An empty tool name got `-32602` instead of `-32020`. No tool ran. | Hikyo refuses it itself, after the bearer check, for `tools/call` only | `TestEmptyToolNameIsRefusedAfterTheBearerCheck`, `TestEmptyNameRefusalAppliesOnlyToToolCalls` |

Each fix has a test that fails on v1.9.0 without it.
`TestEmptyNameRefusalAppliesOnlyToToolCalls` guards against a refusal that is too
broad.

The `Mcp-Name` adapter has two parts. The check is still needed: it refuses a bad
name before admission, with Hikyo's own answer, and is stricter about an
unfinished `=?base64?` wrapper. Only the write-back is gone.

v1.8.0 refused every empty name too, so this refuses nothing that v1.8.0 accepted.
The refusal text differs.

## Remaining differences

The owner accepted these on 3 December 2026.

- **Error code:** when a tool's output does not match its schema, the JSON-RPC
  error code is now `-32603` (internal error) instead of `0`. HTTP stays 200.
  `TestOutputSchemaMismatchIsAnInternalError` pins the code.
- **Numbers:** large whole numbers in results are exact instead of rounded.
- **Wording:** refusals print numbers differently, for example `1000000` instead
  of `1e+06`.

## Listing fix

`hikyo_list_definitions` failed on both SDK versions when a listed key has a
`json_schema`. It was reproduced through the real service on SQLite and
PostgreSQL, on `/mcp` and `/mcp/codex`. The owner asked for the fix here.

- **Cause:** `json_schema` is stored as raw JSON bytes, so the schema generator
  advertised a list of integers. Valid values are an object or a boolean, so the
  SDK refused the whole list.
- **Fix:** the advertised type is now object or boolean. Validation stays on, and
  the tool returns the same fields as before.
- **Other tools:** `TestToolOutputsMatchTheirPublishedSchemas` fills every field
  of all seven tool outputs and checks them. Only this field was wrong.
- **Regression:** `TestMCPDefinitionsListKeysWithJSONSchema` fails without the fix
  on both engines and both endpoints.

The list still fails for a `json_schema` that holds a number too large for a
64-bit float, such as `1e400`. Hikyo stores such a number, but the SDK's output
check cannot read it. This is the same on v1.8.0. Closing it would mean refusing
the number on save and handling keys already stored, or loosening the output
check, so it is left to the owner.

## Other changes checked

| SDK change | Effect on Hikyo | Evidence |
| --- | --- | --- |
| `StreamKeepAlive` comments every 30 s | None. It starts only for SSE replies; Hikyo sets `JSONResponse: true` | Source; `TestCodexLifecycleAndTools` checks for JSON |
| Errors without a code become `-32603` | Tool errors stay tool results. Output that fails its schema changes code, see above | `TestToolErrorsAreSafeAndExecutionIsBounded`, comparison |
| Requests before `initialize` get `-32600` | None. Applies to legacy sessions, which Hikyo refuses first | `TestInitializeIsRefusedBeforeTheSDK` |
| Ping fails fast on 2026-07-28 | None. Hikyo's clients do not ping; `/mcp/codex` answers ping itself | Source; `TestCodexLifecycleAndTools` |
| Legacy requests refused on 2026-only servers | None. Hikyo refuses them before the SDK | `TestLegacyAndUnregisteredMethodsAreExplicitlyRefused` |
| `Mcp-Method` optional on notifications | None. Hikyo still requires it | `TestNotificationStillRequiresMethodHeader` |
| Prompt arguments validated | None. Hikyo has no prompts | Source |
| Exact large request IDs | None. Hikyo restores the original ID | `TestAdapterPreservesOpaqueJSONRPCID` |
| Null tool arguments become `{}` | None seen | Comparison |
| Structured output omitted from error results | None seen | Comparison |
| Clients refuse cross-origin redirects | None. Both Hikyo clients already set their own redirect rule | Source |
| Eight `MCPGODEBUG` flags added, seven removed | Hikyo sets no flag, so it gets every new default | Repository search |
| Clients get result numbers as `json.Number` | None. Hikyo's clients re-encode results | Source |
| One failed call no longer ends a client session | None. Hikyo's clients stop at the first error | Source |

## Run locally

All passed at `88088e38e`; later commits change documentation only.

- Build of every package; vet of the MCP packages and `internal/isolation`.
- Unit tests of `internal/mcpserver`, `internal/schema`, `internal/boundary`,
  `internal/conformance` and the MCP scripts; MCP and owner tests in
  `internal/app` and `internal/server`.
- Race tests of `internal/mcpserver`.
- Isolation tests matching `MCP|Codex|Preauth|RequestRefusalMCP` on SQLite and
  PostgreSQL. The native Codex and deployment-fixture tests were skipped.
- Lint against `dev`, `check-mcp-conformance.sh` and `verify-docs.sh`.

## Not run

Deployed and named-client acceptance (Go SDK, Inspector and Codex over public
HTTPS) was not run for v1.9.0. The owner-approved 1.0 matrix names Go v1.8.0 and
is left as recorded. Acceptance at v1.9.0, and any change to that matrix, still
needs the owner.
