import { defineConfig, devices } from '@playwright/test';
import { BASE_URL } from './fixtures/instance.ts';
import { suitePortBlock } from './storybook-port.ts';

// Lane resources get their own free block per run, so concurrent story runs on one host do not collide.
await suitePortBlock('HIKYO_STORIES_CONTAINER_PORT_BASE', 20);

export default defineConfig({
  testDir: './stories', testMatch: '*.spec.ts',
  outputDir: '../test-results/stories',
  fullyParallel: false, workers: 1, retries: 0,
  forbidOnly: process.env['CI'] !== undefined,
  globalSetup: './stories/global-setup.ts',
  reporter: [['list'], ['./stories/reporter.ts']],
  use: {
    ...devices['Desktop Chrome'], viewport: { width: 1280, height: 800 },
    baseURL: BASE_URL, trace: 'retain-on-failure',
  },
});
