import type { ReactNode } from 'react';

/** Render backtick-quoted commands in normative copy as monospace text. */
export function monoCommands(text: string): ReactNode[] {
  return text.split('`').map((part, index) =>
    index % 2 === 1 ? <span className="mono" key={index}>{part}</span> : part,
  );
}
