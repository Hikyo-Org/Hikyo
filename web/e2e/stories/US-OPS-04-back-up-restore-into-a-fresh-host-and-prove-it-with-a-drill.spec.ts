import { chmodSync, copyFileSync, cpSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, realpathSync, rmSync, truncateSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { randomBytes } from 'node:crypto';

import type { Page } from '@playwright/test';
import { criterion, expect, test, type Story } from './story.ts';
import { zAuditPage, zLoginResult, zOrg, zTotpEnrolStartResult, zValueList } from '@hikyo/zod';
import { z } from 'zod';

import { signInAs, TotpLedger, type EnrolledAccount } from '../fixtures/accounts.ts';
import { fixtureApiCall } from '../fixtures/api.ts';
import { BASE_URL, fixtureEnvironment, readStorySeed, type StorySeed } from '../fixtures/instance.ts';
import { hikyo, newCliHome, publicRecipient, removeCliHome, type CliHome, type CliResult } from './cli.ts';
import { createFirstAdmin, DEV_ROOT_KEY, lanePort, run, serve, until, UntilTimeout } from './containers.ts';
import { onTerminal } from './helpers-terminal.ts';
import { claimStopped, own, retireOwned, runInventory, type ScratchRecord, type Settled } from './owned-inventory.ts';
import { createScratchDatabase, dropScratchDatabase, ScratchNameTaken, scratchDsn, scratchName, scratchServer, scratchUnavailable } from './pg-scratch.ts';
import { privateStatePath, publishedProject, setupValue, storyAccount, zCliResult, zProject, type Project } from './tenant.ts';

const zDoctor = z.object({
  status: z.string(),
  findings: z.array(z.looseObject({ code: z.string(), severity: z.string(), message: z.string(), effective_at: z.string() })),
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
/** The project's first audit event on the live host before the export, which AC1 looks for on the restored host. */
const zAuditMark = z.object({ id: z.string(), seq: z.string(), type: z.string() });
/** The restores into scratch PostgreSQL databases (AC1, AC4, AC5). */
const zRestores = z.object({
  liveBefore: z.string(), liveAfter: z.string(), drill: zCliResult, copiedRestore: zCliResult,
  /** Absent when `copiedRestore` failed: there is then no used target to refill or to drill into. */
  refill: zCliResult.optional(), failedDrill: zCliResult.optional(),
  auditMark: zAuditMark, freshRestore: zCliResult, freshBoot: zBoot,
  /** What the restored fresh host serves to the reconciled owner, or why it could not be read. */
  freshData: z.object({ org: z.string(), values: z.string(), auditMarkBack: z.boolean() }).or(z.object({ error: z.string() })).optional(),
});
const zSetup = z.object({
  project: zProject,
  /** `failed`: the story's own server did not serve or its first admin could not be made; AC3 and AC8 fail with that cause. */
  private: zPrivate.or(z.object({ failed: z.string() })),
  /** `failed`: the damaged-archive setup itself failed; AC6 fails with that cause. */
  damaged: z.array(z.object({ label: z.string(), result: zCliResult, targetLeft: z.boolean() })).or(z.object({ failed: z.string() })),
  /** Without restore results: `unset`, the restore criteria are `assumption-unmet`; `unreachable`, `blocked`; `failed`, they fail with the cause. */
  restores: zRestores.or(z.object({ unset: z.string() })).or(z.object({ unreachable: z.string() })).or(z.object({ failed: z.string() })),
});
let setup: z.infer<typeof zSetup>;

/**
 * What the setup owns outside its worker: host directories (root key copies, restored state) and scratch databases,
 * each recorded before it is made (a directory as soon as it exists). A database is bound to the server that made it.
 * Each run records into its own file; earlier runs' files are retired only once their process has stopped.
 */
const OWNED_BASE = privateStatePath('ops04-owned');
const OWNED = runInventory(OWNED_BASE);
/** Record a process the setup started: a successor leaves this run's state alone while it still runs. */
const started = (pid: number): void => own(OWNED, (owned) => owned.processes.push(pid));

/** A scratch database CREATE failed for a reason other than a taken name; either failure leaves the restore criteria `blocked`. */
class ScratchCreateFailed extends Error {}

/** Scratch databases that stay recorded, named without their DSN (which carries the suite's password). */
const listed = (kept: readonly ScratchRecord[]) => kept.map(({ container, server, name, confirmed }) =>
  `${name} on ${server} (${container || 'container unknown'}${confirmed ? '' : '; unconfirmed, possibly another run\'s: check and drop it by hand'})`).join(', ');

/** A private (0700, canonical) directory: development custody refuses anything looser, and the CLI socket path must be canonical. */
function privateDir(prefix: string): string {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), prefix)));
  own(OWNED, (owned) => owned.dirs.push(dir));
  chmodSync(dir, 0o700);
  return dir;
}

