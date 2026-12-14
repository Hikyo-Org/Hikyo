import { randomBytes } from 'node:crypto';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { expect, type Browser } from '@playwright/test';
import { criterion, test } from '@dunky13/assero-playwright';
import { z } from 'zod';

import { signInAs, TotpLedger, type EnrolledAccount } from '../fixtures/accounts.ts';
import { readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { approve, hikyo, newCliHome, removeCliHome, startDeviceLogin, stopDeviceLogins, type CliHome, type CliResult } from './cli.ts';
import { followGuide } from './helpers-guide.ts';
import { plainOperator } from './helpers-org-c.ts';
import { onTerminal, type Answer } from './helpers-terminal.ts';
import { setupValue } from './tenant.ts';

const zId = z.object({ id: z.string() });
const zWhoami = z.object({ principal: z.object({ id: z.string() }) });
// HIKYO_STORIES_GUIDE_PAGE points AC1's walk at another copy of the page; it exists only to prove that a corrected page flips AC1.
const GUIDE = process.env['HIKYO_STORIES_GUIDE_PAGE'] === undefined
  ? new URL('../../../docs/site/src/content/docs/docs/first-project.mdx', import.meta.url)
  : pathToFileURL(process.env['HIKYO_STORIES_GUIDE_PAGE']);
const CLI_REFERENCE = new URL('../../../docs/site/src/content/docs/docs/cli-reference.mdx', import.meta.url);

let seed: StorySeed;
let home: CliHome;
let work = '';
let guideHome: CliHome | undefined;
let guideWork = '';
/** AC1: the first command of the guide, as written, that failed; `undefined` when every one succeeded. */
let guideFailure: string | undefined;
let account: EnrolledAccount;
let ledger: TotpLedger;

/** What the guide's reader sees, captured while following it once in beforeAll. */
const seen = {
  afterOrgCreate: '',
  noFactorOrgCreate: { code: -1, text: '' },
  goodDeclaration: { code: -1, text: '' },
  malformedDeclaration: { code: -1, text: '' },
  set: '',
  getBeforePublish: '',
  matrixBeforePublish: '',
  publish: { code: -1, text: '' },
  get: '',
  diff: '',
  matrixAfterPublish: '',
};

const text = (result: CliResult) => `${result.stdout}${result.stderr}`;

/** A command of the guide with the instance and socket of this run filled in. */
async function guide(args: readonly string[], answers: readonly Answer[] = []): Promise<CliResult> {
  return answers.length === 0 ? hikyo(home, args) : onTerminal(home, args, answers);
}

const code = async () => ledger.next();

/** The matrix of a project as the browser shows it, signed in as the guide's account. */
async function matrixText(browser: Browser, org: string, project: string): Promise<string> {
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    await signInAs(page, account);
    await page.goto(`/orgs/${org}/projects/${project}/matrix`);
    await expect(page.getByRole('heading', { name: 'Environment matrix', level: 1 })).toBeVisible();
    await expect(page.getByRole('rowheader', { name: /LOG_LEVEL/ })).toBeVisible();
    return await page.locator('main').innerText();
  } finally {
    await context.close();
  }
}

