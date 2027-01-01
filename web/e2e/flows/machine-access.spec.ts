import { readFileSync } from 'node:fs';
import { DatabaseSync } from 'node:sqlite';

import { expect, type Page } from '@playwright/test';
import {
  zAdapterMove, zFileTarget, zEnvironment, zOrg, zProject, zServiceAccount, zKey, zInitializeValueResponse,
  zTransitKey, zTransitCiphertextResult, zTransitDecryptResult, zTransitDataKeyResult,
  zTransitSignatureResult, zTransitHmacResult, zTransitVerifyResult, zTransitTrimResult,
} from '@hikyo/zod';
import { z } from 'zod';

import { expectPinnedAssertionSet, expectStatusIsTextAndAria } from '../fixtures/assertions.ts';
import {
  BASE_URL,
  establishSession,
  nextTotpCode,
  readSeed,
} from '../fixtures/instance.ts';
import { browserApi } from '../fixtures/api.ts';
import { test } from '../fixtures/passkey.ts';
import { rotationPostgresUnavailable, startRotationPostgres } from '../fixtures/rotation-postgres.ts';
import { surfacesForFlow } from '../registry.ts';
import { registerAwsAdapterFlows } from './aws-adapters.flows.ts';
import {
  HELD_ROTATION,
  deletedOwedRotation,
  haltedRotation,
  LONG_PASSWORD_NAME,
  longKeyNameRotation,
  owedRuns,
  rotationKeys,
  rotationList,
  ROTATION,
} from '../../src/testkit/rotations.ts';

const COLOR_SCHEMES: readonly ['dark', 'light'] = ['dark', 'light'];

/**
 * Flow: machine access (registry surface `machine-access`), mvp-boundary S3's
 * "all three tabs + row expansion + display-once mint", against the locked
 * prototype #31 iteration 3.
 *
 * What this flow proves, in the ADRs' own terms:
 *
 *  - the inventory is a TABBED one, service accounts, federation, Kubernetes
 *    targets, and each tab renders the state this build actually holds;
 *  - a credential row is METADATA ONLY: prefix hint, kind, expiry in words,
 *    last used, and never a value;
 *  - expanding a service account shows credentials and federated bindings on
 *    the left, delivery targets and actions on the right, and the five-step
 *    setup journey full-width below;
 *  - the mint is DISPLAY-ONCE: the step-up names the post-state formula, the
 *    value appears exactly once, a stored-confirmation checkbox gates dismiss,
 *    and after dismissal the value is nowhere on the page while the new row is;
 *  - a federated binding renders byte-exactly, and the form REFUSES a
 *    pull-request event until it is deliberately bound.
 *
 * The passkey machinery is here for the session, not for the mint: a
 * `manage-members` read of the grant rows is MFA-mandatory, so the surface's
 * scope column needs a stepped-up session to exist at all.
 */

const seed = readSeed();
const PATH = `/orgs/${seed.org}/projects/${seed.project}/machine-access`;

/** accountRow is the disclosure button that expands one service account. */
function accountRow(page: Page, name: string) {
  return page.getByRole('button', { name, exact: false }).first();
}

/**
 * revokeMinted retires everything this flow minted, and it is not tidiness.
 *
 * The instance caps concurrent live credentials per service account at five,
 * and this file mints three times per Playwright project across two viewport
 * projects, so without revoking, the sixth mint is refused by the cap and the
 * failure reads as a broken mint rather than as a test that littered. Revoking
 * is also the second half of the rotation the ADR describes: mint, distribute,
 * then revoke.
 */
async function revokeMinted(page: Page) {
  const panel = page.locator('.machine__sub');
  const buttons = panel.getByRole('button', { name: /^Revoke hik_1_wl_/ });
  // Every caller minted first, and the mint's listing refetch can still be in
  // flight when this runs. A bare count() taken before the minted row renders
  // returned zero, skipped the loop, and the final assertion then met the real
  // row. Wait for the minted row before counting.
  await expect(buttons.first()).toBeVisible();
  for (let remaining = await buttons.count(); remaining > 0; remaining--) {
    await buttons.first().click();
    await expect(panel.locator('.cred')).toHaveCount(remaining - 1);
  }
  await expect(panel.locator('.cred')).toHaveCount(0);
}

/**
 * The key names of the Rotations table that do not fit: a name that breaks inside a word
 * (anything but after an underscore) or whose right edge is past its own cell's.
 */
async function keyNameProblems(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const problems: string[] = [];
    for (const name of document.querySelectorAll('.rotations__table .kv bdi')) {
      const label = name.textContent ?? '';
      for (const node of name.childNodes) {
        if (node.nodeType !== Node.TEXT_NODE) continue;
        const text = node.textContent ?? '';
        const range = document.createRange();
        for (let i = 1; i < text.length; i += 1) {
          range.setStart(node, i - 1);
          range.setEnd(node, i);
          const before = range.getBoundingClientRect().top;
          range.setStart(node, i);
          range.setEnd(node, i + 1);
          if (range.getBoundingClientRect().top > before + 1 && text[i - 1] !== '_') problems.push(`${label} breaks inside a word`);
        }
      }
      const cell = name.closest('th, td');
      if (cell === null || name.getBoundingClientRect().right > cell.getBoundingClientRect().right + 0.5) problems.push(`${label} runs past its cell`);
    }
    return problems;
  });
}

