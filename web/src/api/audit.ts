import { queryEnvAuditOp, queryInstanceAuditOp, queryOrgAuditOp, queryProjectAuditOp } from '@hikyo/operations';
import { zAuditPage } from '@hikyo/zod';
import { useInfiniteQuery, type UseInfiniteQueryResult, type InfiniteData } from '@tanstack/react-query';
import type { z } from 'zod';

import { parsed } from './client.ts';
import { captureSessionEpoch, checkSessionRefusal, reconcileSessionResponse, sessionEpochSignal } from './sessionEpoch.ts';
import { consumeAuditExport } from '../../../clients/ts/src/auditExport.ts';

/** Browser downloads are deliberately capped. CLI/collector staging streams to disk. */
export const AUDIT_DOWNLOAD_MAX_BYTES = 64 * 1024 * 1024;

/**
 * Resolve a plain-event JSONL Blob only after negotiated success and clean EOF.
 * Rejection means no verified download; callers must surface it and never save
 * a partial Blob. A native download link cannot validate terminal completion.
 */
export async function downloadAuditExport(url: string, signal?: AbortSignal): Promise<Blob> {
  const target = new URL(url, window.location.origin);
  if (target.origin !== window.location.origin) throw new Error('Audit export must use this server.');
  target.searchParams.set('receipt', 'v1');
  const epoch = captureSessionEpoch();
  const ownerSignal = sessionEpochSignal(epoch);
  const requestSignal = signal === undefined ? ownerSignal : AbortSignal.any([signal, ownerSignal]);
  requestSignal.throwIfAborted();
  const response = await fetch(target, { signal: requestSignal, credentials: 'same-origin', redirect: 'error', cache: 'no-store' });
  try {
    await reconcileSessionResponse(epoch);
    if (response.status === 401) checkSessionRefusal();
    const blob = await verifiedAuditExportBlob(response);
    await reconcileSessionResponse(epoch);
    requestSignal.throwIfAborted();
    return blob;
  } catch (error) {
    await response.body?.cancel().catch(() => undefined);
    throw error;
  }
}

/** Response seam for generated-client consumers and transport regression tests. */
export async function verifiedAuditExportBlob(response: Response): Promise<Blob> {
  const parts: Uint8Array<ArrayBuffer>[] = [];
  let bytes = 0;
  await consumeAuditExport(response, (line) => {
    bytes += line.byteLength;
    if (bytes > AUDIT_DOWNLOAD_MAX_BYTES) {
      throw new Error('Audit export exceeds the 64 MiB browser limit. Use the CLI with a restricted staging file.');
    }
    parts.push(line);
  });
  return new Blob(parts, { type: 'application/x-ndjson' });
}

export type AuditPage = z.infer<typeof zAuditPage>;
export type AuditEvent = AuditPage['items'][number];

/**
 * AuditScope names the trail being read. The instance and tenant trails are
 * separate; project and environment trails are the server's tenant slices,
 * each behind its own `audit-read` proof at that scope, so a project-level
 * holder reads the project trail without an org-level grant. Environment is
 * only meaningful under a project.
 */
export type AuditScope = {
  readonly instance?: false;
  readonly org: string;
  readonly project?: string;
  readonly environment?: string;
} | {
  readonly instance: true;
  readonly org?: never;
  readonly project?: never;
  readonly environment?: never;
};

/**
 * exportPath is the scope's export route, spelled as one literal per route so
 * the parity registry's path evidence (api/parity.yaml `reach: path`) can see
 * each of the four operations reached from this module.
 */
function exportPath(scope: AuditScope): string {
  if (scope.instance === true) return '/api/v1/instance/audit/export';
  const org = encodeURIComponent(scope.org);
  if (scope.project === undefined || scope.project === '') {
    return `/api/v1/orgs/${org}/audit/export`;
  }
  const project = encodeURIComponent(scope.project);
  if (scope.environment === undefined || scope.environment === '') {
    return `/api/v1/orgs/${org}/projects/${project}/audit/export`;
  }
  const environment = encodeURIComponent(scope.environment);
  return `/api/v1/orgs/${org}/projects/${project}/environments/${environment}/audit/export`;
}

