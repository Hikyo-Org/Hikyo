import { randomBytes } from 'node:crypto';

import { run } from './containers.ts';
import type { ScratchServer } from './owned-inventory.ts';

/**
 * Empty scratch databases on the suite's PostgreSQL server, for restores that must not touch the instance's
 * own database. They are created and dropped with the server container's own `psql` (`docker exec`), named by
 * HIKYO_STORIES_POSTGRES_CONTAINER; the role and maintenance database come from the suite's DSN.
 */
const CONTAINER = 'HIKYO_STORIES_POSTGRES_CONTAINER';
const SAFE_NAME = /^[a-z0-9_]+$/;

/** 128 random bits: two runs on one server would have to draw the same suffix for their names to collide. */
export function scratchName(label: string, suffix = randomBytes(16).toString('hex')): string {
  const name = `${label}_${suffix}`;
  if (!SAFE_NAME.test(name)) throw new Error(`unsafe scratch database name ${JSON.stringify(name)}`);
  return name;
}

/** The database a DSN names, decoded as the Go driver decodes it. */
const databaseName = (dsn: string): string => decodeURIComponent(new URL(dsn).pathname.slice(1));

/** The server scratch databases are made on: the configured container and the suite DSN's host:port; `undefined` without a container. */
export function scratchServer(dsn: string): ScratchServer | undefined {
  const container = process.env[CONTAINER];
  return container === undefined || container === '' ? undefined : { container, server: new URL(dsn).host };
}

async function psql(dsn: string, sql: string, onSpawn?: (pid: number) => void): Promise<void> {
  const container = process.env[CONTAINER];
  if (container === undefined || container === '') throw new Error(`${CONTAINER} is not set`);
  const result = await run('docker', ['exec', container, 'psql', '-U', decodeURIComponent(new URL(dsn).username), '-d', databaseName(dsn),
    // VERBOSITY=verbose prefixes each error with its SQLSTATE, which the server never localizes.
    '-v', 'ON_ERROR_STOP=1', '-v', 'VERBOSITY=verbose', '-c', sql], onSpawn === undefined ? {} : { onSpawn });
  if (result.code !== 0) throw new Error(`psql in ${container} failed (exit ${String(result.code)}): ${result.stderr.trim()}`);
}

/**
 * Why scratch databases cannot be made here, or `undefined` when they can (the container answers `psql`). An unset
 * container is an `unset` assumption; a configured one that cannot answer is `unreachable`, a defect to report as blocked.
 */
export async function scratchUnavailable(dsn: string): Promise<{ unset: string } | { unreachable: string } | undefined> {
  if (process.env[CONTAINER] === undefined || process.env[CONTAINER] === '') {
    return { unset: `restores need scratch databases: set ${CONTAINER} to the suite's PostgreSQL container (README, Run)` };
  }
  return psql(dsn, 'SELECT 1').then(() => undefined, (error: unknown) => ({ unreachable: `${CONTAINER} is set but its psql failed: ${String(error)}` }));
}

/** The DSN of database `name` (from `scratchName`) beside the one `dsn` names. */
export function scratchDsn(dsn: string, name: string): string {
  if (!SAFE_NAME.test(name)) throw new Error(`unsafe scratch database name ${JSON.stringify(name)}`);
  const url = new URL(dsn);
  url.pathname = `/${name}`;
  return url.toString();
}

/** CREATE DATABASE refused because the name exists: that database belongs to whoever made it, never to this caller. */
export class ScratchNameTaken extends Error {}

/** Create the empty database `scratchDsn` named, beside the suite's. */
export async function createScratchDatabase(suiteDsn: string, scratch: string, onSpawn?: (pid: number) => void): Promise<void> {
  const name = databaseName(scratch);
  if (!SAFE_NAME.test(name)) throw new Error(`unsafe scratch database name ${JSON.stringify(name)}`);
  try {
    await psql(suiteDsn, `CREATE DATABASE ${name}`, onSpawn);
  } catch (error) {
    // 42P04 is duplicate_database; the message text around it follows the server's lc_messages.
    if (error instanceof Error && /\b42P04:/.test(error.message)) {
      throw new ScratchNameTaken(`scratch database ${name} already exists, so another run made it`, { cause: error });
    }
    throw error;
  }
}

/** Drop the database `name` that `createScratchDatabase` made beside the suite's, ending any session still connected to it. */
export async function dropScratchDatabase(suiteDsn: string, name: string): Promise<void> {
  if (!SAFE_NAME.test(name)) throw new Error(`unsafe scratch database name ${JSON.stringify(name)}`);
  await psql(suiteDsn, `DROP DATABASE IF EXISTS ${name} WITH (FORCE)`);
}
