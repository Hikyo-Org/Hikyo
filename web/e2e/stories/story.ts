import { test, type Browser, type Page } from '@playwright/test';

/** Playwright reads the fixtures a test wants from its destructured argument, so the set is explicit. */
type Fixtures = { browser: Browser; page: Page };

const KEY = /^(US-[A-Z]+-\d{2})\/AC\d+$/;

/**
 * shortcut: local helper until @assero/playwright is published on npm; then replace with it.
 *
 * criterion('US-XXX-NN/ACn', body) declares one Playwright test titled with the key, tagged
 * with the story id. The key is written literally so assero's source scan finds it; `assero
 * check` owns the catalogue, the key-to-test pairing and the verdicts (a known gap fails
 * normally with `known gap #<issue>` in its message, see README).
 */
export function criterion(key: string, body: (fixtures: Fixtures) => Promise<void>): void {
  const id = KEY.exec(key)?.[1];
  if (id === undefined) throw new Error(`${key} is not a criterion key like US-DEV-05/AC1`);
  test(key, { tag: [`@${id}`] }, async ({ browser, page }) => {
    await body({ browser, page });
  });
}
