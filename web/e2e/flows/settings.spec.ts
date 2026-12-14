// Keep bundle/navigation probes in the settings flow's existing CI shard.
import '../settings-bundles.ts';

import { readFile } from 'node:fs/promises';
import { expect, type Page, type TestInfo } from '@playwright/test';
import {
  zDefinitionsSettings,
  zDefinitionsBundle,
  zDeveloperCredentialList,
  zDeveloperCredentialPolicy,
  zEnvironment,
  zEnvironmentList,
  zEnvironmentSettings,
  zOrg,
  zProject,
  zProjectRetentionPolicy,
  zMintDeveloperCredentialResult,
  zReauthResult,
  zRevisionDetail,
  zRetentionPolicy,
} from '@hikyo/zod';
import { generatePath } from 'react-router';
import { z } from 'zod';

import { expectNoSeriousAxeViolations, expectPinnedAssertionSet, expectStatusIsTextAndAria, expectTouchTargets } from '../fixtures/assertions.ts';
import { BrowserApiError, browserApi } from '../fixtures/api.ts';
import { enrolledAccount, signInAs, TOTP_STEP_MS } from '../fixtures/accounts.ts';
import {
  BASE_URL,
  establishSession,
  nextTotpCode,
  readSeed,
  STORAGE_STATE,
} from '../fixtures/instance.ts';
import { test, withPasskeyPage } from '../fixtures/passkey.ts';
import { surfacesForFlow } from '../registry.ts';

/**
 * Flow: organisation and project settings (registry surfaces `org-settings`
 * and `project-settings`), mvp-boundary S3's "project/org settings incl.
 * retention + danger zones", against the locked prototype #29 iterations 14
 * (org) and 15/16 (project, retention).
 *
 * Everything destructive here happens to objects this flow CREATES. The
 * seeded tenant is the reveal, matrix and machine-access flows' subject: its
 * environment policy is what their ceremonies depend on, and a settings drill
 * that flipped production's protected flag would break three other flows from
 * a cause several files away. So the drills run on a throwaway organisation
 * and a throwaway project, named per Playwright project so a run that dies
 * halfway cannot collide with the next viewport's run.
 *
 * The pinned assertion set runs on the SEEDED organisation and project, where
 * the retention panels and the environment policy have real state to render.
 */

const seed = readSeed();
const SETTINGS_SURFACES = surfacesForFlow('chrome-settings');

function isBrowserApiStatus(error: unknown, status: number): boolean {
  return error instanceof BrowserApiError && error.status === status;
}

const BADGE_PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==',
  'base64',
);
const BADGE_SVG = Buffer.from(
  '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><rect width="16" height="16" fill="#0a7"/></svg>',
);

/** Drives one Identity panel through every edit, as the owner of the badge would. */
async function exerciseBadge(
  page: Page,
  route: string,
  imagePath: string,
  railTile: string,
  testInfo: TestInfo,
): Promise<void> {
  const cspViolations: string[] = [];
  page.on('console', (message) => {
    if (message.text().includes('Content Security Policy')) cspViolations.push(message.text());
  });
  const preview = page.locator('.identity-controls__preview');
  const panel = page.locator('#org-identity, #project-identity');
  const imageType = () =>
    page.evaluate(async (path) => {
      const response = await fetch(path);
      return `${String(response.status)} ${response.headers.get('Content-Type') ?? ''}`;
    }, imagePath);
  // Wait for the response, not the notice: an earlier save's notice is still shown.
  const saving = () =>
    page.waitForResponse((response) => {
      const url = new URL(response.url());
      return url.pathname.endsWith('/identity') && response.request().method() === 'PUT' && response.ok();
    });

  await page.goto(route);
  let save = saving();
  await page.getByRole('button', { name: 'Hue 280', exact: true }).click();
  await save;
  save = saving();
  await page.getByLabel(/^Content/).fill('🚀');
  await page.getByLabel(/^Content/).press('Tab');
  await save;
  await page.goto(route);
  await expect(page.getByRole('button', { name: 'Hue 280', exact: true })).toHaveAttribute('aria-pressed', 'true');
  await expect(preview).toHaveText('🚀');
  await panel.screenshot({ path: testInfo.outputPath('badge-hue-and-content.png') });

  const upload = page.locator('.identity-upload input[type="file"]');
  await upload.setInputFiles({ name: 'badge.png', mimeType: 'image/png', buffer: BADGE_PNG });
  await expect(preview).toHaveCSS('background-image', /identity\/image\?v=/);
  await expect(preview).toHaveText('');
  expect(await imageType()).toBe('200 image/png');
  if (testInfo.project.name === 'desktop') {
    await expect(page.locator(railTile)).toHaveCSS('background-image', /identity\/image\?v=/);
  }

  // A hue change re-applies only the colour; the image must survive it.
  save = saving();
  await page.getByRole('button', { name: 'Hue 60', exact: true }).click();
  await save;
  await expect(page.getByRole('button', { name: 'Hue 60', exact: true })).toHaveAttribute('aria-pressed', 'true');
  await expect(preview).toHaveCSS('background-image', /identity\/image\?v=/);

  const beforeSvg = await preview.evaluate((element) => getComputedStyle(element).backgroundImage);
  await upload.setInputFiles({ name: 'badge.svg', mimeType: 'image/svg+xml', buffer: BADGE_SVG });
  await expect(preview).not.toHaveCSS('background-image', beforeSvg);
  expect(await imageType()).toBe('200 image/png');
  await panel.screenshot({ path: testInfo.outputPath('badge-image.png') });

  await page.getByRole('button', { name: 'remove image' }).click();
  await expect(preview).toHaveCSS('background-image', 'none');
  await expect(preview).toHaveText('🚀');
  expect(await imageType()).toMatch(/^404 /);
  expect(cspViolations).toEqual([]);
}

