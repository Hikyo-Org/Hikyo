import { skipToken, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';

import type { CopyValuesResult } from '@hikyo/client';

/**
 * What a copy left for the writer to read (secret-scanning ADR §6.2): the
 * destinations live after a part-way failure, and the rules its values matched.
 * It holds names, ids and rule ids only: no value, and no server detail, which
 * may quote one.
 */
export type CopyOutcome = {
  readonly id: number;
  readonly key: string;
  readonly failed: boolean;
  readonly environmentIds: readonly string[];
  readonly ruleIds: readonly string[];
  /** Set once a live region has announced it, so a later visit stays quiet. */
  readonly announced: boolean;
};
type CopyOutcomes = { readonly items: readonly CopyOutcome[]; readonly dropped: number; readonly next: number };

export const MAX_COPY_OUTCOMES = 5;
const none: CopyOutcomes = { items: [], dropped: 0, next: 0 };

type Project = { readonly org: string; readonly project: string };

// The query cache is the store: per project, outlives the matrix, and goes with
// the cache when the session ends. A remote workspace drops its cache, reports
// included, when its pages are left, like all remote data. Otherwise only the
// reader removes an entry.
export const copyOutcomesKey = (ref: Project) => ['copy-outcomes', ref.org, ref.project] as const;

export function recordCopyOutcome(
  queries: QueryClient,
  ref: Project,
  key: string,
  failed: boolean,
  result: CopyValuesResult,
): void {
  const environmentIds = [...new Set(result.copied.map((copied) => copied.destination_environment_id))];
  const ruleIds = [...new Set((result.findings ?? []).map((finding) => finding.rule_id))];
  if (environmentIds.length === 0 || (!failed && ruleIds.length === 0)) return;
  queries.setQueryDefaults(copyOutcomesKey(ref), { gcTime: Number.POSITIVE_INFINITY });
  queries.setQueryData<CopyOutcomes>(copyOutcomesKey(ref), (held = none) => {
    const items = [...held.items, { id: held.next, key, failed, environmentIds, ruleIds, announced: false }];
    const over = Math.max(0, items.length - MAX_COPY_OUTCOMES);
    return { items: items.slice(over), dropped: held.dropped + over, next: held.next + 1 };
  });
}

export function useCopyOutcomes(ref: Project) {
  const queries = useQueryClient();
  const { data = none } = useQuery<CopyOutcomes>({
    queryKey: copyOutcomesKey(ref),
    queryFn: skipToken,
    gcTime: Number.POSITIVE_INFINITY,
  });
  const dismiss = (id: number) =>
    queries.setQueryData<CopyOutcomes>(copyOutcomesKey(ref), (held = none) => {
      const items = held.items.filter((item) => item.id !== id);
      return { ...held, items, dropped: items.length === 0 ? 0 : held.dropped };
    });
  const markAnnounced = (id: number) =>
    queries.setQueryData<CopyOutcomes>(copyOutcomesKey(ref), (held = none) => ({
      ...held,
      items: held.items.map((item) => (item.id === id ? { ...item, announced: true } : item)),
    }));
  return { items: data.items, dropped: data.dropped, dismiss, markAnnounced };
}

export function describeCopyOutcome(outcome: CopyOutcome, environmentName: (id: string) => string): string {
  const where = outcome.environmentIds.map(environmentName).join(', ');
  const found = outcome.ruleIds.length === 0 ? '' : ` It looks like a credential (${outcome.ruleIds.join(', ')}).`;
  return outcome.failed
    ? `The copy of ${outcome.key} failed part-way. It was already copied to ${where} and is live there.${found} Before copying again, leave those out: a repeat overwrites edits made there since.`
    : `${outcome.key} was copied to ${where}.${found}`;
}