test.describe('machine access', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({ permissions: ['clipboard-read', 'clipboard-write'], sharedSession: true });

  let page: Page;

  test.beforeEach(async ({ passkeyPage }) => {
    page = passkeyPage;
    await page.goto(PATH);
    await expect(page.getByRole('heading', { name: 'Machine access', level: 1 })).toBeVisible();
  });

  test('the inventory has eight tabs, and every one of them says what it holds', async () => {
    const tabs = page.getByRole('tab');
    await expect(tabs).toHaveCount(8);
    // The count is a `.tab__count` badge beside the label; the comma only
    // exists in the ACCESSIBLE NAME (a visually-hidden ", "), so the visible
    // text concatenates as "Service accounts3" while the name reads
    // "Service accounts, 3" rather than "Service accounts (3)".
    await expect(tabs.nth(0)).toHaveAccessibleName(/Service accounts, 3/);
    await expect(tabs.nth(1)).toHaveAccessibleName(/Federation, 1/);
    await expect(tabs.nth(2)).toHaveAccessibleName(/Kubernetes targets, 0/);
    await expect(tabs.nth(3)).toHaveAccessibleName(/Providers, 0/);
    await expect(tabs.nth(4)).toHaveAccessibleName(/Leases, 0/);
    // SSH objects are per environment, so the tab carries no project count.
    await expect(tabs.nth(5)).toHaveText('SSH certificates');
    await expect(tabs.nth(6)).toHaveAccessibleName(/Certificates, 0/);
    // Rotations are per environment too: no project count either.
    await expect(tabs.nth(7)).toHaveText('Rotations');
    await expect(tabs.nth(0).locator('.tab__count')).toHaveText('3');

    // The policy strip: the per-project opt-in is stated, not offered as a
    // control whose only outcome would be a refusal.
    const policy = page.locator('.machine__policy');
    await expect(policy).toContainText('per-project opt-in): off.');
    await expectStatusIsTextAndAria(page, policy);

    // The inventory itself: every seeded account, with its immutable kind.
    for (const name of [seed.machine.workload, seed.machine.automation, seed.machine.mintable]) {
      await expect(page.getByRole('button', { name, exact: false })).toBeVisible();
    }
    await expect(page.getByRole('row').filter({ hasText: seed.machine.workload })).toContainText(
      'development',
    );
    await expect(page.getByRole('row').filter({ hasText: seed.machine.automation })).toContainText(
      'automation',
    );

    // The federation tab renders the binding BYTE-EXACTLY. Nothing folds case,
    // resolves the URL or strips a slash, so what was seeded is what is here.
    await page.getByRole('tab', { name: 'Federation' }).click();
    await expect(page.getByText(seed.machine.issuer, { exact: true })).toBeVisible();
    await expect(page.getByText(seed.machine.subject, { exact: true })).toBeVisible();
    await expect(page.getByText(seed.machine.audience, { exact: true })).toBeVisible();

    // The Kubernetes tab reads the real report list (#790). No controller has
    // reported on a fresh project, and an empty list must say exactly that,
    // never read as "everything is healthy".
    await page.getByRole('tab', { name: 'Kubernetes targets' }).click();
    await expect(page.getByRole('heading', { name: 'Reported by controllers' })).toBeVisible();
    const empty = page.getByRole('status').filter({ hasText: 'No reports.' });
    await expect(empty).toBeVisible();
    await expect(page.locator('#machine-panel .badge--ok')).toHaveCount(0);
    await expectStatusIsTextAndAria(page, empty);

    // The Providers tab is empty on a fresh project and says so.
    await page.getByRole('tab', { name: 'Providers' }).click();
    const providersEmpty = page
      .getByRole('status')
      .filter({ hasText: 'No dynamic-secret providers on this project yet' });
    await expect(providersEmpty).toBeVisible();
    await expectStatusIsTextAndAria(page, providersEmpty);
    // Configuring a provider is offered, since a live session admits it.
    await expect(page.getByRole('button', { name: 'Configure provider' })).toBeEnabled();

    // The Leases tab is status-only and empty on a fresh project; it never shows
    // a secret. With no provider yet, minting is held back and says why.
    await page.getByRole('tab', { name: 'Leases' }).click();
    const leasesEmpty = page
      .getByRole('status')
      .filter({ hasText: 'No dynamic-secret leases on this project yet' });
    await expect(leasesEmpty).toBeVisible();
    await expectStatusIsTextAndAria(page, leasesEmpty);
    await expect(page.getByRole('button', { name: 'Mint lease' })).toBeDisabled();
    await expect(
      page.getByText('Configure a provider with a credential first', { exact: false }),
    ).toBeVisible();
  });

  test('the Rotations tab reads the real server: an environment with no rotation says so, in words', async () => {
    await page.getByRole('tab', { name: 'Rotations' }).click();
    await expect(page.getByRole('heading', { name: 'Rotations', level: 2 })).toBeVisible();
    await expect(page.getByLabel('Environment')).toBeVisible();
    const empty = page.getByRole('status').filter({ hasText: 'No rotations in this environment yet' });
    await expect(empty).toContainText('hikyo rotation create');
    await expectStatusIsTextAndAria(page, empty);
    // With no rotation there is nothing to act on: only creating one is offered.
    await expect(page.getByRole('button', { name: 'Create rotation' })).toBeEnabled();
    await expect(page.getByRole('button', { name: /release|pause|resume|delete|run now/i })).toHaveCount(0);
  });

  test('the Rotations tab says what the API answered to a caller who may not read the environment', async () => {
    await page.route('**/environments/*/rotations*', (route) =>
      route.fulfill({ status: 404, contentType: 'application/json', body: JSON.stringify({ error: 'not found' }) }),
    );
    try {
      await page.getByRole('tab', { name: 'Rotations' }).click();
      const refusal = page.getByRole('alert').filter({ hasText: 'Listing them needs read on this environment.' });
      await expectStatusIsTextAndAria(page, refusal);
      await expect(page.getByRole('table')).toHaveCount(0);
    } finally {
      await page.unroute('**/environments/*/rotations*');
    }
  });

  // No PostgreSQL provider or dynamic-secrets fake runs in the dev instance, so
  // the states that need a real rotation are answered at the network boundary
  // with bodies built from the generated response schemas (testkit/rotations.ts).
  // What is asserted is the page's reading of them: the wording, the roles and
  // the absence of any act, never the server's rotation behaviour (the Go tests own that).
  test('the Rotations tab shows a restore hold loudly and the run timeline carries the ATTENTION wording', async () => {
    const json = (body: unknown) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });
    const keysPattern = '**/projects/*/keys*';
    await page.route(keysPattern, (route) => route.fulfill(json(rotationKeys)));
    await page.route('**/environments/*/rotations?*', (route) =>
      route.fulfill(json({ items: [...rotationList().items, haltedRotation(), deletedOwedRotation()] })),
    );
    await page.route('**/environments/*/rotations', (route) =>
      route.fulfill(json({ items: [...rotationList().items, haltedRotation(), deletedOwedRotation()] })),
    );
    await page.route('**/rotations/*/runs*', (route) =>
      route.fulfill(json(route.request().url().includes(ROTATION) ? owedRuns : { items: [] })),
    );
    try {
      await page.getByRole('tab', { name: 'Rotations' }).click();

      const table = page.getByRole('table', { name: /credential rotations/ });
      await expect(table.getByRole('row')).toHaveCount(5);
      await expect(table.getByRole('row').filter({ hasText: 'REPORTING_PASSWORD' })).toContainText('Restore hold');
      await expect(table.getByRole('row').filter({ hasText: 'halted' })).toBeVisible();
      // S4: the halted row says why in words, and the owed-drop row is flagged in words that
      // never say to drop when a restore refused one.
      await expect(table.getByRole('row').filter({ hasText: 'ANALYTICS_PASSWORD' })).toContainText('retries_exhausted: the retry window ran out');
      const owingRow = table.getByRole('row').filter({ hasText: 'DATABASE_PASSWORD' });
      await expect(owingRow).toContainText('Do not drop: restore');
      await expect(owingRow).toContainText('do NOT drop it at the provider until the keys have moved off it');
      await expect(owingRow).not.toContainText('Owes a drop');

      // A deleted rotation that still owes a drop stays in the default list, marked deleted.
      const goneRow = table.getByRole('row').filter({ hasText: 'BILLING_PASSWORD' });
      await expect(goneRow).toContainText('deleted');
      await expect(goneRow).toContainText('(deleted) has 1 run(s) that owe a provider role a drop');
      await expect(goneRow).toContainText('check that neither key serves that role');

      // The hold is a role="alert" that names the command; the held row offers release
      // and none of the acts a hold refuses.
      const hold = page.getByRole('alert').filter({ hasText: 'RESTORE HOLD' });
      await expect(hold).toContainText(`hikyo rotation release-hold ${HELD_ROTATION}`);
      await expectStatusIsTextAndAria(page, hold);
      await expect(page.getByRole('button', { name: /release/i })).toHaveCount(1);
      const heldRow = table.getByRole('row').filter({ hasText: 'REPORTING_PASSWORD' });
      await expect(heldRow.getByRole('button', { name: /resume|run now|delete/i })).toHaveCount(0);

      // The run timeline: three runs owe a drop, each in the CLI's words.
      const toggle = page.getByRole('button', { name: 'Show runs of DATABASE_PASSWORD' });
      await toggle.click();
      await expect(page.getByRole('button', { name: 'Hide runs of DATABASE_PASSWORD' })).toHaveAttribute('aria-expanded', 'true');
      await expect(page.getByRole('heading', { name: 'Runs of DATABASE_PASSWORD', level: 3 })).toBeFocused();
      const attention = page.getByRole('alert').filter({ hasText: 'ATTENTION: run ' });
      await expect(attention).toHaveCount(3);
      await expect(attention.first()).toContainText('(published_versions_changed)');
      await expect(attention.first()).toContainText('do NOT drop it at the provider until the keys have moved off it');
      await expect(attention.nth(1)).toContainText('stays valid at least until 2026-10-29T12:30:45Z, and possibly longer');
      await expect(attention.nth(2)).toContainText('no recorded expiry');
      await expectStatusIsTextAndAria(page, attention.first());
      const runs = page.getByRole('table', { name: /Runs of this rotation/ });
      // A refused or quarantined drop says it owes one; the restore-held run says the opposite.
      await expect(runs.getByText('Owes a drop', { exact: true })).toHaveCount(2);
      await expect(runs.getByText('Do not drop: restore', { exact: true })).toHaveCount(1);

      // Every field of every row is on the page at this width (a card per row on a
      // phone, columns on a desktop): none is hidden, and none needs a sideways scroll.
      const fields = ['Rotation', 'Password key', 'Role name key', 'Provider', 'Next run', 'Delivered credential expires', 'Authority principal', 'Created by', 'Generation', 'Updated', 'Held after a restore: no run starts'];
      for (const field of fields) await expect(table.getByText(field).first()).toBeVisible();
      await expect(table.getByText(ROTATION, { exact: true })).toBeVisible();
      for (const field of ['Started', 'Last change', 'Published revision', 'Overlap', 'Adapter targets not converged', 'Owed role valid until']) {
        await expect(runs.getByText(field).first()).toBeVisible();
      }
      await expect(runs.getByText(/^At least /)).toBeVisible();
      const scrollers = page.locator('.table-scroll');
      expect(await scrollers.count()).toBeGreaterThanOrEqual(2);
      for (const scroller of await scrollers.all()) {
        expect(await scroller.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
      }
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
      // A key name breaks only after an underscore and stays inside its own cell.
      expect(await keyNameProblems(page)).toEqual([]);
      // The restore hold badge is inside the page's width, not pushed off an edge by a sideways scroll.
      const badge = await table.getByText('Restore hold', { exact: true }).boundingBox();
      const width = await page.evaluate(() => document.documentElement.clientWidth);
      expect(badge !== null && badge.x >= 0 && badge.x + badge.width <= width).toBe(true);
    } finally {
      await page.unroute('**/rotations/*/runs*');
      await page.unroute('**/environments/*/rotations');
      await page.unroute('**/environments/*/rotations?*');
      await page.unroute(keysPattern);
    }
  });

  // Real server, real PostgreSQL (#1556): no rotation route is stubbed. The
  // database is this test's own and is removed however it ends.
  test('the Rotations tab takes each act against the real server and a real database', async () => {
    const unavailable = rotationPostgresUnavailable();
    // Hosted CI must run it: there an unmet condition fails instead of skipping.
    test.skip(unavailable !== undefined && process.env['CI'] === undefined, unavailable);
    // Above the pull limit and both named waits together, so a slow one fails by its own name.
    test.setTimeout(330_000);
    const postgres = await startRotationPostgres();
    let passed = false;
    try {
      const id = z.object({ id: z.string() });
      const projects = `/api/v1/orgs/${seed.org}/projects`;
      const { id: project } = await browserApi(page, 'POST', projects, id, { name: `rotation-${test.info().project.name}` });
      const base = `${projects}/${project}`;
      const environment = async (name: string, settings: { protected: boolean; reauth_window_seconds?: number }) => {
        const made = await browserApi(page, 'POST', `${base}/environments`, id, { name });
        await browserApi(page, 'PUT', `${base}/environments/${made.id}/settings`, z.unknown(), settings);
        return made.id;
      };
      const open = await environment('rotating', { protected: false, reauth_window_seconds: 300 });
      await environment('guarded', { protected: true });
      for (const name of ['ROTATED_PASSWORD', 'ROTATED_USER']) {
        await browserApi(page, 'POST', `${base}/keys`, id, { name, classification: 'secret', folder_path: '', declaration: { rule: { type: 'string' } } });
      }
      // The first attempts race the database's start.
      await expect(async () => {
        await browserApi(page, 'POST', `${base}/dynamic-providers`, z.unknown(), {
          kind: 'postgres', origin: postgres.origin, grant_role: 'app_reader', credential: postgres.adminPassword,
        });
      }).toPass({ timeout: 90_000 });

      await page.goto(`/orgs/${seed.org}/projects/${project}/machine-access`);
      await page.getByRole('tab', { name: 'Rotations' }).click();
      const done = page.locator('.rotations__done');
      const ceremony = page.getByRole('dialog', { name: /^hand scheduled publishing to a rotation in · / });
      const confirm = async () => {
        await expect(ceremony.getByRole('list', { name: 'Keys this decision covers' })).toContainText('ROTATED_PASSWORD');
        await expect(ceremony.getByRole('list', { name: 'Keys this decision covers' })).toContainText('ROTATED_USER');
        await ceremony.getByRole('button', { name: 'Use a passkey' }).click();
        await expect(ceremony).toBeHidden();
      };
      const create = page.getByRole('dialog', { name: /^Create rotation · / });
      const submitCreate = async () => {
        await page.getByRole('button', { name: 'Create rotation' }).click();
        // The dialog picks a provider only if the list had arrived when it opened.
        await create.getByLabel('Provider').selectOption({ index: 1 });
        await create.getByLabel('Password key').selectOption({ label: 'ROTATED_PASSWORD' });
        await create.getByLabel('Role name key').selectOption({ label: 'ROTATED_USER' });
        await create.getByRole('button', { name: 'Create rotation' }).click();
        await confirm();
      };

      // A protected environment is refused by the server, in its words.
      await page.getByRole('combobox', { name: 'Environment' }).selectOption({ label: 'guarded' });
      await submitCreate();
      await expect(create.getByRole('alert')).toContainText('cannot target a protected environment');
      await create.getByRole('button', { name: 'Cancel' }).click();

      await page.getByRole('combobox', { name: 'Environment' }).selectOption({ label: 'rotating' });
      await submitCreate();
      await expect(done).toContainText('you are its recorded authority principal');
      const rotations = `${base}/environments/${open}/rotations`;
      const listed = z.object({ items: z.array(z.object({ id: z.string(), generation: z.number() })) });
      const current = async () => {
        const [rotation] = (await browserApi(page, 'GET', rotations, listed)).items;
        if (rotation === undefined) throw new Error('the rotation is not listed');
        return rotation;
      };
      const { id: rotation } = await current();
      const act = async (button: string, dialogName: string) => {
        await page.getByRole('button', { name: `${button} ROTATED_PASSWORD` }).click();
        const dialog = page.getByRole('dialog', { name: `${dialogName} · ROTATED_PASSWORD` });
        await expect(dialog).toBeVisible();
        return dialog;
      };

      await (await act('Pause', 'Pause rotation')).getByRole('button', { name: 'Pause' }).click();
      await expect(done).toContainText(`Rotation ${rotation} paused.`);

      // The window the create opened is still live, and the server accepts it for
      // each later act: no second ceremony from here on.
      await (await act('Resume', 'Resume rotation')).getByRole('button', { name: 'Resume' }).click();
      await expect(done).toContainText(`Rotation ${rotation} resumed`);

      // A restore hold has no product path short of a restore, so it is written to the store.
      const db = new DatabaseSync(seed.dbPath);
      try {
        db.exec('PRAGMA busy_timeout = 5000');
        expect(db.prepare('UPDATE rotations SET restore_hold = 1 WHERE id = ?').run(rotation).changes).toBe(1);
      } finally {
        db.close();
      }
      await page.reload();
      await page.getByRole('tab', { name: 'Rotations' }).click();
      await page.getByRole('combobox', { name: 'Environment' }).selectOption({ label: 'rotating' });
      const release = await act('Release hold', 'Release hold rotation');
      await release.getByRole('checkbox').check();
      await release.getByRole('button', { name: 'Release hold' }).click();
      await expect(done).toContainText(`Rotation ${rotation} released`);

      await (await act('Run now', 'Run now rotation')).getByRole('button', { name: 'Run now' }).click();
      await expect(done).toContainText(`A run of rotation ${rotation} was requested`);
      await expect(page.getByRole('list', { name: 'Keys this decision covers' })).toHaveCount(0);
      // The run stays in flight through its overlap, which is at least five minutes.
      const runs = z.object({ items: z.array(z.object({ phase: z.string() })) });
      await expect.poll(async () => (await browserApi(page, 'GET', `${rotations}/${rotation}/runs`, runs)).items[0]?.phase, { timeout: 90_000 })
        .toMatch(/^(published|overlap)$/);

      // Stale generation: the rotation changes behind an open dialog.
      await page.reload();
      await page.getByRole('tab', { name: 'Rotations' }).click();
      await page.getByRole('combobox', { name: 'Environment' }).selectOption({ label: 'rotating' });
      const stale = await act('Pause', 'Pause rotation');
      await browserApi(page, 'POST', `${rotations}/${rotation}/pause`, z.unknown(), { expected_generation: (await current()).generation });
      await stale.getByRole('button', { name: 'Pause' }).click();
      await expect(stale.getByRole('alert')).toContainText('the rotation changed since it was read');
      await stale.getByRole('button', { name: 'Cancel' }).click();

      await page.reload();
      await page.getByRole('tab', { name: 'Rotations' }).click();
      await page.getByRole('combobox', { name: 'Environment' }).selectOption({ label: 'rotating' });
      const remove = await act('Delete', 'Delete rotation');
      await remove.getByRole('button', { name: 'Delete' }).click();
      await expect(remove.getByRole('alert')).toContainText('the rotation has a run in flight');
      await remove.getByRole('checkbox').check();
      await remove.getByRole('button', { name: 'Delete' }).click();
      await expect(done).toContainText(`Rotation ${rotation} deleted.`);
      passed = true;
    } finally {
      // A removal failure must not replace the failure of the test itself.
      await postgres.remove().catch((error: unknown) => {
        if (passed) throw error;
        process.stderr.write(`rotation database not removed: ${String(error)}\n`);
      });
    }
  });

  test('a rotation with a 45 character key name wraps it after an underscore, inside its cell, at 860 and 1280', async () => {
    const json = (body: unknown) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });
    const keysPattern = '**/projects/*/keys*';
    const body = { items: [...rotationList().items, haltedRotation(), longKeyNameRotation()] };
    await page.route(keysPattern, (route) => route.fulfill(json(rotationKeys)));
    await page.route('**/environments/*/rotations?*', (route) => route.fulfill(json(body)));
    await page.route('**/environments/*/rotations', (route) => route.fulfill(json(body)));
    const original = page.viewportSize();
    try {
      await page.getByRole('tab', { name: 'Rotations' }).click();
      const table = page.getByRole('table', { name: /credential rotations/ });
      await expect(table.getByRole('row').filter({ hasText: LONG_PASSWORD_NAME })).toBeVisible();
      for (const width of [1280, 860, 390]) {
        await page.setViewportSize({ width, height: 1000 });
        expect(await keyNameProblems(page)).toEqual([]);
        expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
        for (const scroller of await page.locator('.table-scroll').all()) {
          expect(await scroller.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
        }
        // The whole name is there to read, whatever way it wrapped.
        await expect(table.getByText(LONG_PASSWORD_NAME, { exact: true })).toBeVisible();
      }
    } finally {
      if (original) await page.setViewportSize(original);
      await page.unroute('**/environments/*/rotations');
      await page.unroute('**/environments/*/rotations?*');
      await page.unroute(keysPattern);
    }
  });

  test('runs an SSH CA end to end: create, profile, display-once issue, revoke, teardown', async ({}, testInfo) => {
    // Names are per Playwright project: the desktop and mobile projects share
    // one instance and run this serially against the same environment.
    const suffix = testInfo.project.name.replace(/[^a-z0-9]/g, '');
    const caName = `ops-${suffix}`;
    const profileName = `deploy-${suffix}`;
    await page.getByRole('tab', { name: 'SSH certificates' }).click();
    await expect(page.getByRole('heading', { name: 'SSH certificates', level: 2 })).toBeVisible();

    // A CA with a generated key: the page shows its public fingerprint only.
    await page.getByRole('button', { name: 'Create CA' }).click();
    let dialog = page.getByRole('dialog');
    await dialog.getByLabel('Name', { exact: true }).fill(caName);
    await dialog.getByRole('button', { name: 'Create' }).click();
    await expect(dialog).toBeHidden();
    const caRow = page
      .getByRole('row')
      .filter({ hasText: caName })
      .filter({ has: page.getByRole('button', { name: 'Trust bundle' }) });
    await expect(caRow).toContainText('active');
    await expect(caRow).toContainText('SHA256:');
    await expect(page.getByText('-----BEGIN', { exact: false })).toHaveCount(0);

    // The trust bundle is the TrustedUserCAKeys line hosts install.
    await caRow.getByRole('button', { name: 'Trust bundle' }).click();
    dialog = page.getByRole('dialog');
    await expect(dialog.locator('.machine__token')).toContainText('ssh-ed25519 ');
    await dialog.getByRole('button', { name: 'Done' }).click();
    await expect(dialog).toBeHidden();

    // A profile that names the signed-in operator as its only requester.
    await page.getByRole('button', { name: 'Create profile' }).click();
    dialog = page.getByRole('dialog');
    await dialog.getByLabel('Name', { exact: true }).fill(profileName);
    await dialog.getByLabel('Allowed principals', { exact: false }).fill('deploy');
    await dialog.getByRole('button', { name: 'Add me' }).click();
    await dialog.getByRole('button', { name: 'Save' }).click();
    await expect(dialog).toBeHidden();
    await expect(page.getByRole('row').filter({ hasText: profileName })).toContainText('enabled');

    // Issue with a generated key: the private key is shown exactly once and
    // the stored confirmation gates dismissal.
    await page.getByRole('button', { name: 'Issue certificate' }).click();
    dialog = page.getByRole('dialog');
    await dialog.getByLabel('Profile', { exact: true }).selectOption({ label: `${profileName} (deploy)` });
    await dialog.getByRole('button', { name: 'Use a passkey and issue' }).click();
    const privateKey = dialog.locator('#ssh-issued-key');
    await expect(privateKey).toContainText('BEGIN OPENSSH PRIVATE KEY');
    await expect(dialog.locator('#ssh-issued-cert')).toContainText('-cert-v01@openssh.com ');
    const secret = (await privateKey.textContent()) ?? '';
    await dialog.getByRole('button', { name: 'Done' }).click();
    await expect(dialog.getByRole('alert')).toContainText('there is no second look');
    await dialog.getByRole('checkbox', { name: 'I have stored this private key.' }).check();
    await dialog.getByRole('button', { name: 'Done' }).click();
    await expect(dialog).toBeHidden();
    await expect(page.getByText(secret.trim().split('\n')[1] ?? 'unreachable')).toHaveCount(0);

    // The record is public metadata; revoking puts its serial in the KRL.
    const certRow = page.getByRole('row').filter({ hasText: 'deploy' }).filter({ has: page.getByRole('button', { name: 'Revoke' }) }).first();
    await expect(certRow).toContainText('active');
    await certRow.getByRole('button', { name: 'Revoke' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'The serial is in the KRL' })).toBeVisible();
    await expect(page.getByRole('row').filter({ hasText: 'in KRL' }).first()).toContainText('revoked');
    await expect(page.getByRole('link', { name: 'Download KRL' }).first()).toHaveAttribute('href', /\/ssh-cas\/.+\/krl$/);

    // Teardown through the UI: a CA with profiles refuses deletion; deleting
    // the profile first (revoking what it issued) then the CA succeeds.
    await caRow.getByRole('button', { name: 'Delete' }).click();
    dialog = page.getByRole('dialog');
    await dialog.getByRole('button', { name: 'Delete CA' }).click();
    await expect(dialog.getByRole('alert')).toContainText('still has profiles');
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await page.getByRole('row').filter({ hasText: profileName }).getByRole('button', { name: 'Delete' }).click();
    dialog = page.getByRole('dialog');
    await dialog.getByRole('checkbox').check();
    await dialog.getByRole('button', { name: 'Delete profile' }).click();
    await expect(dialog).toBeHidden();
    await caRow.getByRole('button', { name: 'Delete' }).click();
    dialog = page.getByRole('dialog');
    await dialog.getByRole('button', { name: 'Delete CA' }).click();
    await expect(dialog).toBeHidden();
    await expect(caRow).toHaveCount(0);
  });

  test('configuring a provider validates its inputs before it dials anything', async () => {
    await page.getByRole('tab', { name: 'Providers' }).click();
    await page.getByRole('button', { name: 'Configure provider' }).click();

    const dialog = page.getByRole('dialog');
    await expect(
      dialog.getByRole('heading', { name: 'Configure dynamic-secret provider' }),
    ).toBeVisible();

    // Submitting with empty fields is refused CLIENT-side: no origin is dialled
    // until the inputs are complete, so the operator meets a form refusal, not a
    // probe failure.
    await dialog.getByRole('button', { name: 'Configure provider' }).click();
    await expect(
      dialog.getByRole('alert').filter({ hasText: 'are all required' }),
    ).toBeVisible();

    // The admin credential is a write-only password field, never rendered back.
    await expect(dialog.getByLabel('Admin credential (write-only)')).toHaveAttribute(
      'type',
      'password',
    );

    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await expect(dialog).toBeHidden();
  });

  test('expanding a row shows credentials, bindings, targets and the journey below', async ({}, testInfo) => {
    const toggle = accountRow(page, seed.machine.workload);
    const panel = page.locator('.machine__sub');
    await expect(panel).toHaveCount(0);
    await toggle.click();
    await expect(panel).toBeVisible();
    await expect(panel.getByRole('heading', { name: 'Credentials' })).toBeVisible();
    await expect(panel.getByRole('heading', { name: 'Federated bindings' })).toBeVisible();
    await expect(panel.getByRole('heading', { name: 'Delivery targets' })).toBeVisible();
    await expect(panel.getByRole('heading', { name: 'Setup journey' })).toBeVisible();

    // The journey is five steps. With the project's machine-reveal opt-in off
    // (the seeded default) step 4 is the next act and step 5 says the grant
    // API refuses until it is on, in words rather than a dead control.
    const steps = panel.locator('.journey__step');
    await expect(steps).toHaveCount(5);
    await expect(steps.nth(1)).toContainText(`read granted: development`);
    await expect(steps.nth(3)).toContainText('Enable the project machine-reveal opt-in');
    await expect(steps.nth(3)).toContainText('next');
    await expect(steps.nth(4)).toContainText('refused by the grant API until the opt-in above is on');
    await expect(steps.nth(4).locator('.journey__state')).toHaveText('blocked');
    await expect(steps.nth(2)).toContainText('Read grant permits configuration delivery');
    await expect(steps.nth(2)).toContainText('a successful fetch has not been verified here');
    await expect(panel).not.toContainText('not in this build');
    const overflowingClaimNames = await panel.locator('.kv dt').evaluateAll((terms) =>
      terms.filter((term) => term.scrollWidth > term.clientWidth).map((term) => term.textContent),
    );
    expect(overflowingClaimNames, 'federation claim names must not overlap their values').toEqual([]);
    for (const colorScheme of COLOR_SCHEMES) {
      await page.emulateMedia({ colorScheme });
      await page.evaluate((theme) => {
        localStorage.setItem('hikyo.theme', theme);
        window.dispatchEvent(new StorageEvent('storage', { key: 'hikyo.theme' }));
      }, colorScheme);
      await panel.locator('.journey').scrollIntoViewIfNeeded();
      await page.screenshot({ path: testInfo.outputPath(`machine-journey-${colorScheme}.png`) });
    }

    // An automation principal has no journey at all: it never delivers to a
    // workload. The detail is a side panel over the inventory: close it first.
    await panel.getByRole('button', { name: 'Close', exact: true }).click();
    await expect(panel).toHaveCount(0);
    await accountRow(page, seed.machine.automation).click();
    await expect(page.locator('.machine__sub')).toContainText('has no setup journey');
    await expect(page.locator('.journey__step')).toHaveCount(0);
  });

  test('the mint shows the value exactly once, and the confirmation gates dismiss', async () => {
    await accountRow(page, seed.machine.mintable).click();
    await page
      .getByRole('button', { name: `Mint credential for ${seed.machine.mintable}` })
      .click();

    const dialog = page.getByRole('dialog');
    await expect(dialog).toBeVisible();
    await expect(dialog.getByRole('heading', { level: 2 })).toHaveText(
      `Mint credential · ${seed.machine.mintable}`,
    );
    // The step-up names the POST-STATE formula, not what the mint adds, and
    // says honestly that this account reaches no plaintext, so nothing is
    // reauthenticated for a disclosure that cannot happen.
    await expect(dialog).toContainText('resulting post-state');
    await expect(dialog).toContainText('reaches no plaintext');

    await dialog.getByRole('button', { name: 'Mint credential' }).click();

    // The value, exactly once, in the credential grammar.
    const token = dialog.locator('.machine__token');
    await expect(token).toHaveText(/^hik_1_wl_/);
    const value = (await token.textContent()) ?? '';
    expect(value.length, 'the minted value').toBeGreaterThan(20);
    await expect(dialog).toContainText('never retrievable again');

    // Dismissal is GATED. Pressing Done without the confirmation refuses, in
    // words, and the value stays on screen rather than being lost.
    await dialog.getByRole('button', { name: 'Done' }).click();
    await expect(dialog.getByRole('alert')).toContainText('there is no second look');
    await expect(token).toBeVisible();

    // Escape is no way out either, even repeated: Chromium makes a repeated
    // Escape's cancel non-cancelable and closes the dialog unless it reopens.
    for (let press = 0; press < 3; press += 1) {
      await page.keyboard.press('Escape');
    }
    await expect(dialog).toBeVisible();
    await expect(token).toBeVisible();
    await expect.poll(() => dialog.evaluate((element) => element.matches(':modal'))).toBe(true);

    await dialog.getByRole('checkbox').check();
    await dialog.getByRole('button', { name: 'Done' }).click();
    await expect(dialog).toBeHidden();

    // And it is gone: nothing on this page can return it, which is the whole
    // point of display-once. The row shows the PREFIX HINT instead.
    await expect(page.getByText(value)).toHaveCount(0);
    const panel = page.locator('.machine__sub');
    await expect(panel.locator('.cred')).toHaveCount(1);
    await expect(panel.locator('.cred code')).toHaveText(/^hik_1_wl_.*…$/);
    await expect(panel.locator('.cred')).toContainText('expires in');
    await expect(panel.locator('.cred')).toContainText('never used');
    // The row shows a PREFIX, not the value: what is on screen is a strict,
    // short prefix of what was minted and nothing more.
    const hint = ((await panel.locator('.cred code').textContent()) ?? '').replace('…', '');
    expect(value.startsWith(hint), 'the row shows a prefix of the minted value').toBe(true);
    expect(hint.length, 'the hint is far shorter than the value').toBeLessThan(value.length / 2);

    // Reopening creates a fresh reviewing lifecycle. The disclosed component
    // above was unmounted, and its old plaintext cannot be revived by the new
    // review before another credential is deliberately submitted.
    await panel
      .getByRole('button', { name: `Mint credential for ${seed.machine.mintable}` })
      .click();
    const freshDialog = page.getByRole('dialog');
    await expect(freshDialog).toBeVisible();
    await expect(freshDialog.getByText(value, { exact: true })).toHaveCount(0);
    await freshDialog.getByRole('button', { name: 'Cancel' }).click();
    await expect(freshDialog).toBeHidden();

    // Revoking is the other half of rotation, and it bites at the next request
    // rather than at expiry.
    await revokeMinted(page);
    await expect(
      page.getByRole('status').filter({ hasText: 'stops authenticating at the next request' }),
    ).toBeVisible();
  });

  test('escape does not throw away a value nothing can return', async () => {
    await accountRow(page, seed.machine.mintable).click();
    await page
      .getByRole('button', { name: `Mint credential for ${seed.machine.mintable}` })
      .click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('button', { name: 'Mint credential' }).click();
    await expect(dialog.locator('.machine__token')).toBeVisible();

    await page.keyboard.press('Escape');
    await expect(dialog).toBeVisible();
    await expect(dialog.getByRole('alert')).toContainText('there is no second look');

    await dialog.getByRole('checkbox').check();
    await page.keyboard.press('Escape');
    await expect(dialog).toBeHidden();
    await revokeMinted(page);
  });

  test('escape while the mint is in flight does not unmount the value', async () => {
    // The window this closes: Escape reaches a native <dialog> even when Cancel
    // is disabled, so a dismissal mid-flight would unmount the component the
    // server is about to hand a credential to, losing a value nothing can
    // return while leaving a live credential behind.
    //
    // The mint is delayed rather than stubbed: the request, the commit and the
    // response are all real, only slower, so what is asserted is the real
    // ordering rather than a fixture's.
    await page.route('**/service-accounts/*/credentials', async (route) => {
      if (route.request().method() !== 'POST') {
        await route.fallback();
        return;
      }
      await new Promise((resolve) => setTimeout(resolve, 1_500));
      await route.continue();
    });
    try {
      await accountRow(page, seed.machine.mintable).click();
      await page
        .getByRole('button', { name: `Mint credential for ${seed.machine.mintable}` })
        .click();
      const dialog = page.getByRole('dialog');
      await dialog.getByRole('button', { name: 'Mint credential' }).click();
      await expect(dialog.getByRole('button', { name: 'Minting…' })).toBeVisible();

      await page.keyboard.press('Escape');
      await expect(dialog).toBeVisible();

      // And the value still arrives, at the component that is still there.
      await expect(dialog.locator('.machine__token')).toHaveText(/^hik_1_wl_/, { timeout: 10_000 });
    } finally {
      await page.unroute('**/service-accounts/*/credentials');
    }

    const dialog = page.getByRole('dialog');
    await dialog.getByRole('checkbox').check();
    await dialog.getByRole('button', { name: 'Done' }).click();
    await expect(dialog).toBeHidden();
    await revokeMinted(page);
  });

  test('browser Back is a dismissal attempt, not a way to lose the value', async () => {
    // Escape goes through the dialog's own cancel event; Back pops the ROUTE,
    // which would unmount the component and everything it holds. The guard
    // turns the pop into the same gated dismissal attempt: mid-flight it is
    // ignored, with an unstored value it holds back, and the URL never moves.
    await page.route('**/service-accounts/*/credentials', async (route) => {
      if (route.request().method() !== 'POST') {
        await route.fallback();
        return;
      }
      await new Promise((resolve) => setTimeout(resolve, 1_500));
      await route.continue();
    });
    try {
      await accountRow(page, seed.machine.mintable).click();
      await page
        .getByRole('button', { name: `Mint credential for ${seed.machine.mintable}` })
        .click();
      const dialog = page.getByRole('dialog');
      await dialog.getByRole('button', { name: 'Mint credential' }).click();
      await expect(dialog.getByRole('button', { name: 'Minting…' })).toBeVisible();

      // Back mid-flight: ignored, the mint completes where it started.
      await page.goBack();
      await expect(dialog).toBeVisible();
      await expect(dialog.locator('.machine__token')).toHaveText(/^hik_1_wl_/, { timeout: 10_000 });
      expect(new URL(page.url()).pathname).toBe(PATH);

      // Back with the unstored value on screen: held back, in words.
      await page.goBack();
      await expect(dialog).toBeVisible();
      await expect(dialog.getByRole('alert')).toContainText('there is no second look');
      expect(new URL(page.url()).pathname).toBe(PATH);

      await dialog.getByRole('checkbox').check();
      await dialog.getByRole('button', { name: 'Done' }).click();
      await expect(dialog).toBeHidden();
    } finally {
      await page.unroute('**/service-accounts/*/credentials');
    }
    await revokeMinted(page);
  });

  test('the binding form refuses a pull-request event until it is deliberately bound', async () => {
    await page.getByRole('tab', { name: 'Federation' }).click();
    await page.getByRole('button', { name: 'New binding' }).click();

    const dialog = page.getByRole('dialog');
    await expect(dialog).toBeVisible();
    let createRequests = 0;
    page.on('request', (request) => {
      if (
        request.method() === 'POST' &&
        /\/service-accounts\/[^/]+\/bindings$/.test(new URL(request.url()).pathname)
      ) {
        createRequests += 1;
      }
    });
    // The Kubernetes preset fills the byte-exact issuer and the UID pin the
    // server refuses a binding without.
    await expect(dialog.getByLabel('Issuer')).toHaveValue(seed.machine.issuer);
    await expect(dialog.getByLabel(/ServiceAccount UID/)).toBeVisible();

    // A binding expires on the same terms as a bearer credential, and the
    // indefinite option is present-and-disabled with its reason rather than
    // absent, the instance opt-in that admits it is off by default.
    const lifetime = dialog.getByLabel('Binding lifetime');
    await expect(lifetime).toHaveValue('default');
    await expect(lifetime.getByRole('option', { name: /Indefinite/ })).toBeDisabled();
    await lifetime.selectOption('90d');

    await dialog.getByRole('button', { name: 'GitHub Actions' }).click();
    await expect(dialog.getByLabel(/Repository id/)).toBeVisible();
    // `push` is not a refusal.
    await expect(dialog.getByRole('alert')).toHaveCount(0);

    // GitHub's subject is copied from a real token, so the preset leaves it empty.
    await expect(dialog.getByLabel('Subject, matched byte-for-byte')).toHaveValue('');
    await dialog.getByLabel('Subject, matched byte-for-byte').fill('repo:acme/gateway:ref:refs/heads/main');

    // An id is refused BEFORE the request when it is not digits: GitHub emits
    // it as a decimal string, and a typo would bind somebody else's repository.
    await dialog.getByLabel(/Repository id \(repository_id\)/).fill('4242.7');
    await dialog.getByLabel(/Repository owner id/).fill('99');
    await dialog.getByLabel('Audience').fill(seed.machine.audience);
    await dialog.getByRole('button', { name: 'Bind this identity' }).click();
    await expect(dialog.getByRole('alert')).toContainText('must be a whole number');
    await dialog.getByLabel(/Repository id \(repository_id\)/).fill('4242');

    // The audience is mandatory, and refused here rather than as a 400.
    await dialog.getByLabel('Audience').fill('');
    await dialog.getByRole('button', { name: 'Bind this identity' }).click();
    await expect(dialog.getByRole('alert')).toContainText('An audience is mandatory');
    await dialog.getByLabel('Audience').fill(seed.machine.audience);

    // Issuer and subject carry the byte-exact identity. Empty values are
    // refused locally, before the create mutation can reach the server.
    const issuer = dialog.getByLabel('Issuer');
    const validIssuer = await issuer.inputValue();
    await issuer.fill('');
    await dialog.getByRole('button', { name: 'Bind this identity' }).click();
    await expect(dialog.getByRole('alert')).toContainText('An issuer is mandatory');
    expect(createRequests).toBe(0);
    await issuer.fill(validIssuer);

    const subject = dialog.getByLabel('Subject, matched byte-for-byte');
    const validSubject = await subject.inputValue();
    await subject.fill('');
    await dialog.getByRole('button', { name: 'Bind this identity' }).click();
    await expect(dialog.getByRole('alert')).toContainText('A subject is mandatory');
    expect(createRequests).toBe(0);
    await subject.fill(validSubject);

    await dialog.getByLabel('Event name').selectOption('pull_request_target');
    const refusal = dialog.getByRole('alert');
    await expect(refusal).toContainText('pull_request_target');
    await expect(refusal).toContainText("this service account's fetch authority");
    await expectStatusIsTextAndAria(page, refusal.first());

    // The refusal HOLDS: pressing bind without the acknowledgement is refused
    // by the surface, before the server is asked anything.
    await dialog.getByRole('button', { name: 'Bind this identity' }).click();
    await expect(dialog).toContainText('Acknowledge deliberately below');

    // And the acknowledgement is a deliberate act, not a default.
    const deliberate = dialog.getByRole('checkbox');
    await expect(deliberate).not.toBeChecked();
    await deliberate.check();
    await expect(deliberate).toBeChecked();

    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await expect(dialog).toBeHidden();
  });

  test('the grant warning names the live credentials and the newly reachable keys', async () => {
    await accountRow(page, seed.machine.workload).click();
    await page
      .getByRole('button', { name: `Add environment grant to ${seed.machine.workload}` })
      .click();

    const dialog = page.getByRole('dialog');
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText('Grants attach to the service account, never to a credential');
    // The two numbers nothing else on the surface says: how many credentials
    // this re-scopes, and exactly what becomes reachable. The count is the
    // SERVER's `live_credentials`, so an expired credential is not counted as
    // one this grant re-scopes.
    await expect(dialog).toContainText('re-scopes every credential already in circulation');
    await expect(dialog).toContainText('1 live credential');

    // The formula, and the honest statement that its disclosure conjunct is
    // vacuous here, the same sentence the mint makes, for the same reason.
    await expect(dialog).toContainText('the delta, not the whole post-state');
    await expect(dialog).toContainText('newly decrypts nothing');

    // What a `read` grant actually delivers: the whole key catalogue by name,
    // classification and presence, config keys included, unset keys included
    // and no value of any classification.
    const keys = dialog.getByRole('list', { name: 'Keys this grant makes reachable' });
    for (const key of [...seed.secrets, seed.config]) {
      await expect(keys).toContainText(key);
    }
    await expect(keys).toContainText('config');
    await expect(keys).toContainText('secret');
    await expect(dialog).toContainText('A read grant delivers configuration values and secret presence');

    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await expect(dialog).toBeHidden();
  });

  test('replaces a binding atomically, then revokes it', async () => {
    // A project has one live binding per (issuer, subject), so a subject unique to
    // this Playwright project keeps the desktop and mobile runs from colliding
    // on the same identity. The test revokes what it minted at the end.
    const subject = `system:serviceaccount:hikyo-system:e2e-replace-${test.info().project.name}`;
    const account = seed.machine.mintable;

    await page.getByRole('tab', { name: 'Federation' }).click();
    await page.getByRole('button', { name: 'New binding' }).click();
    const dialog = page.getByRole('dialog');
    await expect(dialog).toBeVisible();

    // Bind on the mintable account, it has no grants, so the replacement's
    // post-state reach is empty and no reauthentication ceremony runs. The
    // Kubernetes preset fills the configured issuer and the required UID pin.
    await dialog.getByLabel('Service account').selectOption({ label: account });
    await expect(dialog.getByLabel('Issuer')).toHaveValue(seed.machine.issuer);
    await dialog.getByLabel('Subject, matched byte-for-byte').fill(subject);
    await dialog.getByLabel(/ServiceAccount UID/).fill('e2e-replace-uid');
    await dialog.getByLabel('Audience').fill(seed.machine.audience);
    const bound = page.waitForResponse(
      (response) =>
        response.request().method() === 'POST' &&
        response.url().includes('/bindings') &&
        response.status() === 201,
    );
    await dialog.getByRole('button', { name: 'Bind this identity' }).click();
    await expect(dialog).toBeHidden();
    await expect(page.locator('.notice').filter({ hasText: 'Bound' })).toBeVisible();
    const predecessorId: string = z
      .object({ credential: z.object({ id: z.string() }) })
      .parse(await (await bound).json()).credential.id;

    const card = page.locator(`.bindrow[data-credential="${predecessorId}"]`);
    await expect(card).toBeVisible();

    // Replace: the dialog is retitled, the account is LOCKED to the
    // predecessor's, and the fields are seeded from it. The server revokes the
    // predecessor and inserts the successor in one transaction.
    await card.getByRole('button', { name: `Replace binding on ${account}` }).click();
    const replace = page.getByRole('dialog');
    await expect(
      replace.getByRole('heading', { name: 'Replace federated binding' }),
    ).toBeVisible();
    await expect(replace.getByLabel('Service account')).toBeDisabled();
    await expect(replace.getByLabel('Issuer')).toHaveValue(seed.machine.issuer);
    await expect(replace.getByLabel('Subject, matched byte-for-byte')).toHaveValue(subject);
    await replace.getByLabel('Binding lifetime').selectOption('90d');
    // Hold the real post-mutation listing to expose the stale-cache window.
    // The replacement must remain pending until its successor is rendered.
    let signalListing: () => void = () => { throw new Error('listing gate not initialized'); };
    const listingStarted = new Promise<void>((resolve) => { signalListing = resolve; });
    let releaseListing: () => void = () => { throw new Error('release gate not initialized'); };
    const listingReleased = new Promise<void>((resolve) => { releaseListing = resolve; });
    let finishListing: () => void = () => { throw new Error('finish gate not initialized'); };
    const listingFinished = new Promise<void>((resolve) => { finishListing = resolve; });
    const credentialsPattern = '**/service-accounts/*/credentials';
    await page.route(credentialsPattern, async (route) => {
      if (route.request().method() === 'GET') {
        signalListing();
        await listingReleased;
      }
      try {
        await route.continue();
      } finally {
        finishListing();
      }
    });
    // The successor shares the predecessor's subject by design, so subject text
    // cannot tell the two rows apart during the swap. Take the successor's id
    // from the replacement response and target that row.
    const replaced = page.waitForResponse(
      (response) =>
        response.request().method() === 'POST' &&
        response.url().includes('/bindings') &&
        response.status() === 201,
    );
    try {
      await replace.getByRole('button', { name: 'Replace this binding' }).click();
      await listingStarted;
      await expect(replace).toBeVisible();
      await expect(replace.getByRole('button', { name: 'Replacing…' })).toBeDisabled();
    } finally {
      releaseListing();
      await listingFinished;
      await page.unroute(credentialsPattern);
    }
    await expect(replace).toBeHidden();
    await expect(page.locator('.notice').filter({ hasText: 'Replaced' })).toBeVisible();

    // Exactly one live binding carries the subject now, the predecessor was
    // revoked, so it is gone from the list. Wait for its row to leave before
    // clicking anything: a click resolved against the old row a moment before
    // React swaps in the successor revokes an already revoked credential.
    const successorId: string = z
      .object({ credential: z.object({ id: z.string() }) })
      .parse(await (await replaced).json()).credential.id;
    await expect(page.locator(`.bindrow[data-credential="${predecessorId}"]`)).toHaveCount(0);
    const successor = page.locator(`.bindrow[data-credential="${successorId}"]`);
    await expect(successor).toHaveCount(1);
    await expect(page.locator('.bindrow', { hasText: subject })).toHaveCount(1);
    await successor.getByRole('button', { name: `Revoke binding on ${account}` }).click();
    await expect(page.locator('.bindrow', { hasText: subject })).toHaveCount(0);
  });

  for (const scheme of COLOR_SCHEMES) {
    test(`meets the pinned assertion set on the inventory (${scheme})`, async () => {
      await page.emulateMedia({ colorScheme: scheme });
      try {
        await page.reload();
        await expect(page.getByRole('heading', { name: 'Machine access', level: 1 })).toBeVisible();
        // Opened, because the panel is most of this surface: the
        // credential rows, the binding card and the journey rail are all only
        // reachable through it.
        await accountRow(page, seed.machine.workload).click();

        const heading = page.getByRole('heading', { name: 'Machine access', level: 1 });
        const well = page.locator('.card');
        const badge = page.locator('.badge').first();
        const mint = page.getByRole('button', {
          name: `Mint credential for ${seed.machine.workload}`,
        });

        await expectPinnedAssertionSet(page, {
          flow: 'machine-access',
          surface: 'machine-access',
          theme: scheme,
          text: [heading, page.locator('.machine__policy'), page.locator('.journey__step').first()],
          radii: [
            [well, 'container'],
            [mint, 'control'],
            [badge, 'badge'],
          ],
          fonts: [
            [heading, 'ui'],
            [page.locator('.kv dd').first(), 'mono'],
          ],
          colours: [
            [heading, 'color', '--tx'],
            [well, 'backgroundColor', '--bg-panel'],
            [well, 'borderTopColor', '--line'],
          ],
          hairlines: [well],
          density: [[mint, '--control']],
        });
      } finally {
        await page.emulateMedia({ colorScheme: null });
      }
    });
  }

  test('a browser operator creates an account, mints, revokes, and deletes it, no CLI', async () => {
    // The whole point of #464: a fresh project must no longer present an inert
    // inventory that only a CLI/API seed can fill. The name is unique per run so
    // a retry (or the second viewport project) never collides with a live
    // sibling and reads a 409 as a broken create.
    const name = `e2e-sa-${test.info().project.name}-${Date.now().toString(36)}`;

    // CREATE. The empty-tab primary action is always present; here the tab is
    // seeded, so the same action sits above the table.
    await page.getByRole('button', { name: 'Create service account', exact: true }).first().click();
    const createDialog = page.getByRole('dialog');
    await expect(createDialog.getByRole('heading', { level: 2 })).toHaveText(
      'Create service account',
    );
    await createDialog.getByLabel('Name').fill(name);
    // Kind defaults to workload, a fresh workload's empty reach is what makes
    // the mint below take the no-ceremony branch.
    await createDialog.getByRole('button', { name: 'Create service account' }).click();
    await expect(createDialog).toBeHidden();
    await expect(
      page.getByRole('status').filter({ hasText: `Created ${name} (workload)` }),
    ).toBeVisible();

    // It is immediately in the inventory and usable, no reload, no CLI.
    const row = accountRow(page, name);
    await expect(row).toBeVisible();
    await row.click();
    const panel = page.locator('.machine__sub');

    // MINT. A fresh account reaches no plaintext, so the mint is the
    // no-passkey branch: the button reads "Mint credential", not "Use a passkey
    // and mint".
    await panel.getByRole('button', { name: `Mint credential for ${name}` }).click();
    const mintDialog = page.getByRole('dialog');
    await expect(mintDialog).toContainText('reaches no plaintext');
    await mintDialog.getByRole('button', { name: 'Mint credential' }).click();
    await expect(mintDialog.locator('.machine__token')).toHaveText(/^hik_1_wl_/);
    const expiry = mintDialog.locator('time');
    await expect(expiry).toBeVisible();
    const expiresAt = await expiry.getAttribute('datetime');
    expect(expiresAt).not.toBeNull();
    expect(Date.parse(expiresAt ?? '')).toBeGreaterThan(Date.now());
    await mintDialog.getByRole('checkbox').check();
    await mintDialog.getByRole('button', { name: 'Done' }).click();
    await expect(mintDialog).toBeHidden();
    await expect(panel.locator('.cred')).toHaveCount(1);

    // REVOKE. It bites at the next request, and the account survives it.
    await panel.getByRole('button', { name: /^Revoke hik_1_wl_/ }).click();
    await expect(panel.locator('.cred')).toHaveCount(0);
    await expect(
      page.getByRole('status').filter({ hasText: 'stops authenticating at the next request' }),
    ).toBeVisible();

    // DELETE, behind a typed-name confirmation. The dialog states the cascade , 
    // the credentials revoked and the grants released, never a refusal, because
    // the server delete is atomic and does not refuse on dependency.
    await panel.getByRole('button', { name: `Delete ${name}` }).click();
    const deleteDialog = page.getByRole('dialog');
    await expect(deleteDialog.getByRole('heading', { level: 2 })).toHaveText(
      `Delete service account · ${name}`,
    );
    await expect(deleteDialog).toContainText('cannot be undone');

    // The destructive button is dead until the exact name is typed.
    const confirm = deleteDialog.getByRole('button', { name: 'Delete service account' });
    await expect(confirm).toBeDisabled();
    await deleteDialog.getByLabel('Confirm the account name to delete it').fill(name);
    await expect(confirm).toBeEnabled();
    await confirm.click();
    await expect(deleteDialog).toBeHidden();
    await expect(page.getByRole('status').filter({ hasText: `Deleted ${name}` })).toBeVisible();

    // And it is gone from the inventory, the surface returns to what it was.
    await expect(accountRow(page, name)).toHaveCount(0);
  });

  test('a duplicate name is refused actionably, without a stale account', async () => {
    // The create 409 is a name already in use among live siblings, a distinct
    // sentence from the mint's ceiling 409, and it must leave the operator able
    // to pick another name rather than staring at a dead form.
    await page.getByRole('button', { name: 'Create service account', exact: true }).first().click();
    const dialog = page.getByRole('dialog');
    // A seeded account name is guaranteed to already be live.
    await dialog.getByLabel('Name', { exact: true }).fill(seed.machine.workload);
    await dialog.getByRole('button', { name: 'Create service account' }).click();
    await expect(dialog.getByRole('alert')).toContainText('already used');
    // The dialog stays open and editable: editing clears the refusal.
    await dialog.getByLabel('Name', { exact: true }).fill(`${seed.machine.workload}-x`);
    await expect(dialog.getByRole('alert')).toHaveCount(0);
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await expect(dialog).toBeHidden();
  });

  test('meets the pinned assertion set with the display-once value on screen', async () => {
    // The mint dialog is the component this ticket exists for, and it is the
    // only place in the SPA a credential value is ever rendered. Asserting only
    // the resting surface would leave it, its confirmation checkbox and its
    // refusal unchecked.
    await accountRow(page, seed.machine.mintable).click();
    await page
      .getByRole('button', { name: `Mint credential for ${seed.machine.mintable}` })
      .click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('button', { name: 'Mint credential' }).click();
    await expect(dialog.locator('.machine__token')).toBeVisible();

    await expectPinnedAssertionSet(page, {
      flow: 'machine-access',
      surface: 'machine-access',
      theme: 'dark',
      text: [dialog.getByRole('heading', { level: 2 }), dialog.locator('.machine__token')],
      radii: [
        [dialog, 'container'],
        [dialog.locator('.machine__token'), 'control'],
      ],
      fonts: [[dialog.locator('.machine__token'), 'mono']],
      colours: [[dialog, 'backgroundColor', '--bg-panel']],
      hairlines: [dialog],
      density: [[dialog.getByRole('button', { name: 'Done' }), '--control']],
    });

    await dialog.getByRole('checkbox').check();
    await dialog.getByRole('button', { name: 'Done' }).click();
    await expect(dialog).toBeHidden();
    await revokeMinted(page);
  });
});

