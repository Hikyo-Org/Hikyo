import { spawn } from 'node:child_process';
import { chmodSync, copyFileSync, cpSync, existsSync, mkdtempSync, readFileSync, realpathSync, rmSync, truncateSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { randomBytes } from 'node:crypto';

import { expect } from '@playwright/test';
import { criterion, test } from '@dunky13/assero-playwright';
import { z } from 'zod';

import { type EnrolledAccount } from '../fixtures/accounts.ts';
import { fixtureApiCall } from '../fixtures/api.ts';
import { BASE_URL, fixtureEnvironment, readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { approve, hikyo, hikyoOnHost, newCliHome, removeCliHome, startDeviceLogin, stopDeviceLogins, type CliHome, type CliResult } from './cli.ts';
import { createScratchDatabase, dropScratchDatabase } from './pg-scratch.ts';
import { publishedProject, setupValue, signInOnce, storyAccount, zCliResult, zProject } from './tenant.ts';

const zDoctor = z.object({
  status: z.string(),
  findings: z.array(z.object({ code: z.string(), severity: z.string(), message: z.string() }).passthrough()),
});
const zDrill = z.object({
  ok: z.boolean(), failed_step: z.string(), backup_created_at: z.string(), rto_met: z.boolean(),
  values_readable: z.boolean(), credential: z.boolean(),
});
const zValues = z.object({ items: z.array(z.object({}).passthrough()), count: z.number() });
const zBoot = z.object({ served: z.boolean(), output: z.string() });
type Boot = z.infer<typeof zBoot>;

let seed: StorySeed;
let home: CliHome;
let operator: EnrolledAccount;
/** Per-worker temporary files (escrow copies); the setup's own files never outlive it. */
const scratchDirs: string[] = [];

const zSetup = z.object({
  project: zProject,
  liveBefore: z.string(), liveAfter: z.string(), drill: zCliResult, failedDrill: zCliResult,
  damaged: z.array(z.object({ label: z.string(), result: zCliResult, targetLeft: z.boolean() })),
  copiedRestore: zCliResult, copiedBoot: zBoot, refill: zCliResult,
  freshRestore: zCliResult, freshBoot: zBoot,
});
let setup: z.infer<typeof zSetup>;

/** A private (0700, canonical) directory: development custody refuses anything looser, and the CLI socket path must be canonical. */
function privateDir(prefix: string): string {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), prefix)));
  chmodSync(dir, 0o700);
  return dir;
}

/** The environment of a server host whose state lives in `dir` and whose datastore is `db`, shaped like the suite's own. */
function hostEnvironment(dir: string, db: string, origin = BASE_URL): NodeJS.ProcessEnv {
  return { ...fixtureEnvironment('stories', dir, origin), HIKYO_DB: db };
}

/** The suite instance's own host: its datastore, dev root key and upgrade custody. */
const live = (args: readonly string[]): Promise<CliResult> =>
  hikyoOnHost(fixtureEnvironment('stories', seed.instanceDir, BASE_URL), seed.instanceDir, args);

/** A private 0600 copy of the instance's dev root key, as recovered from separate custody. */
function rootKeyCopy(dir: string): string {
  const file = join(dir, 'recovered-root');
  copyFileSync(join(seed.instanceDir, 'hikyo-dev.rootkey'), file);
  chmodSync(file, 0o600);
  return file;
}

async function freePort(): Promise<number> {
  const server = createServer();
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  const address = server.address();
  await new Promise<void>((resolve) => server.close(() => resolve()));
  if (address === null || typeof address === 'string') throw new Error('no TCP port was assigned');
  return address.port;
}

/** Start `hikyo server --dev` on a restored host and report whether it serves; it is stopped either way. */
async function boot(dir: string, db: string): Promise<Boot> {
  const port = await freePort();
  const origin = `http://localhost:${String(port)}`;
  const child = spawn(readStorySeed().binary, ['server', '--dev', '--listen', `127.0.0.1:${String(port)}`, '--operational-listen', '127.0.0.1:0'],
    { cwd: dir, env: hostEnvironment(dir, db, origin), stdio: ['ignore', 'pipe', 'pipe'] });
  let output = '';
  const served = await new Promise<boolean>((resolve, reject) => {
    // A bound, not a wait for flakiness: a booting server prints one of the two lines within seconds.
    const timer = setTimeout(() => resolve(false), 60_000);
    const read = (chunk: Buffer): void => {
      output += chunk.toString();
      if (output.includes('server ready')) { clearTimeout(timer); resolve(true); }
    };
    child.stdout.on('data', read);
    child.stderr.on('data', read);
    child.once('error', (error) => { clearTimeout(timer); reject(error); });
    child.once('exit', () => { clearTimeout(timer); resolve(false); });
  });
  if (child.exitCode === null) {
    const exited = new Promise((resolve) => child.once('exit', resolve));
    child.kill();
    await exited;
  }
  const verdict = /startup failed.*|server ready.*/.exec(output)?.[0] ?? output.slice(-400);
  return { served, output: verdict };
}

