import { expect } from '@playwright/test';
import { criterion, test } from './story.ts';
import { z } from 'zod';

import { readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { hikyo, newCliHome, removeCliHome, stopDeviceLogins, type CliHome, type CliResult } from './cli.ts';
import { apiAs, declareKey, hikyoOk, said, scopeFor, signedInDeveloper, type Developer } from './helpers-deva.ts';
import { publishedProject, type Project, setupValue, zCliResult, zProject } from './tenant.ts';

const zId = z.object({ id: z.string() });
const zAny = z.looseObject({});

let seed: StorySeed;
let home: CliHome;
let developer: Developer;
let target: Project;
// Each CLI criterion's setup runs in beforeAll, so it reaches its assertion alone.
let exported: CliResult;
let renamed: CliResult;
let envDeleted: CliResult;

/** The project and no environment: the scope of key and project verbs. */
const projectScope = () => ['--instance', 'stories', '--org', target.org, '--project', target.project];

test.beforeAll(async ({ browser, setupOnce }) => {
  // Account enrolment and a second sign-in can each wait for the next TOTP step.
  test.setTimeout(150_000);
  seed = readStorySeed();
  home = newCliHome();
  developer = await signedInDeveloper(setupOnce, browser, seed, home, 'dev11');
  const account = developer.account;
  const api = apiAs(account);
  const setup = await setupValue(setupOnce, 'us-dev-11', z.object({ target: zProject, exported: zCliResult, renamed: zCliResult, envDeleted: zCliResult }), async () => {
    target = await publishedProject(account, seed.org);

    // AC1: retire a key, then take the environment's values the way delivery does.
    const retired = await declareKey(account, target, 'OLD_FLAG', { type: 'string' }, 'on');
    await hikyoOk(home, ['key', 'update', retired, '--deprecated', '--deprecation-note', 'use NEW_FLAG', ...projectScope()]);
    exported = await hikyoOk(home, ['values', 'export', '--format', 'json', ...scopeFor(target)]);
    if (!exported.stdout.includes('OLD_FLAG')) throw new Error(`setup: the deprecated key is no longer delivered:\n${exported.stdout}`);

    // AC2: rename a key that is published, which any consumer reads by its old name.
    const renaming = await declareKey(account, target, 'OLD_URL', { type: 'string' }, 'redis://old');
    renamed = await hikyo(home, ['key', 'rename', renaming, '--name', 'NEW_URL', ...projectScope()]);

    // AC5: an environment that holds a value and a revision.
    const qa = await api('POST', `${target.path}/environments`, zId, { name: 'qa' });
    await declareKey(account, { ...target, env: qa.id }, 'QA_ONLY', { type: 'string' }, 'qa-value');
    envDeleted = await hikyo(home, ['env', 'delete', qa.id, ...projectScope()]);

    return { target, exported, renamed, envDeleted };
  });
  ({ target, exported, renamed, envDeleted } = setup);});

test.afterAll(() => {
  stopDeviceLogins();
  if (home !== undefined) removeCliHome(home);
});

criterion('US-DEV-11/AC4', async () => {
  const legacy = await apiAs(developer.account)('POST', `/api/v1/orgs/${target.org}/projects`, z.object({ id: z.string(), name: z.string() }), { name: `legacy-${Date.now().toString(36)}` });
  const base = ['project', 'delete', legacy.id, '--instance', 'stories', '--org', target.org];
  // The project is readable until it is deleted; the API answers 404 afterwards.
  const exists = () => apiAs(developer.account)('GET', `/api/v1/orgs/${target.org}/projects/${legacy.id}`, zAny).then(() => true, () => false);

  const bare = await hikyo(home, base);
  expect(bare.code).not.toBe(0);
  expect(bare.stderr).toMatch(/irreversible/i);
  expect(bare.stderr).toMatch(/shreds the project key/i);
  expect(bare.stderr).toContain('--confirm');

  const wrong = await hikyo(home, [...base, '--confirm', 'not-this-project']);
  expect(wrong.code).not.toBe(0);
  expect(await exists(), 'a wrong name deletes nothing').toBe(true);

  const named = await hikyo(home, [...base, '--confirm', legacy.name]);
  expect(named.code, named.stderr).toBe(0);
  expect(await exists()).toBe(false);
});

criterion('US-DEV-11/AC6', async ({ page }) => {
  await page.context().addCookies(developer.session);
  await page.goto(`/orgs/${target.org}/projects/${target.project}/matrix`);
  await page.getByRole('link', { name: 'Declaration of OLD_FLAG' }).click();
  await expect(page.getByText('deprecated: use NEW_FLAG')).toBeVisible();
});

criterion('US-DEV-11/AC7', async ({ page }) => {
  await page.context().addCookies(developer.session);
  await page.goto(`/orgs/${target.org}/projects/${target.project}/matrix`);
  const row = page.getByRole('row').filter({ has: page.getByRole('link', { name: 'Declaration of OLD_FLAG' }) });
  await expect(row.getByText('Deprecated')).toBeVisible();
});

criterion('US-DEV-11/AC1', async () => {
  expect(said(exported), 'deprecation is shown where values are delivered').toMatch(/deprecat/i);
});

criterion('US-DEV-11/AC2', async () => {
  // Named targets are covered by the CLI test TestKeyRenameListsTargets.
  expect(renamed.code, said(renamed)).toBe(0);
  expect(said(renamed), 'rename says which adapter and operator targets read the old name; this story has none').toMatch(/no adapter target holding this key/i);
});

criterion('US-DEV-11/AC5', async () => {
  // Refused without a typed confirmation, and the refusal says what would be lost.
  expect(envDeleted.code === 0 ? 'deleted with no confirmation' : said(envDeleted), 'the refusal names what would be lost').toMatch(/confirm[\s\S]*(values|history)|(values|history)[\s\S]*confirm/i);
});
