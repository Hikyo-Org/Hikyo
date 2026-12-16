import { spawn } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { expect, type Page } from '@playwright/test';
import { z } from 'zod';

import { readStorySeed } from '../fixtures/instance.ts';

export type CliResult = { code: number; stdout: string; stderr: string };

/** One persona's CLI: its own state directory, so sessions never leak between stories. */
export type CliHome = { root: string; stateDir: string; trustFile: string };

/** `instance` defaults to the suite's own server; a story that boots its own passes that one's origin and socket. */
export function newCliHome(name = 'stories', instance?: { origin: string; cliSocket: string }): CliHome {
  const seed = instance ?? readStorySeed();
  const stateDir = mkdtempSync(join(tmpdir(), 'hikyo-story-cli-'));
  const trustFile = join(stateDir, 'trust.json');
  // The loopback http origin is trusted through the server's local CLI socket,
  // which is what a provisioned bundle carries (internal/cli/trust.go).
  writeFileSync(trustFile, JSON.stringify({ name, origin: seed.origin, cli_socket: seed.cliSocket }), { mode: 0o600 });
  mkdirSync(join(stateDir, 'state'), { mode: 0o700 });
  return { root: stateDir, stateDir: join(stateDir, 'state'), trustFile };
}

/** Remove a persona's CLI home (trust file and stored sessions). */
export function removeCliHome(home: CliHome): void {
  rmSync(home.root, { recursive: true, force: true });
}

function environment(home: CliHome): NodeJS.ProcessEnv {
  const path = process.env['PATH'];
  return { ...(path === undefined ? {} : { PATH: path }), HOME: home.stateDir, HIKYO_STATE_DIR: home.stateDir };
}

/** Run a verb that needs no terminal, with stdin closed. */
export function hikyo(home: CliHome, args: readonly string[]): Promise<CliResult> {
  return collect(spawn(readStorySeed().binary, [...args], { env: environment(home), stdio: ['ignore', 'pipe', 'pipe'] }));
}

/** The age recipient `backup keygen` prints for the identity it minted. */
export function publicRecipient(keygenStderr: string): string {
  const recipient = /public recipient \(safe to configure\): (age1\S+)/.exec(keygenStderr)?.[1];
  if (recipient === undefined) throw new Error(`backup keygen printed no recipient:\n${keygenStderr}`);
  return recipient;
}

export function collect(child: ReturnType<typeof spawn>): Promise<CliResult> {
  return new Promise((resolve, reject) => {
    let stdout = '';
    let stderr = '';
    child.stdout?.on('data', (chunk: Buffer) => { stdout += chunk.toString(); });
    child.stderr?.on('data', (chunk: Buffer) => { stderr += chunk.toString(); });
    child.once('error', reject);
    child.once('close', (code) => resolve({ code: code ?? -1, stdout, stderr }));
  });
}

/**
 * `hikyo login` refuses to run without a controlling terminal (docs: "Both need a
 * controlling terminal"), and CI has none. `script` gives the child a pseudo-terminal,
 * which is what a person typing at a prompt has. Its output (stderr included) arrives
 * on one stream.
 */
function onPty(binary: string, args: readonly string[]): [string, string[]] {
  if (process.platform === 'darwin') return ['script', ['-q', '/dev/null', binary, ...args]];
  const quoted = [binary, ...args].map((word) => `'${word.replaceAll("'", "'\\''")}'`).join(' ');
  return ['script', ['-qec', quoted, '/dev/null']];
}

export type DeviceLogin = { userCode: string; finished: Promise<CliResult> };

/** Logins still polling for approval; a failed criterion must not leave them running. */
const pendingLogins = new Set<ReturnType<typeof spawn>>();

/** Kill every login that has not exited. Call it from `afterAll`. */
export function stopDeviceLogins(): void {
  for (const child of pendingLogins) child.kill();
}

/**
 * Start `hikyo login <origin> --device --trust-file F` and return the code it
 * prints. `finished` settles when the CLI exits, which it does once the code is approved.
 */
export function startDeviceLogin(home: CliHome, origin: string, loginArgs: readonly string[] = ['login', origin, '--device']): Promise<DeviceLogin> {
  const [command, argv] = onPty(readStorySeed().binary, [...loginArgs, '--trust-file', home.trustFile]);
  const child = spawn(command, argv, { env: environment(home), stdio: ['ignore', 'pipe', 'pipe'] });
  pendingLogins.add(child);
  const finished = collect(child).finally(() => pendingLogins.delete(child));
  // A startup failure (ENOENT) rejects the start promise below; `finished` would otherwise reject unhandled.
  finished.catch(() => undefined);
  return new Promise((resolve, reject) => {
    let seen = '';
    const timer = setTimeout(() => {
      child.kill();
      reject(new Error(`the CLI printed no device code in 15s; output so far:\n${seen}`));
    }, 15_000);
    child.stdout?.on('data', (chunk: Buffer) => {
      seen += chunk.toString();
      const match = /Enter code: ([0-9A-Z]{8})/.exec(seen);
      if (match?.[1] !== undefined) {
        clearTimeout(timer);
        resolve({ userCode: match[1], finished });
      }
    });
    child.once('error', (error) => { clearTimeout(timer); reject(error); });
    child.once('close', (code) => { clearTimeout(timer); reject(new Error(`the CLI exited (${String(code)}) before printing a device code:\n${seen}`)); });
  });
}

const zSessions = z.record(z.string(), z.object({ token: z.string() }));

/** The bearer the CLI stored for an instance, to prove the server refuses it after logout. */
export function storedToken(home: CliHome, instance: string): string {
  const token = zSessions.parse(JSON.parse(readFileSync(join(home.stateDir, 'sessions.json'), 'utf8')))[instance]?.token;
  if (token === undefined) throw new Error(`the CLI holds no session for ${instance}`);
  return token;
}

/** Approve a device-code login in a browser signed in as `account`, and wait for the CLI to finish. */
export async function approve(page: Page, device: DeviceLogin): Promise<void> {
  await page.goto('/login/cli?device=1');
  await page.getByLabel('Device code').fill(device.userCode);
  await page.getByRole('button', { name: 'Continue' }).click();
  await page.getByRole('button', { name: 'Authorize sign-in', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Sign-in approved' })).toBeVisible();
  const done = await device.finished;
  expect(done.code, done.stdout).toBe(0);
}
