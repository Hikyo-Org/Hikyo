import { describe, expect, it } from 'vitest';

import { SURFACES, catalogProblems, expectedCriteria, invertsKnownGap, listingProblems, loadCatalog, parseStory, runnableCriterion } from './catalog.ts';

const FILE = 'US-DEV-05-publish-a-value.md';
const front = (extra: string, status = 'active', criteria = '  - { id: AC1, text: Works, mode: auto }') =>
  `---\nid: US-DEV-05\ntitle: T\npersona: developer\npriority: P1\nstatus: ${status}\nsurfaces: [web]\ntargets: [dev]\ncriteria:\n${criteria}\n${extra}---\nAs a developer, I want X.\n`;

describe('story front matter', () => {
  it('accepts a complete story', () => {
    expect(parseStory(FILE, front('')).front.criteria).toHaveLength(1);
  });

  it.each([
    ['an id outside the catalogue scheme', front('').replace('US-DEV-05', 'US-5')],
    ['an unknown priority', front('').replace('P1', 'P3')],
    ['a manual criterion without a reason', front('', 'active', '  - { id: AC1, text: T, mode: manual }')],
    ['a known-gap criterion without an issue number', front('', 'active', '  - { id: AC1, text: T, mode: known-gap }')],
    ['a known-gap criterion with a non-numeric issue', front('', 'active', '  - { id: AC1, text: T, mode: known-gap, issue: soon }')],
    ['a todo criterion in an active story', front('', 'active', '  - { id: AC1, text: T, mode: todo }')],
    ['a duplicate criterion id', front('', 'active', '  - { id: AC1, text: A, mode: auto }\n  - { id: AC1, text: B, mode: auto }')],
    ['an unknown target', front('').replace('[dev]', '[prod]')],
    ['no targets', front('').replace('targets: [dev]', 'targets: []')],
    ['the old check field', front('').replace('mode: auto', 'check: auto')],
    ['an unknown key', front('colour: red\n')],
  ])('rejects %s', (_name, source) => {
    expect(() => parseStory(FILE, source)).toThrow(FILE);
  });

  it('allows todo in a draft story', () => {
    expect(() => parseStory(FILE, front('', 'draft', '  - { id: AC1, text: T, mode: todo }'))).not.toThrow();
  });

  it('requires the file name to be <id>-<kebab-slug>.md', () => {
    expect(() => parseStory('US-DEV-06-x.md', front(''))).toThrow('must be US-DEV-05-<kebab-slug>.md');
    expect(() => parseStory('US-DEV-05-Not_Kebab.md', front(''))).toThrow('kebab-slug');
  });
});

describe('catalogue consistency', () => {
  const active = parseStory(FILE, front(''));
  const draft = parseStory(FILE, front('', 'draft', '  - { id: AC1, text: T, mode: todo }'));

  it('pairs each active story with a spec of the same stem', () => {
    expect(catalogProblems([active], [FILE, 'US-DEV-05-publish-a-value.spec.ts'])).toEqual([]);
    expect(catalogProblems([active], [FILE])).toEqual([`${FILE}: active story has no US-DEV-05-publish-a-value.spec.ts`]);
    expect(catalogProblems([active], [FILE, 'US-DEV-05-publish-a-value.spec.ts', 'US-DEV-09-x.spec.ts']))
      .toEqual(['US-DEV-09-x.spec.ts has no story US-DEV-09-x.md']);
  });

  it('keeps draft stories out of the run', () => {
    expect(catalogProblems([draft], [FILE])).toEqual([]);
    expect(catalogProblems([draft], [FILE, 'US-DEV-05-publish-a-value.spec.ts'])).toHaveLength(1);
    expect(expectedCriteria([draft])).toEqual([]);
  });

  it('rejects duplicate story ids', () => {
    expect(catalogProblems([active, active], [FILE, 'US-DEV-05-publish-a-value.spec.ts'])[0]).toContain('duplicate story id');
  });

  it('runs auto and known-gap criteria only', () => {
    const mixed = parseStory(FILE, front('', 'active',
      '  - { id: AC1, text: A, mode: auto }\n  - { id: AC2, text: B, mode: manual, reason: mobile flow }\n  - { id: AC3, text: C, mode: known-gap, issue: 12 }'));
    expect(expectedCriteria([mixed])).toEqual(['US-DEV-05/AC1', 'US-DEV-05/AC3']);
  });
});

