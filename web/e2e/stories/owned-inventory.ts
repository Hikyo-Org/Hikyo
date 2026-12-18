import { randomBytes } from 'node:crypto';
import { existsSync, readdirSync, readFileSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { basename, dirname, join } from 'node:path';
import { z } from 'zod';

/**
 * A file recording what a setup owns outside its worker: host directories and scratch databases. Each item is
 * recorded before it is made, so a setup interrupted before its cleanup leaves a record a later setup retires.
 * Every run writes its own file, keyed by its process id, so concurrent runs in one checkout never touch each
 * other's records; a run's file is replayed only once that process has stopped.
 */

/** The PostgreSQL server a scratch database lives on: the container whose `psql` made it and the DSN's host:port. */
export type ScratchServer = { container: string; server: string };
const zScratch = z.object({ container: z.string(), server: z.string(), name: z.string() });
export type ScratchRecord = z.infer<typeof zScratch>;

/** The earlier format recorded bare scratch DSNs; their container is unknown (''), so they never match a server and are kept. */
const zLegacyScratch = z.string().transform((dsn): ScratchRecord => {
  const url = new URL(dsn);
  return { container: '', server: url.host, name: decodeURIComponent(url.pathname.slice(1)) };
});
const zOwned = z.object({ dirs: z.array(z.string()), databases: z.array(zScratch.or(zLegacyScratch)) });
export type Owned = { dirs: string[]; databases: ScratchRecord[] };

/** This process's inventory: `<stem>-<pid>.json` beside the family's `base` path `<stem>.json`. */
export function runInventory(base: string, pid = process.pid): string {
  return join(dirname(base), `${basename(base, '.json')}-${String(pid)}.json`);
}

/** The process that wrote an inventory: the leading digits after `<stem>-`; undefined for the unkeyed earlier `<stem>.json`. */
function writerOf(stem: string, entry: string): number | undefined | false {
  if (entry === `${stem}.json`) return undefined;
  if (!entry.startsWith(`${stem}-`) || !entry.endsWith('.json')) return false;
  const pid = entry.slice(stem.length + 1, -'.json'.length).split('-')[0] ?? '';
  return /^\d+$/.test(pid) ? Number(pid) : false;
}

/** Signal 0 checks existence only; EPERM means the process exists under another user. */
function processAlive(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch (error) {
    return error instanceof Error && 'code' in error && error.code === 'EPERM';
  }
}

/**
 * Take over the inventories of runs that have stopped: each is renamed to `<stem>-<pid>-<random>.json` under this
 * process, so two runs never retire the same file and what this run cannot retire stays keyed to it for the next.
 * The unkeyed `<stem>.json` came from code that recorded no process and counts as stopped. This process's own
 * earlier files count too: whatever wrote them under this pid has ended.
 * shortcut: a reused pid makes a stopped run look alive, which keeps (never deletes) its records until that pid ends.
 */
export function claimStopped(base: string, alive: (pid: number) => boolean = processAlive, self = process.pid): string[] {
  const dir = dirname(base);
  const stem = basename(base, '.json');
  if (!existsSync(dir)) return [];
  return readdirSync(dir).flatMap((entry) => {
    const writer = writerOf(stem, entry);
    if (writer === false || (writer !== undefined && writer !== self && alive(writer))) return [];
    const claimed = join(dir, `${stem}-${String(self)}-${randomBytes(4).toString('hex')}.json`);
    try {
      renameSync(join(dir, entry), claimed);
    } catch (error) {
      // Another run claimed it first.
      if (error instanceof Error && 'code' in error && error.code === 'ENOENT') return [];
      throw error;
    }
    return [claimed];
  });
}

export function readOwned(file: string): Owned {
  if (!existsSync(file)) return { dirs: [], databases: [] };
  try {
    return zOwned.parse(JSON.parse(readFileSync(file, 'utf8')));
  } catch (error) {
    throw new Error(`${file} is not a readable ownership inventory; retire what it lists by hand and delete it`, { cause: error });
  }
}

/** Replace the inventory atomically: a private temporary file beside it, renamed over it once fully written. */
function writeOwned(file: string, owned: Owned): void {
  const temporary = `${file}.${randomBytes(4).toString('hex')}.tmp`;
  try {
    writeFileSync(temporary, JSON.stringify(owned), { mode: 0o600, flag: 'wx' });
    renameSync(temporary, file);
  } finally {
    rmSync(temporary, { force: true });
  }
}

/** Record one more item; call it before the item exists. */
export function own(file: string, add: (owned: Owned) => void): void {
  const owned = readOwned(file);
  add(owned);
  writeOwned(file, owned);
}

/**
 * Remove every recorded directory, and drop each recorded database that lives on `here` (the same container and
 * host:port). Records for another server, or for no server when `here` is undefined, are kept for the run that
 * has it; so is every record whose drop failed. The file goes once nothing is kept.
 */
export async function retireOwned(file: string, here: ScratchServer | undefined, drop: (name: string) => Promise<void>): Promise<{ kept: ScratchRecord[]; failures: unknown[] }> {
  const { dirs, databases } = readOwned(file);
  for (const dir of dirs) rmSync(dir, { recursive: true, force: true });
  const ours = (record: ScratchRecord) => here !== undefined && record.container === here.container && record.server === here.server;
  const kept = databases.filter((record) => !ours(record));
  const failures: unknown[] = [];
  const dropped = await Promise.all(databases.filter(ours).map((record) =>
    drop(record.name).then(() => undefined, (error: unknown) => ({ record, error }))));
  for (const failed of dropped) {
    if (failed === undefined) continue;
    kept.push(failed.record);
    failures.push(failed.error);
  }
  if (kept.length === 0) rmSync(file, { force: true });
  else writeOwned(file, { dirs: [], databases: kept });
  return { kept, failures };
}
