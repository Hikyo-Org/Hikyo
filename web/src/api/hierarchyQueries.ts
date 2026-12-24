import { getProjectRetentionOp, listEnvironmentsOp } from '@hikyo/operations';
import type { Client } from '@hikyo/runtime-core';

import { metadataQueryOptions } from './metadataQuery.ts';
import { parsed } from './client.ts';
import { environmentsKey, projectRetentionKey, type MatrixRef } from './keys.ts';
import { revalidatingFetch } from './revalidatingFetch.ts';

/** Shared resource boundaries; callers choose their transport and read gate. */
export function environmentListQueryOptions(ref: MatrixRef, client?: Client) {
  return metadataQueryOptions(environmentsKey(ref),
    (signal, queries) => parsed(listEnvironmentsOp, {
      path: { org: ref.org, project: ref.project }, client, signal,
      fetch: revalidatingFetch(queries, environmentsKey(ref), client),
    }),
    ref.org !== '' && ref.project !== '');
}

export function projectRetentionQueryOptions(ref: MatrixRef, client?: Client) {
  return {
    queryKey: projectRetentionKey(ref),
    queryFn: () => parsed(getProjectRetentionOp, { path: { org: ref.org, project: ref.project }, client }),
    enabled: ref.org !== '' && ref.project !== '',
  };
}
