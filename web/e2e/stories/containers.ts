import { spawn, type ChildProcess } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { once } from 'node:events';
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import type { Story } from './story.ts';

import { collect, type CliResult } from './cli.ts';

/**
 * The opt-in container and install lane (README, "Container and install lane"). Global setup
 * probes Docker and builds what the lane needs once per run; every container and network carries
 * OWNER plus this run's label, so teardown removes exactly what this run created. Volumes are anonymous
 * and go with their container (`rm --volumes`, `compose down --volumes`).
 */
export const repoRoot = fileURLToPath(new URL('../../..', import.meta.url));
const OWNER_LABEL = { owner: 'user-stories-lane' };
const OWNER = `owner=${OWNER_LABEL.owner}`;
const RUN = 'HIKYO_STORIES_CONTAINER_RUN';
const DOCKER_ERROR = 'HIKYO_STORIES_DOCKER_ERROR';
const LANE_DIR = 'HIKYO_STORIES_LANE_DIR';
export const UNATTENDED_COMPOSE = join(repoRoot, 'install/compose/server-unattended.yaml');

const laneOn = (): boolean => process.env['HIKYO_STORIES_CONTAINERS'] === '1';
function runId(): string {
  const id = process.env[RUN];
  if (id === undefined) throw new Error(`${RUN} is unset: global setup did not prepare the container lane`);
  return id;
}
const runLabel = (): string => `hikyo-stories-run=${runId()}`;

/** True when lane setup may run: opted in and Docker answered in global setup. */
export const laneReady = (): boolean => laneOn() && process.env[DOCKER_ERROR] === undefined;

/** Skip a lane criterion honestly: opt-out is `assumption-unmet`, an opted-in run without Docker is `blocked`. */
export function requireLane(story: Story): void {
  story.assume(laneOn(), 'container and install checks are opt-in: set HIKYO_STORIES_CONTAINERS=1');
  const broken = process.env[DOCKER_ERROR];
  if (broken !== undefined) story.blocked(`HIKYO_STORIES_CONTAINERS=1 but Docker is unusable: ${broken}`);
}

/** A source build refuses production boot by design (no release stamp), so production paths need a signed image. */
export function releaseImage(): string | undefined {
  const image = process.env['HIKYO_STORIES_RELEASE_IMAGE'];
  return image === '' ? undefined : image;
}
export function requireReleaseImage(story: Story): string {
  requireLane(story);
  const image = releaseImage();
  story.assume(image !== undefined, 'production boot needs a signed release image: set HIKYO_STORIES_RELEASE_IMAGE');
  if (image === undefined) throw new Error('unreachable: story.assume ends the test without a release image');
  return image;
}

/** Host ports for lane resources: a block of 20 that stays clear of the suite's server and local PostgreSQL. */
export function lanePort(offset: number, base = process.env['HIKYO_STORIES_CONTAINER_PORT_BASE'] ?? '48971'): number {
  const start = Number(base);
  if (!/^\d+$/.test(base) || start < 1024 || start + 19 > 65535) {
    throw new Error(`HIKYO_STORIES_CONTAINER_PORT_BASE must be a port from 1024 to 65516, got ${JSON.stringify(base)}`);
  }
  if (!Number.isInteger(offset) || offset < 0 || offset > 19) throw new Error(`lane port offset ${String(offset)} is outside the block of 20`);
  return start + offset;
}

/** The lane's private directory, made by global setup. */
function laneDir(): string {
  const dir = process.env[LANE_DIR];
  if (dir === undefined) throw new Error(`${LANE_DIR} is unset: global setup did not prepare the container lane`);
  return dir;
}

/** The non-UI binary global setup built for this run. */
export function noUiBinary(): string {
  return join(laneDir(), 'hikyo-noui');
}

/**
 * `signal` kills the command and rejects the result, so a probe `until` gave up on does not keep running.
 * `onSpawn` receives the child's pid as soon as it exists, for a caller that records what it started.
 */
export async function run(
  command: string, args: readonly string[],
  options: { cwd?: string; env?: NodeJS.ProcessEnv; signal?: AbortSignal; onSpawn?: (pid: number) => void } = {},
): Promise<CliResult> {
  const child = spawn(command, [...args], {
    cwd: options.cwd ?? repoRoot, env: options.env ?? process.env, stdio: ['ignore', 'pipe', 'pipe'],
    ...(options.signal === undefined ? {} : { signal: options.signal }),
  });
  const result = collect(child);
  try {
    if (child.pid !== undefined) options.onSpawn?.(child.pid);
  } catch (error) {
    // A child its caller could not record must not outlive that failure.
    await stopProcess(child);
    await result.catch(() => undefined);
    throw error;
  }
  return result;
}

