import { readFileSync } from 'node:fs';

import { expect, type Browser, type BrowserContext, type Page } from '@playwright/test';
import {
  zAuthMethods,
  zInvitationResult,
  zRegistrationPolicy,
  zScimBinding,
  zScimBindingList,
  zServiceAccountList,
} from '@hikyo/zod';
import { z } from 'zod';

import { test } from '../fixtures/passkey.ts';
import { expectPinnedAssertionSet, expectStatusIsTextAndAria, expectTouchTargets } from '../fixtures/assertions.ts';
import { browserApi, fixtureApiCall } from '../fixtures/api.ts';
import {
  ADMIN,
  BASE_URL,
  OIDC_PROVIDER,
  WEBUI_OIDC,
  nextTotpCode,
  passEnrolmentGate,
  readSeed,
  STORAGE_STATE,
} from '../fixtures/instance.ts';
import { totpCode } from '../fixtures/seed.ts';
import { surfacesForFlow } from '../registry.ts';
import { enrolledAccount, signInAs, withSharedAdmin, type EnrolledAccount } from '../fixtures/accounts.ts';

/** One TOTP time step: a code for `now + step` is the next step's, inside the skew window. */
const TOTP_PERIOD_MS = 30_000;

/**
 * Flow: members & grants (registry surface `members`), mvp-boundary S3's
 * "members (grant modal incl. blast warning + staging default)", against the
 * locked prototype #29 iteration 18.
 *
 * What it proves, in the permission ADR's own terms:
 *
 *  - the membership listing is one line PER CAPABILITY, each carrying its
 *    origin chips, grouped by principal and scope;
 *  - "who can…?" answers by inspection and counts a grant ABOVE the scope
 *    asked about, because grants inherit downward;
 *  - the grant modal's scope select runs narrow to wide, preselects an
 *    environment confirmed unprotected, and puts the protected one last and
 *    never selected;
 *  - an organisation-scoped grant shows its blast radius ENUMERATED, every
 *    project and environment, plus the future ones, and "back, change scope"
 *    keeps the composition, so the warning can be answered rather than only
 *    dismissed;
 *  - each checked capability lands as its own line, and revoking one is
 *    one click with feedback that stays on the page;
 *  - the org rail drives the breadcrumb and the org-scoped surfaces.
 *
 * The session is the shared administrator's: `manage-members` is MFA-mandatory
 * and the shared session is stepped up, and its `manage-members` is held at
 * INSTANCE scope, which reaches this organisation by ordinary downward
 * inheritance.
 */

const seed = readSeed();
/** The seed's safest scope: its one confirmed-unprotected environment named staging. */
const DEFAULT_SCOPE = `env:${seed.history.project}:${seed.history.staging}`;
const PATH = `/orgs/${seed.org}/members`;
const PROJECT_PATH = `${PATH}?project=${seed.project}`;

/**
 * automationPrincipal is the grant target: the seeded `automation` service
 * account.
 *
 * Not the administrator: granting to yourself advances your OWN session
 * generation and kills the session the flow is running in. Not the workload
 * either: its normative allowlist admits `read` alone, so a two-capability
 * composition would be refused for a reason this flow is not about. The
 * automation class may hold read, edit, publish and definitions-edit at
 * project scope or below, which is exactly the composition the modal is for.
 */
async function automationPrincipal(page: Page): Promise<string> {
  const accounts = await browserApi(
    page,
    'GET',
    `/api/v1/orgs/${seed.org}/projects/${seed.project}/service-accounts`,
    zServiceAccountList,
  );
  const account = accounts.items.find((item) => item.name === seed.machine.automation);
  if (account === undefined) {
    throw new Error(`the fixture's ${seed.machine.automation} service account is missing`);
  }
  return account.principal_id;
}

/** revokeAll takes back everything this flow granted, whatever happened. */
async function revokeAll(page: Page, principal: string, capabilities: readonly string[]) {
  for (const capability of capabilities) {
    const query = `principal=${encodeURIComponent(principal)}&capability=${capability}`;
    try {
      await browserApi(
        page,
        'DELETE',
        `/api/v1/orgs/${seed.org}/projects/${seed.project}/environments/${seed.dev}/grants?${query}`,
        z.null(),
      );
    } catch (error) {
      if (error instanceof Error && error.message.includes('answered 404:')) {
        continue;
      }
      throw error;
    }
  }
}

async function freshPage(browser: Browser): Promise<{ context: BrowserContext; page: Page }> {
  const context = await browser.newContext({ storageState: STORAGE_STATE });
  return { context, page: await context.newPage() };
}

