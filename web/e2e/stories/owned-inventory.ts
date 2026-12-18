import { randomBytes } from 'node:crypto';
import { existsSync, readdirSync, readFileSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { basename, dirname, join } from 'node:path';
import { z } from 'zod';

/**
 * A file recording what a setup owns outside its worker: host directories, scratch databases and the processes it
 * started. Each directory and database is recorded before it is made, and each process as soon as it is spawned,
 * so a setup interrupted before its cleanup leaves a record a later setup retires. Every run writes its own file,
 * keyed by its process id, so concurrent runs in one checkout never touch each other's records; a run's file is
 * replayed only once that process and every process it recorded have stopped (a server or a database create the
 * worker started can outlive it).
 */

/** The PostgreSQL server a scratch database lives on: the container whose `psql` made it and the DSN's host:port. */
export type ScratchServer = { container: string; server: string };
/**
 * `confirmed` is set once the database's CREATE succeeded. A record is written before the CREATE, so an unconfirmed
 * one may name a database this run never made (its name was taken) or one whose create never finished; absent in
 * earlier formats, it reads as unconfirmed.
 */
const zScratch = z.object({ container: z.string(), server: z.string(), name: z.string(), confirmed: z.boolean().default(false) });
export type ScratchRecord = z.infer<typeof zScratch>;

/** The earlier format recorded bare scratch DSNs; their container is unknown (''), so they never match a server and are kept. */
const zLegacyScratch = z.string().transform((dsn): ScratchRecord => {
  const url = new URL(dsn);
  return { container: '', server: url.host, name: decodeURIComponent(url.pathname.slice(1)), confirmed: false };
});
const zOwned = z.object({
  dirs: z.array(z.string()), databases: z.array(zScratch.or(zLegacyScratch)),
  /** Absent in the earlier formats, which recorded no processes. */
  processes: z.array(z.number().int().positive()).default([]),
});
export type Owned = { dirs: string[]; databases: ScratchRecord[]; processes: number[] };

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

/** Whether a process an inventory records is still running; an unreadable file is left for `retireOwned` to report. */
function recordsLiveProcess(file: string, alive: (pid: number) => boolean): boolean {
  try {
    return readOwned(file).processes.some(alive);
  } catch {
    return false;
  }
}

/**
 * Take over the inventories of runs that have stopped: each is renamed to `<stem>-<pid>-<random>.json` under this
 * process, so two runs never retire the same file and what this run cannot retire stays keyed to it for the next.
 * A run has stopped once its writer and every process it recorded have exited. The unkeyed `<stem>.json` came from
 * code that recorded no process and counts as stopped. This process's own earlier files count too: whatever wrote
 * them under this pid has ended.
 * shortcut: a reused pid makes a stopped run look alive, which keeps (never deletes) its records until that pid ends.
 * shortcut: a database create is tracked by its `docker exec` client; if only that client is killed, the server-side
 * create can still finish after a successor's no-op drop, leaving an unrecorded database for the suite container's removal.
 */
export function claimStopped(base: string, alive: (pid: number) => boolean = processAlive, self = process.pid): string[] {
  const dir = dirname(base);
  const stem = basename(base, '.json');
  if (!existsSync(dir)) return [];
  return readdirSync(dir).flatMap((entry) => {
    const writer = writerOf(stem, entry);
    if (writer === false || (writer !== undefined && writer !== self && alive(writer))) return [];
    if (recordsLiveProcess(join(dir, entry), alive)) return [];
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
  if (!existsSync(file)) return { dirs: [], databases: [], processes: [] };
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

/** What the retiring process itself knows about a database name: it made it, or found the name already taken. */
export type Settled = 'made' | 'taken' | undefined;

/**
 * Remove every recorded directory, and drop each recorded database that lives on `here` (the same container and
 * host:port) and is known to be the recorder's: confirmed, or `settle` says this process made it. One `settle`
 * says was taken is forgotten without a drop. Any other unconfirmed record is kept, never dropped: its name may
 * belong to another run, so it waits for manual recovery. Records for another server, or for no server when
 * `here` is undefined, are kept for the run that has it; so is every record whose drop failed. The file goes once
 * nothing is kept.
 */
export async function retireOwned(
  file: string, here: ScratchServer | undefined, drop: (name: string) => Promise<void>, settle: (name: string) => Settled = () => undefined,
): Promise<{ kept: ScratchRecord[]; failures: unknown[] }> {
  const { dirs, databases } = readOwned(file);
  for (const dir of dirs) rmSync(dir, { recursive: true, force: true });
  const onHere = (record: ScratchRecord) => here !== undefined && record.container === here.container && record.server === here.server;
  const ours = (record: ScratchRecord) => onHere(record) && (record.confirmed || settle(record.name) === 'made');
  const forgotten = (record: ScratchRecord) => onHere(record) && !ours(record) && settle(record.name) === 'taken';
  const kept = databases.filter((record) => !ours(record) && !forgotten(record));
  const failures: unknown[] = [];
  const dropped = await Promise.all(databases.filter(ours).map((record) =>
    drop(record.name).then(() => undefined, (error: unknown) => ({ record, error }))));
  for (const failed of dropped) {
    if (failed === undefined) continue;
    kept.push(failed.record);
    failures.push(failed.error);
  }
  if (kept.length === 0) rmSync(file, { force: true });
  else writeOwned(file, { dirs: [], databases: kept, processes: [] });
  return { kept, failures };
}
