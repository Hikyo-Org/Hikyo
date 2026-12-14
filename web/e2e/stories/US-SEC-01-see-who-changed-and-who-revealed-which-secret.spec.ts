import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { expect, type BrowserContext } from '@playwright/test';
import { criterion, test } from '@dunky13/assero-playwright';
import { z } from 'zod';

import { signInAs, type EnrolledAccount } from '../fixtures/accounts.ts';
import { fixtureApiCall } from '../fixtures/api.ts';
import { BASE_URL, readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { approve, hikyo, newCliHome, removeCliHome, startDeviceLogin, stopDeviceLogins, type CliHome } from './cli.ts';
import { publishSecret } from './helpers-deva.ts';
import { mintDeveloperSession } from './helpers-terminal.ts';
import { signInOnce, storyAccount, publishedProject, removeSecretFiles, secretFile, setupValue, zProject, type Project, browserOf } from './tenant.ts';

const zId = z.object({ id: z.string() });
const zAny = z.object({}).passthrough();
const zAccount = z.object({ id: z.string(), principal_id: z.string() });
const zMinted = z.object({ value: z.string(), credential: zId });
const zReauth = z.object({ session_token: z.string() });
const zEvents = z.object({
  next_after_seq: z.number(),
  exhausted: z.boolean(),
  items: z.array(z.object({
    type: z.string(),
    actor_class: z.string(),
    actor_id: z.string().optional(),
    actor_name: z.string().nullish(),
    object_id: z.string().optional(),
    payload: z.record(z.string(), z.unknown()),
  }).passthrough()),
});
type AuditEvent = z.infer<typeof zEvents>['items'][number];

const SECRET = 'DB_PASSWORD';
const SECRET_VALUE = 'hunter2-hunter2';
const MACHINE = 'deploy';

let seed: StorySeed;
let home: CliHome;
let outsider: EnrolledAccount;
let reviewer: EnrolledAccount;
let revealer: EnrolledAccount;
/** The user who revealed, as cached by the run's setup: a restarted worker may resume under another persona, the events stay with this name. */
let revealerName = '';
let developer: EnrolledAccount;
let project: Project;
let secretKeyId = '';
let reviewerState: Awaited<ReturnType<BrowserContext['storageState']>>;
/** The events the criteria read, fetched once through the reviewer's own session. */
let trail: AuditEvent[] = [];
/** The delivery events of the developer credential, checked to exist before AC4 asks who they name. */
let developerDeliveries: AuditEvent[] = [];

const orgApi = <T>(who: EnrolledAccount, method: string, path: string, schema: z.ZodType<T>, body?: Record<string, unknown>) =>
  fixtureApiCall(who.bearer, method, path, schema, body);

const operation = (type: string) => trail.filter((event) => event.type === type);

test.beforeAll(async ({ browser, setupOnce }) => {
  // Four accounts, three of which draw a third authenticator code that waits for the next TOTP step.
  test.setTimeout(420_000);
  seed = readStorySeed();
  home = newCliHome();
  outsider = await storyAccount(setupOnce, browser, 'auditless', 'org-admin', false);
  reviewer = await storyAccount(setupOnce, browser, 'reviewer', 'org-admin', true);
  revealer = await storyAccount(setupOnce, browser, 'revealer', 'org-admin', true);
  developer = await storyAccount(setupOnce, browser, 'sec01-dev', 'org-admin', false);

  // The project, the secret, the machine account and the reveals are built once per run; a restarted worker reads them back.
  const setup = await setupValue(setupOnce, 'us-sec-01', z.object({ project: zProject, secretKeyId: z.string(), minted: z.string(), revealerName: z.string() }), async () => {
    // A project with a published config value and a published secret.
    project = await publishedProject(revealer, seed.org);
    secretKeyId = await publishSecret(revealer, project, SECRET, SECRET_VALUE);

    // A machine credential, as a CI job holds one, with the project's machine-reveal opt-in on.
    const account = await orgApi(revealer, 'POST', `${project.path}/service-accounts`, zAccount, { name: MACHINE, kind: 'workload' });
    await orgApi(revealer, 'POST', `${project.path}/environments/${project.env}/grants`, zAny, { principal: account.principal_id, capability: 'read' });
    const minted = await orgApi(revealer, 'POST', `${project.path}/service-accounts/${account.id}/credentials`, zMinted, {});
    await orgApi(revealer, 'PUT', `${project.path}/machine-reveal`, zAny, { enabled: true });

    // A person opens a reveal window with a fresh code, then reveals the secret, exports with reveal,
    // and lets the machine reveal too. The window replaces the session, so every call below uses its token.
    const window = await orgApi(revealer, 'POST', '/api/v1/auth/reauth/totp', zReauth,
      { environment_id: project.env, code: await revealer.ledger.next() });
    const underWindow = <T>(method: string, path: string, schema: z.ZodType<T>, body?: Record<string, unknown>) =>
      fixtureApiCall(window.session_token, method, path, schema, body);
    const revealed = await underWindow('POST', `${project.path}/environments/${project.env}/values/${SECRET}/reveal`, zAny);
    expect(revealed['revealed']).toBe(true);
    const exported = await underWindow('POST', `${project.path}/environments/${project.env}/values/export`, zAny, { reveal: true });
    expect(JSON.stringify(exported)).toContain(SECRET_VALUE);
    await underWindow('POST', `${project.path}/environments/${project.env}/grants`, zAny, { principal: account.principal_id, capability: 'reveal' });
    return { project, secretKeyId, minted: minted.value, revealerName: revealer.username };
  });
  ({ project, secretKeyId, revealerName } = setup);

  // The machine fetches the environment with its secrets, written to a file as a CI job does.
  const trust = await hikyo(home, ['context', 'create', 'stories', '--instance', 'stories', '--trust-file', home.trustFile]);
  expect(trust.code, trust.stderr).toBe(0);
  const outputFile = join(home.root, 'machine-export.json');
  const fetched = await hikyo(home, ['values', 'export', '--format', 'json', '--instance', 'stories', '--org', project.org,
    '--project', project.project, '--env', project.env, '--token-file', secretFile(setup.minted), '--reveal', '--output-file', outputFile]);
  expect(fetched.code, fetched.stderr).toBe(0);
  expect(readFileSync(outputFile, 'utf8'), 'the machine fetched the secret value itself').toContain(SECRET_VALUE);

  // A developer runs the application with a developer credential, which reads the same values.
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    await signInOnce(page, developer);
    await approve(page, await startDeviceLogin(home, seed.origin));
  } finally {
    await context.close();
  }
  const target = ['--instance', 'stories', '--org', project.org, '--project', project.project, '--env', project.env];
  const mint = await mintDeveloperSession(home, developer, target);
  expect(mint.code, mint.stdout).toBe(0);
  const run = await hikyo(home, ['run', ...target, '--', 'env']);
  expect(run.code, run.stderr).toBe(0);
  expect(run.stdout).toContain('LOG_LEVEL=info');

  // The reviewer grants themself audit-read (which ends the session), signs in again, and reads the trail.
  await orgApi(reviewer, 'POST', `/api/v1/orgs/${seed.org}/grants`, zAny, { principal: reviewer.principal, capability: 'audit-read' });
  const own = await browser.newContext();
  try {
    await signInAs(await own.newPage(), reviewer);
    reviewerState = await own.storageState();
    const page = await own.newPage();
    // The first read records itself; the second one therefore finds that record.
    for (let read = 0; read < 2; read++) {
      // The trail is oldest first and the instance is shared with earlier stories, so page to its end.
      trail = [];
      for (let after = 0, done = false; !done;) {
        const response = await page.request.get(`${BASE_URL}/api/v1/orgs/${seed.org}/audit?limit=1000&after_seq=${String(after)}`);
        expect(response.status()).toBe(200);
        const body = zEvents.parse(await response.json());
        trail.push(...body.items);
        after = body.next_after_seq;
        done = body.exhausted;
      }
    }
  } finally {
    await own.close();
  }
  developerDeliveries = trail.filter((event) => event.type === 'identity.delivery_fetched' && event.payload['credential_kind'] === 'dev' && event.object_id === project.env);
  if (developerDeliveries.length === 0) throw new Error('setup: the developer credential delivery is not in the trail');
});

