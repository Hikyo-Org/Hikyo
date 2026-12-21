import { rmSync } from 'node:fs';

// Removes the replay build this run made (see demo.config.ts), never a HIKYO_DEMO_REPLAY_DIR the caller set.
export default function teardown(): void {
  const dir = process.env['HIKYO_DEMO_REPLAY_BUILT'];
  if (dir === undefined) return;
  rmSync(dir, { recursive: true, force: true });
  // A later config load in this process (the IDE test server) must build again, not reuse the removed dir.
  delete process.env['HIKYO_DEMO_REPLAY_BUILT'];
  if (process.env['HIKYO_DEMO_REPLAY_DIR'] === dir) delete process.env['HIKYO_DEMO_REPLAY_DIR'];
}
