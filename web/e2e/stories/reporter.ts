import type { FullResult, Reporter, Suite } from '@playwright/test/reporter';

import { verdictOf, VERDICTS, type Verdict } from './verdict.ts';

/** One verdict line per criterion and a summary per run, after Playwright's own output. Exit status stays Playwright's. */
export default class StoryReporter implements Reporter {
  private suite: Suite | undefined;

  onBegin(_config: unknown, suite: Suite): void {
    this.suite = suite;
  }

  onEnd(result: FullResult): void {
    const tests = this.suite?.allTests() ?? [];
    if (!tests.some((test) => test.results.length > 0)) return; // `--list`, or nothing ran
    const counts = new Map<Verdict, number>();
    const lines = tests.map((test) => {
      const last = test.results.at(-1);
      const { verdict, detail } = verdictOf({
        status: last?.status,
        annotations: last?.annotations ?? test.annotations,
        errors: (last?.errors ?? []).flatMap((e) => (e.message === undefined ? [] : [e.message])),
      });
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
