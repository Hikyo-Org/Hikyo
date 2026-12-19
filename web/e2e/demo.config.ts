import { existsSync } from 'node:fs';
import { defineConfig, devices } from '@playwright/test';

import { suitePort } from './storybook-port.ts';

if (!existsSync('demo-dist/index.html')) {
  throw new Error('Run pnpm run build:demo before testing the static demo.');
}

// Ports are picked per run so concurrent pushes from other worktrees do not collide.
const mainPort = await suitePort('HIKYO_DEMO_PORT');
const replayPort = await suitePort('HIKYO_DEMO_REPLAY_PORT', [mainPort]);

// Per run, so overlapping runs in one checkout cannot empty each other's build; demo-teardown.ts removes it.
const replayDir = `demo-dist-replay-${replayPort}`;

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
    // Replay needs an analytics-enabled build, whatever the main artifact was given.
    // The placeholder token is never sent: replay.spec.ts answers every PostHog request.
    // The explicit host matters: on Linux `localhost` can bind IPv6 only, leaving `url` unreachable.
    command: `vite build --mode demo --outDir ${replayDir} && node ../docs/site/scripts/test-csp.mjs --demo ${replayDir} && vite preview --mode demo --outDir ${replayDir} --host 127.0.0.1 --port ${replayPort} --strictPort`,
    cwd: process.cwd(),
    env: { PUBLIC_POSTHOG_HOST: 'https://eu.i.posthog.com', PUBLIC_POSTHOG_PROJECT_TOKEN: 'phc_demo_replay_test_placeholder' },
    url: `http://127.0.0.1:${replayPort}/demo/`,
    timeout: 300_000,
    reuseExistingServer: false,
  }],
});
