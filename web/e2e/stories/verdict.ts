import type { TestStatus } from '@playwright/test';

/**
 * How a `known-gap` criterion's body ended (`thrown` is undefined when it completed) decides its test:
 * an error naming this gap (`known gap #<issue>`) is the open gap and the test passes; any other error
 * is rethrown; a body that completes means the gap is fixed and the test fails.
 */
export function gapOutcome(issue: number, thrown: { error: unknown } | undefined): 'gap-open' | 'rethrow' | 'gap-fixed' {
  if (thrown === undefined) return 'gap-fixed';
  const message = thrown.error instanceof Error ? thrown.error.message : String(thrown.error);
  return new RegExp(`known gap #${String(issue)}\\b`).test(message) ? 'gap-open' : 'rethrow';
}

export const gapFixedMessage = (key: string, issue: number): string =>
  `gap-fixed: known gap #${String(issue)} now passes; flip ${key} to auto and close #${String(issue)}`;

export type Verdict = 'passed' | 'gap-open' | 'gap-fixed' | 'failed' | 'assumption-unmet' | 'blocked' | 'not-reached';
export const VERDICTS: readonly Verdict[] = ['passed', 'gap-open', 'gap-fixed', 'failed', 'assumption-unmet', 'blocked', 'not-reached'];

/** One criterion's verdict from its last result; `status` is undefined when it never ran. */
export function verdictOf(run: {
  status: TestStatus | undefined;
  annotations: readonly { type: string; description?: string }[];
  errors: readonly string[];
}): { verdict: Verdict; detail?: string } {
  const note = (type: string) => run.annotations.find((a) => a.type === type)?.description;
  if (run.status === undefined || run.status === 'skipped') {
    const reason = note('assumption-unmet');
    if (reason !== undefined) return { verdict: 'assumption-unmet', detail: reason };
    return { verdict: 'not-reached', detail: note('not-reached') ?? (run.status === undefined ? 'did not run' : 'skipped') };
  }
  const blocked = note('blocked');
  if (blocked !== undefined) return { verdict: 'blocked', detail: blocked };
  const open = note('gap-open');
  if (run.status === 'passed') return open === undefined ? { verdict: 'passed' } : { verdict: 'gap-open', detail: open };
  const gap = note('known-gap');
  if (gap === undefined) return { verdict: 'failed' };
  if (run.errors.some((e) => /^(?:Error: )?gap-fixed:/.test(e))) return { verdict: 'gap-fixed', detail: `flip to auto and close ${gap}` };
  return { verdict: 'failed', detail: `not the known gap ${gap}` };
}
