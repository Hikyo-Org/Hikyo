import { rmSync } from 'node:fs';

// Removes this run's replay build (see demo.config.ts); the port names the directory.
export default function teardown(): void {
  const port = process.env['HIKYO_DEMO_REPLAY_PORT'];
  if (port !== undefined) rmSync(`demo-dist-replay-${port}`, { recursive: true, force: true });
}