export const docker = (args: readonly string[], env?: NodeJS.ProcessEnv, signal?: AbortSignal): Promise<CliResult> =>
  run('docker', args, { ...(env === undefined ? {} : { env }), ...(signal === undefined ? {} : { signal }) });

/** Only what the docker CLI itself needs: inherited HIKYO_* variables would override a story's Compose inputs. */
export function dockerEnv(extra: Record<string, string> = {}): NodeJS.ProcessEnv {
  const keep = Object.entries(process.env).filter(([key]) => key === 'PATH' || key === 'HOME' || key.startsWith('DOCKER_'));
  return { ...Object.fromEntries(keep), ...extra };
}

/** A run-unique resource name. */
export function laneName(suffix: string): string {
  return `hikyo-stories-${runId()}-${suffix}-${randomBytes(3).toString('hex')}`;
}

/** Called from global setup when the lane is opted in: probe Docker, build the non-UI binary, record both for workers. */
export async function prepareLane(): Promise<void> {
  if (!laneOn()) return;
  // Teardown removes LANE_DIR, so an inherited one (another run's) must never be taken over, even when Docker is unreachable.
  delete process.env[LANE_DIR];
  delete process.env[DOCKER_ERROR];
  // Global teardown removes everything carrying this label, so every run draws its own 128-bit ID and never inherits one.
  process.env[RUN] = randomBytes(16).toString('hex');
  const probe = await docker(['info', '--format', '{{.ServerVersion}}']).catch((error: unknown) => ({ code: -1, stdout: '', stderr: String(error) }));
  if (probe.code !== 0) {
    process.env[DOCKER_ERROR] = probe.stderr.trim().split('\n')[0] || `docker info exited ${String(probe.code)}`;
    return;
  }
  const dir = mkdtempSync(join(tmpdir(), 'hikyo-stories-lane-'));
  process.env[LANE_DIR] = dir;
  // US-EVAL-02/AC4 needs a build without `-tags ui`, the one the suite's own binary is not.
  const built = await run('go', ['build', '-o', noUiBinary(), './cmd/hikyo']);
  if (built.code !== 0) throw new Error(`building the non-UI binary failed: ${built.stderr}`);
}

/** Global teardown: remove this run's containers (with their anonymous volumes) and networks by label, then, once that succeeded, its files. */
export async function teardownLane(): Promise<void> {
  if (!laneOn() || process.env[RUN] === undefined) return;
  const filters = ['--filter', `label=${OWNER}`, '--filter', `label=${runLabel()}`];
  const failures: string[] = [];
  /** Run one docker step; a non-zero exit or a command that cannot start is recorded and yields no ids, so the next step still runs. */
  const step = async (args: readonly string[]): Promise<string[]> => {
    let result: CliResult;
    try {
      result = await docker(args);
    } catch (error) {
      failures.push(`docker ${args.slice(0, 2).join(' ')} could not run: ${String(error)}`);
      return [];
    }
    if (result.code === 0) return result.stdout.split('\n').filter(Boolean);
    failures.push(`docker ${args.slice(0, 2).join(' ')} exited ${String(result.code)}: ${result.stderr.trim()}`);
    return [];
  };
  if (process.env[DOCKER_ERROR] === undefined) {
    const containers = await step(['ps', '-aq', ...filters]);
    if (containers.length > 0) await step(['rm', '--force', '--volumes', ...containers]);
    const networks = await step(['network', 'ls', '-q', ...filters]);
    if (networks.length > 0) await step(['network', 'rm', ...networks]);
  }
  const dir = process.env[LANE_DIR];
  // A container that may have survived still needs its Compose override and host files to be inspected and retired.
  if (failures.length > 0) throw new Error(`lane teardown may have left resources labelled ${runLabel()}; their files are kept in ${dir ?? '(no lane directory)'}: ${failures.join('; ')}`);
  if (dir !== undefined) rmSync(dir, { recursive: true, force: true });
}

