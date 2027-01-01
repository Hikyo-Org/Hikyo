import type { ApprovalPolicyInput } from '@hikyo/client';
import { expect, type Locator, type Page, type Response } from '@playwright/test';
import {
  zAccessPolicy,
  zAccessQueue,
  zAccessRequest,
  zApprovalPolicy,
  zApprovalPolicyList,
  zApprovalRequestList,
  zApprovalRequestSummary,
  zEnvironmentList,
  zGrantResult,
  zGrantResultList,
  zInvitationResult,
  zLoginChallenge,
  zLoginResult,
  zPendingChange,
  zTotpEnrolStartResult,
} from '@hikyo/zod';
import { z } from 'zod';

import {
  expectPinnedAssertionSet,
  expectStatusIsTextAndAria,
  openKeyDeclaration,
} from '../fixtures/assertions.ts';
import { BrowserApiError, browserApi, fixtureApiCall, fixtureBearer } from '../fixtures/api.ts';
import {
  BASE_URL,
  nextTotpCode,
  readSeed,
  STORAGE_STATE,
} from '../fixtures/instance.ts';
import { enrolledAccount, signInAs, withSharedAdmin } from '../fixtures/accounts.ts';
import { test } from '../fixtures/passkey.ts';
import { totpCode } from '../fixtures/seed.ts';
import { surfacesForFlow } from '../registry.ts';

/**
 * Flow: whole-project environment matrix (registry surface `matrix`).
 *
 * Each project first stages clean development and unsafe production drafts,
 * proves selective publish, then repairs production through its protected
 * ceremony. The copy leg proves the same protected guard and secret routing.
 * Mobile narrows to the acceptance viewport, 375px, before its final edit.
 */

const seed = readSeed();
const MATRIX_PATH = `/orgs/${seed.org}/projects/${seed.project}/matrix`;
const SCHEMES: readonly ('dark' | 'light')[] = ['dark', 'light'];

/**
 * The project navigation is a fixed drawer on a phone and a column on a desktop.
 *
 * Closing it is NOT "click Menu again": the open drawer is `position: fixed` and
 * 300px wide, so it sits on top of the toggle that opened it and swallows the
 * click. The app's own ways out are Escape and the drawer's close button; these
 * use Escape, which shell.spec also proves restores focus to the toggle.
 */
async function withProjectNavigation(
  page: Page,
  read: (navigation: Locator) => Promise<void>,
): Promise<void> {
  const menu = page.getByRole('button', { name: 'Menu' });
  const drawer = await menu.isVisible();
  if (drawer) await menu.click();
  await read(page.getByRole('navigation', { name: 'Project' }));
  if (drawer) {
    await page.keyboard.press('Escape');
    await expect(page.getByRole('navigation', { name: 'Sections', exact: true })).toBeHidden();
  }
}

/**
 * Rows fully inside the matrix well right now (the grid is virtualised, so poll it): key rows, or every
 * body row (folder rows too) when `selector` is the latter.
 */
async function wholeRowsInWell(page: Page, selector = '.matrix__key-row'): Promise<number> {
  return page.evaluate((rowSelector) => {
    const scrollEl = document.querySelector('.matrix__scroll');
    if (!(scrollEl instanceof HTMLElement)) return 0;
    const well = scrollEl.getBoundingClientRect();
    return [...scrollEl.querySelectorAll(rowSelector)].filter((row) => {
      const box = row.getBoundingClientRect();
      return box.height > 0 && box.top >= well.top && box.bottom <= well.bottom;
    }).length;
  }, selector);
}

