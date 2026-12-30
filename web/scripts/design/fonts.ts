// Preloaded (`node --import`) into the `openpencil export` process. The CLI
// would download the designs' font on every run; this registers the pinned
// files of the installed package instead and turns the online providers off,
// so a font that is not here fails the strict policy with or without network.
import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { dirname, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

const require = createRequire(import.meta.url);
const cli = createRequire(require.resolve('@open-pencil/cli/package.json'));
// The same module instance the CLI loads, or its font manager stays empty.
const core = dirname(cli.resolve('@open-pencil/core/package.json'));
export const { fontManager } = await import(pathToFileURL(resolve(core, 'dist/text/index.js')).href);

fontManager.setOnlineFontProviders({});
// One static file per weight the designs use: the exporter renders every weight
// of a variable font as 400. The last file registered for a face is its
// primary, so latin goes last.
for (const [style, weight] of [['Regular', 400], ['Medium', 500]] as const) {
  for (const subset of ['latin-ext', 'latin']) {
    const file = await readFile(require.resolve(`@fontsource/instrument-sans/files/instrument-sans-${subset}-${weight}-normal.woff2`));
    fontManager.markLoaded('Instrument Sans', style, file.buffer.slice(file.byteOffset, file.byteOffset + file.byteLength));
  }
}
