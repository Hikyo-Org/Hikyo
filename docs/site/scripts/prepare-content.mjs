import { mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const scriptDirectory = dirname(fileURLToPath(import.meta.url));
const siteRoot = resolve(scriptDirectory, '..');
let repositoryRoot = resolve(siteRoot, '../..');
const arguments_ = process.argv.slice(2);
let checkOnly = false;
let sourceRoot;
for (let index = 0; index < arguments_.length; index += 1) {
  const argument = arguments_[index];
  if (argument === '--check' && !checkOnly) {
    checkOnly = true;
  } else if (argument === '--source-root' && sourceRoot === undefined && arguments_[index + 1] && !arguments_[index + 1].startsWith('--')) {
    sourceRoot = arguments_[++index];
  } else {
    throw new Error('Usage: prepare-content.mjs [--check [--source-root PATH]]');
  }
}
if (sourceRoot !== undefined) {
  if (!checkOnly) throw new Error('--source-root requires read-only --check mode');
  repositoryRoot = resolve(sourceRoot);
}
const docsRoot = resolve(siteRoot, 'src/content/docs');

// Keep the first-use upgrade entrypoint identical to the reviewed source.
const upgradeScript = await readFile(resolve(repositoryRoot, 'install/upgrade-nightly.sh'));
if (!checkOnly) {
  await mkdir(resolve(siteRoot, 'public'), { recursive: true });
  await writeFile(resolve(siteRoot, 'public/upgrade-nightly.sh'), upgradeScript);
}

// Targets are .mdx, not .md: Astro only applies the Fumadocs `components`
// override (the overflow-scrolling table wrapper and the anchor-linked headings)
// when the page is MDX. A plain .md page renders bare `<table>`/`<h2 id>`, which
// is what broke horizontal table scrolling and copyable heading links on these
// generated policy pages.
const pages = [
  { source: 'SECURITY.md', target: 'security.mdx', title: 'Security policy', description: 'How to report a Hikyo vulnerability privately and how reports are handled.' },
  { source: 'SUPPORT.md', target: 'support.mdx', title: 'Support policy', description: 'Which Hikyo versions are supported and receive security fixes.' },
  { source: 'GOVERNANCE.md', target: 'governance.mdx', title: 'Governance', description: 'Who maintains Hikyo, how decisions are made and what authority each role holds.' },
  {
    source: 'docs/status/README.md',
    target: 'implementation-status.mdx',
    title: 'Implementation status',
    description: 'Current implementation status of Hikyo capabilities and obligations, with evidence.',
  },
  { source: 'TRADEMARK.md', target: 'trademark.mdx', title: 'Trademark policy', description: 'When you may use the Hikyo name and marks, and what needs permission.' },
  { source: 'CONTRIBUTING.md', target: 'contributing.mdx', title: 'Contributing', description: 'How to set up, sign, test and submit a contribution to Hikyo.' },
  {
    source: 'docs/release/signing.md',
    target: 'release/signing.mdx',
    title: 'Release signing ceremony',
    description: 'How stable Hikyo releases are signed, reviewed and published.',
  },
  {
    source: 'docs/release/online-signing.md',
    target: 'release/online-signing.mdx',
    title: 'Online stable release guide',
    description: 'Operator steps for preparing, reviewing and publishing a stable Hikyo release.',
  },
  {
    source: 'docs/release/apple-signing.md',
    target: 'release/apple-signing.mdx',
    title: 'Apple signing and notarization',
    description: 'Developer ID signing and notarization for Hikyo macOS artifacts.',
  },
  {
    source: 'docs/release/legacy-offline-signing.md',
    target: 'release/legacy-offline-signing.mdx',
    title: 'Legacy offline release reference',
    description: 'Historical reference for keyed and offline Hikyo release signing.',
  },
];

const siteLinks = new Map([
  ['1.0.0.md', 'https://github.com/Hikyo-Org/Hikyo/blob/main/docs/release/1.0.0.md'],
  ['scripts/dev/README.md', 'https://github.com/Hikyo-Org/Hikyo/blob/main/scripts/dev/README.md'],
  ['web/e2e/stories/README.md', 'https://github.com/Hikyo-Org/Hikyo/blob/main/web/e2e/stories/README.md'],
  ['online-signing.md', '/release/online-signing/'],
  ['online-signing.md#one-time-setup', '/release/online-signing/#one-time-setup'],
  ['online-signing.md#custody-and-recovery', '/release/online-signing/#custody-and-recovery'],
  ['apple-signing.md', '/release/apple-signing/'],
  ['apple-signing.md#one-time-credential-setup', '/release/apple-signing/#one-time-credential-setup'],
  ['apple-signing.md#desktop-app', '/release/apple-signing/#desktop-app'],
  ['../handoff/apple-signing.md', 'https://github.com/Hikyo-Org/Hikyo/blob/main/docs/handoff/apple-signing.md'],
  ['legacy-offline-signing.md', '/release/legacy-offline-signing/'],
  ['../adr/stable-workflow-signing.md', 'https://github.com/Hikyo-Org/Hikyo/blob/main/docs/adr/stable-workflow-signing.md'],
  ['../research/release-signing-ceremonies.md', 'https://github.com/Hikyo-Org/Hikyo/blob/main/docs/research/release-signing-ceremonies.md'],
  ['./CONTRIBUTING.md', '/contributing/'],
  ['./.agents/skills/hikyo-contributor-bootstrap/SKILL.md', 'https://github.com/Hikyo-Org/Hikyo/blob/main/.agents/skills/hikyo-contributor-bootstrap/SKILL.md'],
  ['./GOVERNANCE.md', '/governance/'],
  ['./GOVERNANCE.md#amendment-procedure', '/governance/#amendment-procedure'],
  ['./docs/status/README.md', '/implementation-status/'],
  ['./docs/status/README.md#obl-repository-transfer', '/implementation-status/#obl-repository-transfer'],
  ['./docs/adr/README.md', 'https://github.com/Hikyo-Org/Hikyo/blob/main/docs/adr/README.md'],
  ['./docs/development/ci.md', 'https://github.com/Hikyo-Org/Hikyo/blob/main/docs/development/ci.md'],
  ['docs/development/branching.md', 'https://github.com/Hikyo-Org/Hikyo/blob/main/docs/development/branching.md'],
  ['./docs/spec/README.md', 'https://github.com/Hikyo-Org/Hikyo/blob/main/docs/spec/README.md'],
  ['./docs/adr/oss-mechanics.md', 'https://github.com/Hikyo-Org/Hikyo/blob/main/docs/adr/oss-mechanics.md'],
  ['./docs/adr/hosted-service.md#the-honest-statement-documentation-requirement', 'https://github.com/Hikyo-Org/Hikyo/blob/main/docs/adr/hosted-service.md#the-honest-statement-documentation-requirement'],
  ['./docs/adr/hosted-service.md#acceptance-gates', 'https://github.com/Hikyo-Org/Hikyo/blob/main/docs/adr/hosted-service.md#acceptance-gates'],
  // dev, not main: a notice must be visible while it is open, before the next promotion.
  ['./docs/governance-notices.md', 'https://github.com/Hikyo-Org/Hikyo/blob/dev/docs/governance-notices.md'],
  [
    './docs/handoff/github-org-transfer.md',
    'https://github.com/Hikyo-Org/Hikyo/blob/main/docs/handoff/github-org-transfer.md',
  ],
  ['./SECURITY.md', '/security/'],
  ['./SUPPORT.md', '/support/'],
  ['./TRADEMARK.md', '/trademark/'],
]);

if (!checkOnly) {
  for (const page of pages) {
    await rm(resolve(docsRoot, page.target), { force: true });
    // Remove the pre-.mdx artifact too so a stale local .md never collides with
    // the .mdx page for the same slug.
    await rm(resolve(docsRoot, page.target.replace(/\.mdx$/, '.md')), { force: true });
  }
  await rm(resolve(docsRoot, 'policies'), { recursive: true, force: true });
  await rm(resolve(docsRoot, 'license.md'), { force: true });
  await rm(resolve(docsRoot, 'docs/cli-help.md'), { force: true });
  await mkdir(resolve(docsRoot, 'release'), { recursive: true });
}

for (const page of pages) {
  const source = await readFile(resolve(repositoryRoot, page.source), 'utf8');
  let body = source.replace(/^# .+\n+/, '');
  for (const [repositoryLink, siteLink] of siteLinks) {
    body = body.replaceAll(`(${repositoryLink})`, `(${siteLink})`);
  }
  // MDX parses HTML comments as JSX and chokes on them; the generated status
  // page carries a "do not edit" note that is only meaningful on the repo source.
  // Strip to a fixpoint: a single pass can leave a fresh `<!-- -->` behind when
  // comment markers overlap, which CodeQL flags as incomplete multi-character
  // sanitization.
  let beforeStrip;
  do {
    beforeStrip = body;
    body = body.replace(/<!--[\s\S]*?-->\n?/g, '');
  } while (body !== beforeStrip);
  // A leftover `<!--` is an unterminated/malformed comment the loop cannot
  // remove; fail loud rather than ship MDX the build would choke on later.
  if (body.includes('<!--')) {
    throw new Error(`${page.source}: unterminated HTML comment (<!--) after stripping`);
  }
  // Fail the build if any repo-relative Markdown link survived the rewrite above.
  // siteLinks is hand-maintained; without this guard a new relative link ships
  // as a 404 on the site (as ./docs/adr/oss-mechanics.md once did). Flag every
  // inline-link destination that is not absolute: this catches bare-relative
  // links like `online-signing.md` too, not only `./`/`../` forms.
  const unrewritten = [...body.matchAll(/\]\(([^)]+)\)/g)]
    .map((match) => match[1])
    .filter((destination) => !/^(?:https?:|mailto:|#|\/)/.test(destination));
  if (unrewritten.length > 0) {
    throw new Error(
      `${page.source}: relative links have no site mapping in prepare-content.mjs: ${unrewritten.join(', ')}`,
    );
  }
  if (checkOnly) continue;
  const destination = resolve(docsRoot, page.target);
  await mkdir(dirname(destination), { recursive: true });
  await writeFile(
    destination,
    `---\ntitle: ${page.title}\ndescription: ${page.description}\neditUrl: https://github.com/Hikyo-Org/Hikyo/edit/main/${page.source}\n---\n\n${body}`,
  );
}

const license = await readFile(resolve(repositoryRoot, 'LICENSE'), 'utf8');
if (!checkOnly) await writeFile(
  resolve(docsRoot, 'license.md'),
  `---\ntitle: Mozilla Public License 2.0\ndescription: The full text of the Mozilla Public License 2.0 that covers Hikyo.\neditUrl: https://github.com/Hikyo-Org/Hikyo/edit/main/LICENSE\n---\n\n\`\`\`text\n${license}\`\`\`\n`,
);

// The CLI help snapshot is the exact `hikyo help` output the CLI tests pin, so
// the page cannot drift from the shipped binary.
const cliHelp = await readFile(resolve(repositoryRoot, 'internal/cli/testdata/help.txt'), 'utf8');
if (!checkOnly) await mkdir(resolve(docsRoot, 'docs'), { recursive: true });
if (!checkOnly) await writeFile(
  resolve(docsRoot, 'docs/cli-help.md'),
  `---\ntitle: CLI help\ndescription: The exact hikyo help output for this release.\neditUrl: https://github.com/Hikyo-Org/Hikyo/edit/main/internal/cli/verbs.go\n---\n\n\`\`\`text\n${cliHelp}\`\`\`\n`,
);
