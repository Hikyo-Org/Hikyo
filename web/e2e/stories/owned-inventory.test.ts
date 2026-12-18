import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { claimStopped, own, readOwned, retireOwned, runInventory, type Settled } from './owned-inventory.ts';

describe('the ownership inventory', () => {
  let root = '';
  let file = '';
  const here = { container: 'pg-a', server: 'localhost:5432' };
  beforeEach(() => {
    root = mkdtempSync(join(tmpdir(), 'owned-inventory-'));
    file = join(root, 'owned.json');
  });
  afterEach(() => rmSync(root, { recursive: true, force: true }));

  it('records items in a private file and leaves no temporary file beside it', () => {
    own(file, (owned) => owned.dirs.push('/tmp/a'));
    own(file, (owned) => owned.databases.push({ ...here, name: 'ops04_x_00', confirmed: true }));
    expect(readOwned(file)).toEqual({ dirs: ['/tmp/a'], databases: [{ ...here, name: 'ops04_x_00', confirmed: true }], processes: [] });
    expect(statSync(file).mode & 0o777).toBe(0o600);
    expect(readdirSync(root)).toEqual(['owned.json']);
  });

  it('drops only the databases of this server, always removes directories, and keeps the rest', async () => {
    const dir = join(root, 'host');
    mkdirSync(dir);
    own(file, (owned) => owned.dirs.push(dir));
    own(file, (owned) => owned.databases.push({ ...here, name: 'mine', confirmed: true }, { container: 'pg-b', server: 'localhost:5432', name: 'other_container', confirmed: true },
      { container: 'pg-a', server: 'localhost:6543', name: 'other_port', confirmed: true }));
    const dropped: string[] = [];
    const result = await retireOwned(file, here, (name) => Promise.resolve(void dropped.push(name)));
    expect(dropped).toEqual(['mine']);
    expect(existsSync(dir)).toBe(false);
    expect(result.failures).toEqual([]);
    expect(result.kept.map((record) => record.name)).toEqual(['other_container', 'other_port']);
    expect(readOwned(file)).toEqual({ dirs: [], databases: result.kept, processes: [] });
  });

  it('keeps every database, without dropping any, when no server is configured', async () => {
    own(file, (owned) => owned.databases.push({ ...here, name: 'mine', confirmed: true }));
    const result = await retireOwned(file, undefined, () => Promise.reject(new Error('must not drop')));
    expect(result).toEqual({ kept: [{ ...here, name: 'mine', confirmed: true }], failures: [] });
    expect(readOwned(file).databases).toEqual(result.kept);
  });

  it('keeps the record of a drop that failed and reports the failure', async () => {
    own(file, (owned) => owned.databases.push({ ...here, name: 'stuck', confirmed: true }, { ...here, name: 'gone', confirmed: true }));
    const result = await retireOwned(file, here, (name) => name === 'stuck' ? Promise.reject(new Error('psql failed')) : Promise.resolve());
    expect(result.kept.map((record) => record.name)).toEqual(['stuck']);
    expect(result.failures).toHaveLength(1);
    expect(readOwned(file).databases.map((record) => record.name)).toEqual(['stuck']);
  });

  it('deletes the file once nothing is kept', async () => {
    own(file, (owned) => owned.databases.push({ ...here, name: 'mine', confirmed: true }));
    await retireOwned(file, here, () => Promise.resolve());
    expect(existsSync(file)).toBe(false);
  });

  it('reads the earlier format, retiring its directories and keeping its databases as bound to no known container', async () => {
    const dir = join(root, 'old-host');
    mkdirSync(dir);
    writeFileSync(file, JSON.stringify({ dirs: [dir], databases: ['postgres://u:secret@db.local:5433/ops04_old_01?sslmode=disable'] }));
    const result = await retireOwned(file, here, () => Promise.reject(new Error('must not drop')));
    expect(existsSync(dir)).toBe(false);
    expect(result.kept).toEqual([{ container: '', server: 'db.local:5433', name: 'ops04_old_01', confirmed: false }]);
    expect(readFileSync(file, 'utf8')).not.toContain('secret');
  });

  it('keeps an unconfirmed record without dropping it, for manual recovery', async () => {
    // What a run leaves when its name was taken, the record's removal failed and it then crashed: a later run's
    // cleanup knows nothing about the name, so it must not drop it.
    own(file, (owned) => owned.databases.push({ ...here, name: 'maybe_theirs', confirmed: false }, { ...here, name: 'mine', confirmed: true }));
    const dropped: string[] = [];
    const result = await retireOwned(file, here, (name) => Promise.resolve(void dropped.push(name)));
    expect(dropped).toEqual(['mine']);
    expect(result).toEqual({ kept: [{ ...here, name: 'maybe_theirs', confirmed: false }], failures: [] });
    expect(readOwned(file).databases).toEqual(result.kept);
  });

  it('drops an unconfirmed record its own process made, and forgets one it found taken without dropping it', async () => {
    own(file, (owned) => owned.databases.push({ ...here, name: 'made_here', confirmed: false }, { ...here, name: 'taken_here', confirmed: false }));
    const dropped: string[] = [];
    const settle = (name: string): Settled => name === 'made_here' ? 'made' : name === 'taken_here' ? 'taken' : undefined;
    const result = await retireOwned(file, here, (name) => Promise.resolve(void dropped.push(name)), settle);
    expect(dropped).toEqual(['made_here']);
    expect(result).toEqual({ kept: [], failures: [] });
    expect(existsSync(file)).toBe(false);
  });

  it('names the file when it cannot be read', () => {
    writeFileSync(file, '{"dirs": [');
    expect(() => readOwned(file)).toThrow(file);
  });
});

