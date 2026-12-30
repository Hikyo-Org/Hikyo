import { expect, type Browser, type Cookie, type Locator } from '@playwright/test';
import { criterion, test } from './story.ts';
import { z } from 'zod';

import { readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { hikyo, newCliHome, removeCliHome, stopDeviceLogins, type CliHome, type CliResult } from './cli.ts';
import { blankProject, declareKey, hikyoOk, said, scopeFor, signedInDeveloper } from './helpers-deva.ts';
import { removeSecretFiles, secretFile, type Project, setupValue, zCliResult, zProject } from './tenant.ts';


const PEM = 'JWT_PRIVATE_KEY="-----BEGIN KEY-----\nabc\n-----END KEY-----"\n';
const zBundle = z.object({ keys: z.array(z.object({ name: z.string(), classification: z.string() })) });
const zPlan = /(dpl_[0-9a-f-]+)/;

let seed: StorySeed;
let home: CliHome;
let developer: Cookie[] = [];
// Setup for the known-gap criteria, computed in beforeAll so each runs alone.
let pem: CliResult;
/** What `values export` holds for the PEM key after declaring and importing it; the refusal text while the scaffold is refused (AC1). */
let pemExported = '';
let stripeClassification = '';
let emptyImport: CliResult;
let undeclaredImport: CliResult;
let changedImport: CliResult;
let noteImport: CliResult;
let coveredImport: CliResult;
// The CLI's own line for `values import --from-dotenv`, and what the web wizard showed (AC2, AC3, AC9, AC16, AC17).
let importHelpLine = '';
let wizardTargets = 0;
/** The environments of the wizard's project that hold the imported REMINDER_HOST afterwards (AC9). */
let importedTo: string[] = [];
let reviewText = '';
let resultText = '';
let quoted: Project;
let cleanup: Project;
let web: Project;

const scope = (project: Project) => scopeFor(project);
const zBundle = z.looseObject({
  keys: z.array(z.looseObject({ classification: z.string(), description: z.string().optional() })),
});
const zValues = z.object({ items: z.array(z.object({ name: z.string(), set: z.boolean() })) });

/** definitions scaffold, plan and apply for a .env, so its keys are declared before the values import. */
async function declareFromDotenv(file: string, project: Project): Promise<void> {
  const scaffold = await hikyoOk(home, ['definitions', 'scaffold', '--from', file]);
  // The review plan demands: classify every key and drop the unreviewed marker.
  const scaffolded = zBundle.parse(JSON.parse(scaffold.stdout));
  for (const key of scaffolded.keys) {
    key.classification = 'config';
    delete key.description;
  }
  const bundle = secretFile(JSON.stringify(scaffolded));
  const plan = await hikyoOk(home, ['definitions', 'plan', '--file', bundle, ...scope(project)]);
  const planId = zPlan.exec(plan.stdout)?.[1];
  if (planId === undefined) throw new Error(`no plan id in:\n${plan.stdout}`);
  await hikyoOk(home, ['definitions', 'apply', '--plan', planId, '--file', bundle, ...scope(project)]);
}

test.beforeAll(async ({ browser, setupOnce }) => {
  // Account enrolment and a second sign-in can each wait for the next TOTP step.
  test.setTimeout(240_000);
  seed = readStorySeed();
  home = newCliHome();
  const dev = await signedInDeveloper(setupOnce, browser, seed, home, 'dev01');
  developer = dev.session;
  const account = dev.account;

  const setup = await setupValue(setupOnce, 'us-dev-01', z.object({ pem: zCliResult, pemExported: z.string(), stripeClassification: z.string(), emptyImport: zCliResult, undeclaredImport: zCliResult, changedImport: zCliResult, noteImport: zCliResult, coveredImport: zCliResult, importHelpLine: z.string(), wizardTargets: z.number(), importedTo: z.array(z.string()), reviewText: z.string(), resultText: z.string(), quoted: zProject, cleanup: zProject, web: zProject }), async () => {
    // AC1: a multi-line double-quoted value, as a Doppler export writes a PEM key.
    const pemFile = secretFile(PEM);
    pem = await hikyo(home, ['definitions', 'scaffold', '--from', pemFile]);
    pemExported = said(pem);
    if (pem.code === 0) {
      // Fixed: carry the key through declare, import and export, so the newlines are checked where they matter.
      const pemProject = await blankProject(account, seed.org);
      await declareFromDotenv(pemFile, pemProject);
      await hikyoOk(home, ['values', 'import', '--from-dotenv', pemFile, ...scope(pemProject)]);
      pemExported = (await hikyoOk(home, ['values', 'export', '--format', 'json', ...scope(pemProject)])).stdout;
    }

    // AC6: the CLI's default classification for a credential-shaped key.
    const secrets = await hikyoOk(home, ['definitions', 'scaffold', '--from', secretFile('STRIPE_SECRET_KEY=sk_test_51HxYz0123456789\nHOST=db.internal\n')]);
    const stripe = zBundle.parse(JSON.parse(secrets.stdout)).keys.find((key) => key.name === 'STRIPE_SECRET_KEY');
    if (stripe === undefined) throw new Error(`setup: the scaffold does not list STRIPE_SECRET_KEY:\n${secrets.stdout}`);
    stripeClassification = stripe.classification;

    // AC10: an empty value in an otherwise ordinary file.
    const empty = await blankProject(account, seed.org);
    const emptyFile = secretFile('EMPTY_VALUE=\nHOST=db.internal\n');
    await declareFromDotenv(emptyFile, empty);
    emptyImport = await hikyo(home, ['values', 'import', '--from-dotenv', emptyFile, ...scope(empty)]);

    // AC5: a fresh project where no key has been declared.
    const fresh = await blankProject(account, seed.org);
    undeclaredImport = await hikyo(home, ['values', 'import', '--from-dotenv', secretFile('UNDECLARED_KEY=1\n'), ...scope(fresh)]);
    if (undeclaredImport.code === 0) throw new Error(`setup: importing an undeclared key was accepted:\n${said(undeclaredImport)}`);

    // AC4: PORT is already set to 3000; the file carries 4000.
    const changed = await blankProject(account, seed.org);
    await declareKey(account, changed, 'PORT', { type: 'integer' }, '3000');
    const changedFile = secretFile('PORT=4000\n');
    // Status-agnostic: a fix may report the conflict with a non-zero exit. The control below proves nothing was overwritten.
    changedImport = await hikyo(home, ['values', 'import', '--from-dotenv', changedFile, ...scope(changed)]);
    // Nothing was overwritten silently: the first import left the published value alone.
    const kept = await hikyoOk(home, ['values', 'export', '--format', 'json', ...scope(changed)]);
    if (!kept.stdout.includes('"value": "3000"')) throw new Error(`setup: the changed import altered PORT:\n${kept.stdout}`);

    // AC8, AC12, AC13: a value with an inline comment, imported into a declared key.
    const note = await blankProject(account, seed.org);
    await declareKey(account, note, 'LOG', { type: 'string' });
    noteImport = await hikyoOk(home, ['values', 'import', '--from-dotenv', secretFile('LOG=debug   # note\n'), ...scope(note)]);

    // AC14: an environment under an approval policy.
    const covered = await blankProject(account, seed.org);
    await declareKey(account, covered, 'FRESH', { type: 'string' });
    await hikyoOk(home, ['approval', 'policy', 'create', '--min-approvals', '1', '--covers', covered.env, '--approver', `principal:${account.principal}`, '--allow-self-approval', ...scope(covered)]);
    coveredImport = await hikyo(home, ['values', 'import', '--from-dotenv', secretFile('FRESH=1\n'), ...scope(covered)]);
    if (coveredImport.code === 0) throw new Error(`setup: importing into an approval-covered environment was accepted:\n${said(coveredImport)}`);

    // AC13: the CLI's own description of the import.
    const help = await hikyoOk(home, ['values', '--help']);
    const line = help.stdout.split('\n').find((text) => text.includes('--from-dotenv'));
    if (line === undefined) throw new Error(`setup: values --help has no --from-dotenv line:\n${help.stdout}`);
    importHelpLine = line;

    // AC11: declared through scaffold, so the quoting is the only variable.
    quoted = await blankProject(account, seed.org);

    // AC7: keys at the catalogue root whose names share no project namespace.
    cleanup = await blankProject(account, seed.org);
    for (const name of ['AWS_REGION', 'AWS_ACCESS_KEY_ID', 'DB_HOST', 'DB_PORT', 'SMTP_HOST', 'SMTP_PASSWORD']) {
      await declareKey(account, cleanup, name, { type: 'string' }, undefined, '');
    }

    // The web wizard's project: three environments, so a default target can be told from a chosen one.
    web = await blankProject(account, seed.org, ['qa', 'development']);
    await walkWizard(browser);
    // AC9's second half: where the import actually wrote. A failed read fails the setup, so absence is real.
    for (const env of ['staging', 'qa', 'development']) {
      const listed = await hikyoOk(home, ['values', 'list', '-o', 'json', ...scopeFor(web, env)]);
      const cell = zValues.parse(JSON.parse(listed.stdout)).items.find((item) => item.name === 'REMINDER_HOST');
      if (cell?.set === true) importedTo.push(env);
    }

    return { pem, pemExported, stripeClassification, emptyImport, undeclaredImport, changedImport, noteImport, coveredImport, importHelpLine, wizardTargets, importedTo, reviewText, resultText, quoted, cleanup, web };
  });
  ({ pem, pemExported, stripeClassification, emptyImport, undeclaredImport, changedImport, noteImport, coveredImport, importHelpLine, wizardTargets, importedTo, reviewText, resultText, quoted, cleanup, web } = setup);});

test.afterAll(() => {
  stopDeviceLogins();
  removeSecretFiles();
  if (home !== undefined) removeCliHome(home);
});

const matrixPath = (project: Project) => `/orgs/${project.org}/projects/${project.project}/matrix`;

/** Open the matrix import wizard on the .env journey in a browser signed in as the developer, and read `content` as the file. */
async function readDotenv(browser: Browser, content: string): Promise<{ modal: Locator; close: () => Promise<void> }> {
  const context = await browser.newContext();
  await context.addCookies(developer);
  const page = await context.newPage();
  await page.goto(matrixPath(web));
  await page.getByRole('button', { name: 'Import', exact: true }).click();
  const modal = page.getByRole('dialog');
  await modal.getByRole('button', { name: /\.env file/ }).click();
  await modal.getByLabel('Dotenv file').setInputFiles({ name: '.env', mimeType: 'text/plain', buffer: Buffer.from(content) });
  await expect(modal.getByText(/value read/)).toBeVisible();
  return { modal, close: () => context.close() };
}

/** Continue to the final review, importing only into staging and classifying the new key as config. */
async function reviewInStaging(modal: Locator): Promise<void> {
  await modal.getByRole('group', { name: 'Target environments' }).getByRole('checkbox', { name: 'staging', exact: true }).check();
  await modal.getByRole('button', { name: 'Review', exact: true }).click();
  await modal.getByRole('checkbox', { name: 'secret' }).uncheck();
  await modal.getByRole('button', { name: 'Review changes' }).click();
  await expect(modal.getByText(/1 to import, 1 new key declared/)).toBeVisible();
}

/** Walk the web wizard twice, as a person would, and keep what it showed: the review, then the result of an import. */
async function walkWizard(browser: Browser): Promise<void> {
  const review = await readDotenv(browser, 'SMTP_HOST =  "  smtp.example.test  "\n');
  try {
    wizardTargets = await review.modal.getByRole('group', { name: 'Target environments' }).getByRole('checkbox', { checked: true }).count();
    await reviewInStaging(review.modal);
    reviewText = await review.modal.innerText();
  } finally {
    await review.close();
  }
  const imported = await readDotenv(browser, 'REMINDER_HOST=reminder.example.test\n');
  try {
    await reviewInStaging(imported.modal);
    await imported.modal.getByRole('button', { name: 'Import', exact: true }).click();
    await expect(imported.modal.getByRole('list', { name: 'Import results' })).toContainText('imported 1');
    resultText = await imported.modal.innerText();
  } finally {
    await imported.close();
  }
}

criterion('US-DEV-01/AC3', async () => {
  expect(reviewText).toContain('Import publishes values immediately.');
});

criterion('US-DEV-01/AC7', async ({ page }) => {
  await page.context().addCookies(developer);
  await page.goto(matrixPath(cleanup));
  await page.getByRole('button', { name: 'Cleanup', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: /Cleanup/ });
  // Names share no namespace, so the first segment is the folder and no segment is stripped.
  await expect(dialog.getByRole('combobox', { name: 'Folder for DB_HOST' })).toHaveValue('Db');
  await expect(dialog.getByRole('combobox', { name: 'Folder for AWS_REGION' })).toHaveValue('Aws');
  await expect(dialog.getByRole('combobox', { name: 'Folder for SMTP_PASSWORD' })).toHaveValue('Smtp');
});

criterion('US-DEV-01/AC8', async () => {
  expect(said(noteImport)).toMatch(/still plaintext on disk/);
});

criterion('US-DEV-01/AC11', async () => {
  const file = secretFile('export EXPORTED=exported value\nDOUBLE="two words"\nSINGLE=\'a b "c"\'\nHASH="x#y"\n');
  await declareFromDotenv(file, quoted);
  await hikyoOk(home, ['values', 'import', '--from-dotenv', file, ...scope(quoted)]);
  const listed = await hikyoOk(home, ['values', 'export', '--format', 'json', ...scope(quoted)]);
  const values = new Map(z.object({ items: z.array(z.object({ name: z.string(), value: z.string() })) }).parse(JSON.parse(listed.stdout)).items.map((item) => [item.name, item.value]));
  expect(Object.fromEntries(values)).toEqual({
    EXPORTED: 'exported value', DOUBLE: 'two words', SINGLE: 'a b "c"', HASH: 'x#y',
  });
});

criterion('US-DEV-01/AC9', async () => {
  expect(wizardTargets, 'no environment is preselected as an import target').toBe(0);
  expect(importedTo, 'the import wrote only to the environment the user chose').toEqual(['staging']);
});

criterion('US-DEV-01/AC14', async () => {
  expect(said(coveredImport), 'the refusal names the approval policy').toMatch(/approval|approved/i);
});

criterion('US-DEV-01/AC16', async () => {
  expect(resultText, 'the result step reminds that the .env is still plaintext').toMatch(/plaintext/i);
});

criterion('US-DEV-01/AC1', async () => {
  // JSON escapes a newline as `\n`; the PEM must arrive as three lines, not be refused or flattened.
  expect(pemExported, 'the PEM value keeps its newlines').toContain('-----BEGIN KEY-----\\nabc\\n-----END KEY-----');
});

criterion('US-DEV-01/AC2', async () => {
  const review = reviewText.toLowerCase();
  expect(['smtp.example.test', 'folder'].filter((shown) => !review.includes(shown)), 'the review shows the value and the target folder').toEqual([]);
});

criterion('US-DEV-01/AC4', async () => {
  expect(said(changedImport), 'the changed value is named as a conflict').toMatch(/(?=[\s\S]*conflict)(?=[\s\S]*--overwrite PORT)/i);
});

criterion('US-DEV-01/AC5', async () => {
  expect(said(undeclaredImport), 'the refusal names the way to declare keys').toMatch(/definitions scaffold/);
});

criterion('US-DEV-01/AC6', async () => {
  expect(stripeClassification, 'known gap #1797: scaffold classifies a credential as config, the web wizard as secret').toBe('secret');
});

criterion('US-DEV-01/AC10', async () => {
  expect(emptyImport.code, said(emptyImport)).toBe(0);
  expect(emptyImport.stdout).toMatch(/EMPTY_VALUE\s+imported/);
});

criterion('US-DEV-01/AC12', async () => {
  expect(said(noteImport), 'the import says `# note` stayed in the value').toMatch(/quote it|remove the comment|inline comment/i);
});

criterion('US-DEV-01/AC13', async () => {
  expect(`${importHelpLine}\n${said(noteImport)}`, 'the CLI says the import publishes live').toMatch(/\b(publish(es|ed)?|live|immediately)\b/i);
});

criterion('US-DEV-01/AC17', async () => {
  expect(reviewText, 'the review says that the value was trimmed').toMatch(/trim/i);
});