test.afterAll(() => {
  stopDeviceLogins();
  removeSecretFiles();
  if (home !== undefined) removeCliHome(home);
});

criterion('US-SEC-01/AC1', async ({ page }) => {
  await signInAs(page, outsider);
  await page.goto(`/orgs/${seed.org}/audit`);
  const refusal = page.getByRole('alert').filter({ hasText: 'audit-read' });
  await expect(refusal).toContainText('audit-read grant on this organisation');
  await expect(refusal).toContainText('second factor in this session');
});

criterion('US-SEC-01/AC2', async ({ context: fixtureContext }) => {
  const browser = browserOf(fixtureContext);
  const context = await browser.newContext({ storageState: reviewerState });
  try {
    const page = await context.newPage();
    await page.goto(`/orgs/${seed.org}/audit`);
    await expect(page.getByRole('heading', { name: 'Audit', level: 1 })).toBeVisible();
    await expect(page.getByRole('list', { name: /^Audit events/ }).getByRole('listitem').first()).toBeVisible();
    await expect(page.getByRole('alert').filter({ hasText: 'audit-read' })).toHaveCount(0);
  } finally {
    await context.close();
  }
});

criterion('US-SEC-01/AC3', async ({ context: fixtureContext }) => {
  const browser = browserOf(fixtureContext);
  const context = await browser.newContext({ storageState: reviewerState });
  try {
    const page = await context.newPage();
    await page.goto(`/orgs/${seed.org}/audit`);
    await expect(page.getByRole('list', { name: /^Audit events/ })).toBeVisible();
    const filtered = page.waitForRequest((request) => request.url().includes('/audit?') && request.url().includes('operation=disclosure.value_revealed'));
    await page.getByLabel('Operation').fill('disclosure.value_revealed');
    await page.getByRole('button', { name: 'Apply filter' }).click();
    await filtered;
    const rows = page.getByRole('list', { name: /^Audit events/ }).getByRole('button');
    await expect(rows.first()).toBeVisible();
    // The server did the filtering: every row on the first page is a reveal, and the page is not empty.
    const kinds = await rows.allTextContents();
    expect(kinds.length).toBeGreaterThan(0);
    expect(kinds.every((row) => row.includes('disclosure.value_revealed'))).toBe(true);
    await expect(page.getByText('No matches in the pages scanned so far')).toHaveCount(0);
  } finally {
    await context.close();
  }
});

