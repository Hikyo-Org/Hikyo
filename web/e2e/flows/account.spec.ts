import { expect, type Locator, type Page } from '@playwright/test';
import { zInvitationResult, zPasskeyList, zTotpStatus, zWhoAmI } from '@hikyo/zod';

import { browserApi } from '../fixtures/api.ts';
import { expectPinnedAssertionSet, expectStatusIsTextAndAria } from '../fixtures/assertions.ts';
import {
  ADMIN,
  BASE_URL,
  nextTotpCode,
  OIDC_PROVIDER,
  readSeed,
  STORAGE_STATE,
} from '../fixtures/instance.ts';
import { enrolledAccount, signInAs } from '../fixtures/accounts.ts';
import { test, withPasskeyPage } from '../fixtures/passkey.ts';

/** Pin each establish/password state while its real server ceremony is still active. */
async function expectSocialSecuritySurface(page: Page, scope: Locator, heading: Locator, control: Locator, theme: 'dark' | 'light', state: string, text: Locator[] = []) {
  // Each themed journey pins this state's complete axe check.
  await expectPinnedAssertionSet(page, {
    flow: 'account', surface: 'settings', theme,
    text: [heading, ...text], radii: [[scope, 'container'], [control, 'control']],
    fonts: [[heading, 'ui']], colours: [[heading, 'color', '--tx']],
    hairlines: [scope], density: [[control, '--control']],
  });
  await page.screenshot({ path: test.info().outputPath(`social-${state}-${theme}.png`), fullPage: true });
}

