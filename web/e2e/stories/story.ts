import { test, type Browser, type Page } from '@playwright/test';

import { invertsKnownGap, loadCatalog, runnableCriterion, type Story } from './catalog.ts';

/** Playwright reads the fixtures a test wants from its destructured argument, so the set is explicit. */
type Fixtures = { browser: Browser; page: Page };

const KEY = /^(US-[A-Z]+-\d{2})\/(AC\d+)$/;
let stories: Story[] | undefined;
const declared = new Set<string>();

/**
 * criterion('US-XXX-NN/ACn', body) declares one Playwright test titled `US-XXX-NN/ACn: <text>`,
 * tagged with the story id and priority. The full key is written literally so storyward's source
 * scan finds it. The story is read from the catalogue; a criterion the catalogue does not mark
 * auto or known-gap, one of a draft story, or one declared twice, throws at load.
 *
 * A known gap's last assertion must carry `known gap #<issue>` in its message: storyward reads
 * the issue from the failure. Standalone the test also inverts itself (`test.fail`); under
 * `storyward run` it fails normally and storyward judges it.
 */
export function criterion(key: string, body: (fixtures: Fixtures) => Promise<void>): void {
  const [, id, acId] = KEY.exec(key) ?? [];
  if (id === undefined || acId === undefined) throw new Error(`${key} is not a criterion key like US-DEV-05/AC1`);
  stories ??= loadCatalog();
  const { front } = stories.find((s) => s.front.id === id) ?? { front: undefined };
  if (front === undefined) throw new Error(`no story ${id} in the catalogue`);
  if (front.status !== 'active') throw new Error(`${id} is ${front.status}; only active stories have a spec`);
  const found = runnableCriterion(front, acId, declared);
  declared.add(key);
  const gap = found.mode === 'known-gap' ? found.issue : undefined;
  test(`${key}: ${found.text}`, {
    tag: [`@${id}`, `@${front.priority}`],
    annotation: gap === undefined ? [] : [{ type: 'known-gap', description: `#${String(gap)}` }],
  }, async ({ browser, page }) => {
    // Expected to fail while the issue is open. If it passes, Playwright fails the run:
    // flip the criterion to auto and close the issue in the same PR.
    // shortcut: dual known-gap mode until storyward ships a release Hikyo CI can install; then drop test.fail and run stories through storyward only.
    if (gap !== undefined && invertsKnownGap(process.env)) test.fail(true, `known gap #${String(gap)}`);
    await body({ browser, page });
  });
}