test.beforeAll(async ({ browser, setupOnce }) => {
  // Two personas (each may wait for a TOTP step), an export, two drills, six restores and two server boots.
  test.setTimeout(420_000);
  seed = readStorySeed();
  home = newCliHome();
  const owner = await storyAccount(setupOnce, browser, 'ops04-owner', 'org-admin', true);
  operator = await storyAccount(setupOnce, browser, 'ops04-operator', 'instance', true);

  setup = await setupValue(setupOnce, 'us-ops-04', zSetup, async () => {
    const project = await publishedProject(owner, seed.org);
    // Global setup resolved the suite's DSN into the environment every worker inherits.
    const suiteDsn = process.env['HIKYO_STORIES_POSTGRES_DSN'] ?? '';
    if (suiteDsn === '') throw new Error('HIKYO_STORIES_POSTGRES_DSN is not set in the worker');
    const work = privateDir('hikyo-story-ops04-');
    const databases: string[] = [];
    // Every host directory holds a root key copy or restored state; all are removed with `work`, whatever happens.
    const hosts: string[] = [];
    const hostDir = (prefix: string): string => { const dir = privateDir(prefix); hosts.push(dir); return dir; };
    const scratch = async (label: string): Promise<string> => {
      const dsn = await createScratchDatabase(suiteDsn, label);
      databases.push(dsn);
      return dsn;
    };
    try {
      // Journey 1-2: a backup identity, and an export of this instance to its recipient. A second identity is the wrong key.
      const identity = join(work, 'identity');
      const wrongIdentity = join(work, 'other-identity');
      const minted = await live(['backup', '--dev', 'keygen', '--output-file', identity]);
      const other = await live(['backup', '--dev', 'keygen', '--output-file', wrongIdentity]);
      expect(other.code, other.stderr).toBe(0);
      const recipient = /public recipient \(safe to configure\): (age1\S+)/.exec(minted.stderr)?.[1];
      expect(recipient, minted.stderr).toBeDefined();
      const exported = await live(['backup', '--dev', 'export', '--out', join(work, 'out'), '--recipient', recipient ?? '']);
      expect(exported.code, exported.stderr).toBe(0);
      const archive = /wrote (\S+\.age) /.exec(exported.stderr)?.[1] ?? '';
      expect(existsSync(archive), exported.stderr).toBe(true);

      // AC6: a flipped byte, a truncated file and the wrong identity, each restored into a fresh SQLite target.
      const flipped = join(work, 'flipped.age');
      const bytes = readFileSync(archive);
      bytes.writeUInt8(bytes.readUInt8(bytes.length >> 1) ^ 1, bytes.length >> 1);
      writeFileSync(flipped, bytes, { mode: 0o600 });
      const truncated = join(work, 'truncated.age');
      copyFileSync(archive, truncated);
      truncateSync(truncated, bytes.length >> 1);
      const damaged = [];
      const cases: [string, string, string][] = [['flipped byte', flipped, identity], ['truncated', truncated, identity], ['wrong identity', archive, wrongIdentity]];
      for (const [label, from, key] of cases) {
        const host = hostDir('hikyo-story-ops04-host-');
        const target = join(host, 'restored.db');
        const result = await hikyoOnHost(hostEnvironment(host, `sqlite:${target}`), host, ['restore', '--dev', 'run', '--from', from, '--identity-file', key]);
        damaged.push({ label, result, targetLeft: existsSync(target) });
      }

      // AC7 and AC4: a second host holding copies of this host's custody and root key restores into an empty database
      // (that works), tries to serve it, then restores again into the now non-empty database.
      const copied = hostDir('hikyo-story-ops04-copied-');
      cpSync(join(seed.instanceDir, 'development-upgrade'), join(copied, 'development-upgrade'), { recursive: true });
      copyFileSync(join(seed.instanceDir, 'hikyo-dev.rootkey'), join(copied, 'hikyo-dev.rootkey'));
      const restoredDb = await scratch('ops04_copied');
      const onCopied = (args: readonly string[]) => hikyoOnHost(hostEnvironment(copied, restoredDb), copied, args);
      const copiedRestore = await onCopied(['restore', '--dev', 'run', '--from', archive, '--identity-file', identity]);
      expect(copiedRestore.code, `the copied-custody restore that AC4 and AC7 start from failed:\n${copiedRestore.stderr}`).toBe(0);
      const copiedBoot = await boot(copied, restoredDb);
      const refill = await onCopied(['restore', '--dev', 'run', '--from', archive, '--identity-file', identity]);

      // AC5, journey 3: a drill the non-empty database refuses, then one into an empty database, with the live project
      // read before and after. The passing drill runs last, so it is the one the instance records as its latest.
      const drillInto = async (dsn: string) => {
        const dsnFile = join(work, `${randomBytes(4).toString('hex')}.dsn`);
        writeFileSync(dsnFile, dsn, { mode: 0o600 });
        return live(['restore', '--dev', 'drill', '--from', archive, '--identity-file', identity,
          '--root-key-file', rootKeyCopy(work), '--principal', owner.principal, '--project', `${project.org}/${project.project}`,
          '--target-postgres-dsn-file', dsnFile, '-o', 'json']);
      };
      const valuesPath = `${project.path}/environments/${project.env}/values`;
      const liveBefore = JSON.stringify(await fixtureApiCall(owner.bearer, 'GET', valuesPath, zValues));
      const failedDrill = await drillInto(restoredDb);
      const drill = await drillInto(await scratch('ops04_drill'));
      const liveAfter = JSON.stringify(await fixtureApiCall(owner.bearer, 'GET', valuesPath, zValues));

      // AC1, journey 5: a new host with only the archive, the backup identity and the root key.
      const fresh = hostDir('hikyo-story-ops04-fresh-');
      copyFileSync(join(seed.instanceDir, 'hikyo-dev.rootkey'), join(fresh, 'hikyo-dev.rootkey'));
      const freshDb = await scratch('ops04_fresh');
      const freshRestore = await hikyoOnHost(hostEnvironment(fresh, freshDb), fresh, ['restore', '--dev', 'run', '--from', archive, '--identity-file', identity]);
      const freshBoot = freshRestore.code === 0 ? await boot(fresh, freshDb) : { served: false, output: 'not started: the restore failed' };

      return { project, liveBefore, liveAfter, drill, failedDrill, damaged, copiedRestore, copiedBoot, refill, freshRestore, freshBoot };
    } finally {
      for (const dir of [...hosts, work]) rmSync(dir, { recursive: true, force: true });
      for (const dsn of databases) await dropScratchDatabase(dsn);
    }
  });

  // The operator's CLI session, for doctor.
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    await signInOnce(page, operator);
    await approve(page, await startDeviceLogin(home, seed.origin));
  } finally {
    await context.close();
  }
});

