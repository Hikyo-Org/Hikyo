import { readdirSync } from 'node:fs';
import { describe, expect, it } from 'vitest';

// The one catalogue rule `assero check` lacks: it pairs keys with tests but not spec file names with story files.
describe('spec files', () => {
  it('are named after the story file they test', () => {
    const files = readdirSync(import.meta.dirname);
    const stories = new Set(files.filter((f) => f.endsWith('.md')).map((f) => f.slice(0, -'.md'.length)));
    const orphans = files.filter((f) => f.endsWith('.spec.ts') && !stories.has(f.slice(0, -'.spec.ts'.length)));
    expect(orphans).toEqual([]);
  });
});
