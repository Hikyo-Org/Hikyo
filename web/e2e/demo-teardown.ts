import { rmSync } from 'node:fs';

// Removes this run's replay build (see demo.config.ts).
export default function teardown(): void {
  const dir = process.env['HIKYO_DEMO_REPLAY_DIR'];
  if (dir !== undefined) rmSync(dir, { recursive: true, force: true });
}