/** Keep the server's scope-qualified filename when saving a verified Blob. */
export function auditExportFilename(scope: AuditScope): string {
  const parts = scope.instance === true ? ['instance'] : [scope.org, scope.project ?? '', scope.environment ?? ''].filter((part) => part !== '');
  return `hikyo-audit-${parts.join('-')}.jsonl`;
}

/**
 * The audit outcomes, in the closed order the contract's enum declares them.
 * Kept here so the filter control renders the same set the server validates.
 */
export const AUDIT_OUTCOMES = [
  'intent',
  'success',
  'denied',
  'failure',
  'unknown',
  'disconnected',
] as const;

/**
 * AuditFilter is the browser's view of the query parameters. Every field is
 * optional; an empty string (or empty `outcomes`) means "no filter" and is
 * dropped before the request so it never reaches the URL. `from`/`to` are
 * datetime-local strings. `actor` is an exact principal id; `actorName` is a
 * `*`-wildcard glob over the acting principal's display name (the server
 * resolves the name). `operation`, `objectType`, and `objectId` accept `*`
 * wildcards. `outcomes` is a set: any listed outcome matches.
 */
export type AuditFilter = {
  readonly from: string;
  readonly to: string;
  readonly actor: string;
  readonly actorName: string;
  readonly operation: string;
  readonly outcomes: readonly string[];
  /** One configuration key, by id or name: its own events and the deliveries of it. */
  readonly key: string;
  /** Page order for the on-screen trail only; an export is always in trail order. */
  readonly newestFirst: boolean;
  readonly objectType: string;
  readonly objectId: string;
  readonly correlationId: string;
};

export const emptyAuditFilter: AuditFilter = {
  from: '',
  to: '',
  actor: '',
  actorName: '',
  operation: '',
  outcomes: [],
  key: '',
  newestFirst: false,
  objectType: '',
  objectId: '',
  correlationId: '',
};

/** Target matching rows per page; the server also bounds its scan budget. */
const AUDIT_PAGE_LIMIT = 100;

/**
 * auditQuery renders the filter as the operation's query object, dropping every
 * empty field so unset filters never appear in the URL. A datetime-local value
 * carries no zone; interpret it in the browser's local zone, then send UTC.
 */
function auditQuery(filter: AuditFilter): Record<string, string | string[]> {
  const query: Record<string, string | string[]> = {};
  if (filter.from !== '') {
    query['from'] = localDatetimeToUtc(filter.from);
  }
  if (filter.to !== '') {
    query['to'] = localDatetimeToUtc(filter.to);
  }
  if (filter.actor !== '') {
    query['actor'] = filter.actor;
  }
  if (filter.actorName !== '') {
    query['actor_name'] = filter.actorName;
  }
  if (filter.operation !== '') {
    query['operation'] = filter.operation;
  }
  // The set filter goes on the repeatable `outcomes` param; the server unions
  // it with the singular `outcome` (unused here). One selection still uses the
  // list — the server treats a one-element set the same.
  if (filter.outcomes.length > 0) {
    query['outcomes'] = [...filter.outcomes];
  }
  if (filter.objectType !== '') {
    query['object_type'] = filter.objectType;
  }
  if (filter.objectId !== '') {
    query['object_id'] = filter.objectId;
  }
  if (filter.correlationId !== '') {
    query['correlation_id'] = filter.correlationId;
  }
  if (filter.key !== '') {
    query['key'] = filter.key;
  }
  return query;
}

/**
 * A `datetime-local` value read in the browser's own zone and converted to UTC.
 * The events render in that same local zone (see Audit.tsx), so the boundary the
 * operator picks is the boundary the server compares against, not one shifted by
 * their offset.
 */
function localDatetimeToUtc(local: string): string {
  return new Date(local).toISOString();
}