test.describe('members and grants', () => {
  test.use({ storageState: STORAGE_STATE, sharedSession: true });

  test.beforeEach(async ({ page }) => {
    await page.goto(PATH);
    await expect(page.getByRole('heading', { name: 'Members', level: 1 })).toBeVisible();
  });

  test('lists one line per capability with its origin chips', async ({ page }) => {
    // The membership table, not the Who can...? answer tables beside it.
    const table = page.locator('#members-list');
    await expect(table.getByRole('table')).toHaveCount(0);
    await table.getByRole('button', { name: 'Permission origins', exact: true }).first().click();
    // The fixture's workload holds `read` on development, granted through the
    // API, so its origin is `manual`, not the break-glass kind the seeding
    // CLI writes at instance scope.
    await expect(table).toContainText('read');
    await expect(table).toContainText('payments');
    await expect(table).toContainText('development');
    await expect(table.getByText(/^manual:/).first()).toBeVisible();
    // Instance-scope grants reach this org by inheritance and are absent by
    // design; the surface says so rather than leaving a hole.
    await expect(page.getByText('Instance-scope grants reach this organisation')).toBeVisible();
  });

  test('keeps project chrome and narrows the members projection from a project link', async ({
    page,
    isMobile,
  }) => {
    await page.goto(`/orgs/${seed.org}/projects/${seed.project}/matrix`);
    const menu = page.getByRole('button', { name: 'Menu' });
    // Use the configured device: isVisible() can run before the SPA mounts.
    if (isMobile) await menu.click();
    const projectNav = page.getByRole('navigation', { name: 'Project' });
    await projectNav.getByRole('link', { name: 'Members' }).click();

    await expect(page).toHaveURL(PROJECT_PATH);
    if (isMobile) await menu.click();
    await expect(page.getByRole('heading', { name: /^Project\s*·?\s*payments$/ })).toBeVisible();
    await expect(
      page.getByRole('heading', { name: /^Members\s*·?\s*payments$/, level: 1 }),
    ).toBeVisible();
    await expect(projectNav.getByRole('link', { name: 'Members' })).toHaveAttribute(
      'aria-current',
      'page',
    );
    if (isMobile) await page.keyboard.press('Escape');

    const scope = page.getByLabel('On scope', { exact: true });
    await expect(scope.locator(`option[value="project:${seed.project}"]`)).toHaveCount(1);
    await expect(scope.locator(`option[value="project:${seed.history.project}"]`)).toHaveCount(0);
    await expect(scope.locator(`option[value="org:${seed.org}"]`)).toHaveCount(0);
    await expect(page.getByLabel('Capability').locator('option')).toHaveText([
      'reveal',
      'read',
      'publish',
      'edit',
      'manage-members',
      'audit-read',
    ]);

    await page.getByRole('button', { name: 'Add access' }).click();
    const dialog = page.getByRole('dialog');
    await expect(dialog.getByText('Apply a role template', { exact: true })).toHaveCount(0);
    await expect(dialog.getByLabel('Scope').locator(`option[value="org:${seed.org}"]`)).toHaveCount(1);
    await dialog.getByRole('button', { name: 'Cancel' }).click();
  });

  test('answers "who can…?" by inspection, counting the grants above the scope', async ({
    page,
  }) => {
    await page.getByRole('tab', { name: 'Who can…?' }).click();
    await page.getByLabel('Capability').selectOption('read');
    // By VALUE: the seed holds two projects with a `development` environment
    // (#59's history project), so a label is ambiguous.
    await page.getByLabel('On', { exact: true }).selectOption(`env:${seed.project}:${seed.dev}`);
    const answer = page.locator('.inspect__answer');
    await expect(answer).toContainText('→');

    // The creator's org-admin template is org-scoped, so it covers production
    // even though production holds no narrower `read` line of its own.
    await page.getByLabel('On', { exact: true }).selectOption(`env:${seed.project}:${seed.prod}`);
    await expect(answer).toContainText(`${ADMIN.displayName} (via`);
    await expect(answer).toContainText('· every project)');
    await expect(answer).not.toContainText(seed.principal);
  });

  test('does not answer Nobody before the grant listing succeeds', async ({ page }) => {
    // Selected before the reload below, so the reload lands back on the Who
    // can…? tab where the loading status is checked.
    await page.getByRole('tab', { name: 'Who can…?' }).click();
    let release: (() => void) | undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    await page.route(
      (url) => url.pathname === `/api/v1/orgs/${seed.org}/grants`,
      async (route) => {
        await gate;
        await route.continue();
      },
    );
    await page.reload({ waitUntil: 'domcontentloaded' });
    await expect(page.getByRole('status').filter({ hasText: 'Loading grants before answering' })).toBeVisible();
    await expect(page.locator('#members-inspect')).not.toContainText('Nobody');
    if (release === undefined) {
      throw new Error('the grant-list gate was not installed');
    }
    release();
    await expect(page.getByRole('status').filter({ hasText: 'Loading grants before answering' })).toHaveCount(0);
  });

  test('opens the grant modal with the safest scope preselected', async ({ page }) => {
    await page.getByRole('button', { name: 'Add access' }).click();
    const dialog = page.getByRole('dialog');
    await expect(dialog.getByRole('heading', { name: 'Add scope-wide access' })).toBeVisible();

    const scope = dialog.getByLabel('Scope');
    // The safest default: the seed's one confirmed-unprotected environment
    // NAMED staging (the history project's), preferred over `payments`'
    // development even though that project sorts first.
    await expect(scope).toHaveValue(DEFAULT_SCOPE);

    const values = await scope.locator('option').evaluateAll((options) =>
      options.map((option) => (option instanceof HTMLOptionElement ? option.value : '')),
    );
    const dev = values.indexOf(`env:${seed.project}:${seed.dev}`);
    const prod = values.indexOf(`env:${seed.project}:${seed.prod}`);
    const project = values.indexOf(`project:${seed.project}`);
    const org = values.indexOf(`org:${seed.org}`);
    expect(dev, 'development is offered').toBeGreaterThan(0);
    // Narrow to wide, with the protected environment last inside its project.
    expect(prod).toBeGreaterThan(dev);
    expect(project).toBeGreaterThan(prod);
    expect(org).toBeGreaterThan(project);

    // The capability explanations are the permission ADR's own wording, one
    // (?) toggle each, closed until asked for.
    const explain = dialog.locator('summary[aria-label="Explain reveal"]');
    await expect(explain.locator('..')).not.toHaveAttribute('open', '');
    await explain.click();
    await expect(explain.locator('..')).toHaveAttribute('open', '');
    await expect(dialog.getByText('current secret plaintext, by any route')).toBeVisible();
  });

  test('prefers a confirmed-unprotected staging environment by name', async ({ page }) => {
    // `payments` (development · production) sorts before the history project
    // (development · staging); position order alone would pick
    // payments/development. The rule prefers the confirmed-unprotected
    // environment named staging, wherever it sits.
    await page.getByRole('button', { name: 'Add access' }).click();
    const dialog = page.getByRole('dialog');
    await expect(dialog.getByLabel('Scope')).toHaveValue(DEFAULT_SCOPE);
    await expect(dialog.getByLabel('Scope').locator('option:checked')).toHaveText('staging');
    await dialog.getByRole('button', { name: 'Cancel' }).click();
  });

  test('selects a disclosed member by name and resets a cancelled composition', async ({ page }) => {
    const principal = seed.principal;
    const newGrant = page.getByRole('button', { name: 'Add access' });
    await newGrant.click();
    let dialog = page.getByRole('dialog');
    await dialog.getByLabel('Principal').selectOption({ label: ADMIN.displayName });
    await expect(dialog.getByLabel('Principal')).toHaveValue(principal);
    await dialog.getByRole('checkbox', { name: 'read', exact: true }).check();
    await dialog.getByLabel('Scope').selectOption(`env:${seed.project}:${seed.prod}`);
    await dialog.getByRole('button', { name: 'Cancel' }).click();

    await newGrant.click();
    dialog = page.getByRole('dialog');
    await expect(dialog.getByLabel('Principal')).toHaveValue('');
    await expect(dialog.getByRole('checkbox', { name: 'read', exact: true })).not.toBeChecked();
    await expect(dialog.getByLabel('Scope')).toHaveValue(DEFAULT_SCOPE);
    await dialog.getByRole('button', { name: 'Cancel' }).click();
  });

  test('waits for the complete topology before enabling a new grant', async ({ page }) => {
    let release: (() => void) | undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    await page.route(
      (url) => url.pathname === `/api/v1/orgs/${seed.org}/projects`,
      async (route) => {
        await gate;
        await route.continue();
      },
    );
    await page.reload({ waitUntil: 'domcontentloaded' });
    const newGrant = page.getByRole('button', { name: 'Add access' });
    await expect(newGrant).toBeDisabled();
    await expect(page.getByText(/Loading the complete organisation topology/)).toBeVisible();
    if (release === undefined) {
      throw new Error('the project-list gate was not installed');
    }
    release();
    await expect(newGrant).toBeEnabled();
    await newGrant.click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('button', { name: 'Cancel' }).click();
  });

  test('warns on an org-scoped grant and keeps the composition on the way back', async ({
    page,
  }) => {
    const principal = await automationPrincipal(page);
    await page.getByRole('button', { name: 'Add access' }).click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('button', { name: 'Enter an ID for another principal' }).click();
    await dialog.getByLabel('Principal').fill(principal);
    await dialog.getByRole('checkbox', { name: 'read', exact: true }).check();
    await dialog.getByRole('checkbox', { name: 'edit', exact: true }).check();
    await dialog.getByLabel('Scope').selectOption({ label: `${seed.orgName} (every project and environment)` });
    await dialog.getByRole('button', { name: 'Grant', exact: true }).click();

    const blast = page.getByRole('dialog');
    await expect(
      blast.getByRole('heading', { name: /blast radius/i }),
    ).toBeVisible();
    // The capabilities being handed over, named.
    await expect(blast).toContainText('read, edit');
    // Every project and every environment, enumerated rather than summarised
    // including the protected one, and including the ones that do not exist.
    const list = blast.getByRole('list', { name: /organisation-scoped grant reaches/i });
    await expect(list).toContainText('payments');
    await expect(list).toContainText('development');
    await expect(list).toContainText('production (protected)');
    await expect(list).toContainText('any project created later');

    await blast.getByRole('button', { name: 'Back, change scope' }).click();
    // Composition preserved: a warning that threw the work away would train
    // people to click through it.
    const again = page.getByRole('dialog');
    await expect(again.getByLabel('Principal')).toHaveValue(principal);
    await expect(again.getByRole('checkbox', { name: 'read', exact: true })).toBeChecked();
    await expect(again.getByRole('checkbox', { name: 'edit', exact: true })).toBeChecked();
    await again.getByRole('button', { name: 'Cancel' }).click();
    await expect(page.getByRole('dialog')).toBeHidden();
  });

  test('marks unreadable environment protection and never preselects it', async ({ page }) => {
    // Every environment's protection becomes unreadable, so nothing is
    // CONFIRMED unprotected and nothing may be preselected, the history
    // project's staging included.
    const settingsPath = /\/api\/v1\/orgs\/[^/]+\/projects\/[^/]+\/environments\/[^/]+\/settings$/;
    await page.route(
      (url) => settingsPath.test(url.pathname) && url.search === '',
      (route) => route.fulfill({
        status: 404,
        contentType: 'application/json',
        body: JSON.stringify({ error: { code: 'not_found', message: 'not found' } }),
      }),
    );
    await page.reload();
    await page.getByRole('button', { name: 'Add access' }).click();
    const scope = page.getByRole('dialog').getByLabel('Scope');
    await expect(
      scope.locator(`option[value="env:${seed.project}:${seed.dev}"]`),
    ).toHaveText('development (protection unreadable)');
    await expect(scope).toHaveValue('');
    await page.getByRole('dialog').getByRole('button', { name: 'Cancel' }).click();
  });

  test('reports a real later-capability refusal while keeping the earlier grant live', async ({ passkeyPage: page }) => {
    const principal = await automationPrincipal(page);
    const attempted: string[] = [];
    const grantPath = `/api/v1/orgs/${seed.org}/projects/${seed.project}/environments/${seed.dev}/grants`;
    page.on('request', (request) => {
      if (request.method() === 'POST' && new URL(request.url()).pathname === grantPath) {
        attempted.push(z.object({ capability: z.string() }).parse(request.postDataJSON()).capability);
      }
    });
    try {
      await page.getByRole('button', { name: 'Add access' }).click();
      const dialog = page.getByRole('dialog');
      await dialog.getByRole('button', { name: 'Enter an ID for another principal' }).click();
      await dialog.getByLabel('Principal').fill(principal);
      await dialog.getByRole('checkbox', { name: 'read', exact: true }).check();
      // `pin` is an environment atom, but the automation principal's normative
      // allowlist refuses it. `read` before it is a real successful first write.
      await dialog.getByRole('checkbox', { name: 'edit', exact: true }).check();
      await dialog.getByRole('checkbox', { name: 'pin', exact: true }).check();
      await dialog.getByLabel('Scope').selectOption(`env:${seed.project}:${seed.dev}`);
      await dialog.getByRole('button', { name: 'Grant', exact: true }).click();

      const partial = page.getByRole('alert').filter({ hasText: 'Completed 2 of 3' });
      await expect(partial).toContainText('2 of 3');
      await expect(partial).toContainText('pin was refused');
      await expect(partial).toContainText('live and listed below');
      const row = page.locator('.access-person').filter({ has: page.locator(`.member-name[title="${principal}"]`) });
      await expect(row.locator('.member-name')).toHaveText(seed.machine.automation);
      await expect(row).toContainText('read');
      await expect(row).toContainText('edit');
      // The first `read` is refused until the passkey confirms it (#1630).
      expect(attempted).toEqual(['read', 'read', 'edit', 'pin']);
    } finally {
      await revokeAll(page, principal, ['read', 'edit', 'pin']);
    }
  });

  test('grants each capability as its own line and revokes one back', async ({ passkeyPage: page }) => {
    const principal = await automationPrincipal(page);
    try {
      await page.getByRole('button', { name: 'Add access' }).click();
      const dialog = page.getByRole('dialog');
      await dialog.getByRole('button', { name: 'Enter an ID for another principal' }).click();
      await dialog.getByLabel('Principal').fill(principal);
      await dialog.getByRole('checkbox', { name: 'read', exact: true }).check();
      await dialog.getByRole('checkbox', { name: 'edit', exact: true }).check();
      await dialog.getByLabel('Scope').selectOption(`env:${seed.project}:${seed.dev}`);
      await dialog.getByRole('button', { name: 'Grant', exact: true }).click();

      const feedback = page.locator('.notice').filter({ hasText: 'Grant results' });
      await expectStatusIsTextAndAria(page, feedback);
      await expect(feedback).toContainText('Created: read, edit');
      await expect(feedback).toContainText('Origin added: none');
      await expect(feedback).toContainText('Unchanged: none');
      await expect(feedback).toContainText('independently revocable');

      // Two independent rows, not a bundle.
      const row = page.locator('.access-person').filter({ has: page.locator(`.member-name[title="${principal}"]`) });
      await expect(row.locator('.member-name')).toHaveText(seed.machine.automation);
      await expect(row).toContainText('read');
      await expect(row).toContainText('edit');

      await row.getByRole('button', { name: 'Edit access on payments · development', exact: true }).click();
      await page.getByRole('dialog')
        .getByRole('button', { name: `Revoke edit on payments · development for ${seed.machine.automation}` })
        .click();
      const revoked = page.locator('.notice').filter({ hasText: 'Revoked edit' });
      await expectStatusIsTextAndAria(page, revoked);
      await expect(page.locator('.access-person').filter({ has: page.locator(`.member-name[title="${principal}"]`) })).not.toContainText('edit');
      await expect(page.locator('.access-person').filter({ has: page.locator(`.member-name[title="${principal}"]`) })).toContainText('read');
    } finally {
      await revokeAll(page, principal, ['read', 'edit']);
    }
  });

  // Member access rules (member-access-rules ADR): a person gets a rule from
  // the Rules panel, Who can reach one key? answers through it, and removing
  // it takes the answer away again. The person is invited with the viewer
  // template so they appear on the page (people with neither a grant nor a
  // rule are not listed); a rule for anyone else would end a shared session.
  test('adds and atomically edits a single-key rule, then removes it', async ({ page }) => {
    const key = seed.secrets[0];
    const sibling = seed.secrets[1];
    if (key === undefined || sibling === undefined) throw new Error('per-key rules need two seeded secret keys');
    const username = `rule-${Date.now().toString(36)}`;
    await browserApi(page, 'POST', `/api/v1/orgs/${seed.org}/invitations`, zInvitationResult, {
      display_name: username,
      template: 'viewer',
    });
    await page.reload();
    const rules = page.locator('#members-rules');
    await rules.getByRole('button', { name: `Add rule for ${username}` }).click();
    const dialog = page.getByRole('dialog', { name: `New rule · ${username}` });
    await dialog.getByRole('button', { name: /^payments/ }).first().click();
    const envs = dialog.getByRole('group', { name: 'Environments' });
    await envs.getByRole('radio', { name: 'Only…' }).check();
    await envs.getByRole('button', { name: /^development/ }).click();
    const keys = dialog.getByRole('group', { name: 'Keys' });
    await keys.getByRole('radio', { name: 'Only…' }).check();
    await keys.getByRole('button', { name: /^Pick single keys/ }).click();
    await keys.getByRole('button', { name: new RegExp(key) }).click();
    await dialog.getByRole('button', { name: 'Publisher' }).click();
    await dialog.getByRole('button', { name: 'Save' }).click();
    await expect(page.locator('.notice').filter({ hasText: `Added a rule for ${username}` })).toBeVisible();
    await expect(rules.getByRole('button', { name: `Edit rule 1 of ${username}` })).toBeVisible();

    await page.getByRole('button', { name: 'Who can reach one key?' }).click();
    const ask = page.locator('#members-whocan');
    await ask.getByLabel('Permission').selectOption('publish');
    await ask.getByLabel('Project').selectOption(seed.project);
    await ask.getByLabel('Environment').selectOption(seed.dev);
    await ask.getByLabel('Key', { exact: true }).selectOption({ label: `${key} (secret)` });
    await expect(ask.getByRole('rowheader', { name: username })).toBeVisible();
    await ask.getByLabel('Key', { exact: true }).selectOption({ label: `${sibling} (secret)` });
    await expect(ask.getByRole('rowheader', { name: username })).toHaveCount(0);
    await ask.getByLabel('Key', { exact: true }).selectOption({ label: `${key} (secret)` });
    await ask.getByLabel('Environment').selectOption(seed.prod);
    await expect(ask.getByRole('rowheader', { name: username })).toHaveCount(0);
    // The answer is a side panel over the page; close it to reach the rules.
    await page.keyboard.press('Escape');

    // The tab counts the rule too (#1474): key-limited, listed as restricted.
    await page.getByRole('tab', { name: 'Who can…?' }).click();
    await page.getByLabel('Capability').selectOption('publish');
    await page.getByLabel('On', { exact: true }).selectOption(`env:${seed.project}:${seed.dev}`);
    await expect(page.locator('#members-inspect').getByText(/^Limited by a folder or key restriction/)).toContainText(username);
    await page.getByRole('tab', { name: 'Members' }).click();

    await rules.getByRole('button', { name: `Edit rule 1 of ${username}` }).click();
    const edit = page.getByRole('dialog', { name: `Edit rule · ${username}` });
    const editKeys = edit.getByRole('group', { name: 'Keys' });
    await editKeys.getByRole('button', { name: /^Pick single keys/ }).click();
    await editKeys.getByRole('button', { name: new RegExp(key) }).click();
    await editKeys.getByRole('button', { name: new RegExp(sibling) }).click();
    await edit.getByRole('button', { name: 'Save' }).click();
    await expect(page.locator('.notice').filter({ hasText: `Saved the rule of ${username}` })).toBeVisible();
    // Reopened, the panel keeps the question and answers it over the saved rule.
    await page.getByRole('button', { name: 'Who can reach one key?' }).click();
    await expect(ask.getByLabel('Permission')).toHaveValue('publish');
    await expect(ask.getByLabel('Environment')).toHaveValue(seed.prod);
    await ask.getByLabel('Environment').selectOption(seed.dev);
    await expect(ask.getByRole('rowheader', { name: username })).toHaveCount(0);
    await ask.getByLabel('Key', { exact: true }).selectOption({ label: `${sibling} (secret)` });
    await expect(ask.getByRole('rowheader', { name: username })).toBeVisible();
    await page.keyboard.press('Escape');
    await rules.getByRole('button', { name: `Edit rule 1 of ${username}` }).click();
    await page.getByRole('dialog', { name: `Edit rule · ${username}` }).getByRole('button', { name: 'Remove rule' }).click();
    await expect(page.locator('.notice').filter({ hasText: `Removed the rule from ${username}` })).toBeVisible();
    await expect(rules.getByRole('button', { name: `Edit rule 1 of ${username}` })).toHaveCount(0);
  });

  // Member invitation (#568): the human-auth ADR's account-creation path,
  // end to end, invite with a template, claim the display-once authority on
  // the public establish page, sign in as the invitee, then reset the
  // invitee's credential from the row action and claim that one too.
  test('invites a member who establishes a credential and signs in, resets it, then removes the member', async ({
    browser,
    page,
  }, testInfo) => {
    testInfo.setTimeout(90_000);
    const username = `invitee-${testInfo.project.name}-${Date.now()}`;
    const firstPassword = 'a first password long enough';
    const secondPassword = 'a second password long enough';

    await page.getByRole('button', { name: 'Invite', exact: true }).click();
    const dialog = page.getByRole('dialog');
    await expect(dialog.getByRole('heading', { level: 2 })).toContainText('Invite a member to');
    await dialog.getByLabel('Display name').fill(username);
    await dialog.getByLabel('Role template').selectOption('viewer');
    await dialog.getByRole('button', { name: 'Invite', exact: true }).click();

    // Display-once: the authority and the principal id are in the dialog and
    // nowhere else.
    await expect(dialog.getByRole('heading', { level: 2 })).toContainText(`Invitation for ${username}`);
    const authority = (await dialog.getByTestId('issued-authority').textContent()) ?? '';
    const principal = (await dialog.getByTestId('issued-principal').textContent()) ?? '';
    expect(authority.length).toBeGreaterThan(16);
    expect(principal).toMatch(/^(prn|usr)_/);
    // The server generates the handle the invitee signs in with.
    const handle = (await dialog.getByTestId('issued-username').textContent()) ?? '';
    expect(handle).toMatch(/^local-/);
    await expect(dialog).toContainText(`--as ${handle}`);
    await expect(dialog.getByRole('link', { name: 'Open the establish page' })).toHaveAttribute(
      'href',
      '/establish',
    );
    await dialog.getByRole('button', { name: 'Close' }).click();
    await expect(page.getByRole('dialog')).toBeHidden();
    const invited = page.locator('.notice').filter({ hasText: `Invited ${username}` });
    await expectStatusIsTextAndAria(page, invited);
    // The refetched listing carries the invitee's ONE viewer line, granted by
    // the inviter, at organisation scope.
    const row = page.locator('.access-person').filter({ has: page.locator(`.member-name[title="${principal}"]`) });
    await expect(row.locator('.member-name')).toHaveText(username);
    await expect(row).toContainText('read');
    await expect(row).toContainText(`manual: ${ADMIN.displayName} (${seed.principal})`);

    const fresh = await browser.newContext({ storageState: { cookies: [], origins: [] } });
    try {
      const invitee = await fresh.newPage();
      const establish = async (value: string, password: string) => {
        await invitee.goto('/establish');
        await invitee.getByLabel('Setup authority').fill(value);
        await invitee.getByLabel('New password').fill(password);
        await invitee.getByLabel('Repeat the password').fill(password);
        await invitee.getByRole('button', { name: 'Establish password' }).click();
      };
      const signIn = async (password: string) => {
        await invitee.getByRole('link', { name: 'Sign in' }).click();
        await expect(invitee).toHaveURL(/\/login$/);
        await invitee.getByRole('button', { name: /^Password\b/ }).click();
        await invitee.getByLabel('Username').fill(handle);
        await invitee.getByLabel('Password').fill(password);
        await invitee.getByRole('button', { name: 'Sign in', exact: true }).click();
      };
      // The invitee has no factor, so under the product-default `required`
      // policy its first sign-in lands on the enrolment gate (#785).

      await establish(authority, firstPassword);
      await expect(invitee.getByRole('heading', { name: 'Credential established' })).toBeVisible();
      await signIn(firstPassword);
      const otpauth = await passEnrolmentGate(invitee, firstPassword);
      await expect(invitee.getByRole('list', { name: 'Breadcrumb' })).toBeVisible();

      // A real viewer can read project metadata without being offered manager
      // policy mutations or typed-name deletion. The signal comes from the API.
      await invitee.goto(`/orgs/${seed.org}/projects/${seed.project}/settings?tab=metadata`);
      await expect(invitee.getByRole('heading', { name: /^Project settings/ })).toBeVisible();
      await expect(invitee.locator('#project-metadata')).toBeVisible();
      await expect(invitee.locator('#project-policy')).toHaveCount(0);
      await expect(invitee.locator('#project-danger')).toHaveCount(0);

      // Single use: the same authority is refused uniformly the second time.
      await invitee.context().clearCookies();
      await establish(authority, secondPassword);
      const alert = invitee.locator('.login__card').getByRole('alert');
      await expect(alert).toContainText("That authority can't be used.");

      // Reset from the row action: display-once again, and the invitee's first
      // password is dead once the new one is established.
      await page.getByRole('button', { name: `Reset credential for ${username}` }).click();
      const reset = page.getByRole('dialog');
      await expect(reset.getByRole('heading', { level: 2 })).toContainText('Credential reset for');
      const resetAuthority = (await reset.getByTestId('issued-authority').textContent()) ?? '';
      expect(resetAuthority.length).toBeGreaterThan(16);
      expect(resetAuthority).not.toBe(authority);
      await reset.getByRole('button', { name: 'Close' }).click();
      await expect(page.getByRole('dialog')).toBeHidden();
      await expectStatusIsTextAndAria(
        page,
        page.locator('.notice').filter({ hasText: 'Reset the credential for' }),
      );

      await establish(resetAuthority, secondPassword);
      await expect(invitee.getByRole('heading', { name: 'Credential established' })).toBeVisible();
      await signIn(secondPassword);
      // A credential reset replaces the password, not the factor enrolled at
      // the gate: the sign-in answers that factor's challenge. The gate's
      // confirm spent its time step, so present the next step's code, which the
      // skew window already accepts.
      await expect(invitee.getByRole('heading', { name: 'Present your second factor' })).toBeVisible();
      await invitee.getByLabel('Authenticator code').fill(totpCode(otpauth, new Date(Date.now() + TOTP_PERIOD_MS)));
      await invitee.getByRole('button', { name: 'Present code' }).click();
      await expect(invitee.getByRole('list', { name: 'Breadcrumb' })).toBeVisible();

      // Removal takes everything at once: the row goes, and the invitee's open
      // session ends at its next request (#1832).
      await page.getByRole('button', { name: `Remove member ${username}` }).click();
      const removal = page.getByRole('dialog');
      await expect(removal.getByRole('heading', { level: 2 })).toContainText(`Remove ${username} from`);
      await removal.getByRole('button', { name: 'Remove member' }).click();
      await expect(removal.getByRole('heading', { level: 2 })).toHaveText(`Removed ${username}`);
      await expect(removal).toContainText('Revoked 1 grant,');
      await expect(removal).toContainText('They have no personal values here.');
      await removal.getByRole('button', { name: 'Done' }).click();
      await expect(row).toHaveCount(0);
      await invitee.reload();
      await expect(invitee).toHaveURL(/\/login/);
    } finally {
      await fresh.close();
    }
  });

  test('renders membership and organisation server failures honestly', async ({ page }) => {
    await page.route(
      (url) => url.pathname === `/api/v1/orgs/${seed.org}/grants`,
      (route) => route.fulfill({ status: 500, contentType: 'application/json', body: '{}' }),
    );
    await page.route(
      (url) => url.pathname === `/api/v1/orgs/${seed.org}`,
      (route) => route.fulfill({ status: 500, contentType: 'application/json', body: '{}' }),
    );
    await page.reload();
    await expect(page.getByRole('alert').filter({ hasText: 'server failed while reading memberships' })).toBeVisible();
    await expect(page.locator('#members-inspect')).not.toContainText('Nobody');
    await expect(page.getByRole('alert').filter({ hasText: 'organisation could not be read' })).toBeVisible();
    await expect(page.getByRole('alert').filter({ hasText: 'second factor' })).toHaveCount(0);
  });

  test('switches creator membership from a project route without leaking the old org', async ({
    browser,
    isMobile,
  }) => {
    const view = await freshPage(browser);
    try {
        await view.page.goto(`/orgs/${seed.org}/projects/${seed.project}/matrix`);
        const menu = view.page.getByRole('button', { name: 'Menu' });
        // The fresh context inherits the configured device; the shell may
        // still be loading when goto returns, so visibility is not a device check.
        if (isMobile) {
          await menu.click();
        }
        const rail = view.page.getByRole('navigation', { name: 'Organisations' });
        const mobileOrganizations = view.page.getByRole('region', { name: 'Organisations' });
        const orgButton = (name: string) => isMobile
          ? mobileOrganizations.getByRole('button').filter({ hasText: name })
          : rail.getByRole('button', { name: `Organisation ${name}` });
        await expect(orgButton(seed.orgName)).toHaveAttribute(
          'aria-current',
          isMobile ? 'page' : 'true',
        );
        await orgButton(seed.orgBName).click();
        await expect(view.page).toHaveURL(/\/projects$/);
        await expect(view.page.getByLabel('Breadcrumb')).toContainText(seed.orgBName);
        if (isMobile) {
          await menu.click();
        }
        // `exact`: the operator's drawer also lists "Instance members" (#567).
        await expect(view.page.getByRole('link', { name: 'Members', exact: true })).toHaveAttribute(
          'href',
          `/orgs/${seed.orgB}/members`,
        );
        await expect(view.page.getByText('payments', { exact: true })).toHaveCount(0);

        // A deep link into the second organisation must stay selected when the
        // human moves to an unscoped surface: the route named the org, and
        // `/projects` must not silently fall back to the first circle.
        await view.page.goto(`/orgs/${seed.orgB}/members`);
        await expect(view.page.getByLabel('Breadcrumb')).toContainText(seed.orgBName);
        const menuAgain = view.page.getByRole('button', { name: 'Menu' });
        if (isMobile) {
          await menuAgain.click();
        }
        await view.page.getByRole('link', { name: 'Projects', exact: true }).click();
        await expect(view.page).toHaveURL(/\/projects$/);
        await expect(view.page.getByLabel('Breadcrumb')).toContainText(seed.orgBName);
        if (isMobile) {
          await menu.click();
        }
        await expect(orgButton(seed.orgBName)).toHaveAttribute(
          'aria-current',
          isMobile ? 'page' : 'true',
        );
    } finally {
      await view.context.close();
    }
  });

  for (const scheme of ['dark', 'light'] as const) {
    test(`meets the pinned assertion set on members (${scheme})`, async ({ page }, testInfo) => {
      await page.emulateMedia({ colorScheme: scheme });
      try {
        // Chrome surfaces are two-tier by design: DESIGN.md's 36px `--row` on a
        // mouse-driven grid, lifted to the 44px `--touch` floor on a phone.
        // `expectDensity` is an exact match and is not pointer-gated the way
        // `expectTouchTargets` is, so the claim has to name which tier it is on.
        const rowDensity = testInfo.project.name === 'mobile' ? '--touch' : '--row';
        const heading = page.getByRole('heading', { name: 'Members', level: 1 });
        const well = page.locator('.panel').first();
        const whoCanTab = page.getByRole('tab', { name: 'Who can…?' });
        const chip = page.locator('#members-list .access-rule__perms .badge').first();
        await page.locator('#members-list').getByRole('button', { name: 'Permission origins', exact: true }).first().click();
        const newGrant = page.getByRole('button', { name: 'Add access' });
        // A capability is a tag now; the mono identifier on its line is the
        // origin it came from.
        const origin = page.locator('#members-list .capability .badge.mono').first();

        await expectPinnedAssertionSet(page, {
          flow: 'members',
          surface: 'members',
          theme: scheme,
          text: [heading, page.locator('.inspect__answer'), origin],
          radii: [
            [well, 'container'],
            [newGrant, 'control'],
            [chip, 'badge'],
          ],
          fonts: [
            [heading, 'ui'],
            [origin, 'mono'],
          ],
          colours: [
            [heading, 'color', '--tx'],
            [well, 'backgroundColor', '--bg-panel'],
            // A settings panel's boundary is `--panel-line` (DESIGN.md); `--line`
            // is the control boundary, and a panel is not a control.
            [well, 'borderTopColor', '--panel-line'],
          ],
          hairlines: [well],
          density: [
            [newGrant, rowDensity],
            // Tabs are --control tall, not the row height the removed jump link had.
            [whoCanTab, '--control'],
          ],
        });
      } finally {
        await page.emulateMedia({ colorScheme: null });
      }
    });
  }

  for (const scheme of ['dark', 'light'] as const) {
    test(`meets the pinned assertion set on the invite dialog (${scheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme });
      try {
        const opener = page.getByRole('button', { name: 'Invite', exact: true });
        await opener.click();
        const dialog = page.getByRole('dialog');
        await expect(dialog).toBeVisible();

        await expectPinnedAssertionSet(page, {
          flow: 'members',
          surface: 'members',
          theme: scheme,
          text: [
            dialog.getByRole('heading', { level: 2 }),
            dialog.locator('.field__hint').first(),
          ],
          radii: [
            [dialog, 'container'],
            [dialog.getByRole('button', { name: 'Cancel' }), 'control'],
            [dialog.getByLabel('Display name'), 'control'],
          ],
          fonts: [[dialog.getByRole('heading', { level: 2 }), 'ui']],
          colours: [[dialog, 'backgroundColor', '--bg-panel']],
          hairlines: [dialog, dialog.getByLabel('Display name')],
          density: [[dialog.getByRole('button', { name: 'Cancel' }), '--control']],
        });

        // Escape is a cancel, not a zombie: the dialog is gone and focus is
        // back on what opened it.
        await page.keyboard.press('Escape');
        await expect(page.getByRole('dialog')).toBeHidden();
        await expect(opener).toBeFocused();
      } finally {
        await page.emulateMedia({ colorScheme: null });
      }
    });
  }

  for (const scheme of ['dark', 'light'] as const) {
    test(`meets the pinned assertion set on both grant dialogs (${scheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme });
      try {
        const principal = await automationPrincipal(page);
        const opener = page.getByRole('button', { name: 'Add access' });
        await opener.click();
        const composition = page.getByRole('dialog');
        await expect(composition).toBeVisible();

        await expectPinnedAssertionSet(page, {
          flow: 'members',
          surface: 'members',
          theme: scheme,
          text: [
            composition.getByRole('heading', { level: 2 }),
            composition.locator('.field__hint').first(),
          ],
          radii: [
            [composition, 'container'],
            [composition.getByRole('button', { name: 'Cancel' }), 'control'],
          ],
          // Capabilities are tags in the UI face; the composition shows no mono
          // identifier until a principal ID is typed.
          fonts: [[composition.getByRole('heading', { level: 2 }), 'ui']],
          colours: [[composition, 'backgroundColor', '--bg-panel']],
          hairlines: [composition],
          density: [[composition.getByRole('button', { name: 'Cancel' }), '--control']],
        });

        await composition.getByRole('button', { name: 'Enter an ID for another principal' }).click();
        await composition.getByLabel('Principal').fill(principal);
        await composition.getByRole('checkbox', { name: 'read', exact: true }).check();
        await composition
          .getByLabel('Scope')
          .selectOption({ label: `${seed.orgName} (every project and environment)` });
        await composition.getByRole('button', { name: 'Grant', exact: true }).click();

        const blast = page.getByRole('dialog');
        const blastRow = blast.locator('.blast__list li').first();
        await expectPinnedAssertionSet(page, {
          flow: 'members',
          surface: 'members',
          theme: scheme,
          text: [blast.getByRole('heading', { level: 2 }), blast.locator('.blast__envs').first()],
          radii: [
            [blast, 'container'],
            [blastRow, 'container'],
            [blast.getByRole('button', { name: 'Back, change scope' }), 'control'],
          ],
          fonts: [[blast.locator('.mono').first(), 'mono']],
          colours: [[blast, 'backgroundColor', '--bg-panel']],
          hairlines: [blast, blastRow],
          density: [[blast.getByRole('button', { name: 'Back, change scope' }), '--control']],
        });

        await page.keyboard.press('Escape');
        await expect(page.getByRole('dialog')).toBeHidden();
        await expect(opener).toBeFocused();
      } finally {
        await page.emulateMedia({ colorScheme: null });
      }
    });
  }
});

