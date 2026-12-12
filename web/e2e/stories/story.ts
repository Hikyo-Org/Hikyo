import { test, type Browser, type Page } from '@playwright/test';

import { loadStory } from './catalog.ts';

/** Playwright reads the fixtures a test wants from its destructured argument, so the set is explicit. */
type Fixtures = { browser: Browser; page: Page };

/**
 * story(id) binds a spec to its catalogue entry. Each `criterion` becomes one
 * Playwright test titled `US-XXX-NN/ACn: <text>` and tagged with the story id and
 * priority, so `--grep @P0` and `check.ts` see the catalogue, not the spec's own
 * wording. A criterion the catalogue does not mark auto or known-gap, or one
 * declared twice, throws at load.
 */
export function story(id: string) {
  const { front } = loadStory(id);
  if (front.status !== 'active') throw new Error(`${id} is ${front.status}; only active stories have a spec`);
  const declared = new Set<string>();
  return {
    criterion(acId: string, body: (fixtures: Fixtures) => Promise<void>): void {
      const criterion = front.criteria.find((c) => c.id === acId);
      if (criterion === undefined) throw new Error(`${id} has no criterion ${acId}`);
      if (criterion.check !== 'auto' && criterion.check !== 'known-gap') {
        throw new Error(`${id}/${acId} is ${criterion.check}, so it has no test`);
      }
      if (declared.has(acId)) throw new Error(`${id}/${acId} is declared twice`);
      declared.add(acId);
      const gap = criterion.check === 'known-gap' ? criterion.issue : undefined;
      test(`${id}/${acId}: ${criterion.text}`, {
        tag: [`@${id}`, `@${front.priority}`],
        annotation: gap === undefined ? [] : [{ type: 'known-gap', description: `#${String(gap)}` }],
      }, async ({ browser, page }) => {
        // Expected to fail while the issue is open. If it passes, Playwright fails the run:
        // flip the criterion to auto and close the issue in the same PR.
        if (gap !== undefined) test.fail(true, `known gap #${String(gap)}`);
        await body({ browser, page });
      });
    },
  };
}
