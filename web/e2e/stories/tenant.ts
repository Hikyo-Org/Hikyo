import { randomBytes } from 'node:crypto';
import { existsSync, mkdtempSync, readFileSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import type { Browser, Page } from '@playwright/test';
import { z } from 'zod';

import { fixtureApiCall, zFixtureStaged } from '../fixtures/api.ts';
import { enrolledAccount, signInAs, TotpLedger, type EnrolledAccount } from '../fixtures/accounts.ts';
import { BASE_URL, readStorySeed, STORIES_PERSONAS, STORIES_STORAGE_STATE } from '../fixtures/instance.ts';
import type { SetupOnce } from './story.ts';

const zId = z.object({ id: z.string() });
const zAny = z.looseObject({});

export type Project = { org: string; project: string; env: string; path: string };

/** Schemas for what a story's setup hands to its criteria. */
export const zProject = z.object({ org: z.string(), project: z.string(), env: z.string(), path: z.string() });
export const zCliResult = z.object({ code: z.number(), stdout: z.string(), stderr: z.string() });

/** The HTTP status of a call, so a refused lookup (404, 401) reads as "gone" while any other failure surfaces. */
async function status(token: string, method: string, path: string, body?: unknown): Promise<number> {
  const response = await fetch(`${BASE_URL}${path}`, {
    method,
    headers: { 'Content-Type': 'application/json', ...(token === '' ? {} : { Authorization: `Bearer ${token}` }) },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
  });
  await response.arrayBuffer();
  return response.status;
}

async function gone(code: number, ok: number, what: string): Promise<boolean> {
  if (code === ok) return false;
  if (code === 404 || code === 401) return true;
  throw new Error(`looking up ${what} answered ${String(code)}`);
}

/** A project with one published config value, built through the API as `admin` (a stepped-up org admin). */
export async function publishedProject(admin: EnrolledAccount, org: string, key = 'LOG_LEVEL', value = 'info'): Promise<Project> {
  const call = <T>(method: string, path: string, schema: z.ZodType<T>, body?: Record<string, unknown>) =>
    fixtureApiCall(admin.bearer, method, path, schema, body);
  const tag = randomBytes(3).toString('hex');
  const { id: project } = await call('POST', `/api/v1/orgs/${org}/projects`, zId, { name: `story-${tag}` });
  const path = `/api/v1/orgs/${org}/projects/${project}`;
  const { id: env } = await call('POST', `${path}/environments`, zId, { name: 'staging' });
  await call('POST', `${path}/keys`, zId, { name: key, classification: 'config', folder_path: 'app', declaration: { rule: { type: 'string' } } });
  const staged = await call('PUT', `${path}/environments/${env}/values/${key}`, zFixtureStaged, { value });
  await call('POST', `${path}/environments/${env}/publish`, zAny, { version_ids: [staged.version_id] });
  return { org, project, env, path };
}

/** Directories `secretFile` created in this worker, removed by `removeSecretFiles`. */
const secretDirs: string[] = [];

/** Write a secret to a 0600 file: credentials never travel in argv. Call `removeSecretFiles` from `afterAll`. */
export function secretFile(content: string): string {
  const dir = mkdtempSync(join(tmpdir(), 'hikyo-story-secret-'));
  secretDirs.push(dir);
  const file = join(dir, 'token');
  writeFileSync(file, content, { mode: 0o600 });
  return file;
}

/** Remove every directory `secretFile` created. */
export function removeSecretFiles(): void {
  for (const dir of secretDirs.splice(0)) rmSync(dir, { recursive: true, force: true });
}

const zPersonas = z.record(z.string(), z.object({
  username: z.string(), displayName: z.string(), password: z.string(), principal: z.string(), otpauth: z.string(), last: z.number(), bearer: z.string(),
}));

function readPersonas(): z.infer<typeof zPersonas> {
  return zPersonas.parse(JSON.parse(readFileSync(STORIES_PERSONAS, 'utf8')));
}

/** Atomic and 0600: credentials stay out of the setup cache and the run's output. */
function savePersona(key: string, account: EnrolledAccount): void {
  const personas = readPersonas();
  personas[key] = {
    username: account.username, displayName: account.displayName, password: account.password, principal: account.principal,
    otpauth: account.ledger.otpauth, last: account.ledger.position, bearer: account.bearer,
  };
  const tmp = `${STORIES_PERSONAS}.${String(process.pid)}.tmp`;
  writeFileSync(tmp, JSON.stringify(personas), { mode: 0o600 });
  renameSync(tmp, STORIES_PERSONAS);
}

/**
 * enrolledAccount for a story: enrolled once per run and resumed by a restarted worker, with its
 * TOTP ledger position persisted on every spent code. The label is the key, so it is unique across
 * stories. The cache holds the principal id only; the credentials live in the
 * private per-run personas file.
 */
export async function storyAccount(
  setupOnce: SetupOnce, browser: Browser, label: string, grant: 'org' | 'org-admin' | 'instance', stepUp = grant === 'instance',
): Promise<EnrolledAccount> {
  const seed = readStorySeed();
  const key = label;
  const track = (account: EnrolledAccount): EnrolledAccount => {
    account.ledger.onSpend = () => savePersona(key, account);
    return account;
  };
  const resolved = new Map<string, EnrolledAccount>();
  await setupOnce(
    `account:${key}`,
    async () => {
      const made = await enrolledAccount(browser, label, grant, stepUp, { org: seed.org, storageState: STORIES_STORAGE_STATE });
      resolved.set(key, made);
      savePersona(key, made);
      return made.principal;
    },
    async (cached) => {
      const saved = readPersonas()[key];
      if (saved === undefined || saved.principal !== cached) return false;
      // A stepped-up persona proves itself through its session; the others through a login that stops at the challenge.
      const code = saved.bearer === ''
        ? await status('', 'POST', '/api/v1/auth/local/login', { username: saved.username, password: saved.password, artifact: 'browser' })
        : await status(saved.bearer, 'GET', `/api/v1/orgs/${seed.org}/projects`);
      if (await gone(code, saved.bearer === '' ? 202 : 200, `persona ${key}`)) return false;
      resolved.set(key, {
        username: saved.username, displayName: saved.displayName, password: saved.password, principal: saved.principal,
        ledger: TotpLedger.resumed(saved.otpauth, saved.last), bearer: saved.bearer,
      });
      return true;
    },
  );
  const account = resolved.get(key);
  if (account === undefined) throw new Error(`persona ${key} was neither resumed nor created`);
  return track(account);
}

/** A private (0600) per-run file beside the personas file, for session state a restarted worker resumes from. */
export function privateStatePath(name: string): string {
  return join(dirname(STORIES_PERSONAS), `stories-${name}.json`);
}

const zSession = z.object({
  cookies: z.array(z.object({
    name: z.string(), value: z.string(), domain: z.string(), path: z.string(), expires: z.number(),
    httpOnly: z.boolean(), secure: z.boolean(), sameSite: z.enum(['Strict', 'Lax', 'None']),
  })),
});

/**
 * signInAs for story setup: the browser session is kept in a private file, so a restarted worker
 * resumes it instead of spending another TOTP code (each costs up to one 30 s step). A session the
 * server no longer accepts is replaced by a real sign-in.
 */
export async function signInOnce(page: Page, account: EnrolledAccount): Promise<void> {
  const file = privateStatePath(`session-${account.username}`);
  const context = page.context();
  if (existsSync(file)) {
    await context.clearCookies();
    await context.addCookies(zSession.parse(JSON.parse(readFileSync(file, 'utf8'))).cookies);
    const probe = await page.request.get(`${BASE_URL}/api/v1/auth/whoami`);
    if (probe.ok()) return;
    // Only a plain refusal means the session is gone; a rate limit or an error must not look like one.
    if (probe.status() !== 401) throw new Error(`resuming ${account.username}'s session answered ${String(probe.status())}`);
  }
  await signInAs(page, account);
  writeFileSync(file, JSON.stringify(await context.storageState()), { mode: 0o600 });
}

/**
 * Present the second factor on the login page. A code the ledger hands out a step late is valid only until the
 * current step ends, so a refused (401) or replayed (409) code is followed by a fresh one, as `establishChallengeSession` does.
 */
export async function presentCode(page: Page, ledger: TotpLedger): Promise<void> {
  let last = 0;
  for (let attempt = 0; attempt < 4; attempt++) {
    await page.getByLabel('Authenticator code').fill(await ledger.next());
    const [answer] = await Promise.all([
      page.waitForResponse((response) => response.request().method() === 'POST' && /\/api\/v1\/auth\/login\/challenge\/[^/]+\/totp$/.test(new URL(response.url()).pathname)),
      page.getByRole('button', { name: 'Present code' }).click(),
    ]);
    if (answer.ok()) return;
    last = answer.status();
    if (last !== 401 && last !== 409) throw new Error(`the login challenge answered ${String(last)}`);
  }
  throw new Error(`no authenticator code was accepted; the last answer was ${String(last)}`);
}

/** Every `Project` found anywhere inside a stored setup value. */
function projectsIn(value: unknown): Project[] {
  const own = zProject.safeParse(value);
  if (own.success) return [own.data];
  if (typeof value !== 'object' || value === null) return [];
  return Object.values(value).flatMap(projectsIn);
}

/** Whether each project in `value` is still readable by one of this run's personas (a 401, 403 or 404 means gone). */
async function projectsExist(value: unknown): Promise<boolean> {
  const bearers = Object.values(readPersonas()).map((persona) => persona.bearer).filter((bearer) => bearer !== '');
  for (const project of projectsIn(value)) {
    let found = false;
    for (const bearer of bearers) {
      const code = await status(bearer, 'GET', project.path);
      if (code === 200) { found = true; break; }
      if (code !== 401 && code !== 403 && code !== 404) throw new Error(`looking up project ${project.project} answered ${String(code)}`);
    }
    if (!found) return false;
  }
  return true;
}

/**
 * A story's setup, run once per run. Playwright restarts the worker after every failed test
 * (an open known gap passes) and re-runs `beforeAll`; repeating the setup repeats its
 * publishes, which the product rate-limits, and re-observes state earlier criteria have changed.
 * The first execution stores what `build` returns in a private 0600 file and records an id through
 * `setupOnce` (story.ts); a restarted worker reads the same values back once the API confirms
 * that every project they name still exists. Per-worker resources (the CLI home
 * and its login, temporary files) belong outside `build`.
 */
export async function setupValue<T>(setupOnce: SetupOnce, name: string, schema: z.ZodType<T>, build: () => Promise<T>): Promise<T> {
  const file = privateStatePath(`setup-${name}`);
  const zStored = z.object({ id: z.string(), value: schema });
  let result: { value: T } | undefined;
  await setupOnce(
    `setup:${name}`,
    async () => {
      const value = await build();
      const id = randomBytes(6).toString('hex');
      const tmp = `${file}.${String(process.pid)}.tmp`;
      writeFileSync(tmp, JSON.stringify({ id, value }), { mode: 0o600 });
      renameSync(tmp, file);
      result = { value };
      return id;
    },
    async (cached) => {
      if (!existsSync(file)) return false;
      const stored = zStored.parse(JSON.parse(readFileSync(file, 'utf8')));
      if (stored.id !== cached || !(await projectsExist(stored.value))) return false;
      result = { value: stored.value };
      return true;
    },
  );
  if (result === undefined) throw new Error(`setup ${name} was neither read back nor built`);
  return result.value;
}