describe('a spec attaching a test to a criterion', () => {
  const story = parseStory(FILE, front('', 'active',
    '  - { id: AC1, text: A, mode: auto }\n  - { id: AC2, text: B, mode: manual, reason: elsewhere }\n  - { id: AC3, text: C, mode: known-gap, issue: 12 }'));
  const draft = parseStory(FILE, front('', 'draft', '  - { id: AC1, text: T, mode: todo }'));

  it('takes auto and known-gap criteria', () => {
    expect(runnableCriterion(story.front, 'AC1', new Set()).mode).toBe('auto');
    expect(runnableCriterion(story.front, 'AC3', new Set()).mode).toBe('known-gap');
  });

  it.each([
    ['unknown', story.front, 'AC9', new Set<string>(), 'has no criterion AC9'],
    ['manual', story.front, 'AC2', new Set<string>(), 'is manual'],
    ['todo', draft.front, 'AC1', new Set<string>(), 'is todo'],
    ['duplicate', story.front, 'AC1', new Set(['US-DEV-05/AC1']), 'declared twice'],
  ])('rejects a %s criterion', (_name, front, ac, declared, message) => {
    expect(() => runnableCriterion(front, ac, declared)).toThrow(message);
  });
});

describe('known-gap mode', () => {
  it('inverts the test standalone and leaves it to storyward inside a run', () => {
    expect(invertsKnownGap({})).toBe(true);
    expect(invertsKnownGap({ STORYWARD_RUN_ID: '20261213-1' })).toBe(false);
  });
});

describe('story file names', () => {
  it('reports a markdown file the catalogue would silently ignore', () => {
    const active = parseStory(FILE, front(''));
    expect(catalogProblems([active], [FILE, 'US-DEV-05-publish-a-value.spec.ts', 'us-dev-06-x.md', 'US_DEV-07-y.md', 'README.md']))
      .toEqual([
        'us-dev-06-x.md: a story file is named US-<AREA>-NN-<kebab-slug>.md',
        'US_DEV-07-y.md: a story file is named US-<AREA>-NN-<kebab-slug>.md',
      ]);
  });

  it('accepts every documented surface and rejects an unknown one', () => {
    for (const surface of SURFACES) expect(() => parseStory(FILE, front('').replace('[web]', `[${surface}]`))).not.toThrow();
    expect(() => parseStory(FILE, front('').replace('[web]', '[mobile]'))).toThrow(FILE);
  });
});

describe('listing drift', () => {
  it('accepts exactly the expected tests', () => {
    expect(listingProblems(['US-DEV-05/AC1'], ['US-DEV-05/AC1: Works'])).toEqual([]);
  });

  it('reports missing, extra, repeated and untitled tests', () => {
    expect(listingProblems(['US-DEV-05/AC1', 'US-DEV-05/AC2'], ['US-DEV-05/AC1: a', 'US-DEV-05/AC1: a', 'US-DEV-07/AC1: b', 'loose']))
      .toEqual([
        'test "loose" is not titled US-XXX-NN/ACn: <criterion>',
        'US-DEV-05/AC1 runs 2 times',
        'US-DEV-05/AC2 is in the catalogue but no spec runs it',
        'US-DEV-07/AC1 runs but the catalogue does not list it as auto or known-gap',
      ]);
  });
});

describe('the committed catalogue', () => {
  it('loads and is internally consistent', () => {
    expect(loadCatalog().length).toBeGreaterThan(0);
  });
});