test.describe('social-only account security', () => {
  test.use({ storageState: { cookies: [], origins: [] } });

  for (const theme of ['dark', 'light'] as const) {
    test(`verifies an existing identity once to set a password, then changes it with local proof (${theme})`, async ({ page, browser }, testInfo) => {
      await page.emulateMedia({ colorScheme: theme });
      const subject = `security-${testInfo.project.name}-${theme}-${Date.now().toString(36)}`;
      const admin = await browser.newContext({ storageState: STORAGE_STATE });
      const invitation = await browserApi(await admin.newPage(), 'POST', `/api/v1/orgs/${readSeed().org}/invitations`, zInvitationResult, { display_name: subject }).finally(() => admin.close());
      // Only the fixture IdP chooses a fresh subject. All Hikyo routes, cookies,
      // callback verification, session stamps and mutations run on the real server.
      await page.route(/\/authorize\?/, async (route) => {
        await route.continue({ url: `${route.request().url()}&sub=${encodeURIComponent(subject)}` });
      });
      await page.goto('/establish');
      await page.getByLabel('Setup authority').fill(invitation.authority);
      await page.getByRole('button', { name: `Continue with ${OIDC_PROVIDER.displayName}` }).click();
      await expect(page).toHaveURL(/\/settings$/);
      await page.goto('/settings?tab=factors');
      await expect(page.getByRole('button', { name: 'Set password', exact: true })).toBeVisible();
      await page.screenshot({ path: testInfo.outputPath('social-security-before.png'), fullPage: true });
      await page.getByRole('button', { name: 'Set password', exact: true }).click();
      await expect(page.getByRole('dialog').locator('input')).toHaveCount(0);
      await expectSocialSecuritySurface(page, page.getByRole('dialog'), page.getByRole('dialog').getByRole('heading', { level: 2 }), page.getByRole('button', { name: `Verify with ${OIDC_PROVIDER.displayName}` }), theme, 'establish-chooser');
      await page.screenshot({ path: testInfo.outputPath('social-establish-chooser.png'), fullPage: true });
      const establishStart = page.waitForRequest((request) => request.method() === 'POST' && request.url().includes(`/auth/oidc/${OIDC_PROVIDER.slug}/start`));
      await page.getByRole('button', { name: `Verify with ${OIDC_PROVIDER.displayName}` }).click();
      expect((await establishStart).postDataJSON()).toEqual({ purpose: 'establish', browser: true });
      await expect(page).toHaveURL(/\/settings\?tab=factors$/);
      await expect(page.getByRole('status').filter({ hasText: `Verified via ${OIDC_PROVIDER.displayName}` })).toContainText('complete one change within about 5 minutes');
      await expectSocialSecuritySurface(page, page.locator('#account-factors'), page.locator('#account-factors').getByRole('heading', { name: 'Sign-in factors' }), page.getByRole('button', { name: 'Set password', exact: true }), theme, 'verified-stamp', [page.getByRole('status').filter({ hasText: `Verified via ${OIDC_PROVIDER.displayName}` })]);
      await page.screenshot({ path: testInfo.outputPath('social-security-verified.png'), fullPage: true });

      await page.getByRole('tab', { name: 'Identities' }).click();
      await expect(page.locator('#account-identities')).toContainText(OIDC_PROVIDER.displayName);
      await page.getByRole('button', { name: 'Link another identity' }).click();
      await expect(page.getByRole('dialog')).toContainText('Set a password or enrol an authenticator first');
      await expect(page.getByRole('dialog').getByRole('button', { name: /Verify with/ })).toHaveCount(0);
      await page.getByRole('button', { name: 'Close', exact: true }).click();

      await page.getByRole('tab', { name: 'Sign-in factors' }).click();
      await page.getByRole('button', { name: 'Set password', exact: true }).click();
      await page.getByRole('button', { name: 'Continue', exact: true }).click();
      await expectSocialSecuritySurface(page, page.getByRole('dialog'), page.getByRole('dialog').getByRole('heading', { level: 2 }), page.getByRole('dialog').getByRole('button', { name: 'Set password', exact: true }), theme, 'password-form');
      await page.screenshot({ path: testInfo.outputPath('social-password-form.png'), fullPage: true });
      const password = 'first-security-password-611';
      await page.getByLabel('New password', { exact: true }).fill(password);
      await page.getByLabel('Repeat new password', { exact: true }).fill(`${password}-different`);
      await page.getByRole('dialog').getByRole('button', { name: 'Set password', exact: true }).click();
      for (const label of ['New password', 'Repeat new password']) {
        const input = page.getByLabel(label, { exact: true });
        await expect(input).toHaveAttribute('aria-invalid', 'true');
        await expect(input).toHaveAccessibleDescription(/The passwords do not match\. Enter them again\./);
      }
      await expectSocialSecuritySurface(page, page.getByRole('dialog'), page.getByRole('dialog').getByRole('heading', { level: 2 }), page.getByRole('dialog').getByRole('button', { name: 'Set password', exact: true }), theme, 'password-mismatch');
      await page.screenshot({ path: testInfo.outputPath('social-password-mismatch.png'), fullPage: true });
      await page.getByLabel('Repeat new password', { exact: true }).fill(password);
      await expect(page.getByLabel('New password', { exact: true })).not.toHaveAttribute('aria-invalid', 'true');
      await expect(page.getByLabel('Repeat new password', { exact: true })).not.toHaveAttribute('aria-invalid', 'true');
      const passwordSet = page.waitForRequest((request) => request.method() === 'PUT' && new URL(request.url()).pathname === '/api/v1/auth/password');
      await page.getByRole('dialog').getByRole('button', { name: 'Set password', exact: true }).click();
      expect((await passwordSet).postDataJSON()).toEqual({ password });
      // Persistence and dialog closure also happen after an unexpected session
      // replacement. Require the initiating mutation's success feedback too.
      await expect(page.getByRole('dialog')).toBeHidden();
      await expect(page.getByRole('status').filter({ hasText: 'Password saved. Every other session you held has ended.' })).toBeVisible();
      await expect(page.locator('.alert')).toHaveCount(0);
      await expect(page.getByRole('button', { name: 'Change password', exact: true })).toBeVisible();
      await expect(page.getByRole('status').filter({ hasText: 'Verified via' })).toHaveCount(0);
      expect((await browserApi(page, 'GET', '/api/v1/auth/totp', zTotpStatus)).has_password).toBe(true);

      await page.getByRole('button', { name: 'Change password', exact: true }).click();
      await page.getByRole('dialog').getByLabel('Password', { exact: true }).fill(password);
      await page.getByRole('button', { name: 'Confirm', exact: true }).click();
      const changedPassword = 'changed-security-password-611';
      await page.getByLabel('New password', { exact: true }).fill(changedPassword);
      await page.getByLabel('Repeat new password', { exact: true }).fill(changedPassword);
      const passwordChange = page.waitForRequest((request) => request.method() === 'PUT' && new URL(request.url()).pathname === '/api/v1/auth/password');
      await page.getByRole('dialog').getByRole('button', { name: 'Change password', exact: true }).click();
      expect((await passwordChange).postDataJSON()).toEqual({ password: changedPassword, proof: password });
      await expect(page.getByRole('dialog')).toBeHidden();
      // Password proof gives this session password assurance. The existing local
      // MFA floor applies; a provider assertion is never inherited by this write.
      await expect(page.getByRole('heading', { name: 'Set up a second factor' })).toBeVisible();
      await expect(page.locator('.toast--error')).toHaveCount(0);
      await page.reload();
      await expect(page.getByRole('heading', { name: 'Set up a second factor' })).toBeVisible();
      await page.getByRole('button', { name: 'Sign out', exact: true }).click();
      await page.getByRole('button', { name: `Continue with ${OIDC_PROVIDER.displayName}` }).click();
      await expect(page.getByRole('list', { name: 'Breadcrumb' })).toBeVisible();
      await page.goto('/settings?tab=factors');
      await expect(page.getByRole('button', { name: 'Change password', exact: true })).toBeVisible();
    });
  }
});

