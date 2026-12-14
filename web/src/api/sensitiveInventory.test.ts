import { createHash } from 'node:crypto';
import { readFileSync, readdirSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { expect, it } from 'vitest';

import reviewed from './sensitiveInventory.json';

// Intentionally conservative: every mutation-capable source module is reviewed
// in full, including imported aliases and hand-built cache access. A new module
// or any edit needs an explicit sensitivity review before this pin is refreshed.
// useSensitiveState is in the set because holding the plaintext is the same
// review as sending it: a presentational atom that owns a password field
// (ui/auth/LoginForm) must not drift without one.
// Focus-remasking owns plaintext lifetime even without a mutation API.
const mutationCapability = /\b(?:useMutation|useSensitiveMutation|useSensitiveState|useMutationState|MutationObserver|MutationCache|getMutationCache|useRemaskOnFocusLoss)\b/;
const sourceRoot = fileURLToPath(new URL('../', import.meta.url));
function inventory(root: string, prefix = ''): Record<string, string> {
  const result: Record<string, string> = {};
  for (const entry of readdirSync(root, { withFileTypes: true })) {
    const file = `${prefix}${entry.name}`;
    if (entry.isDirectory()) Object.assign(result, inventory(`${root}/${entry.name}`, `${file}/`));
    else if (/\.tsx?$/.test(entry.name) && !/\.(?:test|d)\.tsx?$/.test(entry.name)) {
      const source = readFileSync(`${root}/${entry.name}`, 'utf8');
      if (mutationCapability.test(source)) result[file] = createHash('sha256').update(source).digest('hex');
    }
  }
  return result;
}

it('requires reviewed sensitivity inventory for every mutation-capable source', () => {
  expect(inventory(sourceRoot)).toEqual(reviewed.sources);
});
// A file's note is its `notes` entry, or for pins reviewed before that map, a
// mention by path in the `review` history. An empty entry is refused either way.
function unnoted(sources: Record<string, string>, notes: Record<string, string>, review: string): string[] {
  return Object.keys(sources).filter((file) => (notes[file] ?? (review.includes(file) ? review : '')).trim() === '');
}

it('requires a review note for every pinned source', () => {
  expect(unnoted(reviewed.sources, reviewed.notes, reviewed.review)).toEqual([]);
});
it('refuses a pin whose review note is missing or empty', () => {
  const sources = { 'a.ts': 'h', 'b.ts': 'h', 'c.ts': 'h', 'd.ts': 'h' };
  expect(unnoted(sources, { 'a.ts': 'Reads metadata.', 'b.ts': ' ' }, 'b.ts and c.ts were reviewed.')).toEqual(['b.ts', 'd.ts']);
});
it('detects imported aliases and direct cache construction as requiring review', () => {
  for (const source of [
    "import { useMutation as save } from '@tanstack/react-query'",
    "const start = useSensitiveMutation({ mutationFn })",
    "const [password, setPassword] = useSensitiveState('')",
    'queries.getMutationCache().build(queries, options)',
    'new MutationObserver(queries, options)',
    'new MutationCache()',
    'export function useRemaskOnFocusLoss(remask) {}',
  ]) expect(mutationCapability.test(source)).toBe(true);
});
