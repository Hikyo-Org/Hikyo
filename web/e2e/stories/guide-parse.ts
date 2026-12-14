/**
 * Pure reading of a documentation page for `helpers-guide.ts`: no instance, no browser, so a unit test can pin what a page asks for.
 *
 * Contract: every line of a ```bash fence is one command, in page order; a trailing `\` joins the next line; blank lines are skipped.
 * Only the kinds below are ever run, and only through argv or in-process file operations, never through a shell.
 */
export type GuideStep =
  | { kind: 'hikyo'; line: string }
  | { kind: 'path' }
  | { kind: 'cd'; dir: string }
  | { kind: 'write'; file: string; content: string }
  | { kind: 'remove'; file: string }
  | { kind: 'refused'; line: string };

export function guideCommands(source: string): string[] {
  return [...source.matchAll(/```bash\n([\s\S]*?)```/g)]
    .flatMap((block) => (block[1] ?? '').replace(/\s*\\\n\s*/g, ' ').split('\n'))
    .map((line) => line.trim())
    .filter((line) => line !== '');
}

const FILE = String.raw`(\.\/[A-Za-z0-9._-]+)`;

/** The allowlist: `hikyo ...`, `export PATH=...` (the harness runs the binary under test directly), `cd ./dir`, `printf '%s' 'text' > ./file` and `rm ./file`. */
export function classify(line: string): GuideStep {
  if (/^hikyo(\s|$)/.test(line)) return { kind: 'hikyo', line };
  if (/^export PATH=[^\s;&|`]*$/.test(line)) return { kind: 'path' };
  const cd = new RegExp(String.raw`^cd ${FILE}$`).exec(line);
  if (cd?.[1] !== undefined) return { kind: 'cd', dir: cd[1] };
  const write = new RegExp(String.raw`^printf '%s' '([^'$\`\\]*)' > ${FILE}$`).exec(line);
  if (write?.[1] !== undefined && write[2] !== undefined) return { kind: 'write', content: write[1], file: write[2] };
  const remove = new RegExp(String.raw`^rm ${FILE}$`).exec(line);
  if (remove?.[1] !== undefined) return { kind: 'remove', file: remove[1] };
  return { kind: 'refused', line };
}

/** Any local origin the page shows (127.0.0.1 or localhost, any port) is this run's instance; `$PWD/.hikyo-runtime/hikyo.sock` is its CLI socket. */
export function localizeLine(line: string, origin: string, socket: string): string {
  return line.replace(/http:\/\/(?:127\.0\.0\.1|localhost):\d+/g, origin).replaceAll('$PWD/.hikyo-runtime/hikyo.sock', socket);
}

/** Split a command line into words, honouring single and double quotes (no expansion, no redirection). An unmatched quote throws, as a shell would refuse the line. */
export function shellWords(line: string): string[] {
  const word = /(?:'([^']*)'|"([^"]*)"|[^\s'"]+)+/g;
  if (line.replace(word, '').trim() !== '') throw new Error(`unmatched quote in: ${line}`);
  const words: string[] = [];
  for (const match of line.matchAll(word)) {
    words.push([...match[0].matchAll(/'([^']*)'|"([^"]*)"|([^\s'"]+)/g)].map((part) => part[1] ?? part[2] ?? part[3] ?? '').join(''));
  }
  return words;
}
