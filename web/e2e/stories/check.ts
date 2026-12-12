// pnpm run stories:check [--issues]
//
// Drift between the catalogue (US-*.md) and the specs. Without --issues it needs no
// instance and no network: it parses every story, then asks Playwright to LIST the
// tests (--list loads the specs but runs no globalSetup) and compares them with the
// criteria the catalogue says must run. --issues also fails when a known-gap issue is
// closed: the gap was fixed or abandoned, so re-evaluate the criterion. It needs `gh`
// and a network, so it is not part of the pull-request job.
import { spawnSync } from 'node:child_process';
import { z } from 'zod';

import { expectedCriteria, listingProblems, loadCatalog } from './catalog.ts';

type Suite = { specs?: { title: string }[]; suites?: Suite[] };
const zSuite: z.ZodType<Suite> = z.lazy(() => z.object({
  specs: z.array(z.object({ title: z.string() })).optional(),
  suites: z.array(zSuite).optional(),
}));
const zListing = z.object({ suites: z.array(zSuite) });

const titles = (suite: Suite): string[] =>
  [...(suite.specs ?? []).map((spec) => spec.title), ...(suite.suites ?? []).flatMap(titles)];

function listed(): string[] {
  const run = spawnSync('pnpm', ['exec', 'playwright', 'test', '--config', 'e2e/stories.config.ts', '--list', '--reporter=json'],
    { encoding: 'utf8', maxBuffer: 16 << 20 });
  if (run.status !== 0) throw new Error(`playwright --list failed (${String(run.status)}):\n${run.stderr}${run.stdout}`);
  return zListing.parse(JSON.parse(run.stdout)).suites.flatMap(titles);
}

const zIssue = z.object({ state: z.string() });

function closedGaps(stories: ReturnType<typeof loadCatalog>): string[] {
  const repo = process.env['GITHUB_REPOSITORY'] ?? 'Hikyo-Org/Hikyo';
  const problems: string[] = [];
  for (const { front } of stories) {
    for (const criterion of front.criteria) {
      if (criterion.check !== 'known-gap') continue;
      const run = spawnSync('gh', ['issue', 'view', String(criterion.issue), '-R', repo, '--json', 'state'], { encoding: 'utf8' });
      const state = run.status === 0 ? zIssue.parse(JSON.parse(run.stdout)).state : `unreadable (${run.stderr.trim()})`;
      if (state !== 'OPEN') problems.push(`${front.id}/${criterion.id}: known-gap #${String(criterion.issue)} is ${state}; re-evaluate the criterion`);
    }
  }
  return problems;
}

const stories = loadCatalog();
const problems = [
  ...listingProblems(expectedCriteria(stories), listed()),
  ...(process.argv.includes('--issues') ? closedGaps(stories) : []),
];
if (problems.length > 0) {
  process.stderr.write(`stories:check failed\n  - ${problems.join('\n  - ')}\n`);
  process.exit(1);
}
process.stdout.write(`stories:check ok: ${String(stories.length)} stories, ${String(expectedCriteria(stories).length)} criteria\n`);
