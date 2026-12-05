import { expect, test, type Page } from '@playwright/test';
import { zProjectList, zRetentionHealth, zWhoAmI } from '@hikyo/zod';

import type { RetentionHealth } from '../../src/api/retention.ts';
import {
  expectInteractiveAssertionSet,
  expectNoSeriousAxeViolations,
  expectPinnedAssertionSet,
  expectStatusIsTextAndAria,
} from '../fixtures/assertions.ts';
import { ADMIN, STORAGE_STATE } from '../fixtures/instance.ts';
import { withPasskeyPage } from '../fixtures/passkey.ts';
import { surfacesForFlow } from '../registry.ts';


/**
 * Flow: the application chrome (registry surfaces `overview`, `projects`,
 * `settings`).
 *
 * The skeleton's contract is navigation, not content: every section is
 * reachable, the account entry works, the theme is switchable, and the whole
 * thing survives a phone viewport. The pinned assertion set runs over every
 * control the flow touches.
 *
 * These tests start from a session minted once in global setup rather than
 * driving the login form each time. Signing in is the login flow's subject,
 * and the instance's per-source throttle (ten attempts a minute) means a suite
 * that re-authenticates per test would eventually be measuring the throttle.
 */

/** openNav reveals the sidebar, which is a disclosure on a phone. */
async function openNav(page: Page): Promise<void> {
  const navigation = page.getByRole('navigation', { name: 'Sections', exact: true });
  const toggle = page.getByRole('button', { name: 'Menu' });
  await expect
    .poll(async () => (await navigation.isVisible()) || (await toggle.isVisible()))
    .toBe(true);
  // The phone drawer is driven by its toggle's state, not by whether the
  // navigation is still painted: a drawer that is sliding shut after a
  // navigation is visible for a moment and then gone.
  if ((await toggle.isVisible()) && (await toggle.getAttribute('aria-expanded')) !== 'true') {
    await toggle.click();
  }
  await expect(navigation).toBeVisible();
}

/** Override only scenario facts while preserving the live generated response contract. */
async function mockRetentionHealth(
  page: Page,
  overrides: Partial<RetentionHealth>,
): Promise<void> {
  await page.route('**/api/v1/instance/retention-health', async (route) => {
    const response = await route.fetch();
    const health = zRetentionHealth.parse(await response.json());
    await route.fulfill({ response, json: { ...health, diagnostics: [], ...overrides } });
  });
}

