import { execFileSync } from 'node:child_process';
import { existsSync, mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { defineConfig, devices } from '@playwright/test';

import { shellArgument, suitePort } from './storybook-port.ts';

if (!existsSync('demo-dist/index.html')) {
  throw new Error('Run pnpm run build:demo before testing the static demo.');
}

// Replay needs an analytics-enabled build, whatever the main artifact was given.
// The placeholder token is never sent: replay.spec.ts answers every PostHog request.
// Built here, before any port is chosen, so choosing and binding a port happen back to back. It goes to
// a temp dir, so an interrupted run leaves nothing in the checkout. HIKYO_DEMO_REPLAY_BUILT records that
// this process made it: demo-teardown.ts removes only that dir, and so does the exit/SIGTERM/SIGINT hook below,
// which covers a failed server start and config errors (--list skips the build). SIGKILL still leaves one dir in the OS temp
// dir. Workers re-evaluate this config and find both variables in the environment, which they inherit.
// The replay build and CSP check used to share the webServer's 300s timeout; they still share one deadline.
const BUILD_TIMEOUT_MS = 300_000;
function buildReplay(): string {
  const dir = mkdtempSync(join(tmpdir(), 'hikyo-demo-replay-'));
  const deadline = Date.now() + BUILD_TIMEOUT_MS;
  const remainingMs = (): number => {
    const ms = Math.floor(deadline - Date.now());
    if (ms <= 0) throw new Error('replay build exceeded its time budget');
    return ms;
  };
  const env = { ...process.env, PUBLIC_POSTHOG_HOST: 'https://eu.i.posthog.com', PUBLIC_POSTHOG_PROJECT_TOKEN: 'phc_demo_replay_test_placeholder' };
  // Registered before the build so a SIGTERM that interrupts it still removes the dir. The signal is
  // handled once the synchronous build returns, so the build timeout bounds that delay.
  const remove = (): void => rmSync(dir, { recursive: true, force: true });
  process.once('exit', remove);
  process.once('SIGTERM', () => process.exit(143));
  process.once('SIGINT', () => process.exit(130));
  try {
    execFileSync('node', ['node_modules/vite/bin/vite.js', 'build', '--mode', 'demo', '--outDir', dir, '--emptyOutDir'], { env, stdio: 'inherit', timeout: remainingMs() });
    execFileSync('node', ['../docs/site/scripts/test-csp.mjs', '--demo', dir], { stdio: 'inherit', timeout: remainingMs() });
  } catch (error) {
    remove();
    throw error;
  }
  process.env['HIKYO_DEMO_REPLAY_DIR'] = dir;
  process.env['HIKYO_DEMO_REPLAY_BUILT'] = dir;
  return dir;
}
// --list and IDE test discovery start no webServer, so they skip the two builds; the path is never used.
const listing = process.argv.includes('--list');
const replayDir = process.env['HIKYO_DEMO_REPLAY_DIR'] ?? (listing ? join(tmpdir(), 'hikyo-demo-replay-unbuilt') : buildReplay());

// Ports are picked per run so concurrent pushes from other worktrees do not collide.
const mainPort = await suitePort('HIKYO_DEMO_PORT');
const replayPort = await suitePort('HIKYO_DEMO_REPLAY_PORT', [mainPort]);

// Exercise the shipped /demo/ artifact, without starting Hikyo or a mock server.
export default defineConfig({
  testDir: './demo',
  outputDir: '../test-results/demo',
  fullyParallel: true,
  forbidOnly: process.env['CI'] !== undefined,
  workers: 2,
  retries: 0,
  reporter: [['list']],
  use: {
    baseURL: `http://127.0.0.1:${mainPort}/demo/`,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  projects: [
    { name: 'desktop', testIgnore: 'replay.spec.ts', use: { ...devices['Desktop Chrome'], viewport: { width: 1280, height: 800 } } },
    { name: 'mobile', testIgnore: 'replay.spec.ts', use: { ...devices['Pixel 5'] } },
    { name: 'replay', testMatch: 'replay.spec.ts', use: { ...devices['Desktop Chrome'], viewport: { width: 1280, height: 800 }, baseURL: `http://127.0.0.1:${replayPort}/demo/` } },
  ],
  globalTeardown: './demo-teardown.ts',
  webServer: [{
    command: `pnpm run preview:demo --port ${mainPort} --strictPort`,
    cwd: process.cwd(),
    url: `http://127.0.0.1:${mainPort}/demo/`,
    reuseExistingServer: false,
  }, {
    // The explicit host matters: on Linux `localhost` can bind IPv6 only, leaving `url` unreachable.
    command: `vite preview --mode demo --outDir ${shellArgument(replayDir)} --host 127.0.0.1 --port ${replayPort} --strictPort`,
    cwd: process.cwd(),
    env: { PUBLIC_POSTHOG_HOST: 'https://eu.i.posthog.com', PUBLIC_POSTHOG_PROJECT_TOKEN: 'phc_demo_replay_test_placeholder' },
    url: `http://127.0.0.1:${replayPort}/demo/`,
    reuseExistingServer: false,
  }],
});
