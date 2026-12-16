import { defineConfig, devices } from '@playwright/test';
import { BASE_URL } from './fixtures/instance.ts';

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
