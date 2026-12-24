import { readFileSync, rmSync, writeFileSync } from 'node:fs';
import { join, relative, resolve } from 'node:path';

import type { Browser } from '@playwright/test';
import { z } from 'zod';

import { signInAs, TotpLedger } from '../fixtures/accounts.ts';
import type { StorySeed } from '../fixtures/instance.ts';
import { approve, startDeviceLogin, type CliHome, type CliResult } from './cli.ts';
import { classify, guideCommands, localizeLine, shellWords } from './guide-parse.ts';
import { hikyoIn } from './helpers-dev-b.ts';
import { onTerminal, type Answer } from './helpers-terminal.ts';

/**
 * Follows a documentation page literally, so that fixing the page changes the outcome.
 *
 * Parsing and the allowlist are in `guide-parse.ts`. Only `hikyo ...` lines run, through argv, never a shell; `export PATH=`, `cd ./dir`,
 * `printf '%s' 'x' > ./file` and `rm ./file` are applied in-process in the working directory, and any other line is a harness failure.
 * The page is run as written, with only these environment-specific values filled in:
 * - any local origin it shows (127.0.0.1 or localhost, any port) becomes this instance's origin;
 * - `--as admin` becomes the account the story created, and `$PWD/.hikyo-runtime/hikyo.sock` this instance's CLI socket;
 * - `<placeholders>` copied from earlier output: `<org-id>`, `<project-id>`, `<NAME-env-id>` (the id printed by
 *   `env create --name NAME`), `<key-id-from-create>` and `<version-id-from-set>`; any other placeholder is a harness error.
 * What a person does at a prompt is typed for them: the trust question and the password on `login --local`, the password on
 * `enrol-totp`, and the account's next authenticator code on `confirm-totp` and `step-up`. `login --device` is approved in a
 * browser signed in as the account; a `login` with neither `--local` nor `--device` opens a browser itself and is refused.
 * The walk stops at the first command that exits non-zero and returns what it printed; it returns `undefined` when every command succeeded.
 */
export async function followGuide(
  guidePage: URL, home: CliHome, seed: StorySeed, work: string, account: { username: string; displayName: string; password: string }, browser: Browser,
): Promise<string | undefined> {
  const commands = guideCommands(readFileSync(guidePage, 'utf8'));
  const known = new Map<string, string>();
  let cwd = work;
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
  const inWork = (file: string): string => {
    const path = resolve(cwd, file);
    if (relative(work, path).startsWith('..')) throw new Error(`the guide's path ${file} leaves the working directory`);
    return path;
  };
  /** The CLI's own recovery after the session ended: a device code, approved by the account in a browser. */
  const approveDeviceLogin = async (loginArgs: readonly string[]): Promise<string | undefined> => {
    if (ledger === undefined) throw new Error('the guide signs in by device before it enrols a factor to answer the browser sign-in');
    const context = await browser.newContext();
    try {
      const page = await context.newPage();
      await signInAs(page, { ...account, principal: '', bearer: '', ledger });
      await approve(page, await startDeviceLogin(home, seed.origin, loginArgs));
      return undefined;
    } catch (error) {
      return error instanceof Error ? error.message : String(error);
    } finally {
      await context.close();
    }
  };

  for (const command of commands) {
    const filled = localizeLine(command, seed.origin, seed.cliSocket).replace(/<[a-z-]+>/g, (placeholder) => {
      const value = known.get(placeholder);
      if (value === undefined) throw new Error(`the guide's command uses ${placeholder}, which no earlier output provided: ${command}`);
      return value;
    });
    const step = classify(filled);
    if (step.kind === 'refused') throw new Error(`the guide runs a line the harness does not allow (only hikyo, export PATH, cd, printf > file, rm): ${step.line}`);
    if (step.kind === 'cd') cwd = inWork(step.dir);
    if (step.kind === 'write') writeFileSync(inWork(step.file), step.content, { mode: 0o600 });
    if (step.kind === 'remove') rmSync(inWork(step.file));
    if (step.kind !== 'hikyo') continue;

    const args = shellWords(filled).slice(1).map((word, at, all) => (all[at - 1] === '--as' && word === 'admin' ? account.username : word));
    if (args[0] === 'login' && args.includes('--device')) {
      const failed = await approveDeviceLogin(args);
      if (failed !== undefined) return `${command} failed: ${failed}`;
      continue;
    }
    if (args[0] === 'login' && !args.includes('--local')) throw new Error(`the guide's login opens a browser, which the harness does not drive: ${command}`);
    const answers = answersFor(args);
    const result: CliResult = answers.length === 0 ? await hikyoIn(home, args, { cwd }) : await onTerminal(home, args, answers, cwd);
    if (result.code !== 0) return `${command} exited ${String(result.code)}: ${result.stdout}${result.stderr}`;
    ledger ??= args.join(' ') === 'account factor enrol-totp --output-file ./hikyo-otpauth-uri'
      ? new TotpLedger(readFileSync(join(cwd, 'hikyo-otpauth-uri'), 'utf8').trim(), new Date())
      : undefined;
    remember(known, args, result);
  }
  return undefined;
}

const zCreated = z.object({ id: z.string() });

/** Record what a later command of the guide copies from this command's output. */
function remember(known: Map<string, string>, args: readonly string[], result: CliResult): void {
  const { stdout } = result;
  const printed = `${result.stdout}\n${result.stderr}`;
  const verb = args.slice(0, 2).join(' ');
  const name = args[args.indexOf('--name') + 1];
  const created = (): string => zCreated.parse(JSON.parse(stdout)).id;
  if (verb === 'org create') known.set('<org-id>', created());
  if (verb === 'project create') known.set('<project-id>', created());
  if (verb === 'env create' && name !== undefined) known.set(`<${name}-env-id>`, created());
  const found = (placeholder: string, match: string | undefined): void => {
    if (match === undefined) throw new Error(`the output of \`hikyo ${args.join(' ')}\` has no value for ${placeholder}:\n${printed}`);
    known.set(placeholder, match);
  };
  if (verb === 'key create') found('<key-id-from-create>', /\b(?:key|kid)_[0-9a-z-]+/.exec(printed)?.[0]);
  if (verb === 'values set') found('<version-id-from-set>', /--versions (\S+)/.exec(printed)?.[1]);
}
