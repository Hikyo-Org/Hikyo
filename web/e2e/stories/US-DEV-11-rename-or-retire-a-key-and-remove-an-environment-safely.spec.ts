import { expect, test, type Browser } from '@playwright/test';
import { z } from 'zod';

import { enrolledAccount, signInAs, type EnrolledAccount } from '../fixtures/accounts.ts';
import { fixtureApiCall, zFixtureStaged } from '../fixtures/api.ts';
import { readStorySeed, STORIES_STORAGE_STATE, type StorySeed } from '../fixtures/instance.ts';
import { approve, hikyo, newCliHome, removeCliHome, startDeviceLogin, stopDeviceLogins, type CliHome, type CliResult } from './cli.ts';
import { story } from './story.ts';
import { publishedProject, type Project } from './tenant.ts';

const s = story('US-DEV-11');
const zId = z.object({ id: z.string() });
const zAny = z.object({}).passthrough();

let seed: StorySeed;
let home: CliHome;
let developer: EnrolledAccount;
let target: Project;
// Each known-gap criterion's setup runs in beforeAll, so it reaches its assertion alone.
let deprecated: CliResult;
let listedAfterDeprecation: CliResult;
let renamed: CliResult;
let envDeleted: CliResult;

const api = <T>(method: string, path: string, schema: z.ZodType<T>, body?: Record<string, unknown>) =>
  fixtureApiCall(developer.bearer, method, path, schema, body);

/** Name the target the way a developer's shell would: flags, not a context. */
const scope = (env: string) => ['--instance', 'stories', '--org', target.org, '--project', target.project, '--env', env];

async function signInCli(browser: Browser): Promise<void> {
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    // Sign in first: the account's next TOTP step can be up to 30 s away, longer than a device code waits.
    await signInAs(page, developer);
    await approve(page, await startDeviceLogin(home, seed.origin));
  } finally {
    await context.close();
  }
}

/** A key with a value published in `env`, so that deleting or renaming it has something to lose. */
async function publishedKey(name: string, env: string, value: string): Promise<string> {
  const { id } = await api('POST', `${target.path}/keys`, zId, { name, classification: 'config', folder_path: 'app', declaration: { rule: { type: 'string' } } });
  const staged = await api('PUT', `${target.path}/environments/${env}/values/${name}`, zFixtureStaged, { value });
  await api('POST', `${target.path}/environments/${env}/publish`, zAny, { version_ids: [staged.version_id] });
  return id;
}

test.beforeAll(async ({ browser }) => {
  // Account enrolment and a second sign-in can each wait for the next TOTP step.
  test.setTimeout(150_000);
  seed = readStorySeed();
  home = newCliHome();
  developer = await enrolledAccount(browser, 'dev11', 'org-admin', true, { org: seed.org, storageState: STORIES_STORAGE_STATE });
  target = await publishedProject(developer, seed.org);
  await signInCli(browser);

  // AC1: retire a key, then read the environment the way delivery does.
  const retired = await publishedKey('OLD_FLAG', target.env, 'on');
  deprecated = await hikyo(home, ['key', 'update', retired, '--deprecated', '--deprecation-note', 'use NEW_FLAG', '--instance', 'stories', '--org', target.org, '--project', target.project]);
  expect(deprecated.code, deprecated.stderr).toBe(0);
  listedAfterDeprecation = await hikyo(home, ['values', 'list', '-o', 'json', ...scope(target.env)]);
  expect(listedAfterDeprecation.code, listedAfterDeprecation.stderr).toBe(0);
  expect(listedAfterDeprecation.stdout, 'the control: the deprecated key is still delivered').toContain('OLD_FLAG');

  // AC2: rename a key that is published, which any consumer reads by its old name.
  const renaming = await publishedKey('OLD_URL', target.env, 'redis://old');
  renamed = await hikyo(home, ['key', 'rename', renaming, '--name', 'NEW_URL', '--instance', 'stories', '--org', target.org, '--project', target.project]);

  // AC5: an environment that holds a value and a revision.
  const qa = await api('POST', `${target.path}/environments`, zId, { name: 'qa' });
  const staged = await api('PUT', `${target.path}/environments/${qa.id}/values/OLD_FLAG`, zFixtureStaged, { value: 'qa-value' });
  await api('POST', `${target.path}/environments/${qa.id}/publish`, zAny, { version_ids: [staged.version_id] });
  envDeleted = await hikyo(home, ['env', 'delete', qa.id, '--instance', 'stories', '--org', target.org, '--project', target.project]);
});

test.afterAll(() => {
  stopDeviceLogins();
  if (home !== undefined) removeCliHome(home);
});

s.criterion('AC4', async () => {
  const legacy = await api('POST', `/api/v1/orgs/${target.org}/projects`, z.object({ id: z.string(), name: z.string() }), { name: `legacy-${Date.now().toString(36)}` });
  const base = ['project', 'delete', legacy.id, '--instance', 'stories', '--org', target.org];
  // The project is readable until it is deleted; the API answers 404 afterwards.
  const exists = () => api('GET', `/api/v1/orgs/${target.org}/projects/${legacy.id}`, zAny).then(() => true, () => false);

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

s.criterion('AC1', async () => {
  expect(listedAfterDeprecation.stdout + listedAfterDeprecation.stderr, 'issue #1805: deprecation is shown where values are delivered').toMatch(/deprecat/i);
});

s.criterion('AC2', async () => {
  expect(renamed.stdout + renamed.stderr, 'issue #1805: rename names the consumers and adapter targets that read the old name').toMatch(/consumer|adapter|referenc/i);
});

s.criterion('AC5', async () => {
  // Refused without a typed confirmation, and the refusal says what would be lost.
  expect(envDeleted.code === 0 ? 'deleted with no confirmation' : envDeleted.stderr, 'issue #1805').toMatch(/confirm[\s\S]*(values|history)|(values|history)[\s\S]*confirm/i);
});
