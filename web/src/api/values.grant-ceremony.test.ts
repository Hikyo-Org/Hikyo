import { expect, it } from 'vitest';

import { ContinueInBrowserError } from '../app/shell.ts';
import { ApiError } from './client.ts';
import { grantCeremonyFailureText } from './values.ts';

it.each([
  [new ApiError(400, 'x'), 'no usable passkey'],
  [new ApiError(401, 'x'), 'Sign in again'],
  [new ApiError(404, 'x'), 'not available to you any more'],
  [new ApiError(429, 'x'), 'Too many'],
  [new ApiError(503, 'x'), 'server error 503'],
  [new DOMException('x', 'NotAllowedError'), 'dismissed or timed out'],
  [new ContinueInBrowserError('Continue in your browser.'), 'Continue in your browser.'],
  [new TypeError('network'), 'could not be completed'],
])('says why a grant confirmation failed, and that no grant was made (%s)', (error, text) => {
  expect(grantCeremonyFailureText(error)).toContain(text);
  expect(grantCeremonyFailureText(error)).toMatch(/ This grant was not made\.$/);
});
