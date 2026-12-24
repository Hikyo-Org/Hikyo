import { createClient, createConfig, type Client } from "@hikyo/runtime-core";
import { boundedWorkspaceEvents } from './workspaceEvents.ts';

import {
  dropWorkspaceSession,
  HANDOFF_REQUEST_TIMEOUT_MS,
  readBoundedWorkspaceBody,
  workspaceSession,
  WORKSPACE_DATA_RESPONSE_MAX_BYTES,
  WorkspaceError,
  type WorkspaceSessionReference,
} from "./workspace.ts";

async function hardenedWorkspaceFetch(
  input: RequestInfo | URL,
  init?: RequestInit,
): Promise<Response> {
  const original = new Request(input, init);
  const events =
    original.method === "GET" &&
    new URL(original.url).pathname.endsWith("/events");

  const deadline = new AbortController();
  const timer = setTimeout(
    () => deadline.abort(new WorkspaceError("The remote request timed out.")),
    HANDOFF_REQUEST_TIMEOUT_MS,
  );
  const signal = AbortSignal.any([original.signal, deadline.signal]);
  try {
    const response = await globalThis.fetch(new Request(original, { signal }));
    // Deadline bounds the handshake, not a healthy stream's lifetime. Each
    // complete or incomplete frame is capped before the generated SSE parser.
    if (events && response.ok) return boundedWorkspaceEvents(response, signal);
    const body = await readBoundedWorkspaceBody(
      response,
      signal,
      WORKSPACE_DATA_RESPONSE_MAX_BYTES,
    );
    const headers = new Headers(response.headers);
    // Fetch exposes decoded bytes. Reusing the remote's encoding or declared
    // length on the locally buffered response would describe a different body.
    headers.delete("Content-Encoding");
    headers.set("Content-Length", String(body.byteLength));
    // Browsers give a 204 or 304 an empty body, not null, and refuse to copy it.
    return new Response(body.byteLength === 0 ? null : body, {
      status: response.status,
      statusText: response.statusText,
      headers,
    });
  } finally {
    clearTimeout(timer);
  }
}

/**
 * The workspace tier's DATA transport (#71, multi-instance ADR § What the
 * workspace is, and is not).
 *
 * The shell renders a remote's data with its OWN components against the
 * remote's ordinary `/api/v1`, the same generated SDK the shell uses on
 * itself, pointed at another origin. That redirection is this file: a second
 * hey-api client, one per remote origin, that the api-wrapper hooks pass as
 * `options.client` so the exact same `listValues`/`setValue`/`revealValue`
 * call talks to the remote instead of home.
 *
 * It shares NOTHING with the same-origin singleton in `client.ts`, and the
 * differences are load-bearing, not stylistic:
 *
 *   - `credentials: 'omit'`, the workspace bearer rides an `Authorization`
 *     header precisely so cookies never cross the origin. Omit is what keeps
 *     the remote's CORS out of credentials mode and its CSRF posture untouched.
 *   - NO synchronizer-token interceptor, that token is a cookie-session
 *     defence and there is no cookie here; echoing this instance's CSRF token
 *     to a foreign server would leak it for nothing.
 *   - the bearer is read from the LIVE store at request time, never captured at
 *     client creation, a reconnect (or a step-up, which rotates the bearer in
 *     place) must be picked up by the very next call, not stranded behind a
 *     value frozen when the client was built.
 */

/**
 * createWorkspaceClient builds the origin-scoped transport for one remote.
 *
 * `origin` is a bare `https://host[:port]`, the same canonical origin the
 * bearer is stored under. Every call this client makes appends the contract's
 * own path to it; the origin itself is never taken from anything a foreign
 * server said.
 */
export function createWorkspaceClient(origin: string): Client {
  const client = createClient(
    createConfig({
      baseUrl: origin,
      // See the file comment: this is the whole reason the workspace tier can
      // exist without a server-side proxy and without touching CSRF.
      credentials: "omit",
      fetch: hardenedWorkspaceFetch,
    }),
  );

  // Which aggregate epoch each in-flight request was sent under. Bearer text is
  // not an identity: only the captured aggregate may consume its 401 verdict.
  const sentUnder = new WeakMap<Request, WorkspaceSessionReference>();

  client.interceptors.request.use((request) => {
    const session = workspaceSession(origin);
    if (session === undefined) {
      // FAIL CLOSED. No bearer means no workspace: rather than let a call go
      // out unauthenticated (or, worse, pick up an ambient credential), refuse
      // it here. The provider renders the reconnect state whenever the bearer
      // is gone, so in practice a live view never reaches this, but a race
      // between a drop and an in-flight render must not leak an anonymous
      // request to a foreign origin.
      throw new WorkspaceError(
        "This workspace is no longer connected. Reconnect to the remote to continue.",
      );
    }
    request.headers.set("Authorization", `Bearer ${session.bearer.value}`);
    sentUnder.set(request, session);
    return request;
  });

  client.interceptors.response.use((response, request) => {
    // ONLY a 401 kills the session. A 401 is what every death of the workspace
    // session answers, a revoked or expired bearer, and the origin-binding
    // mismatch the chokepoint enforces (session.go returns ErrUnauthenticated,
    // never a 403). A 403 is the opposite: an AUTHENTICATED human who lacks the
    // capability for THIS operation, no `publish` on this project, say. That is
    // an ordinary authorization denial the surface must render as such; dropping
    // the whole workspace on it would replace a real "you can't publish here"
    // with a spurious reconnect and disconnect every other surface too. (A
    // de-allowlist is not a 403 either: it strips the CORS headers, so the
    // browser blocks the response and the liveness probe catches it.)
    if (response.status === 401) {
      const session = sentUnder.get(request);
      if (session !== undefined) {
        // The remote has stopped honouring this bearer. Drop it now, the
        // kill switch bites at the next request the ADR promises, and this is
        // that request, so the shell shows "reconnect" without waiting for
        // the liveness poll to notice.
        dropWorkspaceSession(session);
      }
    }
    return response;
  });

  return client;
}