/**
 * Flow: deployment adapters (registry surface `adapters`, #157).
 *
 * It rides this file for the reason the registry states: the merge gate loads
 * `ci.yml` from the base branch, so a spec a PR adds to a group never runs on
 * that PR. machine-access.spec.ts is already in group 3 and is the
 * project-scoped sibling, so the surface's pinned set runs from PR-checked-out
 * content today.
 *
 * What this flow proves, in the ADRs' own terms:
 *
 *  - an adapter and its first target are created from the browser behind the
 *    adapter reauthentication ceremony, with the credential write-only;
 *  - the key subset is explicit: the ticked key is echoed back by name;
 *  - the target's health moves through the real outbox to `Healthy` against
 *    the --dev fake provider (ceremony, outbox, ledger and audit are real);
 *  - pause is instant and needs no ceremony; resume runs the ceremony and
 *    names the revision it catches up to;
 *  - removal is an explicit retain-or-prune decision, and retaining lists the
 *    orphaned names loudly.
 */
const ADAPTERS_PATH = `/orgs/${seed.org}/projects/${seed.project}/adapters`;
/** The one key the flow ticks; the seed always creates at least one secret. */
const ADAPTER_KEY = seed.secrets[0] ?? '';

async function authoriseAdapterCeremony(page: Page): Promise<void> {
  // The target lives in the protected `prod` environment, whose window is
  // capped at 0, so the adapter ceremony is a passkey decision: the virtual
  // authenticator the passkey fixture installed satisfies it, and no shared
  // TOTP step file is touched (desktop and mobile run in parallel projects).
  const dialog = page.getByRole('dialog', { name: 'Confirm it is you' });
  await expect(dialog).toBeVisible();
  // The dialog reads each environment's policy first and only then decides
  // between a code field and a passkey decision; Authorise stays disabled
  // until it has. Deciding before that would type nothing into a field that
  // does not exist yet, and the required field would then block the submit.
  const authorise = dialog.getByRole('button', { name: 'Authorise' });
  await expect(authorise).toBeEnabled();
  const code = dialog.getByLabel('Authenticator code');
  if (await code.isVisible().catch(() => false)) {
    await code.fill(await nextTotpCode());
  }
  await authorise.click();
  await expect(dialog).toBeHidden();
}

