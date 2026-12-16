import { existsSync, mkdirSync, readFileSync, renameSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import {
  expect,
  test as base,
  type PlaywrightTestArgs,
  type PlaywrightTestOptions,
  type PlaywrightWorkerArgs,
  type PlaywrightWorkerOptions,
  type TestInfo,
} from '@playwright/test';
import { z } from 'zod';

import { criterionByKey, isRunnable } from './catalogue.ts';

export { expect };

/** What a criterion body uses besides Playwright's own fixtures. */
export type Story = {
  /** When `cond` is false the environment lacks a prerequisite that is not a defect: the criterion skips as `assumption-unmet`. */
  assume(cond: boolean, reason: string): void;
  /** The environment should support this check but cannot: the criterion fails as `blocked`. */
  blocked(reason: string): never;
};

/**
 * Expensive setup that survives worker restarts (Playwright restarts the worker after an unexpected
 * failure and runs `beforeAll` again): `setup` runs only when the run's cache holds no id for `key`
 * that `stillValid` confirms (by default any cached id is valid). Store ids, never credentials.
 */
export type SetupOnce = (key: string, setup: () => Promise<string>, stillValid?: (cached: string) => Promise<boolean>) => Promise<string>;

const zCache = z.record(z.string(), z.string());

function setupOnceIn(path: string): SetupOnce {
  return async (key, setup, stillValid) => {
    const cache = existsSync(path) ? zCache.parse(JSON.parse(readFileSync(path, 'utf8'))) : {};
    const cached = cache[key];
    if (cached !== undefined && (stillValid === undefined || (await stillValid(cached)))) return cached;
    const id = await setup();
    cache[key] = id;
    mkdirSync(dirname(path), { recursive: true });
    const tmp = `${path}.${String(process.pid)}.tmp`;
    writeFileSync(tmp, JSON.stringify(cache), { mode: 0o600 });
    renameSync(tmp, path);
    return id;
  };
}

const note = (testInfo: TestInfo, type: string): string | undefined => testInfo.annotations.find((a) => a.type === type)?.description;

/** A file per story, because a restarted worker forgets memory: a failed critical criterion leaves the rest of its story unreached. */
const notReachedMarker = (testInfo: TestInfo): string =>
  join(testInfo.project.outputDir, 'not-reached', testInfo.title.split('/')[0] ?? testInfo.title);

type StoryFixtures = { story: Story; verdict: undefined };
type WorkerFixtures = { setupOnce: SetupOnce };

export const test = base.extend<StoryFixtures, WorkerFixtures>({
  setupOnce: [
    async ({}, use, workerInfo) => {
      // The output directory is emptied at the start of every run, so the cache never outlives its database.
      await use(setupOnceIn(process.env['HIKYO_STORIES_CACHE'] || join(workerInfo.project.outputDir, 'setup-cache.json')));
    },
    { scope: 'worker' },
  ],
  story: async ({}, use, testInfo) => {
    await use({
      assume: (cond, reason) => {
        if (cond) return;
        testInfo.annotations.push({ type: 'assumption-unmet', description: reason });
        testInfo.skip(true, reason);
      },
      blocked: (reason) => {
        testInfo.annotations.push({ type: 'blocked', description: reason });
        throw new Error(`blocked: ${reason}`);
      },
    });
  },
  // Settles each criterion once its body and fixtures are done, so the test status is final.
  verdict: [
    async ({}, use, testInfo) => {
      const marker = notReachedMarker(testInfo);
      if (existsSync(marker)) {
        const cause = readFileSync(marker, 'utf8');
        testInfo.annotations.push({ type: 'not-reached', description: cause });
        testInfo.skip(true, `not reached: ${cause}`);
      }
      await use(undefined);
      const gap = note(testInfo, 'known-gap');
      if (gap !== undefined) {
        // Only a failure naming the gap is the expected one; anything else (setup, a timeout) stays a failure.
        const named = new RegExp(`known gap ${gap}\\b`);
        if (testInfo.status === 'passed' || (testInfo.status === 'failed' && testInfo.errors.some((e) => named.test(e.message ?? '')))) testInfo.fail();
      }
      const unexpected = testInfo.status !== 'passed' && testInfo.status !== 'skipped' && testInfo.status !== testInfo.expectedStatus;
      if (unexpected && testInfo.annotations.some((a) => a.type === 'critical')) {
        mkdirSync(dirname(marker), { recursive: true });
        writeFileSync(marker, `${testInfo.title} failed`);
      }
    },
    { auto: true },
  ],
});

type Body = (
  args: PlaywrightTestArgs & PlaywrightTestOptions & PlaywrightWorkerArgs & PlaywrightWorkerOptions & StoryFixtures & WorkerFixtures,
  testInfo: TestInfo,
) => Promise<void> | void;

/**
 * Registers the test for one catalogue criterion, titled with its key, e.g.
 * `criterion('US-DEV-05/AC2', async ({ page, story }) => ...)`. Write the key literally: the
 * catalogue check scans spec sources for it. A `known-gap` criterion is expected to fail with
 * `known gap #<issue>` in its message; when it passes the run fails (flip it to `auto`).
 */
export function criterion(key: string, body: Body): void;
export function criterion(key: string, options: { critical?: boolean }, body: Body): void;
export function criterion(key: string, a: Body | { critical?: boolean }, b?: Body): void {
  const body = typeof a === 'function' ? a : b;
  if (body === undefined) throw new Error(`${key}: criterion(key, options?, body) needs a body`);
  const critical = typeof a === 'function' ? false : a.critical === true;
  const found = criterionByKey(key);
  if (found === undefined) throw new Error(`${key} is not in the story catalogue`);
  if (!isRunnable(found.story, found.criterion)) {
    throw new Error(`${key} is ${found.criterion.mode} in a ${found.story.status} story; only auto and known-gap criteria of active stories run`);
  }
  const annotation = [
    ...(found.criterion.mode === 'known-gap' ? [{ type: 'known-gap', description: `#${String(found.criterion.issue)}` }] : []),
    ...(critical ? [{ type: 'critical' }] : []),
  ];
  test(key, { annotation }, body);
}
