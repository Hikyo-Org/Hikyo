import { createServer } from 'node:net';

export function freePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const probe = createServer();
    probe.once('error', reject);
    probe.listen(0, '127.0.0.1', () => {
      const address = probe.address();
      probe.close(() => (address !== null && typeof address === 'object' ? resolve(address.port) : reject(new Error('no port'))));
    });
  });
}

// One port per suite run and server. Playwright re-evaluates the config in each worker, so
// the choice is stored in the environment, which workers inherit. HIKYO_STORYBOOK_PORT
// pins it. Probe-then-bind leaves a small window; vite's --strictPort turns a
// lost race into a loud failure rather than testing another worktree's build.
export async function suitePort(env: string): Promise<number> {
  const pinned = process.env[env];
  if (pinned !== undefined) {
    const port = Number(pinned);
    if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error(`${env} must be a port number, got ${pinned}`);
    return port;
  }
  const port = await freePort();
  process.env[env] = String(port);
  return port;
}

export const storybookPort = (): Promise<number> => suitePort('HIKYO_STORYBOOK_PORT');