/**
 * Flow: SCIM provisioning administration (registry surface `scim`, #501).
 *
 * It rides this file because the merge gate loads `ci.yml` from the base branch
 * and a spec a PR adds to a group never runs on that PR, members.spec.ts is
 * already in group 1 and is the org-scoped `manage-members` sibling, so the
 * surface's pinned set runs from PR-checked-out content today (see
 * e2e/registry.ts). The session is the shared administrator's: `manage-members`
 * is MFA-mandatory and this session is stepped up, and minting additionally
 * reauthenticates with a fresh TOTP proof.
 */
const SCIM_PATH = `/orgs/${seed.org}/scim`;
const SCIM_MEDIA = 'application/scim+json';
const SCHEMA_GROUP = 'urn:ietf:params:scim:schemas:core:2.0:Group';
const SCHEMA_USER = 'urn:ietf:params:scim:schemas:core:2.0:User';
const SCHEMA_PATCHOP = 'urn:ietf:params:scim:api:messages:2.0:PatchOp';
const SCIM_PROVIDER_SLUG = 'e2e-oidc';

/** Create the binding once if absent; the pinned-set tests reuse it. */
async function ensureScimBinding(page: Page): Promise<string> {
  const list = await browserApi(
    page,
    'GET',
    `/api/v1/orgs/${seed.org}/scim-bindings`,
    zScimBindingList,
  );
  const existing = list.items.find((binding) => binding.provider_slug === SCIM_PROVIDER_SLUG);
  if (existing !== undefined) {
    return existing.id;
  }
  const created = await browserApi(page, 'POST', `/api/v1/orgs/${seed.org}/scim-bindings`, zScimBinding, {
    provider_kind: 'oidc',
    provider_slug: SCIM_PROVIDER_SLUG,
    subject_source: 'externalId',
  });
  return created.id;
}