test.describe('environment matrix', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({
    storageState: STORAGE_STATE,
    permissions: ['clipboard-read', 'clipboard-write'],
  });

  test.beforeEach(async ({ page }) => {
    await page.goto(MATRIX_PATH);
    await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();
    await withProjectNavigation(page, async (projectNavigation) => {
      await expect(
        page.locator('.context-sidebar').getByRole('heading', { name: 'payments' }),
      ).toBeVisible();
      await expect(
        projectNavigation.getByRole('link', { name: 'Environment matrix', exact: true }),
      ).toHaveAttribute('aria-current', 'page');
      await expect(projectNavigation.getByRole('button', { name: /app\/.*1 key/ })).toBeVisible();
    });
    await expect(page.getByRole('button', { name: /LOG_LEVEL in development:/ })).toBeVisible();
  });

  test('discards a draft from the cell editor and from the publish sheet', async ({ passkeyPage: page }) => {
      const cell = () => page.getByRole('button', { name: /LOG_LEVEL in development:/ });
      const stage = async (value: string) => {
        await cell().click();
        await page.getByRole('dialog').getByLabel('development value').fill(value);
        await page.getByRole('dialog').getByRole('button', { name: 'Save 1 draft' }).click();
        await expect(cell()).toHaveAccessibleName(/unpublished draft set/);
      };

      await stage('discard-me');
      await cell().click();
      await page.getByRole('dialog').getByRole('button', { name: 'Discard development draft' }).click();
      await expect(page.locator('.notice')).toContainText('Draft discarded for LOG_LEVEL');
      await page.getByRole('dialog').getByRole('button', { name: 'Close' }).first().click();
      await expect(cell()).not.toHaveAccessibleName(/unpublished draft/);

      await stage('discard-me-too');
      await page.getByRole('button', { name: /unpublished edit/ }).click();
      const publishSheet = page.getByRole('region', { name: 'Publish drafts' });
      await publishSheet.getByRole('button', { name: 'Discard your draft of LOG_LEVEL in development' }).click();
      await expect(cell()).not.toHaveAccessibleName(/unpublished draft/);
  });

  test('keeps problems visible and publishes only selected clean environments', async ({ passkeyPage: page }, testInfo) => {
      await page.getByRole('button', { name: /LOG_LEVEL in development:/ }).click();
      await page.getByRole('dialog').getByLabel('development value').fill(`selective-${testInfo.project.name}`);
      await page.getByRole('dialog').getByRole('button', { name: 'Save 1 draft' }).click();

      await page.getByRole('button', { name: new RegExp(`${seed.matrixRequired} in production:`) }).click();
      await page.getByRole('dialog').getByRole('button', { name: 'Clear production to absent' }).click();
      await page.getByRole('dialog').getByRole('button', { name: 'Save 1 draft' }).click();
      await expect(page.locator('.notice')).toContainText(`1 draft updated for ${seed.matrixRequired}`);
      await expect(page.getByRole('button', {
        name: new RegExp(`${seed.matrixRequired} in production:.*your draft is invalid`),
      })).toBeVisible();

      await page.getByRole('button', { name: /unpublished edit/ }).click();
      const publishSheet = page.getByRole('region', { name: 'Publish drafts' });
      const development = publishSheet.getByRole('checkbox', { name: /development/ });
      const production = publishSheet.getByRole('checkbox', { name: /production/ });
      const publish = publishSheet.getByRole('button', { name: /Publish selected/ });
      await expect(development).toBeChecked();
      await expect(publishSheet).toContainText(`selective-${testInfo.project.name}`);
      await expect(production).not.toBeChecked();
      await expect(production).toBeDisabled();
      await expect(publish).toBeEnabled();
      await expect(publishSheet.getByRole('alert')).toContainText(
        `Publish blocked: ${seed.matrixRequired} in production`,
      );

      const menu = page.getByRole('button', { name: 'Menu' });
      if (await menu.isVisible()) await menu.click();
      // Anchored: a group that HAS problems carries "problems" in its own
      // aria-label ("app/ · 1 key · 2 problems"), so an unanchored match is
      // ambiguous the moment the filter has anything to show.
      await page.getByRole('button', { name: /^Problems/ }).click();
      const bar = page.locator('.matrix__filter');
      await expectStatusIsTextAndAria(page, bar);
      await expect(bar).toContainText('filter active: problems');
      await expect(bar).toContainText('showing 1 of 5 keys');

      await expect(page.getByRole('rowheader', { name: new RegExp(seed.matrixRequired) })).toBeVisible();
      await expect(page.getByRole('rowheader', { name: /LOG_LEVEL/ })).toHaveCount(0);

      const hiddenApp = page.locator('.matrix__group-link[title="hidden by the problems filter"]', {
        hasText: 'app/',
      });
      await expect(hiddenApp).toBeDisabled();
      await expect(hiddenApp).toHaveAttribute('title', 'hidden by the problems filter');

      if (await menu.isVisible()) await menu.click();
      await page.locator('.matrix__group-link', { hasText: 'ops/' }).click();
      await expect(bar).toBeVisible();
      await expect(bar).toContainText('filter active: problems');

      await page.getByRole('button', { name: 'Show all keys' }).click();
      await expect(page.getByRole('rowheader', { name: /LOG_LEVEL/ })).toBeVisible();

      await publish.click();
      await expect(page.locator('.notice')).toContainText('Published atomically: development');

      await page.getByRole('button', { name: new RegExp(`${seed.matrixRequired} in production:`) }).click();
      const editor = page.getByRole('dialog');
      await editor.getByLabel('production value').fill(`required-${testInfo.project.name}`);
      await editor.getByRole('button', { name: 'Save 1 draft' }).click();

      await page.getByRole('button', { name: /unpublished edit/ }).click();
      const repairedSheet = page.getByRole('region', { name: 'Publish drafts' });
      // The marker is the word in a badge now, with its consequence beside it;
      // scoped to the sheet because the row editor names the same word.
      await expect(repairedSheet.getByText('PROTECTED', { exact: true })).toBeVisible();
      await expect(repairedSheet.getByText('confirms before publish')).toBeVisible();
      const protectedConfirmation = repairedSheet.getByRole('checkbox', {
        name: 'I confirm publishing to protected production.',
      });
      const protectedPublish = repairedSheet.getByRole('button', { name: /Publish selected/ });
      await expect(protectedPublish).toBeDisabled();
      await protectedConfirmation.check();
      await protectedPublish.click();
      await expect(page.getByRole('heading', { name: 'publish into · production' })).toBeVisible();
      await expect(page.getByRole('list', { name: 'Keys this decision covers' })).toContainText(
        seed.matrixRequired,
      );
      await page.getByRole('button', { name: 'Use a passkey' }).click();
      await expect(page.locator('.notice')).toContainText('Published atomically: production');
  });

  test('keeps values on their environment IDs after display reorder', async ({ page }) => {
    const environmentsPath =
      `/api/v1/orgs/${seed.org}/projects/${seed.project}/environments`;
    const orderPath = `${environmentsPath}/order`;
    await browserApi(page, 'PUT', orderPath, zEnvironmentList, {
      environment_ids: [seed.prod, seed.dev],
    });

    const readResources = new Set<string>();
    const recordMatrixRead = (request: { method: () => string; url: () => string }) => {
      if (request.method() !== 'GET') return;
      const path = new URL(request.url()).pathname;
      if (
        path === environmentsPath ||
        path === `/api/v1/orgs/${seed.org}/projects/${seed.project}/keys` ||
        path === `/api/v1/orgs/${seed.org}/projects/${seed.project}/key-groups` ||
        path.startsWith(`${environmentsPath}/`)
      ) {
        readResources.add(path);
      }
    };
    page.on('request', recordMatrixRead);

    try {
      await page.reload();
      await expect(page.getByRole('columnheader').nth(1)).toContainText('production');
      await expect(page.getByRole('columnheader').nth(2)).toContainText('development');
      await expect(
        page.getByRole('button', { name: new RegExp(`${seed.matrixRequired} in production:`) }),
      ).toBeVisible();
      await expect(
        page.getByRole('button', { name: new RegExp(`${seed.matrixRequired} in development:`) }),
      ).toBeVisible();

      await page
        .getByRole('button', { name: new RegExp(`${seed.matrixRequired} in production:`) })
        .click();
      const editor = page.getByRole('dialog');
      await editor.getByLabel('production value').fill('identity-check-not-saved');
      await expect(editor.getByLabel('production value')).toHaveValue('identity-check-not-saved');
      await expect(editor.getByLabel('development value')).toHaveCount(0);
      await editor.getByRole('button', { name: 'Edit all environments' }).click();
      await expect(editor.getByLabel('development value')).not.toHaveValue(
        'identity-check-not-saved',
      );
      await editor.getByRole('button', { name: 'Close', exact: true }).click();

      // Three project reads plus five query families per environment: the four
      // value families and the personal-value counts that mark cells (the
      // caller's own list is read only when counts are refused, and this seed
      // user manages members). Config cells do not need a secret-disclosure
      // capability request. Re-keying changes representation, not observer/query count.
      await expect.poll(() => readResources.size).toBe(3 + 5 * 2);
    } finally {
      page.off('request', recordMatrixRead);
      await browserApi(page, 'PUT', orderPath, zEnvironmentList, {
        environment_ids: [seed.dev, seed.prod],
      });
    }
  });

  test('uses environment visibility and collapsible-group density valves', async ({ page }) => {
    const chooser = page.locator('.matrix__environment-picker');
    await chooser.locator('summary').click();
    await chooser.getByText('production', { exact: true }).click();
    await expect(chooser.locator('summary')).toContainText('envs 1/2');
    await expect(page.getByRole('columnheader', { name: 'production' })).toHaveCount(0);
    await expect(chooser.getByRole('checkbox', { name: 'development' })).toBeDisabled();

    await chooser.getByText('production', { exact: true }).click();
    await expect(chooser.locator('summary')).toContainText('envs 2/2');
    await chooser.locator('summary').click();

    const group = page.locator('.matrix__group-toggle', { hasText: 'app' });
    await group.click();
    await expect(group).toHaveAttribute('aria-expanded', 'false');
    await expect(group).toContainText('LOG_LEVEL');
    await group.click();
    await expect(group).toHaveAttribute('aria-expanded', 'true');
  });

  test('refreshes a mounted copy destination and keeps secret work in the cell modal', async ({ passkeyPage: page }, testInfo) => {
      // Both cells are already mounted. The destination starts warm with its
      // pre-copy value, so only successful destination invalidation can replace
      // it inside React Query's five-second freshness window.
      await expect(
        page.getByRole('button', { name: new RegExp(`${seed.config} in production:`) }),
      ).toBeVisible();
      await page
        .getByRole('button', { name: new RegExp(`${seed.config} in development:`) })
        .click();
      const editor = page.getByRole('dialog');
      await editor.getByRole('button', { name: 'Copy published development value to…' }).click();
      await editor.getByRole('checkbox', { name: 'production · protected' }).check();

      const copy = editor.getByRole('button', { name: 'Copy to 1 environment' });
      await expect(copy).toBeDisabled();
      await editor
        .getByRole('checkbox', { name: 'I confirm copying into protected production.' })
        .check();
      await expect(copy).toBeEnabled();
      await copy.click();
      await expect(
        page.getByRole('heading', { name: 'publish into · production' }),
      ).toBeVisible();
      await expect(page.getByRole('list', { name: 'Keys this decision covers' })).toContainText(
        seed.config,
      );
      await page.getByRole('button', { name: 'Use a passkey' }).click();
      await expect(page.locator('.notice')).toContainText(
        `${seed.config} copied to 1 environment`,
      );
      await expect(
        page.getByRole('button', {
          name: `${seed.config} in production: selective-${testInfo.project.name}`,
        }),
      ).toBeVisible();

      const secret = seed.secrets[0] ?? '';
      await page
        .getByRole('button', { name: new RegExp(`${secret} in development:`) })
        .click();
      const secretEditor = page.getByRole('dialog');
      await expect(secretEditor.getByRole('button', { name: `Reveal ${secret}` })).toBeVisible();
      await expect(secretEditor.getByRole('button', { name: `Copy ${secret} (audited if still secret)` })).toBeVisible();
      await expect(secretEditor.getByRole('button', { name: 'Edit all environments' })).toBeVisible();
      await expect(secretEditor.getByRole('link', { name: 'Open Values' })).toHaveCount(0);
      await secretEditor.getByRole('button', { name: `Reveal ${secret}` }).click();
      await expect(page.getByRole('heading', { name: 'reveal · development' })).toBeVisible();
      await expect(page.getByRole('list', { name: 'Keys this decision covers' })).toContainText(secret);
      await page.getByRole('button', { name: 'Use a passkey' }).click();
      // The plaintext is the element's own accessible content (no aria-label
      // hides it); the status region announces whose value it is.
      const revealed = secretEditor.locator('.matrix-editor__revealed');
      await expect(revealed).toBeVisible();
      await expect(secretEditor.getByRole('status').filter({ hasText: `${secret} revealed` })).toHaveCount(1);
      await expect(revealed).toHaveCount(0, { timeout: 12_000 });
      await secretEditor.getByRole('button', { name: 'Close', exact: true }).click();

      await page
        .getByRole('button', { name: new RegExp(`${secret} in production:`) })
        .click();
      const productionSecretEditor = page.getByRole('dialog');
      await productionSecretEditor.getByRole('button', { name: `Copy ${secret} (audited if still secret)` }).click();
      await expect(page.getByRole('heading', { name: 'copy to clipboard · production' })).toBeVisible();
      await page.getByRole('button', { name: 'Use a passkey' }).click();
      await expect(productionSecretEditor.getByRole('status').filter({ hasText: 'Copied' })).toContainText(
        'Copied, and recorded as a disclosure',
      );
  });

  test('edits and publishes from the matrix at desktop and 375px mobile', async ({ passkeyPage: page }, testInfo) => {
      if (testInfo.project.name === 'mobile') {
        await page.setViewportSize({ width: 375, height: 812 });
      }

      await page.getByRole('button', { name: /^LOG_LEVEL in development:/ }).click();
      const editor = page.getByRole('dialog');
      await expect(editor).toBeVisible();
      await expect(editor).toContainText('Updated by');
      await expect(editor).toContainText('Revision');
      await expect(editor.getByText('PROTECTED', { exact: true })).toHaveCount(0);
      await editor.getByRole('button', { name: 'Edit all environments' }).click();
      await expect(editor.getByText('PROTECTED', { exact: true })).toBeVisible();
      const firstEditorRow = editor.locator('.matrix-row-editor__row').first();
      await expectPinnedAssertionSet(page, {
        flow: 'matrix',
        surface: 'matrix',
        theme: `${testInfo.project.name}-row-editor`,
        text: [editor.getByRole('heading', { name: 'LOG_LEVEL' }), firstEditorRow],
        radii: [
          [editor, 'container'],
          [firstEditorRow, 'container'],
          [editor.getByLabel('development value'), 'control'],
        ],
        fonts: [
          [editor.getByRole('heading', { name: 'LOG_LEVEL' }), 'mono'],
          [editor.getByLabel('development value'), 'mono'],
        ],
        colours: [
          [editor.getByRole('heading', { name: 'LOG_LEVEL' }), 'color', '--tx'],
          [firstEditorRow, 'borderTopColor', '--line'],
        ],
        hairlines: [firstEditorRow],
        density: [[editor.getByRole('button', { name: 'Close', exact: true }), '--control']],
      });

      const value = `matrix-${testInfo.project.name}`;
      await editor.getByLabel('Fill all environments').fill(`  ${value}  `);
      await editor.getByRole('button', { name: 'Fill all', exact: true }).click();
      await expect(editor.getByLabel('development value')).toHaveValue(`  ${value}  `);
      await editor.getByLabel('production value').fill(`\t${value}-production `);
      if (testInfo.project.name === 'mobile') {
        const box = await editor.boundingBox();
        expect(box).not.toBeNull();
        expect(Math.abs((box?.y ?? 0) + (box?.height ?? 0) / 2 - 812 / 2)).toBeLessThan(8);
        expect(
          await editor.evaluate((element) =>
            Number.parseFloat(getComputedStyle(element).borderBottomLeftRadius),
          ),
        ).toBeGreaterThan(0);
      }
      await editor.getByRole('button', { name: 'Save 2 drafts' }).click();
      await expect(page.locator('.notice')).toContainText('2 drafts updated for LOG_LEVEL');
      await expect(page.locator('.notice')).toContainText('whitespace was removed from 2 values');
      await expect(page.getByRole('button', { name: /LOG_LEVEL in development:.*draft set/ })).toBeVisible();

      await page.getByRole('button', { name: /^LOG_LEVEL in development:/ }).click();
      const reopened = page.getByRole('dialog');
      await expect(reopened.getByLabel('development value')).toHaveValue(value);
      await reopened.getByRole('button', { name: 'Edit all environments' }).click();
      await expect(reopened.getByLabel('production value')).toHaveValue(`${value}-production`);
      await reopened.getByRole('button', { name: 'Close', exact: true }).click();

      await page.reload();

      const review = page.getByRole('button', { name: /unpublished edit/ });
      await review.click();
      const publishSheet = page.getByRole('region', { name: 'Publish drafts' });
      await expect(publishSheet).toContainText(value);
      await expect(publishSheet).toContainText(`${value}-production`);
      const atomicPublish = publishSheet.getByRole('button', { name: /Publish selected/ });
      await expect(atomicPublish).toBeDisabled();
      await publishSheet.getByRole('checkbox', {
        name: 'I confirm publishing to protected production.',
      }).check();
      await atomicPublish.click();
      await expect(page.getByRole('heading', { name: 'publish into · production' })).toBeVisible();
      await page.getByRole('button', { name: 'Use a passkey' }).click();
      await expect(page.locator('.notice')).toContainText(/Published atomically: .*Signals updated/);
      await expect(page.getByRole('button', { name: /LOG_LEVEL in development:/ })).not.toHaveAccessibleName(/draft set/);
      // env-matrix 31: the changed state is a bare history mark; its revision moved
      // off the row text and into the cell's accessible name.
      await expect(page.getByRole('button', { name: /LOG_LEVEL in development:/ })).toHaveAccessibleName(/changed in r/);
  });

  for (const surface of surfacesForFlow('matrix')) {
    for (const scheme of SCHEMES) {
      test(`meets the pinned assertion set on ${surface.label} (${scheme})`, async ({ page }, testInfo) => {
        await page.emulateMedia({ colorScheme: scheme });
        await page.goto(MATRIX_PATH);

        const heading = page.getByRole('heading', { name: 'Environment matrix', level: 1 });
        const sidebar = page.locator('.sidebar');
        const groupRow = page.locator('.context-sidebar__group').first();
        const chooser = page.locator('.matrix__environment-picker summary');
        const key = page.locator('.matrix__key').first();
        const cell = page.locator('.matrix-cell').first();

        await expectPinnedAssertionSet(page, {
          flow: 'matrix',
          surface: surface.id,
          theme: scheme,
          text: [heading, key, cell],
          radii: [
            [chooser, 'control'],
            [cell, 'control'],
          ],
          fonts: [
            [heading, 'ui'],
            [key, 'mono'],
            [cell, 'mono'],
          ],
          colours: [
            [heading, 'color', '--tx'],
            [sidebar, 'backgroundColor', '--bg-panel'],
          ],
          hairlines: [],
          // The `envs N/N` picker is the compact button (DESIGN.md, Buttons):
          // `--hit-min` tall on a fine pointer, the `--control` touch floor on
          // a coarse one.
          density: [[chooser, testInfo.project.name === 'mobile' ? '--control' : '--hit-min']],
        });
        // Sidebar treatment e draws the hairline on each ROW, so the row is
        // where the rule has to be, a border on the list around them would
        // satisfy a container assertion while the active row could not own its
        // own segment of the line.
        expect(await groupRow.evaluate((element) => getComputedStyle(element).borderLeftWidth)).toBe('1px');
      });
    }
  }

  /**
   * The advisory stream (#510). These sit after the edit/publish legs so the
   * fixture tenant is in its settled shape: one healthy stream replaces the
   * per-environment signals poll, the poll returns only while the stream
   * is not healthy, and a publish on a SECOND tab reaches the first without a
   * reload, which is the whole point of demoting the poll. The fallback's
   * cadence is long, so these drive the page clock across it: ADVISORY_POLL_WINDOW_MS
   * jumps past one fallback interval at any seeded project size.
   */
  const ADVISORY_POLL_WINDOW_MS = 120_000;
  // A jump also fires the status read's abort timer, and an aborted read would
  // raise the reconnecting fence, whose recovery refetch these counts must not see.
  async function installAdvisoryClock(page: Page): Promise<void> {
    await page.route('**/api/v1/runtime/status', (route) => route.fulfill({ json: { state: 'ready', phase: null } }));
    await page.clock.install();
  }

  test('holds one advisory stream, drops the fallback poll while healthy, and closes it on route leave', async ({ page }) => {
    const eventsPath = `/api/v1/orgs/${seed.org}/projects/${seed.project}/events`;
    const signals: string[] = [];
    let eventsResponses = 0;
    let eventsFailedCount = 0;
    page.on('request', (request) => {
      if (new URL(request.url()).pathname.endsWith('/signals')) {
        signals.push(request.url());
      }
    });
    page.on('response', (response) => {
      if (new URL(response.url()).pathname === eventsPath && response.status() === 200) {
        eventsResponses += 1;
      }
    });
    page.on('requestfailed', (request) => {
      if (new URL(request.url()).pathname === eventsPath) {
        eventsFailedCount += 1;
      }
    });

    // A fresh navigation under THESE listeners: the stream this test reasons
    // about is the one it can see open.
    await installAdvisoryClock(page);
    await page.goto(MATRIX_PATH);
    await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();
    // Exactly one stream, and it actually opened: the 200 carries the retry
    // hint the client's reconnection cadence then honours.
    await expect
      .poll(() => eventsResponses, { timeout: 15_000 })
      .toBe(1);

    // Past a whole fallback cadence: a healthy stream holds ZERO periodic
    // signals requests, the failure mode #510 exists to fix.
    await page.waitForTimeout(1_000); // the healthy transition and mount fetches land
    const before = signals.length;
    await page.clock.fastForward(ADVISORY_POLL_WINDOW_MS);
    await page.waitForTimeout(1_000);
    expect(signals.slice(before).length).toBe(0);

    // Leaving the matrix is the subscription's whole teardown: the stream's
    // request is aborted, not left open behind the route. A client-side link,
    // so this proves the React cleanup and not just a document teardown , 
    // matrix/history renders the same Matrix with its drawer open and
    // deliberately keeps the stream, so the target is another surface.
    const menu = page.getByRole('button', { name: 'Menu' });
    if (await menu.isVisible()) {
      await menu.click();
    }
    await page
      .getByRole('navigation', { name: 'Project' })
      .getByRole('link', { name: 'Members', exact: true })
      .click();
    await expect(page).toHaveURL(/\/members/);
    await expect
      .poll(() => eventsFailedCount, { timeout: 10_000 })
      .toBeGreaterThan(0);
  });

  test('polls an unchanged catalogue without downloading it again', async ({ page }) => {
    const project = `/api/v1/orgs/${seed.org}/projects/${seed.project}`;
    const catalogue = ['environments', 'key-groups', 'keys'].map((name) => `${project}/${name}`);
    const answers: Response[] = [];
    page.on('response', (response) => {
      if (catalogue.includes(new URL(response.url()).pathname)) {
        answers.push(response);
      }
    });
    const seen = () => [...new Set(answers.map((response) => `${response.status()} ${new URL(response.url()).pathname}`))].toSorted();

    await installAdvisoryClock(page);
    await page.goto(MATRIX_PATH);
    const cell = page.getByRole('button', { name: /^LOG_LEVEL in development:/ });
    await expect(cell).toBeVisible();
    await expect.poll(seen).toEqual(expect.arrayContaining(catalogue.map((path) => `200 ${path}`)));

    answers.length = 0;
    await page.clock.fastForward(31_000); // one catalogue poll
    await expect.poll(seen).toEqual(catalogue.map((path) => `304 ${path}`));
    for (const response of answers) {
      expect((await response.request().sizes()).responseBodySize).toBe(0);
    }
    await expect(cell).toBeVisible();
    await expect(page.getByText('Live matrix refresh failed')).toHaveCount(0);
  });

  test('activates the fallback poll when the stream cannot connect and stops it on recovery', async ({ page }) => {
    const eventsPath = `/api/v1/orgs/${seed.org}/projects/${seed.project}/events`;
    await installAdvisoryClock(page);
    await page.route('**/api/v1/orgs/*/projects/*/events', (route) => route.abort());
    // The reload is what puts the block in front of THIS page's stream: the
    // beforeEach navigation already opened one before the route existed.
    await page.goto(MATRIX_PATH);
    await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();
    await page.waitForTimeout(1_500); // the mount-time signals fetches land

    // With the stream refused, the fallback owns freshness: crossing its
    // cadence produces signals requests.
    let signalsCount = 0;
    let streamOpen = false;
    page.on('request', (request) => {
      if (new URL(request.url()).pathname.endsWith('/signals')) {
        signalsCount += 1;
      }
    });
    page.on('response', (response) => {
      if (new URL(response.url()).pathname === eventsPath && response.status() === 200) {
        streamOpen = true;
      }
    });
    await page.clock.fastForward(ADVISORY_POLL_WINDOW_MS);
    await expect.poll(() => signalsCount, { timeout: 5_000 }).toBeGreaterThanOrEqual(1);

    // Recovery: unblock the stream; the client's retry loop reconnects, the
    // stream goes healthy, and the fallback falls silent again.
    await page.unroute('**/api/v1/orgs/*/projects/*/events');
    // Short jumps, so none can cross the 8 second abort of a status read in flight.
    await expect(async () => {
      await page.clock.fastForward(7_000);
      expect(streamOpen).toBe(true);
    }).toPass({ timeout: 20_000 });
    // Let the healthy transition land, and with it the one-time recovery
    // catch-up (one signals request per environment): the silence asserted
    // below starts AFTER that refetch, not before it.
    await page.waitForTimeout(1_000);
    const atRecovery = signalsCount;
    await page.clock.fastForward(ADVISORY_POLL_WINDOW_MS);
    await page.waitForTimeout(1_000);
    expect(signalsCount).toBe(atRecovery);
  });

  test('delivers another session\u2019s publish to an idle matrix without a reload', async ({ passkeyPage: page }, testInfo) => {
    const eventsPath = `/api/v1/orgs/${seed.org}/projects/${seed.project}/events`;
    // Register the listener BEFORE the navigation: the stream can open before
    // the heading settles, and the 200 below must be THIS page's own stream , 
    // the idle assertion at the end is about live delivery, not a stale poll.
    let streamOpen = false;
    page.on('response', (response) => {
      if (new URL(response.url()).pathname === eventsPath && response.status() === 200) {
        streamOpen = true;
      }
    });
    await page.goto(MATRIX_PATH);
    await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();
    await expect
      .poll(() => streamOpen, { timeout: 15_000 })
      .toBe(true);

    // A second page in the same context is a second browser session over the
    // same signed-in identity. It stages and publishes through the ordinary
    // matrix UI, development only, so no protected ceremony is involved , 
    // while the first page sits idle on the same surface.
    const observer = await page.context().newPage();
    try {
      await observer.goto(MATRIX_PATH);
      await expect(observer.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();

      const value = `live-${testInfo.project.name}`;
      await observer.getByRole('button', { name: /^LOG_LEVEL in development:/ }).click();
      const editor = observer.getByRole('dialog');
      await editor.getByLabel('development value').fill(value);
      await editor.getByRole('button', { name: 'Save 1 draft' }).click();
      await expect(observer.locator('.notice')).toContainText(`1 draft updated for LOG_LEVEL`);

      await observer.getByRole('button', { name: /unpublished edit/ }).click();
      const publishSheet = observer.getByRole('region', { name: 'Publish drafts' });
      const publish = publishSheet.getByRole('button', { name: /Publish selected/ });
      await expect(publish).toBeEnabled();
      await publish.click();
      await expect(observer.locator('.notice')).toContainText(/Published atomically/);

      // The idle page repaints the published cell from the advisory events , 
      // the signals fallback poll is not running, so nothing else could have
      // brought the new value in.
      await expect(page.getByRole('button', { name: /LOG_LEVEL in development:/ })).toContainText(
        value,
        { timeout: 10_000 },
      );
    } finally {
      await observer.close();
    }
  });

  test('keeps the matrix scroll inside its own well at a short viewport', async ({ page }) => {
    // Regression: a `min-height: 420px` floor on `.matrix__layout` applied
    // unconditionally forced the matrix to overflow into `.content` on short
    // viewports, so the whole page column scrolled instead of the matrix, the
    // "scroll the sidebar, not the matrix" report. The floor is load-bearing
    // above ~640px (it stops the flex column starving the well to 0 rows); the
    // bug was that it had no height gate. It is now `@media (min-height: 640px)`,
    // so this test's 380px viewport is below the gate and the floor is absent; the
    // matrix instead gives back padding and gaps at short heights (#1802) so a
    // whole key row stays on screen (asserted below).
    await page.setViewportSize({ width: 844, height: 380 });
    await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();

    const scroll = await page.evaluate(() => {
      const content = document.querySelector('.content');
      const scrollEl = document.querySelector('.matrix__scroll');
      if (!(content instanceof HTMLElement) || !(scrollEl instanceof HTMLElement)) {
        throw new Error('matrix scroll chain not found');
      }
      return {
        wellHeight: scrollEl.clientHeight,
        wellOverflow: scrollEl.scrollHeight - scrollEl.clientHeight,
        columnHeight: content.clientHeight,
        contentOverflow: content.scrollHeight - content.clientHeight,
      };
    });

    // Under an ungated 420px floor the well cannot shrink, so it balloons past
    // the viewport column (measured 419 vs a 197px column) and the table scrolls
    // the whole page instead of the well, `wellHeight < columnHeight` fails.
    // Below the 640px gate the floor is absent, the well fits the column and
    // owns the table's scroll.
    expect(scroll.wellHeight).toBeLessThan(scroll.columnHeight);
    expect(scroll.wellOverflow).toBeGreaterThan(0);

    // `.content` itself must not scroll: everything lives in the well. A second
    // bug hid here, `.matrix__scroll` was unpositioned, so an absolute
    // `.visually-hidden` span in a virtualised cell resolved its containing block
    // against `.matrix__surface` above the well, escaped the overflow:auto clip,
    // and added ~287px of blank scroll to `.content`. `position: relative` on the
    // well clips it back in. (Closed legend/picker `<details>` bodies also lay out
    // but are paint- and scroll-contained by the closed details, so they never
    // contributed, the earlier "popover overhang" reading was wrong.)
    expect(scroll.contentOverflow).toBe(0);
    // Rows render after layout settles (the grid is virtualised): wait for a whole one.
    await expect.poll(() => wholeRowsInWell(page)).toBeGreaterThanOrEqual(1);
  });

  // #1802 / US-UI-01 AC4: at 200% zoom of a phone (195x422) the table used to render only its header,
  // 0 value cells. The banners are collapsed and the trail has its own row, so the chrome is tallest
  // here: the contract is that the well keeps a floor (header and four rows) so value cells and a whole key row
  // render. The page column may scroll at this width (WCAG reflow), unlike the 844x380 test above.
  test('keeps key rows and value cells visible at 200% zoom of a phone', async ({ page }) => {
    await page.setViewportSize({ width: 195, height: 422 });
    await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();
    // The toolbar may fill the first screen at this width, so the page scrolls down to the well.
    const well = page.locator('.matrix__scroll');
    await well.scrollIntoViewIfNeeded();
    await expect(well).toBeVisible();
    // The floor reserves the header and four touch-height rows: four whole body rows (folder rows count;
    // a floor sized for 36px rows holds only three) and at least one of them a key row.
    await expect.poll(() => wholeRowsInWell(page, '.matrix__table tbody > tr:not(.matrix__virtual-spacer)')).toBeGreaterThanOrEqual(4);
    await expect.poll(() => wholeRowsInWell(page)).toBeGreaterThanOrEqual(1);
    const rendered = await page.evaluate(() => {
      const scrollEl = document.querySelector('.matrix__scroll');
      if (!(scrollEl instanceof HTMLElement)) throw new Error('matrix well not found');
      const box = scrollEl.getBoundingClientRect();
      return {
        wellHeight: scrollEl.clientHeight,
        cells: [...scrollEl.querySelectorAll('.matrix-cell')].filter((el) => {
          const b = el.getBoundingClientRect();
          return b.height > 0 && b.width > 0 && b.top >= box.top && b.bottom <= box.bottom;
        }).length,
      };
    });
    expect(rendered.wellHeight).toBeGreaterThan(0);
    expect(rendered.cells).toBeGreaterThanOrEqual(1);
  });
});

