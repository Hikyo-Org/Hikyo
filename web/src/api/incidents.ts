import {
  attestIncidentItemOp,
  closeIncidentOp,
  getIncidentOp,
  listIncidentItemsOp,
  listOpenIncidentsOp,
  openIncidentOp,
  releaseIncidentPrincipalOp,
  resumeIncidentOp,
} from '@hikyo/operations';
import { zIncident, zIncidentItem, zIncidentItemList, zIncidentResumeResult } from '@hikyo/zod';
import { useMutation, useQuery, useQueryClient, type QueryClient, type UseQueryResult } from '@tanstack/react-query';
import type { z } from 'zod';

import { ApiError, ok, parsed } from './client.ts';
import { useSensitiveMutation } from './sensitiveMutation.ts';
import { commonRefusalText, statusText } from './statusText.ts';

/**
 * The incident containment ledger (#1039). Everything shown is the server's own
 * answer: the item's outcome and reason from the ledger, and a rotation item's
 * state read live by the server when the page is built. Nothing here decides
 * authority or infers a state the server did not name.
 */

export type Incident = z.infer<typeof zIncident>;
export type IncidentItem = z.infer<typeof zIncidentItem>;
export type IncidentItemList = z.infer<typeof zIncidentItemList>;
export type IncidentResumeResult = z.infer<typeof zIncidentResumeResult>;

/** What an incident can be opened on, in the order the form offers them. */
export const INCIDENT_SCOPES = ['account', 'org', 'project', 'adapter'] as const;
export type IncidentScope = (typeof INCIDENT_SCOPES)[number];

export type IncidentOpenDraft = {
  readonly scope: IncidentScope;
  readonly principal: string;
  readonly org: string;
  readonly project: string;
  readonly adapter: string;
};

const incidentKey = (id: string) => ['incident', id] as const;
const itemsKey = (id: string) => ['incident-items', id] as const;
const ITEM_PAGE = 500;
/** A ledger past this many pages is not listed in full here; the CLI pages it without a cap per screen. */
const ITEM_PAGE_CAP = 40;

/** Thrown when the item listing would need more than the page cap: a half list is never shown as the whole. */
export class IncidentListTooLong extends Error {
  constructor(readonly incident: string) {
    super(`The incident has more than ${ITEM_PAGE_CAP * ITEM_PAGE} items.`);
  }
}

/** Thrown when the open incidents exceed the page cap: a half list is never shown as the whole. */
export class OpenIncidentsTooLong extends Error {
  constructor(org: string | undefined) {
    const list = `GET /api/v1/incidents${org === undefined ? '' : `?org=${encodeURIComponent(org)}`}`;
    super(`There are more than ${ITEM_PAGE_CAP * ITEM_PAGE} open incidents. Close some, or page through ${list} with its after parameter.`);
  }
}

/** The incident with its outcome counts; a disabled query stays idle until an id is named. */
export function useIncident(id: string): UseQueryResult<Incident> {
  return useQuery({
    queryKey: incidentKey(id),
    queryFn: () => parsed(getIncidentOp, { path: { incident: id } }),
    enabled: id !== '',
  });
}

const openKey = (org: string) => ['open-incidents', org] as const;

/** Refreshes the open lists, leaving a refused one alone: asking again records another denial. */
function refreshOpen(queries: QueryClient) {
  return queries.invalidateQueries({ queryKey: ['open-incidents'], predicate: (query) => query.state.data !== null });
}

/**
 * One organisation's open incidents, or with no organisation those of the
 * instance. A list the caller may not read is answered not found, which shows as
 * nothing to list. The server records that refusal, so the instance list is read
 * only when asked for.
 */
