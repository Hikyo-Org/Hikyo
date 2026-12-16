import { describe, expect, it } from 'vitest';

import { lanePort } from './containers.ts';
import { scratchName } from './pg-scratch.ts';

describe('lanePort', () => {
  it('offsets into the block of 20 from the base', () => {
    expect(lanePort(0, '48971')).toBe(48971);
    expect(lanePort(19, '48971')).toBe(48990);
  });

  it('fails fast on a base that is not a usable port and on an offset outside the block', () => {
    for (const base of ['', 'abc', '48971x', '80', '65520']) expect(() => lanePort(0, base)).toThrow(/HIKYO_STORIES_CONTAINER_PORT_BASE/);
    expect(() => lanePort(20, '48971')).toThrow(/outside the block/);
  });
});

describe('scratchName', () => {
  it('accepts only lowercase letters, digits and underscores, the names psql gets unquoted', () => {
    expect(scratchName('ops04_drill', '0a1b')).toBe('ops04_drill_0a1b');
    for (const label of ['Ops04', 'a;drop', 'x y', 'a-b']) expect(() => scratchName(label, '00')).toThrow(/unsafe scratch database name/);
  });
});
