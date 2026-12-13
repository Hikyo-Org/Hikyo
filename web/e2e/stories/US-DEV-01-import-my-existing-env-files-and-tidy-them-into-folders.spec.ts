import { expect, test, type Cookie, type Locator, type Page } from '@playwright/test';
import { z } from 'zod';

import { readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { hikyo, newCliHome, removeCliHome, stopDeviceLogins, type CliHome, type CliResult } from './cli.ts';
import { blankProject, declareConfigKey, hikyoOk, said, scopeFor, signedInDeveloper } from './helpers-deva.ts';
import { story } from './story.ts';
import { removeSecretFiles, secretFile, type Project } from './tenant.ts';

const s = story('US-DEV-01');

const PEM = 'JWT_PRIVATE_KEY="-----BEGIN KEY-----\nabc\n-----END KEY-----"\n';
const zBundle = z.object({ keys: z.array(z.object({ name: z.string(), classification: z.string() })) });
const zPlan = /(dpl_[0-9a-f-]+)/;

let seed: StorySeed;
let home: CliHome;
let developer: Cookie[] = [];
// Setup for the known-gap criteria, computed in beforeAll so each runs alone.
let pem: CliResult;
let scaffoldedSecrets: z.infer<typeof zBundle>;
let emptyImport: CliResult;
let undeclaredImport: CliResult;
let changedImport: CliResult;
let overwriteImport: CliResult;
let noteImport: CliResult;
let coveredImport: CliResult;
let quoted: Project;
let cleanup: Project;
let web: Project;

const scope = (project: Project) => scopeFor(project);

/** definitions scaffold, plan and apply for a .env, so its keys are declared before the values import. */
async function declareFromDotenv(file: string, project: Project): Promise<void> {
  const scaffold = await hikyoOk(home, ['definitions', 'scaffold', '--from', file]);
  const bundle = secretFile(scaffold.stdout);
  const plan = await hikyoOk(home, ['definitions', 'plan', '--file', bundle, ...scope(project)]);
  const planId = zPlan.exec(plan.stdout)?.[1];
  if (planId === undefined) throw new Error(`no plan id in:\n${plan.stdout}`);
  await hikyoOk(home, ['definitions', 'apply', '--plan', planId, '--file', bundle, ...scope(project)]);
}

test.beforeAll(async ({ browser }) => {
  // Account enrolment and a second sign-in can each wait for the next TOTP step.
  test.setTimeout(240_000);
  seed = readStorySeed();
  home = newCliHome();
  const dev = await signedInDeveloper(browser, seed, home, 'dev01');
  developer = dev.session;
  const account = dev.account;

  // AC1: a multi-line double-quoted value, as a Doppler export writes a PEM key.
  pem = await hikyo(home, ['definitions', 'scaffold', '--from', secretFile(PEM)]);

  // AC6: the CLI's default classification for a credential-shaped key.
  const secrets = await hikyoOk(home, ['definitions', 'scaffold', '--from', secretFile('STRIPE_SECRET_KEY=sk_test_51HxYz0123456789\nHOST=db.internal\n')]);
  scaffoldedSecrets = zBundle.parse(JSON.parse(secrets.stdout));

  // AC10: an empty value in an otherwise ordinary file.
  const empty = await blankProject(account, seed.org);
  const emptyFile = secretFile('EMPTY_VALUE=\nHOST=db.internal\n');
  await declareFromDotenv(emptyFile, empty);
  emptyImport = await hikyo(home, ['values', 'import', '--from-dotenv', emptyFile, ...scope(empty)]);

  // AC5: a fresh project where no key has been declared.
  const fresh = await blankProject(account, seed.org);
  undeclaredImport = await hikyo(home, ['values', 'import', '--from-dotenv', secretFile('UNDECLARED_KEY=1\n'), ...scope(fresh)]);

  // AC4: PORT is already set to 3000; the file carries 4000.
  const changed = await blankProject(account, seed.org);
  await declareConfigKey(account, changed, 'PORT', { type: 'integer' }, '3000');
  const changedFile = secretFile('PORT=4000\n');
  changedImport = await hikyoOk(home, ['values', 'import', '--from-dotenv', changedFile, ...scope(changed)]);
  overwriteImport = await hikyo(home, ['values', 'import', '--from-dotenv', changedFile, '--overwrite', 'PORT', ...scope(changed)]);

  // AC8, AC12, AC13: a value with an inline comment, imported into a declared key.
  const note = await blankProject(account, seed.org);
  await declareConfigKey(account, note, 'LOG', { type: 'string' });
  noteImport = await hikyoOk(home, ['values', 'import', '--from-dotenv', secretFile('LOG=debug   # note\n'), ...scope(note)]);

  // AC14: an environment under an approval policy.
  const covered = await blankProject(account, seed.org);
  await declareConfigKey(account, covered, 'FRESH', { type: 'string' });
  await hikyoOk(home, ['approval', 'policy', 'create', '--min-approvals', '1', '--covers', covered.env, '--approver', `principal:${account.principal}`, '--allow-self-approval', ...scope(covered)]);
  coveredImport = await hikyo(home, ['values', 'import', '--from-dotenv', secretFile('FRESH=1\n'), ...scope(covered)]);

  // AC11: declared through scaffold, so the quoting is the only variable.
  quoted = await blankProject(account, seed.org);

  // AC7: keys at the catalogue root whose names share no project namespace.
  cleanup = await blankProject(account, seed.org);
  for (const name of ['AWS_REGION', 'AWS_ACCESS_KEY_ID', 'DB_HOST', 'DB_PORT', 'SMTP_HOST', 'SMTP_PASSWORD']) {
    await declareConfigKey(account, cleanup, name, { type: 'string' }, undefined, '');
  }

  // The web wizard's project: three environments, so a default target can be told from a chosen one.
  web = await blankProject(account, seed.org, ['qa', 'development']);
});

test.afterAll(() => {
  stopDeviceLogins();
  removeSecretFiles();
  if (home !== undefined) removeCliHome(home);
});

const matrixPath = (project: Project) => `/orgs/${project.org}/projects/${project.project}/matrix`;

/** Open the matrix import wizard on the .env journey and read `content` as the file. */
async function readDotenv(page: Page, content: string): Promise<Locator> {
  await page.context().addCookies(developer);
  await page.goto(matrixPath(web));
  await page.getByRole('button', { name: 'Import', exact: true }).click();
  const modal = page.getByRole('dialog');
  await modal.getByRole('button', { name: /\.env file/ }).click();
  await modal.getByLabel('Dotenv file').setInputFiles({ name: '.env', mimeType: 'text/plain', buffer: Buffer.from(content) });
  await expect(modal.getByText(/value read/)).toBeVisible();
  return modal;
}

/** Continue to the final review, importing only into staging and classifying the new key as config. */
async function reviewInStaging(modal: Locator): Promise<void> {
  await modal.getByRole('checkbox', { name: 'qa' }).uncheck();
  await modal.getByRole('checkbox', { name: 'development' }).uncheck();
  await modal.getByRole('button', { name: 'Review', exact: true }).click();
  await modal.getByRole('checkbox', { name: 'secret' }).uncheck();
  await modal.getByRole('button', { name: 'Review changes' }).click();
  await expect(modal.getByText(/1 to import, 1 new key declared/)).toBeVisible();
}

s.criterion('AC1', async () => {
  expect(pem.code, `issue #1794: ${said(pem)}`).toBe(0);
});

s.criterion('AC2', async ({ page }) => {
  const modal = await readDotenv(page, 'SMTP_HOST=smtp.example.test\n');
  await reviewInStaging(modal);
  await expect(modal, 'issue #1796: the review shows the key but not its value').toContainText('smtp.example.test', { timeout: 2_000 });
});

s.criterion('AC3', async ({ page }) => {
  const modal = await readDotenv(page, 'SMTP_HOST=smtp.example.test\n');
  await reviewInStaging(modal);
  await expect(modal.getByText('Import publishes values immediately.', { exact: false })).toBeVisible();
});

s.criterion('AC4', async () => {
  // Control: the changed value was reported, not written, and the CLI exited 0.
  expect(said(changedImport)).toContain('skipped');
  expect(overwriteImport.code, `issue #1796: ${said(overwriteImport)}`).toBe(0);
});

s.criterion('AC5', async () => {
  // Control: the import is refused.
  expect(undeclaredImport.code).not.toBe(0);
  expect(said(undeclaredImport), 'issue #1852: the refusal is a generic contract error').toMatch(/UNDECLARED_KEY|definitions scaffold|undeclared/i);
});

s.criterion('AC6', async () => {
  const stripe = scaffoldedSecrets.keys.find((key) => key.name === 'STRIPE_SECRET_KEY');
  expect(stripe, 'the scaffold lists the key').toBeDefined();
  expect(stripe?.classification, 'issue #1797: scaffold classifies a credential as config, the web wizard as secret').toBe('secret');
});

s.criterion('AC7', async ({ page }) => {
  await page.context().addCookies(developer);
  await page.goto(matrixPath(cleanup));
  await page.getByRole('button', { name: 'Cleanup', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: /Cleanup/ });
  // Names share no namespace, so the first segment is the folder and no segment is stripped.
  await expect(dialog.getByRole('combobox', { name: 'Folder for DB_HOST' })).toHaveValue('Db');
  await expect(dialog.getByRole('combobox', { name: 'Folder for AWS_REGION' })).toHaveValue('Aws');
  await expect(dialog.getByRole('combobox', { name: 'Folder for SMTP_PASSWORD' })).toHaveValue('Smtp');
});

s.criterion('AC8', async () => {
  expect(said(noteImport)).toMatch(/still plaintext on disk/);
});

s.criterion('AC9', async ({ page }) => {
  const modal = await readDotenv(page, 'SMTP_HOST=smtp.example.test\n');
  const targets = modal.getByRole('group', { name: 'Target environments' }).getByRole('checkbox', { checked: true });
  const preselected = await targets.count();
  expect(preselected, 'issue #1793: every environment is preselected as an import target').toBeLessThanOrEqual(1);
});

s.criterion('AC10', async () => {
  expect(emptyImport.code, `issue #1793: ${said(emptyImport)}`).toBe(0);
});

s.criterion('AC11', async () => {
  const file = secretFile('export EXPORTED=exported value\nDOUBLE="two words"\nSINGLE=\'a b "c"\'\nHASH="x#y"\nSPACED = padded\n');
  await declareFromDotenv(file, quoted);
  await hikyoOk(home, ['values', 'import', '--from-dotenv', file, ...scope(quoted)]);
  const listed = await hikyoOk(home, ['values', 'export', '--format', 'json', ...scope(quoted)]);
  const values = new Map(z.object({ items: z.array(z.object({ name: z.string(), value: z.string() })) }).parse(JSON.parse(listed.stdout)).items.map((item) => [item.name, item.value]));
  expect(Object.fromEntries(values)).toEqual({
    EXPORTED: 'exported value', DOUBLE: 'two words', SINGLE: 'a b "c"', HASH: 'x#y', SPACED: 'padded',
  });
});

s.criterion('AC12', async () => {
  expect(said(noteImport), 'issue #1795: `# note` is kept in the value and nobody is told').toMatch(/comment|quote it/i);
});

s.criterion('AC13', async () => {
  expect(said(noteImport), 'issue #1795: the CLI import never says it publishes live').toMatch(/\b(published|live|immediately)\b/i);
});

s.criterion('AC14', async () => {
  // Control: the import is refused; the gap is that the refusal does not say why.
  expect(coveredImport.code).not.toBe(0);
  expect(said(coveredImport), 'issue #1777: an approval-covered environment refuses with a generic message').toMatch(/approval/i);
});

s.criterion('AC16', async ({ page }) => {
  const modal = await readDotenv(page, 'REMINDER_HOST=reminder.example.test\n');
  await modal.getByRole('checkbox', { name: 'qa' }).uncheck();
  await modal.getByRole('checkbox', { name: 'development' }).uncheck();
  await modal.getByRole('button', { name: 'Review', exact: true }).click();
  await modal.getByRole('checkbox', { name: 'secret' }).uncheck();
  await modal.getByRole('button', { name: 'Review changes' }).click();
  await modal.getByRole('button', { name: 'Import', exact: true }).click();
  await expect(modal.getByRole('list', { name: 'Import results' })).toContainText('imported 1');
  await expect(modal, 'issue #1793: the result step has no plaintext-file reminder').toContainText(/plaintext/i, { timeout: 2_000 });
});