/**
 * Flow: the key-declaration permission gate (registry flow `declare-gate`).
 *
 * Declaring a key needs `definitions-edit` on the project and `publish` on
 * every environment; the settings read answers that as `can_declare_keys`. A
 * caller without it used to be offered "+ New key" and met a 404 on create.
 * The restricted caller here holds the `publisher` template at project scope:
 * read, edit, publish and pin, so `definitions-edit` is the ONLY thing missing
 * and the absence cannot be explained by a caller who simply sees nothing.
 *
 * Read-only against the catalogue, and the template's grants are released in
 * `finally`, so the flows around it see the instance they expect.
 */
test.describe('key declaration gate', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({ storageState: STORAGE_STATE });

  const templatePath = `/api/v1/orgs/${seed.org}/projects/${seed.project}/grants/template`;
  const grantsPath = `/api/v1/orgs/${seed.org}/projects/${seed.project}/grants`;
  // The seeded key's development cell: the grid has rendered its rows, so a
  // missing button below is a decision the page made, not a page still loading.
  const loaded = (page: Page): Locator => page.getByRole('button', { name: /LOG_LEVEL in development:/ });

  test('offers key declaration only to a caller who may declare', async ({ browser, page }, testInfo) => {
    const account = await enrolledAccount(browser, `declare-gate-${testInfo.project.name}`, 'org');
    const granted = await withSharedAdmin(browser, (admin) =>
      browserApi(admin, 'POST', templatePath, zGrantResultList, {
        principal: account.principal,
        template: 'publisher',
      }),
    );
    try {
      expect(granted.items.map((grant) => grant.capability)).not.toContain('definitions-edit');
      await signInAs(page, account);
      await page.goto(MATRIX_PATH);
      await expect(loaded(page)).toBeVisible();
      await expect(page.getByRole('button', { name: 'New key' })).toHaveCount(0);
      await expect(page.getByRole('button', { name: /^Add key to / })).toHaveCount(0);

      await withSharedAdmin(browser, async (admin) => {
        await admin.goto(MATRIX_PATH);
        await expect(loaded(admin)).toBeVisible();
        await expect(admin.getByRole('button', { name: 'New key' })).toBeVisible();
      });
    } finally {
      await withSharedAdmin(browser, async (admin) => {
        for (const grant of granted.items) {
          const query = `principal=${encodeURIComponent(account.principal)}&capability=${encodeURIComponent(grant.capability)}`;
          // A missing grant (404) is already clean; any other cleanup failure is
          // recorded rather than thrown from finally, where it would mask the body.
          await browserApi(admin, 'DELETE', `${grantsPath}?${query}`, z.null()).catch((error: unknown) => {
            if (!(error instanceof BrowserApiError) || error.status !== 404) {
              testInfo.annotations.push({ type: 'cleanup', description: String(error) });
            }
          });
        }
      });
    }
  });

  for (const scheme of SCHEMES) {
    for (const surface of surfacesForFlow('declare-gate')) {
      test(`meets the pinned assertion set on ${surface.label} (${scheme})`, async ({ page }) => {
        await page.emulateMedia({ colorScheme: scheme });
        try {
          await page.goto(MATRIX_PATH);
          const heading = page.getByRole('heading', { name: 'Environment matrix', level: 1 });
          const newKey = page.getByRole('button', { name: 'New key' });
          const key = page.locator('.matrix__key').first();
          await expect(newKey).toBeVisible();
          await expectPinnedAssertionSet(page, {
            flow: 'declare-gate',
            surface: surface.id,
            theme: scheme,
            text: [heading, key],
            radii: [[newKey, 'control']],
            fonts: [
              [heading, 'ui'],
              [key, 'mono'],
            ],
            colours: [[heading, 'color', '--tx']],
            hairlines: [],
            density: [],
          });
        } finally {
          await page.emulateMedia({ colorScheme: null });
        }
      });
    }
  }
});

