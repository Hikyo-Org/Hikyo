import { listKeysOp, listOrgRulesOp, listProjectRulesOp, replaceRulesOp, resolveAccessOp } from '@hikyo/operations';
import type { zAccessResolution, zRuleList } from '@hikyo/zod';
import { useMutation, useQueries, useQuery, useQueryClient, type UseQueryResult } from '@tanstack/react-query';
import type { z } from 'zod';

import { commonRefusalText, statusText } from './statusText.ts';
import { useAuth } from '../app/AuthProvider.tsx';
import { createBody, savePlan, type Key, type PermId, type Rule } from '../routes/accessRules/model.ts';
import { ApiError, parsed, transportRefusalText } from './client.ts';
import { runPasskeyCeremony } from './values.ts';

/**
 * Member access rules (member-access-rules ADR) as the Members surface reads
 * and writes them. The server stores one capability per rule; the page edits
 * the set sharing one Where. Each card change is committed atomically.
 */

type RuleList = z.infer<typeof zRuleList>;
export type AccessResolution = z.infer<typeof zAccessResolution>;

const rulesKey = (org: string, project: string) => ['rules', org, project] as const;

/**
 * The org's rules, or one project's part of them. The project listing needs
 * only manage-members on that project, and marks a rule that also names other
 * projects with `other_projects`.
 */
export function useRules(org: string, project: string, enabled = true): UseQueryResult<RuleList> {
  return useQuery({
    queryKey: rulesKey(org, project),
    queryFn: () => (project === '' ? parsed(listOrgRulesOp, { path: { org } }) : parsed(listProjectRulesOp, { path: { org, project } })),
    enabled: enabled && org !== '',
  });
}

/**
 * Each project's key catalogue: names, folders and classification, and
 * nothing with a value member (`listKeys`, never `listValues`, like the grant
 * warning). It needs See on the project; a project the caller may not read
 * answers null, and the page says so rather than guessing.
 */
export function useKeyCatalogues(org: string, projects: readonly string[]): { readonly keys: ReadonlyMap<string, readonly Key[] | null>; readonly isPending: boolean } {
  const results = useQueries({
    queries: projects.map((project) => ({
      queryKey: ['key-catalogue', org, project] as const,
      queryFn: () => parsed(listKeysOp, { path: { org, project } }),
      enabled: org !== '',
    })),
  });
  const keys = new Map<string, readonly Key[] | null>();
  projects.forEach((project, index) => {
    const result = results[index];
    keys.set(
      project,
      result?.data === undefined
        ? null
        : result.data.items.map((k) => ({ id: k.id, name: k.name, folder: k.folder_path, secret: k.classification === 'secret' })),
    );
  });
  return { keys, isPending: results.some((r) => r.isPending) };
}

/**
 * "Who can...?" answered by the server (`rule.resolve`), one answer per
 * environment: the chokepoint's own evaluation, never a second one here.
 * Nothing is kept once unwatched, and `revision` (when the listings on the
 * page were last read) asks again after anything changed them.
 */
export function useAccessAnswers(
  org: string,
  project: string,
  environments: readonly string[],
  permission: PermId,
  key: string,
  revision: string,
): UseQueryResult<AccessResolution>[] {
  return useQueries({
    queries: environments.map((environment) => ({
      queryKey: ['access-answer', org, project, environment, permission, key, revision] as const,
      queryFn: () => parsed(resolveAccessOp, { path: { org, project, environment }, query: key === '' ? { permission } : { permission, key } }),
      staleTime: 0,
      gcTime: 0,
    })),
  });
}

/** A dispatched rule mutation whose complete effect cannot be confirmed. */
export class RuleSaveFailure extends Error {
  override readonly cause: unknown;

  constructor(
    readonly stage: 'atomic' | 'refresh',
    cause: unknown,
  ) {
    super(`rule save failed at ${stage}`, { cause });
    this.name = 'RuleSaveFailure';
    this.cause = cause;
  }
}

/**
 * A change was refused until the caller reauthenticates (the machine widening
 * gate's 409), and the passkey ceremony over `environment` did not complete.
 * Nothing was written: the server refused before the ceremony and the change
 * was not resent.
 */
