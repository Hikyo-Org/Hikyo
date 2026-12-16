import { readFileSync } from 'node:fs';

import { expect, type Cookie, type Page } from '@playwright/test';
import { criterion, test } from './story.ts';
import { z } from 'zod';

import { readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { hikyo, newCliHome, removeCliHome, stopDeviceLogins, type CliHome, type CliResult } from './cli.ts';
import { apiAs, blankProject, declareKey, hikyoOk, said, scopeFor, signedInDeveloper } from './helpers-deva.ts';
import { signInOnce, storyAccount, removeSecretFiles, secretFile, type Project, setupValue, zCliResult, zProject } from './tenant.ts';

const VALUES_DOC = new URL('../../../docs/site/src/content/docs/docs/values-and-secrets.mdx', import.meta.url);

let seed: StorySeed;
let home: CliHome;
let developer: Cookie[] = [];
// A member who holds the `publisher` template (read, edit, publish) but not `definitions-edit`.
let publisher: Cookie[] = [];
// The matrix project for the New key form; it declares DATABASE_URL so a near-miss can be typed.
let matrix: Project;
// AC2: what a developer can read about declarations: the CLI's own help for `key`, then the values guide.
let declarationGuidance = '';
// AC3: an integer key PORT; `abc` is staged against it.
let portProject: Project;
let invalid: CliResult;
// AC4: NEEDED is required in its environment and a staged clear would leave it absent.
let required: Project;
// AC5: the key `key reclassify` tightens.
let secretable: Project;
let secretableKey = '';
// AC8: a key an ordinary update tries to turn into a secret.
let ordinaryKey = '';

const scope = (project: Project) => scopeFor(project);
const version = (output: string) => /pcv_[0-9a-f-]+/.exec(output)?.[0] ?? '';

test.beforeAll(async ({ browser, setupOnce }) => {
  // Account enrolment and a second sign-in can each wait for the next TOTP step.
  test.setTimeout(240_000);
  seed = readStorySeed();
  home = newCliHome();
  const dev = await signedInDeveloper(setupOnce, browser, seed, home, 'dev09');
  developer = dev.session;
  const call = apiAs(dev.account);
  const member = await storyAccount(setupOnce, browser, 'member09', 'org', false);

  const setup = await setupValue(setupOnce, 'us-dev-09', z.object({ matrix: zProject, declarationGuidance: z.string(), portProject: zProject, invalid: zCliResult, required: zProject, secretable: zProject, secretableKey: z.string(), ordinaryKey: z.string() }), async () => {
    matrix = await blankProject(dev.account, seed.org);
    await declareKey(dev.account, matrix, 'DATABASE_URL', { type: 'string' }, 'postgres://db/app');

    const keyHelp = await hikyoOk(home, ['key', '--help']);
    if (!said(keyHelp).includes('key create')) throw new Error(`setup: key --help no longer lists key create:\n${said(keyHelp)}`);
    declarationGuidance = `${said(keyHelp)}\n${readFileSync(VALUES_DOC, 'utf8')}`;

    portProject = await blankProject(dev.account, seed.org);
    await declareKey(dev.account, portProject, 'PORT', { type: 'integer' }, '3000');
    invalid = await hikyo(home, ['values', 'set', 'PORT', '--value-file', secretFile('abc'), ...scope(portProject)]);

    required = await blankProject(dev.account, seed.org);
    const needed = await declareKey(dev.account, required, 'NEEDED', { type: 'string' }, 'present');
    await hikyoOk(home, ['key', 'declare', needed, '--declaration', '{"rule":{"type":"string"}}', '--required-in', required.env, ...scope(required)]);

    secretable = await blankProject(dev.account, seed.org);
    secretableKey = await declareKey(dev.account, secretable, 'API_TOKEN', { type: 'string' }, 'abc');
    ordinaryKey = await declareKey(dev.account, secretable, 'PLAIN_NAME', { type: 'string' }, 'abc');
    // AC7: a member who may publish but not declare.
    await call('POST', `${matrix.path}/grants/template`, z.object({}).passthrough(), { principal: member.principal, template: 'publisher' });

    return { matrix, declarationGuidance, portProject, invalid, required, secretable, secretableKey, ordinaryKey };
  });
  ({ matrix, declarationGuidance, portProject, invalid, required, secretable, secretableKey, ordinaryKey } = setup);
  // The member is signed in on the web (the CLI is not needed).
  const context = await browser.newContext();
  try {
    await signInOnce(await context.newPage(), member);
    publisher = await context.cookies();
  } finally {
    await context.close();
  }
});

test.afterAll(() => {
  stopDeviceLogins();
  removeSecretFiles();
  if (home !== undefined) removeCliHome(home);
});

const openNewKey = async (page: Page, cookies: Cookie[]) => {
  await page.context().addCookies(cookies);
  await page.goto(`/orgs/${matrix.org}/projects/${matrix.project}/matrix`);
  await page.getByRole('button', { name: 'New key' }).click();
  return page.getByRole('dialog', { name: 'New key' });
};

criterion('US-DEV-09/AC4', async () => {
  const cleared = await hikyoOk(home, ['values', 'set', 'NEEDED', '--clear', ...scope(required)]);
  const publish = await hikyo(home, ['values', 'publish', '--versions', version(cleared.stdout), ...scope(required)]);
  expect(publish.code).not.toBe(0);
  expect(said(publish)).toContain('NEEDED');
  expect(said(publish)).toContain(required.env);
});

criterion('US-DEV-09/AC5', async () => {
  const reclassified = await hikyoOk(home, ['key', 'reclassify', secretableKey, '--classification', 'secret', ...scope(secretable)]);
  expect(said(reclassified)).toContain('Tightening cannot un-disclose');
});

criterion('US-DEV-09/AC8', async () => {
  // Classification is written only by the reclassification ceremony: an ordinary update has no such flag and changes nothing.
  const update = await hikyo(home, ['key', 'update', ordinaryKey, '--classification', 'secret', ...scope(secretable)]);
  expect(update.code, said(update)).not.toBe(0);
  const shown = await hikyoOk(home, ['key', 'show', ordinaryKey, '-o', 'json', ...scope(secretable)]);
  expect(shown.stdout).toMatch(/"classification":\s*"config"/);
});

criterion('US-DEV-09/AC6', async ({ page }) => {
  const dialog = await openNewKey(page, developer);
  await dialog.getByLabel('Group').fill('app');
  await dialog.getByLabel('Key name').fill('DATABSE_URL');
  await expect(dialog.getByText('Similar to existing key DATABASE_URL. Continue if this is intentional.')).toBeVisible();
});

criterion('US-DEV-09/AC7', async ({ page }) => {
  const matrixPath = `/orgs/${matrix.org}/projects/${matrix.project}/matrix`;
  // The grid has rendered its rows, so an absent button below is a decision the page made, not a page still loading.
  const loaded = page.getByRole('button', { name: /DATABASE_URL in staging:/ });
  await page.context().addCookies(developer);
  await page.goto(matrixPath);
  await expect(loaded).toBeVisible();
  await expect(page.getByRole('button', { name: 'New key' }), 'control: an admin is offered New key').toBeVisible();
  await page.context().clearCookies();
  await page.context().addCookies(publisher);
  await page.goto(matrixPath);
  await expect(loaded).toBeVisible();
  await expect(page.getByRole('button', { name: 'New key' })).toHaveCount(0);
});

// #1804: the New key form keeps Type=string for a value like 42; only the import wizard suggests a type.
criterion('US-DEV-09/AC1', async ({ page }) => {
  const dialog = await openNewKey(page, developer);
  await dialog.getByLabel('Group').fill('app');
  await dialog.getByLabel('Key name').fill('RETRY_LIMIT');
  await dialog.getByLabel('First value (optional)').fill('42');
  await expect(dialog.getByLabel('Type'), 'known gap #1804: the form does not suggest a type from the example value').toHaveValue('integer', { timeout: 2_000 });
});

criterion('US-DEV-09/AC2', async () => {
  // The criterion's common types: string, integer, URL and JSON object.
  for (const type of ['string', 'integer', 'url', 'json']) {
    expect(declarationGuidance, `neither \`key --help\` nor the values guide gives a minimal ${type} declaration`).toMatch(new RegExp(`"type"\\s*:\\s*"${type}"`));
  }
});

criterion('US-DEV-09/AC3', async () => {
  expect(invalid.code, 'known gap #1799: staging PORT=abc against an integer rule is accepted').not.toBe(0);
});
