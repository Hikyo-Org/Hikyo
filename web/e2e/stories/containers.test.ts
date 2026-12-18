import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { describe, expect, it } from 'vitest';

import { lanePort, run, serve, stopProcess, until, UntilTimeout } from './containers.ts';
import { scratchName } from './pg-scratch.ts';

describe('lanePort', () => {
  it('offsets into the block of 20 from the base', () => {
    expect(lanePort(0, '48971')).toBe(48971);
    expect(lanePort(19, '48971')).toBe(48990);
  });

  it('fails fast on a base that is not a usable port and on an offset outside the block', () => {
    for (const base of ['', 'abc', '48971x', '80', '65520']) expect(() => lanePort(0, base)).toThrow(/HIKYO_STORIES_CONTAINER_PORT_BASE/);
    expect(() => lanePort(20, '48971')).toThrow(/outside the block/);
  });
});

describe('scratchName', () => {
  it('accepts only lowercase letters, digits and underscores, the names psql gets unquoted', () => {
    expect(scratchName('ops04_drill', '0a1b')).toBe('ops04_drill_0a1b');
    for (const label of ['Ops04', 'a;drop', 'x y', 'a-b']) expect(() => scratchName(label, '00')).toThrow(/unsafe scratch database name/);
  });

  it('draws a 128-bit suffix by default, within PostgreSQL\'s 63-byte identifier limit', () => {
    const name = scratchName('ops04_copied');
    expect(name).toMatch(/^ops04_copied_[0-9a-f]{32}$/);
    expect(name.length).toBeLessThanOrEqual(63);
  });
});

describe('until', () => {
  const gaveUp = () => Promise.resolve('gave up');

  it('succeeds on a probe that answers true before the deadline', async () => {
    let calls = 0;
    await until(() => Promise.resolve(++calls === 2), 5_000, gaveUp);
    expect(calls).toBe(2);
  });

  it('gives up at the deadline while a probe is still pending, and cancels the probe', async () => {
    let seen: AbortSignal | undefined;
    const started = Date.now();
    await expect(until((signal) => { seen = signal; return new Promise(() => undefined); }, 100, gaveUp)).rejects.toThrow(UntilTimeout);
    expect(Date.now() - started).toBeLessThan(2_000);
    expect(seen?.aborted).toBe(true);
  });

  it('rejects a success that arrives after the deadline', async () => {
    const late = (signal: AbortSignal) => new Promise<boolean>((resolve) => signal.addEventListener('abort', () => resolve(true)));
    await expect(until(late, 100, gaveUp)).rejects.toThrow('gave up');
  });

  it('kills a command the deadline cancelled and reports the deadline, not the abort', async () => {
    let child: Promise<unknown> | undefined;
    const probe = (signal: AbortSignal) => {
      const pending = run(process.execPath, ['-e', 'setInterval(() => {}, 1000)'], { signal });
      child = pending.catch((error: unknown) => error);
      return pending.then((result) => result.code === 0);
    };
    await expect(until(probe, 200, gaveUp)).rejects.toThrow('gave up');
    expect(await child).toMatchObject({ name: 'AbortError' });
  });
});

describe('stopProcess', () => {
  it('kills a child that ignores SIGTERM once the grace period ends', async () => {
    const child = spawn(process.execPath, ['-e', "process.on('SIGTERM', () => {}); console.log('ready'); setInterval(() => {}, 1000)"], { stdio: ['ignore', 'pipe', 'inherit'] });
    await once(child.stdout, 'data');
    await stopProcess(child, 200);
    expect(child.signalCode).toBe('SIGKILL');
  });

  it('resolves at once for a child that never started', async () => {
    const child = spawn('/nonexistent/hikyo-stories-binary');
    const failed = once(child, 'error');
    await stopProcess(child, 60_000);
    await failed;
    expect(child.pid).toBeUndefined();
  });
});

describe('onSpawn failure', () => {
  const gone = (pid: number): boolean => {
    try {
      process.kill(pid, 0);
      return false;
    } catch {
      return true;
    }
  };
  const failing = (seen: number[]) => (pid: number): void => {
    seen.push(pid);
    throw new Error('inventory not writable');
  };

  it('run stops the child it could not record, then rethrows', async () => {
    const seen: number[] = [];
    await expect(run('sleep', ['30'], { onSpawn: failing(seen) })).rejects.toThrow('inventory not writable');
    expect(seen).toHaveLength(1);
    expect(gone(seen[0] ?? 0)).toBe(true);
  });

  it('serve stops the server it could not record, then rethrows', async () => {
    const seen: number[] = [];
    let served = false;
    await expect(serve('sleep', ['30'], { cwd: process.cwd(), env: process.env, onSpawn: failing(seen) }, () => {
      served = true;
      return Promise.resolve();
    })).rejects.toThrow('inventory not writable');
    expect(seen).toHaveLength(1);
    expect(gone(seen[0] ?? 0)).toBe(true);
    expect(served).toBe(false);
  });
});
