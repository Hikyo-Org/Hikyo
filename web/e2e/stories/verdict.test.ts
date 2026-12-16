import { describe, expect, it } from 'vitest';

import { BlockedError, gapFixedMessage, gapOutcome, marksNotReached, settleGap, verdictOf } from './verdict.ts';

describe('gapOutcome', () => {
  it('takes an error naming the gap for the open gap', () => {
    expect(gapOutcome(1234, { error: new Error('known gap #1234: the row is missing') })).toBe('gap-open');
  });
  it('rethrows an error naming another issue', () => {
    expect(gapOutcome(1234, { error: new Error('known gap #12345: another issue') })).toBe('rethrow');
    expect(gapOutcome(1234, { error: new Error('known gap #999') })).toBe('rethrow');
  });
  it('rethrows any other error, including a non-Error value', () => {
    expect(gapOutcome(1234, { error: new Error('setup broke') })).toBe('rethrow');
    expect(gapOutcome(1234, { error: undefined })).toBe('rethrow');
  });
  it('reports a body that completes as a fixed gap', () => {
    expect(gapOutcome(1234, undefined)).toBe('gap-fixed');
    expect(gapFixedMessage('US-DEV-99/AC1', 1234)).toBe('gap-fixed: known gap #1234 now passes; flip US-DEV-99/AC1 to auto and close #1234');
  });
});

describe('settleGap', () => {
  const ctx = (skipping = false) => {
    const notes: string[] = [];
    return { notes, skipping: () => skipping, note: (type: string, description: string) => { notes.push(`${type} ${description}`); } };
  };
  it('records an error naming the gap as the open gap', async () => {
    const c = ctx();
    await settleGap('US-DEV-99/AC1', 1234, () => { throw new Error('known gap #1234: missing'); }, c);
    expect(c.notes).toEqual(['gap-open #1234']);
  });
  it('fails a known gap whose body completes', async () => {
    await expect(settleGap('US-DEV-99/AC1', 1234, () => undefined, ctx())).rejects.toThrow(/^gap-fixed: known gap #1234/);
  });
  it('keeps a blocked criterion blocked even when its reason names the gap', async () => {
    const c = ctx();
    await expect(settleGap('US-DEV-99/AC1', 1234, () => { throw new BlockedError('blocked: blocked by known gap #1234'); }, c)).rejects.toBeInstanceOf(BlockedError);
    expect(c.notes).toEqual([]);
  });
  it('keeps a skip a skip even when its reason names the gap', async () => {
    const c = ctx(true);
    const skip = new Error('known gap #1234');
    await expect(settleGap('US-DEV-99/AC1', 1234, () => { throw skip; }, c)).rejects.toBe(skip);
    expect(c.notes).toEqual([]);
  });
  it('runs an auto criterion unchanged', async () => {
    const boom = new Error('boom');
    await expect(settleGap('US-DEV-99/AC1', undefined, () => { throw boom; }, ctx())).rejects.toBe(boom);
  });
});

describe('marksNotReached', () => {
  it('marks a critical criterion that failed or timed out, in its body or its hooks', () => {
    expect(marksNotReached(true, 'failed')).toBe(true);
    expect(marksNotReached(true, 'timedOut')).toBe(true);
    expect(marksNotReached(true, 'interrupted')).toBe(true);
  });
  it('leaves passes (an open gap passes), skips and non-critical criteria alone', () => {
    expect(marksNotReached(true, 'passed')).toBe(false);
    expect(marksNotReached(true, 'skipped')).toBe(false);
    expect(marksNotReached(false, 'failed')).toBe(false);
  });
});

describe('verdictOf', () => {
  const gap = { type: 'known-gap', description: '#1234' };
  const cases: [string, Parameters<typeof verdictOf>[0], ReturnType<typeof verdictOf>][] = [
    ['an auto pass', { status: 'passed', annotations: [], errors: [] }, { verdict: 'passed' }],
    ['an auto failure', { status: 'failed', annotations: [], errors: ['Error: boom'] }, { verdict: 'failed' }],
    ['an open gap', { status: 'passed', annotations: [gap, { type: 'gap-open', description: '#1234' }], errors: [] }, { verdict: 'gap-open', detail: '#1234' }],
    ['a fixed gap', { status: 'failed', annotations: [gap], errors: ['Error: gap-fixed: known gap #1234 now passes'] }, { verdict: 'gap-fixed', detail: 'flip to auto and close #1234' }],
    ['an open gap whose hook failed', { status: 'failed', annotations: [gap, { type: 'gap-open', description: '#1234' }], errors: ['Error: afterEach broke'] }, { verdict: 'failed', detail: 'not the known gap #1234' }],
    ['a gap that timed out', { status: 'timedOut', annotations: [gap], errors: [] }, { verdict: 'failed', detail: 'not the known gap #1234' }],
    ['an unmet assumption', { status: 'skipped', annotations: [{ type: 'assumption-unmet', description: 'lane off' }], errors: [] }, { verdict: 'assumption-unmet', detail: 'lane off' }],
    ['a blocked check', { status: 'failed', annotations: [{ type: 'blocked', description: 'no Docker' }], errors: [] }, { verdict: 'blocked', detail: 'no Docker' }],
    ['a criterion after a failed critical one', { status: 'skipped', annotations: [{ type: 'not-reached', description: 'US-X-01/AC1 failed' }], errors: [] }, { verdict: 'not-reached', detail: 'US-X-01/AC1 failed' }],
    ['a criterion that never ran', { status: undefined, annotations: [], errors: [] }, { verdict: 'not-reached', detail: 'did not run' }],
  ];
  it.each(cases)('maps %s', (_name, run, expected) => {
    expect(verdictOf(run)).toEqual(expected);
  });
});
