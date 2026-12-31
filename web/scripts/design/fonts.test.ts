// @vitest-environment node
import { execFile } from 'node:child_process';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { promisify } from 'node:util';
import { pathToFileURL } from 'node:url';

import { afterAll, beforeAll, describe, expect, it } from 'vitest';

import { fontManager } from './fonts.ts';
import { findStringFontWeights } from './lib.ts';

const require = createRequire(import.meta.url);
const run = promisify(execFile);
const web = resolve(import.meta.dirname, '../..');
const PEN = join(web, 'design/hikyo.pen');

const packaged = async (weight: number) =>
  readFile(require.resolve(`@fontsource/instrument-sans/files/instrument-sans-latin-${weight}-normal.woff2`));

describe('design export fonts', () => {
  let dir = '';
  beforeAll(async () => {
    dir = await mkdtemp(join(tmpdir(), 'design-fonts-'));
  });
  afterAll(async () => {
    await rm(dir, { recursive: true, force: true });
  });

  /** Exports Button/Primary from an edited copy of the design. */
  async function render(name: string, edit: (pen: string) => string): Promise<Buffer> {
    const pen = join(dir, `${name}.pen`);
    const out = join(dir, `${name}.png`);
    await writeFile(pen, edit(await readFile(PEN, 'utf8')));
    await run(process.execPath, [
      '--import', pathToFileURL(join(web, 'scripts/design/fonts.ts')).href,
      join(web, 'node_modules/@open-pencil/cli/bin/openpencil.js'),
      'export', pen, '--node', 'btnPr', '-o', out, '--font-policy', 'strict',
    ]);
    return readFile(out);
  }

  it('registers a different pinned file for Regular and Medium', async () => {
    const regular = Buffer.from(fontManager.loadedData('Instrument Sans', 'Regular'));
    const medium = Buffer.from(fontManager.loadedData('Instrument Sans', 'Medium'));
    expect(regular.equals(await packaged(400))).toBe(true);
    expect(medium.equals(await packaged(500))).toBe(true);
    expect(regular.equals(medium)).toBe(false);
  });

  it('never asks an online provider for a font', () => {
    expect(fontManager.enabledOnlineFontProviders()).toEqual([]);
  });

  it('renders Medium differently from Regular', { timeout: 60_000 }, async () => {
    const medium = await render('medium', (pen) => pen);
    const regular = await render('regular', (pen) => pen.replaceAll('"fontWeight": 500', '"fontWeight": 400'));
    expect(medium.equals(regular)).toBe(false);
  });

  it('still fails on a font it does not have', { timeout: 60_000 }, async () => {
    await expect(render('absent', (pen) => pen.replaceAll('"Instrument Sans"', '"Absent Sans"'))).rejects.toThrow(
      /Font substitution/,
    );
  });

  it('refuses quoted weights in the design', async () => {
    for (const value of ['500', 'Medium', '$w']) {
      expect(findStringFontWeights(`{"fontWeight": "${value}"}`)).toEqual([value]);
    }
    expect(findStringFontWeights('{"children": [{"font\\u0057eight": "500"}]}')).toEqual(['500']);
    expect(findStringFontWeights(await readFile(PEN, 'utf8'))).toEqual([]);
  });
});