test.beforeAll(async ({ browser, setupOnce }) => {
  // Three TOTP codes, two sign-ins and a device login: each later code waits for the next 30-second step.
  test.setTimeout(900_000);
  seed = readStorySeed();
  // Everything the criteria read is captured by following the guide once per run: a restarted worker reads it back
  // instead of enrolling another account and waiting for its authenticator steps again.
  const setup = await setupValue(setupOnce, 'us-eval-03', z.object({
    seen: z.object({
      afterOrgCreate: z.string(), noFactorOrgCreate: z.object({ code: z.number(), text: z.string() }), goodDeclaration: z.object({ code: z.number(), text: z.string() }), malformedDeclaration: z.object({ code: z.number(), text: z.string() }), set: z.string(),
      getBeforePublish: z.string(), matrixBeforePublish: z.string(), publish: z.object({ code: z.number(), text: z.string() }), get: z.string(), diff: z.string(), matrixAfterPublish: z.string(),
    }),
    guideFailure: z.string().optional(),
  }), async () => {
    // The trust entry the socket login records is named by the origin's host and port; the device login reuses it.
    home = newCliHome(new URL(seed.origin).host);
    work = mkdtempSync(join(tmpdir(), 'hikyo-guide-'));
    // AC1: the page itself, followed command by command in a home and with an account of its own.
    guideHome = newCliHome(new URL(seed.origin).host);
    guideWork = mkdtempSync(join(tmpdir(), 'hikyo-guide-literal-'));
    guideFailure = await followGuide(GUIDE, guideHome, seed, guideWork, await plainOperator(browser), browser);

    const user = await plainOperator(browser);
    // A retried worker re-runs this hook against the same instance, so names carry a suffix.
    const tag = randomBytes(3).toString('hex');
    const uriFile = join(work, 'hikyo-otpauth-uri');
    const trust: Answer = { when: 'Record it [y/N]', send: 'y' };
    const password: Answer = { when: 'assword', send: user.password };
    const login = ['login', seed.origin, '--local', '--as', user.username, '--socket', seed.cliSocket];

    // Step 1 to 2 of docs/site/.../first-project.mdx, in order, stopping at the first command that fails.
    const first = await guide(login, [trust, password]);
    // AC2: the same account, signed in but with no factor yet, tries `org create` the way the guide's reader might.
    const early = first.code !== 0 ? first : await guide(['org', 'create', '--name', `early-${tag}`]);
    seen.noFactorOrgCreate = { code: early.code, text: text(early) };
    if (early.code === 0) throw new Error(`setup: org create was accepted without a second factor:\n${text(early)}`);
    const enrol = first.code !== 0 ? first : await guide(['account', 'factor', 'enrol-totp', '--output-file', uriFile], [password]);
    if (first.code === 0 && enrol.code === 0) ledger = new TotpLedger(readFileSync(uriFile, 'utf8').trim(), new Date());
    const confirm = enrol.code !== 0 ? enrol : await guide(['account', 'factor', 'confirm-totp'], [{ when: 'ode', send: await code() }]);
    const stepUp = confirm.code !== 0 ? confirm : await guide(['account', 'factor', 'step-up'], [{ when: 'ode', send: await code() }]);
    const whoami = stepUp.code !== 0 ? stepUp : await guide(['whoami', '-o', 'json']);
    const created = whoami.code !== 0 ? whoami : await guide(['org', 'create', '--name', `demo-${tag}`, '-o', 'json']);
    expect(created.code, `setup: org create\n${text(created)}`).toBe(0);
    const org = zId.parse(JSON.parse(created.stdout)).id;
    const principal = zWhoami.parse(JSON.parse(whoami.stdout)).principal.id;
    account = { username: user.username, password: user.password, principal, ledger, bearer: '' };

    // Creating the organisation ended the session: the next command is the one the person types next.
    const afterOrg = await guide(['project', 'create', '--org', org, '--name', 'checkout', '-o', 'json']);
    seen.afterOrgCreate = text(afterOrg);

    // Recovery the CLI itself prints: browser-approved device login, then step up.
    const context = await browser.newContext();
    try {
      const page = await context.newPage();
      await signInAs(page, account);
      await approve(page, await startDeviceLogin(home, seed.origin));
    } finally {
      await context.close();
    }
    expect((await guide(['account', 'factor', 'step-up'], [{ when: 'ode', send: await code() }])).code).toBe(0);

    // Steps 3 to 6 of the guide.
    const project = zId.parse(JSON.parse((await guide(['project', 'create', '--org', org, '--name', 'checkout', '-o', 'json'])).stdout)).id;
    const envs = { development: '', production: '' };
    for (const name of ['development', 'production'] as const) {
      const made = await guide(['env', 'create', '--org', org, '--project', project, '--name', name, '-o', 'json']);
      expect(made.code, text(made)).toBe(0);
      envs[name] = zId.parse(JSON.parse(made.stdout)).id;
    }
    const context1 = await guide(['context', 'create', 'checkout-dev', '--instance', seed.origin, '--org', org, '--project', project, '--env', envs.development]);
    expect(context1.code, text(context1)).toBe(0);
    const key = ['--context', 'checkout-dev', '--name', 'LOG_LEVEL', '--classification', 'config'];
    const malformed = await guide(['key', 'create', '--context', 'checkout-dev', '--name', 'BROKEN', '--classification', 'config', '--declaration', '{"rule":{"type":"string",}}']);
    seen.malformedDeclaration = { code: malformed.code, text: text(malformed) };
    const declared = await guide(['key', 'create', ...key, '--declaration', '{"rule":{"type":"string"}}']);
    seen.goodDeclaration = { code: declared.code, text: text(declared) };
    const valueFile = join(work, 'log-level.txt');
    writeFileSync(valueFile, 'debug', { mode: 0o600 });
    const set = await guide(['values', 'set', 'LOG_LEVEL', '--context', 'checkout-dev', '--value-file', valueFile]);
    expect(set.code, text(set)).toBe(0);
    seen.set = text(set);
    seen.getBeforePublish = text(await guide(['values', 'get', 'LOG_LEVEL', '--context', 'checkout-dev']));
    expect(seen.getBeforePublish, 'setup: values get lists the key').toContain('LOG_LEVEL');
    seen.matrixBeforePublish = await matrixText(browser, org, project);
    const version = /--versions (\S+)/.exec(seen.set)?.[1] ?? '';
    const published = await guide(['values', 'publish', '--context', 'checkout-dev', '--versions', version]);
    seen.publish = { code: published.code, text: text(published) };
    seen.get = text(await guide(['values', 'get', 'LOG_LEVEL', '--context', 'checkout-dev']));
    seen.diff = text(await guide(['values', 'diff', '--context', 'checkout-dev', '--left', envs.development, '--right', envs.production]));
    seen.matrixAfterPublish = await matrixText(browser, org, project);
    return { seen, guideFailure };
  });
  Object.assign(seen, setup.seen);
  guideFailure = setup.guideFailure;
});

