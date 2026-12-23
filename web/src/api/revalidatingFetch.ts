import { client as home } from '@hikyo/runtime';
import type { Client } from '@hikyo/runtime-core';
import type { Query, QueryClient, QueryKey } from '@tanstack/react-query';

/**
 * The last body each polled query received, with the ETag that names it. Keyed
 * by cache entry, so a held body dies with its session or workspace when
 * `retireQueryClient` clears the cache.
 */
const heldBodies = new WeakMap<Query, { readonly etag: string; readonly body: string }>();

/**
 * revalidatingFetch lets a polled read skip a body the server says is
 * unchanged. A 304 is answered with the held body as a 200, so `parsed` still
 * validates one shape. The server authorizes every request before it answers
 * 304, and a refusal drops the held body.
 *
 * The browser cache cannot do this: every API response is `no-store`.
 *
 * A remote that never supported this shows no readable ETag, so it is not sent
 * an `If-None-Match` its CORS policy would refuse.
 */
export function revalidatingFetch(
  queries: QueryClient, queryKey: QueryKey, client: Client = home,
): typeof globalThis.fetch {
  const send = client.getConfig().fetch ?? globalThis.fetch;
  const query = queries.getQueryCache().find({ queryKey });
  if (query === undefined) return send;
  return async (input, init) => {
    const held = heldBodies.get(query);
    const request = new Request(input, init);
    if (held !== undefined) request.headers.set('If-None-Match', held.etag);
    let response: Response;
    try {
      response = await send(request);
    } catch (error) {
      // A remote rolled back to an older release fails the preflight, which
      // fetch reports as a TypeError. Ask again without the header.
      if (client === home || held === undefined || !(error instanceof TypeError)) throw error;
      response = await send(input, init);
    }
    if (held !== undefined && response.status === 304) {
      return new Response(held.body, { headers: { 'Content-Type': 'application/json' } });
    }
    const etag = response.headers.get('ETag');
    if (response.ok && etag !== null) {
      heldBodies.set(query, { etag, body: await response.clone().text() });
    } else if (response.status < 500 && response.status !== 429) {
      heldBodies.delete(query); // a throttled or failing server says nothing about the body
    }
    return response;
  };
}
