import { connect } from 'node:net';

import { startStoryInstance, stopInstance } from '../fixtures/instance.ts';
import { prepareLane, teardownLane } from './containers.ts';

/** The DSN `./scripts/ci/start-ci-postgres.sh` provides. */
const LOCAL_DSN = 'postgres://hikyo:hikyo@127.0.0.1:5432/hikyo_test?sslmode=disable';

function reachable(dsn: string): Promise<boolean> {
  const url = new URL(dsn);
  return new Promise((resolve) => {
    const socket = connect({ host: url.hostname.replace(/^\[(.*)\]$/, '$1'), port: Number(url.port || 5432) });
    socket.setTimeout(2000);
    socket.once('connect', () => { socket.destroy(); resolve(true); });
    socket.once('timeout', () => { socket.destroy(); resolve(false); });
    socket.once('error', () => resolve(false));
  });
}

/** Stories run on PostgreSQL, on a database no earlier run has bootstrapped. */
export default async function setup(): Promise<() => Promise<void>> {
  const dsn = process.env['HIKYO_STORIES_POSTGRES_DSN'] || LOCAL_DSN;
  if (!(await reachable(dsn))) {
    throw new Error(
      `PostgreSQL is unreachable at ${new URL(dsn).host}. Start the disposable one with ` +
        './scripts/ci/start-ci-postgres.sh, or set HIKYO_STORIES_POSTGRES_DSN to an empty database.',
    );
  }
  process.env['HIKYO_STORIES_POSTGRES_DSN'] = dsn;
  try {
    await startStoryInstance();
  } catch (error) {
    process.stderr.write('stories: setup failed. If the database was used by an earlier run, start a fresh one.\n');
    // A failed setup never reaches teardown; do not leave the server on the ports.
    try {
      await stopInstance();
    } catch (cleanupError) {
      throw new AggregateError([error, cleanupError], 'stories instance setup failed and cleanup also failed');
    }
    throw error;
  }
  try {
    await prepareLane();
  } catch (error) {
    try {
      await stopInstance();
    } finally {
      await teardownLane();
    }
    throw error;
  }
  return async () => {
    try {
      await stopInstance();
    } finally {
      await teardownLane();
    }
  };
}
