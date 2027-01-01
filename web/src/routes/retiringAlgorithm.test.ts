import { expect, it } from 'vitest';

import { retiringHint } from './retiringAlgorithm.ts';

it('names only the algorithms with an end date, and says nothing otherwise', () => {
  expect(retiringHint(['ecdsa-p384', 'rsa-3072', 'mldsa65'], 'ecdsa-p384')).toBeUndefined();
  expect(retiringHint(['rsa-3072', 'ed25519'], 'rsa-3072')).toBe(
    'NIST deprecates ed25519 and disallows new signatures with it after 31 December 2027. Prefer rsa-3072.',
  );
  // A policy being edited can name one twice.
  expect(retiringHint(['ed25519', 'ecdsa-p256', 'ed25519'], 'ecdsa-p384')).toContain('ecdsa-p256 and ed25519 and disallows new signatures with them');
});
