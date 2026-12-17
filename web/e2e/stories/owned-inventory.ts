import { randomBytes } from 'node:crypto';
import { existsSync, readFileSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { z } from 'zod';

/**
 * A file recording what a setup owns outside its worker: host directories and scratch databases. Each item is
 * recorded before it is made, so a setup interrupted before its cleanup leaves a record the next setup retires.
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