test.describe('scim provisioning', () => {
  test.use({ storageState: STORAGE_STATE });

  test('administers a binding, credential, mapping and directory end to end', async ({ page }) => {
    await page.goto(SCIM_PATH);
    await expect(page.getByRole('heading', { name: 'SCIM provisioning', level: 1 })).toBeVisible();

    // Bind the fixture's OIDC provider. Subject source defaults to externalId.
    await page.getByRole('button', { name: 'Create a binding' }).click();
    await page.getByLabel('Provider slug').fill(SCIM_PROVIDER_SLUG);
    await page.getByRole('button', { name: 'Create binding' }).click();
    await expect(page.getByText(new RegExp(`Bound ${SCIM_PROVIDER_SLUG}`))).toBeVisible();
    // The form is a side panel over the page; close it to reach the list. It
    // was typed in, so Close asks before discarding.
    const bindingPanel = page.getByRole('complementary', { name: 'Create a binding' });
    await bindingPanel.getByRole('button', { name: 'Close' }).click();
    await bindingPanel.getByRole('alertdialog', { name: 'Discard unsaved changes?' }).getByRole('button', { name: 'Discard' }).click();
    await expect(bindingPanel).toHaveCount(0);

    // Administer it, the binding id lands in the query string as route data.
    // Administering opens the Mappings tab; switch to Provisioning credentials
    // for the mint below.
    const card = page.locator('.scim-binding', { hasText: SCIM_PROVIDER_SLUG });
    await card.getByRole('button', { name: 'Administer' }).click();
    await page.getByRole('tab', { name: 'Provisioning credentials' }).click();
    await expect(page.getByRole('heading', { name: 'Provisioning credentials' })).toBeVisible();
    const bindingId = new URL(page.url()).searchParams.get('binding') ?? '';
    expect(bindingId).not.toBe('');

    // Mint a credential with a fresh reauthentication proof, and capture the
    // display-once token from the dialog. The token is read here (it is in the
    // dialog by design) and used as the wire bearer below.
    await page.getByRole('button', { name: 'Mint a credential' }).click();
    await page.getByLabel('Reauthentication proof').fill(await nextTotpCode());
    await page.getByRole('button', { name: 'Mint credential' }).click();
    const mintDialog = page.getByRole('dialog', { name: /shown exactly once/ });
    await expect(mintDialog).toBeVisible();
    const token = ((await mintDialog.locator('.machine__token').textContent()) ?? '').trim();
    expect(token).not.toBe('');
    await mintDialog.getByLabel(/configured this credential/).check();
    await mintDialog.getByRole('button', { name: 'Done' }).click();
    await expect(mintDialog).toBeHidden();

    // The token never reaches a URL or durable browser storage. Assert on a
    // boolean, never the raw token: a `not.toContain(token)` failure prints the
    // expected substring into the CI log, leaking the credential.
    expect(page.url().includes(token)).toBe(false);
    const tokenInStorage = await page.evaluate((secret) => {
      const scan = (store: Storage) =>
        Object.keys(store).some((key) => key.includes(secret) || (store.getItem(key) ?? '').includes(secret));
      return scan(localStorage) || scan(sessionStorage);
    }, token);
    expect(tokenInStorage).toBe(false);

    // The identity provider's own wire, with that credential: provision a group
    // and a user the way a connector does.
    const wire = (method: string, path: string, body?: unknown) =>
      fetch(`${BASE_URL}/api/v1/orgs/${seed.org}/scim/v2/${bindingId}${path}`, {
        method,
        headers: {
          Authorization: `Bearer ${token}`,
          ...(body === undefined ? {} : { 'Content-Type': SCIM_MEDIA }),
        },
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      });

    const groupResponse = await wire('POST', '/Groups', {
      schemas: [SCHEMA_GROUP],
      displayName: 'E2E Engineers',
    });
    expect(groupResponse.status).toBe(201);
    const group = z.object({ id: z.string() }).parse(await groupResponse.json());
    expect(group.id).not.toBe('');

    const userResponse = await wire('POST', '/Users', {
      schemas: [SCHEMA_USER],
      userName: 'e2e-scim@idp.test',
      externalId: 'e2e-scim-sub',
      active: true,
    });
    expect(userResponse.status).toBe(201);
    const user = z.object({ id: z.string() }).parse(await userResponse.json());

    // Put the user IN the group so the mapping below actually grants someone , 
    // otherwise the "members affected" count is zero and the assertions pass
    // vacuously.
    const patchResponse = await wire('PATCH', `/Groups/${group.id}`, {
      schemas: [SCHEMA_PATCHOP],
      Operations: [{ op: 'add', path: 'members', value: [{ value: user.id }] }],
    });
    expect(patchResponse.status).toBe(200);

    // A reload re-reads the directory the wire just populated; the binding stays
    // selected because it is in the URL.
    await page.reload();
    await page.getByRole('tab', { name: 'Directory' }).click();
    await expect(page.getByRole('heading', { name: 'Directory' })).toBeVisible();
    await expect(page.locator('.scim-directory-group', { hasText: 'E2E Engineers' })).toBeVisible();
    await expect(
      page.locator('.scim-directory-user', { hasText: 'e2e-scim@idp.test' }),
    ).toBeVisible();

    // Map the provisioned group to a template at organisation scope, the widest
    // reach, so the server's consequence language is returned and rendered. The
    // one member is granted immediately, so the applied count is nonzero.
    await page.getByRole('tab', { name: 'Mappings' }).click();
    await page.getByRole('button', { name: 'Map a group' }).click();
    await page.getByLabel('Provisioned group').selectOption(group.id);
    await page.getByLabel('Template', { exact: true }).selectOption('viewer');
    await page.getByRole('button', { name: 'Add mapping' }).click();
    await expect(page.getByText(/Applied to 1 member/)).toBeVisible();
    await expect(page.getByText(/[1-9]\d* grants created/)).toBeVisible();
    await expect(page.locator('.scim-warnings')).toBeVisible();
    const mapPanel = page.getByRole('complementary', { name: 'Map a group' });
    await mapPanel.getByRole('button', { name: 'Close' }).click();
    await mapPanel.getByRole('alertdialog', { name: 'Discard unsaved changes?' }).getByRole('button', { name: 'Discard' }).click();
    await expect(mapPanel).toHaveCount(0);
    const mappingRow = page.locator('.scim-mapping', { hasText: 'E2E Engineers' });
    await expect(mappingRow).toBeVisible();
    const capabilityLines = mappingRow.locator('.capability');
    expect(await capabilityLines.count()).toBeGreaterThan(0);
    for (const line of await capabilityLines.all()) {
      await expect(line.locator('.badge')).toHaveText('scim: E2E Engineers');
      await expect(line.locator('.badge')).toHaveAttribute('title', new RegExp(`Binding ${bindingId}, mapping `));
    }

    // Delete the mapping, it releases every origin it held. The row goes, and
    // the release count is reported ABOVE the list so it outlives the row.
    await mappingRow.getByRole('button', { name: /Delete mapping/ }).click();
    await expect(page.locator('.scim-mapping', { hasText: 'E2E Engineers' })).toHaveCount(0);
    await expect(page.getByText(/Deleted\. [1-9]\d* origins released/)).toBeVisible();

    // Revoke the credential; it bites at the wire's very next request.
    await page.getByRole('tab', { name: 'Provisioning credentials' }).click();
    const credentialRow = page.locator('.scim-credential').first();
    await credentialRow.getByRole('button', { name: /Revoke credential/ }).click();
    await expect(credentialRow.locator('.badge', { hasText: 'revoked' })).toBeVisible();
    const afterRevoke = await wire('GET', '/ServiceProviderConfig');
    expect(afterRevoke.status).toBe(401);

    // Delete the binding through its typed-name gate; the teardown runs and the
    // card is gone.
    await page.getByRole('tab', { name: 'Bindings' }).click();
    await card.getByRole('button', { name: 'Delete this binding' }).click();
    await card.getByLabel('Confirm by typing the provider slug').fill(SCIM_PROVIDER_SLUG);
    await card.getByRole('button', { name: 'Delete binding', exact: true }).click();
    await expect(page.locator('.scim-binding', { hasText: SCIM_PROVIDER_SLUG })).toHaveCount(0);
  });

  for (const scheme of ['dark', 'light'] as const) {
    for (const surface of surfacesForFlow('scim')) {
      test(`meets the pinned assertion set on ${surface.label} (${scheme})`, async ({
        page,
      }, testInfo) => {
        await page.emulateMedia({ colorScheme: scheme });
        try {
          const bindingId = await ensureScimBinding(page);
          await page.goto(`${SCIM_PATH}?binding=${bindingId}`);

          const heading = page.getByRole('heading', { name: 'SCIM provisioning', level: 1 });
          const panel = page.locator('.panel').first();
          const slug = page.locator('.scim-binding__slug .mono').first();
          const badge = page.locator('.scim-binding .badge').first();
          const administer = page.getByRole('button', { name: 'Administering' }).first();
          const rowDensity = testInfo.project.name === 'mobile' ? '--touch' : '--row';
          // The page renders before the bindings load, then rebuilds the section
          // as tabs; asserting in that gap tags controls that are then replaced.
          await expect(administer).toBeVisible();

          await expectPinnedAssertionSet(page, {
            flow: 'scim',
            surface: surface.id,
            theme: scheme,
            text: [heading, slug],
            radii: [
              [panel, 'container'],
              [administer, 'control'],
              [badge, 'badge'],
            ],
            fonts: [
              [heading, 'ui'],
              [slug, 'mono'],
            ],
            colours: [
              [heading, 'color', '--tx'],
              [panel, 'backgroundColor', '--bg-panel'],
              [panel, 'borderTopColor', '--panel-line'],
            ],
            hairlines: [panel],
            density: [[administer, rowDensity]],
          });
        } finally {
          await page.emulateMedia({ colorScheme: null });
        }
      });
    }
  }
});

