import { z } from 'zod';
import { expect, type Cookie } from '@playwright/test';
import { criterion, test } from '@dunky13/assero-playwright';

import { readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { hikyo, newCliHome, removeCliHome, stopDeviceLogins, type CliHome, type CliResult } from './cli.ts';
import { blankProject, declareKey, hikyoOk, said, scopeFor, signedInDeveloper } from './helpers-deva.ts';
import { removeSecretFiles, secretFile, type Project, setupValue, zCliResult, zProject } from './tenant.ts';


let seed: StorySeed;
let home: CliHome;
let session: Cookie[] = [];
// The matrix project: LOG_LEVEL is published as `info` and carries one staged draft, `debug`.
let target: Project;
let staged: CliResult;
let stagedVersion = '';
let afterDraft: CliResult;
// AC4: a key declared live into the matrix project's environment.
let declared: CliResult;
// AC3 and AC5 each change values in a project of their own, so neither disturbs the matrix project's draft.
let consumed: Project;
let guarded: Project;
let neededKey = '';
// AC6: PORT is an integer; `abc` is staged against it.
let portProject: Project;
let invalid: CliResult;

const scope = (project: Project) => scopeFor(project);
const version = (output: string) => /pcv_[0-9a-f-]+/.exec(output)?.[0] ?? '';

test.beforeAll(async ({ browser, setupOnce }) => {
  // Account enrolment and a second sign-in can each wait for the next TOTP step.
  test.setTimeout(180_000);
  seed = readStorySeed();
  home = newCliHome();
  const developer = await signedInDeveloper(setupOnce, browser, seed, home, 'dev02');
  session = developer.session;

  const setup = await setupValue(setupOnce, 'us-dev-02', z.object({ target: zProject, staged: zCliResult, stagedVersion: z.string(), afterDraft: zCliResult, declared: zCliResult, consumed: zProject, guarded: zProject, neededKey: z.string(), portProject: zProject, invalid: zCliResult }), async () => {
    target = await blankProject(developer.account, seed.org);
    await declareKey(developer.account, target, 'LOG_LEVEL', { type: 'string' }, 'info');
    await declareKey(developer.account, target, 'DECL_KEY', { type: 'string' });
    staged = await hikyoOk(home, ['values', 'set', 'LOG_LEVEL', '--value-file', secretFile('debug'), ...scope(target)]);
    stagedVersion = version(staged.stdout);
    afterDraft = await hikyoOk(home, ['values', 'get', 'LOG_LEVEL', ...scope(target)]);
    declared = await hikyoOk(home, ['values', 'declare', 'DECL_KEY', '--envs', target.env, '--value-file', secretFile('v'), ...scope(target)]);
    // The controls for AC4 and AC7: the staged verb says so, and the draft exists while the published value is still served.
    if (stagedVersion === '' || !/staged/.test(said(staged))) throw new Error(`setup: values set did not stage a draft:\n${said(staged)}`);
    if (!afterDraft.stdout.includes('info')) throw new Error(`setup: values get no longer serves the published value:\n${afterDraft.stdout}`);

    consumed = await blankProject(developer.account, seed.org);
    await declareKey(developer.account, consumed, 'CONSUMED', { type: 'string' }, 'old');
    guarded = await blankProject(developer.account, seed.org);
    neededKey = await declareKey(developer.account, guarded, 'NEEDED', { type: 'string' }, 'present');
    await hikyoOk(home, ['key', 'declare', neededKey, '--declaration', '{"rule":{"type":"string"}}', '--required-in', guarded.env, ...scope(guarded)]);

    portProject = await blankProject(developer.account, seed.org);
    await declareKey(developer.account, portProject, 'PORT', { type: 'integer' }, '3000');
    invalid = await hikyo(home, ['values', 'set', 'PORT', '--value-file', secretFile('abc'), ...scope(portProject)]);

    return { target, staged, stagedVersion, afterDraft, declared, consumed, guarded, neededKey, portProject, invalid };
  });
  ({ target, staged, stagedVersion, afterDraft, declared, consumed, guarded, neededKey, portProject, invalid } = setup);});

test.afterAll(() => {
  stopDeviceLogins();
  removeSecretFiles();
  if (home !== undefined) removeCliHome(home);
});

criterion('US-DEV-02/AC1', async ({ page }) => {
  await page.context().addCookies(session);
  await page.goto(`/orgs/${target.org}/projects/${target.project}/matrix`);
  // Words, not just colour: the cell's accessible name and the review button both say it.
  await expect(page.getByRole('button', { name: /LOG_LEVEL in staging:.*unpublished draft/ })).toBeVisible();
  await expect(page.getByRole('button', { name: /1 unpublished edit/ })).toBeVisible();
});

criterion('US-DEV-02/AC2', async ({ page }) => {
  // CLI: the staged output carries the version id and the exact publish command.
  expect(stagedVersion).not.toBe('');
  expect(staged.stderr).toContain(`hikyo values publish --versions ${stagedVersion}`);
  // Web: after saving, "N unpublished edits" opens the publish sheet, which publishes the draft.
  await page.context().addCookies(session);
  await page.goto(`/orgs/${target.org}/projects/${target.project}/matrix`);
  await page.getByRole('button', { name: /unpublished edit/ }).click();
  const sheet = page.getByRole('region', { name: 'Publish drafts' });
  await expect(sheet.getByRole('button', { name: /Publish selected/ })).toBeEnabled();
});

criterion('US-DEV-02/AC3', async () => {
  const before = await hikyoOk(home, ['values', 'export', '--format', 'json', ...scope(consumed)]);
  expect(before.stdout).toContain('"value": "old"');
  const set = await hikyoOk(home, ['values', 'set', 'CONSUMED', '--value-file', secretFile('new'), ...scope(consumed)]);
  const draft = version(set.stdout);
  // A consumer fetching before publish still gets the published value; pending lists the draft.
  const during = await hikyoOk(home, ['values', 'export', '--format', 'json', ...scope(consumed)]);
  expect(during.stdout).toContain('"value": "old"');
  expect(during.stdout).not.toContain('"value": "new"');
  expect((await hikyoOk(home, ['values', 'pending', ...scope(consumed)])).stdout).toContain(draft);
  await hikyoOk(home, ['values', 'publish', '--versions', draft, ...scope(consumed)]);
  const after = await hikyoOk(home, ['values', 'export', '--format', 'json', ...scope(consumed)]);
  expect(after.stdout).toContain('"value": "new"');
});

criterion('US-DEV-02/AC5', async () => {
  // A required key whose staged clear would leave it absent: publishing it is refused and names the key.
  const cleared = await hikyoOk(home, ['values', 'set', 'NEEDED', '--clear', ...scope(guarded)]);
  const publish = await hikyo(home, ['values', 'publish', '--versions', version(cleared.stdout), ...scope(guarded)]);
  expect(publish.code).not.toBe(0);
  expect(said(publish)).toContain('NEEDED');
});

criterion('US-DEV-02/AC4', async () => {
  expect(said(declared), 'known gap #1801: values declare writes live and never says so').toMatch(/\b(published|live)\b/i);
});

criterion('US-DEV-02/AC6', async () => {
  expect(invalid.code, 'known gap #1799: staging PORT=abc against an integer rule is accepted').not.toBe(0);
});

criterion('US-DEV-02/AC7', async () => {
  expect(said(afterDraft), 'known gap #1801: values get shows the old value with no sign that a draft is pending').toMatch(/draft|pending|unpublished|staged/i);
});
