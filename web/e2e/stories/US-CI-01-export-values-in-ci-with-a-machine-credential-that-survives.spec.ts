import { existsSync, readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';

import { expect } from '@playwright/test';
import { criterion, test } from './story.ts';
import { z } from 'zod';

import { type EnrolledAccount } from '../fixtures/accounts.ts';
import { fixtureApiCall } from '../fixtures/api.ts';
import { readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { newCliHome, removeCliHome, type CliHome, type CliResult } from './cli.ts';
import { apiAs, grantMachineRead, publishSecret } from './helpers-deva.ts';
import { hikyoIn } from './helpers-dev-b.ts';
import { storyAccount, publishedProject, removeSecretFiles, secretFile, type Project, setupValue, zCliResult, zProject } from './tenant.ts';

const SECRET_NAME = 'DB_PASSWORD';
const CANARY = 'canary-3f9a61c07b2d';
const zId = z.object({ id: z.string() });
const zAny = z.looseObject({});
const zAccount = z.object({ id: z.string(), principal_id: z.string() });
const zMinted = z.object({ value: z.string(), credential: zId });
const zReauth = z.object({ session_token: z.string() });
const zExport = z.object({ count: z.number(), items: z.array(z.looseObject({ name: z.string() })) });

let seed: StorySeed;
let home: CliHome;
let admin: EnrolledAccount;
let target: Project;
let token = { id: '', value: '', file: '' };
// Each known-gap criterion's setup runs in beforeAll, so it reaches its assertion alone.
let revokedRefusal: CliResult;
let silentExport: CliResult;
let bundleExport: CliResult;
// AC5's control: a project whose machine credential may reveal, so the stdout refusal is the stdout protection alone.
let revealToFile: CliResult;
let revealedFile = '';
let revealToStdout: CliResult;

/** The job's target by flags, without `--instance`: a fresh runner names the instance in its environment. */
const scope = () => ['--org', target.org, '--project', target.project, '--env', target.env];

/** The job's export, as a CI step runs it: a context-less instance flag, the machine credential from a file. */
const exportWith = (tokenFile: string, ...more: string[]) =>
  hikyoIn(home, ['values', 'export', '--format', 'json', '--instance', 'stories', ...scope(), '--token-file', tokenFile, ...more]);

test.beforeAll(async ({ browser, setupOnce }) => {
  // Account enrolment can wait for the next TOTP step.
  test.setTimeout(120_000);
  seed = readStorySeed();
  home = newCliHome();
  admin = await storyAccount(setupOnce, browser, 'ci01-admin', 'org-admin', true);
  const granter = await storyAccount(setupOnce, browser, 'ci01-grant', 'org-admin', true);
  // Its own persona: opening a reveal window replaces the session it signs in with.
  const revealAdmin = await storyAccount(setupOnce, browser, 'ci01-reveal', 'org-admin', true);
  // The CI job's one-time trust provisioning, without a terminal: the story harness's own bundle.
  const trust = await hikyoIn(home, ['context', 'create', 'stories', '--instance', 'stories', '--trust-file', home.trustFile]);
  expect(trust.code, trust.stderr).toBe(0);

  // The project, the credential and what the job saw are built once per run; a restarted worker reads them back.
  const setup = await setupValue(setupOnce, 'us-ci-01', z.object({
    target: zProject, tokenId: z.string(), tokenValue: z.string(), revokedRefusal: zCliResult, silentExport: zCliResult, bundleExport: zCliResult,
    revealToFile: zCliResult, revealedFile: z.string(), revealToStdout: zCliResult,
  }), async () => {
    target = await publishedProject(admin, seed.org);
    await publishSecret(admin, target, SECRET_NAME, CANARY);
    const api = apiAs(admin);
    const account = await api('POST', `${target.path}/service-accounts`, zAccount, { name: 'deploy', kind: 'workload' });
    await grantMachineRead(granter, target.path, target.env, account.principal_id);
    const mint = async () => {
      const minted = await api('POST', `${target.path}/service-accounts/${account.id}/credentials`, zMinted, {});
      return { id: minted.credential.id, value: minted.value, file: secretFile(minted.value) };
    };
    token = await mint();

    // AC8: the same job with no --reveal. The control is that it succeeded and carried the config key.
    silentExport = await exportWith(token.file);
    expect(silentExport.code, silentExport.stderr).toBe(0);
    expect(zExport.parse(JSON.parse(silentExport.stdout)).items.map((item) => item.name)).toContain('LOG_LEVEL');

    // AC3: a credential that worked, was revoked, and is then presented.
    const doomed = await mint();
    expect((await exportWith(doomed.file)).code).toBe(0);
    await api('DELETE', `${target.path}/service-accounts/${account.id}/credentials/${doomed.id}`, zAny);
    revokedRefusal = await exportWith(doomed.file);
    expect(revokedRefusal.code).not.toBe(0);

    // AC7: a fresh runner, which has only the bundle and environment variables, as the trust-store error advises.
    const runner = newCliHome('runner');
    try {
      bundleExport = await hikyoIn(runner, ['values', 'export', '--format', 'json', ...scope(), '--token-file', token.file], {
        env: { HIKYO_INSTANCE: seed.origin, HIKYO_TRUST_BUNDLE: runner.trustFile },
      });
    } finally {
      removeCliHome(runner);
    }

    // AC5: a project whose machine credential may reveal (opt-in on, reveal grant), exported with --reveal to a file and then to stdout.
    const open = await publishedProject(revealAdmin, seed.org);
    await publishSecret(revealAdmin, open, SECRET_NAME, CANARY);
    const revealApi = apiAs(revealAdmin);
    const openAccount = await revealApi('POST', `${open.path}/service-accounts`, zAccount, { name: 'deploy', kind: 'workload' });
    const window = await revealApi('POST', '/api/v1/auth/reauth/totp', zReauth, { environment_id: open.env, code: await revealAdmin.ledger.next() });
    const underWindow = <T>(method: string, path: string, schema: z.ZodType<T>, body?: Record<string, unknown>) =>
      fixtureApiCall(window.session_token, method, path, schema, body);
    await underWindow('POST', `${open.path}/environments/${open.env}/grants`, zAny, { principal: openAccount.principal_id, capability: 'read' });
    const openMinted = await underWindow('POST', `${open.path}/service-accounts/${openAccount.id}/credentials`, zMinted, {});
    await underWindow('PUT', `${open.path}/machine-reveal`, zAny, { enabled: true });
    await fixtureApiCall(window.session_token, 'POST', `${open.path}/environments/${open.env}/grants`, zAny, { principal: openAccount.principal_id, capability: 'reveal' });
    const openToken = secretFile(openMinted.value);
    const revealedPath = join(dirname(openToken), 'revealed.json');
    const revealArgs = ['values', 'export', '--format', 'json', '--instance', 'stories', '--org', open.org, '--project', open.project, '--env', open.env, '--token-file', openToken, '--reveal'];
    revealToFile = await hikyoIn(home, [...revealArgs, '--output-file', revealedPath]);
    revealedFile = existsSync(revealedPath) ? readFileSync(revealedPath, 'utf8') : '';
    revealToStdout = await hikyoIn(home, revealArgs);
    return { target, tokenId: token.id, tokenValue: token.value, revokedRefusal, silentExport, bundleExport, revealToFile, revealedFile, revealToStdout };
  });
  ({ target, revokedRefusal, silentExport, bundleExport, revealToFile, revealedFile, revealToStdout } = setup);
  token = { id: setup.tokenId, value: setup.tokenValue, file: secretFile(setup.tokenValue) };
});

test.afterAll(() => {
  removeSecretFiles();
  if (home !== undefined) removeCliHome(home);
});

criterion('US-CI-01/AC4', async () => {
  for (const flag of ['--insecure', '--insecure-skip-verify', '--skip-tls-verify', '--no-verify-tls']) {
    const result = await exportWith(token.file, flag);
    expect(result.code, `${flag}: ${result.stderr}`).not.toBe(0);
    expect(result.stderr, flag).toMatch(/not defined/);
  }
  // An origin the CLI has no trust for is refused even when the environment asks for an insecure mode.
  const stranger = newCliHome('stranger');
  try {
    const refused = await hikyoIn(stranger, ['values', 'export', ...scope(), '--token-file', token.file], {
      env: { HIKYO_INSTANCE: seed.origin, HIKYO_INSECURE: '1', HIKYO_TLS_INSECURE: '1' },
    });
    expect(refused.code).not.toBe(0);
    expect(refused.stdout).not.toContain('LOG_LEVEL');
  } finally {
    removeCliHome(stranger);
  }
});

criterion('US-CI-01/AC5', async () => {
  // Secrets reach a log only through stdout, so stdout must refuse them: --reveal needs a file or an explicit opt-in.
  // The control is a credential that may reveal: it writes the secret to a file, so the stdout refusal is the stdout protection alone.
  expect(revealToFile.code, revealToFile.stderr).toBe(0);
  expect(revealedFile).toContain(CANARY);
  expect(revealToStdout.code).not.toBe(0);
  expect(revealToStdout.stderr).toMatch(/no permitted destination/);
  expect(revealToStdout.stdout).not.toContain(CANARY);
  // Maximum verbosity prints neither the credential nor any value.
  const loud = await hikyoIn(home, ['-vvv', 'values', 'export', '--format', 'json', '--instance', 'stories', ...scope(), '--token-file', token.file]);
  expect(loud.code, loud.stderr).toBe(0);
  for (const log of [loud.stdout, loud.stderr]) {
    expect(log).not.toContain(CANARY);
    expect(log).not.toContain(token.value);
  }
});

criterion('US-CI-01/AC6', async () => {
  const outputFile = join(dirname(secretFile('')), 'exported.json');
  const refused = await exportWith(token.file, '--reveal', '--output-file', outputFile);
  expect(refused.code, refused.stdout).not.toBe(0);
  // The project's machine-reveal opt-in is off, so the refusal must name that setting.
  expect(refused.stderr).toMatch(/machine-reveal/i);
  // Nothing was written with the secret blank.
  expect(existsSync(outputFile) ? readFileSync(outputFile, 'utf8') : '').not.toContain(SECRET_NAME);
});

criterion('US-CI-01/AC3', async () => {
  // Both halves are required: that the credential was rejected, and how to mint a new one.
  expect(revokedRefusal.stderr).toMatch(/rejected[\s\S]*mint|mint[\s\S]*rejected/i);
});

criterion('US-CI-01/AC7', async () => {
  expect(bundleExport.code, `known gap #1822: ${bundleExport.stderr}`).toBe(0);
});

criterion('US-CI-01/AC8', async () => {
  expect(silentExport.stderr, 'the omitted secret key is reported').toMatch(/not included|omitted|withheld|without --reveal/i);
});