/**
 * Flow: catalogue declaration detail (registry surface `key-detail`, #491).
 *
 * It rides THIS spec file rather than its own by necessity, not preference: the
 * merge gate loads `ci.yml` from the base branch (`ci-control.yml` is
 * `pull_request_target`), so the per-group spec lists it runs are the base
 * branch's, and a spec a PR adds to a group never executes on that PR, its
 * pinned claims would then be forever unmet and web-closure would fail. The
 * matrix spec is already in a group, and its FILE content comes from the PR
 * checkout, so the surface's pinned set runs today. See e2e/registry.ts.
 *
 * Clicking a key name opens the routable, reload-safe declaration detail; it
 * renders the whole declaration without a value, edits its metadata through the
 * shared mutation path, survives a reload, and keeps a stale link recoverable.
 * A dedicated config key per viewport project keeps the seeded catalogue the
 * other flows assert on untouched.
 */
const zCreatedKey = z.object({ id: z.string() });
// AWS's own documented EXAMPLE access-key id: matched by the aws-access-token
// rule and non-live by construction (same canary the S1 scanning flow uses).
const CANARY = 'AKIAIOSFODNN7EXAMPLE';
const zKeyRead = z.object({
  name: z.string(),
  folder_path: z.string(),
  group_id: z.string(),
  declaration: z.object({
    rule: z
      .object({ min_length: z.number().optional(), pattern: z.string().optional() })
      .optional(),
  }),
  presence: z.object({
    required_in: z.object({ mode: z.string() }),
    forbidden_in: z.object({ mode: z.string() }),
  }),
});
function keyDetailKeyName(projectName: string): string {
  return `CATALOGUE_${projectName.toUpperCase()}`;
}

