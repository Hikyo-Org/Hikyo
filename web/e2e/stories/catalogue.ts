import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { parse } from 'yaml';
import { z } from 'zod';

/** The story format: this schema is its definition (see README.md, "Story file"). */
const zCriterionFields = { id: z.string().regex(/^AC\d+$/), text: z.string().min(1) };

export const zCriterion = z.discriminatedUnion('mode', [
  z.strictObject({ ...zCriterionFields, mode: z.literal('auto') }),
  z.strictObject({ ...zCriterionFields, mode: z.literal('known-gap'), issue: z.number().int().positive() }),
  z.strictObject({ ...zCriterionFields, mode: z.literal('manual'), reason: z.string().min(1) }),
  z.strictObject({ ...zCriterionFields, mode: z.literal('todo') }),
]);

export const zStory = z
  .strictObject({
    id: z.string().regex(/^US-[A-Z]+-\d{2}$/),
    title: z.string().min(1),
    persona: z.string().min(1),
    priority: z.enum(['P0', 'P1', 'P2']),
    status: z.enum(['draft', 'active']),
    surfaces: z.array(z.enum(['web', 'cli', 'api', 'mcp', 'operator', 'compose', 'install', 'desktop'])).min(1),
    // The suite provisions one instance for itself; there is no other deployment to target.
    targets: z.array(z.literal('dev')).min(1),
    criteria: z.array(zCriterion).min(1),
  })
  .superRefine((story, ctx) => {
    const seen = new Set<string>();
    for (const c of story.criteria) {
      if (seen.has(c.id)) ctx.addIssue({ code: 'custom', message: `criterion ${c.id} is listed twice` });
      seen.add(c.id);
      if (story.status === 'active' && c.mode === 'todo') ctx.addIssue({ code: 'custom', message: `${c.id} is todo in an active story` });
    }
  });

export type CatalogueStory = z.infer<typeof zStory> & { file: string };
export type Criterion = z.infer<typeof zCriterion>;

/** Only these criteria have a test: `auto` and `known-gap` ones of an `active` story. */
export const isRunnable = (story: CatalogueStory, c: Criterion): boolean =>
  story.status === 'active' && (c.mode === 'auto' || c.mode === 'known-gap');

/** Parses one story file; `file` is its base name, which must start with the story id. */
export function parseStory(file: string, text: string): CatalogueStory {
  const match = /^---\r?\n([\s\S]*?)\r?\n---(?:\r?\n|$)/.exec(text);
  if (match?.[1] === undefined) throw new Error(`${file}: no YAML front matter between --- lines`);
  const parsed = zStory.safeParse(parse(match[1]));
  if (!parsed.success) throw new Error(`${file}: ${z.prettifyError(parsed.error)}`);
  if (!file.startsWith(`${parsed.data.id}-`)) throw new Error(`${file}: the file name must start with ${parsed.data.id}-`);
  return { ...parsed.data, file };
}

export const STORIES_DIR = import.meta.dirname;

/** Every `US-*.md` story in `dir`, sorted by file name. */
export function loadCatalogue(dir = STORIES_DIR): CatalogueStory[] {
  const stories = readdirSync(dir)
    .filter((f) => f.startsWith('US-') && f.endsWith('.md'))
    .sort()
    .map((f) => parseStory(f, readFileSync(join(dir, f), 'utf8')));
  const ids = stories.map((s) => s.id);
  const reused = ids.filter((id, i) => ids.indexOf(id) !== i);
  if (reused.length > 0) throw new Error(`story ids used by more than one file: ${reused.join(', ')}`);
  return stories;
}

type Entry = { story: CatalogueStory; criterion: Criterion };
let byKey: Map<string, Entry> | undefined;

/** The story and criterion for a key such as `US-DEV-05/AC2`, from the catalogue beside this module. */
export function criterionByKey(key: string): Entry | undefined {
  byKey ??= new Map(loadCatalogue().flatMap((story) =>
    story.criteria.map((criterion): [string, Entry] => [`${story.id}/${criterion.id}`, { story, criterion }])));
  return byKey.get(key);
}
