import { expect, test } from 'vitest';
import { isPlaintextLoopback } from './Login.tsx';

test.each([
  { protocol: 'http:', hostname: 'localhost', hint: true },
  { protocol: 'http:', hostname: '127.0.0.1', hint: true },
  { protocol: 'https:', hostname: 'localhost', hint: false },
  { protocol: 'http:', hostname: 'hikyo.example', hint: false },
])('the first-administrator hint on $protocol//$hostname is $hint', ({ protocol, hostname, hint }) => {
  expect(isPlaintextLoopback({ protocol, hostname })).toBe(hint);
});
