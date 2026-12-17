import { randomBytes } from 'node:crypto';

import { run } from './containers.ts';

/**
 * Empty scratch databases on the suite's PostgreSQL server, for restores that must not touch the instance's
 * own database. They are created and dropped with the server container's own `psql` (`docker exec`), named by
 * HIKYO_STORIES_POSTGRES_CONTAINER; the role and maintenance database come from the suite's DSN.
 */
const CONTAINER = 'HIKYO_STORIES_POSTGRES_CONTAINER';
const SAFE_NAME = /^[a-z0-9_]+$/;

export function scratchName(label: string, suffix = randomBytes(4).toString('hex')): string {
  const name = `${label}_${suffix}`;
  if (!SAFE_NAME.test(name)) throw new Error(`unsafe scratch database name ${JSON.stringify(name)}`);
  return name;
}

async function psql(dsn: string, sql: string): Promise<void> {
  const container = process.env[CONTAINER];
  if (container === undefined || container === '') throw new Error(`${CONTAINER} is not set`);
  const url = new URL(dsn);
  const result = await run('docker', ['exec', container, 'psql', '-U', decodeURIComponent(url.username), '-d', url.pathname.slice(1),
    '-v', 'ON_ERROR_STOP=1', '-c', sql]);
  if (result.code !== 0) throw new Error(`psql in ${container} failed (exit ${String(result.code)}): ${result.stderr.trim()}`);
}

/** Why scratch databases cannot be made here, or `undefined` when they can (the container answers `psql`). */
export async function scratchUnavailable(dsn: string): Promise<string | undefined> {
  if (process.env[CONTAINER] === undefined || process.env[CONTAINER] === '') {
    return `restores need scratch databases: set ${CONTAINER} to the suite's PostgreSQL container (README, Run)`;
  }
  return psql(dsn, 'SELECT 1').then(() => undefined, (error: unknown) => String(error));
}

/** The DSN of database `name` (from `scratchName`) beside the one `dsn` names. */
export function scratchDsn(dsn: string, name: string): string {
  if (!SAFE_NAME.test(name)) throw new Error(`unsafe scratch database name ${JSON.stringify(name)}`);
  const url = new URL(dsn);
  url.pathname = `/${name}`;
  return url.toString();
}

/** Create the empty database `scratchDsn` named, beside the suite's. */
export async function createScratchDatabase(suiteDsn: string, scratch: string): Promise<void> {
  const name = new URL(scratch).pathname.slice(1);
  if (!SAFE_NAME.test(name)) throw new Error(`unsafe scratch database name ${JSON.stringify(name)}`);
  await psql(suiteDsn, `CREATE DATABASE ${name}`);
}

/** Drop a database `createScratchDatabase` made, ending any session still connected to it. */
export async function dropScratchDatabase(suiteDsn: string, scratchDsn: string): Promise<void> {
  const name = new URL(scratchDsn).pathname.slice(1);
  if (!SAFE_NAME.test(name)) throw new Error(`unsafe scratch database name ${JSON.stringify(name)}`);
  await psql(suiteDsn, `DROP DATABASE IF EXISTS ${name} WITH (FORCE)`);
}
