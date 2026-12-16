import { createWriteStream, mkdirSync } from 'node:fs';
import { dirname } from 'node:path';

const TAIL_BYTES = 64 * 1024;

/**
 * captureOutput keeps the last 64 KiB of a server's output in memory and, as
 * far as the file system allows, appends all of it to `logPath`.
 *
 * The file is a diagnostic only: when it cannot be opened or written, `keep`
 * stops writing it and the in-memory tail keeps working. Nothing here throws
 * or emits an unhandled `error` for a file problem.
 */
export function captureOutput(logPath: string): {
  readonly keep: (chunk: Buffer) => void;
  readonly lastOutput: () => string;
  readonly logAvailable: () => boolean;
  /** Resolves once the file has flushed and closed, or was dropped after an error. */
  readonly close: () => Promise<void>;
} {
  const tail: Buffer[] = [];
  let tailBytes = 0;
  let file: ReturnType<typeof createWriteStream> | undefined;
  try {
    mkdirSync(dirname(logPath), { recursive: true });
    file = createWriteStream(logPath, { flags: 'a' });
    file.on('error', () => {
      file?.destroy();
      file = undefined;
    });
  } catch {
    file = undefined;
  }
  return {
    keep: (chunk) => {
      file?.write(chunk);
      tail.push(chunk);
      tailBytes += chunk.length;
      while (tailBytes > TAIL_BYTES && tail.length > 1) {
        tailBytes -= tail[0]!.length;
        tail.shift();
      }
    },
    lastOutput: () => Buffer.concat(tail).subarray(-TAIL_BYTES).toString(),
    logAvailable: () => file !== undefined,
    close: () => {
      const open = file;
      return open === undefined
        ? Promise.resolve()
        : new Promise((resolve) => open.once('close', () => resolve()).end());
    },
  };
}
