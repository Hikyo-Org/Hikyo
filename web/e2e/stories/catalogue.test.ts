import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';

import { isRunnable, loadCatalogue, parseStory, STORIES_DIR } from './catalogue.ts';

const catalogue = loadCatalogue();
const specs = readdirSync(STORIES_DIR).filter((f) => f.endsWith('.spec.ts'));
/**
 * The keys of every literal `criterion('KEY'` call in a spec source. Comment lines (`//`, and the `/*`
 * and ` *` lines of a block comment) are dropped first, so commented-out criteria do not count.
 */
function criterionKeys(source: string): string[] {
  const code = source.replace(/^\s*(\/\/|\/\*|\*).*$/gm, '');
  return [...code.matchAll(/\bcriterion\(\s*'([^']+)'/g)].map((m) => m[1] ?? '');
}

const calls = specs.flatMap((spec) => criterionKeys(readFileSync(join(STORIES_DIR, spec), 'utf8')).map((key) => ({ spec, key })));

describe('criterionKeys', () => {
  it('ignores commented-out criteria', () => {
    const source = "criterion('US-DEV-99/AC1', () => {});\n// criterion('US-DEV-99/AC2', () => {});\n/**\n * criterion('US-DEV-99/AC3', ...)\n */\n";
    expect(criterionKeys(source)).toEqual(['US-DEV-99/AC1']);
  });
});

describe('story catalogue', () => {
  it('parses every story', () => {
    expect(catalogue.length).toBeGreaterThan(0);
    expect(catalogue.length).toBe(readdirSync(STORIES_DIR).filter((f) => f.startsWith('US-') && f.endsWith('.md')).length);
  });

  it('has a test in exactly one spec for every runnable criterion, in its own story spec', () => {
    expect(specs.length).toBeGreaterThan(0);
    expect(calls.length).toBeGreaterThan(0);
    const runnable = catalogue.flatMap((s) => s.criteria.filter((c) => isRunnable(s, c)).map((c) => ({ key: `${s.id}/${c.id}`, story: s })));
    const problems = runnable.flatMap(({ key, story }) => {
      const found = calls.filter((c) => c.key === key);
      if (found.length !== 1) return [`${key} has ${String(found.length)} criterion() calls`];
      return found[0]?.spec === story.file.replace(/\.md$/, '.spec.ts') ? [] : [`${key} is tested in ${found[0]?.spec ?? '?'}`];
    });
    expect(problems).toEqual([]);
  });

  it('has no criterion() call for an unknown or non-runnable key', () => {
    const runnable = new Set(catalogue.flatMap((s) => s.criteria.filter((c) => isRunnable(s, c)).map((c) => `${s.id}/${c.id}`)));
    expect(calls.filter((c) => !runnable.has(c.key))).toEqual([]);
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