test.describe('project directory resilience', () => {
  test.use({ storageState: STORAGE_STATE });

  test('shows pending, failed and successful-empty reads in the landing page and navigation', async ({ page }, testInfo) => {
    let release: (() => void) | undefined;
    const pending = new Promise<void>((resolve) => { release = resolve; });
    let fail = true;
    await page.route('**/api/v1/orgs/*/projects', async (route) => {
      await pending;
      await route.fulfill(fail
        ? { status: 500, json: { error: { code: 'internal_error' } } }
        : { status: 200, json: { items: [], count: 0 } });
    });
    try {
      await page.goto('/');
      const main = page.locator('#content');
      await expect(main.getByRole('status').filter({ hasText: 'Loading projects' })).toBeVisible();
      await expect(main.getByRole('link', { name: 'Choose a project' })).toHaveCount(0);
      await testInfo.attach('projects-pending', { body: await page.screenshot({ path: testInfo.outputPath('projects-pending.png') }), contentType: 'image/png' });
      await openNav(page);
      const directory = page.locator('.sidebar__section--projects');
      await expect(directory.getByRole('status')).toContainText('Loading projects');
      release?.();
      await expect(directory.getByRole('alert')).toContainText('Projects could not be loaded');
      await expect(main.locator('[role="alert"]')).toContainText('Projects could not be loaded');
      await expect(directory).not.toContainText('No projects yet');
      await expect(main).not.toContainText('No projects yet');
      await expectNoSeriousAxeViolations(page);
      await expectInteractiveAssertionSet(page);
      fail = false;
      const retry = directory.getByRole('button', { name: 'Retry projects', exact: true });
      await retry.focus();
      await testInfo.attach('projects-error', { body: await page.screenshot({ path: testInfo.outputPath('projects-error.png') }), contentType: 'image/png' });
      await retry.press('Enter');
      await expect(directory.getByRole('status')).toContainText('No projects yet');
      await expect(directory.getByRole('alert')).toHaveCount(0);
      if (testInfo.project.name === 'mobile') {
        await page.getByRole('button', { name: 'Close navigation' }).click();
      }
      await expect(main.getByRole('status')).toContainText('No projects yet');
      await expect(main.getByRole('link', { name: 'Choose a project' })).toBeVisible();
      await expectNoSeriousAxeViolations(page);
      await testInfo.attach('projects-empty', { body: await page.screenshot({ path: testInfo.outputPath('projects-empty.png') }), contentType: 'image/png' });
    } finally {
      release?.();
    }
  });

  test('recovers an HTTP 500 to the real project list or its single-project destination', async ({ page }, testInfo) => {
    let fail = true;
    const recovered: { items: Array<{ id: string; org_id: string; name: string }> | null } = { items: null };
    await page.route('**/api/v1/orgs/*/projects', async (route) => {
      if (fail) {
        await route.fulfill({ status: 500, json: { error: { code: 'internal_error' } } });
        return;
      }
      const response = await route.fetch();
      expect(response.ok()).toBe(true);
      const listing = zProjectList.parse(await response.json());
      recovered.items = listing.items;
      await route.fulfill({ response });
    });
    await page.goto('/');
    const main = page.locator('#content');
    await expect(main.getByRole('alert')).toContainText('Projects could not be loaded');
    await expect(main.getByRole('link', { name: 'Choose a project' })).toHaveCount(0);
    await main.getByRole('button', { name: 'Retry projects', exact: true }).focus();
    await testInfo.attach('projects-error-main', { body: await page.screenshot({ path: testInfo.outputPath('projects-error-main.png') }), contentType: 'image/png' });
    fail = false;
    await main.getByRole('button', { name: 'Retry projects', exact: true }).click();
    await expect.poll(() => recovered.items !== null).toBe(true);
    const items = recovered.items;
    if (items === null || items.length === 0) throw new Error('The seeded organisation must hold a project');
    if (items.length === 1) {
      const only = items[0];
      if (only === undefined) throw new Error('The recovered project is missing');
      await expect(page).toHaveURL(new RegExp(`/orgs/${only.org_id}/projects/${only.id}/matrix$`));
      await expect(main.getByRole('heading', { name: 'Overview', exact: true })).toHaveCount(0);
    } else {
      await expect(main.getByRole('heading', { name: 'Overview', exact: true })).toBeVisible();
      await expect(main.locator('.projects__list li')).toHaveCount(items.length);
      for (const project of items) {
        await expect(main.locator('.projects__list')).toContainText(project.name);
      }
    }
    await expect(main.getByText('Projects could not be loaded. Try again.', { exact: true })).toHaveCount(0);
    await testInfo.attach('projects-recovered', { body: await page.screenshot({ path: testInfo.outputPath('projects-recovered.png') }), contentType: 'image/png' });
  });
});

