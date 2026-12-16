import { spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import type { Story } from '@dunky13/assero-playwright';

import { collect, type CliResult } from './cli.ts';

/**
 * The opt-in container and install lane (README, "Container and install lane"). Global setup
 * probes Docker and builds what the lane needs once per run; every container, network and volume
 * carries OWNER plus this run's label, so teardown removes exactly what this run created.
 */
export const repoRoot = fileURLToPath(new URL('../../..', import.meta.url));
const OWNER = 'owner=user-stories-lane';
const RUN = 'HIKYO_STORIES_CONTAINER_RUN';
const DOCKER_ERROR = 'HIKYO_STORIES_DOCKER_ERROR';
const LANE_DIR = 'HIKYO_STORIES_LANE_DIR';
export const UNATTENDED_COMPOSE = join(repoRoot, 'install/compose/server-unattended.yaml');

const laneOn = (): boolean => process.env['HIKYO_STORIES_CONTAINERS'] === '1';
const runId = (): string => process.env[RUN] ?? 'none';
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
export const releaseImage = (): string => process.env['HIKYO_STORIES_RELEASE_IMAGE'] ?? '';
export function requireReleaseImage(story: Story): string {
  requireLane(story);
  story.assume(releaseImage() !== '', 'production boot needs a signed release image: set HIKYO_STORIES_RELEASE_IMAGE');
  return releaseImage();
}

/** Host ports for lane resources: a block of 20 that stays clear of the suite's server and local PostgreSQL. */
export function lanePort(offset: number): number {
  return Number(process.env['HIKYO_STORIES_CONTAINER_PORT_BASE'] ?? 48971) + offset;
}

/** The non-UI binary global setup built for this run. */
export function noUiBinary(): string {
  return join(process.env[LANE_DIR] ?? '', 'hikyo-noui');
}

export function run(command: string, args: readonly string[], options: { cwd?: string; env?: NodeJS.ProcessEnv } = {}): Promise<CliResult> {
  return collect(spawn(command, [...args], { cwd: options.cwd ?? repoRoot, env: options.env ?? process.env, stdio: ['ignore', 'pipe', 'pipe'] }));
}

export const docker = (args: readonly string[], env?: NodeJS.ProcessEnv): Promise<CliResult> => run('docker', args, env === undefined ? {} : { env });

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
  process.env[RUN] ??= `${Date.now().toString(36)}${randomBytes(2).toString('hex')}`;
  const probe = await docker(['info', '--format', '{{.ServerVersion}}']).catch((error: unknown) => ({ code: -1, stdout: '', stderr: String(error) }));
  if (probe.code !== 0) {
    process.env[DOCKER_ERROR] = probe.stderr.trim().split('\n')[0] ?? `docker info exited ${String(probe.code)}`;
    return;
  }
  const dir = mkdtempSync(join(tmpdir(), 'hikyo-stories-lane-'));
  process.env[LANE_DIR] = dir;
  // US-EVAL-02/AC4 needs a build without `-tags ui`, the one the suite's own binary is not.
  const built = await run('go', ['build', '-o', noUiBinary(), './cmd/hikyo']);
  if (built.code !== 0) throw new Error(`building the non-UI binary failed: ${built.stderr}`);
}

/** Global teardown: remove this run's containers (with their anonymous volumes) and networks by label, then its files. */
export async function teardownLane(): Promise<void> {
  if (!laneOn() || process.env[RUN] === undefined) return;
  const filters = ['--filter', `label=${OWNER}`, '--filter', `label=${runLabel()}`];
  const failures: string[] = [];
  if (process.env[DOCKER_ERROR] === undefined) {
    const containers = (await docker(['ps', '-aq', ...filters])).stdout.split('\n').filter(Boolean);
    if (containers.length > 0) {
      const removed = await docker(['rm', '--force', '--volumes', ...containers]);
      if (removed.code !== 0) failures.push(removed.stderr);
    }
    const networks = (await docker(['network', 'ls', '-q', ...filters])).stdout.split('\n').filter(Boolean);
    if (networks.length > 0) {
      const removed = await docker(['network', 'rm', ...networks]);
      if (removed.code !== 0) failures.push(removed.stderr);
    }
  }
  const dir = process.env[LANE_DIR];
  if (dir !== undefined) rmSync(dir, { recursive: true, force: true });
  if (failures.length > 0) throw new Error(`lane teardown left resources labelled ${runLabel()}: ${failures.join('; ')}`);
}

