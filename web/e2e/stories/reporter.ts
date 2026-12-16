import type { FullResult, Reporter, Suite, TestCase } from '@playwright/test/reporter';

type Verdict = 'passed' | 'gap-open' | 'gap-fixed' | 'failed' | 'assumption-unmet' | 'blocked' | 'not-reached';
const VERDICTS: readonly Verdict[] = ['passed', 'gap-open', 'gap-fixed', 'failed', 'assumption-unmet', 'blocked', 'not-reached'];

/** The verdict for one criterion test (titled with its key) from its last result. */
export function verdictOf(test: TestCase): { verdict: Verdict; detail?: string } {
  const result = test.results.at(-1);
  const annotations = result?.annotations ?? test.annotations;
  const note = (type: string) => annotations.find((a) => a.type === type)?.description;
  const gap = note('known-gap');
  const outcome = test.outcome();
  if (result === undefined || outcome === 'skipped') {
    const reason = note('assumption-unmet');
    if (reason !== undefined) return { verdict: 'assumption-unmet', detail: reason };
    return { verdict: 'not-reached', detail: note('not-reached') ?? (result === undefined ? 'did not run' : 'skipped') };
  }
  const blocked = note('blocked');
  if (blocked !== undefined) return { verdict: 'blocked', detail: blocked };
  if (gap !== undefined) {
    if (outcome === 'expected') return { verdict: 'gap-open', detail: gap };
    if (result.status === 'passed') return { verdict: 'gap-fixed', detail: `flip to auto and close ${gap}` };
    return { verdict: 'failed', detail: `not the known gap ${gap}` };
  }
  return { verdict: outcome === 'expected' ? 'passed' : 'failed' };
}

/** One verdict line per criterion and a summary per run, after Playwright's own output. Exit status stays Playwright's. */
export default class StoryReporter implements Reporter {
  private suite: Suite | undefined;

  onBegin(_config: unknown, suite: Suite): void {
    this.suite = suite;
  }

  onEnd(result: FullResult): void {
    const counts = new Map<Verdict, number>();
    const lines = (this.suite?.allTests() ?? []).map((test) => {
      const { verdict, detail } = verdictOf(test);
      counts.set(verdict, (counts.get(verdict) ?? 0) + 1);
      return `  ${verdict.padEnd(16)} ${test.title}${detail === undefined ? '' : `  ${detail}`}`;
    });
    const summary = VERDICTS.flatMap((v) => (counts.has(v) ? [`${String(counts.get(v))} ${v}`] : [])).join(', ');
    process.stdout.write(`\nStory verdicts:\n${lines.join('\n')}\nstories: ${summary || 'no criteria'} (run ${result.status})\n`);
  }

  printsToStdio(): boolean {
    return true;
  }
}
