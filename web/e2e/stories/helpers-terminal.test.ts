import { describe, expect, it } from 'vitest';
import { nextPrompt } from './helpers-terminal.ts';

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