/** Throw a visible error when a Docker cleanup step failed. */
function removed(what: string, result: CliResult): void {
  if (result.code !== 0) throw new Error(`removing ${what} failed (exit ${String(result.code)}): ${result.stderr.trim()}`);
}

/** A disposable PostgreSQL of a given major version, published on 127.0.0.1. */
export type Postgres = { name: string; dsn: string; psql: (sql: string, signal?: AbortSignal) => Promise<CliResult>; remove: () => Promise<void> };

export async function startPostgres(major: number, port: number): Promise<Postgres> {
  const name = laneName(`pg${String(major)}`);
  const started = await docker([
    'run', '--detach', '--name', name, '--label', OWNER, '--label', runLabel(),
    '--env', 'POSTGRES_USER=hikyo', '--env', 'POSTGRES_PASSWORD=hikyo', '--env', 'POSTGRES_DB=hikyo',
    '--publish', `127.0.0.1:${String(port)}:5432`, `postgres:${String(major)}-alpine`,
  ]);
  if (started.code !== 0) throw new Error(`starting PostgreSQL ${String(major)} failed: ${started.stderr}`);
  // TCP inside the container: the image's init server listens on the socket only, so this answers only once the real server runs.
  const psql = (sql: string, signal?: AbortSignal) => docker(['exec', name, 'psql', '-h', '127.0.0.1', '-U', 'hikyo', '-d', 'hikyo', '-tAc', sql], undefined, signal);
  await until(async (signal) => (await psql('select 1', signal)).code === 0, 60_000,
    async (signal) => `PostgreSQL ${String(major)} did not accept connections: ${(await docker(['logs', name], undefined, signal)).stderr.slice(-1_000)}`);
  return {
    name, psql,
    dsn: `postgres://hikyo:hikyo@127.0.0.1:${String(port)}/hikyo?sslmode=disable`,
    remove: async () => { removed(name, await docker(['rm', '--force', '--volumes', name])); },
  };
}

/** A homelab install from `server-unattended.yaml`, unchanged except for labels, ports and test inputs. */
export type Homelab = {
  project: string;
  container: string;
  dir: string;
  inputs: Record<string, string>;
  compose: (args: readonly string[], inputs?: Record<string, string>) => Promise<CliResult>;
  logs: (signal?: AbortSignal) => Promise<string>;
  down: () => Promise<void>;
};

export type HomelabOptions = {
  image: string;
  origin?: string;
  /** Published as 127.0.0.1:<browser>:8080 and 127.0.0.1:<browser+1>:8081; none when omitted. */
  browserPort?: number;
  serverEnvironment?: Record<string, string>;
};

export function homelab(options: HomelabOptions): Homelab {
  const project = laneName('compose');
  const dir = mkdtempSync(join(laneDir(), 'compose-'));
  for (const sub of ['data', 'upgrade']) {
    mkdirSync(join(dir, sub));
    chmodSync(join(dir, sub), 0o700);
  }
  writeFileSync(join(dir, 'root-key'), `${randomBytes(32).toString('hex')}\n`, { mode: 0o600 });
  const inputs: Record<string, string> = {
    HIKYO_SERVER_IMAGE: options.image,
    HIKYO_EXTERNAL_ORIGIN: options.origin ?? 'https://hikyo.example.com',
    HIKYO_TRUSTED_PROXY_CIDRS: '127.0.0.1/32',
    HIKYO_UPGRADE_INSTALLATION_DIR: join(dir, 'upgrade'),
    HIKYO_SERVER_DATA_DIR: join(dir, 'data'),
    HIKYO_SERVER_ROOT_KEY_FILE: join(dir, 'root-key'),
  };
  // JSON is YAML flow syntax, so the labels come from the same constant `OWNER` filters on.
  const labels = JSON.stringify({ ...OWNER_LABEL, 'hikyo-stories-run': runId() });
  const ports = options.browserPort === undefined
    ? '!reset []'
    : `!override [${JSON.stringify(`127.0.0.1:${String(options.browserPort)}:8080`)}, ${JSON.stringify(`127.0.0.1:${String(options.browserPort + 1)}:8081`)}]`;
  const environment = Object.entries(options.serverEnvironment ?? {}).map(([key, value]) => `      ${key}: ${JSON.stringify(value)}\n`).join('');
  // On Linux a bind mount keeps the host owner, so UID 65532 could not open the runner's 0700 directories;
  // Docker Desktop maps ownership itself. Root would need chown, which a test host must not require.
  const uid = process.platform === 'linux' && process.getuid !== undefined && process.getgid !== undefined
    ? `    user: ${JSON.stringify(`${String(process.getuid())}:${String(process.getgid())}`)}\n`
    : '';
  writeFileSync(join(dir, 'override.yaml'),
    `services:\n  server:\n    labels: ${labels}\n    ports: ${ports}\n${uid}` +
    (environment === '' ? '' : `    environment:\n${environment}`) +
    `networks:\n  default:\n    labels: ${labels}\n`);
  const compose = (args: readonly string[], env: Record<string, string> = inputs) =>
    docker(['compose', '--project-name', project, '--file', UNATTENDED_COMPOSE, '--file', join(dir, 'override.yaml'), ...args], dockerEnv(env));
  const container = `${project}-server-1`;
  return {
    project, container, dir, inputs, compose,
    logs: async (signal?: AbortSignal) => { const out = await docker(['logs', container], undefined, signal); return out.stdout + out.stderr; },
    down: async () => {
      // A failed `down` keeps the directory: its bind mounts may still be in use.
      removed(`Compose project ${project}`, await compose(['down', '--volumes', '--remove-orphans']));
      rmSync(dir, { recursive: true, force: true });
    },
  };
}

