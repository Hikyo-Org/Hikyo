import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { claimStopped, own, readOwned, retireOwned, runInventory } from './owned-inventory.ts';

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
    own(file, (owned) => owned.databases.push({ ...here, name: 'ops04_x_00' }));
    expect(readOwned(file)).toEqual({ dirs: ['/tmp/a'], databases: [{ ...here, name: 'ops04_x_00' }] });
    expect(statSync(file).mode & 0o777).toBe(0o600);
    expect(readdirSync(root)).toEqual(['owned.json']);
  });

  it('drops only the databases of this server, always removes directories, and keeps the rest', async () => {
    const dir = join(root, 'host');
    mkdirSync(dir);
    own(file, (owned) => owned.dirs.push(dir));
    own(file, (owned) => owned.databases.push({ ...here, name: 'mine' }, { container: 'pg-b', server: 'localhost:5432', name: 'other_container' },
      { container: 'pg-a', server: 'localhost:6543', name: 'other_port' }));
    const dropped: string[] = [];
    const result = await retireOwned(file, here, (name) => Promise.resolve(void dropped.push(name)));
    expect(dropped).toEqual(['mine']);
    expect(existsSync(dir)).toBe(false);
    expect(result.failures).toEqual([]);
    expect(result.kept.map((record) => record.name)).toEqual(['other_container', 'other_port']);
    expect(readOwned(file)).toEqual({ dirs: [], databases: result.kept });
  });

  it('keeps every database, without dropping any, when no server is configured', async () => {
    own(file, (owned) => owned.databases.push({ ...here, name: 'mine' }));
    const result = await retireOwned(file, undefined, () => Promise.reject(new Error('must not drop')));
    expect(result).toEqual({ kept: [{ ...here, name: 'mine' }], failures: [] });
    expect(readOwned(file).databases).toEqual(result.kept);
  });

  it('keeps the record of a drop that failed and reports the failure', async () => {
    own(file, (owned) => owned.databases.push({ ...here, name: 'stuck' }, { ...here, name: 'gone' }));
    const result = await retireOwned(file, here, (name) => name === 'stuck' ? Promise.reject(new Error('psql failed')) : Promise.resolve());
    expect(result.kept.map((record) => record.name)).toEqual(['stuck']);
    expect(result.failures).toHaveLength(1);
    expect(readOwned(file).databases.map((record) => record.name)).toEqual(['stuck']);
  });

  it('deletes the file once nothing is kept', async () => {
    own(file, (owned) => owned.databases.push({ ...here, name: 'mine' }));
    await retireOwned(file, here, () => Promise.resolve());
    expect(existsSync(file)).toBe(false);
  });

  it('reads the earlier format, retiring its directories and keeping its databases as bound to no known container', async () => {
    const dir = join(root, 'old-host');
    mkdirSync(dir);
    writeFileSync(file, JSON.stringify({ dirs: [dir], databases: ['postgres://u:secret@db.local:5433/ops04_old_01?sslmode=disable'] }));
    const result = await retireOwned(file, here, () => Promise.reject(new Error('must not drop')));
    expect(existsSync(dir)).toBe(false);
    expect(result.kept).toEqual([{ container: '', server: 'db.local:5433', name: 'ops04_old_01' }]);
    expect(readFileSync(file, 'utf8')).not.toContain('secret');
  });

  it('names the file when it cannot be read', () => {
    writeFileSync(file, '{"dirs": [');
    expect(() => readOwned(file)).toThrow(file);
  });
});

describe('per-run inventories', () => {
  let root = '';
  let base = '';
  const alive = (pid: number) => pid === 4242;
  beforeEach(() => {
    root = mkdtempSync(join(tmpdir(), 'owned-runs-'));
    base = join(root, 'owned.json');
  });
  afterEach(() => rmSync(root, { recursive: true, force: true }));
  const record = (file: string, dir: string) => own(file, (owned) => owned.dirs.push(dir));

  it('claims the files of stopped runs and of the unkeyed earlier format, and leaves a live run alone', () => {
    record(runInventory(base, 4242), '/live');
    record(runInventory(base, 7), '/stopped');
    record(base, '/legacy');
    writeFileSync(join(root, 'owned-other.json'), '{}');
    const claimed = claimStopped(base, alive);
    expect(claimed.map((file) => readOwned(file).dirs[0]).sort()).toEqual(['/legacy', '/stopped']);
    for (const file of claimed) expect(file).toMatch(new RegExp(`owned-${String(process.pid)}-[0-9a-f]{8}\\.json$`));
    expect(readOwned(runInventory(base, 4242)).dirs).toEqual(['/live']);
    expect(existsSync(join(root, 'owned-other.json'))).toBe(true);
  });

  it('treats files this process wrote earlier as stopped, and keeps a claimed file keyed to this process', () => {
    record(runInventory(base), '/mine');
    const [claimed] = claimStopped(base, () => true);
    expect(claimed === undefined ? [] : readOwned(claimed).dirs).toEqual(['/mine']);
    // While this process lives, another run (pid 9999) sees the claimed file as live and leaves it.
    expect(claimStopped(base, (pid) => pid === process.pid, 9999)).toEqual([]);
    expect(claimStopped(join(root, 'none', 'owned.json'))).toEqual([]);
  });
});