export function useOpenIncidents(org: string | undefined, enabled = true) {
  return useQuery({
    queryKey: openKey(org ?? ''),
    enabled,
    // null: the caller may not read this list. Asking again records another
    // denial, so only a reload does.
    refetchOnMount: (query) => query.state.data !== null,
    refetchOnReconnect: (query) => query.state.data !== null,
    queryFn: async (): Promise<readonly Incident[] | null> => {
      const all: Incident[] = [];
      let after: string | undefined;
      try {
        for (let n = 0; n <= ITEM_PAGE_CAP; n++) {
          // One read past the cap, as listIncidentItems does.
          const query = { limit: n === ITEM_PAGE_CAP ? 1 : ITEM_PAGE, ...(org === undefined ? {} : { org }), ...(after === undefined ? {} : { after }) };
          const page = await parsed(listOpenIncidentsOp, { query });
          if (n === ITEM_PAGE_CAP && page.items.length > 0) throw new OpenIncidentsTooLong(org);
          all.push(...page.items);
          if (page.next_after === undefined || page.items.length === 0) break;
          after = page.next_after;
        }
      } catch (error) {
        if (error instanceof ApiError && error.status === 404) return null;
        throw error;
      }
      return all;
    },
  });
}

/** Every item of the incident, read page by page so the table never silently truncates. */
export function useIncidentItems(id: string): UseQueryResult<readonly IncidentItem[]> {
  return useQuery({
    queryKey: itemsKey(id),
    queryFn: () => listIncidentItems(id),
    enabled: id !== '',
  });
}

/**
 * Every item, up to the cap. A full page carries next_after even when it is the last, so
 * one item is read past the cap: only an item there makes the ledger too long to list.
 */
export async function listIncidentItems(id: string): Promise<readonly IncidentItem[]> {
  const all: IncidentItem[] = [];
  let after: string | undefined;
  for (let n = 0; n <= ITEM_PAGE_CAP; n++) {
    const limit = n === ITEM_PAGE_CAP ? 1 : ITEM_PAGE;
    const page = await parsed(listIncidentItemsOp, {
      path: { incident: id },
      query: after === undefined ? { limit } : { limit, after },
    });
    if (n === ITEM_PAGE_CAP) {
      if (page.items.length === 0) return all;
      break;
    }
    all.push(...page.items);
    if (page.next_after === undefined || page.items.length === 0) return all;
    after = page.next_after;
  }
  throw new IncidentListTooLong(id);
}

function openBody(draft: IncidentOpenDraft) {
  switch (draft.scope) {
    case 'account':
      return { scope_kind: 'account', principal: draft.principal };
    case 'org':
      return { scope_kind: 'org', org: draft.org };
    case 'project':
      return { scope_kind: 'project', org: draft.org, project: draft.project };
    case 'adapter':
      return { scope_kind: 'adapter', org: draft.org, project: draft.project, adapter: draft.adapter };
  }
}

/** Opening a scope that already has an open incident adds its missing items to that incident, so its views are refreshed. */
export function useOpenIncident() {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: (draft: IncidentOpenDraft) => parsed(openIncidentOp, { body: openBody(draft) }),
    onSuccess: (incident) =>
      Promise.all([
        queries.invalidateQueries({ queryKey: incidentKey(incident.id) }),
        queries.invalidateQueries({ queryKey: itemsKey(incident.id) }),
        refreshOpen(queries),
      ]),
  });
}

/**
 * The resume request for the open items the operator was shown: the proof and
 * the digest of exactly those items (lowercase hex SHA-256 of their ids sorted
 * bytewise and joined by a newline), so the server refuses a set that changed.
 */
export async function resumeBody(proof: string, shown: readonly IncidentItem[]): Promise<{ proof: string; items_digest: string }> {
  const ids = shown.map((item) => item.id).sort().join('\n');
  const hash = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(ids));
  return { proof, items_digest: Array.from(new Uint8Array(hash), (b) => b.toString(16).padStart(2, '0')).join('') };
}

