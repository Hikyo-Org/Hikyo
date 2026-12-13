import { expect, test } from '@playwright/test';
import { z } from 'zod';

import { enrolledAccount, type EnrolledAccount } from '../fixtures/accounts.ts';
import { fixtureApiCall } from '../fixtures/api.ts';
import { readStorySeed, STORIES_STORAGE_STATE, type StorySeed } from '../fixtures/instance.ts';
import { hikyo, newCliHome, removeCliHome, type CliHome } from './cli.ts';
import { story } from './story.ts';
import { publishedProject, removeSecretFiles, secretFile, type Project } from './tenant.ts';

const s = story('US-CI-03');
const zId = z.object({ id: z.string() });
const zAny = z.object({}).passthrough();
const zAccount = z.object({ id: z.string(), principal_id: z.string() });
const zMinted = z.object({ value: z.string(), credential: zId });
const zList = z.object({ items: z.array(zId) });
const zExport = z.object({ revision: z.number(), count: z.number(), items: z.array(z.object({ name: z.string(), value: z.string() }).passthrough()) });
const zCredentials = z.object({ items: z.array(z.object({ id: z.string(), prefix_hint: z.string().min(1), expires_at: z.string().min(1) })) });

let seed: StorySeed;
let home: CliHome;
let admin: EnrolledAccount;
let target: Project;
let account: z.infer<typeof zAccount>;
let old = { id: '', file: '' };
let next = { id: '', file: '' };
/** What the CLI printed for a credential revoked before the criteria run: AC6's own setup, independent of AC4. */
let revokedRefusal = '';

test.describe.configure({ mode: 'serial' });

const api = <T>(method: string, path: string, schema: z.ZodType<T>, body?: Record<string, unknown>) =>
  fixtureApiCall(admin.bearer, method, path, schema, body);

async function mint(): Promise<{ id: string; file: string }> {
  const minted = await api('POST', `${target.path}/service-accounts/${account.id}/credentials`, zMinted, {});
  return { id: minted.credential.id, file: secretFile(minted.value) };
}

/** Read the published values with the machine credential alone, the way a CI job does. */
function fetchAs(tokenFile: string) {
  return hikyo(home, ['values', 'export', '--format', 'json', '--instance', 'stories', '--org', target.org,
    '--project', target.project, '--env', target.env, '--token-file', tokenFile]);
}

test.beforeAll(async ({ browser }) => {
  // Account enrolment and a second sign-in can each wait for the next TOTP step.
  test.setTimeout(120_000);
  seed = readStorySeed();
  home = newCliHome();
  admin = await enrolledAccount(browser, 'ci-admin', 'org-admin', true, { org: seed.org, storageState: STORIES_STORAGE_STATE });
  target = await publishedProject(admin, seed.org);
  account = await api('POST', `${target.path}/service-accounts`, zAccount, { name: 'deploy', kind: 'workload' });
  await api('POST', `${target.path}/environments/${target.env}/grants`, zAny,
    { principal: account.principal_id, capability: 'read' });
  const trust = await hikyo(home, ['context', 'create', 'stories', '--instance', 'stories', '--trust-file', home.trustFile]);
  expect(trust.code, trust.stderr).toBe(0);
  old = await mint();
  next = await mint();
  // Known-gap setup: a credential that worked, was revoked, and is then presented.
  const doomed = await mint();
  const control = await fetchAs(doomed.file);
  expect(control.code, control.stderr).toBe(0);
  await api('DELETE', `${target.path}/service-accounts/${account.id}/credentials/${doomed.id}`, zAny);
  const refused = await fetchAs(doomed.file);
  expect(refused.code).not.toBe(0);
  revokedRefusal = refused.stderr;
});

test.afterAll(() => {
  removeSecretFiles();
  if (home !== undefined) removeCliHome(home);
});

s.criterion('AC2', async () => {
  const doomed = await api('POST', `${target.path}/service-accounts`, zAccount, { name: 'scratch', kind: 'workload' });
  await api('DELETE', `${target.path}/service-accounts/${doomed.id}`, zAny);
  const listed = await api('GET', `${target.path}/service-accounts`, zList);
  expect(listed.items.map((item) => item.id)).not.toContain(doomed.id);
});

s.criterion('AC3', async () => {
  const [one, two] = await Promise.all([fetchAs(old.file), fetchAs(next.file)]);
  expect(one.code, one.stderr).toBe(0);
  expect(two.code, two.stderr).toBe(0);
  expect(one.stdout).toContain('LOG_LEVEL');
  expect(zExport.parse(JSON.parse(one.stdout))).toEqual(zExport.parse(JSON.parse(two.stdout)));
  // Each live credential is told apart by its non-secret prefix and carries an expiry.
  const listed = await api('GET', `${target.path}/service-accounts/${account.id}/credentials`, zCredentials);
  expect(listed.items.map((item) => item.id)).toEqual(expect.arrayContaining([old.id, next.id]));
  expect(new Set(listed.items.map((item) => item.prefix_hint)).size).toBe(listed.items.length);
});

s.criterion('AC4', async () => {
  await api('DELETE', `${target.path}/service-accounts/${account.id}/credentials/${old.id}`, zAny);
  const refused = await fetchAs(old.file);
  expect(refused.code).not.toBe(0);
  expect(refused.stdout).not.toContain('LOG_LEVEL');
  const sibling = await fetchAs(next.file);
  expect(sibling.code, sibling.stderr).toBe(0);
});

s.criterion('AC6', async () => {
  // Both halves are required: that the credential was rejected, and how to mint a new one.
  expect(revokedRefusal, 'issue #1780').toMatch(/rejected/i);
  expect(revokedRefusal, 'issue #1780').toMatch(/mint/i);
});
