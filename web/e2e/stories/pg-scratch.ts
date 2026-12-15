import { createHash, createHmac, pbkdf2Sync, randomBytes } from 'node:crypto';
import { connect, type Socket } from 'node:net';

/**
 * Empty scratch databases on the suite's PostgreSQL server, for restores that must not touch the instance's
 * own database. web/ has no PostgreSQL client, so this speaks just enough of the frontend/backend protocol:
 * startup, cleartext or SCRAM-SHA-256 authentication, and one simple query. The suite's DSN must name a role
 * that may create databases (the disposable container's superuser does).
 */

const int32 = (n: number): Buffer => { const b = Buffer.alloc(4); b.writeInt32BE(n); return b; };
const cstring = (s: string): Buffer => Buffer.from(`${s}\0`, 'utf8');

function message(type: string, ...parts: Buffer[]): Buffer {
  const body = Buffer.concat(parts);
  return Buffer.concat([Buffer.from(type, 'latin1'), int32(body.length + 4), body]);
}

async function* messages(socket: Socket): AsyncGenerator<{ type: string; body: Buffer }> {
  let pending = Buffer.alloc(0);
  for await (const chunk of socket) {
    const data: unknown = chunk;
    if (!Buffer.isBuffer(data)) throw new Error('PostgreSQL sent a non-binary chunk');
    pending = Buffer.concat([pending, data]);
    while (pending.length >= 5 && pending.length >= 1 + pending.readInt32BE(1)) {
      const end = 1 + pending.readInt32BE(1);
      yield { type: String.fromCharCode(pending.readUInt8(0)), body: pending.subarray(5, end) };
      pending = pending.subarray(end);
    }
  }
  throw new Error('PostgreSQL closed the connection');
}

/** The SCRAM-SHA-256 client-final message for the server-first message `serverFirst`. */
function scramFinal(password: string, clientFirstBare: string, nonce: string, serverFirst: string): string {
  const fields = new Map(serverFirst.split(',').map((field) => [field.slice(0, 1), field.slice(2)]));
  const combined = fields.get('r') ?? '';
  if (!combined.startsWith(nonce)) throw new Error('PostgreSQL answered SCRAM with a nonce that is not ours');
  const salted = pbkdf2Sync(password, Buffer.from(fields.get('s') ?? '', 'base64'), Number(fields.get('i')), 32, 'sha256');
  const clientKey = createHmac('sha256', salted).update('Client Key').digest();
  const withoutProof = `c=biws,r=${combined}`;
  const signature = createHmac('sha256', createHash('sha256').update(clientKey).digest())
    .update(`${clientFirstBare},${serverFirst},${withoutProof}`).digest();
  const proof = Buffer.from(clientKey.map((byte, i) => byte ^ (signature[i] ?? 0)));
  return `${withoutProof},p=${proof.toString('base64')}`;
}

/** Run one statement on the server `dsn` names (CREATE/DROP DATABASE cannot run inside a transaction, so no extended protocol). */
async function simpleQuery(dsn: string, sql: string): Promise<void> {
  const url = new URL(dsn);
  const user = decodeURIComponent(url.username);
  const password = decodeURIComponent(url.password);
  const socket = connect({ host: url.hostname.replace(/^\[(.*)\]$/, '$1'), port: Number(url.port || 5432) });
  try {
    const startup = Buffer.concat([int32(196608), cstring('user'), cstring(user), cstring('database'), cstring(url.pathname.slice(1) || user), Buffer.from([0])]);
    socket.write(Buffer.concat([int32(startup.length + 4), startup]));
    const nonce = randomBytes(18).toString('base64');
    const clientFirstBare = `n=,r=${nonce}`;
    let sent = false;
    for await (const { type, body } of messages(socket)) {
      if (type === 'E') {
        const text = body.toString('utf8').split('\0').find((field) => field.startsWith('M'))?.slice(1);
        throw new Error(`PostgreSQL refused ${sent ? 'the statement' : 'the connection'}: ${text ?? 'no message'}`);
      }
      if (type === 'R') {
        const code = body.readInt32BE(0);
        if (code === 3) socket.write(message('p', cstring(password)));
        else if (code === 10) {
          const first = Buffer.from(`n,,${clientFirstBare}`);
          socket.write(message('p', cstring('SCRAM-SHA-256'), int32(first.length), first));
        } else if (code === 11) socket.write(message('p', Buffer.from(scramFinal(password, clientFirstBare, nonce, body.subarray(4).toString('utf8')))));
        // 12 carries the server's signature; this throwaway local database does not verify it.
        else if (code !== 0 && code !== 12) throw new Error(`PostgreSQL asked for authentication method ${String(code)}, which this helper does not speak`);
      }
      if (type === 'Z') {
        if (sent) break;
        socket.write(message('Q', cstring(sql)));
        sent = true;
      }
    }
    socket.write(message('X'));
  } finally {
    socket.destroy();
  }
}

/** Create an empty database beside the one `dsn` names and return its DSN. */
export async function createScratchDatabase(dsn: string, label: string): Promise<string> {
  const name = `${label}_${randomBytes(4).toString('hex')}`;
  if (!/^[a-z][a-z0-9_]*$/.test(name)) throw new Error(`unsafe scratch database name ${name}`);
  await simpleQuery(dsn, `CREATE DATABASE ${name}`);
  const url = new URL(dsn);
  url.pathname = `/${name}`;
  return url.toString();
}

/** Drop a database `createScratchDatabase` made, ending any session still connected to it. */
export async function dropScratchDatabase(scratchDsn: string): Promise<void> {
  const name = new URL(scratchDsn).pathname.slice(1);
  if (!/^[a-z][a-z0-9_]*$/.test(name)) throw new Error(`unsafe scratch database name ${name}`);
  const maintenance = new URL(scratchDsn);
  maintenance.pathname = '/postgres';
  await simpleQuery(maintenance.toString(), `DROP DATABASE IF EXISTS ${name} WITH (FORCE)`);
}