describe('per-run inventories', () => {
  // Simulated pids, independent of the test process's own: this claimant, a live run, a stopped run, another claimant.
  const SELF = 1000, LIVE = 4242, STOPPED = 7, OTHER = 9999;
  let root = '';
  let base = '';
  beforeEach(() => {
    root = mkdtempSync(join(tmpdir(), 'owned-runs-'));
    base = join(root, 'owned.json');
  });
  afterEach(() => rmSync(root, { recursive: true, force: true }));
  const record = (file: string, dir: string) => own(file, (owned) => owned.dirs.push(dir));
  const claimedBy = (pid: number) => new RegExp(`owned-${String(pid)}-[0-9a-f]{8}\\.json$`);

  it('claims the files of stopped runs and of the unkeyed earlier format, and leaves a live run alone', () => {
    record(runInventory(base, LIVE), '/live');
    record(runInventory(base, STOPPED), '/stopped');
    record(base, '/legacy');
    writeFileSync(join(root, 'owned-other.json'), '{}');
    const claimed = claimStopped(base, (pid) => pid === LIVE, SELF);
    expect(claimed.map((file) => readOwned(file).dirs[0]).sort()).toEqual(['/legacy', '/stopped']);
    for (const file of claimed) expect(file).toMatch(claimedBy(SELF));
    expect(readOwned(runInventory(base, LIVE)).dirs).toEqual(['/live']);
    expect(existsSync(join(root, 'owned-other.json'))).toBe(true);
  });

  it('leaves a stopped run alone while a process it recorded still runs', () => {
    const file = runInventory(base, STOPPED);
    record(file, '/served');
    own(file, (owned) => owned.processes.push(LIVE));
    expect(claimStopped(base, (pid) => pid === LIVE, SELF)).toEqual([]);
    expect(claimStopped(base, () => false, SELF).map((claimed) => readOwned(claimed).dirs)).toEqual([['/served']]);
  });

  it('treats files the claimant wrote earlier as stopped, and keeps a claimed file keyed to the claimant', () => {
    record(runInventory(base, SELF), '/mine');
    const [claimed] = claimStopped(base, () => true, SELF);
    expect(claimed).toMatch(claimedBy(SELF));
    expect(claimed === undefined ? [] : readOwned(claimed).dirs).toEqual(['/mine']);
    // While the claimant lives, another run sees the claimed file as live and leaves it.
    expect(claimStopped(base, (pid) => pid === SELF, OTHER)).toEqual([]);
    expect(claimStopped(join(root, 'none', 'owned.json'))).toEqual([]);
  });

  it('reads an inventory without processes as recording none', () => {
    const file = runInventory(base, STOPPED);
    writeFileSync(file, JSON.stringify({ dirs: [], databases: [] }), { mode: 0o600 });
    expect(readOwned(file).processes).toEqual([]);
    expect(claimStopped(base, () => true, SELF)).toHaveLength(0);
    expect(claimStopped(base, (pid) => pid !== STOPPED, SELF)).toHaveLength(1);
  });
});