/**
 * Start a `hikyo server` on the host, wait until it logs `server ready` (or exits, or `ms` passes), call `whileServing`
 * if it serves, then stop it (`stopProcess`) and wait for its exit. `output` is everything it printed until it was ready or gave up.
 */
export async function serve<T>(
  binary: string, args: readonly string[], options: { cwd: string; env: NodeJS.ProcessEnv; onSpawn?: (pid: number) => void },
  whileServing: () => Promise<T>, ms = 60_000,
): Promise<{ served: boolean; output: string; result: T | undefined }> {
  const child = spawn(binary, [...args], { cwd: options.cwd, env: options.env, stdio: ['ignore', 'pipe', 'pipe'] });
  try {
    if (child.pid !== undefined) options.onSpawn?.(child.pid);
  } catch (error) {
    // A server its caller could not record must not outlive that failure.
    await stopProcess(child);
    throw error;
  }
  let output = '';
  const exited = new Promise<void>((resolve) => child.once('exit', () => resolve()));
  const served = await new Promise<boolean>((resolve, reject) => {
    // A bound, not a wait for flakiness: a booting server prints `server ready` or its refusal within seconds.
    const timer = setTimeout(() => resolve(false), ms);
    const read = (chunk: Buffer): void => {
      output += chunk.toString();
      if (output.includes('server ready')) { clearTimeout(timer); resolve(true); }
    };
    child.stdout.on('data', read);
    child.stderr.on('data', read);
    child.once('error', (error) => { clearTimeout(timer); reject(error); });
    void exited.then(() => { clearTimeout(timer); resolve(false); });
  });
  try {
    const printed = output;
    return { served, output: printed, result: served ? await whileServing() : undefined };
  } finally {
    await stopProcess(child);
  }
}

/**
 * Stop a child and resolve once it is gone: SIGTERM, then SIGKILL after `graceMs` (a server may keep draining
 * requests past its own grace period). A child that never started or already exited resolves at once.
 */
export async function stopProcess(child: ChildProcess, graceMs = 10_000): Promise<void> {
  if (child.pid === undefined || child.exitCode !== null || child.signalCode !== null) return;
  const exited = once(child, 'exit');
  const force = setTimeout(() => child.kill('SIGKILL'), graceMs);
  try {
    child.kill('SIGTERM');
    await exited;
  } finally {
    clearTimeout(force);
  }
}

/** `admin create`'s refusal before the server has written its first configuration (internal/service/self_config_seed_nodes.go). */
const ADMIN_NOT_YET = 'fresh server configuration is required';

/** Where `hikyo server --dev` keeps the root key it generated, in its working directory. */
export const DEV_ROOT_KEY = 'hikyo-dev.rootkey';

/**
 * `hikyo admin --dev create` on the host of a serving `server --dev` in `dir`, writing the authority to `authorityFile`.
 * It refuses until the server has written its first configuration, a moment after `server ready`, so that refusal is retried; the
 * server then installs the configuration it committed, and answers 503 until `/readyz` on `operationalPort` says 200.
 */
