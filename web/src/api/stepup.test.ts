import { expect, test } from 'vitest';
import { authenticatedIdentity } from '../testkit/identity.ts';
import { ApiError } from './client.ts';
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

test('a failed passkey sign-in speaks of signing in and names the hostname requirement', () => {
  for (const error of [new Error('SecurityError'), new ApiError(500, 'internal_error', undefined), Object.assign(new Error(''), { name: 'NotAllowedError' })]) {
    expect(passkeySignInFailureText(error)).not.toContain('step-up');
  }
  expect(passkeySignInFailureText(new Error('SecurityError'))).toContain('hostname');
});
