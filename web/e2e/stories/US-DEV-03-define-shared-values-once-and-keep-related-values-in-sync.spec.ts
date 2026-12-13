import { expect, test } from '@playwright/test';
import { z } from 'zod';

import { enrolledAccount, signInAs, type EnrolledAccount } from '../fixtures/accounts.ts';
import { fixtureApiCall } from '../fixtures/api.ts';
import { readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { hikyo, newCliHome, startDeviceLogin, type CliHome, type CliResult } from './cli.ts';
import { story } from './story.ts';
import { publishedProject, secretFile, type Project } from './tenant.ts';

const s = story('US-DEV-03');
const zId = z.object({ id: z.string() });
const KEY = 'API_HOST';

let seed: StorySeed;
let home: CliHome;
let developer: EnrolledAccount;
let target: Project;
let envs = { staging: '', qa: '', production: '' };
let byName: CliResult;

test.describe.configure({ mode: 'serial' });

const api = <T>(method: string, path: string, schema: z.ZodType<T>, body?: Record<string, unknown>) =>
  fixtureApiCall(developer.bearer, method, path, schema, body);

/** Name the target the way a developer's shell would: flags, not a context. */
const scope = (env: string) => ['--instance', 'stories', '--org', target.org, '--project', target.project, '--env', env];

test.beforeAll(async ({ browser }) => {
  seed = readStorySeed();
  home = newCliHome();
  developer = await enrolledAccount(browser, 'dev', 'org-admin', true, seed.org);
  target = await publishedProject(developer, seed.org);
  // staging is the project's first environment; add two more and a key to set in two of the three.
  envs = {
    staging: target.env,
    qa: (await api('POST', `${target.path}/environments`, zId, { name: 'qa' })).id,
    production: (await api('POST', `${target.path}/environments`, zId, { name: 'production' })).id,
  };
  await api('POST', `${target.path}/keys`, zId, { name: KEY, classification: 'config', folder_path: 'app', declaration: { rule: { type: 'string' } } });

  // The developer signs the CLI in by approving a device code, as in US-CLI-01.
  const page = await (await browser.newContext()).newPage();
  const login = await startDeviceLogin(home, seed.origin);
  await signInAs(page, developer);
  await page.goto('/login/cli?device=1');
  await page.getByLabel('Device code').fill(login.userCode);
  await page.getByRole('button', { name: 'Continue' }).click();
  await page.getByRole('button', { name: 'Authorize sign-in', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Sign-in approved' })).toBeVisible();
  const done = await login.finished;
  expect(done.code, done.stdout).toBe(0);
  await page.close();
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
  expect(listed.stdout).not.toMatch(new RegExp(`${KEY}[^}]*"value":\\s*""`));
  // Setup for AC8: the same read by environment name, which the docs use.
  byName = await hikyo(home, ['values', 'list', ...scope('staging')]);
});

s.criterion('AC8', async () => {
  expect(byName.code, 'issue #1776: the CLI refuses an environment name that the ID satisfies').toBe(0);
});
