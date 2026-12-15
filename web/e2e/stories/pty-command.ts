/** Single-quote one word for a POSIX shell: nothing inside it is expanded. */
export const quoteWord = (word: string): string => `'${word.replaceAll("'", "'\\''")}'`;

/**
 * The shell script and environment that run `words` on a pseudo-terminal, for `sh -c script sh ...words`.
 * Neither form lets a shell expand `$` or backticks in an argument: BSD `script` takes the words as arguments
 * (`"$@"`), and util-linux `script -c` takes one command string, which travels in the environment and is quoted
 * word by word, so the outer shell never parses it.
 */
export function ptyScript(platform: NodeJS.Platform, words: readonly string[]): { script: string; env: Record<string, string> } {
  if (platform === 'darwin') return { script: 'script -q /dev/null "$@"', env: {} };
  return { script: 'script -qec "$HIKYO_PTY_COMMAND" /dev/null', env: { HIKYO_PTY_COMMAND: words.map(quoteWord).join(' ') } };
}
