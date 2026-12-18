import { spawn } from 'node:child_process';

import { describe, expect, it } from 'vitest';
import { drive, nextPrompt } from './helpers-terminal.ts';

describe('nextPrompt', () => {
  it('answers the prompt that appears first, whatever the list order', () => {
    const pending = [{ when: 'Code:' }, { when: 'Continue?' }];
    expect(nextPrompt('Continue? [y/N] Code:', pending)).toBe(1);
    expect(nextPrompt('Code: then Continue?', pending)).toBe(0);
  });

  it('returns -1 until a prompt has appeared', () => {
    expect(nextPrompt('starting...', [{ when: 'Code:' }])).toBe(-1);
  });
});

describe('drive', () => {
  it('rejects a failed answer only after the whole process group has closed', async () => {
    // The outer shell exits at once while a background child still holds stdout: the case that must not reject early.
    const child = spawn('sh', ['-c', 'echo "Code:"; (sleep 30; echo late) & exit 0'], { stdio: ['pipe', 'pipe', 'pipe'], detached: true });
    let closed = false;
    child.once('close', () => { closed = true; });
    const run = drive(child, [{ when: 'Code:', send: () => new Promise((_, reject) => { setTimeout(() => { reject(new Error('no code')); }, 200); }) }], 10_000, 'probe');
    await expect(run).rejects.toThrow('no code');
    expect(closed).toBe(true);
  });
});
