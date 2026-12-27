import { commonRefusalText, statusText } from './statusText.ts';
import { assertSessionEpoch, captureSessionEpoch } from './sessionEpoch.ts';
import {
  loginChallengeWebauthnFinishOp,
  loginChallengeWebauthnStartOp,
  passkeyLoginFinishOp,
  passkeyLoginStartOp,
  stepUpPasskeyFinishOp,
  stepUpPasskeyStartOp,
  stepUpTotpOp,
} from '@hikyo/operations';

import { useSensitiveMutation } from './sensitiveMutation.ts';
import { useAuth } from '../app/AuthProvider.tsx';
import { requireBrowser } from '../app/shell.ts';
import { ApiError, parsed, TransportError } from './client.ts';
import type { WhoAmI } from './session.ts';
import { requestOptions, toBase64URL } from './values.ts';

/**
 * Session assurance, as the browser needs it (human-auth ADR § Assurance).
 *
 * A browser session is minted at password assurance and stays there until the
 * human presents a second factor IN THIS SESSION: enrolling an authenticator
 * proves nothing about the session that enrolled it. Every MFA-mandatory
 * surface, instance administration, grants, reveal, is refused until then,
 * so the shell has to offer the step-up where the refusal would otherwise
 * land, rather than telling the human to "sign in again" into a login page
 * that only ever asks for a password.
 */
export function hasSecondFactor(session: WhoAmI): boolean {
  // Match authz.AdequateAssurance, including provider-recorded OIDC/SAML MFA.
  const factors = session.session.assurance.factors;
  return factors.includes('webauthn') || new Set(factors).size >= 2;
}

/** stepUpFailureText names the refusal without inventing a cause. */
export function stepUpFailureText(error: unknown): string {
  if (error instanceof ApiError) {
    return statusText(
      error,
      {
        400: 'No authenticator stands on this account, so there is no code to present. Enrol one under Account & security first.',
        401: 'That code was not accepted. A code is valid for one time step and is used once: wait for the next code and try again.',
        409: (error) =>
          error.detail !== undefined && error.detail !== ''
          ? `${error.detail}.`
          : 'That code was already used for its time step: wait for the next code and try again.',
        429: commonRefusalText.attempts,
      },
      `The step-up could not be completed (server error ${error.status}). Try again shortly.`,
    );
  }
  if (error instanceof Error && error.name === 'NotAllowedError') {
    return 'The passkey prompt was dismissed. Nothing changed.';
  }
  return 'The step-up could not be completed: the server could not be reached, or it answered something this client does not understand.';
}

/**
 * passkeyFailureText is stepUpFailureText for a passkey ceremony, whose 400 and
 * 401 mean something other than a code: the server's refusal stays uniform, but
 * it must not send the human looking for an authenticator code.
 */
export function passkeyFailureText(error: unknown): string {
  return statusText(
    error,
    {
      400: 'No passkey can be used here: passkeys are not configured on this instance, or the account holds none.',
      401: 'That passkey was not accepted. Sign in another way, then remove and add it again under Account & security.',
    },
    stepUpFailureText(error),
    (error) => stepUpFailureText(error),
  );
}

const PASSKEY_HOSTNAME = ' Passkeys work only when this instance is opened by its hostname, not an IP address.';

/**
 * passkeySignInFailureText says "sign-in": a step-up refusal's wording means
 * nothing before a session exists. The hostname requirement is named only when
 * it can be the cause: the page is open on an IP address, or the browser says
 * the relying party does not fit (SecurityError).
 */
