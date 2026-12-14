import { expect } from '@playwright/test';
import { criterion, test } from '@dunky13/assero-playwright';
import { z } from 'zod';

import type { EnrolledAccount } from '../fixtures/accounts.ts';
import { fixtureApiCall } from '../fixtures/api.ts';
import { readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { approve, hikyo, newCliHome, removeCliHome, startDeviceLogin, stopDeviceLogins, type CliHome, type CliResult } from './cli.ts';
import { setupValue, signInOnce, storyAccount, publishedProject, removeSecretFiles, secretFile, zProject, type Project } from './tenant.ts';

const zId = z.object({ id: z.string() });
const KEY = 'API_HOST';
const REF_KEY = 'API_URL';
const zValues = z.object({ items: z.array(z.object({ name: z.string(), set: z.boolean(), value: z.string().optional() })) });

let seed: StorySeed;
let home: CliHome;
let developer: EnrolledAccount;
let target: Project;
let envs = { staging: '', qa: '', production: '' };
// Setup for the known-gap criterion AC8, computed in beforeAll so it runs alone.
let byName: CliResult;
// What the web form said after saving a first value that looks like a reference (AC6), captured in beforeAll with
// the session it signed in with: a second sign-in would wait for the account's next TOTP step.
let referenceSaved = '';

const api = <T>(method: string, path: string, schema: z.ZodType<T>, body?: Record<string, unknown>) =>
  fixtureApiCall(developer.bearer, method, path, schema, body);

/** Name the target the way a developer's shell would: flags, not a context. */
const scope = (env: string) => ['--instance', 'stories', '--org', target.org, '--project', target.project, '--env', env];

test.beforeAll(async ({ browser, setupOnce }) => {
  // Account enrolment and a second sign-in can each wait for the next TOTP step.
  test.setTimeout(120_000);
  seed = readStorySeed();
  home = newCliHome();
  developer = await storyAccount(setupOnce, browser, 'dev03', 'org-admin', true);
  // The project, its keys and the web form's answer are built once per run: a restarted worker reads them back.
  const setup = await setupValue(setupOnce, 'us-dev-03', z.object({
    target: zProject, envs: z.object({ staging: z.string(), qa: z.string(), production: z.string() }), referenceSaved: z.string(),
  }), async () => {
    target = await publishedProject(developer, seed.org);
    // staging is the project's first environment; add two more and a key to set in two of the three.
    const made = {
      staging: target.env,
      qa: (await api('POST', `${target.path}/environments`, zId, { name: 'qa' })).id,
      production: (await api('POST', `${target.path}/environments`, zId, { name: 'production' })).id,
    };
    await api('POST', `${target.path}/keys`, zId, { name: KEY, classification: 'config', folder_path: 'app', declaration: { rule: { type: 'string' } } });
    const context = await browser.newContext();
    try {
      const page = await context.newPage();
      await signInOnce(page, developer);
      // AC6: the New key form with a first value that looks like a reference. The control (the key was declared) must hold.
      await page.goto(`/orgs/${target.org}/projects/${target.project}/matrix`);
      await page.getByRole('button', { name: 'New key' }).click();
      const dialog = page.getByRole('dialog', { name: 'New key' });
      await dialog.getByLabel('Group').fill('app');
      await dialog.getByLabel('Key name').fill(REF_KEY);
      await dialog.getByLabel('First value (optional)').fill('${API_HOST}/v1');
      await dialog.getByLabel('staging').check();
      await dialog.getByRole('button', { name: 'Declare', exact: true }).click();
      await expect(page.getByText(REF_KEY, { exact: true }).first(), 'setup: the key was declared').toBeVisible();
      // The dialog closes before the opening value is staged: wait for the notice, which counts only server-accepted drafts.
      await expect(page.getByRole('status').filter({ hasText: `Declared ${REF_KEY} with a draft value in` }), 'setup: the opening value was saved').toBeVisible();
      return { target, envs: made, referenceSaved: await page.locator('body').innerText() };
    } finally {
      await context.close();
    }
  });
  ({ target, envs, referenceSaved } = setup);

  // The developer signs the CLI in by approving a device code, as in US-CLI-01. The session resumes without a new TOTP code.
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    await signInOnce(page, developer);
    await approve(page, await startDeviceLogin(home, seed.origin));
  } finally {
    await context.close();
  }

  // AC8: the same read by environment name, which the docs use. The control by ID must work, or the gap proves nothing.
  const byId = await hikyo(home, ['values', 'list', ...scope(envs.staging)]);
  expect(byId.code, byId.stderr).toBe(0);
  byName = await hikyo(home, ['values', 'list', ...scope('staging')]);

});

test.afterAll(() => {
  stopDeviceLogins();
  removeSecretFiles();
  if (home !== undefined) removeCliHome(home);
});

criterion('US-DEV-03/AC1', async () => {
  const value = secretFile('api.internal');
  const declared = await hikyo(home, ['values', 'declare', KEY, '--envs', `${envs.staging},${envs.qa}`, '--value-file', value, ...scope(envs.staging)]);
  expect(declared.code, declared.stderr).toBe(0);
  for (const env of [envs.staging, envs.qa]) {
    const listed = await hikyo(home, ['values', 'list', '-o', 'json', ...scope(env)]);
    expect(listed.code, listed.stderr).toBe(0);
    expect(listed.stdout).toContain('api.internal');
  }
});

criterion('US-DEV-03/AC4', async () => {
  const listed = await hikyo(home, ['values', 'list', '-o', 'json', ...scope(envs.production)]);
  expect(listed.code, listed.stderr).toBe(0);
  expect(listed.stdout).not.toContain('api.internal');
  const cell = zValues.parse(JSON.parse(listed.stdout)).items.find((item) => item.name === KEY);
  expect(cell?.set).toBe(false);
  expect(cell?.value).toBeUndefined();
});

// #1804 is a web-form gap: the New key form saves a `${...}` first value without saying references are literal.
criterion('US-DEV-03/AC6', async () => {
  expect(referenceSaved, 'known gap #1804: saving a ${...} value says nothing about references being literal').toMatch(/literal|not expanded/i);
});

criterion('US-DEV-03/AC8', async () => {
  expect(byName.code, 'known gap #1776: the CLI refuses an environment name that the ID satisfies').toBe(0);
});
