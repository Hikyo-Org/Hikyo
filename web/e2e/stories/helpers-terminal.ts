import { type ChildProcessWithoutNullStreams, spawn } from 'node:child_process';

import type { EnrolledAccount } from '../fixtures/accounts.ts';
import { readStorySeed } from '../fixtures/instance.ts';
import type { CliHome, CliResult } from './cli.ts';
import { ptyArguments, ptyScript } from './pty-command.ts';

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
 * `cat |` makes the input a pipe, which BSD `script` accepts (it refuses a socket, and a macOS FIFO is one). Output
 * (stderr included) arrives on one stream, and the exit status comes from a sentinel line after the child exits.
 * The command line is constant: the words reach the shell only through the environment ({@link ptyArguments}).
 */
/** Index of the pending answer whose prompt appears earliest in `rest`, or -1 when none has appeared. */
export function nextPrompt(rest: string, pending: readonly Pick<Answer, 'when'>[]): number {
  let best = -1;
  let bestPos = Infinity;
  pending.forEach((answer, i) => {
    const pos = rest.indexOf(answer.when);
    if (pos >= 0 && pos < bestPos) { best = i; bestPos = pos; }
  });
  return best;
}

export function onTerminal(home: CliHome, args: readonly string[], answers: readonly Answer[], cwd?: string, extraEnv: Record<string, string> = {}): Promise<CliResult> {
  const words = [readStorySeed().binary, ...args];
  // `cat` holds the pipeline open until its input ends, so the sentinel tells us when to close it.
  const child = spawn('sh', ['-c', `cat | { ${ptyScript(process.platform)}; echo "__EXIT__$?"; }`], {
    cwd,
    env: cliEnvironment(home, { ...extraEnv, ...ptyArguments(words) }),
    stdio: ['pipe', 'pipe', 'pipe'],
    detached: true, // its own process group, so a failure can end the whole `cat | script` pipeline
  });
  return drive(child, answers, 90_000, `hikyo ${args.join(' ')}`);
}

/**
 * Answer `child`'s prompts and settle when it closes. The promise settles only on `close`, so a timeout or a rejected
 * answer first ends the whole process group (spawn it `detached`) and the caller never races leftover processes.
 */
export function drive(child: ChildProcessWithoutNullStreams, answers: readonly Answer[], timeoutMs: number, label: string): Promise<CliResult> {
  return new Promise((resolve, reject) => {
    let stdout = '';
    let consumed = 0;
    const pending = [...answers];
    let failure: Error | undefined;
    const fail = (error: Error): void => {
      if (failure !== undefined) return;
      failure = error;
      clearTimeout(timer);
      child.stdin.end();
      try {
        if (child.pid !== undefined) process.kill(-child.pid, 'SIGTERM');
      } catch {
        child.kill();
      }
    };
    const timer = setTimeout(() => { fail(new Error(`${label} did not finish in ${String(timeoutMs / 1000)}s; output so far:\n${stdout}`)); }, timeoutMs);
    const type = (answer: Answer): void => {
      void Promise.resolve(typeof answer.send === 'string' ? answer.send : answer.send()).then(
        (text) => { if (child.stdin.writable) child.stdin.write(`${text}\n`); },
        (error: unknown) => { fail(error instanceof Error ? error : new Error(String(error))); },
      );
    };
    child.stdout.on('data', (chunk: Buffer) => {
      stdout += chunk.toString();
      if (stdout.includes('__EXIT__')) child.stdin.end();
      // Prompts that arrive in one chunk are answered in the order they appear, each from the end of the previous.
      const next = (): number => nextPrompt(stdout.slice(consumed), pending);
      for (let at = next(); at >= 0; at = next()) {
        const answer = pending.splice(at, 1)[0];
        if (answer === undefined) break;
        consumed += stdout.slice(consumed).indexOf(answer.when) + answer.when.length;
        type(answer);
      }
    });
    child.stderr.on('data', (chunk: Buffer) => { stdout += chunk.toString(); });
    child.once('error', (error) => { clearTimeout(timer); reject(error); });
    child.once('close', () => {
      clearTimeout(timer);
      if (failure !== undefined) {
        reject(failure);
        return;
      }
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