export async function createFirstAdmin(
  binary: string, dir: string, env: NodeJS.ProcessEnv, operationalPort: number, username: string, authorityFile: string,
): Promise<void> {
  // `admin` reads the root key from the environment only (fixtures/instance.ts does the same).
  const adminEnv = { ...env, HIKYO_ROOT_KEY: readFileSync(join(dir, DEV_ROOT_KEY), 'utf8').trim() };
  let last = '';
  await until(async (signal) => {
    const created = await run(binary, ['admin', '--dev', 'create', '--username', username, '--output-file', authorityFile], { cwd: dir, env: adminEnv, signal });
    if (created.code === 0) return true;
    // Any other failure is final: once the account exists (say its authority was not delivered), a retry only reports "already has an account".
    if (!created.stderr.includes(ADMIN_NOT_YET)) throw new Error(`admin create failed (exit ${String(created.code)}): ${created.stderr}`);
    last = created.stderr;
    return false;
  }, 20_000, () => Promise.resolve(`admin create kept failing: ${last}`));
  const ready = (signal: AbortSignal) => fetch(`http://127.0.0.1:${String(operationalPort)}/readyz`, { signal }).then((response) => response.status === 200, () => false);
  await until(ready, 30_000, () => Promise.resolve('the configuration admin create committed never became ready'));
}

/** How long `until` lets `describe` run before it reports without the diagnostic. */
const DESCRIBE_MS = 10_000;

/** `until` gave up: the deadline passed without `ready`. Any other rejection is the probe's own failure. */
export class UntilTimeout extends Error {}

/**
 * Poll until `ready` holds; after `ms`, throw an `UntilTimeout` with the message `describe` builds then. The deadline also
 * ends a pending probe: `ready` gets a signal that aborts at the deadline (pass it on to `run`, `docker` or `fetch`), and an
 * answer that arrives after it counts as a miss. `describe` gets its own signal and bound.
 */
export async function until(
  ready: (signal: AbortSignal) => Promise<boolean>, ms: number, describe: (signal: AbortSignal) => Promise<string>,
): Promise<void> {
  const deadline = AbortSignal.timeout(ms);
  const expired = once(deadline, 'abort').then(() => false);
  for (;;) {
    // A probe the deadline cancelled rejects with its reason (fetch) or an AbortError caused by it (spawn): a miss, not a failure.
    const probe = ready(deadline).catch((error: unknown) => {
      if (deadline.aborted && (error === deadline.reason || (error instanceof Error && error.cause === deadline.reason))) return false;
      throw error;
    });
    if ((await Promise.race([probe, expired])) && !deadline.aborted) return;
    if (deadline.aborted) {
      const diagnostic = AbortSignal.timeout(DESCRIBE_MS);
      const unknown = once(diagnostic, 'abort').then(() => `gave up after ${String(ms / 1000)} s; the diagnostic did not finish within ${String(DESCRIBE_MS / 1000)} s`);
      throw new UntilTimeout(await Promise.race([describe(diagnostic), unknown]));
    }
    await Promise.race([new Promise((resolve) => setTimeout(resolve, 1_000)), expired]);
  }
}

/** First boot downloads and verifies the image's own release bundle (about 190 MB), so readiness can take minutes. */
export const FIRST_BOOT_MS = 240_000;

const tail = async (lab: Homelab, signal: AbortSignal) => (await lab.logs(signal)).slice(-2_000);

export async function waitReady(operationalPort: number, lab: Homelab, ms = FIRST_BOOT_MS): Promise<void> {
  const ready = (signal: AbortSignal) => fetch(`http://127.0.0.1:${String(operationalPort)}/readyz`, { signal }).then((response) => response.status === 200, () => false);
  await until(ready, ms, async (signal) => `the homelab instance was not ready within ${String(ms / 1000)} s; its log ends:\n${await tail(lab, signal)}`);
}

/** Wait until the instance's log matches `pattern` (a refusal is logged, then the restart policy retries). */
export async function waitForLog(lab: Homelab, pattern: RegExp, ms = FIRST_BOOT_MS): Promise<string> {
  let text = '';
  await until(async (signal) => pattern.test((text = await lab.logs(signal))), ms,
    async (signal) => `no log line matched ${String(pattern)} within ${String(ms / 1000)} s; the log ends:\n${await tail(lab, signal)}`);
  return text;
}
