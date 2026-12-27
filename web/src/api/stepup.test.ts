import { expect, test } from 'vitest';
import { authenticatedIdentity } from '../testkit/identity.ts';
import { ApiError, TransportError } from './client.ts';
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
