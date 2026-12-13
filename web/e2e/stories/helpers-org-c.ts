import { spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import type { Browser } from '@playwright/test';
import { zInvitationResult } from '@hikyo/zod';

import { withSharedAdmin } from '../fixtures/accounts.ts';
import { browserApi } from '../fixtures/api.ts';
import { BASE_URL, readStorySeed, STORIES_STORAGE_STATE } from '../fixtures/instance.ts';
import type { CliHome, CliResult } from './cli.ts';

/** One prompt a person answers: when the terminal output contains `when` (after the previous answer), type `send`. */
export type Answer = { when: string; send: string };

/**
 * Run a verb that insists on a controlling terminal (`login`, `dev session`, the factor verbs) on a
 * pseudo-terminal and type the answers when the prompts appear, as a person would. `cat |` makes the
 * input a pipe, which BSD `script` accepts (it refuses a socket). Output (stderr included) arrives on one stream.
 */
export function onTerminal(home: CliHome, args: readonly string[], answers: readonly Answer[], cwd?: string): Promise<CliResult> {
  const words = [readStorySeed().binary, ...args].map((word) => `'${word.replaceAll("'", "'\\''")}'`).join(' ');
  const pty = process.platform === 'darwin' ? `script -q /dev/null ${words}` : `script -qec "${words.replaceAll('"', '\\"')}" /dev/null`;
  // `cat` holds the pipeline open until its input ends, so the sentinel tells us when to close it.
  const child = spawn('sh', ['-c', `cat | { ${pty}; echo "__EXIT__$?"; }`], {
    cwd,
    env: { ...process.env, HOME: home.stateDir, HIKYO_STATE_DIR: home.stateDir },
    stdio: ['pipe', 'pipe', 'pipe'],
  });
  return new Promise((resolve, reject) => {
    let stdout = '';
    let consumed = 0;
    let next = 0;
    const timer = setTimeout(() => { child.kill(); reject(new Error(`hikyo ${args.join(' ')} did not finish in 60s; output so far:\n${stdout}`)); }, 60_000);
    child.stdout.on('data', (chunk: Buffer) => {
      stdout += chunk.toString();
      if (stdout.includes('__EXIT__')) child.stdin.end();
      const answer = answers[next];
      if (answer !== undefined && stdout.slice(consumed).includes(answer.when)) {
        consumed = stdout.length;
        next += 1;
        child.stdin.write(`${answer.send}\n`);
        if (next === answers.length) child.stdin.end();
      }
    });
    child.stderr.on('data', (chunk: Buffer) => { stdout += chunk.toString(); });
    child.once('error', (error) => { clearTimeout(timer); reject(error); });
    child.once('close', () => {
      clearTimeout(timer);
      const exit = /__EXIT__(\d+)/.exec(stdout)?.[1];
      resolve({ code: exit === undefined ? -1 : Number(exit), stdout: stdout.replace(/__EXIT__\d+\s*$/, ''), stderr: '' });
    });
  });
}

/** `hikyo dev session`: the consent, then a fresh authenticator code. */
export function mintDeveloperCredential(home: CliHome, target: readonly string[], code: string): Promise<CliResult> {
  return onTerminal(home, ['dev', 'session', ...target], [{ when: 'Proceed [y/N]', send: 'y' }, { when: 'authenticator code:', send: code }]);
}

/** An instance administrator with a password and no second factor: what a fresh install's first account is. */
export async function plainOperator(browser: Browser): Promise<{ username: string; password: string }> {
  const username = `first-${Date.now().toString(36)}-${randomBytes(3).toString('hex')}`;
  const password = randomBytes(24).toString('base64url');
  const invitation = await withSharedAdmin(browser, (page) =>
    browserApi(page, 'POST', '/api/v1/instance/invitations', zInvitationResult, { username, template: 'operator' }),
    STORIES_STORAGE_STATE);
  const established = await fetch(`${BASE_URL}/api/v1/auth/credential/establish`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ authority: invitation.authority, password }),
  });
  if (established.status !== 204) throw new Error(`establishing ${username} answered ${String(established.status)}`);
  return { username, password };
}