export class WideningReauthFailure extends Error {
  override readonly cause: unknown;

  constructor(
    readonly environment: string,
    cause: unknown,
  ) {
    super(`reauthentication over ${environment} did not complete`, { cause });
    this.name = 'WideningReauthFailure';
    this.cause = cause;
  }

  /** The passkey prompt was dismissed or timed out, rather than failing. */
  get dismissed(): boolean {
    return this.cause instanceof Error && this.cause.name === 'NotAllowedError';
  }
}

/**
 * The opening of every machine widening refusal's detail, the server's
 * WideningReauthDetail and NewEnvironmentReauthDetail (pinned by
 * internal/service/testdata/widening_reauth.json).
 */
export const WIDENING_REAUTH_OPENING = 'reauthenticate over the environments this operation makes reachable';

const escapeRegExp = (text: string): string => text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

const WIDENING = new RegExp(`${escapeRegExp(WIDENING_REAUTH_OPENING)}, then retry \\(([^)\\s]+)\\)`);

/**
 * The environment a refused machine rule change (or another `operation`, such
 * as an environment rename, #1447) makes newly reachable in plaintext, which
 * the caller must reauthenticate over before a retry (the machine widening
 * gate's 409), or undefined for any other outcome.
 */
export function wideningEnvironment(error: unknown, operation: object = replaceRulesOp): string | undefined {
  if (!(error instanceof ApiError) || error.operation !== operation || error.status !== 409) return undefined;
  return WIDENING.exec(error.detail ?? '')?.[1];
}

/** The environment a refused grant names in the same way, or null for any other refusal. */
export function grantWideningEnvironment(error: unknown): string | null {
  if (!(error instanceof ApiError) || error.status !== 409) return null;
  return WIDENING.exec(error.detail ?? '')?.[1] ?? null;
}

/**
 * Save one card with no intermediate permission union. A machine rule that
 * makes plaintext newly reachable is refused once per such environment until
 * the caller reauthenticates over it; each named environment takes one
 * passkey reauthentication and the same change is sent again. A ceremony that
 * does not complete throws WideningReauthFailure with the ceremony error as its
 * cause, which proves nothing was written; a second refusal over the same
 * environment is thrown as the server's own 409.
 */
export async function saveRule(org: string, before: Rule | null, draft: Rule, orgProjects: readonly string[] = []): Promise<void> {
  const plan = savePlan(before, draft);
  if (plan.create.length === 0 && plan.revoke.length === 0) return;
  const body = {
    principal: draft.member,
    revoke: [...plan.revoke],
    create: plan.create.map((capability) => createBody(draft, capability, orgProjects)),
  };
  try {
    await withWideningReauth(
      replaceRulesOp,
      () => parsed(replaceRulesOp, { path: { org }, body }),
    );
  } catch (error) {
    if (error instanceof WideningReauthFailure) throw error;
    // A 4xx from this transaction proves atomic refusal. A session check can
    // itself return ApiError after a successful write, so preserve provenance.
    if (error instanceof ApiError && error.operation === replaceRulesOp && error.status >= 400 && error.status < 500) throw error;
    throw new RuleSaveFailure('atomic', error);
  }
}

/**
 * Sends a change, and while the server refuses it until the caller
 * reauthenticates over an environment (the machine widening gate's 409), runs
 * one passkey ceremony per such environment and sends it again. A second
 * refusal over the same environment is thrown as the server's own 409; a
 * failed ceremony is thrown as WideningReauthFailure.
 */
export async function withWideningReauth<T>(operation: object, send: () => Promise<T>): Promise<T> {
  const reauthenticated = new Set<string>();
  for (;;) {
    try {
      return await send();
    } catch (error) {
      const environment = wideningEnvironment(error, operation);
      if (environment === undefined || reauthenticated.has(environment)) throw error;
      reauthenticated.add(environment);
      try {
        await runPasskeyCeremony({ operation: 'mint', environmentId: environment, keyIds: [] });
      } catch (ceremonyError) {
        throw new WideningReauthFailure(environment, ceremonyError);
      }
    }
  }
}