test.describe('organisation settings', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({ storageState: STORAGE_STATE });

  let page: Page;
  let drillOrg = '';
  let drillName = '';

  test.beforeAll(async ({}, testInfo) => {
    drillName = `Settings drill ${testInfo.project.name}`;
  });

  test.beforeEach(async ({ passkeyPage }) => {
    page = passkeyPage;
    await page.goto('/');
    if (drillOrg === '') {
      const created = await browserApi(page, 'POST', '/api/v1/orgs', zOrg, { name: drillName });
      drillOrg = created.id;
      await establishSession(page);
    }
  });

  test.afterAll(async ({ browser }) => {
    if (drillOrg === '') {
      return;
    }
    const context = await browser.newContext({ storageState: STORAGE_STATE });
    const cleanupPage = await context.newPage();
    try {
      await withPasskeyPage(cleanupPage, 'shared', async (page) => {
        try {
          await browserApi(page, 'DELETE', `/api/v1/orgs/${drillOrg}`, z.null());
        } catch (error) {
          if (!isBrowserApiStatus(error, 404)) {
            throw error;
          }
        }
        drillOrg = '';
      });
    } finally {
      await context.close();
    }
  });

  test('saves the compact organisation revision default', async () => {
    const original = await browserApi(
      page,
      'GET',
      `/api/v1/orgs/${seed.org}/retention`,
      zRetentionPolicy,
    );
    await page.goto(`/orgs/${seed.org}/settings?tab=retention`);
    await expect(
      page.getByRole('heading', { name: /^Organisation settings\s*·?\s*/, level: 1 }),
    ).toBeVisible();

    const retention = page.locator('#org-retention');
    const revisions = retention.getByLabel('Org default revisions kept');
    const next = original.last_revisions === 8 ? 7 : 8;
    try {
      await revisions.fill(String(next));
      await revisions.press('Tab');
      const saved = page.locator('.notice').filter({ hasText: 'Retention saved' });
      await expectStatusIsTextAndAria(page, saved);
      await expect(saved).toContainText(`last ${String(next)}`);
      await expect(revisions).toHaveValue(String(next));
    } finally {
      await browserApi(
        page,
        'PUT',
        `/api/v1/orgs/${seed.org}/retention`,
        zRetentionPolicy,
        original,
      );
    }
  });

  test('renames the organisation and says who may do it', async () => {
    await page.goto(`/orgs/${drillOrg}/settings`);
    await expect(page.getByLabel('Name', { exact: true })).toHaveValue(drillName);
    await page.getByLabel('Name', { exact: true }).fill(`${drillName} renamed`);
    await page.getByLabel('Name', { exact: true }).press('Tab');
    const done = page.locator('.notice').filter({ hasText: 'Renamed to' });
    await expectStatusIsTextAndAria(page, done);
    drillName = `${drillName} renamed`;
  });

  test('edits the organisation badge: hue, content, image and SVG', async ({}, testInfo) => {
    await exerciseBadge(page, `/orgs/${drillOrg}/settings`, `/api/v1/orgs/${drillOrg}/identity/image`, '.rail .avatar[aria-current="true"]', testInfo);
  });

  test('does not claim an organisation identity when it is unreadable', async () => {
    const orgRead = new RegExp(`/api/v1/orgs/${drillOrg}$`);
    await page.route(orgRead, (route) =>
      route.fulfill({
        status: 500,
        contentType: 'application/json',
        body: JSON.stringify({ error: { code: 'internal', message: 'internal error' } }),
      }),
    );
    try {
      await page.goto(`/orgs/${drillOrg}/settings`);
      // Scoped to the inline page alert: the app-level toast announcer holds a
      // second, always-present role="alert", so a page-wide query resolves two.
      await expect(page.locator('.alert[role="alert"]')).toContainText(
        'This organisation could not be read.',
      );
      await expect(page.getByLabel('Name', { exact: true })).toBeDisabled();
      await expect(page.locator('#org-identity')).not.toContainText('active');
    } finally {
      await page.unroute(orgRead);
    }
  });

  test('disarms organisation deletion while the route identity is pending', async () => {
    const targetName = `Pending org ${Date.now()}`;
    const target = await browserApi(page, 'POST', '/api/v1/orgs', zOrg, { name: targetName });
    await establishSession(page);
    let release: (() => void) | undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const targetRead = new RegExp(`/api/v1/orgs/${target.id}$`);
    await page.route(targetRead, async (route) => {
      await gate;
      await route.continue();
    });
    try {
      await page.goto(`/orgs/${drillOrg}/settings?tab=danger`);
      const danger = page.locator('#org-danger');
      await danger.getByLabel('Delete this organisation').fill(drillName);
      await expect(danger.getByRole('button', { name: 'Delete organisation' })).toBeEnabled();

      // Keeps the Danger zone tab selected across the route identity swap
      // below, so the pending/resolved checks on it stay on a visible tab.
      await page.evaluate((path) => {
        history.pushState(null, '', path);
        dispatchEvent(new PopStateEvent('popstate'));
      }, `/orgs/${target.id}/settings?tab=danger`);
      await expect(page).toHaveURL(new RegExp(`${target.id}/settings\\?tab=danger$`));
      await expect(page.getByLabel('Name', { exact: true })).toHaveValue('');
      const pendingDanger = page.locator('#org-danger');
      await expect(pendingDanger.getByLabel('Delete this organisation')).toHaveValue('');
      await expect(pendingDanger.getByRole('button', { name: 'Delete organisation' })).toBeDisabled();
      if (release === undefined) {
        throw new Error('the organisation-read gate was not installed');
      }
      release();
      await expect(page.getByLabel('Name', { exact: true })).toHaveValue(targetName);
    } finally {
      if (release !== undefined) {
        release();
      }
      await page.unroute(targetRead);
      await browserApi(page, 'DELETE', `/api/v1/orgs/${target.id}`, z.null());
      // Org deletion removes its contained creator grants and therefore kills
      // this principal's sessions. Re-mint before the next serial drill.
      await page.context().clearCookies();
      await page.goto('/');
      await establishSession(page);
    }
  });

  test('deletes the organisation only behind the typed name', async () => {
    await page.goto(`/orgs/${drillOrg}/settings?tab=danger`);
    const danger = page.locator('#org-danger');
    const remove = danger.getByRole('button', { name: 'Delete organisation' });
    await expect(remove).toBeDisabled();
    // The armed state is text, not only a disabled attribute: "why is this
    // button dead" is answerable without seeing it.
    await expect(danger.getByRole('status')).toContainText('Type');

    await danger.getByLabel('Delete this organisation').fill('not the name');
    await expect(remove).toBeDisabled();

    await danger.getByLabel('Delete this organisation').fill(drillName);
    await expect(danger.getByRole('status')).toContainText('The name matches');
    await expect(remove).toBeEnabled();
    const responsePromise = page.waitForResponse(
      (response) =>
        response.request().method() === 'DELETE' &&
        new URL(response.url()).pathname === `/api/v1/orgs/${drillOrg}`,
    );
    await remove.click();
    const response = await responsePromise;
    expect(response.status()).toBe(204);
    drillOrg = '';
    await expect(page.locator('.toast').filter({ hasText: 'Organisation deleted' })).toBeVisible();
    await expect(page.getByRole('heading', { name: 'Sign in to Hikyo', level: 1 })).toBeVisible();
  });

});

