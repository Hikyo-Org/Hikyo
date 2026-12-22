import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { Writable } from 'node:stream';
import { afterEach, expect, test } from 'vitest';

import { captureOutput, serverLogName } from './server-output.ts';

const directories: string[] = [];
afterEach(() => {
  for (const directory of directories.splice(0)) rmSync(directory, { recursive: true, force: true });
});
const scratch = (): string => {
  const directory = mkdtempSync(join(tmpdir(), 'server-output-'));
  directories.push(directory);
  return directory;
};

test('writes everything to the log and keeps the tail', async () => {
  const path = join(scratch(), 'nested', 'server.log');
  const capture = captureOutput(path);
  capture.keep(Buffer.from('one\n'));
  capture.keep(Buffer.from('two\n'));
  await capture.close();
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
  await capture.close();
  capture.keep(Buffer.from('after\n'));
  expect(capture.logAvailable()).toBe(false);
  expect(capture.lastOutput()).toBe('before\nafter\n');
});

test('trims only the bytes over 64 KiB from the oldest chunk', async () => {
  const capture = captureOutput(join(scratch(), 'server.log'));
  try {
    capture.keep(Buffer.alloc(40 * 1024, 'a'));
    capture.keep(Buffer.alloc(40 * 1024, 'b'));
    capture.keep(Buffer.from('end'));
    // 64 KiB = 24,573 trailing 'a' + 40 KiB of 'b' + 'end'; the first chunk is cut, not dropped.
    expect(capture.lastOutput()).toBe('a'.repeat(64 * 1024 - 40 * 1024 - 3) + 'b'.repeat(40 * 1024) + 'end');
  } finally {
    await capture.close();
  }
});

/** A writer that completes a write only when the test says so. */
function slowWriter(): { stream: Writable; written: string[]; release: () => void } {
  const written: string[] = [];
  const pending: Array<() => void> = [];
  const stream = new Writable({
    highWaterMark: 4,
    write(chunk: Buffer, _encoding, callback) {
      written.push(chunk.toString());
      pending.push(callback);
    },
  });
  return { stream, written, release: () => pending.splice(0).forEach((callback) => callback()) };
}

test('drops chunks while the writer is blocked, then records how many', async () => {
  const slow = slowWriter();
  const capture = captureOutput(join(scratch(), 'server.log'), () => slow.stream);
  capture.keep(Buffer.from('aaaaaa')); // above the high-water mark: blocks
  capture.keep(Buffer.from('bbb'));
  capture.keep(Buffer.from('cc'));
  expect(slow.written).toEqual(['aaaaaa']);
  const tick = (): Promise<void> => new Promise((resolve) => setImmediate(resolve));
  slow.release();
  await tick(); // drain is emitted on a later tick
  expect(slow.written).toEqual(['aaaaaa', '[log truncated: 5 bytes dropped under backpressure]\n']);
  capture.keep(Buffer.from('dd')); // the marker write itself blocked, so this is dropped too
  slow.release();
  await tick();
  expect(slow.written.at(-1)).toBe('[log truncated: 2 bytes dropped under backpressure]\n');
  slow.release();
  await tick();
  capture.keep(Buffer.from('ee'));
  expect(slow.written.at(-1)).toBe('ee');
  expect(capture.lastOutput()).toBe('aaaaaabbbccddee');
});

test('close() while blocked flushes the marker and resolves after the stream closes', async () => {
  const slow = slowWriter();
  const capture = captureOutput(join(scratch(), 'server.log'), () => slow.stream);
  capture.keep(Buffer.from('aaaaaa'));
  capture.keep(Buffer.from('lost'));
  const tick = (): Promise<void> => new Promise((resolve) => setImmediate(resolve));
  let settled = false;
  const closed = capture.close().then(() => { settled = true; });
  await tick();
  expect(settled).toBe(false); // the first write is still held
  slow.release();
  await tick(); // the marker write follows the first and is now held
  expect(settled).toBe(false);
  expect(slow.stream.closed).toBe(false);
  slow.release();
  await closed;
  expect(slow.stream.closed).toBe(true);
  expect(slow.written).toEqual(['aaaaaa', '[log truncated: 4 bytes dropped under backpressure]\n']);
});

test('names the log per spawned process, so a reused port never shares a file', () => {
  expect(serverLogName(28795, 101)).not.toBe(serverLogName(28795, 102));
  expect(serverLogName(28795, 101)).toMatch(/^server-.*\.log$/); // the CI upload glob is server-*.log
});
