import { createWriteStream, mkdirSync } from 'node:fs';
import { dirname } from 'node:path';
import type { Writable } from 'node:stream';

const TAIL_BYTES = 64 * 1024;

/**
 * serverLogName is one file per spawned server. The pairing peer reuses its
 * port every time it starts, and a port-only name would append a later peer's
 * output to an earlier one's with nothing marking the boundary. It keeps the
 * `server-*.log` shape CI uploads.
 */
export const serverLogName = (port: number, pid: number | undefined): string =>
  `server-${String(port)}-${String(pid ?? 'nopid')}.log`;

/**
 * captureOutput keeps the last 64 KiB of a server's output in memory and, as
 * far as the file system allows, appends all of it to `logPath`.
 *
 * The file is a diagnostic only. When it cannot be opened or written, `keep`
 * stops writing it and the in-memory tail keeps working; nothing here throws or
 * emits an unhandled `error` for a file problem. While the file stream applies
 * backpressure, chunks are dropped rather than queued, so slow storage cannot
 * grow memory or block the server's stdout; the file then says how much it lost.
 */
export function captureOutput(
  logPath: string,
  open: (path: string) => Writable = (path) => createWriteStream(path, { flags: 'a' }),
): {
  readonly keep: (chunk: Buffer) => void;
  readonly lastOutput: () => string;
  readonly logAvailable: () => boolean;
  /** Resolves once the file has flushed and closed, or was dropped after an error. */
  readonly close: () => Promise<void>;
} {
  const tail: Buffer[] = [];
  let tailBytes = 0;
  let file: Writable | undefined;
  let blocked = false;
  let dropped = 0;
  const marker = (): string => `[log truncated: ${String(dropped)} bytes dropped under backpressure]\n`;
  try {
    mkdirSync(dirname(logPath), { recursive: true });
    const stream = open(logPath);
    file = stream;
    stream.on('error', () => {
      stream.destroy();
      file = undefined;
    });
    stream.on('drain', () => {
      blocked = false;
      if (dropped > 0) {
        blocked = !stream.write(marker());
        dropped = 0;
      }
    });
  } catch {
    file = undefined;
  }
  return {
    keep: (chunk) => {
      if (file !== undefined) {
        if (blocked) {
          dropped += chunk.length;
        } else if (!file.write(chunk)) {
          blocked = true;
        }
      }
      tail.push(chunk);
      tailBytes += chunk.length;
      // Drop whole chunks only while they lie entirely beyond the limit; trim the one that straddles it.
      while (tailBytes > TAIL_BYTES) {
        const excess = tailBytes - TAIL_BYTES;
        const first = tail[0]!;
        if (first.length <= excess) {
          tail.shift();
        } else {
          tail[0] = first.subarray(excess);
        }
        tailBytes -= Math.min(first.length, excess);
      }
    },
    lastOutput: () => Buffer.concat(tail).subarray(-TAIL_BYTES).toString(),
    logAvailable: () => file !== undefined,
    close: () => {
      const stream = file;
      if (stream === undefined) return Promise.resolve();
      return new Promise((resolve) => {
        stream.once('close', () => resolve());
        if (dropped > 0) {
          stream.end(marker());
          dropped = 0;
        } else {
          stream.end();
        }
      });
    },
  };
}