test.describe('project settings', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({ storageState: STORAGE_STATE });

  let page: Page;
  let drillProject = '';
  let drillEnv = '';
  let drillName = '';

  const base = () => `/api/v1/orgs/${seed.org}/projects/${drillProject}`;

  test.beforeAll(async ({}, testInfo) => {
    drillName = `drill-${testInfo.project.name}`;
  });

  test.beforeEach(async ({ passkeyPage }) => {
    page = passkeyPage;
    await page.goto('/');
    if (drillProject === '') {
      const project = await browserApi(
        page,
        'POST',
        `/api/v1/orgs/${seed.org}/projects`,
        zProject,
        { name: drillName },
      );
      drillProject = project.id;
      const environment = await browserApi(
        page,
        'POST',
        `${base()}/environments`,
        zEnvironment,
        { name: 'staging' },
      );
      drillEnv = environment.id;
    }
  });

  test.afterAll(async ({ browser }) => {
    if (drillProject === '') {
      return;
    }
    const context = await browser.newContext({ storageState: STORAGE_STATE });
    const cleanupPage = await context.newPage();
    try {
      await withPasskeyPage(cleanupPage, 'shared', async (page) => {
        try {
          if (drillEnv !== '') {
            await browserApi(page, 'DELETE', `${base()}/environments/${drillEnv}`, z.null());
          }
          await browserApi(page, 'DELETE', base(), z.null());
        } catch (error) {
          if (!isBrowserApiStatus(error, 404)) {
            throw error;
          }
        }
        drillProject = '';
        drillEnv = '';
      });
    } finally {
      await context.close();
    }
  });

  test('definitions bundle exports, checks, plans and applies without the CLI', async ({}, testInfo) => {
    await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=policy`);
    const downloadPromise = page.waitForEvent('download');
    await page.getByRole('link', { name: 'Download definitions bundle', exact: true }).click();
    const download = await downloadPromise;
    const path = await download.path();
    if (path === null) throw new Error('No bundle was downloaded');
    const content = await readFile(path, 'utf8');
    const exported = zDefinitionsBundle.parse(JSON.parse(content));
    expect(exported.environments.some((env) => env.name === 'staging')).toBe(true);
    const portable = page.getByRole('link', { name: 'Download portable bundle', exact: true });
    await expect(portable).toHaveAttribute('href', `${base()}/definitions/export?portable=true`);
    await page.getByRole('button', { name: 'Check a bundle', exact: true }).click();
    const dialog = page.getByRole('dialog', { name: 'Definitions bundle', exact: true });
    const upload = dialog.getByLabel('Definitions bundle file (JSON, up to 1 MiB)');
    await upload.setInputFiles({ name: 'definitions.json', mimeType: 'application/json', buffer: Buffer.from(content) });
    await dialog.getByRole('button', { name: 'Check bundle', exact: true }).click();
    await expect(dialog.getByRole('status').filter({ hasText: 'Equal:' })).toBeVisible();
    // New additive environment is an observable schema publish, not a no-op.
    await upload.setInputFiles({ name: 'portable.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify({ format_version: 1, environments: [{ name: 'bundle-preview' }], key_groups: [], keys: [] })) });
    await dialog.getByRole('button', { name: 'Check bundle', exact: true }).click();
    await expect(dialog.getByRole('status').filter({ hasText: 'File ahead:' })).toBeVisible();
    await dialog.getByRole('button', { name: 'Create impact plan' }).click();
    await expect(dialog.getByRole('heading', { name: 'Immutable impact plan' })).toBeVisible();
    expect(await dialog.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);
    await dialog.getByRole('button', { name: 'Review and apply' }).scrollIntoViewIfNeeded();
    for (const colorScheme of ['dark', 'light']) {
      await page.emulateMedia({ colorScheme: colorScheme === 'dark' ? 'dark' : 'light', reducedMotion: 'reduce' });
      await expectNoSeriousAxeViolations(page);
      await page.screenshot({ path: testInfo.outputPath(`definitions-plan-${colorScheme}.png`), fullPage: true });
    }
    await page.screenshot({ path: testInfo.outputPath('definitions-plan.png'), fullPage: true });
    await dialog.getByRole('button', { name: 'Review and apply' }).click();
    await page.getByRole('dialog', { name: 'Apply definitions and publish' }).getByRole('button', { name: 'Apply and publish' }).click();
    await expect(dialog.getByRole('status').filter({ hasText: 'Definitions applied at revision' })).toBeVisible();
    await dialog.getByRole('button', { name: 'Close', exact: true }).click();
    await page.getByRole('tab', { name: 'Environments' }).click();
    await expect(page.locator('#project-environments').getByText('bundle-preview', { exact: true })).toBeVisible();
    const environments = await browserApi(page, 'GET', `${base()}/environments`, zEnvironmentList);
    const created = environments.items.find((environment) => environment.name === 'bundle-preview');
    if (created === undefined) throw new Error('Applied environment is missing');
    await browserApi(page, 'DELETE', `${base()}/environments/${created.id}`, z.null());
  });

  test('definitions apply names the keys it tightened to secret', async () => {
    const name = 'TIGHTENED_BY_APPLY';
    const key = await browserApi(page, 'POST', `${base()}/keys`, z.object({ id: z.string() }), {
      name,
      classification: 'config',
      folder_path: '',
      description: '',
      declaration: { rule: { type: 'string' } },
    });
    await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=policy`);
    const downloadPromise = page.waitForEvent('download');
    await page.getByRole('link', { name: 'Download definitions bundle', exact: true }).click();
    const path = await (await downloadPromise).path();
    if (path === null) throw new Error('No bundle was downloaded');
    const bundle = zDefinitionsBundle.parse(JSON.parse(await readFile(path, 'utf8')));
    const tightened = JSON.stringify(
      { ...bundle, keys: bundle.keys.map((entry) => (entry.name === name ? { ...entry, classification: 'secret' } : entry)) },
      (_, value: unknown) => (typeof value === 'bigint' ? Number(value) : value),
    );
    await page.getByRole('button', { name: 'Check a bundle', exact: true }).click();
    const dialog = page.getByRole('dialog', { name: 'Definitions bundle', exact: true });
    await dialog.getByLabel('Definitions bundle file (JSON, up to 1 MiB)').setInputFiles({ name: 'tighten.json', mimeType: 'application/json', buffer: Buffer.from(tightened) });
    await dialog.getByRole('button', { name: 'Check bundle', exact: true }).click();
    await dialog.getByRole('button', { name: 'Create impact plan' }).click();
    await dialog.getByRole('button', { name: 'Review and apply' }).click();
    await page.getByRole('dialog', { name: 'Apply definitions and publish' }).getByRole('button', { name: 'Apply and publish' }).click();
    await expect(dialog.getByRole('status').filter({ hasText: `Reclassified ${name} as secret. Tightening cannot un-disclose` })).toBeVisible();
    await browserApi(page, 'DELETE', `${base()}/keys/${key.id}`, z.null());
  });

  test('definitions bundle shows stale-base, Git governance and publish refusals', async () => {
    const makeFile = (baseRevision?: number) => ({ name: 'definitions.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify({ format_version: 1, base_revision: baseRevision, environments: [], key_groups: [], keys: [] })) });
    await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=policy`);
    await page.getByRole('button', { name: 'Check a bundle', exact: true }).click();
    const dialog = page.getByRole('dialog', { name: 'Definitions bundle', exact: true });
    const upload = dialog.getByLabel('Definitions bundle file (JSON, up to 1 MiB)');
    await upload.setInputFiles(makeFile(0));
    await dialog.getByRole('button', { name: 'Check bundle', exact: true }).click();
    await dialog.getByRole('button', { name: 'Create impact plan' }).click();
    await expect(dialog.getByRole('alert').filter({ hasText: 're-export and rebase' })).toBeVisible();
    await upload.setInputFiles(makeFile());
    await dialog.getByRole('button', { name: 'Check bundle', exact: true }).click();
    await dialog.getByRole('button', { name: 'Create impact plan' }).click();
    await page.route(`**${base()}/definitions/plans/*/apply`, (route) => route.fulfill({ status: 404, json: { error: { code: 'not_found', message: 'not found' } } }));
    await dialog.getByRole('button', { name: 'Review and apply' }).click();
    await page.getByRole('dialog', { name: 'Apply definitions and publish' }).getByRole('button', { name: 'Apply and publish' }).click();
    await expect(dialog.getByRole('alert').filter({ hasText: 'publish on every affected environment' })).toBeVisible();
    await page.unroute(`**${base()}/definitions/plans/*/apply`);
    await dialog.getByRole('button', { name: 'Close', exact: true }).click();
    try {
      await browserApi(page, 'PUT', `${base()}/definitions/settings`, zDefinitionsSettings, { definitions_source: 'git' });
      await page.reload();
      await page.getByRole('button', { name: 'Check a bundle', exact: true }).click();
      await expect(dialog.getByRole('alert').filter({ hasText: 'Browser apply is refused' })).toBeVisible();
      await upload.setInputFiles(makeFile());
      await dialog.getByRole('button', { name: 'Check bundle', exact: true }).click();
      await dialog.getByRole('button', { name: 'Create impact plan' }).click();
      await expect(dialog.getByRole('button', { name: 'Review and apply' })).toBeDisabled();
    } finally {
      await browserApi(page, 'PUT', `${base()}/definitions/settings`, zDefinitionsSettings, { definitions_source: 'db' });
    }
  });

  test('edits the project badge: hue, content, image and SVG', async ({}, testInfo) => {
    await exerciseBadge(page, `/orgs/${seed.org}/projects/${drillProject}/settings`, `${base()}/identity/image`, '.project-avatar[aria-current="true"]', testInfo);
  });

  test('renames the project and leaves the identifier alone', async () => {
    await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=metadata`);
    await expect(
      page.getByRole('heading', { name: new RegExp(`^Project settings\\s*·?\\s*${drillName}$`), level: 1 }),
    ).toBeVisible();
    const before = page.url();

    await page.getByLabel('Name', { exact: true }).fill(`${drillName}-renamed`);
    await page.getByLabel('Name', { exact: true }).press('Tab');
    await expect(page.locator('.notice').filter({ hasText: 'Renamed to' })).toBeVisible();
    drillName = `${drillName}-renamed`;
    await expect(page).toHaveURL(before);
  });

  test('creates, renames, clones, reorders, and deletes an environment through the SPA', async () => {
    // The four lifecycle operations driven entirely through the rendered
    // "Manage" disclosure, against the real server (#623 restores this surface).
    // Every environment here is created and destroyed within the test, so the
    // shared `staging` drill environment the other tests depend on is untouched.
    await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=environments`);
    const panel = page.locator('#project-environments');
    const created = 'lifecycle';
    const renamed = 'lifecycle-renamed';
    const clone = 'lifecycle-clone';

    // Create through the SPA form.
    await panel.getByLabel('New environment name').fill(created);
    await panel.getByRole('button', { name: 'Create' }).click();
    await expect(
      page.locator('.notice').filter({ hasText: `Environment ${created} created.` }),
    ).toBeVisible();

    // Each row is addressed by the environment its summary names, never as
    // "the open panel": more than one disclosure can be open at a time, so an
    // open-panel locator is ambiguous by construction.
    const row = (name: string) =>
      panel
        .locator('details.environment-lifecycle')
        .filter({ has: page.getByText(`Manage ${name}`, { exact: true }) });

    // Open its disclosure once. The id is stable across rename and clone, so the
    // same <details> stays open for all three actions below the summary.
    await panel.locator('summary', { hasText: `Manage ${created}` }).click();

    await row(created).getByLabel(`New name for ${created}`).fill(renamed);
    await row(created).getByRole('button', { name: 'Rename environment' }).click();
    await expect(
      page.locator('.notice').filter({ hasText: `renamed to ${renamed}` }),
    ).toBeVisible();

    const open = row(renamed);
    await open.getByLabel(`Clone ${renamed} into`).fill(clone);
    await open.getByRole('button', { name: 'Clone environment' }).click();
    await expect(page.locator('.notice').filter({ hasText: `cloned to ${clone}` })).toBeVisible();

    // Reorder: the renamed row is not first (staging precedes it), so Move up is
    // live and sends the whole ordered set.
    await open.getByRole('button', { name: `Move ${renamed} up` }).click();
    await expect(
      page.locator('.notice').filter({ hasText: `Environment ${renamed} moved up` }),
    ).toBeVisible();

    // Typed-name delete of both environments this test created, through the SPA.
    // The renamed row's disclosure is still open from the actions above, so
    // delete it in place; the clone's is closed, so open it first.
    await open.getByLabel(`Delete ${renamed}`).fill(renamed);
    await open.getByRole('button', { name: 'Delete environment' }).click();
    await expect(
      page.locator('.notice').filter({ hasText: `Environment ${renamed} deleted.` }),
    ).toBeVisible();
    // The notice claims the row is gone, so hold it to that before touching the
    // next one.
    await expect(row(renamed)).toHaveCount(0);

    await panel.locator('summary', { hasText: `Manage ${clone}` }).click();
    const cloneRow = row(clone);
    await cloneRow.getByLabel(`Delete ${clone}`).fill(clone);
    await cloneRow.getByRole('button', { name: 'Delete environment' }).click();
    await expect(
      page.locator('.notice').filter({ hasText: `Environment ${clone} deleted.` }),
    ).toBeVisible();
  });

  test('rotates the project DEK and re-encrypts, resuming across a reload', async () => {
    // The project-scoped half of remote cryptographic maintenance (#503),
    // against the real server. Both jobs are content-invisible: they re-wrap
    // this project's ciphertext without touching its plaintext.
    await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=keys`);
    const keys = page.locator('#project-keys');

    await keys.getByRole('button', { name: 'Rotate the project DEK' }).click();
    const dialog = page.getByRole('dialog');
    await expect(dialog).toContainText('incomplete until');
    await dialog.getByRole('button', { name: 'Rotate the DEK' }).click();
    await expect(page.getByRole('dialog')).toBeHidden();
    await expect(page.locator('.notice')).toContainText("This project's DEK was rotated");

    // Reload BEFORE re-encrypting: the pending walk lives only in the server's
    // cursor now. A fresh page with no client state must resume it to a clean
    // complete end, the interrupted-then-resumed recovery.
    await page.reload();
    await keys.getByRole('button', { name: 'Re-encrypt the project' }).click();
    await expect(page.locator('.notice')).toContainText('Project re-encryption complete');

    // Idempotent: a further run moves nothing.
    await keys.getByRole('button', { name: 'Re-encrypt the project' }).click();
    await expect(page.locator('.notice')).toContainText(
      'nothing to move; all ciphertext is already on the active DEK version',
    );
  });

  test('protects an environment through the compact policy controls', async () => {
    const settingsPath = `${base()}/environments/${drillEnv}/settings`;
    const original = await browserApi(page, 'GET', settingsPath, zEnvironmentSettings);
    await browserApi(
      page,
      'PUT',
      settingsPath,
      zEnvironmentSettings,
      {
        protected: false,
        reauth_window_seconds: 300,
      },
    );
    try {
      await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=policy`);
      const policy = page.locator('#project-policy');
      const environment = policy.getByRole('button', { name: 'staging' });
      await expect(environment).toHaveAttribute('aria-pressed', 'false');
      await expect(policy.getByLabel('Reveal reauth window')).toHaveValue('900');

      await environment.click();
      const protectedNotice = page.locator('.notice').filter({ hasText: 'staging is now protected' });
      await expectStatusIsTextAndAria(page, protectedNotice);
      await expect(policy.getByRole('button', { name: /staging/ })).toHaveAttribute(
        'aria-pressed',
        'true',
      );

      await policy.getByRole('button', { name: /staging/ }).click();
      await expect(
        page.locator('.notice').filter({ hasText: 'staging is no longer protected' }),
      ).toBeVisible();
      await policy.getByLabel('Reveal reauth window').selectOption('300');
      await expect(
        page.locator('.notice').filter({ hasText: 'changed to 5 minutes' }),
      ).toBeVisible();
    } finally {
      await browserApi(page, 'PUT', settingsPath, zEnvironmentSettings, original);
    }
  });

  test('persists Git-governed definitions and explains the read-only boundary', async () => {
    await page.emulateMedia({ colorScheme: 'dark' });
    try {
      await browserApi(page, 'PUT', `${base()}/definitions/settings`, zDefinitionsSettings, {
        definitions_source: 'db',
      });
      await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=policy`);
      const policy = page.locator('#project-policy');
      const source = policy.getByLabel('Definitions source');
      await expect(source).toHaveValue('db');

      // Select by contract value: labels are presentation and may be localised.
      await source.selectOption('git');
      const gitNotice = policy.getByRole('alert').filter({
        hasText:
          'Definitions for this project are managed in Git: changes arrive through `definitions plan` / `definitions apply`.',
      });
      await expect(gitNotice.locator('span').last()).toHaveText(
        'Definitions for this project are managed in Git: changes arrive through `definitions plan` / `definitions apply`.',
      );
      await expect(source).toHaveValue('git');

      await page.reload();
      const persistedPolicy = page.locator('#project-policy');
      const persistedSource = persistedPolicy.getByLabel('Definitions source');
      await expect(persistedSource).toHaveValue('git');
      const persistedNotice = persistedPolicy.getByRole('alert').filter({
        hasText:
          'Definitions for this project are managed in Git: changes arrive through `definitions plan` / `definitions apply`.',
      });
      await expect(persistedNotice).toBeVisible();

      const heading = page.getByRole('heading', {
        name: new RegExp(`^Project settings\\s*·?\\s*${drillName}$`),
        level: 1,
      });
      await expectPinnedAssertionSet(page, {
        flow: 'chrome-settings',
        surface: 'project-settings',
        theme: 'dark',
        text: [heading, persistedNotice, persistedPolicy.locator('.settings-row__detail').first()],
        radii: [
          [persistedPolicy, 'container'],
          [persistedSource, 'control'],
        ],
        fonts: [
          [heading, 'ui'],
          [persistedPolicy.locator('.settings-row__detail').first(), 'mono'],
        ],
        colours: [
          [heading, 'color', '--tx'],
          [persistedPolicy, 'backgroundColor', '--bg-panel'],
          [persistedPolicy, 'borderTopColor', '--panel-line'],
        ],
        hairlines: [persistedPolicy],
        // The Name control lives on the Metadata tab, hidden while Policy is
        // selected; the Definitions-source select is on this tab and the same
        // control density, so it stands in.
        density: [[persistedSource, '--control']],
      });

      // project-settings remains capable of changing its own governance mode.
      await persistedSource.selectOption('db');
      await expect(persistedSource).toHaveValue('db');
      await expect(persistedNotice).toHaveCount(0);
      await page.reload();
      await expect(page.locator('#project-policy').getByLabel('Definitions source')).toHaveValue(
        'db',
      );
    } finally {
      await browserApi(page, 'PUT', `${base()}/definitions/settings`, zDefinitionsSettings, {
        definitions_source: 'db',
      });
      await page.emulateMedia({ colorScheme: null });
    }
  });

  test('keeps compact policy controls disabled while an environment is unreadable', async () => {
    const settingsPath = `${base()}/environments/${drillEnv}/settings`;
    await page.route(`**${settingsPath}`, async (route) => {
      if (route.request().method() === 'GET') {
        await route.fulfill({
          status: 404,
          contentType: 'application/json',
          body: JSON.stringify({ error: { code: 'not_found', message: 'not found' } }),
        });
        return;
      }
      await route.continue();
    });
    try {
      await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=policy`);
      const policy = page.locator('#project-policy');
      await expect(policy.getByText("This environment's policy could not be read.")).toBeVisible();
      await expect(policy.getByRole('button', { name: 'staging' })).toBeDisabled();
    } finally {
      await page.unroute(`**${settingsPath}`);
    }
  });

  for (const refusal of [
    { status: 403, code: 'forbidden', text: 'not permitted to read' },
    { status: 500, code: 'internal', text: 'failed to load' },
  ]) {
    test(`surfaces a ${refusal.status} environment-policy read as an alert`, async () => {
      const settingsPath = `${base()}/environments/${drillEnv}/settings`;
      await page.route(`**${settingsPath}`, async (route) => {
        if (route.request().method() === 'GET') {
          await route.fulfill({
            status: refusal.status,
            contentType: 'application/json',
            body: JSON.stringify({ error: { code: refusal.code, message: refusal.code } }),
          });
          return;
        }
        await route.continue();
      });
      try {
        await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=policy`);
        const policy = page.locator('#project-policy');
        await expect(policy.getByRole('alert').filter({ hasText: refusal.text })).toBeVisible();
        await expect(policy.getByRole('button', { name: 'staging' })).toBeDisabled();
      } finally {
        await page.unroute(`**${settingsPath}`);
      }
    });
  }

  test('does not turn failed dependencies into empty or generic retention state', async () => {
    const environmentsRead = new RegExp(`${base()}/environments$`);
    const orgRetentionRead = new RegExp(`/api/v1/orgs/${seed.org}/retention$`);
    const fault = {
      status: 500,
      contentType: 'application/json',
      body: JSON.stringify({ error: { code: 'internal', message: 'internal error' } }),
    };
    await page.route(environmentsRead, (route) => route.fulfill(fault));
    await page.route(orgRetentionRead, (route) => route.fulfill(fault));
    try {
      await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=policy`);
      await expect(
        page.locator('#project-policy').getByRole('alert').filter({
          hasText: 'environments could not be read',
        }),
      ).toBeVisible();
      await expect(page.getByText('This project holds no environments yet.')).toHaveCount(0);
      await expect(page.locator('#project-retention').getByRole('alert')).toContainText(
        'organisation retention cap could not be read',
      );
      await expect(
        page.getByText('The organisation cap decides what this project may keep.'),
      ).toHaveCount(0);
    } finally {
      await page.unroute(environmentsRead);
      await page.unroute(orgRetentionRead);
    }
  });

  test('saves and clears compact project retention', async () => {
    const retentionPath = `${base()}/retention`;
    const original = await browserApi(page, 'GET', retentionPath, zProjectRetentionPolicy);
    try {
      await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=policy`);
      const retention = page.locator('#project-retention');
      const mode = retention.getByLabel('Retention mode');
      await mode.selectOption('custom');
      await expect(page.locator('.notice').filter({ hasText: 'Revision retention saved' })).toBeVisible();

      const revisions = retention.getByLabel('Revisions kept per environment');
      await revisions.fill('2');
      await revisions.press('Tab');
      await expect(page.locator('.notice').filter({ hasText: 'Revision retention saved' })).toBeVisible();
      await expect(retention).toContainText('custom');

      await mode.selectOption('inherit');
      await expect(page.locator('.notice').filter({ hasText: 'Revision retention saved' })).toBeVisible();
      await expect(revisions).toHaveCount(0);
    } finally {
      await browserApi(page, 'PUT', retentionPath, zProjectRetentionPolicy, {
        inherited: original.inherited,
        max_age_seconds: original.inherited ? null : original.max_age_seconds,
        last_revisions: original.inherited ? null : original.last_revisions,
      });
    }
  });

  test('disarms typed-name deletion when route identity changes', async () => {
    await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=metadata`);
    await expect(page.getByLabel('Name', { exact: true })).toHaveValue(drillName);
    await page.getByRole('tab', { name: 'Danger zone' }).click();
    const danger = page.locator('#project-danger');
    await danger.getByLabel('Delete this project').fill(drillName);
    await expect(danger.getByRole('button', { name: 'Delete project' })).toBeEnabled();

    // Metadata, not Danger zone: the route identity swap below is checked
    // against the Name field, which lives on the Metadata tab.
    const target = `/orgs/${seed.org}/projects/${seed.project}/settings?tab=metadata`;
    const projectRead = new RegExp(
      `/api/v1/orgs/${seed.org}/projects/${seed.project}$`,
    );
    await page.route(projectRead, (route) =>
      route.fulfill({
        status: 500,
        contentType: 'application/json',
        body: JSON.stringify({ error: { code: 'internal', message: 'internal error' } }),
      }),
    );
    try {
      await page.evaluate((path) => {
        history.pushState(null, '', path);
        dispatchEvent(new PopStateEvent('popstate'));
      }, target);
      await expect(page).toHaveURL(new RegExp(`${seed.project}/settings`));
      await expect(page.getByLabel('Name', { exact: true })).toHaveValue('');
      await expect(page.getByLabel('Name', { exact: true })).toBeDisabled();
      // Unknown permission hides the destructive surface entirely.
      await expect(page.locator('#project-danger')).toHaveCount(0);
      await expect(page.getByRole('button', { name: 'Delete project' })).toHaveCount(0);
    } finally {
      await page.unroute(projectRead);
    }
  });

  test('disarms typed-name deletion between successfully loaded projects with the same name', async () => {
    const otherOrg = await browserApi(page, 'POST', '/api/v1/orgs', zOrg, {
      name: `Same-name holder ${Date.now()}`,
    });
    await establishSession(page);
    const otherProject = await browserApi(
      page,
      'POST',
      `/api/v1/orgs/${otherOrg.id}/projects`,
      zProject,
      { name: drillName },
    );
    try {
      await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=danger`);
      const danger = page.locator('#project-danger');
      await danger.getByLabel('Delete this project').fill(drillName);
      await expect(danger.getByRole('button', { name: 'Delete project' })).toBeEnabled();

      await page.goto(`/orgs/${otherOrg.id}/projects/${otherProject.id}/settings?tab=metadata`);
      await expect(page.getByLabel('Name', { exact: true })).toHaveValue(drillName);
      await page.getByRole('tab', { name: 'Danger zone' }).click();
      const switched = page.locator('#project-danger');
      await expect(switched.getByLabel('Delete this project')).toHaveValue('');
      await expect(switched.getByRole('button', { name: 'Delete project' })).toBeDisabled();
    } finally {
      await browserApi(
        page,
        'DELETE',
        `/api/v1/orgs/${otherOrg.id}/projects/${otherProject.id}`,
        z.null(),
      );
      await browserApi(page, 'DELETE', `/api/v1/orgs/${otherOrg.id}`, z.null());
      await page.context().clearCookies();
      await page.goto('/');
      await establishSession(page);
    }
  });

  test('refuses to delete a project while it still contains an environment', async () => {
    await page.goto(`/orgs/${seed.org}/projects/${drillProject}/settings?tab=danger`);
    const danger = page.locator('#project-danger');
    await danger.getByLabel('Delete this project').fill(drillName);
    await danger.getByRole('button', { name: 'Delete project' }).click();
    const refusal = page.getByRole('alert').filter({ hasText: 'never cascades' });
    await expect(refusal).toBeVisible();
  });

});

