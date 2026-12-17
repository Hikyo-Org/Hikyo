import { chmodSync, copyFileSync, cpSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, realpathSync, rmSync, truncateSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { randomBytes } from 'node:crypto';

import { criterion, expect, test, type Story } from './story.ts';
import { zAuditPage, zLoginResult, zOrg, zTotpEnrolStartResult, zValueList } from '@hikyo/zod';
import { z } from 'zod';

import { TotpLedger, type EnrolledAccount } from '../fixtures/accounts.ts';
import { fixtureApiCall } from '../fixtures/api.ts';
import { BASE_URL, fixtureEnvironment, readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { hikyo, newCliHome, publicRecipient, removeCliHome, type CliHome, type CliResult } from './cli.ts';
import { createFirstAdmin, DEV_ROOT_KEY, lanePort, run, serve, until } from './containers.ts';
import { onTerminal } from './helpers-terminal.ts';
import { createScratchDatabase, dropScratchDatabase, scratchDsn, scratchName, scratchUnavailable } from './pg-scratch.ts';
import { privateStatePath, publishedProject, setupValue, storyAccount, zCliResult, zProject } from './tenant.ts';

const zDoctor = z.object({
  status: z.string(),
  findings: z.array(z.object({ code: z.string(), severity: z.string(), message: z.string() }).passthrough()),
});
const zDrill = z.object({
  ok: z.boolean(), failed_step: z.string(), backup_created_at: z.string(), rto_met: z.boolean(),
  values_readable: z.boolean(), credential: z.boolean(),
});
const zFinding = z.object({ severity: z.string(), message: z.string() }).optional();
const zBoot = z.object({ served: z.boolean(), output: z.string() });

/** This story's own instance (AC3, AC8) and, one after another, the restored hosts; each with its operational port after it. */
const PRIVATE_PORT = lanePort(16);
const RESTORED_PORT = lanePort(18);

/** AC3 and AC8, observed on the story's own instance: its scheduler, doctor and escrow state are nobody else's. */
const zPrivate = z.object({
  scheduledArchives: z.array(z.string()), rpo: zFinding, escrowBefore: zFinding, escrowAfter: zFinding,
  sameFile: zCliResult, wrongKey: zCliResult, verified: zCliResult,
});
/** The restores into scratch PostgreSQL databases (AC1, AC4, AC5). */
const zRestores = z.object({
  liveBefore: z.string(), liveAfter: z.string(), drill: zCliResult, failedDrill: zCliResult,
  copiedRestore: zCliResult, refill: zCliResult,
  freshRestore: zCliResult, freshBoot: zBoot,
  /** What the restored fresh host serves to the reconciled owner, or why it could not be read. */
  freshData: z.object({ org: z.string(), values: z.string(), auditEvents: z.number() }).or(z.object({ error: z.string() })).optional(),
});
const zSetup = z.object({
  project: zProject,
  private: zPrivate,
  damaged: z.array(z.object({ label: z.string(), result: zCliResult, targetLeft: z.boolean() })),
  /** Set when scratch databases cannot be made here; the restore criteria are then `assumption-unmet`. */
  restores: zRestores.or(z.object({ unavailable: z.string() })),
});
let setup: z.infer<typeof zSetup>;

/**
 * What the setup owns outside its worker: host directories (root key copies, restored state) and scratch databases.
 * Each is recorded before it is made (a directory as soon as it exists), so a setup interrupted before its cleanup
 * leaves a record the next setup retires first. The record goes once everything in it is gone.
 */
const OWNED = privateStatePath('ops04-owned');
const zOwned = z.object({ dirs: z.array(z.string()), databases: z.array(z.string()) });
type Owned = z.infer<typeof zOwned>;

function readOwned(): Owned {
  return existsSync(OWNED) ? zOwned.parse(JSON.parse(readFileSync(OWNED, 'utf8'))) : { dirs: [], databases: [] };
}

function own(kind: keyof Owned, item: string): void {
  const owned = readOwned();
  owned[kind].push(item);
  writeFileSync(OWNED, JSON.stringify(owned), { mode: 0o600 });
}

/** Remove every recorded directory and drop every recorded database, even after one drop fails; the first failure is thrown. */
async function retireOwned(suiteDsn: string): Promise<void> {
  const { dirs, databases } = readOwned();
  for (const dir of dirs) rmSync(dir, { recursive: true, force: true });
  const drops = await Promise.allSettled(databases.map((dsn) => dropScratchDatabase(suiteDsn, dsn)));
  const failed = drops.find((settled): settled is PromiseRejectedResult => settled.status === 'rejected');
  if (failed !== undefined) {
    writeFileSync(OWNED, JSON.stringify({ dirs: [], databases }), { mode: 0o600 });
    throw new Error('dropping a scratch database failed', { cause: failed.reason });
  }
  rmSync(OWNED, { force: true });
}

/** A private (0700, canonical) directory: development custody refuses anything looser, and the CLI socket path must be canonical. */
function privateDir(prefix: string): string {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), prefix)));
  own('dirs', dir);
  chmodSync(dir, 0o700);
  return dir;
}

