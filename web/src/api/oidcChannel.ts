const RETURN_PREFIX = 'hikyo-oidc-return:';

/**
 * A refused reauthentication, worded for the popup and for the page that opened it. The wire
 * answer is uniform: the provider or Hikyo itself may have refused, so it blames neither.
 */
export const OIDC_REAUTH_REFUSED =
  'This sign-in was not accepted as confirmation. Try again, and sign in at the provider in full. If it keeps failing, ask an administrator to check this provider’s assurance policy and the amr and auth_time values it sends.';

export function oidcChannelName(state: string): string {
  return `hikyo-oidc:${state}`;
}

export function rememberOIDCReturn(state: string, location: string): void {
  globalThis.sessionStorage.setItem(RETURN_PREFIX + state, location);
}

/** Reads the return target without consuming it, so it is safe during render. */
export function peekOIDCReturn(state: string): string {
  return globalThis.sessionStorage.getItem(RETURN_PREFIX + state) ?? '/';
}

export function takeOIDCReturn(state: string): string {
  const returnTo = peekOIDCReturn(state);
  globalThis.sessionStorage.removeItem(RETURN_PREFIX + state);
  return returnTo;
}
