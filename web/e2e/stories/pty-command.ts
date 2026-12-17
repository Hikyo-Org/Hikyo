/**
 * Rebuilds `"$@"` from `HIKYO_PTY_ARGC` and `HIKYO_PTY_ARG_<i>`. `eval` only ever sees
 * `set -- "$@" "${HIKYO_PTY_ARG_<n>}"` with `n` the loop counter, so no argument is parsed as shell text.
 */
const REBUILD_ARGS = String.raw`set --; i=0; while [ "$i" -lt "$HIKYO_PTY_ARGC" ]; do eval "set -- \"\$@\" \"\${HIKYO_PTY_ARG_$i}\""; i=$((i + 1)); done`;

/**
 * The shell script that runs the words from {@link ptyArguments} on a pseudo-terminal. It is constant per platform:
 * the words travel only in the environment. BSD `script` takes the command as arguments; util-linux `script -c`
 * takes one command string, run by `/bin/sh`, which rebuilds the arguments itself.
 */
export function ptyScript(platform: NodeJS.Platform): string {
  if (platform === 'darwin') return `${REBUILD_ARGS}; script -q /dev/null "$@"`;
  return `script -qec '${REBUILD_ARGS}; exec "$@"' /dev/null`;
}

/** The environment that carries `words` to {@link ptyScript}, one variable per word. */
export function ptyArguments(words: readonly string[]): Record<string, string> {
  return Object.fromEntries([['HIKYO_PTY_ARGC', String(words.length)], ...words.map((word, i) => [`HIKYO_PTY_ARG_${String(i)}`, word])]);
}
