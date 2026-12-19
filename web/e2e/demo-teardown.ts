import { rmSync } from 'node:fs';

// Removes the replay build this run made (see demo.config.ts), never a HIKYO_DEMO_REPLAY_DIR the caller set.
export default function teardown(): void {
  const dir = process.env['HIKYO_DEMO_REPLAY_BUILT'];
  if (dir !== undefined) rmSync(dir, { recursive: true, force: true });
}
