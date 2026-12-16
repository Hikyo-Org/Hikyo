// Lists known-gap criteria whose issue is no longer open, and exits non-zero if there are any.
// Needs the gh CLI and network access, so it is opt-in: `pnpm --dir web run stories:check-issues`.
import { spawnSync } from 'node:child_process';
import { z } from 'zod';

import { loadCatalogue } from './catalogue.ts';

const REPO = 'Hikyo-Org/Hikyo';
const zIssue = z.object({ number: z.number(), state: z.string() });

const gaps = loadCatalogue().flatMap((story) =>
  story.criteria.flatMap((c) => (c.mode === 'known-gap' ? [{ key: `${story.id}/${c.id}`, issue: c.issue }] : [])));

const states = new Map<number, string>();
for (const issue of new Set(gaps.map((g) => g.issue))) {
  const gh = spawnSync('gh', ['issue', 'view', String(issue), '-R', REPO, '--json', 'state,number'], { encoding: 'utf8' });
  if (gh.error !== undefined || gh.status !== 0) {
    process.stderr.write(`gh issue view ${String(issue)} failed: ${gh.error?.message ?? gh.stderr}\n`);
    process.exit(2);
  }
  states.set(issue, zIssue.parse(JSON.parse(gh.stdout)).state);
}

const stale = gaps.filter((g) => states.get(g.issue) !== 'OPEN');
for (const g of stale) process.stdout.write(`${g.key}: known gap #${String(g.issue)} is ${states.get(g.issue) ?? 'unknown'}\n`);
process.stdout.write(`${String(gaps.length)} known gaps, ${String(states.size)} issues, ${String(stale.length)} not open\n`);
process.exitCode = stale.length > 0 ? 1 : 0;
