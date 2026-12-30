import { spawnSync } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { request } from 'node:http';
import { hostname } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

import { z } from 'zod';

/**
 * The disposable PostgreSQL the real-server rotation flow mints roles in (#1556).
 *
 * The provider always dials with TLS verify-full, so global setup makes a CA and
 * a server certificate and hands the flows server that CA and an egress
 * exception; the flow starts the container and removes it. The container is
 * driven through the Engine API socket, because CI runs the browser in a job
 * container that mounts the socket and has no docker CLI. Linux only: Go reads
 * SSL_CERT_FILE there and not on macOS.
 */

const SOCKET = '/var/run/docker.sock';
// Pinned by digest, as the browser job's own image is.
const IMAGE = 'postgres:18-alpine@sha256:8b91ad9fee480dd9c050dd82285299bd6922db2a7cf19afb00fdb936ec561ce5';
/** The pull is inside one test's timeout, so a slow registry is named rather than left to it. */
const PULL_TIMEOUT_MS = 90_000;
const DIR = fileURLToPath(new URL('../.auth/rotation-pg', import.meta.url));
/**
 * Parallel local sessions share one Docker daemon and already take their own
 * ports, so the container name and published port follow the main one.
 */
const MAIN_PORT = Number(process.env['HIKYO_E2E_PORT'] ?? 28_789);
const NAME = `hikyo-e2e-rotation-pg-${String(MAIN_PORT)}`;
/** Published only when the runner is not itself a container. */
const HOST_PORT = MAIN_PORT + 8;
/** Bounds every Engine API call but the pull, so a daemon that never answers is reported. */
const ENGINE_TIMEOUT_MS = 30_000;
const SYSTEM_ROOTS = '/etc/ssl/certs/ca-certificates.crt';

const zTarget = z.object({
  origin: z.string(),
  adminPassword: z.string(),
  /** The job container's Docker network, or empty on a plain host. */
  network: z.string(),
});

function platformUnavailable(): string | undefined {
  if (process.platform !== 'linux') return 'the server reads a test CA (SSL_CERT_FILE) only on Linux';
  if (!existsSync(SOCKET)) return `no Docker socket at ${SOCKET}`;
  return undefined;
}

/** Why the real-server rotation flow cannot run here, or undefined. */
export function rotationPostgresUnavailable(): string | undefined {
  return platformUnavailable() ?? (existsSync(join(DIR, 'target.json')) ? undefined : 'global setup could not reach Docker');
}

type Reply = { status: number; body: string };

function engine(method: string, path: string, body?: unknown, signal: AbortSignal = AbortSignal.timeout(ENGINE_TIMEOUT_MS)): Promise<Reply> {
  return new Promise((resolve, reject) => {
    // A bare AbortError names neither the call nor the daemon.
    const failed = (cause: Error) => reject(new Error(`docker ${method} ${path} ${signal.aborted ? 'timed out' : `failed: ${cause.message}`}`, { cause }));
    const payload = body === undefined ? undefined : JSON.stringify(body);
    const sent = request(
      {
        socketPath: SOCKET, method, path, signal,
        headers: payload === undefined ? {} : { 'Content-Type': 'application/json', 'Content-Length': Buffer.byteLength(payload) },
      },
      (answer) => {
        const chunks: Buffer[] = [];
        answer.on('data', (chunk: Buffer) => chunks.push(chunk));
        answer.on('error', failed);
        answer.on('end', () => resolve({ status: answer.statusCode ?? 0, body: Buffer.concat(chunks).toString('utf8') }));
      },
    );
    sent.on('error', failed);
    sent.end(payload);
  });
}