/** A disposable PostgreSQL of a given major version, published on 127.0.0.1. */
export type Postgres = { name: string; dsn: string; psql: (sql: string) => Promise<CliResult>; remove: () => Promise<void> };

export async function startPostgres(major: number, port: number): Promise<Postgres> {
  const name = laneName(`pg${String(major)}`);
  const started = await docker([
    'run', '--detach', '--name', name, '--label', OWNER, '--label', runLabel(),
    '--env', 'POSTGRES_USER=hikyo', '--env', 'POSTGRES_PASSWORD=hikyo', '--env', 'POSTGRES_DB=hikyo',
    '--publish', `127.0.0.1:${String(port)}:5432`, `postgres:${String(major)}-alpine`,
  ]);
  if (started.code !== 0) throw new Error(`starting PostgreSQL ${String(major)} failed: ${started.stderr}`);
  // TCP inside the container: the image's init server listens on the socket only, so this answers only once the real server runs.
  const psql = (sql: string) => docker(['exec', name, 'psql', '-h', '127.0.0.1', '-U', 'hikyo', '-d', 'hikyo', '-tAc', sql]);
  await until(async () => (await psql('select 1')).code === 0, 60_000, async () => `PostgreSQL ${String(major)} did not accept connections: ${(await docker(['logs', name])).stderr.slice(-1_000)}`);
  return {
    name, psql,
    dsn: `postgres://hikyo:hikyo@127.0.0.1:${String(port)}/hikyo?sslmode=disable`,
    remove: async () => { await docker(['rm', '--force', '--volumes', name]); },
  };
}

/** A homelab install from `server-unattended.yaml`, unchanged except for labels, ports and test inputs. */
export type Homelab = {
  project: string;
  container: string;
  dir: string;
  inputs: Record<string, string>;
  compose: (args: readonly string[], inputs?: Record<string, string>) => Promise<CliResult>;
  logs: () => Promise<string>;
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
  const dir = mkdtempSync(join(process.env[LANE_DIR] ?? tmpdir(), 'compose-'));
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
  const labels = `{ owner: user-stories-lane, hikyo-stories-run: ${JSON.stringify(runId())} }`;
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
    logs: async () => { const out = await docker(['logs', container]); return out.stdout + out.stderr; },
    down: async () => {
      await compose(['down', '--volumes', '--remove-orphans']);
      rmSync(dir, { recursive: true, force: true });
    },
  };
}

/** Poll until `ready` holds; after `ms`, throw the message `describe` builds then. */
export async function until(ready: () => Promise<boolean>, ms: number, describe: () => Promise<string>): Promise<void> {
  const deadline = Date.now() + ms;
  while (!(await ready())) {
    if (Date.now() > deadline) throw new Error(await describe());
    await new Promise((resolve) => setTimeout(resolve, 1_000));
  }
}

/** First boot downloads and verifies the image's own release bundle (about 190 MB), so readiness can take minutes. */
export const FIRST_BOOT_MS = 240_000;

const tail = async (lab: Homelab) => (await lab.logs()).slice(-2_000);

export async function waitReady(operationalPort: number, lab: Homelab, ms = FIRST_BOOT_MS): Promise<void> {
  const ready = () => fetch(`http://127.0.0.1:${String(operationalPort)}/readyz`).then((response) => response.status === 200, () => false);
  await until(ready, ms, async () => `the homelab instance was not ready within ${String(ms / 1000)} s; its log ends:\n${await tail(lab)}`);
}

/** Wait until the instance's log matches `pattern` (a refusal is logged, then the restart policy retries). */
export async function waitForLog(lab: Homelab, pattern: RegExp, ms = FIRST_BOOT_MS): Promise<string> {
  let text = '';
  await until(async () => pattern.test((text = await lab.logs())), ms,
    async () => `no log line matched ${String(pattern)} within ${String(ms / 1000)} s; the log ends:\n${await tail(lab)}`);
  return text;
}
