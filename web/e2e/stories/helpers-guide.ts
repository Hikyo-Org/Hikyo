import { spawnSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { z } from 'zod';

import { TotpLedger } from '../fixtures/accounts.ts';
import type { StorySeed } from '../fixtures/instance.ts';
import type { CliHome, CliResult } from './cli.ts';
import { hikyoIn } from './helpers-dev-b.ts';
import { onTerminal, type Answer } from './helpers-terminal.ts';

/**
 * Follows a documentation page literally, so that fixing the page changes the outcome.
 *
 * Parsing contract: every line of a ```bash fence is one command, in page order; a trailing `\` joins the next line;
 * blank lines are skipped. The page is run as written, with only these environment-specific values filled in:
 * - the page's origin `http://127.0.0.1:8080` becomes this instance's origin;
 * - `--as admin` becomes the account the story created, and `$PWD/.hikyo-runtime/hikyo.sock` this instance's CLI socket;
 * - `<placeholders>` copied from earlier output: `<org-id>`, `<project-id>`, `<NAME-env-id>` (the id printed by
 *   `env create --name NAME`), `<key-id-from-create>` and `<version-id-from-set>`; any other placeholder is a harness error;
 * - lines that do not start with `hikyo` (`printf`, `rm`) run in a shell in the working directory.
 * What a person does at a prompt is typed for them: the trust question and the password on `login`, the password on
 * `enrol-totp`, and the account's next authenticator code on `confirm-totp` and `step-up`.
 * The walk stops at the first command that exits non-zero and returns what it printed; it returns `undefined` when every command succeeded.
 */
export async function followGuide(
  guidePage: URL, home: CliHome, seed: StorySeed, work: string, account: { username: string; password: string },
): Promise<string | undefined> {
  const commands = guideCommands(readFileSync(guidePage, 'utf8'));
  const known = new Map<string, string>();
  let ledger: TotpLedger | undefined;
  const code = async (): Promise<string> => {
    if (ledger === undefined) throw new Error('the guide asks for an authenticator code before it enrols one');
    return ledger.next();
  };
  const answersFor = (args: readonly string[]): Answer[] => {
    const verb = args.slice(0, 3).join(' ');
    if (args[0] === 'login') return [{ when: 'Record it [y/N]', send: 'y' }, { when: 'assword', send: account.password }];
    if (verb === 'account factor enrol-totp') return [{ when: 'assword', send: account.password }];
    if (verb === 'account factor confirm-totp' || verb === 'account factor step-up') return [{ when: 'ode', send: code }];
    return [];
  };

  for (const command of commands) {
    const filled = command
      .replaceAll('http://127.0.0.1:8080', seed.origin)
      .replaceAll('$PWD/.hikyo-runtime/hikyo.sock', seed.cliSocket)
      .replace(/<[a-z-]+>/g, (placeholder) => {
        const value = known.get(placeholder);
        if (value === undefined) throw new Error(`the guide's command uses ${placeholder}, which no earlier output provided: ${command}`);
        return value;
      });
    if (!filled.startsWith('hikyo ')) {
      const shell = spawnSync('sh', ['-c', filled], { cwd: work, encoding: 'utf8' });
      if (shell.status !== 0) return `${command} exited ${String(shell.status)}: ${shell.stderr}`;
      continue;
    }
    const args = shellWords(filled).slice(1).map((word, at, all) => (all[at - 1] === '--as' && word === 'admin' ? account.username : word));
    const answers = answersFor(args);
    const result: CliResult = answers.length === 0 ? await hikyoIn(home, args, { cwd: work }) : await onTerminal(home, args, answers, work);
    if (result.code !== 0) return `${command} exited ${String(result.code)}: ${result.stdout}${result.stderr}`;
    ledger ??= args.join(' ') === 'account factor enrol-totp --output-file ./hikyo-otpauth-uri'
      ? new TotpLedger(readFileSync(join(work, 'hikyo-otpauth-uri'), 'utf8').trim(), new Date())
      : undefined;
    remember(known, args, result.stdout);
  }
  return undefined;
}

function guideCommands(source: string): string[] {
  return [...source.matchAll(/```bash\n([\s\S]*?)```/g)]
    .flatMap((block) => (block[1] ?? '').replace(/\\\n\s*/g, ' ').split('\n'))
    .map((line) => line.trim())
    .filter((line) => line !== '');
}

/** Split a command line into words, honouring single and double quotes (no expansion, no redirection). */
function shellWords(line: string): string[] {
  const words: string[] = [];
  for (const match of line.matchAll(/(?:'([^']*)'|"([^"]*)"|(\S+))+/g)) {
    words.push([...match[0].matchAll(/'([^']*)'|"([^"]*)"|(\S+)/g)].map((part) => part[1] ?? part[2] ?? part[3] ?? '').join(''));
  }
  return words;
}

const zCreated = z.object({ id: z.string() });

/** Record what a later command of the guide copies from this command's output. */
function remember(known: Map<string, string>, args: readonly string[], stdout: string): void {
  const verb = args.slice(0, 2).join(' ');
  const name = args[args.indexOf('--name') + 1];
  const created = (): string => zCreated.parse(JSON.parse(stdout)).id;
  if (verb === 'org create') known.set('<org-id>', created());
  if (verb === 'project create') known.set('<project-id>', created());
  if (verb === 'env create' && name !== undefined) known.set(`<${name}-env-id>`, created());
  if (verb === 'key create') known.set('<key-id-from-create>', /\b(?:key|kid)_[0-9a-z-]+/.exec(stdout)?.[0] ?? '');
  if (verb === 'values set') known.set('<version-id-from-set>', /--versions (\S+)/.exec(stdout)?.[1] ?? '');
}
