import { expect, it } from 'vitest';

import { errorClassText, moveStateText, providerLabel } from './adapters.ts';

it('names the encrypted-webhook provider type, and its deprecated alias, as the encrypted webhook', () => {
  expect(providerLabel('encrypted-webhook')).toBe('Encrypted webhook');
  expect(providerLabel('sealed-webhook')).toBe('Encrypted webhook');
});

// A move also stops during the scrub, and when all keys of its route were deleted.
it('names no single cause for a stopped move, and a route without keys as refused', () => {
  expect(moveStateText('attention_required')).toBe(
    'The move stopped. The server log names the cause. Cancel the move to reconverge the old route. An origin change can also be resumed, when the cause is solved and no old names are left.',
  );
  expect(errorClassText('refused')).toBe(
    'the recorded authority or generation no longer holds, the route has no keys left, the receiver rejected the request, or the destination or credential can never be accepted',
  );
  expect(errorClassText('provider_ambiguous')).toBe(
    'the provider gave an unclear or unproven answer, its version is too old, or the destination moved',
  );
});

it('passes an unknown provider through', () => {
  expect(providerLabel('future-provider')).toBe('future-provider');
});