test.describe('app chrome', () => {
  test.use({ storageState: STORAGE_STATE });

  test.beforeEach(async ({ page }, testInfo) => {
    await page.goto('/');
    if (testInfo.project.name === 'mobile') {
      await expect(page.getByRole('button', { name: 'Menu' })).toBeVisible();
    } else {
      await expect(page.getByRole('navigation', { name: 'Organisations' })).toBeVisible();
    }
  });

  test('matches the locked desktop chrome composition', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name === 'mobile', 'desktop chrome geometry');

    const rail = page.getByRole('navigation', { name: 'Organisations' });
    const sidebar = page.getByRole('navigation', { name: 'Sections', exact: true });
    const header = page.locator('.header');

    await rail.getByRole('button', { name: /^Project / }).first().click();

    await expect(rail).toHaveCSS('width', '56px');
    await expect(sidebar).toHaveCSS('width', '218px');
    await expect(header).toHaveCSS('height', '61px');
    await expect(header.getByText('Signed in as')).toBeVisible();
    // The rail carries no instance entry: the tier at the sidebar's foot replaced the cog.
    await expect(rail.getByRole('link', { name: 'Instance settings' })).toHaveCount(0);

    const projectNav = sidebar.getByRole('navigation', { name: 'Project' });
    const matrixLink = projectNav.getByRole('link', { name: 'Environment matrix' });
    // Sidebar links are control-shaped: `--control` (36 fine, 44 coarse).
    const control = await page.evaluate(() =>
      getComputedStyle(document.documentElement).getPropertyValue('--control').trim(),
    );
    await expect(matrixLink).toHaveCSS('min-height', control);
    await expect(matrixLink).toHaveCSS('font-size', '13px');
    await expect(sidebar.locator('.context-sidebar__group').first()).toHaveCSS('height', control);
    await expect(sidebar.getByRole('heading', { name: /^Organisation\s*·\s*\S/ })).toBeVisible();
    await expect(projectNav.getByRole('link', { name: 'Version history' })).toHaveCount(0);
    await expect(projectNav.getByRole('link', { name: 'Machine access' })).toBeVisible();
    await expect(projectNav.getByRole('link', { name: 'Members' })).toBeVisible();
    // The organisation block is never hidden: every destination stays
    // reachable in project mode (#567).
    // Exact: the project block's `Project audit` (#572) also contains the word.
    await expect(sidebar.getByRole('link', { name: 'Audit', exact: true })).toBeVisible();
    // Account lives in the rail-foot menu on desktop, not in the sidebar. The
    // instance tier sits at the foot, collapsed to Remotes and its entry row.
    await expect(sidebar.getByRole('link', { name: 'Account & security' })).toHaveCount(0);
    const tier = sidebar.getByRole('region', { name: 'Instance pages' });
    await expect(tier.getByRole('heading', { name: 'This instance' })).toBeVisible();
    await expect(tier.getByRole('link', { name: 'Remotes' })).toBeVisible();
    await expect(tier.getByRole('link', { name: 'Instance settings' })).toBeVisible();
    await expect(tier.getByRole('link', { name: 'Instance members' })).toHaveCount(0);
  });

  test('keeps the instance tier in view and a focused row clear of it on a short desktop', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name === 'mobile', 'the drawer scrolls its foot with the list');
    await page.setViewportSize({ width: 1280, height: 720 });
    await page.getByRole('navigation', { name: 'Organisations' }).getByRole('button', { name: /^Project / }).first().click();

    const sidebar = page.getByRole('navigation', { name: 'Sections', exact: true });
    const foot = sidebar.locator('.sidebar__foot');
    await expect(sidebar.getByRole('navigation', { name: 'Project', exact: true })).toBeVisible();
    await expect(foot.getByRole('link', { name: 'Remotes' })).toBeInViewport({ ratio: 1 });

    const audit = sidebar.getByRole('link', { name: 'Audit', exact: true });
    await audit.focus();
    await expect(foot.getByRole('link', { name: 'Remotes' })).toBeInViewport({ ratio: 1 });
    await expect(async () => {
      const [row, footBox] = await Promise.all([audit.boundingBox(), foot.boundingBox()]);
      expect((row?.y ?? 0) + (row?.height ?? 0)).toBeLessThanOrEqual(footBox?.y ?? 0);
    }).toPass();
  });

  test('sends the legacy /remotes path to /instance/remotes, keeping its query and hash', async ({ page }) => {
    await page.goto('/remotes?probe=1#connection-credentials');
    await expect(page).toHaveURL(/\/instance\/remotes\?probe=1#connection-credentials$/);
    await expect(page.getByRole('heading', { name: 'Remotes', level: 1 })).toBeVisible();
  });

  test('expands the instance tier in place at the foot, below the organisation block, on instance routes', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name === 'mobile', 'desktop sidebar composition');
    await page.goto('/instance/members');
    const sidebar = page.getByRole('navigation', { name: 'Sections', exact: true });
    const tier = sidebar.getByRole('region', { name: 'Instance pages' });
    await expect(tier.getByRole('link', { name: 'Instance members' })).toHaveAttribute(
      'aria-current',
      'page',
    );
    // Exact matching: the settings link must not light up under its sibling.
    await expect(tier.getByRole('link', { name: 'Instance settings' })).not.toHaveAttribute(
      'aria-current',
      'page',
    );
    // Remotes leads the instance rows, so nothing jumps when the tier opens.
    await expect(tier.getByRole('link').first()).toHaveText('Remotes');
    const organisation = sidebar.getByRole('region', { name: /^Organisation/ });
    await expect(organisation).toBeVisible();
    const [orgBox, tierBox] = await Promise.all([organisation.boundingBox(), tier.boundingBox()]);
    expect(tierBox?.y ?? 0).toBeGreaterThan((orgBox?.y ?? 0) + (orgBox?.height ?? 0));
    // No project context on an instance page: the way back to a project shows.
    await expect(sidebar.locator('.sidebar__back')).toBeVisible();
    await expect(page.getByLabel('Breadcrumb')).toContainText('Instance');
  });

  test('keeps every chrome destination in the fixed mobile drawer', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'mobile', 'mobile drawer contract');

    const toggle = page.getByRole('button', { name: 'Menu' });
    await toggle.click();

    const drawer = page.getByRole('navigation', { name: 'Sections', exact: true });
    await expect(drawer).toBeVisible();
    await expect(drawer).toHaveCSS('position', 'fixed');
    await expect(drawer).toHaveCSS('width', '300px');
    await expect(drawer.locator('.sidebar__mobile-organisations button')).not.toHaveCount(0);
    // On an organisation page with no project opened yet, the organisation's
    // project list takes the project switcher's place (DESIGN.md, Side menu).
    await expect(
      drawer.locator('.sidebar__mobile-projects button, .sidebar__section--projects a'),
    ).not.toHaveCount(0);
    await expect(drawer.getByRole('link', { name: 'Account & security' })).toBeVisible();
    // The same tier as desktop, collapsed off the instance routes.
    const tier = drawer.getByRole('region', { name: 'Instance pages' });
    await expect(tier.getByRole('link', { name: 'Remotes' })).toBeVisible();
    await expect(tier.getByRole('link', { name: 'Instance settings' })).toBeVisible();
    await expect(drawer.locator(':focus')).toBeVisible();

    await page.keyboard.press('Shift+Tab');
    await expect(page.getByRole('button', { name: 'Close navigation' })).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(drawer.locator(':focus')).toBeVisible();

    await page.keyboard.press('Escape');
    await expect(drawer).toBeHidden();
    await expect(toggle).toBeFocused();

    await toggle.click();
    // The scrim spans the viewport and the open drawer sits above its centre,
    // so a default centre click races the slide-in. Click beside the drawer.
    await expect(drawer).toHaveCSS('transform', 'none');
    const box = await drawer.boundingBox();
    const viewport = page.viewportSize();
    if (box === null || viewport === null) throw new Error('The open drawer has no layout box');
    const drawerRight = box.x + box.width;
    expect(drawerRight).toBeLessThan(viewport.width);
    await page.locator('.nav-scrim').click({
      position: { x: (drawerRight + viewport.width) / 2, y: viewport.height / 2 },
    });
    await expect(drawer).toBeHidden();
    await expect(toggle).toBeFocused();
  });

  test('releases the mobile drawer when the viewport becomes desktop', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'mobile', 'mobile-to-desktop transition');

    await page.getByRole('button', { name: 'Menu' }).click();
    await expect(page.locator('.chrome')).toHaveAttribute('data-nav', 'open');

    await page.setViewportSize({ width: 1024, height: 720 });

    await expect(page.locator('.chrome')).toHaveAttribute('data-nav', 'closed');
    await expect(page.getByRole('navigation', { name: 'Organisations' })).not.toHaveAttribute(
      'inert',
      '',
    );
    await expect(page.getByRole('button', { name: /^Account:/ })).toBeFocused();
  });

  test('reaches every section of the skeleton', async ({ page }) => {
    for (const surface of surfacesForFlow('shell')) {
      await openNav(page);
      await page.getByRole('link', { name: surface.label, exact: true }).click();
      await expect(page.getByRole('heading', { name: surface.label, level: 1 })).toBeVisible();
      // The breadcrumb is the "where am I" answer and must follow.
      await expect(page.getByLabel('Breadcrumb')).toContainText(surface.label);
    }
  });

  test('a deep link is served by the instance, not just by the router', async ({ page }) => {
    // The SPA-fallback rule seen from the outside: a full page load of an
    // application route must return the document, not a 404. Its per-response
    // CSP nonce requires revalidation and must not enter a shared cache.
    const response = await page.goto('/projects');
    expect(response?.status(), 'a deep link did not fall back to the document').toBe(200);
    expect(response?.headers()['cache-control'], 'the nonce-bearing document permits shared caching').toBe(
      'private, no-cache',
    );
    await expect(page.getByRole('heading', { name: 'Projects', level: 1 })).toBeVisible();
  });

  test('redirects the public login route to projects with a live session', async ({ page }, testInfo) => {
    await page.goto('/login');

    await expect(page).toHaveURL(/\/projects$/);
    if (testInfo.project.name === 'mobile') {
      await expect(page.getByRole('button', { name: 'Menu' })).toBeVisible();
    } else {
      await expect(page.getByRole('navigation', { name: 'Organisations' })).toBeVisible();
    }
    await expect(page.getByRole('heading', { name: 'Projects', level: 1 })).toBeVisible();
  });

  test('the binary toggle flips theme and keeps the choice explicit', async ({ page }) => {
    // The header control is a two-state sun/moon; `system` lives in the account
    // Preferences panel. Each click writes an explicit theme opposite the one
    // currently painted, so two clicks land on opposite attributes.
    const toggle = page.getByRole('button', { name: /theme/i });
    await toggle.click();
    const first = await page.locator('html').getAttribute('data-theme');
    expect(first === 'light' || first === 'dark', 'first click set an explicit theme').toBeTruthy();
    await toggle.click();
    const second = await page.locator('html').getAttribute('data-theme');
    expect(second, 'the second click flipped to the other theme').not.toBe(first);
    // The choice survives a reload: it is a decision, not a session mood.
    await page.reload();
    await expect(page.locator('html')).toHaveAttribute('data-theme', second ?? '');
  });

  test('Escape dismisses the account menu and restores focus', async ({ page }) => {
    const account = page.getByRole('button', { name: /^Account:/ });
    await account.click();

    await expect(account).toHaveAttribute('aria-expanded', 'true');
    await expect(page.getByRole('menuitem', { name: 'Account & security' })).toBeFocused();
    await expectNoSeriousAxeViolations(page);

    await page.keyboard.press('Escape');

    await expect(account).toHaveAttribute('aria-expanded', 'false');
    await expect(page.getByRole('menu', { name: 'Account' })).toHaveCount(0);
    await expect(account).toBeFocused();
  });

  // The rail's zero state remains a real supported state even though the
  // fixture's creator now has automatic access to its organisations. Reach it
  // by controlling only this projection read; the interaction under test is
  // the empty-state rendering, while the real creator-membership path is
  // covered by the instance-administration flow.
  test('shows the zero-organisation state rather than an empty rail', async ({ page }) => {
    await page.route('**/api/v1/auth/whoami', async (route) => {
      await new Promise((resolve) => setTimeout(resolve, 100));
      await route.continue();
    });
    await page.route('**/api/v1/me/orgs', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({ items: [], count: 0 }),
      }),
    );
    await page.goto('/login');
    await openNav(page);
    const notice = page.getByRole('status').filter({ hasText: 'No organisations yet' });
    await expectStatusIsTextAndAria(page, notice);
    await expect(notice).toContainText('No organisations yet');
    await expect(page.getByText(/choose a project/i)).toHaveCount(0);
    // And no step-up wall: nothing on the navigation surface asks for one.
    await expect(page.getByText(/second factor/i)).toHaveCount(0);
  });

  test('keeps content and every diagnostic reachable with seven mobile warnings', async ({ page }) => {
    await page.setViewportSize({ width: 393, height: 851 });
    await mockRetentionHealth(page, {
      stale: true, last_prune_success: null, storage_warn: true, peak_project_bytes: 1_500_000_000,
      diagnostics: [
        { code: 'data-volume', severity: 'error', message: 'Datastore volume 96.5% used; 33700000000 bytes available; at or above the 90% critical storage threshold' },
        { code: 'root-escrow', severity: 'warn', message: 'Current root escrow has not been verified for this recovery incarnation; recover the separate custody copy and run hikyo escrow verify' },
        { code: 'pin-expiry', severity: 'warn', message: 'Pins: 2 expired, 1 expire within 1 day, 3 within 7 days, 4 within 30 days (disjoint tiers); expired pins deliver only while their payload survives' },
        { code: 'root-rotation', severity: 'warn', message: 'Root key remains dual-wrapped; complete the verified root rotation' },
        { code: 'reencrypt', severity: 'warn', message: '3 key scopes have retiring versions; no successful reencrypt completion recorded' },
      ],
    });
    await page.reload();
    const region = page.getByRole('region', { name: 'Operational diagnostics', exact: true });
    await expect(region.getByRole('status')).toHaveCount(5);
    await expect(region.getByRole('alert')).toHaveCount(0);
    await expect(page.locator('.retention-warning')).toHaveCount(7);
    await expect(page.locator('.retention-warning[data-severity="error"]')).toHaveCount(1);
    await expect(page.locator('.retention-warning[data-severity="warn"]')).toHaveCount(6);
    await expect(region).toHaveAttribute('tabindex', '0');
    await expect.poll(() => page.locator('.content').evaluate((element) => element.clientHeight)).toBeGreaterThanOrEqual(240);
    await region.focus();
    await page.keyboard.press('End');
    const last = region.getByRole('status').filter({ hasText: '3 key scopes' });
    await expect.poll(async () => {
      const outer = await region.boundingBox();
      const inner = await last.boundingBox();
      return outer !== null && inner !== null && inner.y >= outer.y && inner.y + inner.height <= outer.y + outer.height + 1;
    }).toBe(true);
    await page.locator('.content').focus();
    await expect(page.locator('.content')).toBeFocused();
  });

  test('shows stale pruning health in the persistent app chrome', async ({ page }) => {
    const lastSuccess = '2026-08-14T10:00:00Z';
    await mockRetentionHealth(page, { last_prune_success: lastSuccess, stale: true });
    await page.reload();

    const warning = page.locator('.retention-warning');
    await expect(warning).toHaveAttribute('role', 'status');
    await expect(warning).toHaveAttribute('data-severity', 'warn');
    await expect(warning).toContainText('Payload pruning has not succeeded since');
    await expect(warning).toContainText('Retention bounds are not being enforced.');
    await expect(warning.locator('time')).toHaveAttribute('datetime', lastSuccess);
  });

  test('warns when a project reaches the storage high-water', async ({ page }) => {
    await mockRetentionHealth(page, {
      last_prune_success: '2026-08-20T10:00:00Z',
      stale: false,
      peak_project_bytes: 1_500_000_000,
      storage_warn: true,
    });
    await page.reload();

    const warning = page.locator('.retention-warning');
    await expect(warning).toHaveAttribute('role', 'status');
    await expect(warning).toHaveAttribute('data-severity', 'warn');
    await expect(warning).toContainText('1.40 GiB of stored payload');
    await expect(warning).toContainText('New publishes are refused at 4 GiB');
  });

  for (const status of [403, 404]) {
    // An operator whose health endpoint refuses the read still keeps the
    // administration chrome, that is gated on the whoami capability, not on
    // this poll, but the pruning banner has no health to show, so it is silent.
    test(`silently hides pruning health when the endpoint returns ${status}`, async ({ page }) => {
      await page.route('**/api/v1/instance/retention-health', (route) =>
        route.fulfill({ status, contentType: 'application/json', body: '{}' }),
      );
      await page.reload();
      await expect(page.locator('.retention-warning')).toHaveCount(0);
    });
  }

  // The administration chrome and its background polls are gated on the whoami
  // `instance_operator` capability: an ordinary member neither sees the surface
  // nor fires the operator-only reads it would only be refused.
  test('gates instance administration on the operator capability', async ({ page }, testInfo) => {
    await page.route('**/api/v1/auth/whoami', async (route) => {
      const response = await route.fetch();
      const body = await response.json();
      body.capabilities = {
        ...body.capabilities,
        instance_operator: false,
        instance_audit_read: false,
        instance_directory: false,
      };
      await route.fulfill({ response, json: body });
    });
    let retentionCalled = false;
    await page.route('**/api/v1/instance/retention-health', (route) => {
      retentionCalled = true;
      return route.fulfill({ status: 200, contentType: 'application/json', body: '{}' });
    });
    await page.reload();
    if (testInfo.project.name === 'mobile') {
      await openNav(page);
    }
    // Nothing instance-scoped is held, so there is no tier at all, and no Remotes row.
    const sections = page.getByRole('navigation', { name: 'Sections', exact: true });
    await expect(sections.getByRole('region', { name: 'Instance pages' })).toHaveCount(0);
    await expect(sections.getByRole('link', { name: 'Instance settings' })).toHaveCount(0);
    await expect(sections.getByRole('link', { name: 'Remotes' })).toHaveCount(0);
    expect(retentionCalled).toBe(false);
    // whoami is re-read on load, focus and hydrate, so drop the async override
    // before the page tears down, a route.fetch still in flight at test end
    // would otherwise error against the closing context.
    await page.unrouteAll({ behavior: 'ignoreErrors' });
  });

  // A still-valid session must survive a transient background revalidation
  // outage: the server briefly going unreachable for a whoami re-read must not
  // latch the global reload wall over the working UI (#440).
  test('retains a still-valid session behind the reconnecting fence during a revalidation outage', async ({ page }) => {
    await page.clock.install();
    let firstIdentity = true;
    let whoamiDown = true;
    await page.route('**/api/v1/auth/whoami', async (route) => {
      if (firstIdentity) {
        firstIdentity = false;
        const response = await route.fetch();
        const identity = zWhoAmI.parse(await response.json());
        await route.fulfill({ response, json: {
          ...identity,
          session: {
            ...identity.session,
            idle_expires_at: new Date(Date.now() + 30_000).toISOString(),
          },
        } });
        return;
      }
      if (whoamiDown) {
        await route.fulfill({ status: 503, contentType: 'application/json', body: '{}' });
        return;
      }
      await route.continue();
    });
    await page.goto('/projects');
    const heading = page.getByRole('heading', { name: 'Projects', level: 1 });
    const wall = page.getByText('Could not reach the server. Reload once it is back.');
    await expect(heading).toBeVisible();

    // Idle expiry requests a blocking identity refresh with the same cookie.
    // A peer replacement notification is deliberately different: ownership is
    // unknown then, so the security boundary must discard the previous owner.
    const failed = page.waitForResponse((response) =>
      response.url().endsWith('/api/v1/auth/whoami') && response.status() === 503,
    );
    await page.clock.fastForward(31_000);
    await failed;

    // A passed idle deadline is not definitive expiry. Retain the known owner
    // and mounted page, but pause editing until identity and queries recover.
    await expect(page.getByRole('heading', { name: 'Projects', level: 1, includeHidden: true })).toBeAttached();
    await expect(page.getByRole('dialog', { name: 'Reconnecting to Hikyo' })).toBeVisible();
    await expect(heading).toHaveCount(0);
    await expect(wall).toHaveCount(0);

    // Recovery uses the provider's own retry, without a replacement broadcast
    // or a manual reload. Observe a real successful whoami before asserting UI.
    whoamiDown = false;
    const recovered = page.waitForResponse((response) =>
      response.url().endsWith('/api/v1/auth/whoami') && response.status() === 200,
    );
    await page.clock.fastForward(1_100);
    await recovered;
    // The runtime poll must also finish identity and active-query recovery.
    await page.clock.runFor(15_100);
    await expect(heading).toBeVisible();
    await expect(page.getByRole('dialog', { name: 'Reconnecting to Hikyo' })).toHaveCount(0);
    await expect(wall).toHaveCount(0);
    await page.unrouteAll({ behavior: 'ignoreErrors' });
  });

  test('fails loud when pruning health cannot be checked', async ({ page }) => {
    await page.route('**/api/v1/instance/retention-health', (route) =>
      route.fulfill({ status: 500, contentType: 'application/json', body: '{}' }),
    );
    await page.reload();
    await expect(page.locator('.retention-warning')).toContainText(
      'Retention health could not be checked. Reload to try again.',
    );
  });

  // The matrix is DERIVED from the registry, not re-listed beside it: this
  // flow asserts exactly the surfaces it claims, so claiming a fourth is the
  // same act as asserting it. Both themes, because the palette is a dual-theme
  // palette and half of it going unchecked is half a claim.
  for (const surface of surfacesForFlow('shell')) {
    for (const scheme of ['dark', 'light'] as const) {
      test(`meets the pinned assertion set on ${surface.label} (${scheme})`, async ({ page }) => {
        await page.emulateMedia({ colorScheme: scheme });
        await page.goto(surface.path);
        await openNav(page);

        const account = page.getByRole('button', { name: /^Account:/ });
        const theme = page.getByRole('button', { name: /theme/i });
        const heading = page.getByRole('heading', { name: surface.label, level: 1 });
        // Both shell surfaces use the settings anatomy (h1, lede, panels; the
        // jump row was removed with no replacement on these two surfaces, no
        // tabs), so the well is the first panel and its boundary is the dense
        // panel line, not the card hairline.
        const well = page.locator('.card.panel').first();
        const crumbs = page.getByLabel('Breadcrumb');
        // The sidebar row: the on-page jump nav that could once share this
        // label is gone.
        const active = page
          .getByRole('navigation', { name: 'Sections' })
          .getByRole('link', { name: surface.label, exact: true });

        await expectPinnedAssertionSet(page, {
          flow: 'shell',
          surface: surface.id,
          theme: scheme,
          text: [heading, crumbs, active],
          radii: [
            // The identity circle is one of the three things allowed to be a pill.
            [account, 'pill'],
            [theme, 'control'],
            [well, 'container'],
          ],
          fonts: [
            [heading, 'ui'],
            [crumbs, 'ui'],
          ],
          colours: [
            [heading, 'color', '--tx'],
            // Cards are persistent-chrome surfaces, which is `--bg-panel`, not
            // the `--bg-raise` of a raised row. The two are a rounding apart in
            // dark and opposite sides of the page in light.
            [well, 'backgroundColor', '--bg-panel'],
            [well, 'borderTopColor', '--panel-line'],
            // Rows run flush to the sidebar's left edge with no guide line
            // (DESIGN.md, Side menu); only the current row draws its edge, in
            // accent.
            [active, 'borderLeftColor', '--accent'],
          ],
          hairlines: [well],
          density: [[theme, '--control']],
        });
      });
    }
  }

  test('the skip link is the first tab stop and becomes visible', async ({ page }) => {
    await page.keyboard.press('Tab');
    const skip = page.getByRole('link', { name: 'Skip to content' });
    await expect(skip).toBeFocused();
    await expect(skip).toBeInViewport();
  });
});