criterion('US-SEC-01/AC6', async () => {
  // A retried worker re-runs beforeAll with fresh accounts, so look for this run's own events.
  const reveals = operation('disclosure.value_revealed').filter((event) => event.payload['name'] === SECRET && event.object_id === secretKeyId);
  const bySurface = (surface: string) => reveals.find((event) => event.payload['surface'] === surface)?.actor_name;
  expect(bySurface('cell'), 'a person\'s reveal').toBe(revealerName);
  expect(bySurface('export'), 'a person\'s export with reveal').toBe(revealerName);
  // The machine fetched the secret itself, so its delivery is the full projection and names the credential's account.
  const machine = operation('identity.delivery_fetched').filter((event) =>
    event.payload['credential_kind'] === 'hikyo-token' && event.actor_name === MACHINE && event.object_id === project.env && event.payload['projection'] === 'full');
  expect(machine.length, 'a machine credential\'s fetch of the secret').toBeGreaterThan(0);
});

criterion('US-SEC-01/AC7', async () => {
  // Reading the trail is itself recorded, with the reader's name.
  const reads = operation('audit.query').filter((event) => event.actor_name === reviewer.username);
  expect(reads.length).toBeGreaterThan(0);
});

criterion('US-SEC-01/AC8', async ({ context: fixtureContext }) => {
  const browser = browserOf(fixtureContext);
  // The reviewer holds audit-read on the organisation and has signed in again: the instance trail (which holds the
  // instance's own configuration events) is a stricter gate, and the refusal must name it.
  const context = await browser.newContext({ storageState: reviewerState });
  try {
    const page = await context.newPage();
    await page.goto('/instance/audit');
    await expect(page.getByRole('heading', { name: 'Instance audit', level: 1 })).toBeVisible();
    await expect(page.getByRole('alert').filter({ hasText: 'audit-read' })).toContainText('audit-read grant on this instance');
  } finally {
    await context.close();
  }
});

criterion('US-SEC-01/AC4', async () => {
  expect(developerDeliveries[0]?.actor_name ?? '', 'known gap #1828: the delivery names only the credential, not the person').toContain(developer.username);
});
