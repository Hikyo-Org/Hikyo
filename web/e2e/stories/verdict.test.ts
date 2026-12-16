import { describe, expect, it } from 'vitest';

import { gapExpectsFailure, verdictOf } from './verdict.ts';

describe('gapExpectsFailure', () => {
  it('expects a failure that names the gap', () => {
    expect(gapExpectsFailure('#1234', 'failed', ['Error: known gap #1234: the row is missing'])).toBe(true);
  });
  it('does not expect any other failure', () => {
    expect(gapExpectsFailure('#1234', 'failed', ['Error: setup broke', undefined])).toBe(false);
    expect(gapExpectsFailure('#1234', 'failed', ['Error: known gap #12345: another issue'])).toBe(false);
  });
  it('does not expect a timeout, even one naming the gap', () => {
    expect(gapExpectsFailure('#1234', 'timedOut', ['known gap #1234'])).toBe(false);
  });
  it('marks a pass, so Playwright reports it as an unexpected pass', () => {
    expect(gapExpectsFailure('#1234', 'passed', [])).toBe(true);
  });
  it('leaves a skip alone', () => {
    expect(gapExpectsFailure('#1234', 'skipped', [])).toBe(false);
  });
});

describe('verdictOf', () => {
  const gap = [{ type: 'known-gap', description: '#1234' }];
  const cases: [string, Parameters<typeof verdictOf>[0], ReturnType<typeof verdictOf>][] = [
    ['an auto pass', { status: 'passed', outcome: 'expected', annotations: [] }, { verdict: 'passed' }],
    ['an auto failure', { status: 'failed', outcome: 'unexpected', annotations: [] }, { verdict: 'failed' }],
    ['a gap failing as expected', { status: 'failed', outcome: 'expected', annotations: gap }, { verdict: 'gap-open', detail: '#1234' }],
    ['a gap that passes', { status: 'passed', outcome: 'unexpected', annotations: gap }, { verdict: 'gap-fixed', detail: 'flip to auto and close #1234' }],
    ['a gap failing another way', { status: 'timedOut', outcome: 'unexpected', annotations: gap }, { verdict: 'failed', detail: 'not the known gap #1234' }],
    ['an unmet assumption', { status: 'skipped', outcome: 'skipped', annotations: [{ type: 'assumption-unmet', description: 'lane off' }] }, { verdict: 'assumption-unmet', detail: 'lane off' }],
    ['a blocked check', { status: 'failed', outcome: 'unexpected', annotations: [{ type: 'blocked', description: 'no Docker' }] }, { verdict: 'blocked', detail: 'no Docker' }],
    ['a criterion after a failed critical one', { status: 'skipped', outcome: 'skipped', annotations: [{ type: 'not-reached', description: 'US-X-01/AC1 failed' }] }, { verdict: 'not-reached', detail: 'US-X-01/AC1 failed' }],
    ['a criterion that never ran', { status: undefined, outcome: 'skipped', annotations: [] }, { verdict: 'not-reached', detail: 'did not run' }],
  ];
  it.each(cases)('maps %s', (_name, run, expected) => {
    expect(verdictOf(run)).toEqual(expected);
  });
});
