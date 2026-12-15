import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, expect, test } from 'vitest';

import { captureOutput } from './server-output.ts';

const directories: string[] = [];
afterEach(() => {
  for (const directory of directories.splice(0)) rmSync(directory, { recursive: true, force: true });
});
const scratch = (): string => {
  const directory = mkdtempSync(join(tmpdir(), 'server-output-'));
  directories.push(directory);
  return directory;
};
const settle = (): Promise<void> => new Promise((resolve) => setTimeout(resolve, 50));

test('writes everything to the log and keeps the tail', async () => {
  const path = join(scratch(), 'nested', 'server.log');
  const capture = captureOutput(path);
  capture.keep(Buffer.from('one\n'));
  capture.keep(Buffer.from('two\n'));
  await settle();
  expect(readFileSync(path, 'utf8')).toBe('one\ntwo\n');
  expect(capture.lastOutput()).toBe('one\ntwo\n');
  expect(capture.logAvailable()).toBe(true);
});

test('survives a log directory that cannot be created', async () => {
  const blocker = join(scratch(), 'file');
  writeFileSync(blocker, '');
  const capture = captureOutput(join(blocker, 'server.log'));
  expect(capture.logAvailable()).toBe(false);
  capture.keep(Buffer.from('still kept\n'));
  expect(capture.lastOutput()).toBe('still kept\n');
});

test('survives a log file that fails to open or write', async () => {
  // The path is an existing directory, so the open fails asynchronously.
  const capture = captureOutput(scratch());
  capture.keep(Buffer.from('before\n'));
  await settle();
  capture.keep(Buffer.from('after\n'));
  expect(capture.logAvailable()).toBe(false);
  expect(capture.lastOutput()).toBe('before\nafter\n');
});

test('drops the oldest chunks once the tail exceeds 64 KiB', () => {
  const capture = captureOutput(join(scratch(), 'server.log'));
  capture.keep(Buffer.alloc(40 * 1024, 'a'));
  capture.keep(Buffer.alloc(40 * 1024, 'b'));
  capture.keep(Buffer.from('end'));
  const tail = capture.lastOutput();
  expect(tail.length).toBeLessThanOrEqual(64 * 1024);
  expect(tail.startsWith('b')).toBe(true);
  expect(tail.endsWith('end')).toBe(true);
});