test.afterAll(() => {
  stopDeviceLogins();
  for (const dir of scratchDirs.splice(0)) rmSync(dir, { recursive: true, force: true });
  if (home !== undefined) removeCliHome(home);
});

/** `hikyo doctor -o json`; it exits non-zero when any finding is an error, and prints the findings either way. */
async function doctor(): Promise<z.infer<typeof zDoctor>> {
  const result = await hikyo(home, ['doctor', '-o', 'json', '--instance', 'stories']);
  expect(result.stdout, result.stderr).not.toBe('');
  return zDoctor.parse(JSON.parse(result.stdout));
}

const finding = (report: z.infer<typeof zDoctor>, code: string) => report.findings.find((item) => item.code === code);

criterion('US-OPS-04/AC3', async () => {
  // The suite instance runs the in-process schedule (HIKYO_BACKUP_RECIPIENTS and HIKYO_BACKUP_DIR), whose startup catch-up exports once.
  const rpo = finding(await doctor(), 'backup-rpo');
  expect(rpo?.severity, rpo?.message).toBe('ok');
  expect(rpo?.message).toMatch(/^newest export is .+ old \(RPO .+\)$/);
});

criterion('US-OPS-04/AC4', async () => {
  const { refill } = setup;
  expect(refill.code, refill.stderr).not.toBe(0);
  expect(refill.stderr).toContain('restore target is not an empty datastore');
});