/**
 * Flow: account & security (registry surface `settings`), mvp-boundary S3's
 * "account & security", against the locked prototype #29 iteration 15
 * (Profile · Sign-in factors · Recovery · Active sessions · Linked identities
 * · Preferences).
 *
 * The surface absorbed #71's standalone session list, so the kill switch is
 * asserted here as one panel of the account rather than as a page of its own.
 *
 * What this flow does NOT do, deliberately: enrol or remove a factor on the
 * shared administrator (the passkey drill does both on an account of its
 * own). Every one of those is an account-security mutation that advances the
 * principal's session generation and deletes every other session it holds, and
 * this suite has exactly ONE administrator per instance, whose TOTP seed and
 * whose passkey are the fixture every other flow's ceremonies stand on.
 * Removing the authenticator would break the TOTP ledger for the whole run.
 * The affordances are asserted as affordances, the proof rule is asserted
 * through a real refusal, and the ONE mutation that is safe to make, a
 * recovery-code batch, which nothing else in the suite reads, is made last
 * and followed by re-minting the shared session it invalidates.
 */

test.describe('account and security', () => {
  test.describe.configure({ mode: 'serial' });
  test.use({ storageState: STORAGE_STATE });

  test.beforeEach(async ({ page }) => {
    await page.goto('/settings');
    await expect(page.getByRole('heading', { name: 'Account & security', level: 1 })).toBeVisible();
  });

  test('shows the account as it is, including whether a factor stands', async ({ page }) => {
    const profile = page.locator('#account-profile');
    await expect(profile.getByLabel('Display name', { exact: true })).toBeEditable();
    await expect(profile.getByLabel('Username', { exact: true })).toBeEditable();
    // The email is never profile data: whatever the account holds is read-only.
    await expect(profile.locator('input[name="email"]:not([readonly])')).toHaveCount(0);
    await expect(profile.getByRole('button', { name: 'Save profile' })).toBeDisabled();

    // Passkeys are listable, so they are listed. The authenticator factor is
    // now readable too: this suite's administrator has a confirmed one, and the
    // panel reports it rather than disclaiming knowledge.
    await page.getByRole('tab', { name: 'Sign-in factors' }).click();
    const factors = page.locator('#account-factors');
    await expect(factors.getByRole('button', { name: 'Add a passkey' })).toBeVisible();
    await expect(factors.getByRole('button', { name: 'Remove the authenticator' })).toContainText(
      'enrolled',
    );
    await expect(factors.locator('.account-passkey').first()).toContainText('added');

    // The kill switch, absorbed from #71: this session is in the list.
    await page.getByRole('tab', { name: 'Sessions' }).click();
    const sessions = page.locator('#account-sessions');
    await expect(sessions.getByRole('listitem').first()).toContainText('browser');
    await expect(
      sessions.getByRole('button', { name: /^Revoke the browser session/ }).first(),
    ).toBeVisible();

    // The OIDC disclosure fixture configures and links one real provider. The
    // account surface must report that live state and retain the link affordance
    // for the configured provider instead of rendering the old empty claim.
    await page.getByRole('tab', { name: 'Identities' }).click();
    const identities = page.locator('#account-identities');
    await expect(identities.getByRole('listitem').first()).toContainText('subject user');
    await expect(
      identities.getByRole('button', { name: 'Link another identity' }),
    ).toBeVisible();
  });

  test('saves profile labels, persists them, and refreshes the account menu', async ({ page }) => {
    const profile = page.locator('#account-profile');
    const name = profile.getByLabel('Display name', { exact: true });
    const originalName = await name.inputValue();
    // The sign-in email is not profile data: no editable email field exists.
    await expect(profile.locator('input[name="email"]:not([readonly])')).toHaveCount(0);
    try {
      await name.fill('Readable Account Name');
      await profile.getByRole('button', { name: 'Save profile' }).click();
      await expect(profile.getByRole('status')).toContainText('Profile saved.');
      await expect(page.getByRole('button', { name: 'Account: Readable Account Name', exact: true })).toBeVisible();
      await page.reload();
      await expect(name).toHaveValue('Readable Account Name');
    } finally {
      await name.fill(originalName);
      await profile.getByRole('button', { name: 'Save profile' }).click();
      await expect(profile.getByRole('status')).toContainText('Profile saved.');
    }
  });

  test('keeps factor and provider empty claims hidden while their reads are pending', async ({
    page,
  }) => {
    let release: (() => void) | undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    for (const path of ['/api/v1/auth/webauthn/credentials', '/api/v1/auth/methods']) {
      await page.route(
        (url) => url.pathname === path,
        async (route) => {
          await gate;
          await route.continue();
        },
      );
    }
    await page.reload({ waitUntil: 'domcontentloaded' });
    await page.getByRole('tab', { name: 'Sign-in factors' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'Loading passkeys' })).toBeVisible();
    await expect(page.locator('#account-factors')).not.toContainText('No passkey is enrolled');
    await page.getByRole('tab', { name: 'Identities' }).click();
    await expect(page.getByRole('status').filter({ hasText: 'Loading configured identity providers' })).toBeVisible();
    await expect(page.locator('#account-identities')).not.toContainText('none enabled');
    if (release === undefined) {
      throw new Error('the account-factor gate was not installed');
    }
    release();
    await expect(page.getByRole('status').filter({ hasText: 'Loading passkeys' })).toHaveCount(0);
  });

  test('asks for the credential you already have before an account change', async ({ page }) => {
    await page.getByRole('tab', { name: 'Sign-in factors' }).click();
    await page.getByRole('button', { name: 'Add a passkey' }).click();
    const dialog = page.getByRole('dialog');
    await expect(dialog.getByRole('heading', { name: 'Confirm it is you' })).toBeVisible();
    await expect(dialog).toContainText('The new passkey never authorises itself');
    // Escape is the platform's, and it must reach the caller rather than
    // leaving the page with an invisible open dialog.
    await page.keyboard.press('Escape');
    await expect(page.getByRole('dialog')).toBeHidden();
  });

  test('reports a refused proof honestly, and changes nothing', async ({ page }) => {
    // One attempt, against the real server: removing the authenticator is
    // proved by the PASSWORD, never by the code, so a wrong password is
    // refused and the factor stands. There is no per-account lockout to trip.
    await page.getByRole('tab', { name: 'Sign-in factors' }).click();
    await page.getByRole('button', { name: 'Remove the authenticator' }).click();
    const dialog = page.getByRole('dialog');
    await dialog.getByLabel('Password').fill(`${ADMIN.password}-wrong`);
    await dialog.getByRole('button', { name: 'Confirm' }).click();

    const inlineAlert = page
      .locator('#content')
      .getByRole('alert')
      .filter({ hasText: 'did not authorise the change' });
    await expect(inlineAlert).toContainText('did not authorise the change');
    // The toast node is presentational; the announcement lives in the
    // app-level visually-hidden assertive region, so both halves are pinned.
    const toast = page.locator('.toast').filter({ hasText: 'did not authorise the change' });
    await expect(toast).toBeInViewport();
    await expect(
      page
        .locator('.visually-hidden[role="alert"]')
        .filter({ hasText: 'did not authorise the change' }),
    ).toContainText('did not authorise the change');
    // Never presented as a bare "wrong password": a 401 here is either a
    // refused proof or an ended session, and the sentence covers both without
    // guessing which.
    await expect(inlineAlert).toContainText('or this session has ended');
  });

  test('keeps the theme choice explicit and local', async ({ page }) => {
    await page.getByRole('tab', { name: 'Preferences' }).click();
    const theme = page.locator('#account-preferences').getByLabel('Theme');
    const headerToggle = page.getByRole('button', { name: /theme/i });
    await theme.selectOption('light');
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'light');
    // The choice is one piece of shared state: choosing it in Preferences moves
    // the header toggle in the same document, with no reload. Painting light
    // makes the toggle offer dark.
    await expect(headerToggle).toHaveAccessibleName('Switch to dark theme');
    await theme.selectOption('dark');
    await expect(headerToggle).toHaveAccessibleName('Switch to light theme');
    await page.reload();
    await expect(theme).toHaveValue('dark');
    await theme.selectOption('system');
    await expect(page.locator('html')).not.toHaveAttribute('data-theme', 'dark');
  });

  test('revokes a second browser session without killing the current one', async ({ browser, page }) => {
    // Selected before the reload below, so the reload lands back on the
    // Sessions tab where the fresh row is checked.
    await page.getByRole('tab', { name: 'Sessions' }).click();
    const context = await browser.newContext({ storageState: { cookies: [], origins: [] } });
    try {
      // The second browser session is the shared administrator's too, minted
      // with the shared passkey (multi-factor on its own, discoverable, so it
      // selects the account): it spends no TOTP step, so nothing here waits on
      // where the ledger stands.
      await withPasskeyPage(await context.newPage(), 'shared', async (second) => {
        await second.goto(`${BASE_URL}/login`);
        await second.getByRole('button', { name: 'Passkey', exact: true }).click();
        await expect(second.getByRole('list', { name: 'Breadcrumb' })).toBeVisible();
        const minted = zWhoAmI.parse(await (await second.request.get(`${BASE_URL}/api/v1/auth/whoami`)).json());
        expect(minted.principal.id).toBe(readSeed().principal);

        await page.reload();
        const row = page.locator('.session').filter({ hasText: minted.session.id });
        await expect(row).toBeVisible();
        const idEnding = `ID ending ${minted.session.id.slice(-6)}`;
        await row.getByRole('button', { name: new RegExp(idEnding) }).click();
        await expect(
          page.getByRole('status').filter({ hasText: new RegExp(`^Revoked the browser session .*${idEnding}`) }),
        ).toBeVisible();
        await expect(row).toHaveCount(0);

        const refused = await second.request.get(`${BASE_URL}/api/v1/auth/whoami`);
        expect(refused.status()).toBe(401);
        const current = await page.request.get(`${BASE_URL}/api/v1/auth/whoami`);
        expect(current.status()).toBe(200);
        zWhoAmI.parse(await current.json());
      });
    } finally {
      await context.close();
    }
  });

  for (const scheme of ['dark', 'light'] as const) {
    test(`meets the pinned assertion set on account & security (${scheme})`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme });
      try {
        // Add a passkey lives on the Sign-in factors tab, not the default
        // Profile one.
        await page.getByRole('tab', { name: 'Sign-in factors' }).click();
        const heading = page.getByRole('heading', { name: 'Account & security', level: 1 });
        // Hidden tab panels stay mounted: measure the visible one.
        const visible = page.locator('.tabpanel__section:not([hidden])');
        const well = visible.locator('.panel').first();
        const add = page.getByRole('button', { name: 'Add a passkey' });
        // Each factor is a settings row whose detail line is the mono
        // metadata; the tab renders no badge, so there is no badge radius here.
        const meta = visible.locator('.settings-row__detail').first();

        await expectPinnedAssertionSet(page, {
          flow: 'account',
          surface: 'settings',
          theme: scheme,
          text: [heading, meta, page.locator('.page__lede')],
          radii: [
            [well, 'container'],
            [add, 'control'],
          ],
          fonts: [
            [heading, 'ui'],
            [meta, 'mono'],
          ],
          colours: [
            [heading, 'color', '--tx'],
            [well, 'backgroundColor', '--bg-panel'],
            [well, 'borderTopColor', '--panel-line'],
          ],
          hairlines: [well],
          density: [],
        });
      } finally {
        await page.emulateMedia({ colorScheme: null });
      }
    });
  }

  /**
   * LAST except recovery codes: factor mutations advance the account session
   * generation. The refresh restores the shared suite state before the final
   * display-once drill.
   */
  test.describe('passkey mutation', () => {
    test.use({ passkeyCredential: 'empty' });

    test('reports the existing TOTP factor and enrols then removes an additional passkey', async ({ passkeyPage: page, browser }) => {
      // Its own account with its own authenticator: two proofs on the shared
      // administrator would leave that ledger a step ahead of the clock for the
      // next flow to wait out. The account spends four codes (enrol, sign-in,
      // two proofs); the proofs may each wait one boundary of the factor's own
      // period, which the tripled budget covers.
      test.slow();
      const account = await enrolledAccount(browser, 'passkey-drill', 'org');
      await signInAs(page, account);
      await page.goto('/settings?tab=factors');
      await expect(page.getByRole('heading', { name: 'Account & security', level: 1 })).toBeVisible();
      // The factor state is readable: the account has a confirmed
      // authenticator, and the panel reports it rather than disclaiming
      // knowledge.
      await expect(
        page.getByRole('button', { name: 'Remove the authenticator' }),
      ).toContainText('enrolled');
      await expect(page.getByRole('button', { name: 'enrol' })).toHaveCount(0);
      await expect(page.locator('.enrolment')).toHaveCount(0);

      // Both mutations are proved possession-first: the account holds a
      // confirmed authenticator, so the dialog asks for its code and the server
      // refuses a password. Each ceremony spends a fresh step from the ledger.
      const rows = page.locator('#account-factors .account-passkey');
      const before = await rows.count();
      await page.getByRole('button', { name: 'Add a passkey' }).click();
      const addProof = page.getByRole('dialog');
      await addProof.getByLabel('Authenticator code').fill(await account.ledger.next());
      await addProof.getByRole('button', { name: 'Confirm' }).click();
      await expect(rows).toHaveCount(before + 1);
      await expect(page.getByRole('status').filter({ hasText: 'Passkey enrolled' })).toBeVisible();

      const added = rows.last();
      await expect(added).toContainText('added');
      // The SPA's enrolment must carry the credProps residency report back:
      // without it the server records the passkey non-discoverable and it can
      // never sign in on its own.
      const { passkeys } = await browserApi(page, 'GET', '/api/v1/auth/webauthn/credentials', zPasskeyList);
      expect(passkeys).toHaveLength(before + 1);
      expect(passkeys.every((passkey) => passkey.discoverable)).toBe(true);
      await added.getByRole('button', { name: /Remove passkey/ }).click();
      const removeProof = page.getByRole('dialog');
      await removeProof.getByLabel('Authenticator code').fill(await account.ledger.next());
      await removeProof.getByRole('button', { name: 'Confirm' }).click();
      await expect(rows).toHaveCount(before);
      await expect(page.getByRole('status').filter({ hasText: 'Passkey removed' })).toBeVisible();
    });
  });

  /**
   * LAST in this file, and it must stay last.
   *
   * Regenerating the batch is an account-security mutation: it reissues the
   * acting session and deletes every other session this principal holds, the
   * suite's shared storage state included. The re-mint at the end is what
   * leaves the run as it was found; every later test builds its context from
   * that file.
   */
  test('replaces the recovery codes and shows them exactly once', async ({ passkeyPage: page }) => {
      await page.getByRole('tab', { name: 'Recovery' }).click();
      await page.getByRole('button', { name: 'Replace recovery codes' }).click();
      const proof = page.getByRole('dialog');
      await expect(proof).toContainText('never authorise their own regeneration');
      // The proof is a code from the authenticator where one stands, which it
      // does, and the ledger hands out a step nothing has spent.
      await proof.getByLabel('Authenticator code').fill(await nextTotpCode());
      await proof.getByRole('button', { name: 'Confirm' }).click();

      const codes = page.getByRole('dialog');
      await expect(codes.getByRole('heading', { name: 'Your new recovery codes' })).toBeVisible();
      await expect(codes).toContainText('Shown once');
      const listed = codes.getByRole('list', { name: 'Recovery codes' }).getByRole('listitem');
      expect(await listed.count()).toBeGreaterThan(0);
      const captured = await listed.allTextContents();

      await page.keyboard.press('Escape');
      await expect(codes).toBeVisible();
      await expect(codes.getByRole('alert')).toContainText('cannot be dismissed yet');

      // The dismiss is gated on the acknowledgement: these exist in exactly
      // this response and nowhere else, hashes afterwards.
      const done = codes.getByRole('button', { name: 'Done' });
      await expect(done).toBeDisabled();
      await codes.getByRole('checkbox').check();
      await done.click();
      await expect(page.getByRole('dialog')).toBeHidden();

      const status = page.locator('.notice').filter({ hasText: 'shown exactly once' });
      await expectStatusIsTextAndAria(page, status);

      await page.reload();
      for (const code of captured) {
        await expect(page.locator('body')).not.toContainText(code.trim());
      }
  });
});