/** Remove the complete card in one transaction. */
export async function removeRule(org: string, rule: Rule): Promise<void> {
  if (rule.source.kind !== 'rule') return;
  try {
    await parsed(replaceRulesOp, { path: { org }, body: {
      principal: rule.member, revoke: rule.source.parts.map((part) => part.id), create: [],
    } });
  } catch (error) {
    // A 4xx from this transaction proves atomic refusal. A session check can
    // itself return ApiError after a successful write, so preserve provenance.
    if (error instanceof ApiError && error.operation === replaceRulesOp && error.status >= 400 && error.status < 500) throw error;
    throw new RuleSaveFailure('atomic', error);
  }
}

/** Save and remove, refreshing the listings and this session (a rule change can end the holder's sessions). */
export function useRuleMutations(org: string) {
  const auth = useAuth();
  const queries = useQueryClient();
  const settle = async (_result: void, failure: Error | null) => {
    try {
      // The session owner marks all queries stale before whoami and refetches
      // them after it. A concurrent third refetch can inherit a canceled retryer and
      // report uncertainty even when the authoritative listing succeeded.
      // Settle the owner first, then confirm this listing before enabling edits.
      try {
        await auth.refreshSession();
      } finally {
        // An owner refusal is not evidence that the write did not commit.
        // Still retire the old listing; the outer catch retains the refusal.
        await queries.invalidateQueries({ queryKey: ['rules', org] }, { throwOnError: true });
      }
    } catch (error) {
      // The mutation already failed; its original error controls draft retention.
      // Do not rethrow inside TanStack's error-settlement callback, which
      // reports callback failures as unhandled rejections instead of replacing
      // the original mutation error. The query/session owners retain refusal.
      if (failure !== null) return;
      throw new RuleSaveFailure('refresh', error);
    }
  };
  return {
    save: useMutation({
      mutationFn: (input: { before: Rule | null; draft: Rule; orgProjects?: readonly string[] }) => saveRule(org, input.before, input.draft, input.orgProjects),
      onSettled: settle,
    }),
    remove: useMutation({ mutationFn: (rule: Rule) => removeRule(org, rule), onSettled: settle }),
  };
}

function refusalText(error: unknown): string {
  return statusText(
    error,
    {
      400: (error) =>
        error.detail ?? 'The server refused this rule: check where it applies and what it gives.',
      401: commonRefusalText.sessionEnded,
      403: 'Managing access needs a second factor. Sign in again and present your passkey or a code, then retry.',
      404: 'You do not manage access on every project this rule names, or something it names no longer exists. The two are deliberately the same answer.',
      409: (error) => error.detail ?? 'The server refused this change as it stands.',
      429: commonRefusalText.attempts,
    },
    transportRefusalText(error) ?? 'The rules could not be reached, or the answer did not match the contract. Whether the change applied is unknown: reload to check.',
    (error) =>
      `The server failed (${error.status}); whether the change applied is unknown: reload to check.`,
  );
}

/** A save or remove failure retains uncertainty until the listing is refreshed. */
export function ruleFailureText(error: unknown): string {
  if (error instanceof RuleSaveFailure) {
    switch (error.stage) {
      case 'atomic':
        return `The atomic change could not be confirmed. Check the refreshed rules before retrying; a lost response may follow a committed change. ${refusalText(error.cause)}`;
      case 'refresh':
        return `The requests completed, but the current rules or session could not be confirmed. Reload and check the rules before making another change. ${refusalText(error.cause)}`;
    }
  }
  return refusalText(error);
}

/**
 * Why the rule listing is not shown, in the membership listing's words. The
 * Hikyo system organisation refuses every rule operation (selfConfigOperations
 * is closed), so its 404 is not a missing manage-members grant.
 */
export function rulesListingText(error: unknown, systemOrg = false): string {
  if (error instanceof ApiError && error.status === 404) {
    return systemOrg
      ? 'Access rules do not apply to the Hikyo system configuration organisation: it is managed with scope-wide access only.'
      : 'You hold no manage-members here, so access rules are not shown.';
  }
  if (error instanceof ApiError && error.status === 403) return 'Access rules need a second factor. Present your authenticator code or passkey, then reload.';
  return refusalText(error);
}
