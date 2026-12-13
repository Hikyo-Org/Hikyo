import { mkdtempSync, readFileSync, readdirSync, rmSync, statSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { z } from 'zod';

import { ensureRecord } from './records.ts';

const read = (file: string) =>
  z.object({ schema: z.literal(1), records: z.record(z.string(), z.string()) }).parse(JSON.parse(readFileSync(file, 'utf8')));

describe('ensureRecord', () => {
  let dir: string;
  let path: string;
  beforeEach(() => {
    dir = mkdtempSync(join(tmpdir(), 'records-test-'));
    path = join(dir, 'nested', 'cache.json');
  });
  afterEach(() => rmSync(dir, { recursive: true, force: true }));

  it('creates and caches an id on a miss, leaving no temporary file', async () => {
    const create = vi.fn(() => Promise.resolve('id-1'));
    expect(await ensureRecord(path, 'k', () => Promise.resolve(undefined), create)).toBe('id-1');
    expect(read(path)).toEqual({ schema: 1, records: { k: 'id-1' } });
    expect(readdirSync(join(dir, 'nested'))).toEqual(['cache.json']);
  });

  it('reuses a cached id the find confirms, without creating or rewriting', async () => {
    await ensureRecord(path, 'k', () => Promise.resolve(undefined), () => Promise.resolve('id-1'));
    const before = statSync(path).mtimeMs;
    const create = vi.fn(() => Promise.resolve('never'));
    const find = vi.fn((cached: string | undefined) => Promise.resolve(cached));
    expect(await ensureRecord(path, 'k', find, create)).toBe('id-1');
    expect(find).toHaveBeenCalledWith('id-1');
    expect(create).not.toHaveBeenCalled();
    expect(statSync(path).mtimeMs).toBe(before);
  });

  it('recreates a stale id and writes the new one back', async () => {
    await ensureRecord(path, 'k', () => Promise.resolve(undefined), () => Promise.resolve('old'));
    const id = await ensureRecord(path, 'k', () => Promise.resolve(undefined), () => Promise.resolve('new'));
    expect(id).toBe('new');
    expect(read(path).records).toEqual({ k: 'new' });
  });

  it('keeps other keys when one changes', async () => {
    await ensureRecord(path, 'a', () => Promise.resolve(undefined), () => Promise.resolve('1'));
    await ensureRecord(path, 'b', () => Promise.resolve(undefined), () => Promise.resolve('2'));
    expect(read(path).records).toEqual({ a: '1', b: '2' });
  });
});