// Sign-out revokes the session it uses, so it gets its own, sharing the
// suite's would leave every later test holding a dead cookie.
//
// The challenge is answered with the shared passkey, not a TOTP code: a code
// spends a single-use 30 s step, and two of these tests back to back would
// make the second wait for the next step, most of its whole 30 s budget.
test.describe('sign out', () => {
  test.use({ storageState: { cookies: [], origins: [] } });

  /** Password on the staged entry, then the passkey against the #760 challenge. */
  async function signInWithPasskeyFactor(page: Page): Promise<void> {
    await page.getByRole('button', { name: /^Password\b/ }).click();
    await page.getByLabel('Username').fill(ADMIN.username);
    await page.getByLabel('Password').fill(ADMIN.password);
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await page.getByRole('button', { name: 'Use a passkey' }).click();
    await expect(page.getByRole('button', { name: /^Account:/ })).toBeVisible();
  }

  test('signs out through the account entry and clears both cookies', async ({ page }) => {
    await withPasskeyPage(page, 'shared', async (page) => {
      await page.goto('/login');
      await signInWithPasskeyFactor(page);

      await page.getByRole('button', { name: /^Account:/ }).click();
      await page.getByRole('menuitem', { name: 'Sign out' }).click();

      // Sign-out is a cookie-authenticated POST, so it only succeeds if the SPA
      // echoed the synchronizer token, reaching the login page proves the whole
      // CSRF contract end to end, through the real server.
      await expect(page.getByRole('heading', { name: 'Sign in to Hikyo' })).toBeVisible();
      const names = (await page.context().cookies()).map((c) => c.name);
      expect(names).not.toContain('__Host-hikyo');
      expect(names).not.toContain('__Host-hikyo-csrf');
      // The way in survives the sign-out as a badge on its row, and only its row.
      await expect(page.getByRole('button', { name: /^Password\b/ })).toContainText('Last used');
      await expect(page.getByText('Last used')).toHaveCount(1);
    });
  });

  test('moves two tabs through one login and logout state machine', async ({ context, page }) => {
    await withPasskeyPage(page, 'shared', async (page) => {
      const other = await context.newPage();
      await page.goto('/login');
      await other.goto('/login');
      await expect(other.getByRole('heading', { name: 'Sign in to Hikyo' })).toBeVisible();

      await signInWithPasskeyFactor(page);
      await expect(other.getByRole('button', { name: /^Account:/ })).toBeVisible();

      await page.getByRole('button', { name: /^Account:/ }).click();
      await page.getByRole('menuitem', { name: 'Sign out' }).click();

      await expect(page.getByRole('heading', { name: 'Sign in to Hikyo' })).toBeVisible();
      await expect(other.getByRole('heading', { name: 'Sign in to Hikyo' })).toBeVisible();
    });
  });
});