test.describe('deployment adapters', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({ sharedSession: true });

  let page: Page;
  // Adapters outlive some tests (the first one keeps its adapter for the later
  // ones), so each run of this describe gets origins of its own, or a
  // --repeat-each run finds the previous run's adapter.
  let run = '';
  let adapterOrigin = '';
  let movedOrigin = '';

  test.beforeAll(({}, testInfo) => {
    run = `${testInfo.project.name}-${testInfo.repeatEachIndex}-${testInfo.retry}`;
    adapterOrigin = `https://forgejo-e2e-${run}.example`;
    movedOrigin = `https://forgejo-e2e-moved-${run}.example`;
  });

  test.beforeEach(async ({ passkeyPage }) => {
    page = passkeyPage;
    await page.goto(ADAPTERS_PATH);
    await expect(page.getByRole('heading', { name: 'Deployment adapters', level: 1 })).toBeVisible();
  });

  test('creates an adapter behind the ceremony, watches it converge, pauses, resumes and removes', async () => {
    expect(ADAPTER_KEY).not.toBe('');

    // Create: provider, origin, a write-only credential, and the first target
    // with one ticked key. The save opens the adapter-purpose ceremony over
    // exactly the target's environment; the code authorises it.
    await page.getByRole('button', { name: 'Add adapter' }).click();
    const form = page.getByRole('complementary', { name: 'New adapter' });
    await form.getByLabel('Origin').fill(adapterOrigin);
    await form.getByLabel('Credential').fill('e2e-provider-token');
    await form.getByRole('combobox', { name: 'Environment', exact: true }).selectOption(seed.prod);
    await form.getByRole('textbox', { name: 'Owner', exact: true }).fill('acme');
    await form.getByRole('textbox', { name: 'Repository', exact: true }).fill('app');
    await form.getByLabel('Name prefix').fill('E2E_');
    await form.getByRole('checkbox', { name: ADAPTER_KEY, exact: true }).check();
    await form.getByRole('button', { name: 'Save' }).click();
    await authoriseAdapterCeremony(page);
    await expect(page.locator('.adapters__done')).toContainText('Adapter created');

    // The credential never comes back: the panel says only that one is set.
    const panel = page.getByRole('region', { name: `Adapter ${adapterOrigin}` });
    await expect(panel).toBeVisible();
    await expect(panel.getByText('credential set')).toBeVisible();
    await expect(page.getByText('e2e-provider-token')).toHaveCount(0);

    // The target row opens its detail; the ticked key is echoed by name and
    // the real outbox converges it against the fake provider.
    const row = panel.locator('.adapters__target').first();
    await row.click();
    const detail = page.getByRole('complementary', { name: 'Target detail' });
    await expect(detail).toBeVisible();
    await expect(detail.getByRole('list', { name: 'Member keys' })).toContainText(ADAPTER_KEY);
    // The environment published before the adapter existed, so a fresh target
    // starts `never`; a resync drives its first converge against the fake
    // provider. Resync pushes, so it runs the ceremony.
    await expect(detail.locator('.adapters__health')).toHaveText(/Never synced/);
    await detail.getByRole('button', { name: 'Resync' }).click();
    await authoriseAdapterCeremony(page);
    await expect(detail.locator('.adapters__health')).toHaveText(/Healthy/, { timeout: 20_000 });
    await expect(detail.locator('.adapters__facts')).toContainText('rev ');
    // The workflow mapping is names only, prefixed, and carries no value.
    await expect(detail.locator('.adapters__workflow')).toContainText(`E2E_${ADAPTER_KEY}`);

    // Pause needs no ceremony; the chip says so in words.
    await detail.getByRole('button', { name: 'Pause' }).click();
    await expect(detail.locator('.adapters__health')).toHaveText(/Paused/);
    await expect(detail.getByRole('button', { name: 'Resync' })).toBeDisabled();

    // Resume pushes again, so it runs the ceremony and names its revision.
    await detail.getByRole('button', { name: 'Resume' }).click();
    await authoriseAdapterCeremony(page);
    await expect(page.locator('.adapters__done')).toContainText(/Catching up to revision \d+/);
    await expect(detail.locator('.adapters__health')).toHaveText(/Healthy/, { timeout: 20_000 });

    // Removal is an explicit decision: neither option is preselected, and
    // retaining lists the names left behind.
    await detail.getByRole('button', { name: 'Remove' }).click();
    const remove = page.getByRole('dialog', { name: /Remove target/ });
    await expect(remove.getByRole('button', { name: 'Remove target' })).toBeDisabled();
    await remove.getByRole('radio', { name: /Retain/ }).check();
    await remove.getByRole('button', { name: 'Remove target' }).click();
    await expect(page.locator('.adapters__done')).toContainText(`E2E_${ADAPTER_KEY}`);
    await expect(panel.locator('.adapters__target')).toHaveCount(0);
  });

  test('configures a Vault namespace, mount and path with a write-only credential', async () => {
    // The browser fixture uses the --dev provider. Provider contracts and
    // real Vault/OpenBao lifecycle proof live in the Go suites, separately.
    const origin = `https://vault-e2e-${run}.example/team-a`;
    const credential = '{"method":"token","token":"e2e-vault-private"}';
    await page.getByRole('button', { name: 'Add adapter' }).click();
    const form = page.getByRole('complementary', { name: 'New adapter' });
    await form.getByRole('combobox', { name: 'Provider', exact: true }).selectOption('vault-kv');
    await form.getByLabel('Server address', { exact: true }).fill(origin);
    await form.getByLabel('Credential', { exact: true }).fill(credential);
    await form.getByRole('combobox', { name: 'Environment', exact: true }).selectOption(seed.prod);
    await form.getByLabel('KV v2 mount', { exact: true }).fill('secret');
    await form.getByLabel('Path prefix', { exact: true }).fill('apps/prod');
    await form.getByLabel('Name prefix', { exact: true }).fill('KV_');
    await form.getByRole('checkbox', { name: ADAPTER_KEY, exact: true }).check();
    await form.getByRole('button', { name: 'Save' }).click();
    await authoriseAdapterCeremony(page);
    await expect(page.locator('.adapters__done')).toContainText('Adapter created');
    const panel = page.getByRole('region', { name: `Adapter ${origin}` });
    await expect(panel.getByText('credential set')).toBeVisible();
    await expect(page.getByText('e2e-vault-private')).toHaveCount(0);
    await panel.locator('.adapters__target').first().click();
    const detail = page.getByRole('complementary', { name: 'Target detail' });
    await expect(detail.getByRole('list', { name: 'Member keys' })).toContainText(ADAPTER_KEY);
    await detail.getByRole('button', { name: 'Resync' }).click();
    await authoriseAdapterCeremony(page);
    await expect(detail.locator('.adapters__health')).toHaveText(/Healthy/, { timeout: 20_000 });
    await expect(detail.locator('.adapters__facts')).toContainText('secret/apps/prod');
    await expect(detail.locator('.adapters__workflow')).toHaveText(`${ADAPTER_KEY}: KV_${ADAPTER_KEY}`);
    await expect(detail).not.toContainText('e2e-vault-private');
    await detail.getByRole('button', { name: 'Remove' }).click();
    const remove = page.getByRole('dialog', { name: /Remove target/ });
    await expect(remove.getByRole('button', { name: 'Remove target' })).toBeDisabled();
    await remove.getByRole('radio', { name: /Retain/ }).check();
    await remove.getByRole('button', { name: 'Remove target' }).click();
    await expect(page.locator('.adapters__done')).toContainText(`KV_${ADAPTER_KEY}`);
    await expect(panel.locator('.adapters__target')).toHaveCount(0);
    await panel.getByRole('button', { name: 'Delete adapter' }).click();
    const deleteAdapter = page.getByRole('dialog', { name: /Delete adapter/ });
    await expect(deleteAdapter.getByRole('button', { name: 'Delete adapter' })).toBeDisabled();
    await deleteAdapter.getByRole('radio', { name: /Retain/ }).check();
    await deleteAdapter.getByRole('button', { name: 'Delete adapter' }).click();
    await expect(panel).toHaveCount(0);
  });

  test('keeps the GHES API base URL and requires explicit environment-create consent', async () => {
    const origin = `https://ghes-e2e-${run}.example/api/v3`;
    await page.getByRole('button', { name: 'Add adapter' }).click();
    const form = page.getByRole('complementary', { name: 'New adapter' });
    await form.getByRole('combobox', { name: 'Provider', exact: true }).selectOption('github-actions');
    await form.getByLabel('GitHub API base URL').fill(origin);
    await form.getByLabel('Credential').fill('e2e-github-provider-token');
    await form.getByRole('combobox', { name: 'Environment', exact: true }).selectOption(seed.prod);
    await form.getByLabel('Destination').selectOption('environment');
    await form.getByRole('textbox', { name: 'Owner', exact: true }).fill('acme');
    await form.getByRole('textbox', { name: 'Repository', exact: true }).fill('app');
    await form.getByRole('textbox', { name: 'GitHub environment', exact: true }).fill('production');
    const consent = form.getByRole('checkbox', { name: /Create the GitHub environment if missing/ });
    await expect(consent).not.toBeChecked();
    await expect(form).toContainText('Administration:write');
    await consent.check();
    await form.getByRole('checkbox', { name: ADAPTER_KEY, exact: true }).check();
    await form.getByRole('button', { name: 'Save' }).click();
    await authoriseAdapterCeremony(page);
    await expect(page.locator('.adapters__done')).toContainText('Adapter created');
    const panel = page.getByRole('region', { name: `Adapter ${origin}` });
    await expect(panel).toBeVisible();
    await page.reload();
    await expect(panel).toBeVisible();
    await expect(panel).not.toContainText('e2e-github-provider-token');
    await panel.getByRole('button', { name: 'Delete adapter' }).click();
    const remove = page.getByRole('dialog', { name: /Delete adapter/ });
    await remove.getByRole('radio', { name: /Retain/ }).check();
    await remove.getByRole('button', { name: 'Delete adapter' }).click();
    await expect(panel).toHaveCount(0);
  });

  for (const finding of ['possible_capture', 'owned_missing']) {
    test(`surfaces the real journal ${finding} finding after provider conflict`, async () => {
      const origin = `https://${finding.replace('_', '-')}-e2e-${run}.example`;
      const key = finding === 'possible_capture' ? ADAPTER_KEY : seed.config;
      const prefix = finding === 'possible_capture' ? 'CAPTURE_' : 'MISSING_';
      await page.getByRole('button', { name: 'Add adapter' }).click();
      const form = page.getByRole('complementary', { name: 'New adapter' });
      await form.getByRole('combobox', { name: 'Provider', exact: true }).selectOption('github-actions');
      await form.getByLabel('GitHub API base URL').fill(origin);
      await form.getByLabel('Credential').fill(`e2e-${finding.replace('_', '-')}`);
      await form.getByRole('combobox', { name: 'Environment', exact: true }).selectOption(seed.prod);
      await form.getByRole('textbox', { name: 'Owner', exact: true }).fill('acme');
      await form.getByRole('textbox', { name: 'Repository', exact: true }).fill(finding);
      await form.getByLabel('Name prefix').fill(prefix);
      await form.getByRole('checkbox', { name: key, exact: true }).check();
      await form.getByRole('button', { name: 'Save' }).click();
      await authoriseAdapterCeremony(page);
      const panel = page.getByRole('region', { name: `Adapter ${origin}` });
      await expect(panel).toBeVisible();
      try {
        await panel.locator('.adapters__target').first().click();
        const detail = page.getByRole('complementary', { name: 'Target detail' });
        await detail.getByRole('button', { name: 'Resync' }).click();
        await authoriseAdapterCeremony(page);
        if (finding === 'owned_missing') {
          // First convergence acquires ownership. Only the next provider
          // update simulates a lost owned variable and conflicting recreation.
          await expect(detail.locator('.adapters__health')).toHaveText(/Healthy/, { timeout: 20_000 });
          await detail.getByRole('button', { name: 'Resync' }).click();
          await authoriseAdapterCeremony(page);
        }
        const findings = detail.getByRole('list', { name: 'Sync findings' });
        await expect(findings).toContainText(finding, { timeout: 20_000 });
        await expect(findings).toContainText(`${prefix}${key}`);
        await expect(findings).toContainText(finding === 'possible_capture'
          ? 'Explicit adoption is required.'
          : 'Ownership is retained for recreation.');
        // Reload reads the durable completed effect through the API again;
        // the target id is in the URL, so the side panel reopens on its own.
        await page.reload();
        await expect(page.getByRole('list', { name: 'Sync findings' })).toContainText(finding);
      } finally {
        // Retain is the explicit safe cleanup for conflicted ownership. Each
        // case owns a unique adapter, so later count assertions stay isolated.
        await page.goto(ADAPTERS_PATH);
        await panel.getByRole('button', { name: 'Delete adapter' }).click();
        const remove = page.getByRole('dialog', { name: /Delete adapter/ });
        await remove.getByRole('radio', { name: /Retain/ }).check();
        await remove.getByRole('button', { name: 'Delete adapter' }).click();
        await expect(panel).toHaveCount(0);
      }
    });
  }

  for (const scheme of COLOR_SCHEMES) {
    for (const surface of surfacesForFlow('adapters')) {
      test(`meets the pinned assertion set on ${surface.label} (${scheme})`, async ({}, testInfo) => {
        await page.emulateMedia({ colorScheme: scheme });
        try {
          const heading = page.getByRole('heading', { name: 'Deployment adapters', level: 1 });
          await expect(heading).toBeVisible();
          const panel = page.getByRole('region', { name: `Adapter ${adapterOrigin}` });
          await expect(panel).toBeVisible();
          const origin = panel.locator('.adapters__origin');
          const badge = panel.locator('.badge').first();
          const addTarget = panel.getByRole('button', { name: 'Add target' });
          const rowDensity = testInfo.project.name === 'mobile' ? '--touch' : '--row';

          await expectPinnedAssertionSet(page, {
            flow: 'adapters',
            surface: surface.id,
            theme: scheme,
            text: [heading, origin],
            radii: [
              [panel, 'container'],
              [addTarget, 'control'],
              [badge, 'badge'],
            ],
            fonts: [
              [heading, 'ui'],
              [origin, 'mono'],
            ],
            colours: [
              [heading, 'color', '--tx'],
              [panel, 'backgroundColor', '--bg-panel'],
              [panel, 'borderTopColor', '--panel-line'],
            ],
            hairlines: [panel],
            density: [[addTarget, rowDensity]],
          });
        } finally {
          await page.emulateMedia({ colorScheme: null });
        }
      });
    }
  }

  // The adapter lifecycle the registry attributed to #504: probe and plan a
  // target without a value or a write; replace the write-only credential;
  // move the origin as a durable scrub-before-switch job, exercising BOTH
  // exits of an attention-required move (cancel reconverges the old route,
  // resume with a working credential completes the switch); revoke custody;
  // and tear the adapter down behind the same retain-or-prune decision a
  // single target takes. The --dev fake provider refuses the literal
  // credential `revoked`, which is what makes the attention path deterministic.
  test('probes, plans, replaces the credential, moves the origin both ways, revokes, and deletes', async () => {
    const panel = page.getByRole('region', { name: `Adapter ${adapterOrigin}` });
    await expect(panel).toBeVisible();

    // A target again: the first test removed its target, and a move spans
    // every target the adapter has. A route is durable identity even after
    // removal (the (adapter, destination, environment) row stays unique across
    // tombstones), so this is a different repository; a fresh prefix keeps the
    // retained names of the first test out of the way, so the plan below is a
    // clean create.
    await panel.getByRole('button', { name: 'Add target' }).click();
    const form = page.getByRole('form', { name: 'Add target' });
    await form.getByRole('combobox', { name: 'Environment', exact: true }).selectOption(seed.prod);
    await form.getByRole('textbox', { name: 'Owner', exact: true }).fill('acme');
    await form.getByRole('textbox', { name: 'Repository', exact: true }).fill('app-lifecycle');
    await form.getByLabel('Name prefix').fill('LC_');
    await form.getByRole('checkbox', { name: ADAPTER_KEY, exact: true }).check();
    await form.getByRole('button', { name: 'Save' }).click();
    await authoriseAdapterCeremony(page);
    await expect(page.locator('.adapters__done')).toContainText('Target added');
    await panel.locator('.adapters__target').first().click();
    const detail = page.getByRole('complementary', { name: 'Target detail' });
    await expect(detail).toBeVisible();

    // PROBE: identity and expiry, no ceremony, no value.
    await detail.getByRole('button', { name: 'Test connection' }).click();
    const connection = detail.locator('dl[aria-label="Connection"]');
    await expect(connection).toBeVisible();
    await expect(connection).toContainText('dev-fake');
    await expect(connection).toContainText('never');

    // PLAN: the value-blind name plan names the prefixed create and nothing else.
    await detail.getByRole('button', { name: 'Plan' }).click();
    const planned = detail.getByRole('list', { name: 'Planned changes' });
    await expect(planned).toContainText(`create secret LC_${ADAPTER_KEY}`);
    await expect(page.getByText('e2e-provider-token')).toHaveCount(0);

    // REPLACE the credential behind the credential-set ceremony. It is
    // write-only: the form empties and the panel still says only "set". The
    // target detail is a side panel over the page, so it closes first.
    await detail.getByRole('button', { name: 'Close' }).click();
    await panel.getByRole('button', { name: 'Replace credential' }).click();
    const credentialForm = page.getByRole('form', { name: 'Replace credential' });
    await credentialForm.getByLabel('Credential').fill('e2e-provider-token-2');
    await credentialForm.getByRole('button', { name: 'Replace' }).click();
    await authoriseAdapterCeremony(page);
    await expect(page.locator('.adapters__done')).toContainText('Credential replaced');
    await expect(panel.getByText('credential set')).toBeVisible();
    await expect(page.getByText('e2e-provider-token-2')).toHaveCount(0);

    // MOVE, exit one: the new origin's credential is refused, the move needs
    // attention, and cancel reconverges the old route. The move id is carried
    // in the URL (an id, never a secret) so the follow-up survives a reload.
    const startMove = async (credential: string) => {
      await panel.getByRole('button', { name: 'Change origin' }).click();
      const moveForm = page.getByRole('form', { name: 'Change origin' });
      await moveForm.getByLabel('New origin').fill(movedOrigin);
      await moveForm.getByLabel('New credential').fill(credential);
      await moveForm.getByRole('button', { name: 'Start move' }).click();
      await authoriseAdapterCeremony(page);
      await expect(page.locator('.adapters__done')).toContainText('Origin move started');
      await expect(page).toHaveURL(/[?&]move=/);
    };
    await startMove('revoked');
    const move = page.getByRole('complementary', { name: 'Route move' });
    await expect(move).toBeVisible();
    await expect(move.locator('.adapters__move-state')).toHaveText(/attention required/, { timeout: 30_000 });
    await expect(move).toContainText('Resume with a working credential, or cancel');
    await page.reload();
    await expect(move.locator('.adapters__move-state')).toHaveText(/attention required/);
    const cancellation = page.waitForResponse((response) =>
      response.request().method() === 'DELETE' && response.url().includes('/adapter-moves/'),
    );
    await move.getByRole('button', { name: 'Cancel move' }).click();
    await authoriseAdapterCeremony(page);
    await expect(page.locator('.adapters__done')).toContainText('Move canceled');
    await expect(move.locator('.adapters__move-state')).toHaveText(/canceled/, { timeout: 30_000 });
    const canceledMove = zAdapterMove.parse(await (await cancellation).json());
    // Cancellation queues reconvergence; its terminal move state does not
    // settle that job. Starting another move while it runs races the real
    // provider fence. Observe the old-route outcome before changing it again.
    await expect.poll(async () => {
      const response = await page.request.get(
        `${BASE_URL}/api/v1/orgs/${seed.org}/projects/${seed.project}/adapter-moves/${canceledMove.id}`,
      );
      expect(response.status()).toBe(200);
      const current = zAdapterMove.parse(await response.json());
      return current.targets.flatMap((target) =>
        target.jobs.filter((job) => job.kind === 'converge').map((job) => job.state),
      );
    }).toEqual(['succeeded']);
    await move.getByRole('button', { name: 'Close' }).click();
    await expect(panel).toBeVisible();

    // MOVE, exit two: attention again, then resume with a working credential
    // completes the switch and the adapter answers to the new origin.
    await startMove('revoked');
    await expect(move.locator('.adapters__move-state')).toHaveText(/attention required/, { timeout: 30_000 });
    await move.getByRole('button', { name: 'Resume with a new credential' }).click();
    const resumeForm = page.getByRole('form', { name: 'Resume move' });
    await expect(resumeForm.getByLabel('New origin')).toHaveValue(movedOrigin);
    await resumeForm.getByLabel('New credential').fill('e2e-provider-token-3');
    await resumeForm.getByRole('button', { name: 'Resume move' }).click();
    await authoriseAdapterCeremony(page);
    await expect(page.locator('.adapters__done')).toContainText('Move resumed');
    await expect(move.locator('.adapters__move-state')).toHaveText(/completed/, { timeout: 30_000 });
    await move.getByRole('button', { name: 'Close' }).click();
    const moved = page.getByRole('region', { name: `Adapter ${movedOrigin}` });
    await expect(moved).toBeVisible();
    await expect(page.getByRole('region', { name: `Adapter ${adapterOrigin}` })).toHaveCount(0);
    await expect(page.getByText('e2e-provider-token-3')).toHaveCount(0);

    // REVOKE custody: the consequence is stated first; afterwards the panel
    // says "absent" and the revoke action is gone until a credential is set.
    await moved.getByRole('button', { name: 'Revoke credential' }).click();
    const revoke = page.getByRole('dialog', { name: /Revoke credential for/ });
    await expect(revoke).toContainText('remote scrub may then be impossible');
    await revoke.getByRole('button', { name: 'Revoke credential' }).click();
    await expect(page.locator('.adapters__done')).toContainText('Credential revoked');
    await expect(moved.getByText('credential absent')).toBeVisible();
    await expect(moved.getByRole('button', { name: 'Revoke credential' })).toBeDisabled();

    // DELETE behind the explicit decision; retain lists the orphaned names.
    await moved.getByRole('button', { name: 'Delete adapter' }).click();
    const remove = page.getByRole('dialog', { name: /Delete adapter/ });
    await expect(remove.getByRole('button', { name: 'Delete adapter' })).toBeDisabled();
    await remove.getByRole('radio', { name: /Retain/ }).check();
    await remove.getByRole('button', { name: 'Delete adapter' }).click();
    await expect(page.locator('.adapters__done')).toContainText(`LC_${ADAPTER_KEY}`);
    await expect(page.getByRole('region', { name: /^Adapter / })).toHaveCount(0);
  });
});

