import { getMetaOp } from '@hikyo/operations';
import { createClient, createConfig } from '@hikyo/runtime-core';
import { expect, test, vi } from 'vitest';
import { authenticatedIdentity } from '../testkit/identity.ts';
import { ApiError, parsed, TransportError } from './client.ts';
import { hasSecondFactor, passkeySignInFailureText } from './stepup.ts';

test.each([
  { factors: ['password'], adequate: false },
  { factors: ['password', 'password'], adequate: false },
  { factors: ['totp'], adequate: false },
  { factors: ['password', 'totp'], adequate: true },
  { factors: ['webauthn'], adequate: true },
  { factors: ['oidc'], adequate: false },
  { factors: ['oidc', 'oidc-mfa'], adequate: true },
  { factors: ['saml'], adequate: false },
  { factors: ['saml', 'saml-mfa'], adequate: true },
])('assurance factors $factors match server adequacy $adequate', ({ factors, adequate }) => {
  expect(hasSecondFactor({
    ...authenticatedIdentity,
    session: {
      ...authenticatedIdentity.session,
      assurance: { ...authenticatedIdentity.session.assurance, factors },
    },
  })).toBe(adequate);
});

test('a failed passkey sign-in speaks of signing in and names the hostname only when it can be the cause', () => {
  const unreachable = new TransportError('SDK call completed without an HTTP response');
  const dismissed = Object.assign(new Error(''), { name: 'NotAllowedError' });
  const refused = Object.assign(new Error(''), { name: 'SecurityError' });
  for (const error of [unreachable, dismissed, refused, new ApiError(500, 'internal_error', undefined)]) {
    expect(passkeySignInFailureText(error, 'hikyo.example')).not.toContain('step-up');
  }
  expect(passkeySignInFailureText(unreachable, 'hikyo.example')).toContain('could not be reached');
  expect(passkeySignInFailureText(new Error('no assertion'), 'hikyo.example')).not.toContain('server');
  expect(passkeySignInFailureText(dismissed, 'hikyo.example')).not.toContain('hostname');
  expect(passkeySignInFailureText(dismissed, '127.0.0.1')).toContain('hostname');
  expect(passkeySignInFailureText(refused, 'localhost')).toContain('hostname');
});

test('an unreachable server, met through parsed(), reads as unreachable', async () => {
  vi.spyOn(globalThis, 'fetch').mockRejectedValue(new TypeError('Failed to fetch'));
  const client = createClient(createConfig({ baseUrl: 'http://hikyo.example' }));
  const error = await parsed(getMetaOp, { client }).catch((cause: unknown) => cause);
  expect(passkeySignInFailureText(error, 'hikyo.example')).toContain('could not be reached');
  vi.restoreAllMocks();
});
