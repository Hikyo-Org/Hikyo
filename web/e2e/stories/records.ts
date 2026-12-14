import { existsSync, mkdirSync, readFileSync, renameSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { z } from 'zod';

import { readStorySeed } from '../fixtures/instance.ts';

/** The record cache of assero contract section 6: `{ schema: 1, records: { key: id } }`. Ids only. */
const zCache = z.object({ schema: z.literal(1), records: z.record(z.string(), z.string()) }).strict();

/**
 * Playwright restarts the worker after every failed test and re-runs `beforeAll`, so story setup
 * must find what an earlier worker created. The cached id is the only thing remembered: `find`
 * confirms through the API that it still exists, else `create` runs. The write-back is atomic and
 * only happens when the id changed.
 */
// shortcut: local helper until @assero/playwright is published on npm; then replace with it.
export async function ensureRecord(
  path: string,
  key: string,
  find: (cached: string | undefined) => Promise<string | undefined>,
  create: () => Promise<string>,
): Promise<string> {
  const cache = existsSync(path)
    ? zCache.parse(JSON.parse(readFileSync(path, 'utf8')))
    : { schema: 1 as const, records: {} };
  const cached = cache.records[key];
  const id = (await find(cached)) ?? (await create());
  if (id === cached) return id;
  cache.records[key] = id;
  mkdirSync(dirname(path), { recursive: true });
  const tmp = `${path}.${String(process.pid)}.tmp`;
  writeFileSync(tmp, JSON.stringify(cache), { mode: 0o600 });
  renameSync(tmp, path);
  return id;
}

/**
 * `$ASSERO_CACHE` under `assero run`, else a file in this run's instance directory (the
 * harness removes it at teardown, so a fresh database never meets stale ids).
 */
export function recordCachePath(): string {
  return process.env['ASSERO_CACHE'] ?? join(dirname(readStorySeed().cliSocket), 'records.json');
}
