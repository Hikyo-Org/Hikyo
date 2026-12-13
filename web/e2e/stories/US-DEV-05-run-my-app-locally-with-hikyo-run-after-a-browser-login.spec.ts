import { mkdtempSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { expect, test } from '@playwright/test';
import { z } from 'zod';

import { enrolledAccount, signInAs, type EnrolledAccount } from '../fixtures/accounts.ts';
import { fixtureApiCall } from '../fixtures/api.ts';
import { readStorySeed, STORIES_STORAGE_STATE, type StorySeed } from '../fixtures/instance.ts';
import { approve, newCliHome, removeCliHome, startDeviceLogin, stopDeviceLogins, type CliHome, type CliResult } from './cli.ts';
import { hikyoIn, mintDeveloperSession, onTerminal, parseEnv, pinnedDirectory, publishSecret, removeDirectory, treeContains } from './helpers-dev-b.ts';
import { story } from './story.ts';
import { publishedProject, removeSecretFiles, secretFile, type Project } from './tenant.ts';

const s = story('US-DEV-05');
const SECRET = 'STRIPE_SECRET_KEY';
const ONE = 'canary-one-71c0e5a9';
const TWO = 'canary-two-4be2d8f3';
const PERSONAL = 'PERSONAL_TOKEN';
const zAny = z.object({}).passthrough();

let seed: StorySeed;
let home: CliHome;
let developer: EnrolledAccount;
let first: Project;
let repoOne = '';
let repoTwo = '';
let repoThree = '';
let bare = '';
// Each criterion's setup runs in beforeAll, in an order that matters: refusal, mint, run, personal value, then the grant
// change that ends the credentials, so a known gap reaches its assertion alone.
let withoutCredential: CliResult;
let delivered: CliResult;
let deliveredTwo: CliResult;
let personalRefusal: CliResult;
let invalidated: CliResult;

const call = <T>(method: string, path: string, schema: z.ZodType<T>, body?: Record<string, unknown>) =>
  fixtureApiCall(developer.bearer, method, path, schema, body);

const pin = (project: Project) => ({ instance: 'stories', org: project.org, project: project.project, env: project.env });
const run = (cwd: string, ...more: string[]) => hikyoIn(home, [...more, 'run', '--', 'env'], { cwd });

test.beforeAll(async ({ browser }) => {
  // One account, a device login and four authenticator codes, each of which can wait for the next step.
  test.setTimeout(420_000);
  seed = readStorySeed();
  home = newCliHome();
  developer = await enrolledAccount(browser, 'dev05', 'org-admin', true, { org: seed.org, storageState: STORIES_STORAGE_STATE });
  first = await publishedProject(developer, seed.org);
  await publishSecret(call, first, SECRET, ONE);
  await publishSecret(call, first, PERSONAL, 'shared-value');
  const second = await publishedProject(developer, seed.org, 'LOG_LEVEL', 'debug');
  await publishSecret(call, second, SECRET, TWO);
  const third = await publishedProject(developer, seed.org);
  repoOne = pinnedDirectory(pin(first));
  repoTwo = pinnedDirectory(pin(second));
  repoThree = pinnedDirectory(pin(third));
  bare = mkdtempSync(join(tmpdir(), 'hikyo-story-bare-'));

  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    // Sign in first: the account's next TOTP step can be up to 30 s away, longer than a device code waits.
    await signInAs(page, developer);
    await approve(page, await startDeviceLogin(home, seed.origin));
  } finally {
    await context.close();
  }

  // AC2: the first thing a developer tries, with a binding and a login but no developer credential.
  withoutCredential = await run(repoOne);
  expect(withoutCredential.code).not.toBe(0);

  // AC1: one dev session for the bound environment, then the app's environment.
  const minted = await mintDeveloperSession(home, developer, [], repoOne);
  expect(minted.code, minted.stdout).toBe(0);
  delivered = await run(repoOne);

  // AC5: a second repository, bound to another project, with its own dev session.
  const mintedTwo = await mintDeveloperSession(home, developer, [], repoTwo);
  expect(mintedTwo.code, mintedTwo.stdout).toBe(0);
  deliveredTwo = await run(repoTwo);

  // AC4: the developer now holds a personal value for a key, and the session was minted without --personal.
  const personal = await onTerminal(home, developer, ['personal', 'set', PERSONAL, '--env', first.env, '--value-file', secretFile('mine'), '--instance', 'stories', '--org', first.org, '--project', first.project], repoOne);
  expect(personal.code, personal.stdout).toBe(0);
  personalRefusal = await run(repoOne);

  // AC6: a credential that worked, then the developer's access changes and the server ends it.
  const mintedThree = await mintDeveloperSession(home, developer, [], repoThree);
  expect(mintedThree.code, mintedThree.stdout).toBe(0);
  expect((await run(repoThree)).code, 'the control: the credential works before the change').toBe(0);
  await call('POST', `${third.path}/environments/${third.env}/grants`, zAny, { principal: developer.principal, capability: 'publish' });
  invalidated = await run(repoThree);
  expect(invalidated.code, 'the server ended the credential').not.toBe(0);
});

test.afterAll(() => {
  stopDeviceLogins();
  removeSecretFiles();
  for (const dir of [repoOne, repoTwo, repoThree, bare]) if (dir !== '') removeDirectory(dir);
  if (home !== undefined) removeCliHome(home);
});

s.criterion('AC1', async () => {
  expect(delivered.code, delivered.stderr).toBe(0);
  const injected = parseEnv(delivered.stdout);
  expect(injected.get('LOG_LEVEL')).toBe('info');
  expect(injected.get(SECRET), 'the secret arrived, not only config').toBe(ONE);
  // No plaintext was written beside the app or into the CLI's own state.
  expect(treeContains(repoOne, ONE)).toBe(false);
  expect(treeContains(home.root, ONE)).toBe(false);
});

s.criterion('AC3', async () => {
  // A directory with no .hikyo.json, no context and no flags: nothing resolves, and the refusal lists where it looked.
  const refused = await hikyoIn(home, ['run', '--', 'env'], { cwd: bare });
  expect(refused.code).not.toBe(0);
  expect(refused.stderr).toContain('.hikyo.json');
});

s.criterion('AC4', async () => {
  expect(personalRefusal.code).not.toBe(0);
  expect(personalRefusal.stdout, 'the app did not start').not.toContain('LOG_LEVEL');
  // The refusal names the withheld key and why.
  expect(personalRefusal.stderr).toContain(PERSONAL);
  expect(personalRefusal.stderr).toMatch(/personal value/);
});

s.criterion('AC5', async () => {
  expect(deliveredTwo.code, deliveredTwo.stderr).toBe(0);
  const injected = parseEnv(deliveredTwo.stdout);
  expect(injected.get('LOG_LEVEL')).toBe('debug');
  expect(injected.get(SECRET)).toBe(TWO);
  expect(deliveredTwo.stdout).not.toContain(ONE);
});

s.criterion('AC2', async () => {
  // Both halves are required: the dev session, and the gated exception.
  expect(withoutCredential.stderr, 'issue #1781').toMatch(/hikyo dev session[\s\S]*--use-human-session|--use-human-session[\s\S]*hikyo dev session/);
});

s.criterion('AC6', async () => {
  expect(invalidated.stderr, 'issue #1780: the message names the command that mints a new session').toContain('hikyo dev session');
});
