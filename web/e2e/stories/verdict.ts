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

/**
 * Whether a finished criterion leaves the rest of its story `not-reached`: a `critical` one that failed
 * or timed out, whether in its body or its hooks. A pass (an open gap passes too) or a skip does not.
 */
export const marksNotReached = (critical: boolean, status: TestStatus | undefined): boolean =>
  critical && (status === 'failed' || status === 'timedOut' || status === 'interrupted');

/** What `story.blocked` throws, so a blocked criterion is never read as its known gap. */
export class BlockedError extends Error {}

/**
 * Runs a criterion body; for a known gap (`issue` set) an error naming it is the open gap and a body
 * that completes is a failure. Story signals keep their meaning whatever their text: a skip
 * (`story.assume`, `test.skip`) and a `story.blocked` error are rethrown before any gap matching.
 */
export async function settleGap(
  key: string,
  issue: number | undefined,
  run: () => Promise<void> | void,
  ctx: { skipping(): boolean; note(type: string, description: string): void },
): Promise<void> {
  if (issue === undefined) return run();
  let thrown: { error: unknown } | undefined;
  try {
    await run();
  } catch (error) {
    if (error instanceof BlockedError || ctx.skipping()) throw error;
    thrown = { error };
  }
  const outcome = gapOutcome(issue, thrown);
  if (outcome === 'gap-open') ctx.note('gap-open', `#${String(issue)}`);
  else if (outcome === 'gap-fixed') throw new Error(gapFixedMessage(key, issue));
  else throw thrown?.error;
}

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