/** The environment of a server host whose state lives in `dir` and whose datastore is `db`, shaped like the suite's own. */
function hostEnvironment(dir: string, db: string, origin = BASE_URL): NodeJS.ProcessEnv {
  return { ...fixtureEnvironment('stories', dir, origin), HIKYO_DB: db };
}

/** A host-only operator verb on the host whose state lives in `dir`, as an operator runs it there. */
const onHost = (dir: string, env: NodeJS.ProcessEnv, args: readonly string[]): Promise<CliResult> => run(readStorySeed().binary, args, { cwd: dir, env });

/** A private 0600 copy of the dev root key in `from`, as recovered from separate custody. */
function rootKeyCopy(from: string, into: string): string {
  const file = join(into, `recovered-root-${randomBytes(3).toString('hex')}`);
  copyFileSync(join(from, DEV_ROOT_KEY), file);
  chmodSync(file, 0o600);
  return file;
}

/** `hikyo server --dev` on a host, on the restored hosts' ports; `whileServing` runs while it serves. */
function bootRestored<T>(dir: string, db: string, whileServing: (origin: string) => Promise<T>) {
  const origin = `http://localhost:${String(RESTORED_PORT)}`;
  return serve(readStorySeed().binary, ['server', '--dev', '--listen', `127.0.0.1:${String(RESTORED_PORT)}`, '--operational-listen', `127.0.0.1:${String(RESTORED_PORT + 1)}`],
    { cwd: dir, env: hostEnvironment(dir, db, origin) }, () => whileServing(origin));
}

/** The line that says how a boot ended, for a failure message. */
const verdict = (output: string): string => /startup failed.*|refusing to serve.*|server ready.*/.exec(output)?.[0] ?? output.slice(-400);

/** `hikyo doctor -o json`; it exits non-zero when any finding is an error, and prints the findings either way. */
async function doctor(home: CliHome, instance: string): Promise<z.infer<typeof zDoctor>> {
  const result = await hikyo(home, ['doctor', '-o', 'json', '--instance', instance]);
  if (result.stdout === '') throw new Error(`doctor printed nothing: ${result.stderr}`);
  return zDoctor.parse(JSON.parse(result.stdout));
}

const finding = (report: z.infer<typeof zDoctor>, code: string) => {
  const found = report.findings.find((item) => item.code === code);
  return found === undefined ? undefined : { severity: found.severity, message: found.message };
};

