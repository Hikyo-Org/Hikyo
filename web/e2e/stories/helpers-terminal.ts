import { spawn } from 'node:child_process';

import type { EnrolledAccount } from '../fixtures/accounts.ts';
import { readStorySeed } from '../fixtures/instance.ts';
import type { CliHome, CliResult } from './cli.ts';

/** The CLI's environment: a minimal one, so an ambient `HIKYO_*` variable or token on the host never reaches the binary under test. */
export function cliEnvironment(home: CliHome, extra: Record<string, string> = {}): NodeJS.ProcessEnv {
  const path = process.env['PATH'];
  return { ...(path === undefined ? {} : { PATH: path }), HOME: home.stateDir, HIKYO_STATE_DIR: home.stateDir, ...extra };
}

/**
 * One prompt a person answers: when the terminal output contains `when` (after the previous answer), type `send`.
 * A function is called when the prompt appears, so a time-limited code is drawn as late as possible.
 */
export type Answer = { when: string; send: string | (() => Promise<string>) };

/**
 * Run a verb that insists on a controlling terminal (`login`, `dev session`, the factor verbs) on a
 * pseudo-terminal and type the answers when their prompts appear, in any order and once each, as a person would.
 * `cat |` makes the input a pipe, which BSD `script` accepts (it refuses a socket). Output (stderr included)
 * arrives on one stream, and the exit status comes from a sentinel line after the child exits.
 */
export function onTerminal(home: CliHome, args: readonly string[], answers: readonly Answer[], cwd?: string, extraEnv: Record<string, string> = {}): Promise<CliResult> {
  const words = [readStorySeed().binary, ...args].map((word) => `'${word.replaceAll("'", "'\\''")}'`).join(' ');
  const pty = process.platform === 'darwin' ? `script -q /dev/null ${words}` : `script -qec "${words.replaceAll('"', '\\"')}" /dev/null`;
  // `cat` holds the pipeline open until its input ends, so the sentinel tells us when to close it.
  const child = spawn('sh', ['-c', `cat | { ${pty}; echo "__EXIT__$?"; }`], {
    cwd,
    env: cliEnvironment(home, extraEnv),
    stdio: ['pipe', 'pipe', 'pipe'],
  });
  return new Promise((resolve, reject) => {
    let stdout = '';
    let consumed = 0;
    const pending = [...answers];
    const timer = setTimeout(() => { child.kill(); reject(new Error(`hikyo ${args.join(' ')} did not finish in 90s; output so far:\n${stdout}`)); }, 90_000);
    const type = (answer: Answer): void => {
      void Promise.resolve(typeof answer.send === 'string' ? answer.send : answer.send()).then(
        (text) => { if (child.stdin.writable) child.stdin.write(`${text}\n`); },
        (error: unknown) => { clearTimeout(timer); child.kill(); reject(error instanceof Error ? error : new Error(String(error))); },
      );
    };
    child.stdout.on('data', (chunk: Buffer) => {
      stdout += chunk.toString();
      if (stdout.includes('__EXIT__')) child.stdin.end();
      const index = pending.findIndex((answer) => stdout.slice(consumed).includes(answer.when));
      const answer = pending[index];
      if (answer !== undefined) {
        pending.splice(index, 1);
        consumed = stdout.length;
        type(answer);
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

/** `hikyo dev session`: the consent, then a fresh authenticator code drawn when the prompt appears. Mints for the target in `args` or in `cwd`'s `.hikyo.json`. */
export function mintDeveloperSession(home: CliHome, account: EnrolledAccount, args: readonly string[], cwd?: string): Promise<CliResult> {
  return onTerminal(home, ['dev', 'session', ...args], [
    { when: 'Proceed [y/N]', send: 'y' },
    { when: 'authenticator code:', send: () => account.ledger.next() },
  ], cwd);
}
