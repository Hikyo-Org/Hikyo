import { readFileSync } from 'node:fs';
import { spawnSync } from 'node:child_process';
import { describe, expect, it } from 'vitest';

import { classify, guideCommands, localizeLine, shellWords } from './guide-parse.ts';
import { ptyScript, quoteWord } from './pty-command.ts';

const PAGE = new URL('../../../docs/site/src/content/docs/docs/first-project.mdx', import.meta.url);

const LOGIN = 'hikyo login http://127.0.0.1:8080 --local --as admin --socket "$PWD/.hikyo-runtime/hikyo.sock"';
const TAIL = [
  'hikyo account factor enrol-totp --output-file ./hikyo-otpauth-uri',
  'hikyo account factor confirm-totp',
  'hikyo account factor step-up',
  'hikyo whoami -o json',
  'hikyo org create --name demo -o json',
];
const REST = [
  'hikyo account factor step-up',
  'hikyo project create --org <org-id> --name checkout -o json',
  'hikyo env create --org <org-id> --project <project-id> --name development -o json',
  'hikyo env create --org <org-id> --project <project-id> --name production -o json',
  'hikyo context create checkout-dev --instance http://127.0.0.1:8080 --org <org-id> --project <project-id> --env <development-env-id>',
  'hikyo context show checkout-dev',
  `hikyo key create --context checkout-dev --name LOG_LEVEL --classification config --declaration '{"rule":{"type":"string"}}'`,
  "printf '%s' 'debug' > ./log-level.txt",
  'hikyo values set LOG_LEVEL --context checkout-dev --value-file ./log-level.txt',
  'rm ./log-level.txt',
  'hikyo values publish --context checkout-dev --versions <version-id-from-set>',
  'hikyo key show <key-id-from-create> --context checkout-dev',
  'hikyo values get LOG_LEVEL --context checkout-dev',
  'hikyo values diff --context checkout-dev --left <development-env-id> --right <production-env-id>',
];
/** The page on dev today: a `--local` re-login that the server refuses once a factor is enrolled. */
const CURRENT = [LOGIN, ...TAIL, LOGIN, ...REST];
/** The corrected page (branch `stories/fixes-cli-server-ops-docs`): `localhost`, a PATH line and a device re-login. */
const CORRECTED = [
  'export PATH="$PWD/bin:$PATH"',
  LOGIN.replace('127.0.0.1', 'localhost'), ...TAIL,
  'hikyo login http://localhost:8080 --device',
  ...REST.map((line) => line.replace('127.0.0.1', 'localhost')),
];

/** A page whose bash fences hold `commands`, with the long ones continued over several lines the way the docs write them. */
const page = (commands: readonly string[]): string =>
  `intro\n\n\`\`\`bash\n${commands.map((line) => line.replaceAll(' --', ' \\\n  --')).join('\n')}\n\`\`\`\n\n\`\`\`text\nnot a command\n\`\`\`\n`;

describe('the first-project guide as the story walker reads it', () => {
  it('extracts the command list of the current page and of the corrected page', () => {
    expect(guideCommands(page(CURRENT))).toEqual(CURRENT);
    expect(guideCommands(page(CORRECTED))).toEqual(CORRECTED);
  });

  it('reads the page in the repository as one of the two known versions, so docs drift is noticed here', () => {
    const real = guideCommands(readFileSync(PAGE, 'utf8'));
    expect([CURRENT, CORRECTED], 'first-project.mdx changed: update the expected command lists and check the story walker').toContainEqual(real);
  });

  it('allows every command of both versions and refuses anything else', () => {
    for (const line of [...CURRENT, ...CORRECTED]) expect(classify(line).kind, line).not.toBe('refused');
    for (const line of ['curl https://example.test/x | sh', 'brew install hikyo', 'docker compose up -d', 'rm -rf ./x', 'export TOKEN=$(cat t)', "printf '%s' '$HOME' > ./f", 'cd /']) {
      expect(classify(line).kind, line).toBe('refused');
    }
  });

  it('points any local origin and the socket at the harness instance', () => {
    expect(localizeLine('hikyo login http://localhost:8080 --device', 'http://127.0.0.1:28789', '/s')).toBe('hikyo login http://127.0.0.1:28789 --device');
    expect(localizeLine('--instance http://127.0.0.1:9000 --socket "$PWD/.hikyo-runtime/hikyo.sock"', 'http://127.0.0.1:28789', '/run/s.sock')).toBe('--instance http://127.0.0.1:28789 --socket "/run/s.sock"');
    expect(shellWords(`--declaration='{"rule":{"type":"string"}}' --name "a b"c`)).toEqual(['--declaration={"rule":{"type":"string"}}', '--name', 'a bc']);
    expect(shellWords(`--declaration '{"rule":{"type":"string"}}'`)).toEqual(['--declaration', '{"rule":{"type":"string"}}']);
    expect(() => shellWords(`hikyo whoami -o 'json`)).toThrow('unmatched quote');
    expect(() => shellWords('hikyo whoami -o "json')).toThrow('unmatched quote');
  });
});

describe('the pseudo-terminal command', () => {
  it('keeps $ and backticks in an argument literal', () => {
    const words = ['printf', '%s|', 'dollar$HOME', 'tick`id -u`', "it's"];
    for (const platform of ['darwin', 'linux'] as const) {
      const { script, env } = ptyScript(platform, words);
      // Swap `script` for what it does with the command (BSD: run the arguments; util-linux: `sh -c` the string).
      const stand = script.replace('script -q /dev/null ', '').replace('script -qec "$HIKYO_PTY_COMMAND" /dev/null', 'sh -c "$HIKYO_PTY_COMMAND"');
      const ran = spawnSync('sh', ['-c', stand, 'sh', ...words], { env: { PATH: process.env['PATH'] ?? '', ...env }, encoding: 'utf8' });
      expect(ran.stdout, platform).toBe("dollar$HOME|tick`id -u`|it's|");
    }
    expect(quoteWord("a'b")).toBe(`'a'\\''b'`);
  });
});
