import { createServer } from 'node:net';

import { afterEach, expect, test } from 'vitest';

import { freePort, storybookPort, suitePort } from './storybook-port.ts';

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
