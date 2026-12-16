import { randomBytes } from 'node:crypto';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { expect } from '@playwright/test';
import { criterion, test } from '@dunky13/assero-playwright';

import { readStorySeed } from '../fixtures/instance.ts';
import {
  FIRST_BOOT_MS, homelab, lanePort, laneReady, repoRoot, requireLane, requireReleaseImage, run, startPostgres, waitForLog, type Postgres,
} from './containers.ts';

const readme = () => readFileSync(join(repoRoot, 'README.md'), 'utf8');
const selfHosting = () => readFileSync(join(repoRoot, 'docs/site/src/content/docs/docs/self-hosting.mdx'), 'utf8');

let postgres17: Postgres | undefined;
/** A private HOME and working directory, so production commands touch nothing of the host's. */
let work = '';

/** `hikyo <args>` in production mode (no `--dev`) with only the given environment. */
function production(args: readonly string[], env: Record<string, string>) {
  const path = process.env['PATH'];
  return run(readStorySeed().binary, args, {
    cwd: work,
    env: { ...(path === undefined ? {} : { PATH: path }), HOME: work, HIKYO_EXTERNAL_ORIGIN: 'https://hikyo.example.com', HIKYO_TRUSTED_PROXY_CIDRS: '127.0.0.1/32', ...env },
  });
}

test.beforeAll(async () => {
  work = mkdtempSync(join(tmpdir(), 'hikyo-story-ops01-'));
  writeFileSync(join(work, 'root-key'), `${randomBytes(32).toString('hex')}\n`, { mode: 0o600 });
  if (laneReady()) postgres17 = await startPostgres(17, lanePort(2));
});

test.afterAll(async () => {
  await postgres17?.remove();
  if (work !== '') rmSync(work, { recursive: true, force: true });
});

criterion('US-OPS-01/AC1', async ({ story }) => {
  requireLane(story);
  if (postgres17 === undefined) throw new Error('PostgreSQL 17 was not set up');
  // The server reads its root key before the datastore, so it gets a valid one: the refusal must come from the version.
  const server = ['server', '--listen', `127.0.0.1:${String(lanePort(3))}`, '--operational-listen', `127.0.0.1:${String(lanePort(4))}`, '--root-key-file', join(work, 'root-key')];
  for (const args of [['migrate'], server]) {
    const refused = await production(args, { HIKYO_DB: postgres17.dsn });
    expect(refused.code, `hikyo ${args[0] ?? ''} on PostgreSQL 17`).not.toBe(0);
    expect(refused.stdout + refused.stderr, `hikyo ${args[0] ?? ''} names the PostgreSQL 18 minimum`).toMatch(/requires PostgreSQL 18 or later/);
  }
  const tables = await postgres17.psql("select count(*) from pg_tables where schemaname not in ('pg_catalog', 'information_schema')");
  expect(tables.stdout.trim(), 'no migration ran: the database has no tables').toBe('0');
});

criterion('US-OPS-01/AC2', async ({ story }) => {
  const image = requireReleaseImage(story);
  test.setTimeout(FIRST_BOOT_MS + 30_000);
  const lab = homelab({ image, origin: 'https://192.0.2.10' });
  try {
    const up = await lab.compose(['up', '--detach']);
    expect(up.code, up.stderr).toBe(0);
    await waitForLog(lab, /HIKYO_EXTERNAL_ORIGIN must use a hostname for WebAuthn, not an IP address/);
  } finally {
    await lab.down();
  }
});

criterion('US-OPS-01/AC4', async ({ story }) => {
  const missing = join(work, 'absent-root-key');
  const keyless = await production(
    ['server', '--listen', `127.0.0.1:${String(lanePort(3))}`, '--operational-listen', `127.0.0.1:${String(lanePort(4))}`, '--root-key-file', missing],
    { HIKYO_DB: `sqlite:${join(work, 'hikyo.db')}` },
  );
  expect(keyless.code, 'a server without its root key exits').not.toBe(0);
  expect(keyless.stdout + keyless.stderr, 'the refusal names the root key').toContain('no root key configured');
  expect(keyless.stdout + keyless.stderr, 'the refusal names the file').toContain(`${missing} does not exist`);

  // The TLS pair is read after the release gate, which only a signed build passes.
  const image = requireReleaseImage(story);
  test.setTimeout(FIRST_BOOT_MS + 30_000);
  const lab = homelab({ image, serverEnvironment: { HIKYO_TLS_CERT_FILE: '/run/hikyo-tls/tls.crt', HIKYO_TLS_KEY_FILE: '/run/hikyo-tls/tls.key' } });
  try {
    const up = await lab.compose(['up', '--detach']);
    expect(up.code, up.stderr).toBe(0);
    const log = await waitForLog(lab, /HIKYO_TLS_CERT_FILE: cannot import/);
    expect(log, 'never a silent fallback: it does not serve').not.toContain('server ready');
  } finally {
    await lab.down();
  }
});

criterion('US-OPS-01/AC5', () => {
  // internal/store/upgrade/lock.go MinPostgresVersionNum.
  const floor = (text: string) => /PostgreSQL (?:must be version )?(\d+) or later/.exec(text)?.[1];
  expect(floor(readme()), 'README states the PostgreSQL floor').toBe('18');
  expect(floor(selfHosting()), 'self-hosting states the same floor').toBe('18');
});

criterion('US-OPS-01/AC6', () => {
  const production = /## Run in production\n([\s\S]*?)\n## /.exec(readme())?.[1] ?? '';
  for (const input of ['HIKYO_UPGRADE_BUNDLE', 'HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY', 'HIKYO_UPGRADE_STATE_DIR']) {
    expect(production, `README "Run in production" names ${input}`).toContain(input);
  }
});