/** The environment of a server host whose state lives in `dir` and whose datastore is `db`, shaped like the suite's own. */
function hostEnvironment(dir: string, db: string, origin = BASE_URL): NodeJS.ProcessEnv {
  return { ...fixtureEnvironment('stories', dir, origin), HIKYO_DB: db };
}

/** A host-only operator verb on the host whose state lives in `dir`, as an operator runs it there. */
const onHost = (dir: string, env: NodeJS.ProcessEnv, args: readonly string[]): Promise<CliResult> => run(readStorySeed().binary, args, { cwd: dir, env, onSpawn: started });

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
    { cwd: dir, env: hostEnvironment(dir, db, origin), onSpawn: started }, () => whileServing(origin));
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
  await establish(origin, authorityFile, password);
  const home = newCliHome(new URL(origin).host, { origin, cliSocket: socket });
  try {
    // Its session and authenticator enrolment go with the other owned state if this worker is killed before cleanup;
    // inside the try, so a failed record still removes the home below.
    own(OWNED, (owned) => owned.dirs.push(home.root));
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
    { cwd: dir, env, onSpawn: started }, async () => {
      const home = await firstAdmin(dir, env, origin);
      try {
        const instance = new URL(origin).host;
        // The startup export runs beside the boot and publishes its archive before the scheduler records the success
        // doctor reports (`backup-rpo` dated by it), so doctor is asked until both are there.
        const archives = () => readdirSync(backups).filter((name) => name.endsWith('.age'));
        let before = await doctor(home, instance);
        // Once the wait ends, a probe still in flight must not replace the observation the escrow checks compare against.
        let frozen = false;
        const recorded = async () => {
          const seen = await doctor(home, instance);
          if (!frozen) before = seen;
          return archives().length > 0 && seen.findings.some((item) => item.code === 'backup-rpo' && item.effective_at !== '-');
        };
        // A timeout is not a setup failure: AC3 then reports the missing archive or the unrecorded export.
        await until(recorded, 30_000, () => Promise.resolve('no recorded startup export')).catch((error: unknown) => {
          if (!(error instanceof UntilTimeout)) throw error;
        });
        frozen = true;
        const scheduledArchives = archives();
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

/** Establish a credential with a one-time authority file, which never outlives the call, whether or not it succeeds. */
async function establish(origin: string, authorityFile: string, password: string): Promise<void> {
  try {
    await postJson(`${origin}/api/v1/auth/credential/establish`, z.object({}), { authority: readFileSync(authorityFile, 'utf8').trim(), password });
  } finally {
    rmSync(authorityFile, { force: true });
  }
}

/**
 * AC1, on a restored host while it serves: the owner is reconciled and given a new credential and authenticator on the host (a
 * restore makes every restored authenticator inert), then reads back its organisation, the project's values and the audit trail.
 */
async function readRestored(dir: string, env: NodeJS.ProcessEnv, origin: string, owner: EnrolledAccount, project: Project, mark: z.infer<typeof zAuditMark>) {
  const adminEnv = { ...env, HIKYO_ROOT_KEY: readFileSync(join(dir, DEV_ROOT_KEY), 'utf8').trim() };
  const reconciled = await onHost(dir, adminEnv, ['restore', '--dev', 'reconcile', '--principal', owner.principal]);
  if (reconciled.code !== 0) throw new Error(`restore reconcile failed: ${reconciled.stderr}`);
  const authorityFile = join(dir, 'owner-authority');
  const reset = await onHost(dir, adminEnv, ['admin', '--dev', 'reset-credential', '--principal', owner.principal, '--factors', '--output-file', authorityFile]);
  if (reset.code !== 0) throw new Error(`admin reset-credential failed: ${reset.stderr}`);
  const password = randomBytes(24).toString('base64url');
  await establish(origin, authorityFile, password);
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
    org: (await read(`/api/v1/orgs/${project.org}`, zOrg)).id,
    values: JSON.stringify((await read(`${project.path}/environments/${project.env}/values`, zValueList)).items),
    auditMarkBack: (await read(`${project.path}/audit?limit=1000&after_seq=${String(BigInt(mark.seq) - 1n)}`, zAuditPage)).items
      .some((event) => event.id === mark.id),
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
    const here = scratchServer(suiteDsn);
    /** Names this run's CREATE made, and names it found taken: cleanup drops the first and never the second. */
    const made = new Set<string>();
    const taken = new Set<string>();
    const retire = (file: string) => retireOwned(file, here, (name) => dropScratchDatabase(suiteDsn, name),
      (name): Settled => made.has(name) ? 'made' : taken.has(name) ? 'taken' : undefined);
    // What a stopped earlier run left behind goes first. Its databases that another server made, or that will not
    // drop, stay recorded for a run that can drop them; they never stop this run's checks, and a restore that needs
    // a scratch database still reports for itself.
    for (const earlier of claimStopped(OWNED_BASE)) {
      const leftover = await retire(earlier).catch((error: unknown) => ({ kept: [], failures: [error] }));
      if (leftover.kept.length > 0 || leftover.failures.length > 0) {
        const why = leftover.failures.length === 0 ? '' : `; failures: ${leftover.failures.map(String).join('; ')}`;
        process.stderr.write(`US-OPS-04: ${earlier} keeps what this run could not retire: ${listed(leftover.kept) || 'no database'}${why}\n`);
      }
    }
    const work = privateDir('hikyo-story-ops04-');
    // Every host directory holds a root key copy or restored state; all are retired with the scratch databases, whatever happens.
    const scratch = async (label: string): Promise<string> => {
      if (here === undefined) throw new Error('unreachable: scratchUnavailable vouched for the PostgreSQL container');
      const name = scratchName(label);
      // Recorded unconfirmed before the CREATE: no later run drops it unless this run confirms it made it.
      own(OWNED, (owned) => owned.databases.push({ ...here, name, confirmed: false }));
      const dsn = scratchDsn(suiteDsn, name);
      try {
        await createScratchDatabase(suiteDsn, dsn, started);
      } catch (error) {
        // A name another run already holds was never made here; its record stays unconfirmed, so no cleanup drops it.
        if (error instanceof ScratchNameTaken) {
          taken.add(name);
          throw error;
        }
        throw new ScratchCreateFailed(`creating scratch database ${name} failed (the DSN role must be allowed to create databases): ${String(error)}`, { cause: error });
      }
      made.add(name);
      try {
        own(OWNED, (owned) => {
          for (const record of owned.databases) if (record.name === name && record.container === here.container && record.server === here.server) record.confirmed = true;
        });
      } catch (recordError) {
        // This run still drops it (it is in `made`); a run that recovers this inventory keeps it for manual recovery.
        process.stderr.write(`US-OPS-04: could not confirm ${name} in ${OWNED}: ${String(recordError)}\n`);
      }
      return dsn;
    };
    /** The suite instance's own host: its datastore, dev root key and upgrade custody. */
    const live = (args: readonly string[]) => onHost(seed.instanceDir, fixtureEnvironment('stories', seed.instanceDir, BASE_URL), args);
    const journeys = async (page: Page): Promise<z.infer<typeof zSetup>> => {
      // AC1 reads the restored trail as the owner, so the owner gets audit-read on the org before the export. The grant
      // ends the owner's sessions; the live reads after it go through a new browser sign-in.
      await fixtureApiCall(owner.bearer, 'POST', `/api/v1/orgs/${project.org}/grants`, z.looseObject({}), { principal: owner.principal, capability: 'audit-read' });
      await signInAs(page, owner);
      const liveRead = async <T>(path: string, schema: z.ZodType<T>): Promise<T> => {
        const response = await page.request.get(`${BASE_URL}${path}`);
        if (!response.ok()) throw new Error(`GET ${path} answered ${String(response.status())}: ${(await response.text()).slice(0, 300)}`);
        return schema.parse(await response.json());
      };
      // The project's first audit event (oldest first), for AC1 to find again on the restored host.
      let auditMark: z.infer<typeof zAuditMark> | undefined;
      for (let after = 0n; auditMark === undefined;) {
        const trail = await liveRead(`${project.path}/audit?limit=1000&after_seq=${String(after)}`, zAuditPage);
        const first = trail.items[0];
        if (first !== undefined) auditMark = { id: first.id, seq: String(first.seq), type: first.type };
        else if (trail.exhausted) throw new Error(`project ${project.project} has no audit event for the backup to carry`);
        after = trail.next_after_seq;
      }

      // Journey 1-2: a backup identity, and an export of the suite instance to its recipient. A second identity is the wrong key.
      const identity = join(work, 'identity');
      const wrongIdentity = join(work, 'other-identity');
      const minted = await live(['backup', '--dev', 'keygen', '--output-file', identity]);
      const recipient = publicRecipient(minted.stderr);
      const other = await live(['backup', '--dev', 'keygen', '--output-file', wrongIdentity]);
      if (other.code !== 0) throw new Error(`the second backup keygen failed: ${other.stderr}`);
      const exported = await live(['backup', '--dev', 'export', '--out', join(work, 'out'), '--recipient', recipient]);
      const archive = /wrote (.+) \(\d+ bytes, /.exec(exported.stderr)?.[1];
      if (exported.code !== 0 || archive === undefined || !existsSync(archive)) throw new Error(`backup export failed: ${exported.stderr}`);

      // AC3 and AC8: the story's own instance schedules exports to the same recipient.
      // Only AC3 and AC8 use this host, so its failure is theirs to report; the restores still run.
      // Started inside the chain, so a synchronous privateDir failure is caught too.
      const ownHost = await Promise.resolve().then(() => privateInstance(privateDir('hikyo-story-ops04-own-'), recipient))
        .catch((error: unknown) => ({ failed: String(error) }));

      // AC6: a flipped byte, a truncated file and the wrong identity, each restored into a fresh SQLite target. Only AC6
      // uses these, so a failure preparing them is AC6's to report.
      const damagedRestores = async (): Promise<z.infer<typeof zSetup>['damaged']> => {
        const flipped = join(work, 'flipped.age');
        const bytes = readFileSync(archive);
        bytes.writeUInt8(bytes.readUInt8(bytes.length >> 1) ^ 1, bytes.length >> 1);
        writeFileSync(flipped, bytes, { mode: 0o600 });
        const truncated = join(work, 'truncated.age');
        copyFileSync(archive, truncated);
        truncateSync(truncated, bytes.length >> 1);
        const results = [];
        const cases: [string, string, string][] = [['flipped byte', flipped, identity], ['truncated', truncated, identity], ['wrong identity', archive, wrongIdentity]];
        for (const [label, from, key] of cases) {
          try {
            const host = privateDir('hikyo-story-ops04-host-');
            const target = join(host, 'restored.db');
            const result = await onHost(host, hostEnvironment(host, `sqlite:${target}`), ['restore', '--dev', 'run', '--from', from, '--identity-file', key]);
            results.push({ label, result, targetLeft: existsSync(target) });
          } catch (error) {
            // One case that cannot be prepared or run fails only that case in AC6; the other cases still run.
            results.push({ label, result: { code: -1, stdout: '', stderr: `this case could not run: ${String(error)}` }, targetLeft: false });
          }
        }
        return results;
      };
      const damaged = await damagedRestores().catch((error: unknown) => ({ failed: String(error) }));

      const unavailable = await scratchUnavailable(suiteDsn);
      if (unavailable !== undefined) return { project, private: ownHost, damaged, restores: unavailable };

      // The journeys that need scratch databases; a CREATE that fails (a taken name included) leaves the restore criteria
      // `blocked` while every other criterion still reports.
      const scratchJourneys = async (): Promise<z.infer<typeof zRestores>> => {
        // AC4: a second host holding copies of this host's custody and root key restores into an empty database (that
        // works), then restores again into the now non-empty database.
        const copied = privateDir('hikyo-story-ops04-copied-');
        cpSync(join(seed.instanceDir, 'development-upgrade'), join(copied, 'development-upgrade'), { recursive: true });
        copyFileSync(join(seed.instanceDir, DEV_ROOT_KEY), join(copied, DEV_ROOT_KEY));
        const restoredDb = await scratch('ops04_copied');
        const onCopied = (args: readonly string[]) => onHost(copied, hostEnvironment(copied, restoredDb), args);
        const copiedRestore = await onCopied(['restore', '--dev', 'run', '--from', archive, '--identity-file', identity]);
        // Without the used target this restore makes, AC4 and AC5's refused drill report why; nothing else depends on it.
        const used = copiedRestore.code === 0;
        const refill = used ? await onCopied(['restore', '--dev', 'run', '--from', archive, '--identity-file', identity]) : undefined;

        // AC5, journey 3: a drill the non-empty database refuses, then one into an empty database, with the live project
        // read before and after. The passing drill runs last, so it is the one the instance records as its latest.
        const drillInto = async (dsn: string) => {
          const dsnFile = join(work, `${randomBytes(4).toString('hex')}.dsn`);
          writeFileSync(dsnFile, dsn, { mode: 0o600 });
          return live(['restore', '--dev', 'drill', '--from', archive, '--identity-file', identity,
            '--root-key-file', rootKeyCopy(seed.instanceDir, work), '--principal', owner.principal, '--project', `${project.org}/${project.project}`,
            '--target-postgres-dsn-file', dsnFile, '-o', 'json']);
        };
        const liveValues = async () => JSON.stringify((await liveRead(`${project.path}/environments/${project.env}/values`, zValueList)).items);
        const liveBefore = await liveValues();
        const failedDrill = used ? await drillInto(restoredDb) : undefined;
        const drill = await drillInto(await scratch('ops04_drill'));
        const liveAfter = await liveValues();

        // AC1, journey 5-7: a new host with only the archive, the backup identity and the root key.
        const fresh = privateDir('hikyo-story-ops04-fresh-');
        copyFileSync(join(seed.instanceDir, DEV_ROOT_KEY), join(fresh, DEV_ROOT_KEY));
        const freshDb = await scratch('ops04_fresh');
        const freshRestore = await onHost(fresh, hostEnvironment(fresh, freshDb), ['restore', '--dev', 'run', '--from', archive, '--identity-file', identity]);
        const freshBoot = freshRestore.code === 0
          ? await bootRestored(fresh, freshDb, (origin) => readRestored(fresh, hostEnvironment(fresh, freshDb, origin), origin, owner, project, auditMark)
            .catch((error: unknown) => ({ error: String(error) })))
          : { served: false, output: 'not started: the restore failed', result: undefined };

        return {
          liveBefore, liveAfter, drill, failedDrill, copiedRestore, refill,
          auditMark, freshRestore, freshBoot: { served: freshBoot.served, output: verdict(freshBoot.output) }, freshData: freshBoot.result,
        };
      };
      const restored = await scratchJourneys().catch((error: unknown) => {
        // A taken name blocks the restores like any other failed CREATE; any other error fails them. Neither sinks the
        // criteria that need no scratch database.
        if (error instanceof ScratchCreateFailed || error instanceof ScratchNameTaken) return { unreachable: error.message };
        return { failed: String(error) };
      });
      return { project, private: ownHost, damaged, restores: restored };
    };
    const ownerSession = await browser.newContext();
    const outcome = await ownerSession.newPage().then(journeys).then((value) => ({ value }), (error: unknown) => ({ error }));
    // A failed close must not skip the retirement below; the journeys' own error stays the one reported first.
    const closed = await ownerSession.close().then(() => undefined, (error: unknown) => error);
    // This run's own databases must go; a drop that fails fails the setup, and the record stays for the next run.
    const dropped = await retire(OWNED).then(
      ({ kept, failures }) => {
        // Only a create that failed for an unknown reason leaves one: it may or may not exist, and is not dropped blind.
        if (kept.length > 0 && failures.length === 0) process.stderr.write(`US-OPS-04: ${OWNED} keeps ${listed(kept)}\n`);
        return failures.length === 0 ? undefined : new AggregateError(failures, `dropping a scratch database failed; ${OWNED} keeps its record`);
      },
      (error: unknown) => error);
    const cleanup = [dropped, closed].filter((error) => error !== undefined);
    if ('error' in outcome) throw cleanup.length === 0 ? outcome.error : new AggregateError([outcome.error, ...cleanup], 'US-OPS-04 setup failed, and so did its cleanup');
    if (cleanup.length > 0) throw cleanup.length === 1 ? cleanup[0] : new AggregateError(cleanup, 'US-OPS-04 cleanup failed');
    return outcome.value;
  });
});

/** The restore journeys; `assumption-unmet` without a configured container, `blocked` when it cannot answer `psql`. */
function restores(story: Story): z.infer<typeof zRestores> {
  const { restores: observed } = setup;
  if ('failed' in observed) throw new Error(`the restore journeys failed: ${observed.failed}`);
  if ('unreachable' in observed) story.blocked(observed.unreachable);
  story.assume(!('unset' in observed), 'unset' in observed ? observed.unset : '');
  if ('unset' in observed) throw new Error('unreachable: story.assume ends the test without scratch databases');
  return observed;
}

/** The story's own host, or the failure that kept it from serving, which fails the criterion that needs it. */
function ownHost(): z.infer<typeof zPrivate> {
  const observed = setup.private;
  if ('failed' in observed) throw new Error(`the story's own server --dev did not come up: ${observed.failed}`);
  return observed;
}

criterion('US-OPS-04/AC3', () => {
  const { scheduledArchives, rpo } = ownHost();
  expect(scheduledArchives, 'the scheduler wrote its startup export (nothing else exports on this host)').not.toEqual([]);
  expect(rpo?.severity, rpo?.message).toBe('ok');
  expect(rpo?.message).toMatch(/^newest export is .+ old \(RPO .+\)$/);
});

/** Why a criterion that needs the used target the copied-custody restore makes could not prepare it. */
const noUsedTarget = (copiedRestore: CliResult) =>
  new Error(`could not prepare the used target: the copied-custody restore failed (exit ${String(copiedRestore.code)}):\n${copiedRestore.stderr}`);

criterion('US-OPS-04/AC4', ({ story }) => {
  const { copiedRestore, refill } = restores(story);
  if (refill === undefined) throw noUsedTarget(copiedRestore);
  expect(refill.code, refill.stderr).not.toBe(0);
  expect(refill.stderr).toContain('restore target is not an empty datastore');
});

criterion('US-OPS-04/AC6', () => {
  const observed = setup.damaged;
  if ('failed' in observed) throw new Error(`preparing the damaged-archive restores failed: ${observed.failed}`);
  for (const { label, result, targetLeft } of observed) {
    expect(result.code, `${label}: ${result.stderr}`).not.toBe(0);
    expect(result.stderr, label).toMatch(label === 'wrong identity'
      ? /identity did not match any of the recipients/
      : /container failed to authenticate: .*corrupted or tampered with/);
    expect(targetLeft, `${label}: the refused restore left a target behind`).toBe(false);
  }
});

criterion('US-OPS-04/AC8', () => {
  const { escrowBefore, sameFile, wrongKey, verified, escrowAfter } = ownHost();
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
  const { drill, failedDrill, copiedRestore, liveBefore, liveAfter } = restores(story);
  expect(drill.code, drill.stderr).toBe(0);
  const passed = zDrill.parse(JSON.parse(drill.stdout));
  expect(passed).toMatchObject({ ok: true, failed_step: '', rto_met: true, values_readable: true, credential: true });
  expect(Number.isNaN(Date.parse(passed.backup_created_at)), passed.backup_created_at).toBe(false);
  expect(liveAfter, 'the drills changed the live project').toBe(liveBefore);
  // A drill into a used target fails, says where, and still names the backup it rehearsed.
  if (failedDrill === undefined) throw noUsedTarget(copiedRestore);
  expect(failedDrill.code).not.toBe(0);
  expect(zDrill.parse(JSON.parse(failedDrill.stdout))).toMatchObject({
    ok: false, failed_step: 'preflight', rto_met: false, backup_created_at: passed.backup_created_at,
  });
});

criterion('US-OPS-04/AC1', ({ story }) => {
  const { freshRestore, freshBoot, freshData, liveBefore, auditMark } = restores(story);
  const { org } = setup.project;
  const back = freshData !== undefined && !('error' in freshData) && freshData.org === org && freshData.values === liveBefore && freshData.auditMarkBack;
  expect(freshRestore.code === 0 && freshBoot.served && back,
    `known gap #1791: a fresh host should restore, serve, and give back org ${org}, its values and the project's ${auditMark.type} audit event ${auditMark.id}; ` +
    `restore: ${freshRestore.stderr.trim().slice(-400)}; boot: ${freshBoot.output}; data: ${JSON.stringify(freshData)}`).toBe(true);
});

criterion('US-OPS-04/AC2', () => {
  const docs = readFileSync(new URL('../../../docs/site/src/content/docs/docs/backup-and-restore.mdx', import.meta.url), 'utf8');
  const custody = /^## Custody separation\n([\s\S]*?)^## /m.exec(docs)?.[1] ?? '';
  expect(/operator pin/i.test(custody) && /installation state/i.test(custody),
    'known gap #1791: the custody section should list the operator pin and installation state a fresh host needs').toBe(true);
});
