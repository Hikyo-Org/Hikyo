import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { describe, expect, it } from 'vitest';

import { repoRoot } from './containers.ts';

/** What #1809 found missing from the install docs for US-EVAL-02/AC1 (installation.mdx), as a list of the items still missing. */
function installDocsGaps(): string[] {
  const docs = readFileSync(join(repoRoot, 'docs/site/src/content/docs/docs/installation.mdx'), 'utf8');
  const readme = readFileSync(join(repoRoot, 'README.md'), 'utf8');
  const wanted: Array<[string, boolean]> = [
    ['install.sh with its prerequisites (curl, jq, cosign)', /install\.sh[^]*?\bcurl\b[^]*?\bjq\b[^]*?\bcosign\b/.test(docs)],
    ['the size install.sh downloads', /install\.sh[^]*?about \d+ ?MB/.test(docs)],
    ['a Cosign command with the release workflow signer identity',
      /cosign verify-blob[^]*?--certificate-identity https:\/\/github\.com\/Hikyo-Org\/Hikyo\/\.github\/workflows\/release\.yml/.test(docs)],
    ['the standalone hikyo-release-verifier binaries', /hikyo-release-verifier_/.test(docs)],
    ['no Homebrew cask that the tap does not publish (hikyo@nightly)', !/hikyo@nightly/.test(docs + readme)],
  ];
  return wanted.filter(([, present]) => !present).map(([item]) => item);
}

describe('US-EVAL-02/AC1 install docs', () => {
  it('documents an install and verification path without a source build', () => {
    expect(installDocsGaps()).toEqual([]);
  });
});