test.afterAll(() => {
  stopDeviceLogins();
  if (home !== undefined) removeCliHome(home);
  if (guideHome !== undefined) removeCliHome(guideHome);
  if (guideWork !== '') rmSync(guideWork, { recursive: true, force: true });
  if (work !== '') rmSync(work, { recursive: true, force: true });
});

criterion('US-EVAL-03/AC4', async () => {
  expect(seen.goodDeclaration.code, seen.goodDeclaration.text).toBe(0);
  expect(seen.malformedDeclaration.code).not.toBe(0);
  expect(seen.malformedDeclaration.text).toContain('/rule');
});

criterion('US-EVAL-03/AC7', async () => {
  // `values set` hands over the pending version and the command that publishes it; the matrix marks the draft.
  expect(seen.set).toMatch(/publish it with: .*hikyo values publish --versions \S+/);
  expect(seen.matrixBeforePublish).toMatch(/^draft$/m);
});

criterion('US-EVAL-03/AC8', async () => {
  expect(seen.publish.code, seen.publish.text).toBe(0);
  expect(seen.get).toMatch(/LOG_LEVEL\s+config\s+set\s+debug/);
  expect(seen.diff).toMatch(/LOG_LEVEL.*different.*set.*debug.*absent/);
  expect(seen.matrixAfterPublish).toContain('debug');
  expect(seen.matrixAfterPublish).not.toMatch(/unpublished|^draft$/m);
});

criterion('US-EVAL-03/AC1', async () => {
  expect(guideFailure, 'known gap #1784: the first command of first-project.mdx that fails when followed literally').toBeUndefined();
});

criterion('US-EVAL-03/AC2', async () => {
  expect(seen.noFactorOrgCreate.text, 'known gap #1853: the refusal says only "not found"').toMatch(/enrol-totp/);
});

criterion('US-EVAL-03/AC3', async () => {
  // The refusal must say the session ended and name the login that continues; today it is a bare "authentication required".
  expect(seen.afterOrgCreate, 'known gap #1780').toMatch(/(session|signed out|ended)[\s\S]*hikyo login/i);
});

criterion('US-EVAL-03/AC5', async () => {
  expect(seen.getBeforePublish, 'known gap #1801').toMatch(/draft|pending|staged|unpublished/i);
});

criterion('US-EVAL-03/AC6', async () => {
  const reference = readFileSync(CLI_REFERENCE, 'utf8');
  const missing = ['--local', '--socket', '--trust-file', '--ca-file', '--tls-profile', 'system-ca', 'pq-ca'].filter((flag) => !reference.includes(flag));
  expect(missing, 'known gap #1677: trust flags the CLI reference does not document').toEqual([]);
});