async function postJson<T>(url: string, schema: z.ZodType<T>, body: Record<string, unknown>): Promise<T> {
  const response = await fetch(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
  if (!response.ok) throw new Error(`POST ${url} answered ${String(response.status)}: ${(await response.text()).slice(0, 300)}`);
  return schema.parse(response.status === 204 ? {} : await response.json());
}

/**
 * The first administrator of a fresh `server --dev`, the way the README's quick start makes one: `admin create`,
 * the credential, a socket login, then an authenticator and a step-up. Returns its signed-in CLI home.
 */
async function firstAdmin(dir: string, env: NodeJS.ProcessEnv, origin: string): Promise<CliHome> {
  const socket = env['HIKYO_CLI_SOCKET'];
  if (socket === undefined) throw new Error('the host environment has no HIKYO_CLI_SOCKET');
  const username = 'ops04-operator';
  const password = randomBytes(24).toString('base64url');
  const authorityFile = join(dir, 'authority');
  await createFirstAdmin(readStorySeed().binary, dir, env, PRIVATE_PORT + 1, username, authorityFile);
  await postJson(`${origin}/api/v1/auth/credential/establish`, z.object({}), { authority: readFileSync(authorityFile, 'utf8').trim(), password });
  rmSync(authorityFile);
  const home = newCliHome(new URL(origin).host, { origin, cliSocket: socket });
  try {
    const typed = { when: 'assword', send: password };
    const login = await onTerminal(home, ['login', origin, '--local', '--as', username, '--socket', socket], [{ when: 'Record it [y/N]', send: 'y' }, typed]);
    if (login.code !== 0) throw new Error(`login --local failed: ${login.stdout}`);
    const uriFile = join(home.root, 'otpauth');
    const enrol = await onTerminal(home, ['account', 'factor', 'enrol-totp', '--output-file', uriFile], [typed]);
    if (enrol.code !== 0) throw new Error(`enrol-totp failed: ${enrol.stdout}`);
    const ledger = new TotpLedger(readFileSync(uriFile, 'utf8').trim(), new Date());
    for (const verb of ['confirm-totp', 'step-up']) {
      const done = await onTerminal(home, ['account', 'factor', verb], [{ when: 'ode', send: () => ledger.next() }]);
      if (done.code !== 0) throw new Error(`${verb} failed: ${done.stdout}`);
    }
    return home;
  } catch (error) {
    removeCliHome(home);
    throw error;
  }
}

/**
 * AC3 and AC8 on the story's own `server --dev` (SQLite), which runs the in-process schedule an operator configures:
 * HIKYO_BACKUP_RECIPIENTS and HIKYO_BACKUP_DIR. Nothing takes a manual export on this host, so a fresh `backup-rpo`
 * can only come from the scheduler's startup export.
 */
async function privateInstance(dir: string, recipient: string): Promise<z.infer<typeof zPrivate>> {
  const backups = join(dir, 'backups');
  mkdirSync(backups, { mode: 0o700 });
  const origin = `http://localhost:${String(PRIVATE_PORT)}`;
  const env = { ...hostEnvironment(dir, `sqlite:${join(dir, 'hikyo.db')}`, origin), HIKYO_BACKUP_RECIPIENTS: recipient, HIKYO_BACKUP_DIR: backups };
  const booted = await serve(readStorySeed().binary, ['server', '--dev', '--listen', `127.0.0.1:${String(PRIVATE_PORT)}`, '--operational-listen', `127.0.0.1:${String(PRIVATE_PORT + 1)}`],
    { cwd: dir, env }, async () => {
      const home = await firstAdmin(dir, env, origin);
      try {
        const instance = new URL(origin).host;
        // The startup export runs beside the boot; doctor is asked once it has written its archive.
        const archives = () => readdirSync(backups).filter((name) => name.endsWith('.age'));
        // A timeout is not a setup failure: AC3 then reports the missing archive.
        await until(() => Promise.resolve(archives().length > 0), 30_000, () => Promise.resolve('no startup export')).catch(() => undefined);
        const scheduledArchives = archives();
        const before = await doctor(home, instance);
        const escrow = (file: string) => onHost(dir, env, ['escrow', '--dev', 'verify', '--root-key-file', file, '--assert-separate-custody']);
        const sameFile = await escrow(join(dir, DEV_ROOT_KEY));
        const wrongKeyFile = join(dir, 'wrong-root');
        writeFileSync(wrongKeyFile, `${randomBytes(32).toString('hex')}\n`, { mode: 0o600 });
        const wrongKey = await escrow(wrongKeyFile);
        const custody = join(dir, 'escrow');
        mkdirSync(custody, { mode: 0o700 });
        const verified = await escrow(rootKeyCopy(dir, custody));
        const after = await doctor(home, instance);
        return {
          scheduledArchives, rpo: finding(before, 'backup-rpo'), escrowBefore: finding(before, 'root-escrow'), escrowAfter: finding(after, 'root-escrow'),
          sameFile, wrongKey, verified,
        };
      } finally {
        removeCliHome(home);
      }
    });
  if (booted.result === undefined) throw new Error(`the story's own server --dev did not serve: ${verdict(booted.output)}`);
  return booted.result;
}

/**
 * AC1, on a restored host while it serves: the owner is reconciled and given a new credential and authenticator on the host (a
 * restore makes every restored authenticator inert), then reads back its organisation, the project's values and the audit trail.
 */
async function readRestored(dir: string, env: NodeJS.ProcessEnv, origin: string, owner: EnrolledAccount, org: string, valuesPath: string) {
  const adminEnv = { ...env, HIKYO_ROOT_KEY: readFileSync(join(dir, DEV_ROOT_KEY), 'utf8').trim() };
  const reconciled = await onHost(dir, adminEnv, ['restore', '--dev', 'reconcile', '--principal', owner.principal]);
  if (reconciled.code !== 0) throw new Error(`restore reconcile failed: ${reconciled.stderr}`);
  const authorityFile = join(dir, 'owner-authority');
  const reset = await onHost(dir, adminEnv, ['admin', '--dev', 'reset-credential', '--principal', owner.principal, '--factors', '--output-file', authorityFile]);
  if (reset.code !== 0) throw new Error(`admin reset-credential failed: ${reset.stderr}`);
  const password = randomBytes(24).toString('base64url');
  await postJson(`${origin}/api/v1/auth/credential/establish`, z.object({}), { authority: readFileSync(authorityFile, 'utf8').trim(), password });
  const login = await postJson(`${origin}/api/v1/auth/local/login`, zLoginResult, { username: owner.username, password, artifact: 'cli' });
  // `--factors` left the owner with a password only; the audit read is MFA-mandatory, so enrol and step up as accounts.ts does.
  const authed = (path: string, body: Record<string, unknown>, bearer: string) =>
    fetch(`${origin}${path}`, { method: 'POST', headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${bearer}` }, body: JSON.stringify(body) })
      .then(async (response) => {
        if (!response.ok) throw new Error(`POST ${path} answered ${String(response.status)}: ${(await response.text()).slice(0, 300)}`);
        return response.json();
      });
  const enrolled = zTotpEnrolStartResult.parse(await authed('/api/v1/auth/totp/enrol/start', { password }, login.session_token ?? ''));
  const ledger = new TotpLedger(enrolled.otpauth_uri, new Date());
  const confirmed = zLoginResult.parse(await authed('/api/v1/auth/totp/enrol/confirm', { code: await ledger.next() }, login.session_token ?? ''));
  const stepped = zLoginResult.parse(await authed('/api/v1/auth/totp/step-up', { code: await ledger.next() }, confirmed.session_token ?? ''));
  const read = async <T>(path: string, schema: z.ZodType<T>): Promise<T> => {
    const response = await fetch(`${origin}${path}`, { headers: { Authorization: `Bearer ${stepped.session_token ?? ''}` } });
    if (!response.ok) throw new Error(`GET ${path} answered ${String(response.status)}: ${(await response.text()).slice(0, 300)}`);
    return schema.parse(await response.json());
  };
  return {
    // The owner's grant is org-scoped; listing every organisation is instance-config, so read its own by id.
    org: (await read(`/api/v1/orgs/${org}`, zOrg)).id,
    values: JSON.stringify((await read(valuesPath, zValueList)).items),
    auditEvents: (await read(`/api/v1/orgs/${org}/audit`, zAuditPage)).items.length,
  };
}

test.beforeAll(async ({ browser, setupOnce }) => {
  // Two personas, the story's own instance with an administrator and two authenticator codes, an export, two drills,
  // six restores and one restored boot.
  test.setTimeout(480_000);
  const seed: StorySeed = readStorySeed();
  const owner = await storyAccount(setupOnce, browser, 'ops04-owner', 'org-admin', true);

  setup = await setupValue(setupOnce, 'us-ops-04', zSetup, async () => {
    const project = await publishedProject(owner, seed.org);
    // Global setup resolved the suite's DSN into the environment every worker inherits.
    const suiteDsn = process.env['HIKYO_STORIES_POSTGRES_DSN'];
    if (suiteDsn === undefined || suiteDsn === '') throw new Error('HIKYO_STORIES_POSTGRES_DSN is not set in the worker');
    // What an interrupted earlier setup left behind goes first.
    await retireOwned(suiteDsn);
    const work = privateDir('hikyo-story-ops04-');
    // Every host directory holds a root key copy or restored state; all are retired with the scratch databases, whatever happens.
    const scratch = async (label: string): Promise<string> => {
      const dsn = scratchDsn(suiteDsn, scratchName(label));
      own('databases', dsn);
      await createScratchDatabase(suiteDsn, dsn);
      return dsn;
    };
    /** The suite instance's own host: its datastore, dev root key and upgrade custody. */
    const live = (args: readonly string[]) => onHost(seed.instanceDir, fixtureEnvironment('stories', seed.instanceDir, BASE_URL), args);
    const journeys = async (): Promise<z.infer<typeof zSetup>> => {
      // Journey 1-2: a backup identity, and an export of the suite instance to its recipient. A second identity is the wrong key.
      const identity = join(work, 'identity');
      const wrongIdentity = join(work, 'other-identity');
      const minted = await live(['backup', '--dev', 'keygen', '--output-file', identity]);
      const recipient = publicRecipient(minted.stderr);
      const other = await live(['backup', '--dev', 'keygen', '--output-file', wrongIdentity]);
      if (other.code !== 0) throw new Error(`the second backup keygen failed: ${other.stderr}`);
      const exported = await live(['backup', '--dev', 'export', '--out', join(work, 'out'), '--recipient', recipient]);
      const archive = /wrote (\S+\.age) /.exec(exported.stderr)?.[1];
      if (exported.code !== 0 || archive === undefined || !existsSync(archive)) throw new Error(`backup export failed: ${exported.stderr}`);

      // AC3 and AC8: the story's own instance schedules exports to the same recipient.
      const own = await privateInstance(privateDir('hikyo-story-ops04-own-'), recipient);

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
        const host = privateDir('hikyo-story-ops04-host-');
        const target = join(host, 'restored.db');
        const result = await onHost(host, hostEnvironment(host, `sqlite:${target}`), ['restore', '--dev', 'run', '--from', from, '--identity-file', key]);
        damaged.push({ label, result, targetLeft: existsSync(target) });
      }

      const unavailable = await scratchUnavailable(suiteDsn);
      if (unavailable !== undefined) return { project, private: own, damaged, restores: { unavailable } };

      // AC4: a second host holding copies of this host's custody and root key restores into an empty database (that
      // works), then restores again into the now non-empty database.
      const copied = privateDir('hikyo-story-ops04-copied-');
      cpSync(join(seed.instanceDir, 'development-upgrade'), join(copied, 'development-upgrade'), { recursive: true });
      copyFileSync(join(seed.instanceDir, DEV_ROOT_KEY), join(copied, DEV_ROOT_KEY));
      const restoredDb = await scratch('ops04_copied');
      const onCopied = (args: readonly string[]) => onHost(copied, hostEnvironment(copied, restoredDb), args);
      const copiedRestore = await onCopied(['restore', '--dev', 'run', '--from', archive, '--identity-file', identity]);
      if (copiedRestore.code !== 0) throw new Error(`the copied-custody restore that AC4 starts from failed:\n${copiedRestore.stderr}`);
      const refill = await onCopied(['restore', '--dev', 'run', '--from', archive, '--identity-file', identity]);

      // AC5, journey 3: a drill the non-empty database refuses, then one into an empty database, with the live project
      // read before and after. The passing drill runs last, so it is the one the instance records as its latest.
      const drillInto = async (dsn: string) => {
        const dsnFile = join(work, `${randomBytes(4).toString('hex')}.dsn`);
        writeFileSync(dsnFile, dsn, { mode: 0o600 });
        return live(['restore', '--dev', 'drill', '--from', archive, '--identity-file', identity,
          '--root-key-file', rootKeyCopy(seed.instanceDir, work), '--principal', owner.principal, '--project', `${project.org}/${project.project}`,
          '--target-postgres-dsn-file', dsnFile, '-o', 'json']);
      };
      const valuesPath = `${project.path}/environments/${project.env}/values`;
      const liveValues = async () => JSON.stringify((await fixtureApiCall(owner.bearer, 'GET', valuesPath, zValueList)).items);
      const liveBefore = await liveValues();
      const failedDrill = await drillInto(restoredDb);
      const drill = await drillInto(await scratch('ops04_drill'));
      const liveAfter = await liveValues();

      // AC1, journey 5-7: a new host with only the archive, the backup identity and the root key.
      const fresh = privateDir('hikyo-story-ops04-fresh-');
      copyFileSync(join(seed.instanceDir, DEV_ROOT_KEY), join(fresh, DEV_ROOT_KEY));
      const freshDb = await scratch('ops04_fresh');
      const freshRestore = await onHost(fresh, hostEnvironment(fresh, freshDb), ['restore', '--dev', 'run', '--from', archive, '--identity-file', identity]);
      const freshBoot = freshRestore.code === 0
        ? await bootRestored(fresh, freshDb, (origin) => readRestored(fresh, hostEnvironment(fresh, freshDb, origin), origin, owner, project.org, valuesPath)
          .catch((error: unknown) => ({ error: String(error) })))
        : { served: false, output: 'not started: the restore failed', result: undefined };

      return {
        project, private: own, damaged,
        restores: {
          liveBefore, liveAfter, drill, failedDrill, copiedRestore, refill,
          freshRestore, freshBoot: { served: freshBoot.served, output: verdict(freshBoot.output) }, freshData: freshBoot.result,
        },
      };
    };
    const outcome = await journeys().then((value) => ({ value }), (error: unknown) => ({ error }));
    const dropped = await retireOwned(suiteDsn).then(() => undefined, (error: unknown) => error);
    if ('error' in outcome) throw dropped === undefined ? outcome.error : new AggregateError([outcome.error, dropped], 'US-OPS-04 setup failed, and so did its cleanup');
    if (dropped !== undefined) throw dropped;
    return outcome.value;
  });
});

/** The restore journeys, or `assumption-unmet` when scratch databases cannot be made here. */
function restores(story: Story): z.infer<typeof zRestores> {
  const { restores: observed } = setup;
  story.assume(!('unavailable' in observed), 'unavailable' in observed ? observed.unavailable : '');
  if ('unavailable' in observed) throw new Error('unreachable: story.assume ends the test without scratch databases');
  return observed;
}

criterion('US-OPS-04/AC3', () => {
  const { scheduledArchives, rpo } = setup.private;
  expect(scheduledArchives, 'the scheduler wrote its startup export (nothing else exports on this host)').not.toEqual([]);
  expect(rpo?.severity, rpo?.message).toBe('ok');
  expect(rpo?.message).toMatch(/^newest export is .+ old \(RPO .+\)$/);
});

criterion('US-OPS-04/AC4', ({ story }) => {
  const { refill } = restores(story);
  expect(refill.code, refill.stderr).not.toBe(0);
  expect(refill.stderr).toContain('restore target is not an empty datastore');
});

criterion('US-OPS-04/AC6', () => {
  for (const { label, result, targetLeft } of setup.damaged) {
    expect(result.code, `${label}: ${result.stderr}`).not.toBe(0);
    expect(result.stderr, label).toMatch(label === 'wrong identity'
      ? /identity did not match any of the recipients/
      : /container failed to authenticate: .*corrupted or tampered with/);
    expect(targetLeft, `${label}: the refused restore left a target behind`).toBe(false);
  }
});

criterion('US-OPS-04/AC8', () => {
  const { escrowBefore, sameFile, wrongKey, verified, escrowAfter } = setup.private;
  expect(escrowBefore?.severity, 'the escrow warning before any verify').toBe('warn');
  // Refusals name what to do: use a separate custody copy, or the key that belongs to this datastore.
  expect(sameFile.code).not.toBe(0);
  expect(sameFile.stderr).toContain('escrow root must be a separate custody file');
  expect(wrongKey.code).not.toBe(0);
  expect(wrongKey.stderr).toContain('root key does not match this datastore');
  expect(verified.code, verified.stderr).toBe(0);
  expect(escrowAfter?.severity, 'the escrow warning after a passing verify').toBe('ok');
});

criterion('US-OPS-04/AC5', ({ story }) => {
  const { drill, failedDrill, liveBefore, liveAfter } = restores(story);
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

criterion('US-OPS-04/AC1', ({ story }) => {
  const { freshRestore, freshBoot, freshData, liveBefore } = restores(story);
  const { org } = setup.project;
  const back = freshData !== undefined && !('error' in freshData) && freshData.org === org && freshData.values === liveBefore && freshData.auditEvents > 0;
  expect(freshRestore.code === 0 && freshBoot.served && back,
    `known gap #1791: a fresh host should restore, serve, and give back org ${org}, its values and its audit; ` +
    `restore: ${freshRestore.stderr.trim().slice(-400)}; boot: ${freshBoot.output}; data: ${JSON.stringify(freshData)}`).toBe(true);
});

criterion('US-OPS-04/AC2', () => {
  const docs = readFileSync(new URL('../../../docs/site/src/content/docs/docs/backup-and-restore.mdx', import.meta.url), 'utf8');
  const custody = /^## Custody separation\n([\s\S]*?)^## /m.exec(docs)?.[1] ?? '';
  expect(/operator pin/i.test(custody) && /installation state/i.test(custody),
    'known gap #1791: the custody section should list the operator pin and installation state a fresh host needs').toBe(true);
});
