import { readdirSync, readFileSync } from 'node:fs';
import { basename, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { parse } from 'yaml';
import { z } from 'zod';

export const STORIES_DIR = fileURLToPath(new URL('.', import.meta.url));

const criterionId = z.string().regex(/^AC\d+$/, 'criterion ids look like AC1');
const base = { id: criterionId, text: z.string().min(1) };

/** `todo` is a draft-only placeholder; the other three are what an active story may carry. */
export const zCriterion = z.discriminatedUnion('mode', [
  z.strictObject({ ...base, mode: z.literal('auto') }),
  z.strictObject({ ...base, mode: z.literal('manual'), reason: z.string().min(1) }),
  z.strictObject({ ...base, mode: z.literal('known-gap'), issue: z.number().int().positive() }),
  z.strictObject({ ...base, mode: z.literal('todo') }),
]);
export type Criterion = z.infer<typeof zCriterion>;

/** Where a story's user meets the product. Executable stories drive only web, cli and api; the rest are documented journeys. */
export const SURFACES = ['web', 'cli', 'api', 'mcp', 'operator', 'compose', 'install', 'desktop'] as const;

/** The one deployment the suite provisions for itself; storyward.yaml declares the same name. */
export const TARGETS = ['dev'] as const;

export const zFrontMatter = z.strictObject({
  id: z.string().regex(/^US-[A-Z]+-\d{2}$/, 'story ids look like US-DEV-05'),
  title: z.string().min(1),
  persona: z.string().min(1),
  priority: z.enum(['P0', 'P1', 'P2']),
  status: z.enum(['draft', 'active']),
  surfaces: z.array(z.enum(SURFACES)).min(1),
  targets: z.array(z.enum(TARGETS)).min(1),
  criteria: z.array(zCriterion).min(1),
}).superRefine((story, context) => {
  const seen = new Set<string>();
  for (const [index, criterion] of story.criteria.entries()) {
    if (seen.has(criterion.id)) {
      context.addIssue({ code: 'custom', path: ['criteria', index, 'id'], message: `duplicate criterion ${criterion.id}` });
    }
    seen.add(criterion.id);
    if (story.status === 'active' && criterion.mode === 'todo') {
      context.addIssue({ code: 'custom', path: ['criteria', index, 'mode'], message: 'todo is only allowed in draft stories' });
    }
  }
});
export type FrontMatter = z.infer<typeof zFrontMatter>;

export type Story = { file: string; front: FrontMatter; body: string };

const STORY_FILE = /^US-[A-Z]+-\d{2}-.+\.md$/;
const SLUG = /^[a-z0-9]+(-[a-z0-9]+)*$/;

/** Split `---`-fenced YAML front matter from the Markdown body and validate it. */
export function parseStory(file: string, source: string): Story {
  const match = /^---\n([\s\S]*?)\n---\n([\s\S]*)$/.exec(source);
  if (match === null) throw new Error(`${file}: missing YAML front matter fenced by ---`);
  const front = zFrontMatter.safeParse(parse(match[1] ?? ''));
  if (!front.success) {
    throw new Error(`${file}: ${front.error.issues.map((i) => `${i.path.join('.')}: ${i.message}`).join('; ')}`);
  }
  const body = (match[2] ?? '').trim();
  if (body === '') throw new Error(`${file}: the story statement is empty`);
  const stem = basename(file, '.md');
  const slug = stem.startsWith(`${front.data.id}-`) ? stem.slice(front.data.id.length + 1) : '';
  if (!SLUG.test(slug)) throw new Error(`${file}: the file name must be ${front.data.id}-<kebab-slug>.md`);
  return { file, front: front.data, body };
}

/** Problems that need the whole directory: unique ids and the story/spec pairing. */
export function catalogProblems(stories: readonly Story[], files: readonly string[]): string[] {
  const problems: string[] = [];
  const ids = new Set<string>();
  for (const { front, file } of stories) {
    if (ids.has(front.id)) problems.push(`${file}: duplicate story id ${front.id}`);
    ids.add(front.id);
  }
  for (const f of files.filter((name) => name.endsWith('.md') && name !== 'README.md' && !STORY_FILE.test(name))) {
    problems.push(`${f}: a story file is named US-<AREA>-NN-<kebab-slug>.md`);
  }
  const specs = new Set(files.filter((f) => f.endsWith('.spec.ts')).map((f) => f.slice(0, -'.spec.ts'.length)));
  for (const { front, file } of stories) {
    const stem = basename(file, '.md');
    const runs = front.criteria.some((c) => c.mode === 'auto' || c.mode === 'known-gap');
    if (front.status === 'active' && runs && !specs.has(stem)) problems.push(`${file}: active story has no ${stem}.spec.ts`);
    if (front.status === 'draft' && specs.has(stem)) problems.push(`${file}: draft stories do not run, remove ${stem}.spec.ts`);
    specs.delete(stem);
  }
  for (const orphan of specs) problems.push(`${orphan}.spec.ts has no story ${orphan}.md`);
  return problems;
}

/** Criteria a run must execute exactly once: auto and known-gap criteria of active stories. */
export function expectedCriteria(stories: readonly Story[]): string[] {
  return stories.filter((s) => s.front.status === 'active').flatMap((s) =>
    s.front.criteria.filter((c) => c.mode === 'auto' || c.mode === 'known-gap').map((c) => `${s.front.id}/${c.id}`));
}

export function loadCatalog(dir = STORIES_DIR): Story[] {
  const files = readdirSync(dir);
  const stories = files.filter((f) => STORY_FILE.test(f)).sort()
    .map((f) => parseStory(f, readFileSync(join(dir, f), 'utf8')));
  const problems = catalogProblems(stories, files);
  if (problems.length > 0) throw new Error(`the story catalogue is inconsistent:\n  - ${problems.join('\n  - ')}`);
  return stories;
}

export function loadStory(id: string, dir = STORIES_DIR): Story {
  const found = loadCatalog(dir).find((s) => s.front.id === id);
  if (found === undefined) throw new Error(`no story ${id} in ${dir}`);
  return found;
}

type RunnableCriterion = Extract<Criterion, { mode: 'auto' | 'known-gap' }>;

/** The catalogue criterion a spec may attach a test to; throws for an unknown, manual, todo or already declared one (`declared` holds full keys). */
export function runnableCriterion(front: FrontMatter, acId: string, declared: ReadonlySet<string>): RunnableCriterion {
  const criterion = front.criteria.find((c) => c.id === acId);
  if (criterion === undefined) throw new Error(`${front.id} has no criterion ${acId}`);
  if (criterion.mode !== 'auto' && criterion.mode !== 'known-gap') {
    throw new Error(`${front.id}/${acId} is ${criterion.mode}, so it has no test`);
  }
  if (declared.has(`${front.id}/${acId}`)) throw new Error(`${front.id}/${acId} is declared twice`);
  return criterion;
}

const TITLE = /^(US-[A-Z]+-\d{2}\/AC\d+): /;

/** Compare the tests Playwright lists with the criteria the catalogue says must run, each exactly once. */
export function listingProblems(expected: readonly string[], titles: readonly string[]): string[] {
  const counts = new Map<string, number>();
  const problems: string[] = [];
  for (const title of titles) {
    const key = TITLE.exec(title)?.[1];
    if (key === undefined) problems.push(`test "${title}" is not titled US-XXX-NN/ACn: <criterion>`);
    else counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  for (const key of expected) {
    const n = counts.get(key) ?? 0;
    if (n === 0) problems.push(`${key} is in the catalogue but no spec runs it`);
    if (n > 1) problems.push(`${key} runs ${String(n)} times`);
  }
  for (const key of counts.keys()) {
    if (!expected.includes(key)) problems.push(`${key} runs but the catalogue does not list it as auto or known-gap`);
  }
  return problems;
}

/**
 * Under `storyward run` the core judges a known gap from the test's own failure
 * (contract §3: tests never invert their result). Standalone, the test inverts itself.
 */
export function invertsKnownGap(env: Readonly<Record<string, string | undefined>>): boolean {
  return env['STORYWARD_RUN_ID'] === undefined;
}
