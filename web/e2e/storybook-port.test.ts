import { execFileSync } from 'node:child_process';
import { createServer } from 'node:net';

import { afterEach, expect, test } from 'vitest';

import { freePort, shellArgument, storybookPort, suitePort, suitePortBlock } from './storybook-port.ts';

afterEach(() => {
  delete process.env['HIKYO_STORYBOOK_PORT'];
});

test('a second run gets a different port while the first is still serving', async () => {
  const first = await storybookPort();
  const server = createServer();
  await new Promise<void>((resolve) => server.listen(first, '127.0.0.1', resolve));
  try {
    delete process.env['HIKYO_STORYBOOK_PORT'];
    const second = await storybookPort();
    expect(second).not.toBe(first);
    expect(process.env['HIKYO_STORYBOOK_PORT']).toBe(String(second));
  } finally {
    await new Promise((resolve) => server.close(resolve));
  }
});

test('workers reuse the chosen port, and a pinned value is validated', async () => {
  const port = await storybookPort();
  expect(await storybookPort()).toBe(port);
  expect(await freePort()).toBeGreaterThan(0);
  process.env['HIKYO_STORYBOOK_PORT'] = 'nope';
  await expect(storybookPort()).rejects.toThrow('HIKYO_STORYBOOK_PORT');
});

test('a second server of one run never repeats the first port', async () => {
  const first = await suitePort('HIKYO_TEST_A');
  const second = await suitePort('HIKYO_TEST_B', [first]);
  expect(second).not.toBe(first);
  // A pin equal to the excluded port fails fast, both when pinned twice and when the free pick was pinned.
  process.env['HIKYO_TEST_C'] = String(first);
  await expect(suitePort('HIKYO_TEST_C', [first])).rejects.toThrow('duplicates');
  for (const name of ['HIKYO_TEST_A', 'HIKYO_TEST_B', 'HIKYO_TEST_C']) delete process.env[name];
});

test('a port block is free, and workers reuse it', async () => {
  const base = await suitePortBlock('HIKYO_TEST_BLOCK', 20);
  expect(await suitePortBlock('HIKYO_TEST_BLOCK', 20)).toBe(base);
  const server = createServer();
  await new Promise<void>((resolve) => server.listen(base + 19, '127.0.0.1', resolve));
  try {
    delete process.env['HIKYO_TEST_BLOCK'];
    const next = await suitePortBlock('HIKYO_TEST_BLOCK', 20);
    // Only the held port matters: a block just below `base` is valid and does not contain it.
    expect(next < base || next > base + 19).toBe(true);
  } finally {
    await new Promise((resolve) => server.close(resolve));
    delete process.env['HIKYO_TEST_BLOCK'];
  }
});

test('a pinned port block must fit the port range', async () => {
  for (const bad of ['', 'abc', '8080.5', '0', '65530']) {
    process.env['HIKYO_TEST_BAD_BLOCK'] = bad;
    await expect(suitePortBlock('HIKYO_TEST_BAD_BLOCK', 20)).rejects.toThrow('HIKYO_TEST_BAD_BLOCK');
  }
  delete process.env['HIKYO_TEST_BAD_BLOCK'];
});

test('shellArgument keeps a path with spaces and quotes as one shell word', () => {
  const path = "/tmp/a dir/it's";
  const out = execFileSync('/bin/sh', ['-c', `printf %s ${shellArgument(path)}`], { encoding: 'utf8' });
  expect(out).toBe(path);
});