export function passkeySignInFailureText(error: unknown, hostname: string = globalThis.location.hostname): string {
  const byAddress = /^[\d.]+$|^\[/.test(hostname) ? PASSKEY_HOSTNAME : '';
  if (error instanceof ApiError) {
    return statusText(
      error,
      {
        400: `No passkey can be used here: passkeys are not configured on this instance, or the account holds none.${byAddress}`,
        401: 'That passkey was not accepted. Sign in another way, then remove and add it again under Account & security.',
        429: commonRefusalText.attempts,
      },
      `Sign-in could not be completed (server error ${error.status}). Try again shortly.`,
    );
  }
  if (error instanceof Error && error.name === 'NotAllowedError') {
    return `The passkey prompt was dismissed. Nothing changed.${byAddress}`;
  }
  if (error instanceof Error && error.name === 'SecurityError') {
    return `The browser refused the passkey for this address.${PASSKEY_HOSTNAME}`;
  }
  // No HTTP response at all; anything else failed in the browser.
  return error instanceof TransportError
    ? 'Sign-in could not be completed: the server could not be reached.'
    : 'Sign-in with a passkey could not be completed.';
}

/**
 * useStepUpTotp elevates the acting browser session with an authenticator
 * code. The server rotates the session token onto the cookie; the body is
 * parsed for contract conformance and every cached answer is re-read, because
 * each of them was computed under the assurance that just changed.
 */
export function useStepUpTotp() {
  const auth = useAuth();
  return useSensitiveMutation({
    onMutate: auth.captureTransition,
    mutationFn: async (code: string) => {
      const result = await parsed(stepUpTotpOp, { body: { code } });
      if (result.session.artifact === 'browser' && result.session_token !== undefined) {
        throw new Error('the server returned a browser session token in the response body');
      }
      return result;
    },
    onSuccess: (identity, _code, guard) => {
      if (guard === undefined) throw new Error('Missing session transition guard.');
      auth.acceptSession(identity, guard);
    },
  });
}

/** useStepUpPasskey elevates the acting session with a passkey assertion. */
export function useStepUpPasskey() {
  const auth = useAuth();
  return useSensitiveMutation({
    onMutate: auth.captureTransition,
    mutationFn: async () => {
      requireBrowser('Confirming with a passkey needs your browser.');
      const epoch = captureSessionEpoch();
      const options = await parsed(stepUpPasskeyStartOp, {});
      const body = await assert(options);
      assertSessionEpoch(epoch);
      const result = await parsed(stepUpPasskeyFinishOp, { body });
      if (result.session.artifact === 'browser' && result.session_token !== undefined) {
        throw new Error('the server returned a browser session token in the response body');
      }
      return result;
    },
    onSuccess: (identity, _input, guard) => {
      if (guard === undefined) throw new Error('Missing session transition guard.');
      auth.acceptSession(identity, guard);
    },
  });
}

/**
 * usePasskeyLogin is the discoverable-credential sign-in: fully pre-auth, it
 * names no account, and the session it mints already carries webauthn
 * assurance, no step-up follows.
 */
export function usePasskeyLogin() {
  const auth = useAuth();
  return useSensitiveMutation({
    onMutate: auth.captureTransition,
    mutationFn: async () => {
      const epoch = captureSessionEpoch();
      const options = await parsed(passkeyLoginStartOp, {});
      const body = await assert(options);
      assertSessionEpoch(epoch);
      const result = await parsed(passkeyLoginFinishOp, { body });
      if (result.session.artifact === 'browser' && result.session_token !== undefined) {
        throw new Error('the server returned a browser session token in the response body');
      }
      return result;
    },
    onSuccess: (identity, _input, guard) => {
      if (guard === undefined) throw new Error('Missing session transition guard.');
      auth.acceptSession(identity, guard);
    },
  });
}

/**
 * useLoginChallengePasskey presents a passkey as the SECOND factor of a password
 * sign-in (#785): the challenge names the account, so the assertion is
 * account-bound, and the session it mints records `webauthn` beside `password`.
 * Same ceremony shape as usePasskeyLogin, against the challenge's endpoints.
 */
export function useLoginChallengePasskey(challengeId: string) {
  const auth = useAuth();
  return useSensitiveMutation({
    onMutate: auth.captureTransition,
    mutationFn: async () => {
      const epoch = captureSessionEpoch();
      const path = { challenge: challengeId };
      const options = await parsed(loginChallengeWebauthnStartOp, { path });
      const body = await assert(options);
      assertSessionEpoch(epoch);
      const result = await parsed(loginChallengeWebauthnFinishOp, { path, body });
      if (result.session.artifact === 'browser' && result.session_token !== undefined) {
        throw new Error('the server returned a browser session token in the response body');
      }
      return result;
    },
    onSuccess: (identity, _input, guard) => {
      if (guard === undefined) throw new Error('Missing session transition guard.');
      auth.acceptSession(identity, guard);
    },
  });
}

/** passkeysAvailable is the feature test the passkey buttons render under. */
export function passkeysAvailable(): boolean {
  return typeof window !== 'undefined' && typeof window.PublicKeyCredential === 'function';
}

async function assert(options: unknown) {
  const assertion = await navigator.credentials.get({ publicKey: requestOptions(options) });
  if (assertion === null || !(assertion instanceof PublicKeyCredential)) {
    throw new Error('the authenticator returned no assertion');
  }
  const response = assertion.response;
  if (!(response instanceof AuthenticatorAssertionResponse)) {
    throw new Error('the authenticator returned the wrong response type');
  }
  return {
    id: assertion.id,
    rawId: toBase64URL(assertion.rawId),
    type: assertion.type,
    response: {
      clientDataJSON: toBase64URL(response.clientDataJSON),
      authenticatorData: toBase64URL(response.authenticatorData),
      signature: toBase64URL(response.signature),
      userHandle: response.userHandle === null ? null : toBase64URL(response.userHandle),
    },
  };
}