/** Resume, release, attest and close each refresh the incident and its items. */
export function useIncidentActions(id: string) {
  const queries = useQueryClient();
  const refresh = () =>
    Promise.all([
      queries.invalidateQueries({ queryKey: incidentKey(id) }),
      queries.invalidateQueries({ queryKey: itemsKey(id) }),
      refreshOpen(queries),
    ]);
  return {
    // The proof is the operator's TOTP code or password: it is held as sensitive
    // state, sent once, and never kept as mutation data.
    resume: useSensitiveMutation({
      mutationFn: async ({ proof, items }: { proof: string; items: readonly IncidentItem[] }) =>
        parsed(resumeIncidentOp, { path: { incident: id }, body: await resumeBody(proof, items) }),
      onSettled: async () => { await refresh(); },
    }),
    // Release spends its own proof, like resume: the same sensitive handling.
    release: useSensitiveMutation({
      mutationFn: ({ proof, principal }: { proof: string; principal: string }) =>
        ok(releaseIncidentPrincipalOp, { path: { incident: id }, body: { principal, proof } }),
      onSettled: async () => { await refresh(); },
    }),
    attest: useMutation({
      mutationFn: (item: string) => ok(attestIncidentItemOp, { path: { incident: id, item } }),
      onSettled: refresh,
    }),
    close: useMutation({
      mutationFn: (withResiduals: boolean) =>
        parsed(closeIncidentOp, { path: { incident: id }, body: { with_residuals: withResiduals } }),
      onSettled: refresh,
    }),
  };
}

/** The detail a resume refused for lack of any proof credential carries (bad_request, 400). */
const noProofCredentialDetail = 'no_proof_credential';

/** What a 409 means for each act, when the server names no detail. */
const CONFLICT_TEXT: Readonly<Record<'resume' | 'release' | 'close', string>> = {
  resume: 'The incident changed or is closed. Reload and try again.',
  release:
    'This account cannot be released yet. A password account needs a password established while this incident holds it, every linked identity needs an attested item, and no other open incident may still hold it. Reload and check the items.',
  close:
    'The incident cannot be closed yet: it still holds a contained account (release it first, or let another open incident that also recorded it take it over), or its items changed. Reload and try again.',
};

/** The refusal wording; a 404 is deliberately the same for an unknown and a forbidden incident. */
export function incidentFailureText(error: unknown, action: 'resume' | 'release' | 'close' = 'resume'): string {
  if (error instanceof OpenIncidentsTooLong) return error.message;
  if (error instanceof IncidentListTooLong) {
    return `${error.message} List them with the hikyo CLI: hikyo incident items ${error.incident} --open.`;
  }
  // The identity-provider ceremony words its own refusals.
  if (error instanceof Error && error.name === 'OIDCCeremonyError') {
    return `${error.message} Another responder with a password or an authenticator can also resume this incident.`;
  }
  return statusText(
    error,
    {
      // The server names an account with neither by its detail: no code or password would help.
      // Where a fresh OIDC sign-in can stand in for resume, the dialog offers that itself.
      400: (e) =>
        e.code === 'bad_request' && e.detail === noProofCredentialDetail
          ? `Your account has no password or authenticator to confirm this. Ask another responder with one to ${action === 'release' ? 'release the account' : 'resume the incident'}.`
          : 'The incident scope or the proof is not valid. Enter your authenticator code, or your password if you have no authenticator.',
      // A wrong proof and an ended session both answer 401; only the session check declares the latter.
      401: 'That did not authorise the incident action: the password or code was not accepted, or this session has ended.',
      404: 'No such incident, or you may not work it.',
      409: (e) => e.detail ?? CONFLICT_TEXT[action],
      429: commonRefusalText.requests,
    },
    'The incident action could not be completed.',
  );
}

/** The server counts refused items under pending: the work not yet run is the rest. */
export function notYetRun(counts: { pending: number; refused: number }): number {
  return Math.max(counts.pending - counts.refused, 0);
}

/** How an item's state reads: refused and not yet run are different things. */
export function itemStateLabel(item: IncidentItem): string {
  if (item.refused) return 'Refused by its owner';
  switch (item.outcome) {
    case 'pending':
      return 'Not yet run';
    case 'done':
      return 'Done';
    case 'unknown':
      return isReplacement(item) ? 'Made by a responder, to be confirmed' : 'Unconfirmed';
    case 'attested':
      return 'Attested';
    case 'blocked':
      return 'Blocked';
    case 'out_of_scope':
      return 'Out of scope';
  }
}

/** True for an unconfirmed credential that a responder made while the incident was open. */
export function isReplacement(item: IncidentItem): boolean {
  return item.owner_function === 'consumer.adopt' && isOpenItem(item);
}

/** True for the outcomes resume works again. */
export function isOpenItem(item: IncidentItem): boolean {
  return item.outcome === 'pending' || item.outcome === 'unknown' || item.outcome === 'blocked';
}