test.describe('settings flow visual contract', () => {
  test.use({ storageState: STORAGE_STATE });

  // Registry-derived: adding a claimed surface adds its pinned checks here.
  for (const surface of SETTINGS_SURFACES) {
    for (const scheme of ['dark', 'light'] as const) {
      test(`meets the pinned assertion set on ${surface.label} (${scheme})`, async ({ page }) => {
        await page.emulateMedia({ colorScheme: scheme });
        try {
          const path = generatePath(surface.path, { org: seed.org, project: seed.project });
          // Project settings' Name control lives on the Metadata tab, not the
          // default Identity tab; org settings' equivalent is on its default.
          await page.goto(surface.id === 'project-settings' ? `${path}?tab=metadata` : path);
          const heading = page.getByRole('heading', {
            name: surface.id === 'org-settings'
              ? /^Organisation settings\s*·?\s*/
              : /^Project settings\s*·?\s*/,
            level: 1,
          });
          // Hidden tab panels stay mounted: measure the visible one.
          const well = page.locator('.tabpanel__section:not([hidden]) .panel').first();
          const control = surface.id === 'org-settings'
            ? page.locator('#org-identity').getByLabel('Name', { exact: true })
            : page.locator('#project-metadata input').first();
          // Org identity's rows carry a mono metadata line; project Metadata
          // is a bare form with none.
          const metadata = surface.id === 'org-settings'
            ? [well.locator('.settings-row__detail').first()]
            : [];

          await expectPinnedAssertionSet(page, {
            flow: 'chrome-settings',
            surface: surface.id,
            theme: scheme,
            text: [
              heading,
              page.locator('.page__lede'),
              ...metadata,
            ],
            radii: [
              [well, 'container'],
              [control, 'control'],
            ],
            fonts: [
              [heading, 'ui'],
              ...metadata.map((line) => [line, 'mono'] as const),
            ],
            colours: [
              [heading, 'color', '--tx'],
              [well, 'backgroundColor', '--bg-panel'],
              [well, 'borderTopColor', '--panel-line'],
            ],
            hairlines: [well],
            density: [[control, '--control']],
          });
        } finally {
          await page.emulateMedia({ colorScheme: null });
        }
      });
    }
  }
});

