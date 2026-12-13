import { expect, test } from '@playwright/test';
import { z } from 'zod';

import { enrolledAccount, signInAs, type EnrolledAccount } from '../fixtures/accounts.ts';
import { fixtureApiCall } from '../fixtures/api.ts';
import { readStorySeed, STORIES_STORAGE_STATE, type StorySeed } from '../fixtures/instance.ts';
import { hikyo, newCliHome, removeCliHome, startDeviceLogin, stopDeviceLogins, type CliHome, type CliResult } from './cli.ts';
import { story } from './story.ts';
import { publishedProject, removeSecretFiles, secretFile, type Project } from './tenant.ts';

const s = story('US-DEV-03');
const zId = z.object({ id: z.string() });
const KEY = 'API_HOST';
const REF_KEY = 'API_URL';
const zValues = z.object({ items: z.array(z.object({ name: z.string(), set: z.boolean(), value: z.string().optional() })) });

let seed: StorySeed;
let home: CliHome;
let developer: EnrolledAccount;
let target: Project;
let envs = { staging: '', qa: '', production: '' };
// Setup for the known-gap criteria (AC6, AC8), computed in beforeAll so each runs alone.
let byName: CliResult;
let referenceSave = '';

test.describe.configure({ mode: 'serial' });

const api = <T>(method: string, path: string, schema: z.ZodType<T>, body?: Record<string, unknown>) =>
  fixtureApiCall(developer.bearer, method, path, schema, body);

/** Name the target the way a developer's shell would: flags, not a context. */
const scope = (env: string) => ['--instance', 'stories', '--org', target.org, '--project', target.project, '--env', env];

test.beforeAll(async ({ browser }) => {
  // Account enrolment and a second sign-in can each wait for the next TOTP step.
  test.setTimeout(120_000);
  seed = readStorySeed();
  home = newCliHome();
  developer = await enrolledAccount(browser, 'dev', 'org-admin', true, { org: seed.org, storageState: STORIES_STORAGE_STATE });
  target = await publishedProject(developer, seed.org);
  // staging is the project's first environment; add two more and a key to set in two of the three.
  envs = {
    staging: target.env,
    qa: (await api('POST', `${target.path}/environments`, zId, { name: 'qa' })).id,
    production: (await api('POST', `${target.path}/environments`, zId, { name: 'production' })).id,
  };
  await api('POST', `${target.path}/keys`, zId, { name: KEY, classification: 'config', folder_path: 'app', declaration: { rule: { type: 'string' } } });

  // The developer signs the CLI in by approving a device code, as in US-CLI-01.
  const context = await browser.newContext();
  const page = await context.newPage();
  // Sign in first: the account's next TOTP step can be up to 30 s away, longer than a device code waits.
  await signInAs(page, developer);
  const login = await startDeviceLogin(home, seed.origin);
  await page.goto('/login/cli?device=1');
  await page.getByLabel('Device code').fill(login.userCode);
  await page.getByRole('button', { name: 'Continue' }).click();
  await page.getByRole('button', { name: 'Authorize sign-in', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Sign-in approved' })).toBeVisible();
  const done = await login.finished;
  expect(done.code, done.stdout).toBe(0);
  await context.close();

  // AC8: the same read by environment name, which the docs use. The control by ID must work, or the gap proves nothing.
  const byId = await hikyo(home, ['values', 'list', ...scope(envs.staging)]);
  expect(byId.code, byId.stderr).toBe(0);
  byName = await hikyo(home, ['values', 'list', ...scope('staging')]);

  // AC6: save a value that looks like a reference and capture everything the CLI said.
  await api('POST', `${target.path}/keys`, zId, { name: REF_KEY, classification: 'config', folder_path: 'app', declaration: { rule: { type: 'string' } } });
  const saved = await hikyo(home, ['values', 'declare', REF_KEY, '--envs', envs.qa, '--value-file', secretFile('${API_HOST}/v1'), ...scope(envs.qa)]);
  expect(saved.code, saved.stderr).toBe(0);
  referenceSave = saved.stdout + saved.stderr;
});

test.afterAll(() => {
  stopDeviceLogins();
  removeSecretFiles();
  if (home !== undefined) removeCliHome(home);
});

s.criterion('AC1', async () => {
  const value = secretFile('api.internal');
  const declared = await hikyo(home, ['values', 'declare', KEY, '--envs', `${envs.staging},${envs.qa}`, '--value-file', value, ...scope(envs.staging)]);
  expect(declared.code, declared.stderr).toBe(0);
  for (const env of [envs.staging, envs.qa]) {
    const listed = await hikyo(home, ['values', 'list', '-o', 'json', ...scope(env)]);
    expect(listed.code, listed.stderr).toBe(0);
    expect(listed.stdout).toContain('api.internal');
  }
});

s.criterion('AC4', async () => {
  const listed = await hikyo(home, ['values', 'list', '-o', 'json', ...scope(envs.production)]);
  expect(listed.code, listed.stderr).toBe(0);
  expect(listed.stdout).not.toContain('api.internal');
  const cell = zValues.parse(JSON.parse(listed.stdout)).items.find((item) => item.name === KEY);
  expect(cell?.set).toBe(false);
  expect(cell?.value).toBeUndefined();
});

s.criterion('AC6', async () => {
  expect(referenceSave, 'issue #1804: saving a ${...} value says nothing about references being literal').toMatch(/literal|not expanded/i);
});

s.criterion('AC8', async () => {
  expect(byName.code, 'issue #1776: the CLI refuses an environment name that the ID satisfies').toBe(0);
});
