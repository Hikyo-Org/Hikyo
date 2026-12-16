import { existsSync, mkdirSync, readFileSync, renameSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import {
  expect,
  test as base,
  type PlaywrightTestArgs,
  type PlaywrightWorkerArgs,
  type TestInfo,
} from '@playwright/test';
import { z } from 'zod';

import { criterionByKey, isRunnable } from './catalogue.ts';
import { gapFixedMessage, gapOutcome } from './verdict.ts';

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

/** A file per story, because a restarted worker forgets memory: a failed critical criterion leaves the rest of its story unreached. */
const notReachedMarker = (testInfo: TestInfo): string =>
  join(testInfo.project.outputDir, 'not-reached', testInfo.title.split('/')[0] ?? testInfo.title);

type StoryFixtures = { story: Story };
type WorkerFixtures = { setupOnce: SetupOnce };

export const test = base.extend<StoryFixtures, WorkerFixtures>({
  setupOnce: [
    async ({}, use, workerInfo) => {
      // The output directory is emptied at the start of every run, so the cache never outlives its database.
      await use(setupOnceIn(join(workerInfo.project.outputDir, 'setup-cache.json')));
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
});

/** The fixtures a criterion body can use. */
type Body = (
  args: Pick<PlaywrightTestArgs, 'page' | 'context'> & Pick<PlaywrightWorkerArgs, 'browser'> & StoryFixtures & WorkerFixtures,
  testInfo: TestInfo,
) => Promise<void> | void;

/**
 * Registers the test for one catalogue criterion, titled with its key, e.g.
 * `criterion('US-DEV-05/AC2', async ({ page, story }) => ...)`. A `known-gap` criterion's body must
 * throw an error with `known gap #<issue>` in its message: the test then passes as `gap-open`; when the
 * body completes, the test fails as `gap-fixed` (flip it to `auto`). Hooks and fixtures are outside
 * the body, so their errors fail the test and are never taken for the gap.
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
  const issue = found.criterion.mode === 'known-gap' ? found.criterion.issue : undefined;
  // Playwright sets up the fixtures a test function destructures, so the wrapper sets up all of `Body`'s.
  test(key, { annotation }, async ({ page, context, browser, story, setupOnce }, testInfo) => {
    const marker = notReachedMarker(testInfo);
    if (existsSync(marker)) {
      const cause = readFileSync(marker, 'utf8');
      testInfo.annotations.push({ type: 'not-reached', description: cause });
      test.skip(true, `not reached: ${cause}`);
    }
    try {
      await settle(key, issue, testInfo, () => body({ page, context, browser, story, setupOnce }, testInfo));
    } catch (error) {
      // A skip (story.assume, test.skip) also throws; it sets the expected status to skipped first.
      if (critical && testInfo.expectedStatus !== 'skipped') {
        mkdirSync(dirname(marker), { recursive: true });
        writeFileSync(marker, `${key} failed`);
      }
      throw error;
    }
  });
}

/** Runs a body; for a known gap (`issue` set) an error naming it is the expected outcome and completing is a failure. */
async function settle(key: string, issue: number | undefined, testInfo: TestInfo, run: () => Promise<void> | void): Promise<void> {
  if (issue === undefined) return run();
  let thrown: { error: unknown } | undefined;
  try {
    await run();
  } catch (error) {
    thrown = { error };
  }
  const outcome = gapOutcome(issue, thrown);
  if (outcome === 'gap-open') testInfo.annotations.push({ type: 'gap-open', description: `#${String(issue)}` });
  else if (outcome === 'gap-fixed') throw new Error(gapFixedMessage(key, issue));
  else throw thrown?.error;
}