/**
 * Project audit (#572, registry surface `project-audit`): the project's own
 * trail behind `audit-read@project`, with the environment as a filter. The
 * export is a same-origin GET under the session cookie, one literal route per
 * scope, so the parity registry can see all three export operations reached.
 */
test.describe('project audit', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({ sharedSession: true });

  let page: Page;
  const AUDIT_PATH = `/orgs/${seed.org}/projects/${seed.project}/audit`;

  test.beforeEach(async ({ passkeyPage }) => {
    page = passkeyPage;
    await page.goto(AUDIT_PATH);
    await expect(page.getByRole('heading', { name: 'Project audit', level: 1 })).toBeVisible();
  });

  test('reads the project trail, narrows it to one environment, and exports each scope', async () => {
    const rows = page.locator('.audit__row');
    await expect(rows.first()).toBeVisible();
    const exportLink = page.getByRole('button', { name: 'Export JSONL' });
    const projectRequest = page.waitForRequest((r) => new URL(r.url()).pathname === `/api/v1/orgs/${seed.org}/projects/${seed.project}/audit/export`);
    const projectDownload = page.waitForEvent('download');
    await exportLink.click();
    await projectRequest;
    await projectDownload;

    // The environment picker narrows the trail to that environment's slice and
    // the export follows it; the seeded value publishes make it non-empty.
    await page.getByLabel('Environment').selectOption(seed.dev);
    await page.getByRole('button', { name: 'Apply filter' }).click();
    await expect(rows.first()).toBeVisible();
    await rows.first().click();
    const detail = page.getByRole('complementary', { name: 'Event detail' });
    await expect(detail).toContainText(seed.dev);
    // The detail panel is modal over the trail: close it to reach the export.
    await page.keyboard.press('Escape');
    await expect(detail).toBeHidden();

    const download = page.waitForEvent('download');
    const environmentRequest = page.waitForRequest((r) => new URL(r.url()).pathname === `/api/v1/orgs/${seed.org}/projects/${seed.project}/environments/${seed.dev}/audit/export`);
    await exportLink.click();
    await environmentRequest;
    const file = await download;
    expect(file.suggestedFilename()).toMatch(/\.jsonl$/);
    const body = readFileSync(await file.path(), 'utf8').trim();
    expect(body.length).toBeGreaterThan(0);
    for (const line of body.split('\n')) {
      const event = z.object({ seq: z.number(), env_id: z.string().optional() }).parse(JSON.parse(line));
      expect(event.env_id).toBe(seed.dev);
    }

    // Clear restores the whole project and the project export route.
    await page.getByRole('button', { name: 'Clear' }).click();
    await expect(page.getByLabel('Environment')).toHaveValue('');
    await expect(exportLink).toBeEnabled();
    const clearedRequest = page.waitForRequest((r) => new URL(r.url()).pathname === `/api/v1/orgs/${seed.org}/projects/${seed.project}/audit/export`);
    const clearedDownload = page.waitForEvent('download');
    await exportLink.click();
    await clearedRequest;
    await clearedDownload;
  });

  for (const scheme of COLOR_SCHEMES) {
    for (const surface of surfacesForFlow('project-audit')) {
      test(`meets the pinned assertion set on ${surface.label} (${scheme})`, async ({}, testInfo) => {
        await page.emulateMedia({ colorScheme: scheme });
        try {
          // Narrow before the sweep, as the org audit flow does: the pinned set
          // focuses and measures every interactive element on the page.
          await page.getByRole('textbox', { name: 'Operation', exact: true }).fill('grant.created');
          await page.getByRole('button', { name: 'Apply filter' }).click();
          await expect(page.locator('.audit__row').first()).toBeVisible();

          const heading = page.getByRole('heading', { name: 'Project audit', level: 1 });
          const panel = page.locator('.panel').first();
          const op = page.locator('.audit__row-op').first();
          const badge = page.locator('.audit__outcome').first();
          const apply = page.getByRole('button', { name: 'Apply filter' });
          const rowDensity = testInfo.project.name === 'mobile' ? '--touch' : '--row';

          await expectPinnedAssertionSet(page, {
            flow: 'project-audit',
            surface: surface.id,
            theme: scheme,
            text: [heading, op],
            radii: [
              [panel, 'container'],
              [apply, 'control'],
              [badge, 'badge'],
            ],
            fonts: [
              [heading, 'ui'],
              [op, 'mono'],
            ],
            colours: [
              [heading, 'color', '--tx'],
              [panel, 'backgroundColor', '--bg-panel'],
              [panel, 'borderTopColor', '--panel-line'],
            ],
            hairlines: [panel],
            density: [[apply, rowDensity]],
          });
        } finally {
          await page.emulateMedia({ colorScheme: null });
        }
      });
    }
  }
});