/**
 * Flow: audit trail query and export (registry surface `audit`, #502).
 *
 * It rides this file for the same reason `scim` does: the merge gate loads
 * `ci.yml` from the base branch, so a spec a PR adds to a group never runs on
 * that PR. members.spec.ts is already in group 1 and is the org-scoped sibling,
 * so the surface's pinned set runs from PR-checked-out content today. The
 * bootstrap administrator holds `audit-read` (seeded break-glass at instance
 * scope, inheriting down to this org), so the org trail is readable.
 */
const AUDIT_PATH = `/orgs/${seed.org}/audit`;

test.describe('audit trail', () => {
  test.use({ storageState: STORAGE_STATE });

  test('pages the org trail, inspects an event and exports it', async ({ page }) => {
    await page.goto(AUDIT_PATH);
    await expect(page.getByRole('heading', { name: 'Audit', level: 1 })).toBeVisible();

    // The setup wrote many events (org creation, the break-glass grants, the
    // seeded project/keys/values), so the first page is not empty.
    const rows = page.locator('.audit__row');
    await expect(rows.first()).toBeVisible();

    // Inspecting an event opens the detail with its payload; no value material
    // is ever in the trail, so the payload is metadata only.
    await rows.first().click();
    const detail = page.getByRole('complementary', { name: 'Event detail' });
    await expect(detail).toBeVisible();
    await expect(detail.getByRole('heading', { level: 3, name: 'Payload' })).toBeVisible();
    // The detail panel is modal over the trail: close it to reach the filter.
    await page.keyboard.press('Escape');
    await expect(detail).toBeHidden();

    // A filter that cannot match anything is an explicit empty state, never a
    // silent blank. `operation` is a free string, so an unknown one is not a
    // 400, it simply matches nothing (contract: unknown type returns empty).
    await page.getByRole('textbox', { name: 'Operation', exact: true }).fill('nonexistent.operation.e2e');
    await page.getByRole('button', { name: 'Apply filter' }).click();
    await expect(page.locator('.audit__row')).toHaveCount(0);
    await expect(page.locator('.audit__empty')).toBeVisible();

    // Clear, then verify the complete same-origin export before saving JSONL.
    await page.getByRole('button', { name: 'Clear' }).click();
    await expect(page.locator('.audit__row').first()).toBeVisible();
    const download = page.waitForEvent('download');
    await page.getByRole('button', { name: 'Export JSONL' }).click();
    const file = await download;
    expect(file.suggestedFilename()).toMatch(/\.jsonl$/);
    const path = await file.path();
    const body = readFileSync(path, 'utf8').trim();
    expect(body.length).toBeGreaterThan(0);
    // Every line is a JSON object carrying the immutable envelope fields.
    for (const line of body.split('\n')) {
      const event = z
        .object({ seq: z.number(), id: z.string(), type: z.string(), outcome: z.string() })
        .parse(JSON.parse(line));
      expect(event.id).not.toBe('');
    }
  });

  test('refuses a malformed filter at the boundary', async ({ page }) => {
    // A well-formed but empty request succeeds; the malformed-filter path is a
    // format the contract rejects before tenant resolution. An out-of-enum
    // outcome cannot be typed through the select, so drive the query directly:
    // the server answers 400, never a partial page.
    const response = await page.request.get(
      `${BASE_URL}/api/v1/orgs/${seed.org}/audit?outcome=not-an-outcome`,
    );
    expect(response.status()).toBe(400);
  });

  for (const scheme of ['dark', 'light'] as const) {
    for (const surface of surfacesForFlow('audit')) {
      test(`meets the pinned assertion set on ${surface.label} (${scheme})`, async ({
        page,
      }, testInfo) => {
        await page.emulateMedia({ colorScheme: scheme });
        try {
          await page.goto(AUDIT_PATH);
          // Narrow to one operation before the pinned sweep: the assertion set
          // focuses, measures and contrast-checks EVERY interactive element, so
          // a full unfiltered page of rows would blow the per-test budget. The
          // break-glass grants make `grant.created` a small, always-present set.
          await page.getByRole('textbox', { name: 'Operation', exact: true }).fill('grant.created');
          await page.getByRole('button', { name: 'Apply filter' }).click();
          await expect(page.locator('.audit__row').first()).toBeVisible();

          const heading = page.getByRole('heading', { name: 'Audit', level: 1 });
          const panel = page.locator('.panel').first();
          const op = page.locator('.audit__row-op').first();
          const badge = page.locator('.audit__outcome').first();
          const apply = page.getByRole('button', { name: 'Apply filter' });
          const rowDensity = testInfo.project.name === 'mobile' ? '--touch' : '--row';

          await expectPinnedAssertionSet(page, {
            flow: 'audit',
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

  // Incident containment (#1039): the open form is the page's first control and
  // needs no incident to exist, so the pinned set runs on a fresh instance.
  for (const scheme of ['dark', 'light'] as const) {
    for (const surface of surfacesForFlow('incidents')) {
      test(`meets the pinned assertion set on ${surface.label} (${scheme})`, async ({ page }) => {
        await page.emulateMedia({ colorScheme: scheme });
        try {
          await page.goto(`/orgs/${seed.org}/incidents`);
          const heading = page.getByRole('heading', { name: 'Incident containment', level: 1 });
          const open = page.getByRole('button', { name: 'Open incident' });
          const panel = page.locator('.panel').first();
          await expect(open).toBeVisible();
          await expectPinnedAssertionSet(page, {
            flow: 'incidents',
            surface: surface.id,
            theme: scheme,
            text: [heading],
            radii: [
              [panel, 'container'],
              [open, 'control'],
            ],
            fonts: [[heading, 'ui']],
            colours: [
              [heading, 'color', '--tx'],
              [panel, 'backgroundColor', '--bg-panel'],
            ],
            hairlines: [panel],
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
 * Open registration at organisation scope (#606; locked prototype
 * social-signin iteration 2): the panel beside invite, its editor with a
 * requirement line per entry, the blue reauth-gated save, the org sign-up
 * link, a write-time 400 naming the row (a provider really seeded without
 * the email scope), inactive-with-cause with re-save (a second organisation
 * administrator really becomes the authority and really loses the grant),
 * and closing. Everything here is real server state; nothing is substituted
 * on the route. Every proof is a fresh code, drawn from the ledger of an
 * organisation administrator of the test's own: a flow proving three times on
 * the shared administrator leaves that ledger a step ahead of the clock for the
 * next flow to wait out. Instance-scope set-up (the provider rows) and the
 * grant revocation stay with the shared administrator, which draws no code.
 */
test.describe('open registration at organisation scope', () => {
  test.use({ storageState: STORAGE_STATE });
  const POLICY = `/api/v1/orgs/${seed.org}/registration-policy`;
  /** A provider on the second fake IdP whose row does not request `email`. */
  const NO_EMAIL = { slug: 'e2e-reg-noemail', displayName: 'Registration No Email' };

  /** The page's own organisation administrator, signed in by `beforeEach`. */
  let author: EnrolledAccount;

  /** closeOrgPolicy deletes a policy a previous run or project left behind. */
  async function closeOrgPolicy(page: Page) {
    try {
      await browserApi(page, 'GET', POLICY, zRegistrationPolicy);
    } catch (error) {
      if (error instanceof Error && error.message.includes('answered 404:')) return;
      throw error;
    }
    await browserApi(page, 'DELETE', POLICY, z.null(), { proof: await author.ledger.next() });
  }

  async function dropNoEmailProvider(browser: Browser) {
    await withSharedAdmin(browser, (admin) => browserApi(admin, 'DELETE', `/api/v1/instance/oidc-providers/${NO_EMAIL.slug}`, z.null()).catch(
      (error: unknown) => {
        if (!(error instanceof Error && error.message.includes('answered 404:'))) throw error;
      },
    ));
  }

  async function confirmProof(page: Page) {
    const proof = page.getByRole('dialog').filter({ hasText: "Confirm it's you" });
    await expect(proof).toBeVisible();
    const confirm = proof.getByRole('button', { name: 'Confirm' });
    await expect(confirm).toHaveClass(/btn--reauth/);
    await proof.getByLabel('Authenticator code or password').fill(await author.ledger.next());
    await confirm.click();
    await expect(proof).toBeHidden();
  }

  async function publicDoor(page: Page) {
    const response = await page.request.get(`${BASE_URL}/api/v1/auth/methods?org=${seed.org}`);
    expect(response.ok()).toBe(true);
    return zAuthMethods.parse(await response.json());
  }

  test.beforeEach(async ({ page, browser }) => {
    // An organisation `admin`: manage-members at the org, which is what writing
    // and closing its registration policy takes. No bearer: the account signs
    // the page in with its second code, so its proofs start at the third.
    author = await enrolledAccount(browser, 'reg-org-admin', 'org-admin');
    await signInAs(page, author);
    await page.goto(PATH);
    await expect(page.getByRole('heading', { name: 'Members', level: 1 })).toBeVisible();
    await closeOrgPolicy(page);
    await dropNoEmailProvider(browser);
    await page.reload();
  });

  test.afterEach(async ({ page, browser }) => {
    await closeOrgPolicy(page);
    await dropNoEmailProvider(browser);
  });

  test('refuses a provider row without the email scope, opens, and closes behind fresh proof', async ({ page, browser }, testInfo) => {
    testInfo.setTimeout(240_000);
    await withSharedAdmin(browser, (admin) =>
      browserApi(admin, 'PUT', `/api/v1/instance/oidc-providers/${NO_EMAIL.slug}`, z.unknown(), {
        display_name: NO_EMAIL.displayName,
        issuer: WEBUI_OIDC.issuer,
        client_id: 'e2e-reg-client',
        client_secret: 'e2e-reg-secret',
        scopes: 'openid',
        enabled: true,
      }),
    );
    await page.reload();
    await page.getByRole('tab', { name: 'Open registration' }).click();
    const panel = page.locator('#members-registration');
    await expect(panel.getByText('closed', { exact: true })).toBeVisible();
    await expect(panel).toContainText('without an invitation');

    await panel.getByRole('button', { name: 'Open registration', exact: true }).click();
    const editor = page.getByRole('dialog');
    await expect(editor.getByRole('heading', { level: 2 })).toContainText('open registration');
    // A write-time precondition the server alone knows: this provider row
    // does not request `email`. The refusal names the row, lands on it, and
    // focus moves to it.
    await editor.getByLabel(NO_EMAIL.displayName).check();
    await editor.getByRole('button', { name: 'Save' }).click();
    await confirmProof(page);
    const refused = page.getByRole('dialog');
    await expect(refused.getByRole('alert')).toContainText(`${NO_EMAIL.slug}: this provider row does not request the email scope`);
    await expect(refused.getByLabel(NO_EMAIL.displayName)).toBeFocused();
    await refused.getByLabel(NO_EMAIL.displayName).uncheck();

    await refused.getByLabel(OIDC_PROVIDER.displayName).check();
    // One requirement line per admitted entry.
    await expect(refused.getByText('The ID token must carry email plus email_verified or xms_edov as boolean true.')).toBeVisible();
    await refused.getByLabel('Allowlist claim').fill('hd');
    await refused.getByLabel('Accepted values').fill('acme.example');
    await refused.getByLabel(/^Role template in/).selectOption('viewer');
    const save = refused.getByRole('button', { name: 'Save' });
    await expect(save).toHaveClass(/btn--reauth/);
    await save.click();
    await confirmProof(page);

    await expect(page.locator('.notice').filter({ hasText: 'registration.policy_created' })).toBeVisible();
    await expect(panel.getByText('active', { exact: true })).toBeVisible();
    await expect(panel).toContainText(OIDC_PROVIDER.displayName);
    await expect(panel).toContainText('hd ∈ {acme.example}');
    await expect(panel).toContainText('viewer template');
    await expect(panel.getByText('The ID token must carry email')).toBeVisible();
    await expect(panel).toContainText(`/signup?org=${seed.org}`);
    await expect(panel.getByRole('button', { name: 'Copy sign-up link' })).toBeVisible();
    const open = await publicDoor(page);
    expect(open.signup_open).toBe(true);
    expect(open.signup_paused).toBe(false);
    expect(open.signup_methods).toEqual([{ kind: 'oidc', slug: OIDC_PROVIDER.slug }]);
    // The instance door is a different scope and stays closed.
    const instanceDoor = zAuthMethods.parse(await (await page.request.get(`${BASE_URL}/api/v1/auth/methods`)).json());
    expect(instanceDoor.signup_open).toBe(false);

    await panel.getByRole('button', { name: 'Close registration' }).click();
    await confirmProof(page);
    await expect(panel.getByText('closed', { exact: true })).toBeVisible();
    const closed = await publicDoor(page);
    expect(closed.signup_open).toBe(false);
    expect(closed.signup_paused).toBe(false);
  });

  test('pauses when its authority loses the grant, and re-saves as authority', async ({ page, browser }, testInfo) => {
    testInfo.setTimeout(300_000);
    // A second organisation administrator with its own authenticator, its CLI
    // session stepped up with its second code, so it can write the policy
    // (its third) and become its authority.
    const second = await enrolledAccount(browser, `reg-authority-${testInfo.project.name}`, 'org-admin', true);
    const authority = second.displayName;
    // The second administrator writes the policy: it becomes the authority.
    await fixtureApiCall(second.bearer, 'PUT', POLICY, zRegistrationPolicy, {
      external: [{ provider: { kind: 'oidc', slug: OIDC_PROVIDER.slug } }],
      landing: { kind: 'org-template', template: 'viewer' },
      proof: await second.ledger.next(),
    });
    const panel = page.locator('#members-registration');
    await page.reload();
    await page.getByRole('tab', { name: 'Open registration' }).click();
    await expect(panel.getByText('active', { exact: true })).toBeVisible();
    await expect(panel).toContainText(new RegExp(`${authority}\\s*·\\s*re-checked`));

    // The shared administrator revokes the authority's manage-members: the
    // standing delegation no longer holds, on the very next read.
    const query = `principal=${encodeURIComponent(second.principal)}&capability=manage-members`;
    await withSharedAdmin(browser, (admin) => browserApi(admin, 'DELETE', `/api/v1/orgs/${seed.org}/grants?${query}`, z.null()));
    await page.reload();
    await expect(panel.getByText(/^inactive\s*·\s*authority-lost$/)).toBeVisible();
    await expect(panel.getByRole('alert')).toContainText(`${authority} no longer holds the grant this policy hands out`);
    const paused = await publicDoor(page);
    expect(paused.signup_open).toBe(false);
    expect(paused.signup_paused).toBe(true);

    const resave = panel.getByRole('button', { name: 'Re-save as authority' });
    await expect(resave).toHaveClass(/btn--reauth/);
    await resave.click();
    await confirmProof(page);
    await expect(page.locator('.notice').filter({ hasText: 'You are now its authority.' })).toBeVisible();
    await expect(panel.getByText('active', { exact: true })).toBeVisible();
    const saved = await browserApi(page, 'GET', POLICY, zRegistrationPolicy);
    expect(saved.state).toBe('active');
    expect(saved.authority_principal_id).toBe(author.principal);
  });

  for (const scheme of ['dark', 'light'] as const) {
    test(`meets the pinned assertion set on the registration editor and its proof step (${scheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme });
      try {
        await page.getByRole('tab', { name: 'Open registration' }).click();
        const panel = page.locator('#members-registration');
        await panel.getByRole('button', { name: 'Open registration', exact: true }).click();
        const editor = page.getByRole('dialog');
        await editor.getByLabel(OIDC_PROVIDER.displayName).check();
        const save = editor.getByRole('button', { name: 'Save' });
        // Every entry's checkbox is a touch target on its own (ui-spec S3).
        await expectTouchTargets(page, await editor.locator('.registration-editor__entry input[type="checkbox"]').all());
        await expectPinnedAssertionSet(page, {
          flow: 'members',
          surface: 'members',
          theme: scheme,
          text: [editor.getByRole('heading', { level: 2 }), editor.locator('.registration__requirement').first()],
          radii: [
            [editor, 'container'],
            [save, 'control'],
          ],
          fonts: [[editor.getByRole('heading', { level: 2 }), 'ui']],
          colours: [
            [editor, 'backgroundColor', '--bg-panel'],
            // Reauth-gated is the CHANGED slate, not the primary accent.
            [save, 'color', '--changed'],
          ],
          hairlines: [editor],
          density: [[save, '--control']],
        });
        await save.click();
        const proof = page.getByRole('dialog').filter({ hasText: "Confirm it's you" });
        const confirm = proof.getByRole('button', { name: 'Confirm' });
        const field = proof.getByLabel('Authenticator code or password');
        // A password field, never autofilled with a one-time code.
        await expect(field).toHaveAttribute('type', 'password');
        await expect(field).toHaveAttribute('autocomplete', 'current-password');
        await field.fill('000000');
        await expectPinnedAssertionSet(page, {
          flow: 'members',
          surface: 'members',
          theme: scheme,
          text: [proof.getByRole('heading', { level: 2 })],
          radii: [[confirm, 'control']],
          fonts: [[proof.getByRole('heading', { level: 2 }), 'ui']],
          colours: [[confirm, 'color', '--changed']],
          hairlines: [proof],
          density: [[confirm, '--control']],
        });
        // Cancelling the proof returns to the editor, draft intact; the
        // editor's own Cancel closes it.
        await proof.getByRole('button', { name: 'Cancel' }).click();
        await expect(page.getByRole('dialog').getByLabel(OIDC_PROVIDER.displayName)).toBeChecked();
        await page.getByRole('dialog').getByRole('button', { name: 'Cancel' }).click();
        await expect(page.getByRole('dialog')).toBeHidden();
      } finally {
        await page.emulateMedia({ colorScheme: null });
      }
    });
  }
});

// Incident containment (#1039): the whole operator flow on a real instance, at
// both viewports the project matrix runs. Open an incident on a throwaway member,
// read its ledger, resume the open items, and close it. The attest action is not
// offered here because a plain member has no item Hikyo cannot observe; the
// route and the gating are covered by the wire test and the story.
test.describe('incident containment', () => {
  test.use({ storageState: STORAGE_STATE });

  test('opens an incident, works its ledger and closes it', async ({ page, browser }) => {
    const account = await enrolledAccount(browser, 'incident-subject', 'org');
    await page.goto(`/orgs/${seed.org}/incidents`);
    await expect(page.getByRole('heading', { name: 'Incident containment', level: 1 })).toBeVisible();

    await page.getByLabel('Account principal').fill(account.principal);
    await page.getByRole('button', { name: 'Open incident' }).click();

    // The ledger names the account and lists what its scope leaves behind.
    const ledger = page.locator('#incident-ledger');
    await expect(ledger.getByRole('heading', { name: 'Incident ledger' })).toBeVisible();
    await expect(ledger).toContainText(account.principal);
    const table = ledger.getByRole('table');
    await expect(table).toContainText('account');
    await expect(table).toContainText('Not yet run');
    await expect(page).toHaveURL(/incident=inc_/);

    // Resuming runs the open items through their owners: the account is contained.
    // The dialog lists the open items and needs a fresh authenticator code.
    await ledger.getByRole('button', { name: 'Resume open items' }).click();
    const resume = page.getByRole('dialog', { name: 'Resume these items?' });
    await expect(resume).toContainText(account.principal);
    await resume.getByLabel('Code or password').fill(await nextTotpCode());
    await resume.getByRole('button', { name: 'Run open items' }).click();
    await expect(resume).toBeHidden();
    await expect(ledger).toContainText(/Resume ran \d+ items/);
    await expect(table).toContainText('Done');
    await expect(table).not.toContainText('Not yet run');

    // The incident now holds the contained account. A password account is released only
    // after a credential was established during the incident, which this flow has not
    // done, so the release is refused in plain words and spends its own fresh code.
    await ledger.getByRole('button', { name: `Release ${account.principal}` }).click();
    const release = page.getByRole('dialog', { name: 'Release this account?' });
    await release.getByLabel('Code or password').fill(await nextTotpCode());
    await release.getByRole('button', { name: 'Release account' }).click();
    // The refusal is the dialog's alert; the dialog's own text names sessions too.
    const refusal = release.getByRole('alert');
    await expect(refusal).toContainText('This account cannot be released yet.');
    await expect(refusal).not.toContainText('session');
    await expect(release).toContainText('it restores no session, grant or delegation');
    await release.getByRole('button', { name: 'Cancel' }).click();
    await expect(release).toBeHidden();

    // Closing is refused while the incident still holds the account, and says why.
    await ledger.getByRole('button', { name: /^Close (incident|with residuals)$/ }).click();
    const confirm = page.getByRole('dialog');
    await confirm.getByRole('button', { name: /^Close (incident|with residuals)$/ }).click();
    await expect(confirm).toContainText('still holds a contained account');
    await confirm.getByRole('button', { name: 'Cancel' }).click();
    await expect(confirm).toBeHidden();

    // A reload reads the same ledger back from the server: still open, still holding it.
    await page.reload();
    await expect(page.locator('#incident-ledger')).toContainText('open');
    await expect(page.locator('#incident-ledger').getByRole('button', { name: 'Resume open items' })).toBeVisible();
  });
});
