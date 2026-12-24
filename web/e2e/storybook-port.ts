import { createServer } from 'node:net';

export function shellArgument(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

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
// the choice is stored in the environment, which workers inherit. The env var pins it.
// `exclude` keeps servers of one run apart: freePort() releases its listener, so a second
// pick could otherwise repeat the first. Probe-then-bind leaves a small window; vite's
// --strictPort turns a lost race into a loud failure rather than testing another build.
export async function suitePort(env: string, exclude: readonly number[] = []): Promise<number> {
  const pinned = process.env[env];
  if (pinned !== undefined) {
    const port = Number(pinned);
    if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error(`${env} must be a port number, got ${pinned}`);
    if (exclude.includes(port)) throw new Error(`${env}=${pinned} duplicates another suite server's port`);
    return port;
  }
  let port = await freePort();
  while (exclude.includes(port)) port = await freePort();
  process.env[env] = String(port);
  return port;
}

const canBind = (port: number): Promise<boolean> =>
  new Promise((resolve) => {
    const probe = createServer();
    probe.once('error', () => resolve(false));
    probe.listen(port, '127.0.0.1', () => probe.close(() => resolve(true)));
  });

// `size` consecutive free ports, chosen like suitePort: pinned by `env` as the first port, workers reuse it.
export async function suitePortBlock(env: string, size: number): Promise<number> {
  const pinned = process.env[env];
  if (pinned !== undefined) {
    const base = Number(pinned);
    if (!Number.isInteger(base) || base < 1 || base + size - 1 > 65535) throw new Error(`${env} must be the first port of a ${size}-port block, got ${pinned}`);
    return base;
  }
  for (;;) {
    const base = await freePort();
    if (base + size > 65535) continue;
    const free = await Promise.all(Array.from({ length: size }, (_, i) => canBind(base + i)));
    if (free.every(Boolean)) {
      process.env[env] = String(base);
      return base;
    }
  }
}

export const storybookPort = (): Promise<number> => suitePort('HIKYO_STORYBOOK_PORT');
