import { mkdtempSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { expect } from '@playwright/test';
import { criterion, test } from './story.ts';
import { z } from 'zod';

import type { EnrolledAccount } from '../fixtures/accounts.ts';
import { readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { newCliHome, removeCliHome, stopDeviceLogins, type CliHome, type CliResult } from './cli.ts';
import { apiAs, publishSecret, signedInDeveloper } from './helpers-deva.ts';
import { hikyoIn, parseEnv, pinnedDirectory, removeDirectory, treeContains } from './helpers-dev-b.ts';
import { mintDeveloperSession, onTerminal } from './helpers-terminal.ts';
import { publishedProject, removeSecretFiles, secretFile, type Project, setupValue, zCliResult, zProject } from './tenant.ts';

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
let plaintextOnDisk = false;
// Each criterion's setup runs in beforeAll, in an order that matters: refusal, mint, run, personal value, then the grant
// change that ends the credentials, so a known gap reaches its assertion alone.
let withoutCredential: CliResult;
let delivered: CliResult;
let deliveredTwo: CliResult;
let personalRefusal: CliResult;
let invalidated: CliResult;

const zNamed = z.object({ name: z.string() });
/** The binding as the docs write it: organisation, project and environment by name (#1776 made names resolve). */
const pin = async (project: Project) => {
  const call = apiAs(developer);
  const org = await call('GET', `/api/v1/orgs/${project.org}`, zNamed);
  const named = await call('GET', project.path, zNamed);
  const env = await call('GET', `${project.path}/environments/${project.env}`, zNamed);
  return { instance: 'stories', org: org.name, project: named.name, env: env.name };
};
const run = (cwd: string, ...more: string[]) => hikyoIn(home, [...more, 'run', '--', 'env'], { cwd });

test.beforeAll(async ({ browser, setupOnce }) => {
  // One account, a device login and four authenticator codes, each of which can wait for the next step.
  test.setTimeout(420_000);
  seed = readStorySeed();
  home = newCliHome();
  // One device login for the story: the browser approves it, so it needs the account's own sign-in first.
  developer = (await signedInDeveloper(setupOnce, browser, seed, home, 'dev05')).account;
  // AC3's directory is live per worker: a restarted worker must not inherit a path an earlier worker's afterAll removed.
  bare = mkdtempSync(join(tmpdir(), 'hikyo-story-bare-'));
  const setup = await setupValue(setupOnce, 'us-dev-05', z.object({ first: zProject, repoOne: z.string(), repoTwo: z.string(), repoThree: z.string(), plaintextOnDisk: z.boolean(), withoutCredential: zCliResult, delivered: zCliResult, deliveredTwo: zCliResult, personalRefusal: zCliResult, invalidated: zCliResult }), async () => {
    first = await publishedProject(developer, seed.org);
    await publishSecret(developer, first, SECRET, ONE);
    await publishSecret(developer, first, PERSONAL, 'shared-value');
    const second = await publishedProject(developer, seed.org, 'LOG_LEVEL', 'debug');
    await publishSecret(developer, second, SECRET, TWO);
    const third = await publishedProject(developer, seed.org);
    repoOne = pinnedDirectory(await pin(first));
    repoTwo = pinnedDirectory(await pin(second));
    repoThree = pinnedDirectory(await pin(third));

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
    const personal = await onTerminal(home, ['personal', 'set', PERSONAL, '--env', first.env, '--value-file', secretFile('mine'), '--instance', 'stories', '--org', first.org, '--project', first.project], [
          { when: 'your authenticator: ', send: () => developer.ledger.next() },
    ], repoOne);
    expect(personal.code, personal.stdout).toBe(0);
    personalRefusal = await run(repoOne);

    // AC6: a credential that worked, then the developer's access changes and the server ends it.
    const mintedThree = await mintDeveloperSession(home, developer, [], repoThree);
    expect(mintedThree.code, mintedThree.stdout).toBe(0);
    expect((await run(repoThree)).code, 'the control: the credential works before the change').toBe(0);
    await apiAs(developer)('POST', `${third.path}/environments/${third.env}/grants`, zAny, { principal: developer.principal, capability: 'publish' });
    invalidated = await run(repoThree);
    expect(invalidated.code, 'the server ended the credential').not.toBe(0);

    // AC1's disk check reads the directories and CLI home that did the cached run, so it is made here, once.
    plaintextOnDisk = treeContains(repoOne, ONE) || treeContains(home.root, ONE);

    return { first, repoOne, repoTwo, repoThree, plaintextOnDisk, withoutCredential, delivered, deliveredTwo, personalRefusal, invalidated };
  });
  ({ first, repoOne, repoTwo, repoThree, plaintextOnDisk, withoutCredential, delivered, deliveredTwo, personalRefusal, invalidated } = setup);});

test.afterAll(() => {
  stopDeviceLogins();
  removeSecretFiles();
  for (const dir of [repoOne, repoTwo, repoThree, bare]) if (dir !== '') removeDirectory(dir);
  if (home !== undefined) removeCliHome(home);
});

criterion('US-DEV-05/AC1', async () => {
  expect(delivered.code, delivered.stderr).toBe(0);
  const injected = parseEnv(delivered.stdout);
  expect(injected.get('LOG_LEVEL')).toBe('info');
  expect(injected.get(SECRET), 'the secret arrived, not only config').toBe(ONE);
  // No plaintext was written beside the app or into the CLI's own state.
  expect(plaintextOnDisk).toBe(false);
});

criterion('US-DEV-05/AC3', async () => {
  // A directory with no .hikyo.json, no context and no flags: nothing resolves, and the refusal lists where it looked.
  const refused = await hikyoIn(home, ['run', '--', 'env'], { cwd: bare });
  expect(refused.code).not.toBe(0);
  expect(refused.stderr).toContain('.hikyo.json');
});

criterion('US-DEV-05/AC4', async () => {
  expect(personalRefusal.code).not.toBe(0);
  expect(personalRefusal.stdout, 'the app did not start').not.toContain('LOG_LEVEL');
  // The refusal names the withheld key and why.
  expect(personalRefusal.stderr).toContain(PERSONAL);
  expect(personalRefusal.stderr).toMatch(/personal value/);
});

criterion('US-DEV-05/AC5', async () => {
  expect(deliveredTwo.code, deliveredTwo.stderr).toBe(0);
  const injected = parseEnv(deliveredTwo.stdout);
  expect(injected.get('LOG_LEVEL')).toBe('debug');
  expect(injected.get(SECRET)).toBe(TWO);
  expect(deliveredTwo.stdout).not.toContain(ONE);
});

criterion('US-DEV-05/AC2', async () => {
  // Both halves are required: the dev session, and the gated exception.
  expect(withoutCredential.stderr).toMatch(/hikyo dev session[\s\S]*--use-human-session|--use-human-session[\s\S]*hikyo dev session/);
});

criterion('US-DEV-05/AC6', async () => {
  // The mint command is bare `hikyo dev session` with scope flags; `dev session revoke` or `list` alone does not renew.
  expect(invalidated.stderr, 'the message names the command that mints a new session').toMatch(/hikyo dev session(?! (?:revoke|list)\b)/);
});
