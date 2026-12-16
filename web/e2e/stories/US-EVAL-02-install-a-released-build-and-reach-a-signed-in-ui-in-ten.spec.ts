import { spawn, type ChildProcess } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { expect, type Browser } from '@playwright/test';
import { criterion, test } from '@dunky13/assero-playwright';

import type { EnrolledAccount } from '../fixtures/accounts.ts';
import { BASE_URL, readStorySeed } from '../fixtures/instance.ts';
import { FIRST_BOOT_MS, homelab, lanePort, laneReady, noUiBinary, releaseImage, repoRoot, requireLane, until, waitReady, type Homelab } from './containers.ts';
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
  const evaluation = { proc, dir, origin: `http://localhost:${String(port)}`, output: () => output };
  const ready = () => fetch(`http://127.0.0.1:${String(port + 1)}/readyz`).then((response) => response.status === 200, () => false);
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
  const { proc } = evaluation;
  if (proc.exitCode === null && proc.signalCode === null) {
    const exited = new Promise((resolve) => proc.once('exit', resolve));
    proc.kill();
    await exited;
  }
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

/** What #1809 found missing from the install docs for this criterion (installation.mdx), as a list of the items still missing. */
function installDocsGaps(): string[] {
  const docs = readFileSync(join(repoRoot, 'docs/site/src/content/docs/docs/installation.mdx'), 'utf8');
  const readme = readFileSync(join(repoRoot, 'README.md'), 'utf8');
  const wanted: Array<[string, boolean]> = [
    ['install.sh with its prerequisites (curl, jq, cosign)', /install\.sh[^]*?\bcurl\b[^]*?\bjq\b[^]*?\bcosign\b/.test(docs)],
    ['the size install.sh downloads', /install\.sh[^]*?about \d+ ?MB/.test(docs)],
    ['a Cosign command with the release workflow signer identity',
      /cosign verify-blob[^]*?--certificate-identity https:\/\/github\.com\/Hikyo-Org\/Hikyo\/\.github\/workflows\/release\.yml/.test(docs)],
    ['the standalone hikyo-release-verifier binaries', /hikyo-release-verifier_/.test(docs)],
    ['no Homebrew cask that the tap does not publish (hikyo@nightly)', !/hikyo@nightly/.test(docs + readme)],
  ];
  return wanted.filter(([, present]) => !present).map(([item]) => item);
}

const RELEASE_PORT = lanePort(10);
let fresh: Evaluation;
let noUi: Evaluation | undefined;
/** What a build without the web UI answers at `/` (AC4). */
let noUiRoot: { status: number; body: string } | undefined;
let lab: Homelab | undefined;
let evaluator: EnrolledAccount;

test.beforeAll(async ({ browser, setupOnce }) => {
  test.setTimeout(FIRST_BOOT_MS + 120_000);
  evaluator = await storyAccount(setupOnce, browser, 'eval02-by-ip', 'org', false);
  fresh = await startDev(readStorySeed().binary, lanePort(12));
  // AC2 and AC3 are about what else the first run shows; that it names the URL and renders sign-in is their setup.
  if (!fresh.output().includes(fresh.origin)) throw new Error(`setup: the startup output does not name ${fresh.origin}:\n${fresh.output()}`);
  await requireLoginPage(browser, `${fresh.origin}/login`, 'a fresh server --dev');
  if (!laneReady()) return;
  noUi = await startDev(noUiBinary(), lanePort(14));
  const root = await fetch(`${noUi.origin}/`, { headers: { Accept: 'text/html' } });
  noUiRoot = { status: root.status, body: (await root.text()).slice(0, 200) };
  const image = releaseImage();
  if (image === undefined) return;
  lab = homelab({ image, browserPort: RELEASE_PORT });
  const up = await lab.compose(['up', '--detach']);
  if (up.code !== 0) throw new Error(`docker compose up failed: ${up.stderr}`);
  await waitReady(RELEASE_PORT + 1, lab);
  // AC4's first half: the released image serves the web UI.
  await requireLoginPage(browser, `http://127.0.0.1:${String(RELEASE_PORT)}/`, 'the released image');
});

test.afterAll(async () => {
  await stopDev(fresh);
  await stopDev(noUi);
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

criterion('US-EVAL-02/AC1', () => {
  // The documentation half of the criterion; the 900 MB install.sh run itself is not part of the suite.
  expect(installDocsGaps(), 'installation.mdx documents an install and verification path without a source build').toEqual([]);
});

criterion('US-EVAL-02/AC2', () => {
  expect(fresh.output(), 'known gap #1811: the startup output does not name the next command (hikyo admin --dev create)').toMatch(/admin --dev create/);
});

criterion('US-EVAL-02/AC3', async ({ page }) => {
  await page.goto(`${fresh.origin}/login`);
  await expect(page.getByText(/admin (?:--dev )?create/), 'known gap #1811: an instance without an administrator shows a bare login form').toBeVisible({ timeout: 2_000 });
});

criterion('US-EVAL-02/AC4', ({ story }) => {
  requireLane(story);
  story.assume(lab !== undefined, 'the released-image half needs HIKYO_STORIES_RELEASE_IMAGE');
  expect(noUiRoot !== undefined && noUiRoot.status !== 404 && /web UI|-tags ui/i.test(noUiRoot.body),
    `known gap #1907: a build without the web UI answers ${String(noUiRoot?.status)} at /: ${noUiRoot?.body ?? ''}`).toBe(true);
});
