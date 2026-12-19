import { randomBytes } from 'node:crypto';
import { readdirSync, readFileSync, rmSync } from 'node:fs';
import { join } from 'node:path';

import { criterion, expect, test } from './story.ts';
import { zLoginResult, zTotpEnrolStartResult } from '@hikyo/zod';
import { z } from 'zod';

import { TotpLedger } from '../fixtures/accounts.ts';
import { publicRecipient, type CliResult } from './cli.ts';
import {
  docker, dockerEnv, FIRST_BOOT_MS, homelab, lanePort, repoRoot, requireLane, requireReleaseImage, UNATTENDED_COMPOSE, waitReady,
  type Homelab,
} from './containers.ts';
import { presentCode } from './tenant.ts';

const compose = readFileSync(UNATTENDED_COMPOSE, 'utf8');
/** Every `${NAME:?message}` the homelab file requires. */
const required = [...compose.matchAll(/\$\{(\w+):\?/g)].flatMap((match) => match[1] ?? []);
/** The runbook the file's own header points to. */
function runbookPath(): string {
  const path = /See (docs\/\S+\.md)/.exec(compose)?.[1];
  if (path === undefined) throw new Error('server-unattended.yaml no longer names its runbook (`See docs/...md`)');
  return path;
}
const runbook = () => readFileSync(join(repoRoot, runbookPath()), 'utf8');
const SITE_DOCS = join(repoRoot, 'docs/site/src/content/docs/docs');
const containerDocs = () => readFileSync(join(SITE_DOCS, 'container-upgrades.mdx'), 'utf8');

const BROWSER = lanePort(0);
/** A plaintext loopback origin, which production accepts, so a browser can sign in without a TLS proxy. */
const ORIGIN = `http://localhost:${String(BROWSER)}`;
const zStartedAt = z.string().min(1);
/** Where the server's data directory is mounted, so a file written there is readable on the host. */
const DATA = '/var/lib/hikyo';
/** The first administrator of the homelab instance, with password and authenticator, for AC3's sign-in. */
type Signer = { username: string; password: string; ledger: TotpLedger };
/** The homelab instance, kept for teardown from the moment it is created. */
let lab: Homelab | undefined;
/** What `admin create` in the container printed when setup made the first administrator (AC4); it mints only the first one. */
let adminCreated: CliResult | undefined;
/*
 * Each prerequisite is built once per worker by the first criterion that needs it, so a failing one fails only its
 * criteria: the instance and its first administrator (AC3, AC4, AC10), then the backup (AC4, AC10).
 */
let instance: Promise<{ lab: Homelab; signer: Signer }> | undefined;
/** `backup keygen` and `backup export` in the container (AC4); the archive is what AC10 restores. */
let backup: Promise<{ minted: CliResult; exported: CliResult; archive: string }> | undefined;
/** The instance boots, then the first administrator enrols. */
const INSTANCE_MS = FIRST_BOOT_MS + 90_000;

const hikyoIn = (current: Homelab, args: readonly string[]) => current.compose(['exec', '-T', 'server', '/usr/local/bin/hikyo', ...args]);

async function post<T>(path: string, schema: z.ZodType<T>, body: Record<string, unknown>, bearer?: string): Promise<T> {
  const response = await fetch(`${ORIGIN}${path}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', ...(bearer === undefined ? {} : { Authorization: `Bearer ${bearer}` }) },
    body: JSON.stringify(body),
  });
  if (!response.ok) throw new Error(`POST ${path} answered ${String(response.status)}: ${(await response.text()).slice(0, 300)}`);
  return schema.parse(response.status === 204 ? {} : await response.json());
}

/** The documented first-admin path in the container, then the credential and an authenticator through the API. */
async function enrolAdmin(current: Homelab, username: string): Promise<Signer> {
  // The documented Compose path (the runbook's "Local operator commands"): no terminal, so the authority goes to a file.
  const created = await hikyoIn(current, ['admin', 'create', '--username', username, '--output-file', `${DATA}/${username}-authority`]);
  adminCreated = created;
  if (created.code !== 0) throw new Error(`setup: admin create in the container failed: ${created.stderr.slice(-500)}`);
  const file = join(current.dir, 'data', `${username}-authority`);
  const authority = readFileSync(file, 'utf8').trim();
  rmSync(file);
  const password = randomBytes(24).toString('base64url');
  await post('/api/v1/auth/credential/establish', z.object({}), { authority, password });
  const login = await post('/api/v1/auth/local/login', zLoginResult, { username, password, artifact: 'cli' });
  const bearer = login.session_token ?? '';
  if (bearer === '') throw new Error('setup: the CLI login returned no session token');
  const started = await post('/api/v1/auth/totp/enrol/start', zTotpEnrolStartResult, { password }, bearer);
  const ledger = new TotpLedger(started.otpauth_uri, new Date());
  await post('/api/v1/auth/totp/enrol/confirm', zLoginResult, { code: await ledger.next() }, bearer);
  return { username, password, ledger };
}

function homelabInstance(image: string): Promise<{ lab: Homelab; signer: Signer }> {
  instance ??= (async () => {
    const current = homelab({ image, origin: ORIGIN, browserPort: BROWSER });
    lab = current;
    const up = await current.compose(['up', '--detach']);
    if (up.code !== 0) throw new Error(`setup: docker compose up failed: ${up.stderr}`);
    await waitReady(BROWSER + 1, current);
    return { lab: current, signer: await enrolAdmin(current, 'eval04-signer') };
  })();
  return instance;
}

function homelabBackup(image: string): Promise<{ minted: CliResult; exported: CliResult; archive: string }> {
  backup ??= (async () => {
    const { lab: current } = await homelabInstance(image);
    // The documented Compose path (the runbook's "Local operator commands"): no terminal, so disclosed values go to files.
    const minted = await hikyoIn(current, ['backup', 'keygen', '--output-file', `${DATA}/backup-identity`]);
    if (minted.code !== 0) throw new Error(`setup: backup keygen in the container failed: ${minted.stderr.slice(-500)}`);
    const exported = await hikyoIn(current, ['backup', 'export', '--out', `${DATA}/backups`, '--recipient', publicRecipient(minted.stderr)]);
    const archive = /wrote (\/var\/lib\/hikyo\/backups\/\S+\.age) /.exec(exported.stderr)?.[1];
    if (exported.code !== 0 || archive === undefined) throw new Error(`setup: backup export in the container failed: ${exported.stderr.slice(-500)}`);
    return { minted, exported, archive };
  })();
  return backup;
}

test.afterAll(async () => {
  await lab?.down();
});

criterion('US-EVAL-04/AC2', async ({ story }) => {
  requireLane(story);
  for (const name of required) {
    const rest = Object.fromEntries(required.filter((other) => other !== name).map((other) => [other, 'placeholder']));
    const result = await docker(['compose', '--file', UNATTENDED_COMPOSE, 'config', '--quiet'], dockerEnv(rest));
    expect(result.code, `docker compose config without ${name}`).not.toBe(0);
    expect(result.stderr, `the refusal names ${name}`).toContain(name);
  }
});

criterion('US-EVAL-04/AC3', async ({ page, story }) => {
  const image = requireReleaseImage(story);
  test.setTimeout(INSTANCE_MS + 90_000);
  const { lab: current, signer: account } = await homelabInstance(image);
  const startedAt = async () => zStartedAt.parse((await docker(['inspect', '--format', '{{.State.StartedAt}}', current.container])).stdout.trim());
  const before = await startedAt();
  // A reboot: the process and its memory are gone, the disks stay, and nobody types anything.
  expect((await current.compose(['stop'])).code).toBe(0);
  expect((await current.compose(['start'])).code).toBe(0);
  expect(await startedAt(), 'the container restarted').not.toBe(before);
  await waitReady(BROWSER + 1, current, 60_000);
  await page.goto(`${ORIGIN}/login`);
  await page.getByRole('button', { name: /^Password\b/ }).click();
  await page.getByLabel('Username').fill(account.username);
  await page.getByLabel('Password').fill(account.password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await presentCode(page, account.ledger);
  await expect(page, 'signed in after the restart').not.toHaveURL(/\/login(?:\?|$)/);
});

criterion('US-EVAL-04/AC8', () => {
  // A `docker exec … hikyo` only works for a container started with `--name hikyo`; Compose names it `<project>-server-1`.
  const documents: Array<[string, string]> = [[runbookPath(), runbook()], ['container-upgrades.mdx', containerDocs()]];
  for (const [file, text] of documents) {
    const lines = text.split('\n');
    lines.forEach((line, index) => {
      if (!/docker exec\b.*\bhikyo\s+\/usr\/local\/bin\/hikyo/.test(line)) return;
      expect(`${lines[index - 1] ?? ''}\n${line}`, `${file}:${String(index + 1)} execs into a container named hikyo without saying it was started with --name hikyo`).toContain('--name hikyo');
    });
    expect(text, `${file} shows the Compose service command`).toMatch(/exec server \/usr\/local\/bin\/hikyo/);
  }
});

criterion('US-EVAL-04/AC4', async ({ story }) => {
  const image = requireReleaseImage(story);
  test.setTimeout(INSTANCE_MS + 60_000);
  // Both run in setup through the documented path, which throws with the command's output on a non-zero exit: `admin create`
  // made AC3's administrator (a second one is refused), then `backup keygen` and `backup export` write the archive AC10 restores.
  await homelabInstance(image);
  expect(`${adminCreated?.stdout ?? ''}${adminCreated?.stderr ?? ''}`).toMatch(/created administrator "eval04-signer"/);
  const { exported } = await homelabBackup(image);
  expect(exported.stderr).toMatch(/wrote \/var\/lib\/hikyo\/backups\/\S+\.age /);
});

criterion('US-EVAL-04/AC1', () => {
  // #1812: one site page with every input the homelab file requires.
  const pages = readdirSync(SITE_DOCS).filter((name) => name.endsWith('.mdx'));
  const complete = pages.filter((name) => {
    const text = readFileSync(join(SITE_DOCS, name), 'utf8');
    return required.every((input) => text.includes(input));
  });
  expect(complete, `known gap #1812: no page under docs/site names every input server-unattended.yaml requires (${required.join(', ')})`).not.toEqual([]);
});

criterion('US-EVAL-04/AC5', async ({ story }) => {
  // Setup: a start without the root key fails naming the file. The daemon resolves the image before it checks the
  // bind mount, so the probe needs an image already present locally, and pulls none.
  const image = requireReleaseImage(story);
  story.assume((await docker(['image', 'inspect', image])).code === 0, `the root-key refusal needs ${image} present locally (docker pull it)`);
  const keyless = homelab({ image });
  const missing = join(keyless.dir, 'no-root-key');
  let refused;
  try {
    refused = await keyless.compose(['up', '--detach', '--pull', 'never'], { ...keyless.inputs, HIKYO_SERVER_ROOT_KEY_FILE: missing });
  } finally {
    await keyless.down();
  }
  if (refused.code === 0 || !refused.stderr.includes(missing)) {
    throw new Error(`setup: starting without the root key did not fail naming the file (exit ${String(refused.code)}): ${refused.stderr}`);
  }
  expect(runbook(), 'known gap #1812: the setup does not state what is lost without the root key')
    .toMatch(/without (?:the|this|its) root key|(?:lose|lost|losing) (?:the|this) root key|root key is lost/i);
});

criterion('US-EVAL-04/AC7', () => {
  // Setup: the runbook states first-boot egress; the open part is memory.
  if (!/network access to the release/i.test(runbook())) throw new Error(`setup: ${runbookPath()} no longer states first-boot egress`);
  expect(runbook(), 'known gap #1789: the runbook states no first-boot memory requirement')
    .toMatch(/\b\d+\s?(?:MiB|GiB|MB|GB)\b[^.]*\bmemory\b|\bmemory\b[^.]*\b\d+\s?(?:MiB|GiB|MB|GB)\b/i);
});

criterion('US-EVAL-04/AC10', async ({ story }) => {
  const image = requireReleaseImage(story);
  test.setTimeout(INSTANCE_MS + 60_000);
  const { lab: current } = await homelabInstance(image);
  const { archive } = await homelabBackup(image);
  // `restore run` through the documented Compose path, into an empty target beside the live datastore: restore never
  // merges into the instance's own database.
  const restored = await current.compose(['exec', '-T', '-e', `HIKYO_DB=sqlite:${DATA}/restored.db`, 'server', '/usr/local/bin/hikyo',
    'restore', 'run', '--from', archive, '--identity-file', `${DATA}/backup-identity`]);
  expect(restored.code, `known gap #1633: restore run in the unattended container failed: ${restored.stderr.trim().slice(-500)}`).toBe(0);
});
