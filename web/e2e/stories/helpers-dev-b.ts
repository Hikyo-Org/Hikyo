import { spawn } from 'node:child_process';
import { mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { readStorySeed } from '../fixtures/instance.ts';
import type { CliHome, CliResult } from './cli.ts';
import { cliEnvironment } from './helpers-terminal.ts';

type Where = { cwd?: string; env?: Record<string, string> };

/** Run a verb with no terminal, from `cwd` (`cli.ts`'s `hikyo` has neither a working directory nor extra environment), with `env` added to the minimal CLI environment. */
export function hikyoIn(home: CliHome, args: readonly string[], where: Where = {}): Promise<CliResult> {
  const child = spawn(readStorySeed().binary, [...args], {
    env: cliEnvironment(home, where.env),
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

/** Whether any file under `dir` contains `needle`: the check that a secret never reached the disk. */
export function treeContains(dir: string, needle: string): boolean {
  return readdirSync(dir, { withFileTypes: true }).some((entry) => {
    const path = join(entry.parentPath, entry.name);
    return entry.isDirectory() ? treeContains(path, needle) : readFileSync(path, 'utf8').includes(needle);
  });
}

/** The `NAME=value` lines a `run -- env` child printed, as a map. */
export function parseEnv(stdout: string): Map<string, string> {
  return new Map(stdout.split('\n').flatMap((line): Array<[string, string]> => {
    const at = line.indexOf('=');
    return at > 0 ? [[line.slice(0, at), line.slice(at + 1)]] : [];
  }));
}