/** The trail cursor: the resume position and the pinned session ceiling. */
type AuditCursor = { readonly after: bigint; readonly ceiling: bigint };

/**
 * safeSeq narrows an int64 seq to a JS number for a request parameter, refusing
 * a value past 2^53 rather than silently rounding it. Seq is a monotonic row
 * counter, so this is unreachable in practice; the guard is what makes it
 * unreachable in principle instead of a silent skip. The response side keeps
 * full int64 precision (zod bigint).
 */
function safeSeq(seq: bigint): number {
  if (seq > BigInt(Number.MAX_SAFE_INTEGER)) {
    throw new Error(`audit seq ${seq} exceeds the safe integer range`);
  }
  return Number(seq);
}

const auditPageKey = (scope: AuditScope, filter: AuditFilter) =>
  ['audit', scope, filter] as const;

/** queryScoped calls the one operation the scope addresses; all share a response contract. */
function queryScoped(scope: AuditScope, query: Record<string, string | number | string[]>): Promise<AuditPage> {
  if (scope.instance === true) return parsed(queryInstanceAuditOp, { query });
  if (scope.project === undefined || scope.project === '') {
    return parsed(queryOrgAuditOp, { path: { org: scope.org }, query });
  }
  if (scope.environment === undefined || scope.environment === '') {
    return parsed(queryProjectAuditOp, { path: { org: scope.org, project: scope.project }, query });
  }
  return parsed(queryEnvAuditOp, {
    path: { org: scope.org, project: scope.project, environment: scope.environment },
    query,
  });
}

/**
 * useAuditTrail pages the org trail. The server FILLS each page: it scans as
 * many stored rows as it must (up to a per-request budget) to return a full
 * limit of filtered matches, so a selective filter no longer yields near-empty
 * pages. `getNextPageParam` follows `next_after_seq` and stops when the server
 * reports the scan reached the trail's end. A page can still come back short of
 * the limit — the filter is very sparse and the server hit its scan budget
 * before filling it — so "load more" resumes from the returned cursor; each
 * page still writes its own audit.query event.
 */
export function useAuditTrail(
  scope: AuditScope,
  filter: AuditFilter,
): UseInfiniteQueryResult<InfiniteData<AuditPage>, unknown> {
  return useInfiniteQuery({
    queryKey: auditPageKey(scope, filter),
    // The cursor is the trail's int64 seq (bigint end to end). The first page
    // carries no ceiling; the server pins one and returns it as upper_seq, which
    // every later page echoes as to_seq so paging is stable across concurrent
    // writes. Request params are plain numbers in the generated client, so the
    // cursor is narrowed, guarded, only at the call.
    initialPageParam: { after: 0n, ceiling: 0n } as AuditCursor,
    queryFn: ({ pageParam }) =>
      queryScoped(scope, {
        ...auditQuery(filter),
        ...(filter.newestFirst ? { order: 'newest' } : {}),
        after_seq: safeSeq(pageParam.after),
        limit: AUDIT_PAGE_LIMIT,
        ...(pageParam.ceiling === 0n ? {} : { to_seq: safeSeq(pageParam.ceiling) }),
      }),
    getNextPageParam: (last): AuditCursor | undefined =>
      last.exhausted ? undefined : { after: last.next_after_seq, ceiling: last.upper_seq },
  });
}

/**
 * auditExportUrl addresses the whole filtered slice, omitting query cursors.
 * downloadAuditExport negotiates and verifies completion before the UI saves
 * the event Blob. The same-origin request uses the session cookie; no token
 * rides the URL.
 */
export function auditExportUrl(scope: AuditScope, filter: AuditFilter): string {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(auditQuery(filter))) {
    // A repeatable param (outcomes) appends one entry per value; the server's
    // form-style parser reads them as the same set the query call sends.
    if (Array.isArray(value)) {
      for (const one of value) params.append(key, one);
    } else {
      params.append(key, value);
    }
  }
  const query = params.toString();
  const base = exportPath(scope);
  return query === '' ? base : `${base}?${query}`;
}