criterion('US-OPS-04/AC6', async () => {
  for (const { label, result, targetLeft } of setup.damaged) {
    expect(result.code, `${label}: ${result.stderr}`).not.toBe(0);
    expect(result.stderr, label).toMatch(label === 'wrong identity'
      ? /identity did not match any of the recipients/
      : /container failed to authenticate: .*corrupted or tampered with/);
    expect(targetLeft, `${label}: the refused restore left a target behind`).toBe(false);
  }
});

criterion('US-OPS-04/AC8', async () => {
  const dir = privateDir('hikyo-story-ops04-escrow-');
  scratchDirs.push(dir);
  expect(finding(await doctor(), 'root-escrow')?.severity, 'the escrow warning before any verify').toBe('warn');
  // Refusals name what to do: use a separate custody copy, or the key that belongs to this datastore.
  const same = await live(['escrow', '--dev', 'verify', '--root-key-file', join(seed.instanceDir, 'hikyo-dev.rootkey'), '--assert-separate-custody']);
  expect(same.code).not.toBe(0);
  expect(same.stderr).toContain('escrow root must be a separate custody file');
  const wrongKey = join(dir, 'wrong-root');
  writeFileSync(wrongKey, `${randomBytes(32).toString('hex')}\n`, { mode: 0o600 });
  const wrong = await live(['escrow', '--dev', 'verify', '--root-key-file', wrongKey, '--assert-separate-custody']);
  expect(wrong.code).not.toBe(0);
  expect(wrong.stderr).toContain('root key does not match this datastore');
  const verified = await live(['escrow', '--dev', 'verify', '--root-key-file', rootKeyCopy(dir), '--assert-separate-custody']);
  expect(verified.code, verified.stderr).toBe(0);
  expect(finding(await doctor(), 'root-escrow')?.severity, 'the escrow warning after a passing verify').toBe('ok');
});

criterion('US-OPS-04/AC5', async () => {
  const { drill, failedDrill, liveBefore, liveAfter } = setup;
  expect(drill.code, drill.stderr).toBe(0);
  const passed = zDrill.parse(JSON.parse(drill.stdout));
  expect(passed).toMatchObject({ ok: true, failed_step: '', rto_met: true, values_readable: true, credential: true });
  expect(Number.isNaN(Date.parse(passed.backup_created_at)), passed.backup_created_at).toBe(false);
  // A drill into a used target fails, says where, and still names the backup it rehearsed.
  expect(failedDrill.code).not.toBe(0);
  expect(zDrill.parse(JSON.parse(failedDrill.stdout))).toMatchObject({
    ok: false, failed_step: 'preflight', rto_met: false, backup_created_at: passed.backup_created_at,
  });
  expect(liveAfter, 'the drills changed the live project').toBe(liveBefore);
});

criterion('US-OPS-04/AC1', async () => {
  // shortcut: stops once the restored host serves; when #1791 is fixed, sign in there and read the restored value and audit.
  const { freshRestore, freshBoot } = setup;
  expect(freshRestore.code === 0 && freshBoot.served,
    `known gap #1791: a fresh host restore should serve; restore: ${freshRestore.stderr.trim()}; boot: ${freshBoot.output}`).toBe(true);
});

criterion('US-OPS-04/AC2', async () => {
  const docs = readFileSync(new URL('../../../docs/site/src/content/docs/docs/backup-and-restore.mdx', import.meta.url), 'utf8');
  const custody = /^## Custody separation\n([\s\S]*?)^## /m.exec(docs)?.[1] ?? '';
  expect(/operator pin/i.test(custody) && /installation state/i.test(custody),
    'known gap #1791: the custody section should list the operator pin and installation state a fresh host needs').toBe(true);
});

criterion('US-OPS-04/AC7', async () => {
  // shortcut: a restored instance cannot serve yet, so `rotation list` cannot be asked; when #1791 is fixed this
  // passes as gap-fixed, and the setup must then create a rotation before the export and assert its RESTORE HOLD line.
  const { copiedBoot } = setup;
  expect(copiedBoot.served, `known gap #1791: the restored instance should serve so \`rotation list\` can report held rotations; ${copiedBoot.output}`).toBe(true);
});
