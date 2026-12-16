import type { TestStatus } from '@playwright/test';

/**
 * Whether a `known-gap` criterion (issue `#N`) is marked as an expected failure once it has run. A
 * failure naming the gap is the expected one; a pass is marked too, so Playwright reports it as an
 * unexpected pass (gap-fixed). Any other failure, a timeout or a skip is left alone.
 */
export function gapExpectsFailure(issue: string, status: TestStatus, errors: readonly (string | undefined)[]): boolean {
  const named = new RegExp(`known gap ${issue}\\b`);
  return status === 'passed' || (status === 'failed' && errors.some((e) => named.test(e ?? '')));
}

export type Verdict = 'passed' | 'gap-open' | 'gap-fixed' | 'failed' | 'assumption-unmet' | 'blocked' | 'not-reached';
export const VERDICTS: readonly Verdict[] = ['passed', 'gap-open', 'gap-fixed', 'failed', 'assumption-unmet', 'blocked', 'not-reached'];

/** One criterion's verdict from its last result (`status` is undefined when it never ran) and Playwright's outcome. */
export function verdictOf(run: {
  status: TestStatus | undefined;
  outcome: 'expected' | 'unexpected' | 'flaky' | 'skipped';
  annotations: readonly { type: string; description?: string }[];
}): { verdict: Verdict; detail?: string } {
  const note = (type: string) => run.annotations.find((a) => a.type === type)?.description;
  if (run.status === undefined || run.outcome === 'skipped') {
    const reason = note('assumption-unmet');
    if (reason !== undefined) return { verdict: 'assumption-unmet', detail: reason };
    return { verdict: 'not-reached', detail: note('not-reached') ?? (run.status === undefined ? 'did not run' : 'skipped') };
  }
  const blocked = note('blocked');
  if (blocked !== undefined) return { verdict: 'blocked', detail: blocked };
  const gap = note('known-gap');
  if (gap !== undefined) {
    if (run.outcome === 'expected') return { verdict: 'gap-open', detail: gap };
    if (run.status === 'passed') return { verdict: 'gap-fixed', detail: `flip to auto and close ${gap}` };
    return { verdict: 'failed', detail: `not the known gap ${gap}` };
  }
  return { verdict: run.outcome === 'expected' ? 'passed' : 'failed' };
}
