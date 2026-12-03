# MCP go-sdk v1.9.0 review (#1638)

#1636 moved `github.com/modelcontextprotocol/go-sdk` from v1.8.0 to v1.9.0. The
exact-pin test still named v1.8.0, so `dev` went red in
[run 46593490253](https://github.com/Hikyo-Org/Hikyo/actions/runs/46593490253).
`TestOfficialSDKIsPinnedExactly` was the only failing test. The owner chose to
upgrade properly instead of reverting.

## Result

- The pin stays exact, now at v1.9.0. No other dependency changes.
- Hikyo's accepted behaviour and the ADR's policy do not change.
- Two SDK changes would have changed behaviour. Both are fixed here, with tests.

## How it was reviewed

- Source: the [v1.9.0 release notes](https://github.com/modelcontextprotocol/go-sdk/releases/tag/v1.9.0).
- The v1.8.0 to v1.9.0 source diff of the server, streamable HTTP, header, tool,
  JSON, JSON-RPC and protocol code. OAuth, SSE-only and stdio code was not
  reviewed line by line, because Hikyo does not use it.
- A throwaway test sent the same 58 requests through Hikyo's handler under both
  versions. After the fixes one difference remains: the refusal of page size
  9007199254740993 now prints that exact number instead of a rounded one.

## The two fixes

| SDK change | What broke | Fix | Test |
| --- | --- | --- | --- |
| The header check now decodes `Mcp-Name` (#1242) | Hikyo also wrote the decoded name back, so a name that looks encoded was decoded twice. It got `-32020` instead of `-32602 unknown tool`. No tool ran. | Hikyo passes the header on as sent and keeps its own check | `TestEncodedLookingToolNameIsDecodedOnce` |
| Tool arguments keep the client's number spelling (#1239, #1462) | `page_size` `1.0` or `1e1` was refused, although the advertised schema says integer, which includes them | `page_size` accepts every whole-number spelling | `TestPageSizeAcceptsEveryWholeNumberSpelling` |

Both tests fail on v1.9.0 without their fix.

The `Mcp-Name` adapter has two parts. The check is still needed: it refuses a bad
name before admission, with Hikyo's own answer, and is stricter about an
unfinished `=?base64?` wrapper. Only the write-back is gone.

## Other changes checked

| SDK change | Effect on Hikyo | Evidence |
| --- | --- | --- |
| `StreamKeepAlive` comments every 30 s | None. It starts only for SSE replies; Hikyo sets `JSONResponse: true` | Source; `TestCodexLifecycleAndTools` checks for JSON |
| Errors without a code become `-32603` | None seen. Tool errors stay tool results, and refusals carry codes | `TestToolErrorsAreSafeAndExecutionIsBounded`, comparison |
| Requests before `initialize` get `-32600` | None. Applies to legacy sessions, which Hikyo refuses first | `TestLegacyFallbacksAreRejectedBeforeSDKDispatch` |
| Ping fails fast on 2026-07-28 | None. Hikyo's clients do not ping; `/mcp/codex` answers ping itself | Source; `TestCodexLifecycleResponseBound` sends ping |
| Legacy requests refused on 2026-only servers | None. Hikyo refuses them before the SDK | `TestLegacyAndUnregisteredMethodsAreExplicitlyRefused` |
| `Mcp-Method` optional on notifications | None. Hikyo still requires it | `TestProtocolMirrorHeadersAreRequiredAndExact` |
| Prompt arguments validated | None. Hikyo has no prompts | Source |
| Exact large request IDs | None. Hikyo restores the original ID | `TestAdapterPreservesOpaqueJSONRPCID` |
| Null tool arguments become `{}` | None seen | Comparison |
| Structured output omitted from error results | None seen | Comparison |
| Clients refuse cross-origin redirects | None. Both Hikyo clients already set their own redirect rule | Source |
| Eight `MCPGODEBUG` flags added, seven removed | None. Hikyo uses no such flag | Repository search |

## Not run

Deployed and named-client acceptance (Go SDK, Inspector and Codex over public
HTTPS) was not run for v1.9.0. The owner-approved 1.0 matrix names Go v1.8.0 and
is left as recorded. Acceptance at v1.9.0, and any change to that matrix, still
needs the owner.
