import { randomBytes } from 'node:crypto';
import type { Browser, Cookie } from '@playwright/test';
import { z } from 'zod';

import type { EnrolledAccount } from '../fixtures/accounts.ts';
import { fixtureApiCall, zFixtureStaged } from '../fixtures/api.ts';
import type { StorySeed } from '../fixtures/instance.ts';
import { approve, hikyo, startDeviceLogin, type CliHome, type CliResult } from './cli.ts';
import type { SetupOnce } from './story.ts';
import { signInOnce, storyAccount, type Project } from './tenant.ts';

const zId = z.object({ id: z.string() });
const zAny = z.looseObject({});

/** An org admin who is signed in on the web and on the CLI, as the developer stories need. */
export type Developer = { account: EnrolledAccount; session: Cookie[] };

/** Enrol an org-admin persona, sign it in on the web, and approve its CLI device login. */
export async function signedInDeveloper(setupOnce: SetupOnce, browser: Browser, seed: StorySeed, home: CliHome, label: string): Promise<Developer> {
  const account = await storyAccount(setupOnce, browser, label, 'org-admin', true);
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    // Sign in first: the account's next TOTP step can be up to 30 s away, longer than a device code waits.
    await signInOnce(page, account);
    await approve(page, await startDeviceLogin(home, seed.origin));
    return { account, session: await context.cookies() };
  } finally {
    await context.close();
  }
}

export const apiAs = (account: EnrolledAccount) =>
  <T>(method: string, path: string, schema: z.ZodType<T>, body?: Record<string, unknown>) =>
    fixtureApiCall(account.bearer, method, path, schema, body);

/**
 * Give a machine `read`, which takes a fresh reauthentication (#1630). The
 * reauthentication replaces the account's session, so pass an account the story
 * does not call with again.
 */
export async function grantMachineRead(account: EnrolledAccount, path: string, env: string, principal: string): Promise<void> {
  const window = await apiAs(account)('POST', '/api/v1/auth/reauth/totp', z.object({ session_token: z.string() }),
    { environment_id: env, code: await account.ledger.next() });
  await fixtureApiCall(window.session_token, 'POST', `${path}/environments/${env}/grants`, z.looseObject({}), { principal, capability: 'read' });
}

/** A project with a `staging` environment (plus any `more` environments) and no keys, built through the API. */
export async function blankProject(account: EnrolledAccount, org: string, more: readonly string[] = []): Promise<Project> {
  const call = apiAs(account);
  const { id: project } = await call('POST', `/api/v1/orgs/${org}/projects`, zId, { name: `story-${randomBytes(3).toString('hex')}` });
  const path = `/api/v1/orgs/${org}/projects/${project}`;
  const { id: env } = await call('POST', `${path}/environments`, zId, { name: 'staging' });
  for (const name of more) await call('POST', `${path}/environments`, zId, { name });
  return { org, project, env, path };
}

/** Declare a key (in `folder`, '' for the root) and, when `value` is given, publish it in `target.env`. Returns the key id. */
export async function declareKey(
  account: EnrolledAccount, target: Project, name: string, rule: Record<string, unknown>, value?: string, folder = 'app', classification: 'config' | 'secret' = 'config',
): Promise<string> {
  const call = apiAs(account);
  const { id } = await call('POST', `${target.path}/keys`, zId, { name, classification, folder_path: folder, declaration: { rule } });
  if (value !== undefined) {
    const staged = await call('PUT', `${target.path}/environments/${target.env}/values/${name}`, zFixtureStaged, { value });
    await call('POST', `${target.path}/environments/${target.env}/publish`, zAny, { version_ids: [staged.version_id] });
  }
  return id;
}

/** `declareKey` for a secret with a published value, as a CI or developer story needs one. */
export const publishSecret = (account: EnrolledAccount, target: Project, name: string, value: string) =>
  declareKey(account, target, name, { type: 'string' }, value, 'app', 'secret');

/** Name the target the way a developer's shell would: flags, not a context. */
export const scopeFor = (target: Project, env: string = target.env): string[] =>
  ['--instance', 'stories', '--org', target.org, '--project', target.project, '--env', env];

/** Both streams of a CLI run, for assertions about what the user is told. */
export const said = (result: CliResult): string => `${result.stdout}\n${result.stderr}`;

/** Run the CLI and require success, so a broken setup never counts as the expected failure. */
export async function hikyoOk(home: CliHome, args: readonly string[]): Promise<CliResult> {
  const result = await hikyo(home, args);
  if (result.code !== 0) throw new Error(`hikyo ${args.join(' ')} exited ${String(result.code)}: ${said(result)}`);
  return result;
}