/**
 * Browser-only lifecycle acceptance (#504).
 *
 * One operator, one browser, no CLI: from a fresh organisation to a
 * Kubernetes-ready delivery. The instance is the suite's shared one, bootstrapped
 * with `hikyo admin create` (host-local authority, the one accepted exception at
 * the start of the journey); the seeded fixture tenant exists beside the
 * organisation this flow creates and is never touched by it, so what is proved
 * is the organisation-scoped lifecycle from nothing, not instance-level
 * defaults on an otherwise empty database. Every Hikyo-side prerequisite the operator
 * needs (`kubernetes-operator.mdx` § The five-step journey) is done from the
 * SPA, and the delivery wire is then exercised the way the operator's
 * controller does it, a bearer fetch of the environment projection, so the
 * proof is the delivered projection, not a screen that says "configured".
 *
 * The journey, in order: organisation, project, environments, declared config
 * and secret with first values, publish, a human invitation, a workload
 * service account with a display-once credential and its read grant, the
 * per-project machine-reveal opt-in, the reveal grant, the delivery fetch, a
 * CI adapter target converging to Healthy, the audit trail, and two supported
 * recoveries: rotating a leaked machine credential (the old one is refused at
 * the next fetch) and rolling a bad publish back through the history drawer.
 */
const zDelivered = z.object({
  current: z.boolean(),
  keys: z.array(
    z.object({
      name: z.string(),
      classification: z.string(),
      value: z.string().optional(),
    }),
  ),
});

/** captureCreated resolves the id of the row a POST to `pathname` created. */
async function captureCreated<T>(
  page: Page,
  pathname: string,
  schema: z.ZodType<T>,
  act: () => Promise<void>,
): Promise<T> {
  const response = page.waitForResponse(
    (candidate) =>
      candidate.request().method() === 'POST' &&
      new URL(candidate.url()).pathname === pathname &&
      candidate.status() === 201,
  );
  await act();
  return schema.parse(await (await response).json());
}

/**
 * Secret-bearing assertions are made on booleans so a regression prints
 * "false", never the value it was checking for.
 */
async function expectAbsentFromPage(page: Page, value: string, what: string): Promise<void> {
  expect(value).not.toBe('');
  expect((await page.content()).includes(value), `${what} is present in the page`).toBe(false);
}

/** Observe the real browser request without replacing its response. */
async function captureTransitResponse<T>(
  page: Page,
  pathname: string,
  method: 'GET' | 'POST' | 'PATCH',
  schema: z.ZodType<T>,
  act: () => Promise<void>,
): Promise<T> {
  const response = page.waitForResponse((candidate) =>
    candidate.request().method() === method && new URL(candidate.url()).pathname === pathname,
  );
  await act();
  const received = await response;
  expect(received.status()).toBe(method === 'POST' && pathname.endsWith('/transit-keys') ? 201 : 200);
  return schema.parse(await received.json());
}

// #820 rides this existing CI shard. Every management and data-plane assertion
// below reaches the real embedded SPA and Go service; no response is mocked.
test.describe('transit keys', () => {
  test.use({ sharedSession: true });

  test('runs the real transit lifecycle, every cryptographic operation and display-once plaintext', async ({ passkeyPage: page }, testInfo) => {
    const projectApi = `/api/v1/orgs/${seed.org}/projects/${seed.project}`;
    const route = `/orgs/${seed.org}/projects/${seed.project}/transit-keys`;
    await page.goto(`${route}?env=${seed.dev}`);
    await expect(page.getByRole('heading', { name: 'Transit keys', level: 1 })).toBeVisible();
    const writeHeaders = async () => {
      const csrf = (await page.context().cookies(BASE_URL)).find((cookie) => cookie.name === '__Host-hikyo-csrf');
      if (csrf === undefined || csrf.value === '') throw new Error('Missing browser CSRF companion');
      return { Origin: BASE_URL, 'X-Hikyo-CSRF': csrf.value };
    };
    // Each viewport owns an environment, so the empty-state proof does not
    // depend on execution order or another flow's keys.
    const environmentResponse = await page.request.post(`${projectApi}/environments`, {
      headers: await writeHeaders(), data: { name: `transit-${testInfo.project.name}` },
    });
    expect(environmentResponse.status()).toBe(201);
    const environment = zEnvironment.parse(await environmentResponse.json());
    const api = `${projectApi}/environments/${environment.id}/transit-keys`;
    const selectKey = async (name: string) => {
      await page.getByRole('button', { name: `Inspect ${name}`, exact: true }).click();
      await expect(page.getByRole('heading', { name: 'Key versions' })).toBeVisible();
      await expect(page).toHaveURL(new RegExp(`key=${name}(?:&|$)`));
    };
    const manage = async (label: string, endpoint: string, fill?: () => Promise<void>) => {
      await page.getByRole('region', { name: 'Key management', exact: true }).getByRole('button', { name: label, exact: true }).click();
      const dialog = page.getByRole('dialog', { name: label, exact: true });
      if (fill !== undefined) await fill();
      const key = await captureTransitResponse(page, endpoint, label === 'Configure key' ? 'PATCH' : 'POST', zTransitKey, async () => {
        await dialog.getByRole('button', { name: label, exact: true }).click();
      });
      await expect(dialog).toBeHidden();
      // A mutation's response can precede its metadata refetch. Wait for the
      // public version/state before filling a form keyed by that revision.
      const facts = page.getByRole('region', { name: 'Selected Transit key', exact: true }).locator('dl');
      await expect(facts.locator('dt').filter({ hasText: /^State$/ }).locator('+ dd')).toHaveText(key.state);
      await expect(facts.locator('dt').filter({ hasText: /^Latest version$/ }).locator('+ dd')).toHaveText(String(key.latest_version));
      await expect(facts.locator('dt').filter({ hasText: /^Compromised through version$/ }).locator('+ dd')).toHaveText(String(key.compromised_through_version));
      return key;
    };
    const chooseOperation = async (operation: string) => {
      await page.getByRole('combobox', { name: 'Operation', exact: true }).selectOption(operation);
    };
    const run = async <T,>(name: string, operation: string, schema: z.ZodType<T>) =>
      captureTransitResponse(page, `${api}/${name}/${operation}`, 'POST', schema, async () => {
        await page.getByRole('button', { name: 'Run operation', exact: true }).click();
      });
    const clearPlaintext = async (plaintext: string) => {
      const clear = page.getByRole('button', { name: 'Clear result', exact: true });
      await expect(clear).toBeDisabled();
      await page.getByRole('checkbox', { name: 'I have stored this plaintext', exact: true }).check();
      await clear.click();
      await expect(page.getByLabel('Plaintext output (base64)', { exact: true })).toHaveCount(0);
      await expectAbsentFromPage(page, plaintext, 'display-once Transit plaintext');
    };
    const createKey = async (name: string, algorithm: string, plaintext = false) => {
      await page.getByRole('button', { name: 'Create key', exact: true }).click();
      const dialog = page.getByRole('dialog', { name: 'Create transit key', exact: true });
      await dialog.getByLabel('Key name', { exact: true }).fill(name);
      await dialog.getByLabel('Algorithm', { exact: true }).selectOption(algorithm);
      if (plaintext) await dialog.getByRole('checkbox', { name: 'Allow plaintext data keys', exact: true }).check();
      const key = await captureTransitResponse(page, api, 'POST', zTransitKey, async () => {
        await dialog.getByRole('button', { name: 'Create key', exact: true }).click();
      });
      await expect(dialog).toBeHidden();
      await selectKey(name);
      return key;
    };
    try {
      await page.goto(`${route}?env=${environment.id}`);
      await expect(page.getByRole('combobox', { name: 'Environment', exact: true })).toHaveValue(environment.id);
      const empty = page.getByRole('status').filter({ hasText: 'No Transit keys in this environment.' });
      await expectStatusIsTextAndAria(page, empty);

      const encryption = await createKey('encryption', 'xchacha20-poly1305', true);
      expect(encryption.exportable).toBe(false);
      expect(encryption.latest_version).toBe(1n);
      await expect(page.getByRole('region', { name: 'Selected Transit key', exact: true })).toContainText('crypto-use');
      const message = Buffer.from(`transit-input-${testInfo.project.name}`).toString('base64');
      const context = Buffer.from('browser-transit-context').toString('base64');
      await chooseOperation('encrypt');
      await page.getByLabel('Plaintext (base64)', { exact: true }).fill(message);
      await page.getByLabel('Context (base64)', { exact: true }).fill(context);
      const encrypted = await run('encryption', 'encrypt', zTransitCiphertextResult);
      expect(encrypted.ciphertext).toMatch(/^hikyo:v1:/);
      await expect(page.getByLabel('Ciphertext output', { exact: true })).toHaveValue(encrypted.ciphertext);

      await chooseOperation('decrypt');
      await page.getByLabel('Ciphertext', { exact: true }).fill(encrypted.ciphertext);
      await page.getByLabel('Context (base64)', { exact: true }).fill(context);
      const decrypted = await run('encryption', 'decrypt', zTransitDecryptResult);
      expect(decrypted.plaintext === message, 'Transit decrypt did not recover the input').toBe(true);
      expect(await page.getByLabel('Plaintext output (base64)', { exact: true }).inputValue() === message,
        'the decrypt output is not the real plaintext').toBe(true);
      await clearPlaintext(message);

      const rotated = await manage('Rotate key', `${api}/encryption/rotate`);
      expect(rotated.latest_version).toBe(2n);
      await chooseOperation('rewrap');
      await page.getByLabel('Ciphertext', { exact: true }).fill(encrypted.ciphertext);
      await page.getByLabel('Context (base64)', { exact: true }).fill(context);
      const rewrapped = await run('encryption', 'rewrap', zTransitCiphertextResult);
      expect(rewrapped.key_version).toBe(2n);
      expect(rewrapped.ciphertext).toMatch(/^hikyo:v2:/);

      await chooseOperation('datakey');
      await page.getByLabel('Data key size', { exact: true }).selectOption('256');
      await page.getByRole('checkbox', { name: 'Return plaintext data key', exact: true }).check();
      const dataKey = await run('encryption', 'datakey', zTransitDataKeyResult);
      if (dataKey.plaintext == null) throw new Error('The real data-key operation omitted requested plaintext');
      expect(Buffer.from(dataKey.plaintext, 'base64').length).toBe(32);
      expect(await page.getByLabel('Plaintext output (base64)', { exact: true }).inputValue() === dataKey.plaintext,
        'the displayed data key differs from the real response').toBe(true);
      await clearPlaintext(dataKey.plaintext);

      // This is explicit synthetic-blur coverage of the rendered application.
      // Pinned headless Chromium keeps both tabs focused, including after a
      // secondary CDP session disables focus emulation. Native OS/window focus
      // loss is not proven here. The real data key still comes from the server.
      const focusedDataKey = await run('encryption', 'datakey', zTransitDataKeyResult);
      if (focusedDataKey.plaintext == null) throw new Error('The focus-loss data key omitted requested plaintext');
      await expect(page.getByLabel('Plaintext output (base64)', { exact: true })).toBeVisible();
      await page.evaluate(() => window.dispatchEvent(new Event('blur')));
      await expect(page.getByLabel('Plaintext output (base64)', { exact: true })).toHaveCount(0);
      await expectAbsentFromPage(page, focusedDataKey.plaintext, 'data-key plaintext after synthetic blur');
      await expect(page.getByRole('status').filter({ hasText: 'The window lost focus. Sensitive inputs and results were cleared.' })).toBeVisible();

      // Configuration renders both the window and the exact caller entry.
      const configured = await manage('Configure key', `${api}/encryption`, async () => {
        const dialog = page.getByRole('dialog', { name: 'Configure key', exact: true });
        await dialog.getByLabel('Minimum encrypt version', { exact: true }).fill('2');
        await dialog.getByLabel('Minimum decrypt version', { exact: true }).fill('2');
        await dialog.getByLabel('Rotation period (seconds)', { exact: true }).fill('3600');
        await dialog.getByLabel('Caller entries', { exact: true }).fill(`${seed.principal} encrypt,decrypt,rewrap,datakey,datakey-plaintext`);
      });
      expect(configured.min_decrypt_version).toBe(2n);
      expect(configured.rotation_period_seconds).toBe(3600n);
      await expect(page.getByRole('region', { name: 'Selected Transit key', exact: true }).locator(`[title="${seed.principal}"]`)).toBeVisible();
      await page.getByRole('region', { name: 'Key management', exact: true }).getByRole('button', { name: 'Trim versions', exact: true }).click();
      const trimDialog = page.getByRole('dialog', { name: 'Trim versions', exact: true });
      await expect(trimDialog.getByRole('button', { name: 'Trim versions', exact: true })).toBeDisabled();
      await trimDialog.getByRole('checkbox', { name: 'I understand these versions cannot be recovered', exact: true }).check();
      const trimmed = await captureTransitResponse(page, `${api}/encryption/trim`, 'POST', zTransitTrimResult, async () => {
        await trimDialog.getByRole('button', { name: 'Trim versions', exact: true }).click();
      });
      expect(trimmed.versions_deleted).toBe(1n);
      expect(trimmed.key.versions.map((version) => version.version)).toEqual([2n]);
      await expect(trimDialog).toBeHidden();

      const assertEncryptRefused = async () => {
        await chooseOperation('encrypt');
        await page.getByLabel('Plaintext (base64)', { exact: true }).fill(message);
        const response = page.waitForResponse((candidate) =>
          candidate.request().method() === 'POST' && new URL(candidate.url()).pathname === `${api}/encryption/encrypt`,
        );
        await page.getByRole('button', { name: 'Run operation', exact: true }).click();
        expect((await response).status()).toBe(409);
        const refusal = page.getByRole('alert').filter({ hasText: 'The key state or policy refused this operation' });
        await expectStatusIsTextAndAria(page, refusal);
        await expect(page.getByRole('region', { name: 'Operation result', exact: true })).toHaveCount(0);
      };
      expect((await manage('Disable', `${api}/encryption/lifecycle`)).state).toBe('disabled');
      await expect(page.getByRole('alert').filter({ hasText: 'This key is disabled. Cryptographic operations are refused.' })).toBeVisible();
      await assertEncryptRefused();
      expect((await manage('Enable', `${api}/encryption/lifecycle`)).state).toBe('active');
      expect((await manage('Compromise', `${api}/encryption/lifecycle`)).compromised_through_version).toBe(2n);
      await expect(page.getByRole('alert').filter({ hasText: 'Versions through 2 are compromised.' })).toBeVisible();
      await assertEncryptRefused();
      expect((await manage('Rotate key', `${api}/encryption/rotate`)).latest_version).toBe(3n);
      await chooseOperation('encrypt');
      await page.getByLabel('Plaintext (base64)', { exact: true }).fill(message);
      expect((await run('encryption', 'encrypt', zTransitCiphertextResult)).key_version).toBe(3n);
      expect((await manage('Retire', `${api}/encryption/lifecycle`)).state).toBe('retired');
      expect((await manage('Schedule deletion', `${api}/encryption/lifecycle`)).state).toBe('pending-deletion');
      expect((await manage('Cancel deletion', `${api}/encryption/lifecycle`)).state).toBe('disabled');

      const signing = await createKey('signing', 'ed25519');
      const publicKey = signing.versions[0]?.public_key;
      if (publicKey == null) throw new Error('The real signing key omitted its public key');
      await page.getByText('Public key for version 1', { exact: true }).click();
      await expect(page.getByLabel('Public key version 1', { exact: true })).toHaveValue(publicKey);
      await chooseOperation('sign');
      await page.getByLabel('Message (base64)', { exact: true }).fill(message);
      const signature = await run('signing', 'sign', zTransitSignatureResult);
      await chooseOperation('verify');
      await page.getByLabel('Message (base64)', { exact: true }).fill(message);
      await page.getByLabel('Signature', { exact: true }).fill(signature.signature);
      expect((await run('signing', 'verify', zTransitVerifyResult)).valid).toBe(true);
      await expect(page.getByRole('status').filter({ hasText: 'Verification succeeded.' })).toBeVisible();
      await page.getByLabel('Message (base64)', { exact: true }).fill(Buffer.from('a different message').toString('base64'));
      await page.getByLabel('Signature', { exact: true }).fill(signature.signature);
      expect((await run('signing', 'verify', zTransitVerifyResult)).valid).toBe(false);
      await expect(page.getByRole('status').filter({ hasText: 'Verification failed.' })).toBeVisible();

      await createKey('authentication', 'hmac-sha256');
      await chooseOperation('hmac');
      await page.getByLabel('Message (base64)', { exact: true }).fill(message);
      const mac = await run('authentication', 'hmac', zTransitHmacResult);
      await chooseOperation('hmac-verify');
      await page.getByLabel('Message (base64)', { exact: true }).fill(message);
      await page.getByLabel('MAC', { exact: true }).fill(mac.mac);
      expect((await run('authentication', 'hmac-verify', zTransitVerifyResult)).valid).toBe(true);
      await expect(page.getByRole('status').filter({ hasText: 'Verification succeeded.' })).toBeVisible();
      await page.getByLabel('Message (base64)', { exact: true }).fill(Buffer.from('a different message').toString('base64'));
      await page.getByLabel('MAC', { exact: true }).fill(mac.mac);
      expect((await run('authentication', 'hmac-verify', zTransitVerifyResult)).valid).toBe(false);
      await expect(page.getByRole('status').filter({ hasText: 'Verification failed.' })).toBeVisible();
      await page.getByRole('button', { name: 'Clear result', exact: true }).click();
      await page.reload();
      await expect(page.getByRole('heading', { name: 'Key versions' })).toBeVisible();
      await expectAbsentFromPage(page, message, 'Transit operation input after reload');
      await expectAbsentFromPage(page, dataKey.plaintext, 'data-key plaintext after reload');
      await page.screenshot({ path: testInfo.outputPath('transit-keys-lifecycle.png'), fullPage: true });
    } finally {
      const deleted = await page.request.delete(`${projectApi}/environments/${environment.id}`, { headers: await writeHeaders() });
      expect(deleted.status()).toBe(204);
    }
  });

  for (const scheme of COLOR_SCHEMES) {
    for (const surface of surfacesForFlow('transit-keys')) {
      test(`meets the pinned assertion set on ${surface.label} (${scheme})`, async ({ passkeyPage: page }, testInfo) => {
        await page.emulateMedia({ colorScheme: scheme });
        try {
          await page.goto(`/orgs/${seed.org}/projects/${seed.project}/transit-keys?env=${seed.dev}`);
          const heading = page.getByRole('heading', { name: 'Transit keys', level: 1 });
          await expect(heading).toBeVisible();
          const create = page.getByRole('button', { name: 'Create key', exact: true });
          const panel = page.getByRole('region', { name: 'Transit keys list', exact: true });
          await expectPinnedAssertionSet(page, {
            flow: 'transit-keys', surface: surface.id, theme: scheme,
            text: [heading], radii: [[panel, 'container'], [create, 'control']],
            fonts: [[heading, 'ui']],
            colours: [[heading, 'color', '--tx'], [panel, 'backgroundColor', '--bg-panel'], [panel, 'borderTopColor', '--line']],
            hairlines: [panel], density: [[create, testInfo.project.name === 'mobile' ? '--touch' : '--row']],
          });
        } finally {
          await page.emulateMedia({ colorScheme: null });
        }
      });
    }
  }
});