// #807 admin parity: the fixture mints through the real server with exact
// delegation consent. The application only lists/revokes metadata and edits
// the instance ceiling. This runs in both existing viewport projects in CI.
test.describe('developer credential administration', () => {
  test.use({ storageState: STORAGE_STATE, sharedSession: true });

  test('refuses administration for a human without project or instance authority', async ({ browser, page }) => {
    const member = await enrolledAccount(browser, 'developer-admin-denial', 'org');
    await signInAs(page, member);
    await page.goto(`/orgs/${seed.org}/projects/${seed.project}/settings?tab=developer-credentials`);
    const projectPanel = page.locator('#project-developer-credentials');
    await expect(projectPanel).toContainText('not disclosed to this session');
    await expect(projectPanel.getByRole('table')).toHaveCount(0);
    await expect(projectPanel.getByRole('button', { name: /^Revoke / })).toHaveCount(0);
    await page.goto('/instance?tab=developer-credentials');
    const policyPanel = page.locator('#instance-developer-credentials');
    await expect(policyPanel).toContainText('This session lacks the required permission or second-factor assurance.');
    await expect(policyPanel.getByRole('button', { name: 'Edit developer credential policy', exact: true })).toHaveCount(0);
  });

  test('clamps durable expiry through policy, then revokes from project settings', async ({ passkeyPage: page }, testInfo) => {
    // The shared fixture ledger may need one new TOTP step for fresh consent.
    testInfo.setTimeout(testInfo.timeout + TOTP_STEP_MS);
    const base = `/api/v1/orgs/${seed.org}/projects/${seed.project}`;
    const policyPath = '/api/v1/instance/developer-credential-policy';
    await page.goto('/');
    const original = await browserApi(page, 'GET', policyPath, zDeveloperCredentialPolicy);
    const lifetime = Number(original.max_lifetime_seconds);
    expect(lifetime).toBeGreaterThan(1);
    const lowered = Math.max(1, Math.floor(lifetime / 2));
    const revision = await browserApi(page, 'GET', `${base}/environments/${seed.dev}/revisions/latest`, zRevisionDetail);
    const keyIds = revision.keys.map((key) => key.key_id);
    await browserApi(page, 'POST', '/api/v1/auth/reauth/totp', zReauthResult, {
      purpose: 'developer-credential', environment_id: seed.dev, key_ids: keyIds,
      developer_credential: { lifetime_seconds: lifetime, consent_current_and_future: true },
      code: await nextTotpCode(),
    });
    const minted = await browserApi(page, 'POST', `${base}/environments/${seed.dev}/developer-credentials`, zMintDeveloperCredentialResult, {
      key_ids: keyIds, lifetime_seconds: lifetime, consent_current_and_future: true,
    });
    const id = minted.credential.id;
    try {
      const delivery = await fetch(`${BASE_URL}${base}/environments/${seed.dev}/delivery`, {
        headers: { Authorization: `Bearer ${minted.value}` },
      });
      expect(delivery.status).toBe(200);
      await delivery.body?.cancel();
      await page.goto(`/orgs/${seed.org}/projects/${seed.project}/settings?tab=developer-credentials`);
      const panel = page.locator('#project-developer-credentials');
      const row = panel.getByRole('row').filter({ has: page.getByRole('button', { name: `Revoke ${id}`, exact: true }) });
      // Names lead, and each ID stays reachable as the element's title.
      await expect(row.locator(`[title="${minted.credential.authority_principal_id}"]`)).toBeVisible();
      await expect(row.locator(`[title="${seed.dev}"]`)).toBeVisible();
      expect((await page.locator('body').innerText()).includes(minted.value)).toBe(false);
      await expectNoSeriousAxeViolations(page);
      await expectTouchTargets(page, [panel.getByRole('button', { name: `Revoke ${id}`, exact: true })]);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
      await row.scrollIntoViewIfNeeded();
      await page.screenshot({ path: testInfo.outputPath('developer-credentials-project.png'), fullPage: true });

      await page.goto('/instance?tab=developer-credentials');
      await page.getByRole('button', { name: 'Edit developer credential policy', exact: true }).click();
      const input = page.getByLabel('Maximum developer credential lifetime (seconds)', { exact: true });
      await expect(input).toHaveValue(String(lifetime));
      await input.fill('28801');
      await page.getByRole('button', { name: 'Review developer credential policy', exact: true }).click();
      await expect(input).toBeInvalid();
      await expect(page.getByRole('dialog', { name: 'Change developer credential ceiling?' })).toBeHidden();
      await input.fill(String(lowered));
      await page.getByRole('button', { name: 'Review developer credential policy', exact: true }).click();
      const confirmation = page.getByRole('dialog', { name: 'Change developer credential ceiling?' });
      await expect(confirmation).toContainText('may expire immediately');
      await expectNoSeriousAxeViolations(page);
      await expectTouchTargets(page, [confirmation.getByRole('button', { name: 'Apply developer credential policy', exact: true }), confirmation.getByRole('button', { name: 'Cancel', exact: true })]);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
      await page.screenshot({ path: testInfo.outputPath('developer-policy-confirmation.png'), fullPage: true });
      await confirmation.getByRole('button', { name: 'Apply developer credential policy', exact: true }).click();
      await expect(confirmation).toBeHidden();
      await expect(page.locator('#instance-developer-credentials')).toContainText(`Developer credential ceiling saved: ${lowered} seconds`);
      const clamped = await browserApi(page, 'GET', `${base}/developer-credentials`, zDeveloperCredentialList);
      const reduced = clamped.items.find((credential) => credential.id === id);
      if (reduced === undefined) throw new Error('The minted developer credential disappeared');
      expect(Date.parse(reduced.expires_at)).toBe(Date.parse(minted.credential.created_at) + lowered * 1000);

      // Restore through the same UI and prove the old expiry does not return.
      await page.getByRole('button', { name: 'Edit developer credential policy', exact: true }).click();
      await input.fill(String(lifetime));
      await page.getByRole('button', { name: 'Review developer credential policy', exact: true }).click();
      await confirmation.getByRole('button', { name: 'Apply developer credential policy', exact: true }).click();
      await expect(confirmation).toBeHidden();
      const raised = await browserApi(page, 'GET', `${base}/developer-credentials`, zDeveloperCredentialList);
      expect(raised.items.find((credential) => credential.id === id)?.expires_at).toBe(reduced.expires_at);

      await page.goto(`/orgs/${seed.org}/projects/${seed.project}/settings?tab=developer-credentials`);
      await panel.getByRole('button', { name: `Revoke ${id}`, exact: true }).click();
      const revoke = page.getByRole('dialog', { name: 'Revoke developer credential?' });
      await expect(revoke.locator(`[title="${id}"]`)).toBeVisible();
      await revoke.getByRole('button', { name: 'Cancel', exact: true }).click();
      const untouched = await browserApi(page, 'GET', `${base}/developer-credentials`, zDeveloperCredentialList);
      expect(untouched.items.find((credential) => credential.id === id)?.revoked_at).toBeUndefined();
      await panel.getByRole('button', { name: `Revoke ${id}`, exact: true }).click();
      await revoke.getByRole('button', { name: 'Revoke credential', exact: true }).click();
      await expect(panel).toContainText('Developer credential revoked. Its next fetch will be refused.');
      await page.reload();
      await expect(panel.getByRole('button', { name: `Revoke ${id}`, exact: true })).toHaveCount(0);
      const revoked = await browserApi(page, 'GET', `${base}/developer-credentials`, zDeveloperCredentialList);
      expect(revoked.items.find((credential) => credential.id === id)?.revoked_at).toBeDefined();
      const refusedDelivery = await fetch(`${BASE_URL}${base}/environments/${seed.dev}/delivery`, {
        headers: { Authorization: `Bearer ${minted.value}` },
      });
      expect(refusedDelivery.status).toBe(401);
      await refusedDelivery.body?.cancel();
      expect((await page.locator('body').innerText()).includes(minted.value)).toBe(false);
      await expectNoSeriousAxeViolations(page);
    } finally {
      // Restore the shared policy and drop the credential independently: a step that
      // fails must not skip the other one, and cleanup must not replace the test failure.
      await browserApi(page, 'PUT', policyPath, zDeveloperCredentialPolicy, { max_lifetime_seconds: lifetime }).catch(() => undefined);
      await browserApi(page, 'DELETE', `${base}/developer-credentials/${id}`, z.null()).catch(() => undefined);
    }
  });
});
