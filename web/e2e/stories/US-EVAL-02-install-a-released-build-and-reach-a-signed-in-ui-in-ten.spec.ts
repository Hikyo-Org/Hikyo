import { spawn, type ChildProcess } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import type { Browser } from '@playwright/test';
import { criterion, expect, test } from './story.ts';

import type { EnrolledAccount } from '../fixtures/accounts.ts';
import { BASE_URL, readStorySeed } from '../fixtures/instance.ts';
import { FIRST_BOOT_MS, homelab, lanePort, noUiBinary, requireReleaseImage, stopProcess, until, waitReady } from './containers.ts';
import { presentCode, storyAccount } from './tenant.ts';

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
  // A spawn failure (a missing binary) emits `error`, never `exit`: it ends startup instead of crashing the worker.
  let failed: Error | undefined;
  proc.on('error', (error) => { failed = error; });
  const evaluation = { proc, dir, origin: `http://localhost:${String(port)}`, output: () => output };
  const ready = async (signal: AbortSignal) => {
    if (failed !== undefined) throw new Error(`hikyo server --dev could not start: ${failed.message}`);
    return fetch(`http://127.0.0.1:${String(port + 1)}/readyz`, { signal }).then((response) => response.status === 200, () => false);
  };
  try {
    await until(ready, 30_000, () => Promise.resolve(`hikyo server --dev was not ready within 30 s:\n${output}`));
  } catch (error) {
    await stopDev(evaluation);
    throw error;
  }
  return evaluation;
}

/** Stop the server, wait for it to exit, then remove its directory. */
async function stopDev(evaluation: Evaluation | undefined): Promise<void> {
  if (evaluation === undefined) return;
  await stopProcess(evaluation.proc);
  rmSync(evaluation.dir, { recursive: true, force: true });
}

/** Throw unless `url` renders the sign-in page: setup for the criteria that look at that page. */
async function requireLoginPage(browser: Browser, url: string, what: string): Promise<void> {
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    await page.goto(url);
    await page.getByRole('button', { name: /^Password\b/ }).waitFor({ timeout: 10_000 });
  } catch (error) {
    throw new Error(`setup: ${what} did not render the sign-in page at ${url}`, { cause: error });
  } finally {
    await context.close();
  }
}

const RELEASE_PORT = lanePort(10);
let fresh: Evaluation;
let evaluator: EnrolledAccount;

test.beforeAll(async ({ browser, setupOnce }) => {
  // The account, then startDev's 30 s readiness bound and the sign-in page's 10 s.
  test.setTimeout(160_000);
  evaluator = await storyAccount(setupOnce, browser, 'eval02-by-ip', 'org', false);
  fresh = await startDev(readStorySeed().binary, lanePort(12));
  // AC2 and AC3 are about what else the first run shows; that it names the URL and renders sign-in is their setup.
  if (!fresh.output().includes(fresh.origin)) throw new Error(`setup: the startup output does not name ${fresh.origin}:\n${fresh.output()}`);
  await requireLoginPage(browser, `${fresh.origin}/login`, 'a fresh server --dev');
});

test.afterAll(async () => {
  await stopDev(fresh);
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
  await presentCode(page, evaluator.ledger);
  await expect(page).not.toHaveURL(/\/login(?:\?|$)/);
  expect(new URL(page.url()).hostname, 'the session stays on the address the evaluator opened').toBe('127.0.0.1');
});

criterion('US-EVAL-02/AC2', () => {
  expect(fresh.output(), 'known gap #1811: the startup output does not name the next command (hikyo admin --dev create)').toMatch(/admin --dev create/);
});

criterion('US-EVAL-02/AC3', async ({ page }) => {
  await page.goto(`${fresh.origin}/login`);
  await expect(page.getByText(/admin (?:--dev )?create/), 'known gap #1811: an instance without an administrator shows a bare login form').toBeVisible({ timeout: 2_000 });
});

criterion('US-EVAL-02/AC4', async ({ browser, story }) => {
  const image = requireReleaseImage(story);
  test.setTimeout(FIRST_BOOT_MS + 120_000);
  // AC4's first half, setup here so a failing release image fails only this criterion: the released image serves the web UI.
  const lab = homelab({ image, browserPort: RELEASE_PORT });
  try {
    const up = await lab.compose(['up', '--detach']);
    if (up.code !== 0) throw new Error(`setup: docker compose up failed: ${up.stderr}`);
    await waitReady(RELEASE_PORT + 1, lab);
    await requireLoginPage(browser, `http://127.0.0.1:${String(RELEASE_PORT)}/`, 'the released image');
  } finally {
    await lab.down();
  }
  // The second half: what a build without the web UI answers at `/`.
  const noUi = await startDev(noUiBinary(), lanePort(14));
  const noUiRoot = await fetch(`${noUi.origin}/`, { headers: { Accept: 'text/html' } })
    .then(async (root) => ({ status: root.status, body: (await root.text()).slice(0, 200) }))
    .finally(() => stopDev(noUi));
  expect(noUiRoot.status !== 404 && /web UI|-tags ui/i.test(noUiRoot.body),
    `known gap #1907: a build without the web UI answers ${String(noUiRoot.status)} at /: ${noUiRoot.body}`).toBe(true);
});