async function must(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<string> {
  const reply = await engine(method, path, body, signal);
  if (reply.status >= 300) throw new Error(`docker ${method} ${path} answered ${String(reply.status)}: ${reply.body.slice(0, 500)}`);
  return reply.body;
}

/** The network of the container this process runs in, or empty on a plain host. */
async function ownNetwork(): Promise<string> {
  const reply = await engine('GET', `/containers/${encodeURIComponent(hostname())}/json`);
  if (reply.status === 404) return '';
  if (reply.status !== 200) throw new Error(`docker could not inspect this runner: ${String(reply.status)} ${reply.body.slice(0, 500)}`);
  const networks = Object.keys(z.object({ NetworkSettings: z.object({ Networks: z.record(z.string(), z.unknown()) }) }).parse(JSON.parse(reply.body)).NetworkSettings.Networks);
  const [network] = networks;
  if (network === undefined) throw new Error('the runner container is on no Docker network');
  return network;
}

function openssl(args: readonly string[]): void {
  const done = spawnSync('openssl', args, { cwd: DIR, encoding: 'utf8' });
  if (done.status !== 0) throw new Error(`openssl ${args[0] ?? ''} failed: ${done.stderr}`);
}

/**
 * Makes the certificates and the egress exception, and returns the environment
 * the flows server needs to reach the database. Empty where the flow cannot run.
 */
export async function prepareRotationPostgres(): Promise<NodeJS.ProcessEnv> {
  rmSync(DIR, { recursive: true, force: true });
  if (platformUnavailable() !== undefined) return {};
  let network: string;
  try {
    network = await ownNetwork();
  } catch (error) {
    // A developer without access to Docker still runs every other flow; CI fails here.
    if (process.env['CI'] !== undefined) throw error;
    process.stderr.write(`rotation database unavailable: ${String(error)}\n`);
    return {};
  }
  mkdirSync(DIR, { recursive: true, mode: 0o700 });
  const host = network === '' ? 'localhost' : NAME;
  const port = network === '' ? HOST_PORT : 5432;
  openssl(['req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-keyout', 'ca.key', '-out', 'ca.crt', '-days', '1',
    '-subj', '/CN=hikyo-e2e-rotation-ca', '-addext', 'basicConstraints=critical,CA:TRUE']);
  openssl(['req', '-newkey', 'rsa:2048', '-nodes', '-keyout', 'server.key', '-out', 'server.csr', '-subj', `/CN=${host}`]);
  writeFileSync(join(DIR, 'server.ext'), `subjectAltName=DNS:${host}\n`);
  openssl(['x509', '-req', '-in', 'server.csr', '-CA', 'ca.crt', '-CAkey', 'ca.key', '-CAcreateserial', '-out', 'server.crt', '-days', '1', '-extfile', 'server.ext']);
  // SSL_CERT_FILE replaces the system bundle, so the bundle keeps the system roots.
  const roots = existsSync(SYSTEM_ROOTS) ? readFileSync(SYSTEM_ROOTS, 'utf8') : '';
  writeFileSync(join(DIR, 'roots.pem'), `${roots}\n${readFileSync(join(DIR, 'ca.crt'), 'utf8')}`);
  const target = { origin: `postgres://hikyo_admin@${host}:${String(port)}/app`, adminPassword: randomBytes(18).toString('hex'), network };
  const cidrs = network === '' ? ['127.0.0.0/8', '::1/128'] : ['10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16'];
  writeFileSync(join(DIR, 'egress.json'), JSON.stringify({ [target.origin]: cidrs }));
  writeFileSync(join(DIR, 'target.json'), JSON.stringify(target), { mode: 0o600 });
  return { SSL_CERT_FILE: join(DIR, 'roots.pem'), HIKYO_DYNAMIC_EGRESS_POLICY_FILE: join(DIR, 'egress.json') };
}

export type RotationPostgres = { origin: string; adminPassword: string; remove: () => Promise<void> };

async function removeContainer(): Promise<void> {
  const reply = await engine('DELETE', `/containers/${NAME}?force=true&v=true`);
  if (reply.status !== 204 && reply.status !== 404) throw new Error(`removing ${NAME} answered ${String(reply.status)}: ${reply.body.slice(0, 500)}`);
}

/**
 * Removes a database whose flow never got to: a killed worker, or a create whose
 * answer was lost. Global teardown calls it on every run.
 */
export async function removeRotationPostgres(): Promise<void> {
  if (rotationPostgresUnavailable() !== undefined) return;
  try {
    await removeContainer();
  } catch (error) {
    // As in setup: CI fails, a developer's passing run does not.
    if (process.env['CI'] !== undefined) throw error;
    process.stderr.write(`rotation database not removed: ${String(error)}\n`);
  }
}

/** Starts the database. The caller removes it, and retries its first connection. */
export async function startRotationPostgres(): Promise<RotationPostgres> {
  const target = zTarget.parse(JSON.parse(readFileSync(join(DIR, 'target.json'), 'utf8')));
  if ((await engine('GET', `/images/${IMAGE}/json`)).status !== 200) {
    // A failed pull still answers 200 and reports the failure inside the stream.
    const deadline = AbortSignal.timeout(PULL_TIMEOUT_MS);
    const progress = await must('POST', `/images/create?fromImage=${encodeURIComponent(IMAGE)}`, undefined, deadline).catch((error: unknown) => {
      if (deadline.aborted) throw new Error(`pulling ${IMAGE} took longer than ${String(PULL_TIMEOUT_MS / 1000)}s`, { cause: error });
      throw error;
    });
    if (progress.includes('"error"')) throw new Error(`pulling ${IMAGE} failed: ${progress.slice(-500)}`);
  }
  await removeContainer();
  const sql = [
    'CREATE ROLE app_reader NOLOGIN;',
    `CREATE ROLE hikyo_admin LOGIN CREATEROLE PASSWORD '${target.adminPassword}';`,
    'GRANT app_reader TO hikyo_admin WITH ADMIN OPTION;',
    'GRANT CONNECT ON DATABASE app TO hikyo_admin;',
  ].join('\n');
  const start = [
    'set -e; mkdir -p /tls',
    'printf %s "$TLS_CRT" > /tls/server.crt',
    'printf %s "$TLS_KEY" > /tls/server.key',
    'chown postgres /tls/server.crt /tls/server.key; chmod 600 /tls/server.key',
    'printf %s "$INIT_SQL" > /docker-entrypoint-initdb.d/rotation.sql',
    'exec docker-entrypoint.sh postgres -c ssl=on -c ssl_cert_file=/tls/server.crt -c ssl_key_file=/tls/server.key',
  ].join('\n');
  // A create whose answer is lost still made the container, so it is inside too.
  try {
    await must('POST', `/containers/create?name=${NAME}`, {
      Image: IMAGE,
      Entrypoint: ['sh', '-c'],
      Cmd: [start],
      Env: [
        `POSTGRES_PASSWORD=${randomBytes(18).toString('hex')}`, 'POSTGRES_DB=app', `INIT_SQL=${sql}`,
        `TLS_CRT=${readFileSync(join(DIR, 'server.crt'), 'utf8')}`, `TLS_KEY=${readFileSync(join(DIR, 'server.key'), 'utf8')}`,
      ],
      ExposedPorts: { '5432/tcp': {} },
      HostConfig: target.network === ''
        ? { PortBindings: { '5432/tcp': [{ HostIp: '127.0.0.1', HostPort: String(HOST_PORT) }] } }
        : { NetworkMode: target.network },
    });
    await must('POST', `/containers/${NAME}/start`);
  } catch (error) {
    // The failure to report is the create or start one, not the cleanup's.
    await removeContainer().catch((cleanup: unknown) => process.stderr.write(`rotation database not removed: ${String(cleanup)}\n`));
    throw error;
  }
  return { origin: target.origin, adminPassword: target.adminPassword, remove: removeContainer };
}
