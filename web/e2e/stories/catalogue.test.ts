import { spawnSync } from 'node:child_process';
import { readdirSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';
import { z } from 'zod';

import { isRunnable, loadCatalogue, parseStory, STORIES_DIR } from './catalogue.ts';

const catalogue = loadCatalogue();
const specs = readdirSync(STORIES_DIR).filter((f) => f.endsWith('.spec.ts'));

type ListedSuite = { title: string; specs?: { title: string }[]; suites?: ListedSuite[] };
const zListedSuite: z.ZodType<ListedSuite> = z.lazy(() =>
  z.object({ title: z.string(), specs: z.array(z.object({ title: z.string() })).optional(), suites: z.array(zListedSuite).optional() }));
const zListing = z.object({ suites: z.array(zListedSuite), errors: z.array(z.object({ message: z.string().optional() })) });

/**
 * The tests Playwright itself registers, as (spec file, title): `--list` loads every spec (so
 * `criterion()` validates each key) without running the global setup, so no instance is needed.
 */
const webDir = join(STORIES_DIR, '..', '..');
const listed = spawnSync(process.execPath, [join(webDir, 'node_modules/@playwright/test/cli.js'), 'test', '-c', 'e2e/stories.config.ts', '--list', '--reporter=json'], {
  cwd: webDir, encoding: 'utf8', maxBuffer: 64 * 1024 * 1024,
});
const listing = zListing.parse(JSON.parse(listed.stdout));
const titlesIn = (suite: ListedSuite): string[] => [...(suite.specs ?? []).map((s) => s.title), ...(suite.suites ?? []).flatMap(titlesIn)];
const registered = listing.suites.flatMap((file) => titlesIn(file).map((key) => ({ spec: file.title, key })));

describe('story catalogue', () => {
  it('parses every story', () => {
    expect(catalogue.length).toBeGreaterThan(0);
    expect(catalogue.length).toBe(readdirSync(STORIES_DIR).filter((f) => f.startsWith('US-') && f.endsWith('.md')).length);
  });

  it('loads every spec in Playwright', () => {
    expect(listing.errors.map((e) => e.message)).toEqual([]);
    expect(listed.status).toBe(0);
    expect(specs.length).toBeGreaterThan(0);
    expect(registered.length).toBeGreaterThan(0);
  });

  it('registers a test for every runnable criterion exactly once, in its own story spec', () => {
    const runnable = catalogue.flatMap((s) => s.criteria.filter((c) => isRunnable(s, c)).map((c) => ({ key: `${s.id}/${c.id}`, story: s })));
    const problems = runnable.flatMap(({ key, story }) => {
      const found = registered.filter((t) => t.key === key);
      if (found.length !== 1) return [`${key} is registered ${String(found.length)} times`];
      return found[0]?.spec === story.file.replace(/\.md$/, '.spec.ts') ? [] : [`${key} is tested in ${found[0]?.spec ?? '?'}`];
    });
    expect(problems).toEqual([]);
  });

  it('registers no test for an unknown or non-runnable key', () => {
    const runnable = new Set(catalogue.flatMap((s) => s.criteria.filter((c) => isRunnable(s, c)).map((c) => `${s.id}/${c.id}`)));
    expect(registered.filter((t) => !runnable.has(t.key))).toEqual([]);
  });

  it('names every spec after its story file', () => {
    const stories = new Set(catalogue.map((s) => s.file.replace(/\.md$/, '')));
    expect(specs.filter((f) => !stories.has(f.slice(0, -'.spec.ts'.length)))).toEqual([]);
  });
});

describe('parseStory', () => {
  const story = (status: string, criteria: string) =>
    `---\nid: US-DEV-99\ntitle: t\npersona: p\npriority: P1\nstatus: ${status}\nsurfaces: [cli]\ntargets: [dev]\ncriteria:\n${criteria}---\nbody\n`;
  const auto = '  - { id: AC1, text: works, mode: auto }\n';

  it('accepts a valid story', () => {
    expect(parseStory('US-DEV-99-x.md', story('active', auto)).criteria).toEqual([{ id: 'AC1', text: 'works', mode: 'auto' }]);
  });

  it.each([
    ['a todo in an active story', 'US-DEV-99-x.md', story('active', '  - { id: AC1, text: t, mode: todo }\n'), /todo in an active story/],
    ['a known gap without an issue', 'US-DEV-99-x.md', story('draft', '  - { id: AC1, text: t, mode: known-gap }\n'), /issue/],
    ['a manual criterion without a reason', 'US-DEV-99-x.md', story('draft', '  - { id: AC1, text: t, mode: manual }\n'), /reason/],
    ['an unknown mode', 'US-DEV-99-x.md', story('draft', '  - { id: AC1, text: t, mode: skip }\n'), /mode/],
    ['an unknown field', 'US-DEV-99-x.md', story('draft', '  - { id: AC1, text: t, mode: auto, owner: me }\n'), /owner/],
    ['a repeated criterion id', 'US-DEV-99-x.md', story('draft', auto + auto), /listed twice/],
    ['a file name that does not match the id', 'US-DEV-98-x.md', story('draft', auto), /must start with US-DEV-99-/],
    ['a missing front matter', 'US-DEV-99-x.md', 'no front matter\n', /no YAML front matter/],
  ])('rejects %s', (_name, file, text, error) => {
    expect(() => parseStory(file, text)).toThrow(error);
  });
});
