import { spawn, type ChildProcess } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { expect } from '@playwright/test';
import { criterion, test } from '@dunky13/assero-playwright';

import type { EnrolledAccount } from '../fixtures/accounts.ts';
import { BASE_URL, readStorySeed } from '../fixtures/instance.ts';
import { FIRST_BOOT_MS, homelab, lanePort, laneReady, noUiBinary, releaseImage, requireLane, until, waitReady, type Homelab } from './containers.ts';
import { storyAccount } from './tenant.ts';

/** A fresh `server --dev` as an evaluator starts it: its own empty directory, nothing created yet. */
type Evaluation = { proc: ChildProcess; dir: string; origin: string; output: () => string };

async function startDev(binary: string, port: number): Promise<Evaluation> {
  const dir = mkdtempSync(join(tmpdir(), 'hikyo-story-eval02-'));
  const path = process.env['PATH'];
  const proc = spawn(binary, ['server', '--dev', '--listen', `127.0.0.1:${String(port)}`, '--operational-listen', `127.0.0.1:${String(port + 1)}`], {
    cwd: dir, env: { ...(path === undefined ? {} : { PATH: path }), HOME: dir, HIKYO_STATE_DIR: dir }, stdio: ['ignore', 'pipe', 'pipe'],
  });
  let output = '';
  proc.stdout?.on('data', (chunk: Buffer) => { output += chunk.toString(); });
  proc.stderr?.on('data', (chunk: Buffer) => { output += chunk.toString(); });
  const ready = () => fetch(`http://127.0.0.1:${String(port + 1)}/readyz`).then((response) => response.status === 200, () => false);
  await until(ready, 30_000, () => Promise.resolve(`hikyo server --dev was not ready within 30 s:\n${output}`));
  return { proc, dir, origin: `http://localhost:${String(port)}`, output: () => output };
}

function stopDev(evaluation: Evaluation | undefined): void {
  if (evaluation === undefined) return;
  evaluation.proc.kill();
  rmSync(evaluation.dir, { recursive: true, force: true });
}

const RELEASE_PORT = lanePort(10);
let fresh: Evaluation | undefined;
let noUi: Evaluation | undefined;
let lab: Homelab | undefined;
let evaluator: EnrolledAccount;

test.beforeAll(async ({ browser, setupOnce }) => {
  test.setTimeout(FIRST_BOOT_MS + 120_000);
  evaluator = await storyAccount(setupOnce, browser, 'eval02-by-ip', 'org', false);
  fresh = await startDev(readStorySeed().binary, lanePort(12));
  if (!laneReady()) return;
  noUi = await startDev(noUiBinary(), lanePort(14));
  if (releaseImage() === '') return;
  lab = homelab({ image: releaseImage(), browserPort: RELEASE_PORT });
  const up = await lab.compose(['up', '--detach']);
  if (up.code !== 0) throw new Error(`docker compose up failed: ${up.stderr}`);
  await waitReady(RELEASE_PORT + 1, lab);
});

test.afterAll(async () => {
  stopDev(fresh);
  stopDev(noUi);
  await lab?.down();
});

criterion('US-EVAL-02/AC5', async ({ page }) => {
  // The suite's instance has the origin http://localhost:<port>; the evaluator types the IP instead.
  const byIp = new URL(BASE_URL);
  byIp.hostname = '127.0.0.1';
  await page.goto(new URL('/login', byIp).toString());
  await page.getByRole('button', { name: /^Password\b/ }).click();
  await page.getByLabel('Username').fill(evaluator.username);
  await page.getByLabel('Password').fill(evaluator.password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByLabel('Authenticator code').fill(await evaluator.ledger.next());
  await page.getByRole('button', { name: 'Present code' }).click();
  await expect(page).not.toHaveURL(/\/login(?:\?|$)/);
  expect(new URL(page.url()).hostname, 'the session stays on the address the evaluator opened').toBe('127.0.0.1');
});

criterion('US-EVAL-02/AC2', () => {
  if (fresh === undefined) throw new Error('the fresh instance was not set up');
  const output = fresh.output();
  expect(output, 'the startup output names the URL').toContain(fresh.origin);
  expect(output, 'known gap #1811: the startup output does not name the next command (hikyo admin --dev create)').toMatch(/admin --dev create/);
});

criterion('US-EVAL-02/AC3', async ({ page }) => {
  if (fresh === undefined) throw new Error('the fresh instance was not set up');
  await page.goto(`${fresh.origin}/login`);
  await expect(page.getByRole('button', { name: /^Password\b/ }), 'the login page rendered').toBeVisible();
  await expect(page.getByText(/admin (?:--dev )?create/), 'known gap #1811: an instance without an administrator shows a bare login form').toBeVisible({ timeout: 2_000 });
});

criterion('US-EVAL-02/AC4', async ({ page, story }) => {
  requireLane(story);
  if (noUi === undefined) throw new Error('the non-UI instance was not set up');
  if (lab !== undefined) {
    await page.goto(`http://127.0.0.1:${String(RELEASE_PORT)}/`);
    await expect(page.getByRole('button', { name: /^Password\b/ }), 'the released image serves the web UI').toBeVisible();
  }
  const response = await page.request.get(`${noUi.origin}/`, { headers: { Accept: 'text/html' } });
  const body = await response.text();
  expect(response.status() !== 404 && /web UI|-tags ui/i.test(body),
    `known gap #1907: a build without the web UI answers ${String(response.status())} at /: ${body.slice(0, 200)}`).toBe(true);
  story.assume(lab !== undefined, 'the released-image half needs HIKYO_STORIES_RELEASE_IMAGE');
});