test.describe('browser-only lifecycle', () => {
  test('takes an empty organisation to Kubernetes-ready delivery without the CLI', async ({
    passkeyPage: page,
    playwright,
  }, testInfo) => {
    test.setTimeout(420_000);
    const tag = `${testInfo.project.name}-${Date.now().toString(36)}`;
    const orgName = `Lifecycle ${tag}`;
    const peer = await playwright.request.newContext();
    try {
      // 1. ORGANISATION, from instance administration. Creation grants the
      // creator organisation admin and ends the session; sign in again.
      await page.context().clearCookies();
      await page.goto('/login');
      await establishSession(page);
      await page.goto('/instance');
      await expect(page.getByRole('heading', { name: 'Instance settings', level: 1 })).toBeVisible();
      await page.getByRole('tab', { name: 'Organisations' }).click();
      await page.getByRole('button', { name: 'Open create organisation form' }).click();
      await page.getByLabel('New organisation name').fill(orgName);
      const org = await captureCreated(page, '/api/v1/orgs', zOrg, async () => {
        await page.getByRole('button', { name: 'Create organisation', exact: true }).click();
      });
      await expect(page.getByRole('heading', { name: 'Sign in to Hikyo', level: 1 })).toBeVisible();
      await establishSession(page);

      // 2. PROJECT. The Projects page is unscoped: it creates under the rail's
      // active organisation, so choose the new one there (the desktop rail's
      // avatar, or the phone drawer's switcher) and read the choice back from
      // the breadcrumb before creating anything.
      await page.goto('/projects');
      const railChoice = page.getByRole('button', { name: `Organisation ${orgName}`, exact: true });
      const menu = page.getByRole('button', { name: 'Menu' });
      await expect
        .poll(async () => (await railChoice.isVisible()) || (await menu.isVisible()))
        .toBe(true);
      if (await railChoice.isVisible()) {
        await railChoice.click();
      } else {
        await menu.click();
        await page.getByRole('button', { name: orgName }).click();
      }
      await expect(page.getByLabel('Breadcrumb')).toContainText(orgName);
      const projectName = `payments-${tag}`;
      await page.getByLabel('Project name').fill(projectName);
      const project = await captureCreated(page, `/api/v1/orgs/${org.id}/projects`, zProject, async () => {
        await page.getByRole('button', { name: 'Create project' }).click();
      });
      await expect(page.getByRole('status').filter({ hasText: `Project ${projectName} created` })).toBeVisible();

      // 3. ENVIRONMENTS, from project settings.
      const base = `/orgs/${org.id}/projects/${project.id}`;
      const api = `/api/v1/orgs/${org.id}/projects/${project.id}`;
      await page.goto(`${base}/settings?tab=environments`);
      const environments: Record<string, string> = {};
      for (const name of ['development', 'production']) {
        await page.getByLabel('New environment name').fill(name);
        const created = await captureCreated(page, `${api}/environments`, zEnvironment, async () => {
          await page.getByRole('button', { name: 'Create', exact: true }).click();
        });
        environments[name] = created.id;
        await expect(page.getByLabel('New environment name')).toHaveValue('');
      }
      const dev = environments['development'] ?? '';
      expect(dev).not.toBe('');

      // 4. DECLARE a config key and a secret key, each with a first value in
      // development, then PUBLISH the two drafts. Development is unprotected,
      // so the publish is plain: no ceremony, no confirmation.
      await page.goto(`${base}/matrix`);
      await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();
      const declare = async (name: string, value: string, secret: boolean) => {
        await page.getByRole('button', { name: 'New key' }).click();
        const modal = page.getByRole('dialog');
        await modal.getByLabel('Group').fill('app');
        await modal.getByLabel('Key name').fill(name);
        if (secret) {
          await modal.getByRole('checkbox', { name: /secret/ }).check();
        }
        await modal.getByLabel('First value (optional)').fill(value);
        const targets = modal.getByRole('group', { name: 'Set that value in' });
        const development = targets.getByRole('checkbox', { name: 'development' });
        if (!(await development.isChecked())) {
          await development.check();
        }
        const production = targets.getByRole('checkbox', { name: 'production' });
        if (await production.isChecked()) {
          await production.uncheck();
        }
        const initialized = page.waitForResponse((response) =>
          response.request().method() === 'POST' &&
          new URL(response.url()).pathname === `${api}/environments/${dev}/values/${name}/initialize`,
        );
        const declared = await captureCreated(page, `${api}/keys`, zKey, async () => {
          await modal.getByRole('button', { name: 'Declare' }).click();
        });
        expect(declared.name).toBe(name);
        const valueResponse = await initialized;
        expect(valueResponse.status()).toBe(200);
        const draft = zInitializeValueResponse.parse(await valueResponse.json());
        expect(draft.name).toBe(name);
        expect(draft.key_id).toBe(declared.id);
        expect(draft.operation).toBe('set');
        await expect(page.locator('.notice')).toContainText(`Declared ${name} with a draft value in 1 environment`);
      };
      await declare('LOG_LEVEL', 'info', false);
      const secretValue = `hunter2-${tag}`;
      await declare('DB_PASSWORD', secretValue, true);
      await page.getByRole('button', { name: /unpublished edit/ }).click();
      const publishSheet = page.getByRole('region', { name: 'Publish drafts' });
      await expect(publishSheet).toContainText('LOG_LEVEL');
      // The secret's plaintext never reaches the sheet, the notice, or the DOM.
      await expectAbsentFromPage(page, secretValue, 'the secret value');
      // Development is unprotected: no confirmation, no ceremony; the notice
      // is the proof the publish went straight through.
      await publishSheet.getByRole('button', { name: /Publish selected/ }).click();
      await expect(page.locator('.notice')).toContainText('Published atomically: development');
      await expect(page.getByRole('dialog')).toHaveCount(0);
      await expectAbsentFromPage(page, secretValue, 'the secret value');

      // 5. HUMAN ACCESS: invite a member with a template. The display-once
      // authority is shown in the dialog and nowhere else.
      await page.goto(`/orgs/${org.id}/members`);
      await page.getByRole('button', { name: 'Invite', exact: true }).click();
      const invite = page.getByRole('dialog');
      await invite.getByLabel('Display name').fill(`lc-viewer-${tag}`);
      await invite.getByLabel('Role template').selectOption('viewer');
      await invite.getByRole('button', { name: 'Invite', exact: true }).click();
      await expect(invite.getByRole('heading', { level: 2 })).toContainText('Invitation for');
      const authority = (await invite.getByTestId('issued-authority').textContent()) ?? '';
      expect(authority.length).toBeGreaterThan(16);
      await invite.getByRole('button', { name: 'Close' }).click();
      await expect(page.getByRole('dialog')).toBeHidden();
      await expectAbsentFromPage(page, authority, 'the invitation authority');

      // 6. WORKLOAD ACCESS: service account, display-once credential, read
      // grant on development. Minting first keeps the mint on the no-plaintext
      // branch; the grant then re-scopes that one live credential, and says so.
      await page.goto(`${base}/machine-access`);
      await page.getByRole('button', { name: 'Create service account', exact: true }).first().click();
      const createDialog = page.getByRole('dialog');
      const accountName = `k8s-payments-${tag}`;
      await createDialog.getByLabel('Name').fill(accountName);
      const account = await captureCreated(page, `${api}/service-accounts`, zServiceAccount, async () => {
        await createDialog.getByRole('button', { name: 'Create service account' }).click();
      });
      await expect(createDialog).toBeHidden();
      const row = accountRow(page, accountName);
      await row.click();
      const accountPanel = page.locator('.machine__sub');
      const mint = async (): Promise<string> => {
        await accountPanel.getByRole('button', { name: `Mint credential for ${accountName}` }).click();
        const dialog = page.getByRole('dialog');
        await dialog.getByRole('button', { name: /Mint credential|Use a passkey and mint/ }).click();
        await expect(dialog.locator('.machine__token')).toHaveText(/^hik_1_wl_/);
        const token = (await dialog.locator('.machine__token').textContent())?.trim() ?? '';
        await dialog.getByRole('checkbox').check();
        await dialog.getByRole('button', { name: 'Done' }).click();
        await expect(dialog).toBeHidden();
        return token;
      };
      const firstToken = await mint();
      await accountPanel.getByRole('button', { name: `Add environment grant to ${accountName}` }).click();
      const grant = page.getByRole('dialog');
      await expect(grant).toContainText('1 live credential');
      await grant.locator('#grant-environment').selectOption(dev);
      // `read` newly decrypts nothing for a workload, so the dialog says the
      // reauthentication conjunct is vacuous and no ceremony runs.
      await expect(grant).toContainText('no reauthentication is required');
      await grant.getByRole('button', { name: 'Grant read' }).click();
      await expect(page.getByRole('status').filter({ hasText: /Grant result for development/ })).toBeVisible();

      const delivery = `${BASE_URL}${api}/environments/${dev}/delivery`;
      const fetchAs = async (token: string) =>
        peer.get(delivery, { headers: { Authorization: `Bearer ${token}` } });
      // Control: the wire is closed without a credential.
      expect((await peer.get(delivery)).status()).toBe(401);
      // Read alone delivers configuration plaintext and secret PRESENCE only.
      const presence = await fetchAs(firstToken);
      expect(presence.status()).toBe(200);
      const presenceBody = zDelivered.parse(await presence.json());
      expect(presenceBody.keys.find((key) => key.name === 'LOG_LEVEL')?.value).toBe('info');
      expect(presenceBody.keys.find((key) => key.name === 'DB_PASSWORD')?.value).toBeUndefined();

      // 7. SECRET DELIVERY needs the per-project opt-in AND a reveal grant on
      // the workload (the opt-in alone grants nothing; the dialog says so).
      // The account's side panel is modal over the page, so close it first.
      await page.keyboard.press('Escape');
      await expect(accountPanel).toBeHidden();
      await page.getByRole('button', { name: /Enable the opt-in/ }).click();
      const optIn = page.getByRole('dialog', { name: 'Enable machine secret delivery' });
      await expect(optIn).toContainText('Nothing is granted by this act alone');
      await optIn.getByRole('checkbox').check();
      await optIn.getByRole('button', { name: 'Enable the opt-in' }).click();
      await expect(page.getByText('Machine secret delivery (per-project opt-in): on')).toBeVisible();

      // The reveal grant WIDENS what the workload decrypts, so the server
      // refuses the first attempt until the session has reauthenticated over
      // development, and the dialog answers with the mint-purpose passkey
      // ceremony and retries. The wire proves it: one refused grant, one
      // reauthentication finish, one accepted grant, in that order.
      const grantPath = `${api}/environments/${dev}/grants`;
      const wire: string[] = [];
      const onResponse = (response: import('@playwright/test').Response) => {
        const pathname = new URL(response.url()).pathname;
        const method = response.request().method();
        // Refusal versus acceptance is the fact; the exact success code is
        // the contract's (a created line answers 200 or 201 by outcome).
        const status = response.status();
        const outcome = status >= 200 && status < 300 ? 'ok' : String(status);
        if (method === 'POST' && pathname === grantPath) {
          wire.push(`grant:${outcome}`);
        } else if (method === 'POST' && pathname === '/api/v1/auth/webauthn/reauth/finish') {
          wire.push(`reauth:${outcome}`);
        }
      };
      page.on('response', onResponse);
      await page.goto(`/orgs/${org.id}/members`);
      await page.getByRole('button', { name: 'Add access', exact: true }).click();
      const reveal = page.getByRole('dialog');
      await reveal.getByLabel('Principal').selectOption({ label: accountName });
      await expect(reveal.getByLabel('Principal')).toHaveValue(account.principal_id);
      await reveal.getByRole('checkbox', { name: 'reveal', exact: true }).check();
      await reveal.getByLabel('Scope').selectOption(`env:${project.id}:${dev}`);
      await reveal.getByRole('button', { name: 'Grant', exact: true }).click();
      await expect(page.locator('.notice').filter({ hasText: 'Grant results' })).toContainText('Created: reveal');
      page.off('response', onResponse);
      expect(wire).toEqual(['grant:409', 'reauth:ok', 'grant:ok']);

      // The controller's fetch now carries the secret: a Kubernetes-ready
      // projection, obtained with a credential minted in the browser.
      const full = await fetchAs(firstToken);
      expect(full.status()).toBe(200);
      const fullBody = zDelivered.parse(await full.json());
      expect(fullBody.keys.find((key) => key.name === 'DB_PASSWORD')?.value).toBe(secretValue);

      // 8. CI DELIVERY through an adapter target on development, converging
      // to Healthy against the --dev fake provider; health is read in place.
      await page.goto(`${base}/adapters`);
      await page.getByRole('button', { name: 'Add adapter' }).click();
      const adapterForm = page.getByRole('complementary', { name: 'New adapter' });
      const origin = `https://forgejo-lifecycle-${tag}.example`;
      await adapterForm.getByLabel('Origin').fill(origin);
      await adapterForm.getByLabel('Credential').fill('lifecycle-provider-token');
      await adapterForm.getByRole('combobox', { name: 'Environment', exact: true }).selectOption(dev);
      await adapterForm.getByRole('textbox', { name: 'Owner', exact: true }).fill('acme');
      await adapterForm.getByRole('textbox', { name: 'Repository', exact: true }).fill('payments');
      await adapterForm.getByRole('checkbox', { name: 'DB_PASSWORD', exact: true }).check();
      await adapterForm.getByRole('button', { name: 'Save' }).click();
      await authoriseAdapterCeremony(page);
      await expect(page.locator('.adapters__done')).toContainText('Adapter created');
      const panel = page.getByRole('region', { name: `Adapter ${origin}` });
      await panel.locator('.adapters__target').first().click();
      const detail = page.getByRole('complementary', { name: 'Target detail' });
      await expect(detail.locator('.adapters__health')).toHaveText(/Healthy|Never synced|Converging/);
      if (!/Healthy/.test((await detail.locator('.adapters__health').textContent()) ?? '')) {
        await detail.getByRole('button', { name: 'Resync' }).click();
        await authoriseAdapterCeremony(page);
      }
      await expect(detail.locator('.adapters__health')).toHaveText(/Healthy/, { timeout: 30_000 });
      await expectAbsentFromPage(page, secretValue, 'the secret value');

      // 9. AUDIT: the organisation's trail is readable and names the publish.
      await page.goto(`/orgs/${org.id}/audit`);
      await expect(page.locator('.audit__row').first()).toBeVisible();
      await page.getByRole('textbox', { name: 'Operation', exact: true }).fill('revision.published');
      await page.getByRole('button', { name: 'Apply filter' }).click();
      await expect(page.locator('.audit__row').first()).toBeVisible();
      await expectAbsentFromPage(page, secretValue, 'the secret value');

      // 10. RECOVERY, credential leak: revoke and re-mint. The old value is
      // refused at the very next fetch; the new one delivers.
      await page.goto(`${base}/machine-access`);
      await accountRow(page, accountName).click();
      await accountPanel.getByRole('button', { name: /^Revoke hik_1_wl_/ }).click();
      await expect(accountPanel.locator('.cred')).toHaveCount(0);
      expect((await fetchAs(firstToken)).status()).toBe(401);
      const secondToken = await mint();
      expect(secondToken === firstToken, 'the re-mint returned the revoked value').toBe(false);
      expect((await fetchAs(secondToken)).status()).toBe(200);

      // 11. RECOVERY, bad publish: change LOG_LEVEL, publish, then restore the
      // earlier revision from the history drawer and publish the restore.
      await page.goto(`${base}/matrix`);
      await page.getByRole('button', { name: /^LOG_LEVEL in development:/ }).click();
      const editor = page.getByRole('dialog');
      await editor.getByLabel('development value').fill('debug');
      await editor.getByRole('button', { name: 'Save 1 draft' }).click();
      await page.getByRole('button', { name: /unpublished edit/ }).click();
      await page.getByRole('region', { name: 'Publish drafts' }).getByRole('button', { name: /Publish selected/ }).click();
      await expect(page.locator('.notice')).toContainText('Published atomically: development');
      expect(zDelivered.parse(await (await fetchAs(secondToken)).json()).keys.find((key) => key.name === 'LOG_LEVEL')?.value).toBe('debug');

      await page.goto(`${base}/matrix/history?env=${dev}`);
      const drawer = page.getByRole('complementary', { name: 'Revision history' });
      await expect(drawer).toBeVisible();
      // The drawer opens while the revision list is still loading, and
      // evaluateAll does not wait: read the rows only once the list renders.
      await expect(drawer.getByRole('combobox', { name: 'Revision' })).toBeVisible();
      const revisions = await drawer.locator('[data-history-revision]').evaluateAll((nodes) =>
        nodes.map((node) => Number(node.getAttribute('data-history-revision'))),
      );
      // The earliest revision that changed LOG_LEVEL is the one that set it to
      // `info`; an environment may open with an empty revision before it.
      const restoreKey = drawer.getByRole('button', { name: /^Restore LOG_LEVEL to r\d+$/ });
      for (const revision of [...revisions].sort((a, b) => a - b)) {
        await page.locator('#history-revision').selectOption(String(revision));
        await expect(page.locator('#history-revision')).toHaveValue(String(revision));
        if ((await restoreKey.count()) > 0) {
          break;
        }
      }
      // One key from the changed-key row: a config-only restore opens no
      // secret plaintext, so it takes no ceremony and stages an ordinary draft.
      // Landing on the current revision (restore gated off) fails here, fast.
      await expect(restoreKey).toBeEnabled();
      await restoreKey.click();
      const restore = page.getByRole('dialog');
      await restore.getByRole('button', { name: /^Stage the restore from r/ }).click();
      await expect(restore.locator('.history__impact')).toContainText('debug → info');
      await restore.locator('#history-restore-back').click();
      await expect(page.getByRole('button', { name: /LOG_LEVEL in development:.*draft set/ })).toBeVisible();
      await page.getByRole('button', { name: /unpublished edit/ }).click();
      await page.getByRole('region', { name: 'Publish drafts' }).getByRole('button', { name: /Publish selected/ }).click();
      await expect(page.locator('.notice')).toContainText('Published atomically: development');
      expect(zDelivered.parse(await (await fetchAs(secondToken)).json()).keys.find((key) => key.name === 'LOG_LEVEL')?.value).toBe('info');
      await expectAbsentFromPage(page, secretValue, 'the secret value');
    } finally {
      await peer.dispose();
    }
  });
});