test.describe('catalogue declaration detail', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({ storageState: STORAGE_STATE });

  let keyId = '';
  // One real MFA/PKCE session owns this serial group's catalogue setup,
  // inspections and cleanup. None of those edits revokes its authority.
  let token = '';

  test.beforeAll(async ({}, testInfo) => {
    token = await fixtureBearer('key-detail fixture', nextTotpCode);
    const created = await fixtureApiCall(
      token,
      'POST',
      `/api/v1/orgs/${seed.org}/projects/${seed.project}/keys`,
      zCreatedKey,
      {
        name: keyDetailKeyName(testInfo.project.name),
        classification: 'config',
        folder_path: 'catalogue',
        description: '',
        declaration: { rule: { type: 'string' } },
      },
    );
    keyId = created.id;
  });

  test.afterAll(async () => {
    if (keyId === '') return;
    // Catalogue edits do not revoke this setup session. Reuse its real MFA
    // bearer for exact cleanup instead of spending another shared TOTP step
    // just before the next journey authenticates.
    await fixtureApiCall(
      token,
      'DELETE',
      `/api/v1/orgs/${seed.org}/projects/${seed.project}/keys/${keyId}`,
      z.object({}),
    );
  });

  test('keeps a short key name a full touch target on a phone', async ({ page }, testInfo) => {
    // The one-line key row lets a long name shrink (min-width: 0) so it can
    // ellipsise. That shrink rule once outranked the coarse-pointer floor, and
    // the seeded names are all wide enough to hide it: PORT is the shortest
    // name the catalogue accepts that is narrower than 44px in mono.
    test.skip(testInfo.project.name !== 'mobile', 'the touch floor is a coarse-pointer rule');
    const created = await fixtureApiCall(
      token,
      'POST',
      `/api/v1/orgs/${seed.org}/projects/${seed.project}/keys`,
      zCreatedKey,
      {
        name: 'PORT',
        classification: 'config',
        folder_path: 'catalogue',
        description: '',
        declaration: { rule: { type: 'string' } },
      },
    );
    try {
      await page.goto(MATRIX_PATH);
      const link = page.getByRole('link', { name: 'Declaration of PORT' });
      await expect(link).toBeVisible();
      const box = await link.boundingBox();
      expect(box).not.toBeNull();
      expect(Math.round(box?.width ?? 0)).toBeGreaterThanOrEqual(44);
      expect(Math.round(box?.height ?? 0)).toBeGreaterThanOrEqual(44);
    } finally {
      await fixtureApiCall(
        token,
        'DELETE',
        `/api/v1/orgs/${seed.org}/projects/${seed.project}/keys/${created.id}`,
        z.object({}),
      );
    }
  });

  test('opens from the key name, inspects, edits, and survives reload', async ({
    page,
  }, testInfo) => {
    const keyName = keyDetailKeyName(testInfo.project.name);
    await page.goto(MATRIX_PATH);
    await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();

    await openKeyDeclaration(page, testInfo, keyName);
    await expect(page).toHaveURL(new RegExp(`/matrix/keys/${keyId}$`));
    await expect(page.getByRole('heading', { name: keyName, level: 2 })).toBeVisible();

    // Every organisation and declaration field is legible; no value appears.
    const panel = page.locator('.key-detail');
    await expect(panel).toContainText('config');
    await expect(panel).toContainText('catalogue');
    await expect(panel).toContainText('Value rules');
    await expect(panel).toContainText('Presence');

    // The one write: edit the description, save, and see it survive a reload , 
    // the surface is addressed by the key id, not its name.
    const description = 'Feature flag catalogue entry';
    await panel.getByLabel('Description').fill(description);
    await panel.getByRole('button', { name: 'Save declaration' }).click();
    await expectStatusIsTextAndAria(page, page.getByRole('status').filter({ hasText: 'Saved.' }));

    await page.reload();
    await expect(page.locator('.key-detail')).toContainText(description);
    await expect(page.getByLabel('Description')).toHaveValue(description);

    // Per-key revision history stays one gesture deeper; Close returns to the
    // matrix.
    await expect(page.getByRole('link', { name: /revision history/i })).toBeVisible();
    await page.getByRole('link', { name: 'Close key declaration' }).click();
    await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();
  });

  test('edits value rules and presence, previews impact, and blocks a scanned pattern', async ({
    page,
  }) => {
    const keyPath = `/api/v1/orgs/${seed.org}/projects/${seed.project}/keys/${keyId}`;
    await page.goto(`/orgs/${seed.org}/projects/${seed.project}/matrix/keys/${keyId}`);
    const panel = page.locator('.key-detail');
    await expect(panel.getByRole('heading', { name: 'Edit value rules & presence' })).toBeVisible();

    // A valid rule edit commits and is durable.
    await panel.getByLabel('Minimum length').fill('3');
    await panel.getByRole('button', { name: 'Save value rules & presence' }).click();
    await expect(panel.getByRole('status').filter({ hasText: 'Saved.' })).toBeVisible();
    expect((await fixtureApiCall(token, 'GET', keyPath, zKeyRead)).declaration.rule?.min_length).toBe(3);

    // Criterion 3: the before/after impact names the affected environments.
    await panel.getByLabel('Required in').selectOption('all');
    await expect(panel.locator('.key-detail__presence-impact')).toContainText('Newly required in');
    await panel.getByLabel('Required in').selectOption('none');

    // Commit a value-safe presence change (the key holds no values, so
    // forbidding it everywhere is satisfiable) and verify it persisted through
    // the API, the client preview alone would not prove the write carried it.
    await panel.getByLabel('Forbidden in').selectOption('all');
    await panel.getByRole('button', { name: 'Save value rules & presence' }).click();
    await expect(panel.getByRole('status').filter({ hasText: 'Saved.' })).toBeVisible();
    expect((await fixtureApiCall(token, 'GET', keyPath, zKeyRead)).presence.forbidden_in.mode).toBe('all');
    await panel.getByLabel('Forbidden in').selectOption('none');
    await panel.getByRole('button', { name: 'Save value rules & presence' }).click();
    await expect(panel.getByRole('status').filter({ hasText: 'Saved.' })).toBeVisible();

    // #183/#493: a credential-shaped pattern is blocked; overriding commits it.
    const consoleLines: string[] = [];
    page.on('console', (message) => consoleLines.push(message.text()));
    page.on('pageerror', (error) => consoleLines.push(String(error)));
    await panel.getByLabel('Pattern (RE2, anchored)').fill(CANARY);
    await panel.getByRole('button', { name: 'Save value rules & presence' }).click();
    const block = page.getByRole('dialog', { name: 'Declaration blocked by secret scanning' });
    await expect(block).toBeVisible();
    await expect(block.getByText('aws-access-token')).toBeVisible();
    // SS4: the canary reaches neither the dialog markup nor the console.
    expect(await block.evaluate((el) => el.outerHTML)).not.toContain(CANARY);
    expect(consoleLines.filter((line) => line.includes(CANARY))).toEqual([]);
    await block.getByRole('button', { name: 'Acknowledge and continue' }).click();
    await expect(block).toHaveCount(0);
    expect((await fixtureApiCall(token, 'GET', keyPath, zKeyRead)).declaration.rule?.pattern).toBe(CANARY);
  });

  test('sets and clears the key’s group membership', async ({ page }, testInfo) => {
    const group = await fixtureApiCall(
      token,
      'POST',
      `/api/v1/orgs/${seed.org}/projects/${seed.project}/key-groups`,
      zCreatedKey,
      { name: `catgrp-${testInfo.project.name}` },
    );
    const keyPath = `/api/v1/orgs/${seed.org}/projects/${seed.project}/keys/${keyId}`;
    try {
      await page.goto(`/orgs/${seed.org}/projects/${seed.project}/matrix/keys/${keyId}`);
      const groupSelect = page.getByLabel('Linked-key set');
      await groupSelect.selectOption(group.id);
      await expect(page.getByRole('status').filter({ hasText: 'Linked keys updated.' })).toBeVisible();
      const linkedKey = await fixtureApiCall(token, 'GET', keyPath, zKeyRead);
      expect(linkedKey.group_id).toBe(group.id);
      await page.goto(MATRIX_PATH);
      const linkedMark = page.locator('.matrix__linked-keys').filter({ hasText: `catgrp-${testInfo.project.name}` });
      // A phone's key column is one glyph per key (DESIGN.md, Key column): the
      // link mark is in the row but not drawn there.
      if (testInfo.project.name === 'mobile') await expect(linkedMark).toBeAttached();
      else await expect(linkedMark).toBeVisible();
      await expect(page.locator('.matrix__group-toggle').filter({ hasText: `catgrp-${testInfo.project.name}` })).toHaveCount(0);
      await expect(page.locator('.matrix__group-toggle').filter({ hasText: linkedKey.folder_path || 'No folder' })).toBeVisible();
      await page.screenshot({ path: testInfo.outputPath('folders-linked-keys.png'), fullPage: true });
      await page.goto(`/orgs/${seed.org}/projects/${seed.project}/matrix/keys/${keyId}`);

      await groupSelect.selectOption('');
      await expect(page.getByRole('status').filter({ hasText: 'Linked keys updated.' })).toBeVisible();
      expect((await fixtureApiCall(token, 'GET', keyPath, zKeyRead)).group_id).toBe('');
    } finally {
      await fixtureApiCall(
        token,
        'DELETE',
        `/api/v1/orgs/${seed.org}/projects/${seed.project}/key-groups/${group.id}`,
        z.object({}),
      );
    }
  });

  test('manages folder and key-group lifecycle from the matrix', async ({ page }, testInfo) => {
    const suffix = testInfo.project.name.toLowerCase();
    const folderPath = `catflow-${suffix}`;
    const groupName = `catflow ${suffix}`;
    await page.goto(MATRIX_PATH);
    await page.getByRole('button', { name: 'Folders & linked keys' }).click();
    const dialog = page.getByRole('dialog', { name: 'Folders & linked keys' });
    await expect(dialog.getByRole('heading', { name: 'Folders & linked keys' })).toBeVisible();

    await dialog.getByLabel('New folder path').fill(folderPath);
    await dialog.getByRole('button', { name: 'Add folder' }).click();
    await expect(dialog.getByText(`Folder ${folderPath} created.`)).toBeVisible();

    await dialog.getByLabel('New linked-key set name').fill(groupName);
    await dialog.getByRole('button', { name: 'Add linked-key set' }).click();
    await expect(dialog.getByText(`Linked-key set ${groupName} created.`)).toBeVisible();

    // Clean up through the same lifecycle controls; a row is addressed by its
    // input's accessible name (its identity lives in an input value).
    const folderInput = dialog.getByLabel(`Folder path for ${folderPath}`);
    await folderInput.locator('xpath=ancestor::li').getByRole('button', { name: 'Delete' }).click();
    await folderInput
      .locator('xpath=ancestor::li')
      .getByRole('button', { name: 'Confirm delete' })
      .click();
    await expect(folderInput).toHaveCount(0);

    const groupInput = dialog.getByLabel(`Name for linked-key set ${groupName}`);
    await groupInput.locator('xpath=ancestor::li').getByRole('button', { name: 'Delete' }).click();
    await groupInput
      .locator('xpath=ancestor::li')
      .getByRole('button', { name: 'Confirm delete' })
      .click();
    await expect(groupInput).toHaveCount(0);
    await expect(dialog).toBeVisible();
  });

  test('proposes folders for root-level keys and moves the ticked ones', async ({ page }, testInfo) => {
    // Two root keys sharing a prefix get a folder proposed; the lone one stays
    // at the root unless typed. Names are unique per project leg.
    const suffix = testInfo.project.name.toUpperCase();
    const keysPath = `/api/v1/orgs/${seed.org}/projects/${seed.project}/keys`;
    const declare = (name: string) =>
      fixtureApiCall(token, 'POST', keysPath, zCreatedKey, {
        name,
        classification: 'config',
        folder_path: '',
        description: '',
        declaration: { rule: { type: 'string' } },
      });
    const a = await declare(`TIDY_${suffix}_HOST`);
    const b = await declare(`TIDY_${suffix}_PORT`);
    const lone = await declare(`LONE_${suffix}_ORIGIN`);
    try {
      await page.goto(MATRIX_PATH);
      await page.getByRole('button', { name: 'Cleanup', exact: true }).click();
      const dialog = page.getByRole('dialog', { name: 'Cleanup: group keys into folders' });
      await expect(dialog.getByRole('heading', { name: 'Cleanup: group keys into folders' })).toBeVisible();
      await expect(dialog.getByLabel(`Folder for TIDY_${suffix}_HOST`)).toHaveValue('Tidy');
      await expect(dialog.getByLabel(`Folder for TIDY_${suffix}_PORT`)).toHaveValue('Tidy');
      await expect(dialog.getByLabel(`Folder for LONE_${suffix}_ORIGIN`)).toHaveValue('');
      await expect(dialog.getByLabel(`Move LONE_${suffix}_ORIGIN`)).not.toBeChecked();
      // Untick one proposal so the dry run is honoured, not just the heuristic.
      await dialog.getByLabel(`Move TIDY_${suffix}_PORT`).uncheck();
      await dialog.getByRole('button', { name: /^Move \d+ key/ }).click();
      await expect(dialog).toHaveCount(0);

      expect((await fixtureApiCall(token, 'GET', `${keysPath}/${a.id}`, zKeyRead)).folder_path).toBe('Tidy');
      expect((await fixtureApiCall(token, 'GET', `${keysPath}/${b.id}`, zKeyRead)).folder_path).toBe('');
      expect((await fixtureApiCall(token, 'GET', `${keysPath}/${lone.id}`, zKeyRead)).folder_path).toBe('');
      await expect(page.locator('.matrix__group-toggle').filter({ hasText: 'Tidy' })).toBeVisible();
    } finally {
      for (const key of [a, b, lone]) {
        await fixtureApiCall(token, 'DELETE', `${keysPath}/${key.id}`, z.object({}));
      }
      const folders = await fixtureApiCall(
        token,
        'GET',
        `/api/v1/orgs/${seed.org}/projects/${seed.project}/folders`,
        z.object({ items: z.array(z.object({ id: z.string(), path: z.string() })) }),
      );
      for (const folder of folders.items.filter((item) => item.path === 'Tidy')) {
        await fixtureApiCall(
          token,
          'DELETE',
          `/api/v1/orgs/${seed.org}/projects/${seed.project}/folders/${folder.id}`,
          z.object({}),
        );
      }
    }
  });

  test('keeps a stale or missing key recoverable', async ({ page }) => {
    // A well-formed key id that does not exist, a link that outlived its key.
    const missing = 'key_01890000-0000-7000-8000-000000000000';
    await page.goto(`/orgs/${seed.org}/projects/${seed.project}/matrix/keys/${missing}`);

    const alert = page.locator('.key-detail .alert');
    await expect(alert).toBeVisible();
    await expect(alert).toHaveAttribute('role', 'alert');

    await page.getByRole('link', { name: 'Back to the matrix' }).click();
    await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();
  });

  const keyDetailSurfaces = surfacesForFlow('key-detail');
  if (keyDetailSurfaces.length !== 1 || keyDetailSurfaces[0] === undefined) {
    throw new Error(
      `the key-detail flow must claim exactly one surface, got ${String(keyDetailSurfaces.length)}`,
    );
  }
  const keyDetailSurface = keyDetailSurfaces[0];

  for (const scheme of SCHEMES) {
    test(`meets the pinned assertion set on Key declaration (${scheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme });
      await page.goto(`/orgs/${seed.org}/projects/${seed.project}/matrix/keys/${keyId}`);

      const heading = page.locator('#key-detail-title');
      await expect(heading).toBeVisible();
      const panel = page.locator('.key-detail');
      const factName = page.locator('.key-detail__fact dt').first();
      const factValue = page.locator('.key-detail__fact dd.mono').first();
      const close = page.locator('.key-detail__close');
      const save = page.getByRole('button', { name: 'Save declaration' });

      await expectPinnedAssertionSet(page, {
        flow: 'key-detail',
        surface: keyDetailSurface.id,
        theme: scheme,
        text: [heading, factName, factValue],
        radii: [
          [close, 'control'],
          [save, 'control'],
        ],
        fonts: [
          [heading, 'mono'],
          [factName, 'ui'],
        ],
        colours: [
          [heading, 'color', '--tx'],
          [panel, 'backgroundColor', '--bg-panel'],
        ],
        hairlines: [],
        density: [[close, '--control']],
      });
    });
  }
});

/**
 * Flow: the browser key lifecycle, rename, reclassify, delete (#494).
 *
 * Rides this spec for the same merge-gate reason the detail surface does (it
 * reuses the `key-detail` surface). One serial journey over one throwaway config
 * key: rename it (identity survives, the heading follows the new name),
 * reclassify config → secret through its confirm ceremony (tightening needs no
 * reveal), then delete it behind the typed-name confirm and land back on the
 * matrix with no route left pointing at the key. Declassification's reveal gate
 * and its Surface-1 warnings are covered by the component tests, which can drive
 * the refusal shapes deterministically.
 */
test.describe('catalogue declaration lifecycle', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({ storageState: STORAGE_STATE });

  test('renames, reclassifies, and deletes a key from the detail surface', async ({
    page,
  }, testInfo) => {
    const startName = `LIFECYCLE_${testInfo.project.name.toUpperCase()}`;
    const renamed = `${startName}_RENAMED`;
    const token = await fixtureBearer('lifecycle fixture', nextTotpCode);
    const created = await fixtureApiCall(
      token,
      'POST',
      `/api/v1/orgs/${seed.org}/projects/${seed.project}/keys`,
      zCreatedKey,
      {
        name: startName,
        classification: 'config',
        folder_path: 'lifecycle',
        description: '',
        declaration: { rule: { type: 'string' } },
      },
    );
    const keyId = created.id;
    let deleted = false;
    try {
      await page.goto(`/orgs/${seed.org}/projects/${seed.project}/matrix/keys/${keyId}`);
      const panel = page.locator('.key-detail');
      await expect(page.getByRole('heading', { name: startName, level: 2 })).toBeVisible();

      // Rename: identity is the id, so the URL is unchanged and the heading
      // follows the new name once the query is invalidated. `exact` because
      // getByLabel is case-insensitive substring, plain 'Name' also matches the
      // delete surface's "Confirm the key name to delete it".
      await panel.getByLabel('Name', { exact: true }).fill(renamed);
      await panel.getByRole('button', { name: 'Rename key' }).click();
      await expectStatusIsTextAndAria(
        page,
        page.getByRole('status').filter({ hasText: 'Renamed.' }),
      );
      await expect(page.getByRole('heading', { name: renamed, level: 2 })).toBeVisible();

      // Reclassify config → secret through the confirm ceremony. Tightening
      // discloses nothing and needs no reveal.
      await panel.getByRole('button', { name: 'Reclassify as secret…' }).click();
      const dialog = page.getByRole('dialog', { name: 'Reclassify this key as secret?' });
      await expect(dialog).toBeVisible();
      await dialog.getByRole('button', { name: 'Reclassify as secret', exact: true }).click();
      await expectStatusIsTextAndAria(
        page,
        page.getByRole('status').filter({ hasText: 'Reclassified as secret.' }),
      );
      await expect(
        panel.locator('.key-detail__fact', { hasText: 'Classification' }).locator('dd'),
      ).toHaveText('secret');

      // Delete behind the typed-name confirm, then land on the matrix with the
      // key route gone.
      await panel.getByLabel('Confirm the key name to delete it').fill(renamed);
      await panel.getByRole('button', { name: 'Delete key' }).click();
      await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();
      await expect(page).not.toHaveURL(new RegExp(`/matrix/keys/${keyId}$`));
      deleted = true;
    } finally {
      if (!deleted) {
        await fixtureApiCall(
          token,
          'DELETE',
          `/api/v1/orgs/${seed.org}/projects/${seed.project}/keys/${keyId}`,
          z.object({}),
        ).catch(() => undefined);
      }
    }
  });
});

/**
 * Flow: declaring a new key from the browser (#492).
 *
 * Runs after the edit/publish suite and as the last describe in the file, so
 * the persistent catalogue write it makes cannot perturb an earlier
 * assertion, the leg's other specs run before matrix.spec, and this block runs
 * after every `environment matrix` test. It declares a config key with a value
 * rule and presence, opens a first value, and proves the value entered the
 * draft workflow with the declaration.
 */
test.describe('environment matrix declaration', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({ storageState: STORAGE_STATE });

  test('declares a key with a rule and first value, and stages that value as a draft', async ({
    passkeyPage: page,
  }) => {
    await page.goto(MATRIX_PATH);
    await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();

    await page.getByRole('button', { name: 'New key' }).click();
    const modal = page.getByRole('dialog');
    await expect(modal).toBeVisible();

    await modal.getByLabel('Group').fill('features');
    await modal.getByLabel('Key name').fill('FEATURE_ENABLED');
    await modal.getByLabel('Type').selectOption('boolean');
    await modal.getByLabel('First value (optional)').fill('true');
    // Presence stays at the default `none`: declaring `required_in` an
    // environment that has no value yet is a server veto (required + absent),
    // which the modal surfaces recoverably, its own test below. This journey
    // proves the declaration + first-value draft path succeeds end to end.

    await modal.getByRole('button', { name: 'Declare' }).click();

    await expect(page.locator('.notice')).toContainText(
      'Declared FEATURE_ENABLED with a draft value in 1 environment',
    );
    // The declared key's cell now carries its opening draft, proof the value
    // entered the draft workflow with the declaration.
    await expect(
      page.getByRole('button', { name: /FEATURE_ENABLED in development:.*draft set/ }),
    ).toBeVisible();
  });

  test('infers a JSON Schema from the first value, tunes it with the builder, and the server accepts it', async ({
    passkeyPage: page,
  }) => {
    await page.goto(MATRIX_PATH);
    await page.getByRole('button', { name: 'New key' }).click();
    const modal = page.getByRole('dialog');
    await expect(modal).toBeVisible();

    await modal.getByLabel('Group').fill('features');
    await modal.getByLabel('Key name').fill('SERVICE_CONFIG');
    await modal.getByLabel('Type').selectOption('json');
    await modal.getByLabel('First value (optional)').fill('{"host":"db.internal","port":5432,"tags":["a"]}');
    await modal.getByRole('button', { name: 'Infer schema from this value' }).click();

    // Names and shapes only: the sample's values stay out of the exported schema.
    await expect(modal.getByLabel('Field name')).toHaveCount(3);
    await expect(modal.getByRole('combobox', { name: 'Type of port' })).toHaveValue('integer');
    await modal.getByRole('checkbox', { name: 'Required: tags' }).uncheck();
    // The sample has no field the schema does not list, so closing the object still accepts it.
    await modal.getByRole('checkbox', { name: 'Reject fields not listed' }).check();
    await modal.getByRole('button', { name: 'Advanced: edit as JSON Schema (2020-12)' }).click();
    const document = modal.getByLabel('Schema document');
    await expect(document).toHaveValue(/"required": \[\s*"host",\s*"port"\s*\]/);
    await expect(document).toHaveValue(/"additionalProperties": false/);
    await expect(document).not.toHaveValue(/db\.internal|5432/);

    await modal.getByRole('button', { name: 'Declare' }).click();
    await expect(page.locator('.notice')).toContainText(
      'Declared SERVICE_CONFIG with a draft value in 1 environment',
    );
  });

  test('rejects a first value that cannot be the declared type before any write', async ({
    passkeyPage: page,
  }) => {
    await page.goto(MATRIX_PATH);
    await page.getByRole('button', { name: 'New key' }).click();
    const modal = page.getByRole('dialog');
    await expect(modal).toBeVisible();

    await modal.getByLabel('Group').fill('features');
    await modal.getByLabel('Key name').fill('RETRY_LIMIT');
    await modal.getByLabel('Type').selectOption('integer');
    await modal.getByLabel('First value (optional)').fill('not-a-number');
    await modal.getByRole('button', { name: 'Declare' }).click();

    await expect(modal.getByRole('alert')).toContainText('Enter a base-10 integer.');
    await expect(modal).toBeVisible();
  });

  test('surfaces a required-presence veto recoverably and keeps the form open', async ({
    passkeyPage: page,
  }) => {
    await page.goto(MATRIX_PATH);
    await page.getByRole('button', { name: 'New key' }).click();
    const modal = page.getByRole('dialog');
    await expect(modal).toBeVisible();

    await modal.getByLabel('Group').fill('features');
    await modal.getByLabel('Key name').fill('REQUIRED_EVERYWHERE');
    await modal.getByLabel('Type').selectOption('string');
    // Symbolic all, required in every environment, current and future, on a
    // key with no values yet: the server vetoes (required + absent). The block
    // is a phase-1 failure, so the intact form stays open for the operator to
    // relax the rule or add values.
    await modal
      .getByRole('group', { name: 'Required in' })
      .getByRole('radio', { name: 'all (current & future)' })
      .check();
    await modal.getByRole('button', { name: 'Declare' }).click();

    await expect(modal.getByRole('alert')).toContainText('required_in');
    await expect(modal).toBeVisible();
    await expect(modal.getByLabel('Key name')).toHaveValue('REQUIRED_EVERYWHERE');
  });
});

/**
 * Flow tail: the browser dotenv import wizard (#495).
 *
 * A local .env file is read in the browser, its one new key is classified and
 * typed explicitly, and, targeting only the unprotected development
 * environment so no step-up is needed, the reviewed import declares the key
 * and publishes its value. The result names what landed, and the value is a
 * live (published) matrix cell, not a draft.
 */
test.describe('environment matrix dotenv import', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({ storageState: STORAGE_STATE });

  test('imports a new config key into development and publishes its value', async ({
    passkeyPage: page,
  }) => {
    await page.goto(MATRIX_PATH);
    await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();

    await page.getByRole('button', { name: 'Import', exact: true }).click();
    const modal = page.getByRole('dialog');
    await expect(modal).toBeVisible();

    // The wizard opens on the source picker (#496); choose the .env journey.
    await modal.getByRole('button', { name: /\.env file/ }).click();

    // The file is read locally; nothing is sent yet.
    await modal.getByLabel('Dotenv file').setInputFiles({
      name: 'app.env',
      mimeType: 'text/plain',
      buffer: Buffer.from('IMPORTED_FLAG=true\n'),
    });
    await expect(modal.getByText('1 value read')).toBeVisible();

    // No target is preselected and Review stays blocked until one is chosen.
    // Target only development; production is protected and would need step-up.
    await expect(modal.getByRole('button', { name: 'Review', exact: true })).toBeDisabled();
    await modal.getByRole('checkbox', { name: 'development' }).check();
    await modal.getByRole('button', { name: 'Review', exact: true }).click();

    // Classify the new key: config (not secret) so its value shows in the cell.
    await modal.getByRole('checkbox', { name: 'secret' }).uncheck();
    await expect(modal.getByText('Suggested: boolean')).toBeVisible();
    await modal.getByLabel('Type').selectOption('boolean');
    await modal.getByRole('button', { name: 'Review changes' }).click();

    await expect(modal.getByText('1 to import, 1 new key declared')).toBeVisible();
    await modal.getByRole('button', { name: 'Import', exact: true }).click();

    await expect(modal.getByText('Declared 1 new key: IMPORTED_FLAG')).toBeVisible();
    await expect(modal.getByRole('list', { name: 'Import results' })).toContainText('imported 1');
    await modal.getByRole('button', { name: 'Done' }).click();
    await expect(modal).toBeHidden();

    // The imported value is a live published cell, not a draft.
    await expect(
      page.getByRole('button', { name: /IMPORTED_FLAG in development:/ }),
    ).toBeVisible();
  });
});

/**
 * Flow tail: a browser file-mode connector import (#496).
 *
 * A local Kubernetes Secret manifest is read and parsed in the browser (the same
 * strict mapping the Go connector uses), its one new key classified and declared,
 * and its base64-decoded value published into the unprotected development
 * environment through the SAME review/apply flow as the .env journey. This is the
 * connector half of the shared UI acceptance criterion.
 */
test.describe('environment matrix kubernetes import', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({ storageState: STORAGE_STATE });

  test('imports a Kubernetes Secret entry into development and publishes its value', async ({
    passkeyPage: page,
  }) => {
    await page.goto(MATRIX_PATH);
    await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();

    await page.getByRole('button', { name: 'Import', exact: true }).click();
    const modal = page.getByRole('dialog');
    await expect(modal).toBeVisible();

    await modal.getByRole('button', { name: /Kubernetes Secret manifest/ }).click();

    // A single-Secret manifest maps its entries onto the environment root; the
    // value is `console` (base64 `Y29uc29sZQ==`). Read locally, nothing sent yet.
    await modal.getByLabel('Kubernetes Secret manifest').setInputFiles({
      name: 'webapp.yaml',
      mimeType: 'text/plain',
      buffer: Buffer.from(
        'apiVersion: v1\nkind: Secret\nmetadata:\n  name: webapp\ndata:\n  K8S_TOKEN: Y29uc29sZQ==\n',
      ),
    });
    await expect(modal.getByText('1 value read')).toBeVisible();

    await modal.getByRole('checkbox', { name: 'development' }).check();
    await modal.getByRole('button', { name: 'Review', exact: true }).click();

    // Classify config so the value shows in the cell (K8s defaults to secret).
    await modal.getByRole('checkbox', { name: 'secret' }).uncheck();
    await modal.getByRole('button', { name: 'Review changes' }).click();

    await expect(modal.getByText('1 to import, 1 new key declared')).toBeVisible();
    await modal.getByRole('button', { name: 'Import', exact: true }).click();

    await expect(modal.getByText('Declared 1 new key: K8S_TOKEN')).toBeVisible();
    await expect(modal.getByRole('list', { name: 'Import results' })).toContainText('imported 1');
    await modal.getByRole('button', { name: 'Done' }).click();
    await expect(modal).toBeHidden();

    await expect(page.getByRole('button', { name: /K8S_TOKEN in development:/ })).toBeVisible();
  });
});

/**
 * Change approvals (#151). Rides this spec because a new spec file's pinned
 * claims never run on the PR (the merge gate loads ci.yml from the base). This
 * exercises the BROWSER PROPOSAL half of the [UI] criterion, a covered publish
 * stages a request rather than publishing, and the surface's pinned assertion
 * set. Vote/merge/bypass are exercised end to end at the service layer on both
 * engines (internal/isolation/approvals_e2e_test.go); the in-browser vote
 * ceremony is a documented follow-up (see the PR/handoff).
 */
test.describe('change approvals', () => {
	test.describe.configure({ mode: 'serial' });
  test.use({ storageState: STORAGE_STATE });

  const CA_PATH = `/orgs/${seed.org}/projects/${seed.project}/change-approvals`;
  const projectBase = `/api/v1/orgs/${seed.org}/projects/${seed.project}`;
  let token = '';
  test.beforeAll(async () => {
    // Policy state is isolated per case below; authentication belongs to this
    // serial group and is independent of each operation's passkey proof.
    token = await fixtureBearer('approval policy fixture', nextTotpCode);
  });

  // Each approval case owns only its dev policy changes and grants it adds to
  // its newly invited reviewer. Restore them before later flow files execute.
  type ApprovalPolicy = z.output<typeof zApprovalPolicy>;
  const policyInput = (policy: ApprovalPolicy): ApprovalPolicyInput => ({
    environment_id: policy.environment_id,
    min_approvals: policy.min_approvals,
    allow_self_approval: policy.allow_self_approval,
    request_ttl_seconds: policy.request_ttl_seconds,
    enabled: policy.enabled,
    approvers: policy.approvers,
    bypassers: policy.bypassers,
  });
  const policyTest = test.extend<{
    approvalState: {
      token: string;
      ensurePolicy: () => Promise<ApprovalPolicy>;
      grantReviewer: (principal: string, capability: string) => Promise<void>;
    };
  }>({
    approvalState: [
      async ({ passkeyPage }, use) => {
        const initial = await fixtureApiCall(
          token,
          'GET',
          `${projectBase}/approval-policies`,
          zApprovalPolicyList,
        );
        const original = initial.items.find((policy) => policy.environment_id === seed.dev);
        let ownedPolicy: ApprovalPolicy | undefined;
        const grantCleanup: (() => Promise<void>)[] = [];
        // The body's outcome is held, not left pending under a `finally`: a
        // cleanup failure thrown from a finally block would replace it, and the
        // test's own failure is the one worth reading.
        let bodyFailed = false;
        let bodyFailure: unknown;
        try {
          await use({
            // Setup and body share this MFA-approved CLI session. Protected
            // operations still prove their own reauth through passkeyPage.
            token,
            ensurePolicy: async () => {
              if (ownedPolicy !== undefined) return ownedPolicy;
              const input: ApprovalPolicyInput = {
                environment_id: seed.dev,
                min_approvals: 1,
                allow_self_approval: true,
                request_ttl_seconds: 3600,
                enabled: true,
                approvers: [{ kind: 'principal', subject_id: seed.principal }],
                bypassers: [],
              };
              ownedPolicy = await fixtureApiCall(
                token,
                original === undefined ? 'POST' : 'PUT',
                `${projectBase}/approval-policies${original === undefined ? '' : `/${original.id}`}`,
                zApprovalPolicy,
                input,
              );
              return ownedPolicy;
            },
            grantReviewer: async (principal, capability) => {
              const query = `principal=${encodeURIComponent(principal)}&capability=${encodeURIComponent(capability)}`;
              // The principal was created by this case. Register exact cleanup
              // before dispatch so a response failure cannot leave its grant.
              grantCleanup.push(async () => {
                try {
                  await browserApi(passkeyPage, 'DELETE', `${projectBase}/grants?${query}`, z.null());
                } catch (error) {
                  if (!(error instanceof BrowserApiError) || error.status !== 404) throw error;
                }
              });
              await browserApi(passkeyPage, 'POST', `${projectBase}/grants`, zGrantResult, {
                principal,
                capability,
              });
            },
          });
        } catch (error) {
          bodyFailed = true;
          bodyFailure = error;
        }
        // Attempt every exact grant cleanup and the policy restore even if one
        // request fails; every failure is reported, none hides another.
        const failures: Error[] = [];
        for (const clean of grantCleanup) {
          try {
            await clean();
          } catch (error) {
            failures.push(
              error instanceof Error ? error : new Error('Reviewer grant cleanup failed'),
            );
          }
        }
        try {
          if (ownedPolicy !== undefined) {
            if (original === undefined) {
              await fixtureApiCall(
                token,
                'DELETE',
                `${projectBase}/approval-policies/${ownedPolicy.id}`,
                z.object({}),
              );
            } else {
              await fixtureApiCall(
                token,
                'PUT',
                `${projectBase}/approval-policies/${original.id}`,
                zApprovalPolicy,
                policyInput(original),
              );
            }
          }
          const restored = await fixtureApiCall(
            token,
            'GET',
            `${projectBase}/approval-policies`,
            zApprovalPolicyList,
          );
          const actual = restored.items.find((policy) => policy.environment_id === seed.dev);
          expect(actual === undefined ? undefined : policyInput(actual)).toEqual(
            original === undefined ? undefined : policyInput(original),
          );
        } catch (error) {
          failures.push(
            error instanceof Error ? error : new Error('Approval policy restore failed'),
          );
        }
        if (bodyFailed) throw bodyFailure;
        if (failures.length > 0) throw new AggregateError(failures, 'Approval fixture cleanup failed');
      },
      { auto: true },
    ],
  });

  policyTest('a covered publish stages a request the review queue shows', async ({ page, approvalState }) => {
    await approvalState.ensurePolicy();
    const token = approvalState.token;
    const staged = await fixtureApiCall(
      token,
      'PUT',
      `${projectBase}/environments/${seed.dev}/values/${seed.config}`,
      zPendingChange,
      { value: 'change-approvals-e2e' },
    );
    const summary = await fixtureApiCall(
      token,
      'POST',
      `${projectBase}/environments/${seed.dev}/publish`,
      zApprovalRequestSummary,
      { version_ids: [staged.version_id] },
    );
    expect(summary.state).toBe('open');

    await page.goto(`${CA_PATH}?tab=requests`);
    await expect(page.getByRole('heading', { name: 'Change approvals', level: 1 })).toBeVisible();
    await page.locator('#ca-review-env').selectOption(seed.dev);
    await expect(page.getByText(summary.id)).toBeVisible();
    await expect(page.getByText(/open . 0\/1 approvals/)).toBeVisible();
  });

  policyTest('drives second-user approval, merge, stale refusal, and bypass', async ({
    browser,
    approvalState,
    passkeyPage: adminPage,
  }, testInfo) => {
    testInfo.setTimeout(60_000);
    const suffix = `${testInfo.project.name}-${Date.now()}`.replace(/[^a-z0-9]+/gi, '-').toLowerCase();
    const username = `approval-${suffix}`;
    const password = `correct horse battery staple ${suffix}`;
    const adminToken = approvalState.token;
    const invitation = await browserApi(
      adminPage,
      'POST',
      `/api/v1/orgs/${seed.org}/invitations`,
      zInvitationResult,
      { username, display_name: `Approval reviewer ${suffix}` },
    );
    const established = await fetch(`${BASE_URL}/api/v1/auth/credential/establish`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ authority: invitation.authority, password }),
    });
    expect(established.status).toBe(204);

    for (const capability of ['read', 'publish']) {
      await approvalState.grantReviewer(invitation.principal_id, capability);
    }

    const reviewerLoginResponse = await fetch(`${BASE_URL}/api/v1/auth/local/login`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ username, password, artifact: 'cli' }),
    });
    expect(reviewerLoginResponse.status).toBe(200);
    const reviewerLogin = zLoginResult.parse(await reviewerLoginResponse.json());
    const enrolled = await fixtureApiCall(
      reviewerLogin.session_token ?? '',
      'POST',
      '/api/v1/auth/totp/enrol/start',
      zTotpEnrolStartResult,
      { password },
    );
    await fixtureApiCall(
      reviewerLogin.session_token ?? '',
      'POST',
      '/api/v1/auth/totp/enrol/confirm',
      zLoginResult,
      { code: totpCode(enrolled.otpauth_uri) },
    );

    // The reviewer now carries a factor, so the password answers a login
    // challenge, not a session (#760). Land in a fresh time step first — the
    // enrol-confirm above spent the current one, and the reviewer's authenticator
    // has no cross-code bookkeeping — then present the current-step code. The
    // later approval reauth (a `+30s` code) is therefore always on a strictly
    // later step, so nothing collides.
    await new Promise((resolve) => setTimeout(resolve, (30 - (Math.floor(Date.now() / 1000) % 30) + 1) * 1000));
    const reviewerChallengeResponse = await fetch(`${BASE_URL}/api/v1/auth/local/login`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ username, password, artifact: 'browser' }),
    });
    expect(reviewerChallengeResponse.status).toBe(202);
    const reviewerChallenge = zLoginChallenge.parse(await reviewerChallengeResponse.json());
    const reviewerBrowserLogin = await fetch(
      `${BASE_URL}/api/v1/auth/login/challenge/${reviewerChallenge.challenge_id}/totp`,
      {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ code: totpCode(enrolled.otpauth_uri) }),
      },
    );
    expect(reviewerBrowserLogin.status).toBe(200);

    const policy = await approvalState.ensurePolicy();
    await fixtureApiCall(
      adminToken,
      'PUT',
      `${projectBase}/approval-policies/${policy.id}`,
      zApprovalPolicy,
      {
        environment_id: seed.dev,
        min_approvals: 1,
        allow_self_approval: false,
        request_ttl_seconds: 3600,
        enabled: true,
        approvers: [{ kind: 'principal', subject_id: invitation.principal_id }],
        bypassers: [seed.principal],
      },
    );

    const stageRequest = async (value: string) => {
      const staged = await fixtureApiCall(
        adminToken,
        'PUT',
        `${projectBase}/environments/${seed.dev}/values/${seed.config}`,
        zPendingChange,
        { value },
      );
      return fixtureApiCall(
        adminToken,
        'POST',
        `${projectBase}/environments/${seed.dev}/publish`,
        zApprovalRequestSummary,
        { version_ids: [staged.version_id] },
      );
    };

    const reviewerContext = await browser.newContext({ storageState: { cookies: [], origins: [] } });
    try {
      await reviewerContext.addCookies(
        reviewerBrowserLogin.headers.getSetCookie().map((header) => {
          const [pair = ''] = header.split(';', 1);
          const equals = pair.indexOf('=');
          return {
            name: pair.slice(0, equals),
            value: pair.slice(equals + 1),
            // Playwright derives Secure from `url`; our HTTP loopback still requires
            // the server's Secure __Host- cookie, scoped to this exact host and '/'.
            domain: new URL(BASE_URL).hostname,
            path: '/',
            httpOnly: /;\s*httponly/i.test(header),
            secure: /;\s*secure(?:;|$)/i.test(header),
            sameSite: /;\s*samesite=strict/i.test(header) ? ('Strict' as const) : ('Lax' as const),
          };
        }),
      );
      const reviewerPage = await reviewerContext.newPage();
      const approved = await stageRequest(`approval-${suffix}`);
      await reviewerPage.goto(`${CA_PATH}?tab=requests`);
      await reviewerPage.locator('#ca-review-env').selectOption(seed.dev);
      const approvedRow = reviewerPage.locator('.change-approvals__request').filter({ hasText: approved.id });
      await approvedRow.getByRole('button', { name: 'Approve' }).click();
      await reviewerPage.getByLabel('Or a code from your authenticator').fill(
        totpCode(enrolled.otpauth_uri, new Date(Date.now() + 30_000)),
      );
      await reviewerPage.getByRole('button', { name: 'Authorise with a code' }).click();
      await expect(approvedRow).toContainText(/approved\s*·\s*1\/1 approvals/);

      await adminPage.goto(`${CA_PATH}?tab=requests`);
      await adminPage.locator('#ca-review-env').selectOption(seed.dev);
      const mergeRow = adminPage.locator('.change-approvals__request').filter({ hasText: approved.id });
      await mergeRow.getByRole('button', { name: 'Merge', exact: true }).click();
      await expect(mergeRow).toContainText(/merged\s*·\s*1\/1 approvals/);

      const stale = await stageRequest(`stale-${suffix}`);
      expect(stale.id).not.toBe(approved.id);
      await fixtureApiCall(
        adminToken,
        'PUT',
        `${projectBase}/environments/${seed.dev}/values/${seed.config}`,
        zPendingChange,
        { value: `stale-replaced-${suffix}` },
      );
      await reviewerPage.reload();
      await reviewerPage.locator('#ca-review-env').selectOption(seed.dev);
      const staleRow = reviewerPage.locator('.change-approvals__request').filter({ hasText: stale.id });
      await staleRow.getByRole('button', { name: 'Approve' }).click();
      await expect(
        reviewerPage.locator('.alert').filter({ hasText: 'invalidated' }),
      ).toBeVisible();

      const bypass = await stageRequest(`bypass-${suffix}`);
      await adminPage.reload();
      await adminPage.locator('#ca-review-env').selectOption(seed.dev);
      const bypassRow = adminPage.locator('.change-approvals__request').filter({ hasText: bypass.id });
      await bypassRow.getByLabel('Bypass reason').fill('browser acceptance drill');
      await bypassRow.getByRole('button', { name: 'Emergency bypass' }).click();
      await adminPage.getByRole('button', { name: 'Use a passkey' }).click();
      await expect(bypassRow).toContainText(/bypassed\s*·\s*0\/1 approvals/);

      const requests = await fixtureApiCall(
        adminToken,
        'GET',
        `${projectBase}/environments/${seed.dev}/approval-requests`,
        zApprovalRequestList,
      );
      expect(requests.items.find((request) => request.id === approved.id)?.state).toBe('merged');
      expect(requests.items.find((request) => request.id === stale.id)?.state).toBe('invalidated');
      expect(requests.items.find((request) => request.id === bypass.id)?.state).toBe('bypassed');
    } finally {
      await reviewerContext.close();
    }
  });

  for (const scheme of SCHEMES) {
    for (const surface of surfacesForFlow('change-approvals')) {
      policyTest(`meets the pinned assertion set on ${surface.label} (${scheme})`, async ({
        page,
        approvalState,
      }) => {
        await approvalState.ensurePolicy();
        await page.emulateMedia({ colorScheme: scheme });
        try {
          await page.goto(CA_PATH);
          const heading = page.getByRole('heading', { name: 'Change approvals', level: 1 });
          const newPolicy = page.getByRole('button', { name: 'New policy' });
          await expectPinnedAssertionSet(page, {
            flow: 'change-approvals',
            surface: surface.id,
            theme: scheme,
            text: [heading],
            radii: [[newPolicy, 'control']],
            fonts: [[heading, 'ui']],
            colours: [[heading, 'color', '--tx']],
            hairlines: [],
            density: [],
          });
        } finally {
          await page.emulateMedia({ colorScheme: null });
        }
      });
    }
  }
});

/**
 * Temporary access (#152). Rides this spec for the same reason change
 * approvals does. A freshly invited, read-only requester asks for `edit` in the
 * browser, the administrator approves in the browser, the requester really
 * stages a value, the administrator revokes (the requester's sessions die with
 * it), and a five-second grant proves the absolute expiry is enforced by the
 * server without any sweep.
 */
test.describe('temporary access', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({ storageState: STORAGE_STATE });

  const TA_PATH = `/orgs/${seed.org}/projects/${seed.project}/temporary-access`;
  const projectBase = `/api/v1/orgs/${seed.org}/projects/${seed.project}`;
  const envBase = `${projectBase}/environments/${seed.dev}`;

  const stageStatus = async (token: string, value: string): Promise<number> => {
    const response = await fetch(`${BASE_URL}${envBase}/values/${seed.config}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token}` },
      body: JSON.stringify({ value }),
    });
    return response.status;
  };

  test('request, approve, use, expire and revoke temporary access', async ({
    browser,
    passkeyPage: adminPage,
  }, testInfo) => {
    testInfo.setTimeout(120_000);
    const suffix = `${testInfo.project.name}-${Date.now()}`.replace(/[^a-z0-9]+/gi, '-').toLowerCase();
    const username = `access-${suffix}`;
    const password = `correct horse battery staple ${suffix}`;
    const adminToken = await fixtureBearer('temporary access administrator', nextTotpCode);
    const invitation = await browserApi(
      adminPage,
      'POST',
      `/api/v1/orgs/${seed.org}/invitations`,
      zInvitationResult,
      { username, display_name: `Access requester ${suffix}` },
    );
    const established = await fetch(`${BASE_URL}/api/v1/auth/credential/establish`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ authority: invitation.authority, password }),
    });
    expect(established.status).toBe(204);
    const grantQuery = `principal=${encodeURIComponent(invitation.principal_id)}&capability=read`;
    await browserApi(adminPage, 'POST', `${projectBase}/grants`, zGrantResult, {
      principal: invitation.principal_id,
      capability: 'read',
    });
    // Policy administration is manage-members, an MFA-mandatory capability,
    // so it runs in the passkey-authenticated administrator session.
    const policy = await browserApi(adminPage, 'POST', `${projectBase}/access-policies`, zAccessPolicy, {
      environment_id: seed.dev,
      capabilities: ['edit', 'reveal'],
      max_duration_seconds: 3600,
      min_approvals: 1,
      allow_self_approval: false,
      request_ttl_seconds: 3600,
      enabled: true,
      approvers: [{ kind: 'principal', subject_id: seed.principal }],
    });
    const requesterContext = await browser.newContext({ storageState: { cookies: [], origins: [] } });
    try {
      // The instance requires a second factor: enrol TOTP, whose confirmation
      // reissues the CLI session as a full one.
      const firstLogin = await fetch(`${BASE_URL}/api/v1/auth/local/login`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username, password, artifact: 'cli' }),
      });
      expect(firstLogin.status).toBe(200);
      const enrolling = zLoginResult.parse(await firstLogin.json()).session_token ?? '';
      const enrolled = await fixtureApiCall(enrolling, 'POST', '/api/v1/auth/totp/enrol/start', zTotpEnrolStartResult, {
        password,
      });
      const confirmed = await fixtureApiCall(enrolling, 'POST', '/api/v1/auth/totp/enrol/confirm', zLoginResult, {
        code: totpCode(enrolled.otpauth_uri),
      });
      const requesterToken = confirmed.session_token ?? '';

      // Read-only: staging is refused before any approval.
      expect(await stageStatus(requesterToken, `before-${suffix}`)).toBe(404);

      // Absolute expiry: a short grant works, then is refused once it lapses,
      // with no sweep and no client involvement.
      const shortRequest = await fixtureApiCall(requesterToken, 'POST', `${envBase}/access-requests`, zAccessRequest, {
        capabilities: ['edit'],
        duration_seconds: 5,
        reason: `expiry drill ${suffix}`,
      });
      const shortGrant = await fixtureApiCall(
        adminToken,
        'POST',
        `${envBase}/access-requests/${shortRequest.id}/vote`,
        zAccessRequest,
        { decision: 'approve' },
      );
      expect(shortGrant.state).toBe('granted');
      expect(await stageStatus(requesterToken, `during-short-${suffix}`)).toBe(200);
      await expect
        .poll(() => stageStatus(requesterToken, `after-expiry-${suffix}`), { timeout: 15_000 })
        .toBe(404);

      // The browser sign-in answers a login challenge; land in a fresh TOTP
      // step first, since the enrolment confirmation spent the current one.
      await new Promise((resolve) => setTimeout(resolve, (30 - (Math.floor(Date.now() / 1000) % 30) + 1) * 1000));
      const challengeResponse = await fetch(`${BASE_URL}/api/v1/auth/local/login`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username, password, artifact: 'browser' }),
      });
      expect(challengeResponse.status).toBe(202);
      const challenge = zLoginChallenge.parse(await challengeResponse.json());
      const browserLogin = await fetch(`${BASE_URL}/api/v1/auth/login/challenge/${challenge.challenge_id}/totp`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ code: totpCode(enrolled.otpauth_uri) }),
      });
      expect(browserLogin.status).toBe(200);
      await requesterContext.addCookies(
        browserLogin.headers.getSetCookie().map((header) => {
          const [pair = ''] = header.split(';', 1);
          const equals = pair.indexOf('=');
          return {
            name: pair.slice(0, equals),
            value: pair.slice(equals + 1),
            // Playwright derives Secure from `url`; our HTTP loopback still requires
            // the server's Secure __Host- cookie, scoped to this exact host and '/'.
            domain: new URL(BASE_URL).hostname,
            path: '/',
            httpOnly: /;\s*httponly/i.test(header),
            secure: /;\s*secure(?:;|$)/i.test(header),
            sameSite: /;\s*samesite=strict/i.test(header) ? ('Strict' as const) : ('Lax' as const),
          };
        }),
      );
      const requesterPage = await requesterContext.newPage();
      await requesterPage.goto(TA_PATH);
      await expect(requesterPage.getByRole('heading', { name: 'Temporary access', level: 1 })).toBeVisible();
      await requesterPage.locator('#ta-env').selectOption(seed.dev);
      await requesterPage.getByLabel('edit', { exact: true }).check();
      await requesterPage.locator('#ta-hours').fill('1');
      await requesterPage.locator('#ta-reason').fill(`browser acceptance ${suffix}`);
      await requesterPage.getByRole('button', { name: 'Request access' }).click();
      const requestRow = requesterPage
        .locator('.temporary-access__request')
        .filter({ hasText: `browser acceptance ${suffix}` });
      await expect(requestRow.locator('.temporary-access__request-state')).toHaveText(/^open\s*·\s*0\/1 approvals$/);
      await expect(requestRow.getByRole('button', { name: 'Withdraw' })).toBeVisible();

      await adminPage.goto(TA_PATH);
      await adminPage.locator('#ta-env').selectOption(seed.dev);
      const approveRow = adminPage
        .locator('.temporary-access__request')
        .filter({ hasText: `browser acceptance ${suffix}` });
      await approveRow.getByRole('button', { name: 'Approve' }).click();
      await expect(approveRow.locator('.temporary-access__request-state')).toHaveText('granted');

      // Use: the session minted before the approval can stage again.
      expect(await stageStatus(requesterToken, `during-${suffix}`)).toBe(200);

      // Early revocation ends the access at once and rotates the holder's
      // sessions, so the pre-revocation token is dead.
      await approveRow.getByRole('button', { name: 'Revoke' }).click();
      await expect(approveRow.locator('.temporary-access__request-state')).toHaveText('revoked');
      expect(await stageStatus(requesterToken, `after-revoke-${suffix}`)).toBe(401);

      const queue = await fixtureApiCall(adminToken, 'GET', `${envBase}/access-requests`, zAccessQueue);
      const mine = queue.items.filter((item) => item.requester === invitation.principal_id);
      // The short grant reads as expired as soon as its time is up.
      expect(mine.map((item) => item.state).sort()).toEqual(['expired', 'revoked']);
    } finally {
      await requesterContext.close();
      await browserApi(adminPage, 'DELETE', `${projectBase}/access-policies/${policy.id}`, z.null()).catch(
        (error: unknown) => {
          if (!(error instanceof BrowserApiError) || error.status !== 404) {
            testInfo.annotations.push({ type: 'cleanup', description: String(error) });
          }
        },
      );
      // A missing grant (404) is already clean; any other cleanup failure is
      // recorded rather than thrown from finally, where it would mask the body.
      await browserApi(adminPage, 'DELETE', `${projectBase}/grants?${grantQuery}`, z.null()).catch(
        (error: unknown) => {
          if (!(error instanceof BrowserApiError) || error.status !== 404) {
            testInfo.annotations.push({ type: 'cleanup', description: String(error) });
          }
        },
      );
    }
  });

  for (const scheme of SCHEMES) {
    for (const surface of surfacesForFlow('temporary-access')) {
      test(`meets the pinned assertion set on ${surface.label} (${scheme})`, async ({ page }) => {
        await page.emulateMedia({ colorScheme: scheme });
        try {
          await page.goto(`${TA_PATH}?tab=policies`);
          const heading = page.getByRole('heading', { name: 'Temporary access', level: 1 });
          const newPolicy = page.getByRole('button', { name: 'New access policy' });
          await expect(newPolicy).toBeVisible();
          await expectPinnedAssertionSet(page, {
            flow: 'temporary-access',
            surface: surface.id,
            theme: scheme,
            text: [heading],
            radii: [[newPolicy, 'control']],
            fonts: [[heading, 'ui']],
            colours: [[heading, 'color', '--tx']],
            hairlines: [],
            density: [],
          });
        } finally {
          await page.emulateMedia({ colorScheme: null });
        }
      });
    }
  }
});

/** Independent cookie jars and authenticated principals prove sibling topology delivery. */
test.describe('matrix topology synchronization', () => {
  test.use({ storageState: STORAGE_STATE });

  for (const delivery of ['healthy', 'recovery']) {
    test(`refreshes sibling environment lifecycle via ${delivery}`, async ({ page, browser }, testInfo) => {
      test.setTimeout(90_000);
      const account = await enrolledAccount(browser, `topology-${delivery}`, 'org-admin', false);
      const writerContext = await browser.newContext({ viewport: page.viewportSize() });
      const writer = await writerContext.newPage();
      const created = `topology-${delivery}`;
      const renamed = `${created}-renamed`;
      const clone = `${created}-clone`;
      const eventsPattern = '**/api/v1/orgs/*/projects/*/events';
      const eventsPath = `/api/v1/orgs/${seed.org}/projects/${seed.project}/events`;
      const errors: string[] = [];
      page.on('pageerror', (error) => errors.push(error.message));
      const streams: string[] = [];
      page.on('request', (request) => {
        if (new URL(request.url()).pathname === eventsPath) streams.push(request.headers()['accept'] ?? '');
      });
      try {
        await signInAs(writer, account);
        await writer.goto(`/orgs/${seed.org}/projects/${seed.project}/settings?tab=environments`);
        const panel = writer.locator('#project-environments');
        await expect(panel.getByLabel('New environment name')).toBeVisible();
        if (delivery === 'recovery') await page.route(eventsPattern, (route) => route.abort());
        await page.goto(MATRIX_PATH);
        await expect(page.getByRole('button', { name: /^LOG_LEVEL in development:/ })).toBeVisible();
        if (delivery === 'healthy') {
          await expect.poll(() => streams.length).toBeGreaterThan(0);
        }
        await panel.getByLabel('New environment name').fill(created);
        await panel.getByRole('button', { name: 'Create', exact: true }).click();
        await expect(writer.locator('.notice')).toContainText(`Environment ${created} created.`);
        if (delivery === 'recovery') {
          // The failed stream cannot deliver the create. Reopening it must
          // refresh topology, before the 30-second cross-node fallback.
          await expect(page.getByRole('button', { name: new RegExp(`^LOG_LEVEL in ${created}:`) })).toHaveCount(0);
          await page.unroute(eventsPattern);
        }
        await expect(page.getByRole('button', { name: new RegExp(`^LOG_LEVEL in ${created}:`) })).toBeVisible({ timeout: 15_000 });
        expect(streams.every((accept) => accept === 'text/event-stream; hikyo-topology=1')).toBe(true);
        const row = (name: string) => panel.locator('details.environment-lifecycle')
          .filter({ has: writer.getByText(`Manage ${name}`, { exact: true }) });
        await panel.locator('summary', { hasText: `Manage ${created}` }).click();
        await row(created).getByLabel(`New name for ${created}`).fill(renamed);
        await row(created).getByRole('button', { name: 'Rename environment' }).click();
        await expect(writer.locator('.notice')).toContainText(`renamed to ${renamed}`);
        await expect(page.getByRole('button', { name: new RegExp(`^LOG_LEVEL in ${renamed}:`) })).toBeVisible();
        await expect(page.getByRole('button', { name: new RegExp(`^LOG_LEVEL in ${created}:`) })).toHaveCount(0);
        await row(renamed).getByRole('button', { name: `Move ${renamed} up` }).click();
        await expect(writer.locator('.notice')).toContainText(`Environment ${renamed} moved up`);
        const listing = await browserApi(writer, 'GET', `/api/v1/orgs/${seed.org}/projects/${seed.project}/environments`, zEnvironmentList);
        await expect.poll(async () => page.locator('.matrix__environment-picker label > span:first-of-type').allTextContents())
          .toEqual(listing.items.map((environment) => environment.name));
        await row(renamed).getByLabel(`Clone ${renamed} into`).fill(clone);
        await row(renamed).getByRole('button', { name: 'Clone environment' }).click();
        await expect(writer.locator('.notice')).toContainText(`cloned to ${clone}`);
        await expect(page.getByRole('button', { name: new RegExp(`^LOG_LEVEL in ${clone}:`) })).toBeVisible();
        const screenshot = testInfo.outputPath(`topology-${delivery}-${testInfo.project.name}.png`);
        await page.screenshot({ path: screenshot, fullPage: true });
        await testInfo.attach(`topology-${delivery}-${testInfo.project.name}`, {
          path: screenshot, contentType: 'image/png',
        });
        for (const name of [renamed, clone]) {
          // Keep the real parent/editor lifetime in the proof: the first
          // deletion removes a selected copy destination; the second removes
          // the source. Both must retire the open editor and its ceremony.
          const source = name === renamed ? 'development' : clone;
          await page.getByRole('button', { name: new RegExp(`^LOG_LEVEL in ${source}:`) }).click();
          await expect(page.getByRole('dialog')).toBeVisible();
          if (name === renamed) {
            await page.getByRole('dialog').getByRole('button', { name: 'Copy published development value to…' }).click();
            await page.getByRole('dialog').getByRole('checkbox', { name: renamed, exact: true }).check();
            await expect(page.getByRole('dialog').getByRole('button', { name: 'Copy to 1 environment', exact: true })).toBeEnabled();
          }
          if (!(await row(name).evaluate((element) => element instanceof HTMLDetailsElement && element.open))) {
            await panel.locator('summary', { hasText: `Manage ${name}` }).click();
          }
          await row(name).getByLabel(`Delete ${name}`).fill(name);
          await row(name).getByRole('button', { name: 'Delete environment' }).click();
          await expect(writer.locator('.notice')).toContainText(`Environment ${name} deleted.`);
          await expect(page.getByRole('button', { name: new RegExp(`^LOG_LEVEL in ${name}:`) })).toHaveCount(0);
          await expect(page.getByRole('dialog')).toHaveCount(0);
        }
        expect(errors).toEqual([]);
      } finally {
        await writerContext.close();
      }
    });
  }
});
