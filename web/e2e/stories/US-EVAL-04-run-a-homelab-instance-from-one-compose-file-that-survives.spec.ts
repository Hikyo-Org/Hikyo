import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { expect } from '@playwright/test';
import { criterion, test } from '@dunky13/assero-playwright';
import { z } from 'zod';

import {
  docker, dockerEnv, FIRST_BOOT_MS, homelab, lanePort, laneReady, releaseImage, repoRoot, requireLane, requireReleaseImage,
  UNATTENDED_COMPOSE, waitReady, type Homelab,
} from './containers.ts';

const compose = readFileSync(UNATTENDED_COMPOSE, 'utf8');
/** Every `${NAME:?message}` the homelab file requires. */
const required = [...compose.matchAll(/\$\{(\w+):\?/g)].flatMap((match) => match[1] ?? []);
/** The runbook the file's own header points to. */
const runbookPath = /See (docs\/\S+\.md)/.exec(compose)?.[1] ?? '';
const runbook = () => readFileSync(join(repoRoot, runbookPath), 'utf8');
const containerDocs = () => readFileSync(join(repoRoot, 'docs/site/src/content/docs/docs/container-upgrades.mdx'), 'utf8');

const BROWSER = lanePort(0);
const zStartedAt = z.string().min(1);
let lab: Homelab | undefined;

test.beforeAll(async () => {
  if (!laneReady() || releaseImage() === '') return;
  test.setTimeout(FIRST_BOOT_MS + 60_000);
  lab = homelab({ image: releaseImage(), browserPort: BROWSER });
  const up = await lab.compose(['up', '--detach']);
  if (up.code !== 0) throw new Error(`docker compose up failed: ${up.stderr}`);
  await waitReady(BROWSER + 1, lab);
});

test.afterAll(async () => {
  await lab?.down();
});

criterion('US-EVAL-04/AC1', () => {
  expect(required.length, 'server-unattended.yaml declares its required inputs').toBeGreaterThan(0);
  expect(runbookPath, 'server-unattended.yaml names its runbook').not.toBe('');
  const text = runbook();
  for (const name of required) expect(text, `${runbookPath} lists ${name}`).toContain(name);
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
  requireReleaseImage(story);
  const current = lab;
  if (current === undefined) throw new Error('the homelab instance was not set up');
  test.setTimeout(FIRST_BOOT_MS);
  const startedAt = async () => zStartedAt.parse((await docker(['inspect', '--format', '{{.State.StartedAt}}', current.container])).stdout.trim());
  const before = await startedAt();
  // A reboot: the process and its memory are gone, the disks stay, and nobody types anything.
  expect((await current.compose(['stop'])).code).toBe(0);
  expect((await current.compose(['start'])).code).toBe(0);
  expect(await startedAt(), 'the container restarted').not.toBe(before);
  await waitReady(BROWSER + 1, current, 60_000);
  await page.goto(`http://127.0.0.1:${String(BROWSER)}/login`);
  await expect(page.getByRole('button', { name: /^Password\b/ })).toBeVisible();
});

criterion('US-EVAL-04/AC8', () => {
  // A `docker exec … hikyo` only works for a container started with `--name hikyo`; Compose names it `<project>-server-1`.
  const documents: Array<[string, string]> = [[runbookPath, runbook()], ['container-upgrades.mdx', containerDocs()]];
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
  requireReleaseImage(story);
  if (lab === undefined) throw new Error('the homelab instance was not set up');
  // The documented Compose path (container-upgrades.mdx): no terminal, so the authority goes to a file.
  const created = await lab.compose(['exec', '-T', 'server', '/usr/local/bin/hikyo', 'admin', 'create', '--username', 'story-admin', '--output-file', '/var/lib/hikyo/admin-authority']);
  expect(created.code, `admin create in the container failed: ${created.stderr.slice(-500)}`).toBe(0);
});

criterion('US-EVAL-04/AC5', async ({ story }) => {
  requireLane(story);
  // The mount is checked before the image is resolved, so this refusal needs no image and pulls none.
  const keyless = homelab({ image: 'hikyo-stories-no-image:absent' });
  try {
    const missing = join(keyless.dir, 'no-root-key');
    const up = await keyless.compose(['up', '--detach', '--pull', 'never'], { ...keyless.inputs, HIKYO_SERVER_ROOT_KEY_FILE: missing });
    expect(up.code, 'starting without the root key fails').not.toBe(0);
    expect(up.stderr, 'the refusal names the missing root-key file').toContain(missing);
  } finally {
    await keyless.down();
  }
  expect(runbook(), 'known gap #1812: the setup does not state what is lost without the root key')
    .toMatch(/without (?:the|this|its) root key|(?:lose|lost|losing) (?:the|this) root key|root key is lost/i);
});

criterion('US-EVAL-04/AC7', () => {
  const text = runbook();
  expect(text, 'the runbook states first-boot egress').toMatch(/network access to the release/i);
  expect(text, 'known gap #1789: the runbook states no first-boot memory requirement')
    .toMatch(/\b\d+\s?(?:MiB|GiB|MB|GB)\b[^.]*\bmemory\b|\bmemory\b[^.]*\b\d+\s?(?:MiB|GiB|MB|GB)\b/i);
});