// File targets use the existing project adapters surface and workload identity
// flows. API writes below represent a second administrator and the reporting
// client; all administration under test is driven through the real browser.
test.describe('file targets', () => {
  test.use({ sharedSession: true });
  test('file target browser lifecycle preserves reports, generation conflicts and credential binding', async ({ passkeyPage: page, playwright }, testInfo) => {
    const api = `/api/v1/orgs/${seed.org}/projects/${seed.project}`;
    const base = `/orgs/${seed.org}/projects/${seed.project}`;
    const name = `file-web-${testInfo.project.name}`;
    const reporter = await playwright.request.newContext();
    // The companion can rotate with the browser session. Read it for every
    // direct cookie-authenticated write rather than retaining an old token.
    const writeHeaders = async () => {
      const csrf = (await page.context().cookies(BASE_URL)).find((cookie) => cookie.name === '__Host-hikyo-csrf');
      if (csrf === undefined || csrf.value === '') throw new Error('Missing browser CSRF companion');
      return { Origin: BASE_URL, 'X-Hikyo-CSRF': csrf.value };
    };
    await page.goto(`${base}/machine-access`);
    await page.getByRole('button', { name: 'Create service account', exact: true }).first().click();
    const createAccount = page.getByRole('dialog');
    await createAccount.getByLabel('Name').fill(name);
    const account = await captureCreated(page, `${api}/service-accounts`, zServiceAccount, async () => {
      await createAccount.getByRole('button', { name: 'Create service account' }).click();
    });
    try {
      await expect(createAccount).toBeHidden();
      await accountRow(page, name).click();
      const accountPanel = page.locator('.machine__sub');
      await accountPanel.getByRole('button', { name: `Mint credential for ${name}` }).click();
      const mint = page.getByRole('dialog');
      await mint.getByRole('button', { name: /Mint credential|Use a passkey and mint/ }).click();
      await expect(mint.locator('.machine__token')).toHaveText(/^hik_1_wl_/);
      const token = (await mint.locator('.machine__token').textContent())?.trim() ?? '';
      await mint.getByRole('checkbox').check();
      await mint.getByRole('button', { name: 'Done' }).click();
      await expect(mint).toBeHidden();

      await page.goto(`${base}/adapters`);
      const section = page.getByRole('region', { name: 'File targets', exact: true });
      await section.getByRole('button', { name: 'Add file target' }).click();
      const create = page.getByRole('complementary', { name: 'Add file target' });
      await create.getByLabel('Target name').fill(name);
      await create.getByLabel('Environment', { exact: true }).selectOption({ label: 'development' });
      await create.getByLabel('Workload service account').selectOption(account.id);
      await create.getByRole('checkbox', { name: 'LOG_LEVEL', exact: true }).check();
      await create.getByRole('textbox', { name: 'Explicit names' }).fill('DB_PASSWORD');
      const target = await captureCreated(page, `${api}/file-targets`, zFileTarget, async () => {
        await create.getByRole('button', { name: 'Create file target' }).click();
      });
      const detail = page.getByRole('complementary', { name });
      await expect(detail).toContainText('No client report. Host health is unknown.');
      await expect(detail.getByRole('list', { name: 'Selected keys' })).toContainText('DB_PASSWORD');
      await expect(detail.locator('.badge--ok')).toHaveCount(0);

      const grant = await page.request.post(`${api}/environments/${target.environment_id}/grants`, {
        headers: await writeHeaders(), data: { principal: account.principal_id, capability: 'report-delivery-status' },
      });
      expect(grant.status()).toBe(200);
      const report = async (state: 'current' | 'failed', reportedAt: number) => {
        const response = await reporter.post(`${BASE_URL}${api}/environments/${target.environment_id}/file-targets/${target.id}/report`, {
          headers: { Authorization: `Bearer ${token}` },
          data: { state, revision: 1, generation: Number(target.generation), reported_at: new Date(reportedAt).toISOString() },
        });
        expect(response.status()).toBe(204);
      };
      await report('current', Date.now() - 3 * 86_400_000);
      await detail.getByRole('button', { name: 'Refresh report' }).click();
      await expect(detail).toContainText('Client reported current');
      await expect(detail).toContainText('3d ago');
      await expect(detail).toContainText('Current host health is not verified');
      await page.screenshot({ path: testInfo.outputPath('file-targets-historical-report.png'), fullPage: true });
      await expect(detail.locator('.badge--ok')).toHaveCount(0);

      await detail.getByRole('button', { name: 'Edit key selection' }).click();
      await detail.getByRole('checkbox', { name: 'DB_PASSWORD', exact: true }).uncheck();
      const otherEdit = await page.request.patch(`${api}/file-targets/${target.id}`, {
        headers: await writeHeaders(), data: { expected_generation: Number(target.generation), key_selection: { names: ['LOG_LEVEL'] } },
      });
      expect(otherEdit.status()).toBe(200);
      await detail.getByRole('button', { name: 'Save selection' }).click();
      await expect(detail).toContainText('Your selection has not been saved');
      await expect(detail.getByRole('button', { name: 'Save selection' })).toBeDisabled();
      await detail.getByRole('button', { name: 'Cancel', exact: true }).click();
      // The refused save already refetched the target: the old report survived
      // the other edit, and its generation notice is on screen before this
      // refresh. Only a new report proves the refresh finished; until then Edit
      // turns disabled and swallows the click.
      await expect(detail.getByRole('button', { name: 'Refresh report' })).toBeEnabled();
      await expect(detail).toContainText('Client reported current');
      await expect(detail).toContainText('different target generation');
      await report('failed', Date.now());
      await detail.getByRole('button', { name: 'Refresh report' }).click();
      await expect(detail).toContainText('Client reported failed');
      await expect(detail).toContainText('different target generation');
      await detail.getByRole('button', { name: 'Edit key selection' }).click();
      await detail.getByRole('textbox', { name: 'Include patterns' }).fill('DB_*');
      await detail.getByRole('combobox', { name: 'Classification' }).selectOption('secret');
      await detail.getByRole('button', { name: 'Save selection' }).click();
      await expect(detail).toContainText('Key selection saved');
      await expect(detail.getByRole('list', { name: 'Selected keys' })).toContainText('DB_PASSWORD');

      await detail.getByRole('button', { name: 'Delete file target' }).click();
      const deletion = page.getByRole('dialog', { name: `Delete file target ${name}` });
      await deletion.getByRole('button', { name: 'Confirm delete' }).click();
      await expect(deletion.getByRole('alert')).toContainText('still holds live credentials');
      await deletion.getByRole('button', { name: 'Cancel' }).click();
      await detail.getByRole('link', { name: 'Manage workload accounts and credentials' }).click();
      await accountRow(page, name).click();
      await page.locator('.machine__sub').getByRole('button', { name: /^Revoke hik_1_wl_/ }).click();
      await expect(page.locator('.machine__sub .cred')).toHaveCount(0);
      await page.goto(`${base}/adapters?file-target=${target.id}`);
      await detail.getByRole('button', { name: 'Delete file target' }).click();
      await page.getByRole('dialog').getByRole('button', { name: 'Confirm delete' }).click();
      await expect(section).toContainText('File target deleted. Local files were not changed.');
      await expect(section.getByRole('article', { name: `File target ${name}` })).toHaveCount(0);
      await expect(page.locator('body')).not.toContainText(token);
      await page.screenshot({ path: testInfo.outputPath('file-targets-lifecycle.png'), fullPage: true });
    } finally {
      await reporter.dispose();
      const cleanup = await page.request.delete(`${api}/service-accounts/${account.id}`, { headers: await writeHeaders() });
      expect(cleanup.status()).toBe(204);
    }
  });
});

// AWS product forms use this already-scheduled spec; provider proof is separate.
registerAwsAdapterFlows();
