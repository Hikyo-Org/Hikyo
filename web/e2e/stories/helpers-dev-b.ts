import { spawn } from 'node:child_process';
import { mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { z } from 'zod';

import type { EnrolledAccount } from '../fixtures/accounts.ts';
import { zFixtureStaged } from '../fixtures/api.ts';
import { readStorySeed } from '../fixtures/instance.ts';
import type { CliHome, CliResult } from './cli.ts';

/** Group devB helpers: `cli.ts`'s `hikyo` has no working directory or extra environment, which `run` and CI stories need. */

type Where = { cwd?: string; env?: Record<string, string> };

function environment(home: CliHome, extra: Record<string, string> = {}): NodeJS.ProcessEnv {
  const path = process.env['PATH'];
  return { ...(path === undefined ? {} : { PATH: path }), HOME: home.stateDir, HIKYO_STATE_DIR: home.stateDir, ...extra };
}

/** Run a verb with no terminal, from `cwd`, with `env` added to the minimal CLI environment. */
export function hikyoIn(home: CliHome, args: readonly string[], where: Where = {}): Promise<CliResult> {
  const child = spawn(readStorySeed().binary, [...args], {
    env: environment(home, where.env),
    ...(where.cwd === undefined ? {} : { cwd: where.cwd }),
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  return new Promise((resolve, reject) => {
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (chunk: Buffer) => { stdout += chunk.toString(); });
    child.stderr.on('data', (chunk: Buffer) => { stderr += chunk.toString(); });
    child.once('error', reject);
    child.once('close', (code) => resolve({ code: code ?? -1, stdout, stderr }));
  });
}

/** A repository-like directory holding a `.hikyo.json` that pins the immutable IDs `hikyo dev session` requires. */
export function pinnedDirectory(pin: { instance: string; org: string; project: string; env: string }): string {
  const dir = mkdtempSync(join(tmpdir(), 'hikyo-story-repo-'));
  writeFileSync(join(dir, '.hikyo.json'), JSON.stringify(pin));
  return dir;
}

export function removeDirectory(dir: string): void {
  rmSync(dir, { recursive: true, force: true });
}

/** Drives a verb that asks for consent and an authenticator code on a pseudo-terminal: `script` cannot, because it needs a terminal on its own stdin. */
const PTY_DRIVER = `
import os, pty, sys
binary, *args = sys.argv[1:]
code = os.environ['HIKYO_STORY_TOTP'].encode()
pid, fd = pty.fork()
if pid == 0:
    os.execv(binary, [binary, *args])
seen, consented, coded = b'', False, False
while True:
    try:
        data = os.read(fd, 4096)
    except OSError:
        break
    if not data:
        break
    sys.stdout.buffer.write(data)
    sys.stdout.buffer.flush()
    seen += data
    if not consented and b'Proceed' in seen:
        os.write(fd, b'y\\n')
        consented, seen = True, b''
    elif not coded and b'authenticator' in seen:
        os.write(fd, code + b'\\n')
        coded = True
_, status = os.waitpid(pid, 0)
sys.exit(os.waitstatus_to_exitcode(status))
`;

/**
 * Run a verb the way a developer does at a prompt: on a pseudo-terminal, answering a consent
 * question with y and the authenticator prompt with the account's next code.
 */
export async function onTerminal(home: CliHome, account: EnrolledAccount, args: readonly string[], cwd: string): Promise<CliResult> {
  const code = await account.ledger.next();
  const child = spawn('python3', ['-I', '-c', PTY_DRIVER, readStorySeed().binary, ...args], {
    env: environment(home, { HIKYO_STORY_TOTP: code }),
    cwd,
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  return new Promise((resolve, reject) => {
    let stdout = '';
    let stderr = '';
    const timer = setTimeout(() => { child.kill(); reject(new Error(`hikyo ${args.join(' ')} did not finish in 90s; output so far:\n${stdout}${stderr}`)); }, 90_000);
    child.stdout.on('data', (chunk: Buffer) => { stdout += chunk.toString(); });
    child.stderr.on('data', (chunk: Buffer) => { stderr += chunk.toString(); });
    child.once('error', (error) => { clearTimeout(timer); reject(error); });
    child.once('close', (exit) => { clearTimeout(timer); resolve({ code: exit ?? -1, stdout, stderr }); });
  });
}

/** Mint a developer credential for the environment pinned in `cwd`. */
export const mintDeveloperSession = (home: CliHome, account: EnrolledAccount, args: readonly string[], cwd: string) =>
  onTerminal(home, account, ['dev', 'session', ...args], cwd);

/** Add a published secret key to a project built by `publishedProject`, through the API as `bearer`. */
export async function publishSecret(
  call: <T>(method: string, path: string, schema: z.ZodType<T>, body?: Record<string, unknown>) => Promise<T>,
  target: { path: string; env: string },
  name: string,
  value: string,
): Promise<string> {
  const zId = z.object({ id: z.string() });
  const { id } = await call('POST', `${target.path}/keys`, zId, { name, classification: 'secret', folder_path: 'app', declaration: { rule: { type: 'string' } } });
  const staged = await call('PUT', `${target.path}/environments/${target.env}/values/${name}`, zFixtureStaged, { value });
  await call('POST', `${target.path}/environments/${target.env}/publish`, z.object({}).passthrough(), { version_ids: [staged.version_id] });
  return id;
}

/** Whether any file under `dir` contains `needle`: the check that a secret never reached the disk. */
export function treeContains(dir: string, needle: string): boolean {
  return readdirSync(dir, { withFileTypes: true }).some((entry) => {
    const path = join(entry.parentPath, entry.name);
    return entry.isDirectory() ? treeContains(path, needle) : readFileSync(path, 'utf8').includes(needle);
  });
}

/** The `NAME=value` lines a `run -- env` child printed, as a map. */
export function parseEnv(stdout: string): Map<string, string> {
  return new Map(stdout.split('\n').flatMap((line) => {
    const at = line.indexOf('=');
    return at > 0 ? [[line.slice(0, at), line.slice(at + 1)] as [string, string]] : [];
  }));
}
