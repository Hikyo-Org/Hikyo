import { QueryClient } from '@tanstack/react-query';

import { isThrottled } from '../api/client.ts';
import { retireSensitiveOperations } from '../api/sensitiveMutation.ts';

const MAX_THROTTLED_RETRIES = 2;
const THROTTLED_RETRY_MS = 5_000;

/**
 * makeQueryClient builds the app's TanStack client with ONE set of defaults.
 *
 * There is more than one client in this app: AuthProvider owns and resets the
 * local root client, destroying all of its entries at each browser-session
 * epoch, and each open workspace gets another (#71). Both boundaries are
 * structural: cache contents die with their owning session, so same-named data
 * from different sessions or instances cannot collide merely because a query
 * key was reused. Their defaults live here once.
 *
 * The choices are the architecture's, not taste:
 *
 *   - `staleTime` is short because authorization is evaluated per request at
 *     the server's chokepoint and never cached there. A long client cache
 *     would not be an authorization cache, the server still decides, but it
 *     would show a revoked reader stale data, so the window stays small.
 *   - `retry` only a 429, because a refused request is an answer, not a blip: a
 *     403 retried three times is three denials in the audit trail for one act.
 *     A throttled read was never decided, and most queries have no poll to
 *     recover it, so it waits as told and tries again.
 *   - `refetchOnWindowFocus: false` because a focus event is not new
 *     information; the poller and explicit invalidations own freshness.
 *   - mutations run while offline: the default pauses them silently and runs
 *     them later, against whatever is showing when the network returns.
 */
export function makeQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        staleTime: 5_000,
        refetchOnWindowFocus: false,
        retry: (failures, error) => failures < MAX_THROTTLED_RETRIES && isThrottled(error),
        retryDelay: (_failures, error) => (isThrottled(error) ? error.retryAfterMs : undefined) ?? THROTTLED_RETRY_MS,
      },
      mutations: { networkMode: 'always' },
    },
  });
}

/**
 * retireQueryClient ends a client's life the one way every owner ends it: in-
 * flight sensitive deliveries are revoked first, so nothing settles into a
 * component after this line; outgoing queries are cancelled next, so their
 * answers are dropped rather than written; the cache is cleared last, so no
 * entry outlives its owning session or workspace.
 */
export function retireQueryClient(queries: QueryClient): void {
  retireSensitiveOperations(queries);
  void queries.cancelQueries();
  queries.clear();
}
