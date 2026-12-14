import { existsSync, readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';

import { expect } from '@playwright/test';
import { criterion, test } from '@dunky13/assero-playwright';
import { z } from 'zod';

import { type EnrolledAccount } from '../fixtures/accounts.ts';
import { readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { newCliHome, removeCliHome, type CliHome, type CliResult } from './cli.ts';
import { apiAs, publishSecret } from './helpers-deva.ts';
import { hikyoIn } from './helpers-dev-b.ts';
import { storyAccount, publishedProject, removeSecretFiles, secretFile, type Project, setupValue, zCliResult, zProject } from './tenant.ts';

const SECRET_NAME = 'DB_PASSWORD';
const CANARY = 'canary-3f9a61c07b2d';
const zId = z.object({ id: z.string() });
const zAny = z.object({}).passthrough();
const zAccount = z.object({ id: z.string(), principal_id: z.string() });
const zMinted = z.object({ value: z.string(), credential: zId });
const zExport = z.object({ count: z.number(), items: z.array(z.object({ name: z.string() }).passthrough()) });

let seed: StorySeed;
let home: CliHome;
let admin: EnrolledAccount;
let target: Project;
let token = { id: '', value: '', file: '' };
// Each known-gap criterion's setup runs in beforeAll, so it reaches its assertion alone.
let revokedRefusal: CliResult;
let silentExport: CliResult;
let bundleExport: CliResult;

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
  // The CI job's one-time trust provisioning, without a terminal: the story harness's own bundle.
  const trust = await hikyoIn(home, ['context', 'create', 'stories', '--instance', 'stories', '--trust-file', home.trustFile]);
  expect(trust.code, trust.stderr).toBe(0);

  // The project, the credential and what the job saw are built once per run; a restarted worker reads them back.
  const setup = await setupValue(setupOnce, 'us-ci-01', z.object({
    target: zProject, tokenId: z.string(), tokenValue: z.string(), revokedRefusal: zCliResult, silentExport: zCliResult, bundleExport: zCliResult,
  }), async () => {
    target = await publishedProject(admin, seed.org);
    await publishSecret(admin, target, SECRET_NAME, CANARY);
    const api = apiAs(admin);
    const account = await api('POST', `${target.path}/service-accounts`, zAccount, { name: 'deploy', kind: 'workload' });
    await api('POST', `${target.path}/environments/${target.env}/grants`, zAny, { principal: account.principal_id, capability: 'read' });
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
    return { target, tokenId: token.id, tokenValue: token.value, revokedRefusal, silentExport, bundleExport };
  });
  ({ target, revokedRefusal, silentExport, bundleExport } = setup);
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
  const toStdout = await exportWith(token.file, '--reveal');
  expect(toStdout.code).not.toBe(0);
  expect(toStdout.stdout).not.toContain(CANARY);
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
  expect(revokedRefusal.stderr, 'known gap #1780').toMatch(/rejected[\s\S]*mint|mint[\s\S]*rejected/i);
});

criterion('US-CI-01/AC7', async () => {
  expect(bundleExport.code, `known gap #1822: ${bundleExport.stderr}`).toBe(0);
});

criterion('US-CI-01/AC8', async () => {
  expect(silentExport.stderr, 'known gap #1781: the omitted secret key is reported').toMatch(/not included|omitted|withheld|without --reveal/i);
});
