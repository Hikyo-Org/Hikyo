import { expect, test } from '@playwright/test';
import { z } from 'zod';

import { enrolledAccount, signInAs, type EnrolledAccount } from '../fixtures/accounts.ts';
import { readStorySeed, STORIES_STORAGE_STATE, type StorySeed } from '../fixtures/instance.ts';
import { hikyo, newCliHome, removeCliHome, startDeviceLogin, stopDeviceLogins, storedToken, type CliHome, type DeviceLogin } from './cli.ts';
import { story } from './story.ts';

const s = story('US-CLI-01');
const zWhoami = z.object({ principal: z.object({ id: z.string() }) });

// Specs are loaded by `--list` before any instance exists: touch the seed only in hooks.
let seed: StorySeed;
let home: CliHome;
let developer: EnrolledAccount;
let login: DeviceLogin;
let token = '';

test.describe.configure({ mode: 'serial' });

test.beforeAll(async ({ browser }) => {
  seed = readStorySeed();
  home = newCliHome();
  developer = await enrolledAccount(browser, 'dev', 'org', false, { org: seed.org, storageState: STORIES_STORAGE_STATE });
});

test.afterAll(() => {
  stopDeviceLogins();
  if (home !== undefined) removeCliHome(home);
});

s.criterion('AC1', async () => {
  login = await startDeviceLogin(home, seed.origin);
  expect(login.userCode).toMatch(/^[0-9A-Z]{8}$/);
});

s.criterion('AC2', async ({ page }) => {
  await signInAs(page, developer);
  await page.goto('/login/cli?device=1');
  await page.getByLabel('Device code').fill(login.userCode);
  await page.getByRole('button', { name: 'Continue' }).click();
  await page.getByRole('button', { name: 'Authorize sign-in', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Sign-in approved' })).toBeVisible();
  const done = await login.finished;
  expect(done.code, done.stdout).toBe(0);
  expect(done.stdout).toContain('logged in to');
  token = storedToken(home, 'stories');
});

s.criterion('AC3', async () => {
  const who = await hikyo(home, ['whoami', '-o', 'json']);
  expect(who.code, who.stderr).toBe(0);
  expect(zWhoami.parse(JSON.parse(who.stdout)).principal.id).toBe(developer.principal);
});

s.criterion('AC4', async () => {
  const out = await hikyo(home, ['logout']);
  expect(out.code, out.stderr).toBe(0);
  const old = await fetch(`${seed.origin}/api/v1/auth/whoami`, { headers: { Authorization: `Bearer ${token}` } });
  expect(old.status).toBe(401);
});
