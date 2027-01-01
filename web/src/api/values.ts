import { fromBase64URL, optionParsers, toBase64URL } from './webauthnOptions.ts';
import { assertSessionEpoch, captureSessionEpoch, reconcileSessionResponse } from './sessionEpoch.ts';
import {
  copyValuesOp,
  getRevealWindowOp,
  listValuesOp,
  oidcStartOp,
  reauthPasskeyFinishOp,
  reauthPasskeyStartOp,
  reauthTotpOp,
  revealValueOp,
  revealValuesOp,
  setValueOp,
} from '@hikyo/operations';
import {
  zEnvironmentList,
  zRevealWindow,
  zValueCell,
  zValueList,
} from '@hikyo/zod';
import type { Client } from '@hikyo/runtime-core';
import { useMutation, useQuery, useQueryClient, type UseQueryResult } from '@tanstack/react-query';
import type { z } from 'zod';

import { commonRefusalText, statusText } from './statusText.ts';
import { useSensitiveMutation } from './sensitiveMutation.ts';
import { ApiError, parsed } from './client.ts';
import { OIDC_REAUTH_REFUSED, oidcChannelName, rememberOIDCReturn } from './oidcChannel.ts';
import {
  invalidateAfterCopy,
  valuesKey,
  windowKey,
  type EnvRef,
} from './keys.ts';
import { useTransport } from './transport.tsx';
import { environmentListQueryOptions } from './hierarchyQueries.ts';
import { isAppMode, offerContinueInBrowser, shellFailureText, shellReauth, type ShellReauthRequest } from '../app/shell.ts';

/**
 * The value surface and the reveal ceremony, as the SPA sees them (#58).
 *
 * Every response crosses its generated schema before a component sees it, and
 * the WebAuthn legs are no exception: the options blob and the reauth result
 * are contract-bearing even though the browser treats the middle of the
 * ceremony as opaque bytes.
 *
 * One rule is carried here rather than in the components, because it is the
 * one that is easy to get subtly wrong: **the window gates the prompt, never
 * the check**. So a refusal from a disclosure route is NOT read as "the window
 * lapsed, prompt again". A 403 there means the server refused the disclosure,
 * most often a grant revoked under an open window, and the honest response is
 * to remask and say so, not to loop the human through a ceremony that will
 * refuse again.
 */

export type ValueCell = z.infer<typeof zValueCell>;
export type ValueList = z.infer<typeof zValueList>;
export type RevealWindow = z.infer<typeof zRevealWindow>;

export type EnvironmentList = z.infer<typeof zEnvironmentList>;

/** useEnvironments lists the project's environments, the copy destinations. */
export function useEnvironments(env: EnvRef): UseQueryResult<EnvironmentList | null> {
  const transport = useTransport();
  return useQuery({
    ...environmentListQueryOptions(env, transport.client),
    enabled: true,
  });
}

/** useValues is the masked read: write-presence for secrets, plaintext for config. */
export function useValues(env: EnvRef): UseQueryResult<ValueList> {
  const transport = useTransport();
  return useQuery({
    queryKey: valuesKey(env),
    queryFn: () =>
      parsed(listValuesOp, {
          path: {
            org: env.org,
            project: env.project,
            environment: env.environment,
          },
          ...transport,
        }),
  });
}

/** useReadValues is the same masked read on demand, for a review that compares
 * before it writes. It never asks for reveal. */
export function useReadValues(): (env: EnvRef) => Promise<ValueList> {
  const transport = useTransport();
  return (env) =>
    parsed(listValuesOp, {
      path: { org: env.org, project: env.project, environment: env.environment },
      ...transport,
    });
}

/**
 * fetchRevealWindow reads the guard's state for ONE environment on demand.
 *
 * The hook below covers the environment the surface is standing in; this
 * covers the one an act is aimed AT, a copy destination, which has its own
 * protected flag and therefore its own answer. Reusing the source's state
 * there would let a live window in development stand in for authority over
 * production, which is exactly what the protected cap exists to refuse.
 */
export async function fetchRevealWindow(
  env: EnvRef,
  // Imperative, so it cannot read the transport from context like a hook: the
  // caller (a hook that CAN) passes it. Undefined means this instance's own
  // server; a workspace client means the remote's window, over the bearer.
  client?: Client,
  signal?: AbortSignal,
): Promise<RevealWindow> {
  return parsed(getRevealWindowOp, {
      path: { org: env.org, project: env.project, environment: env.environment },
      client,
      signal,
    });
}

/**
 * useRevealWindow is what the ceremony modal reads BEFORE prompting.
 *
 * It is refetched rather than derived from the last reauth result, because the
 * server owns the policy: an environment marked protected while the tab was
 * open caps the window at 0, and a client extrapolating from its own last
 * ceremony would keep offering TOTP that the server will refuse.
 */
export function useRevealWindow(
  env: EnvRef,
  enabled = true,
): UseQueryResult<RevealWindow> {
  const transport = useTransport();
  return useQuery({
    queryKey: windowKey(env),
    queryFn: () =>
      parsed(getRevealWindowOp, {
          path: {
            org: env.org,
            project: env.project,
            environment: env.environment,
          },
          ...transport,
        }),
    enabled,
  });
}

/**
 * base64url helpers. WebAuthn's JSON shapes carry binary as base64url and the
 * browser's credential API wants ArrayBuffers, so exactly one place converts,
 * exported so the account-security enrolment ceremonies (#60) share it rather
 * than growing a second, subtly different copy.
 */
export { fromBase64URL, toBase64URL } from './webauthnOptions.ts';

export type PasskeyCeremonyInput = {
  /**
   * The decision this ceremony authorizes. It goes into the SIGNED binding, so
   * an assertion given to `reveal` cannot be spent on `publish` over the same
   * environment and keys, the same unit, a different decision.
   *
   * `mint` is the machine-identity row (#61/#67): the credential mint and the
   * grant-widening gate both consume a window opened under this purpose, over
   * each environment the service account reaches in the resulting post-state.
   */
  operation: 'reveal' | 'copy' | 'publish' | 'mint' | 'approve' | 'reject' | 'bypass' | 'access';
  environmentId: string;
  /** The enumerated unit: exactly the keys this one decision covers. */
  keyIds: readonly string[];
};

/**
 * runPasskeyCeremony is the purpose-bound reauth, start to finish.
 *
 * The enumerated unit travels to `start`, which binds the challenge to it, so
 * the assertion the human signs authorizes exactly those keys in exactly that
 * environment. A ceremony that sent no unit would open a window that any
 * disclosure could spend, which is the thing "one decision over exactly the
 * keys below" exists to prevent.
 */
export async function runPasskeyCeremony(input: PasskeyCeremonyInput): Promise<void> {
  if (isAppMode()) return runAppReauth(input);
  const epoch = captureSessionEpoch();
  const options = await parsed(reauthPasskeyStartOp, {
      body: {
        operation: input.operation,
        environment_id: input.environmentId,
        key_ids: [...input.keyIds],
      },
    });
  const request = requestOptions(options);
  await finishPasskeyCeremony(request, epoch);
}

/**
 * The desktop app's window cannot run a passkey (no valid RP ID on its origin),
 * so a decision the reauth handoff serves goes to the system browser through
 * the shell and comes back redeemed, with the page state intact (ADR D7). The
 * far end offers whatever factors the person has, so this covers the OIDC
 * button too. `mint` and `access` have no handoff purpose: the browser hop
 * cannot sign them, so the page offers to continue in the browser instead.
 */
const APP_REAUTH: Partial<Record<PasskeyCeremonyInput['operation'], Pick<ShellReauthRequest, 'purpose' | 'operation'>>> = {
  reveal: { purpose: 'reveal', operation: 'value.reveal' },
  copy: { purpose: 'copy', operation: 'value.copy-source' },
  publish: { purpose: 'publish', operation: 'value.copy-destination' },
  approve: { purpose: 'approve', operation: 'approval.vote' },
  reject: { purpose: 'reject', operation: 'approval.vote' },
  bypass: { purpose: 'bypass', operation: 'approval.bypass' },
};

/** The browser hop for one environment's decision; used by every non-adapter ceremony in app mode. */
export async function runAppReauth(input: PasskeyCeremonyInput): Promise<void> {
  const route = APP_REAUTH[input.operation];
  if (route === undefined) {
    throw offerContinueInBrowser('This confirmation needs your browser. Continue there, then return to the app.');
  }
  // The handoff needs a non-empty key unit; without one the shell would refuse it as a raw schema error.
  if (input.keyIds.length === 0) throw offerContinueInBrowser('This confirmation names no keys the desktop app can hand to your browser. Continue there, then return to the app.');
  await shellReauth({ ...route, environment_ids: [input.environmentId], key_ids: [...input.keyIds] });
}

/** Run one adapter-purpose passkey ceremony over one zero-window environment. */
export async function runAdapterPasskeyCeremony(input: {
  operation: 'adapter.configure' | 'adapter.credential-set' | 'adapter.adopt' | 'adapter.sync';
  environmentId: string;
  environmentIds: readonly string[];
}): Promise<void> {
  // One hop over the whole set: the far end still asks for a touch per environment.
  if (isAppMode()) {
    return shellReauth({ purpose: 'adapter', operation: input.operation, environment_ids: [...input.environmentIds] });
  }
  const epoch = captureSessionEpoch();
  const options = await parsed(reauthPasskeyStartOp, {
      body: {
        operation: 'adapter',
        adapter_operation: input.operation,
        environment_id: input.environmentId,
        environment_ids: [...input.environmentIds],
        key_ids: [],
      },
    });
  const request = requestOptions(options);
  await finishPasskeyCeremony(request, epoch);
}

export type DeveloperCredentialCeremonyInput = {
  environmentId: string;
  keyIds: readonly string[];
  lifetimeSeconds: bigint;
  consentCurrentAndFuture: true;
  personalConsent?: boolean;
};

function developerCredentialCeremonyBody(input: DeveloperCredentialCeremonyInput) {
  if (input.lifetimeSeconds < 0n || input.lifetimeSeconds > 28800n) {
    throw new Error('The developer credential lifetime is outside the eight-hour ceiling.');
  }
  return {
    lifetime_seconds: Number(input.lifetimeSeconds),
    consent_current_and_future: input.consentCurrentAndFuture,
    personal_consent: input.personalConsent === true,
  };
}

/** Fresh, one-use proof over this exact delegation, never a generic reveal window. */
export async function runDeveloperCredentialTOTPCeremony(input: DeveloperCredentialCeremonyInput, code: string): Promise<void> {
  await parsed(reauthTotpOp, { body: {
    purpose: 'developer-credential', environment_id: input.environmentId,
    key_ids: [...input.keyIds], developer_credential: developerCredentialCeremonyBody(input), code,
  } });
}

export async function runDeveloperCredentialPasskeyCeremony(input: DeveloperCredentialCeremonyInput): Promise<void> {
  const epoch = captureSessionEpoch();
  const options = await parsed(reauthPasskeyStartOp, { body: {
    operation: 'developer-credential', environment_id: input.environmentId,
    key_ids: [...input.keyIds], developer_credential: developerCredentialCeremonyBody(input),
  } });
  await finishPasskeyCeremony(requestOptions(options), epoch);
}

async function finishPasskeyCeremony(
  request: PublicKeyCredentialRequestOptions,
  epoch: ReturnType<typeof captureSessionEpoch>,
): Promise<void> {
  const assertion = await navigator.credentials.get({ publicKey: request });
  assertSessionEpoch(epoch);
  if (assertion === null || !(assertion instanceof PublicKeyCredential)) {
    throw new Error('the authenticator returned no assertion');
  }
  const response = assertion.response;
  if (!(response instanceof AuthenticatorAssertionResponse)) {
    throw new Error('the authenticator returned the wrong response type');
  }
  await parsed(reauthPasskeyFinishOp, {
      body: {
        id: assertion.id,
        rawId: toBase64URL(assertion.rawId),
        type: assertion.type,
        response: {
          clientDataJSON: toBase64URL(response.clientDataJSON),
          authenticatorData: toBase64URL(response.authenticatorData),
          signature: toBase64URL(response.signature),
          userHandle: response.userHandle === null ? null : toBase64URL(response.userHandle),
        },
      },
    });
}

/** One TOTP proof opens the adapter-bound windows for every nonzero environment. */
export async function runAdapterTOTPCeremony(
  operation: 'adapter.configure' | 'adapter.credential-set' | 'adapter.adopt' | 'adapter.sync',
  environmentIds: readonly string[],
  code: string,
): Promise<void> {
  await parsed(reauthTotpOp, {
      body: { purpose: 'adapter', operation, environment_ids: [...environmentIds], code },
    });
}

/**
 * requestOptions narrows the server's options blob to what
 * `navigator.credentials.get` needs, validating as it goes.
 *
 * Written by hand rather than through a schema because the values are
 * BUFFERS by the time the browser sees them: a Zod schema would describe the
 * wire shape and then every field would still need converting, so the check
 * and the conversion live together and neither can be skipped. The
 * descriptor and policy parsing is the registration ceremony's, shared, so a
 * malformed descriptor refuses rather than being filtered away and every
 * supported policy value (transports, `discouraged`) survives verbatim.
 */
export function requestOptions(blob: unknown): PublicKeyCredentialRequestOptions {
  if (typeof blob !== 'object' || blob === null) {
    throw new Error('the reauth options were not an object');
  }
  const outer: Record<string, unknown> = { ...blob };
  const inner = outer['publicKey'];
  const source: Record<string, unknown> =
    typeof inner === 'object' && inner !== null ? { ...inner } : outer;
  const request: PublicKeyCredentialRequestOptions = {
    challenge: fromBase64URL(reauthOptions.requiredString(source['challenge'], 'challenge')),
  };
  if (typeof source['rpId'] === 'string') {
    request.rpId = source['rpId'];
  }
  if (typeof source['timeout'] === 'number') {
    request.timeout = source['timeout'];
  }
  const verification = reauthOptions.userVerification(source['userVerification']);
  if (verification !== undefined) {
    request.userVerification = verification;
  }
  const allow = reauthOptions.descriptors(source['allowCredentials'], 'allowed credential');
  if (allow !== undefined) {
    request.allowCredentials = allow;
  }
  return request;
}

const reauthOptions = optionParsers('the reauth options');

/** runTOTPCeremony opens a sliding window with a code. */
export async function runTOTPCeremony(environmentId: string, code: string): Promise<void> {
  await parsed(reauthTotpOp, { body: { environment_id: environmentId, code } });
}

const OIDC_TRANSACTION_LIFETIME_MS = 10 * 60 * 1_000;

class OIDCCeremonyError extends Error {
  override readonly name = 'OIDCCeremonyError';
}

/**
 * Re-run the selected OIDC provider for an environment in a popup and await
 * its same-origin return. A blocked popup falls back to a full-page redirect.
 * Start refusals close the popup: 401 and 409 responses become
 * OIDCCeremonyError messages, while other API errors propagate. A refused
 * callback and a timeout also reject with OIDCCeremonyError; a missing
 * transaction state rejects with a plain Error. The messages name no act,
 * because disclosures, consent pages and incident resume all show them.
 */
export async function runOIDCCeremony(
  providerSlug: string,
  environmentId: string,
  options: { requirePopup?: boolean; signal?: AbortSignal } = {},
): Promise<void> {
  options.signal?.throwIfAborted();
  const epoch = captureSessionEpoch();
  // Open synchronously while the click still carries user activation. A
  // window opened with the `noopener` feature must return null even when it
  // succeeds, which makes it indistinguishable from a blocked popup. Opening
  // same-origin blank first lets us detect blocking, then sever the opener
  // before any provider-controlled document is loaded.
  const popup = globalThis.open('', '_blank', 'popup=yes,width=520,height=680');
  if (popup === null && options.requirePopup === true) {
    throw new OIDCCeremonyError('Allow popups for this site and try again. This page must stay open while you sign in at your identity provider.');
  }
  if (popup !== null) popup.opener = null;
  let started;
  try {
    started = await parsed(oidcStartOp, {
      path: { provider: providerSlug },
      body: { purpose: 'reauth', environment_id: environmentId, browser: true },
      ...(options.signal === undefined ? {} : { signal: options.signal }),
    });
  } catch (error) {
    popup?.close();
    if (error instanceof ApiError && error.status === 401) {
      throw new OIDCCeremonyError(
        'The sign-in could not start. The identity provider may be unreachable, or your session may have ended. Do not sign out: try again in a moment.',
      );
    }
    // A provider row with no assurance policy is refused by name at start
    // (#588 d4): no round-trip is made, because a fresh sign-in there proves
    // nothing about who is present. The remedy is a local possession factor.
    if (error instanceof ApiError && error.status === 409) {
      throw new OIDCCeremonyError(
        environmentId.startsWith('incident:')
          ? 'This sign-in provider cannot confirm it’s you again. Set a password or add an authenticator under Settings › Security instead. A passkey does not help here.'
          : 'This sign-in provider cannot confirm it’s you again. Use a passkey or an authenticator code instead; you can add one under Settings › Security.',
      );
    }
    throw error;
  }
  if (options.signal?.aborted) {
    popup?.close();
    options.signal.throwIfAborted();
  }
  const state = new URL(started.authorization_url).searchParams.get('state') ?? '';
  if (state === '') {
    popup?.close();
    throw new Error('the identity provider authorization URL carried no transaction state');
  }

  const channel = new BroadcastChannel(oidcChannelName(state));
  rememberOIDCReturn(state, globalThis.location.href);
  if (popup === null) {
    channel.close();
    globalThis.location.assign(started.authorization_url);
    return new Promise<never>(() => undefined);
  }
  popup.location.replace(started.authorization_url);

  await new Promise<void>((resolve, reject) => {
    const cleanup = () => {
      globalThis.clearTimeout(timeout);
      options.signal?.removeEventListener('abort', onAbort);
      channel.close();
    };
    const onAbort = () => {
      cleanup();
      popup.close();
      reject(options.signal?.reason ?? new DOMException('The consent was retired.', 'AbortError'));
    };
    const timeout = globalThis.setTimeout(() => {
      cleanup();
      reject(new OIDCCeremonyError('The identity provider sign-in timed out. Try again.'));
    }, OIDC_TRANSACTION_LIFETIME_MS);
    options.signal?.addEventListener('abort', onAbort, { once: true });
    if (options.signal?.aborted) {
      onAbort();
      return;
    }
    channel.onmessage = (event: MessageEvent<unknown>) => {
      if (typeof event.data !== 'object' || event.data === null) return;
      const message: Record<string, unknown> = { ...event.data };
      if (message['state'] !== state || typeof message['ok'] !== 'boolean') return;
      cleanup();
      if (message['ok']) {
        resolve();
      } else {
        // The message carries a wire code, which is never shown.
        reject(new OIDCCeremonyError(OIDC_REAUTH_REFUSED));
      }
    };
  });
  await reconcileSessionResponse(epoch);
}

/**
 * ceremonyRefusalText names what actually happened.
 *
 * The 409 is the one worth separating: it is the ENVIRONMENT refusing the
 * factor, not the code being wrong, and telling someone their code was wrong
 * when the server never looked at it sends them to re-enrol an authenticator
 * that was fine.
 */
export function ceremonyRefusalText(error: unknown): string {
  if (error instanceof OIDCCeremonyError) return error.message;
  const shell = shellFailureText(error);
  if (shell !== undefined) return shell;
  if (error instanceof ApiError) {
    return statusText(
      error,
      {
        409: 'This environment requires a passkey for every disclosure, so a code cannot authorise it.',
        401: 'That code did not match. Check your authenticator and try again.',
        429: commonRefusalText.attempts,
      },
      `The reauthentication could not be completed (server error ${error.status}).`,
    );
  }
  if (error instanceof Error && error.name === 'NotAllowedError') {
    return 'The passkey prompt was dismissed or timed out. Nothing was disclosed.';
  }
  return 'The reauthentication could not be completed.';
}

/** grantCeremonyFailureText is a passkey confirmation that failed before its grant was sent again. */
export function grantCeremonyFailureText(error: unknown): string {
  const notGranted = 'This grant was not made.';
  const shell = shellFailureText(error);
  if (shell !== undefined) return `${shell} ${notGranted}`;
  if (error instanceof ApiError) {
    return `${statusText(
      error,
      {
        400: 'The passkey confirmation was refused: your account has no usable passkey, or the confirmation took too long. Try again, or add a passkey to your account. Where the environment has a reauthentication window, `hikyo access grant add` also takes an authenticator code.',
        404: 'That environment is not available to you any more.',
        401: 'Your session ended, or the passkey was not accepted. Sign in again and retry.',
        429: commonRefusalText.attempts,
      },
      `The passkey confirmation could not be completed (server error ${error.status}).`,
    )} ${notGranted}`;
  }
  if (error instanceof Error && error.name === 'NotAllowedError') {
    return `The passkey prompt was dismissed or timed out. ${notGranted}`;
  }
  return `The passkey confirmation could not be completed. ${notGranted}`;
}

/**
 * disclosureRefusalText is deliberately NOT the same message.
 *
 * A refusal here happened after a ceremony the human already completed, so the
 * useful sentence is about the disclosure, and "your access may have changed"
 * is the honest reading of a 403 on a route whose window was open a moment
 * ago.
 */
export function disclosureRefusalText(error: unknown): string {
  return statusText(error, {
    403: 'The server refused this disclosure. Your access may have changed, or the reauthentication no longer covers these keys. Nothing was shown.',
    404: 'Nothing here to disclose.',
    429: commonRefusalText.requests,
  }, 'The values could not be disclosed.', (error) => `The values could not be disclosed (server error ${error.status}).`);
}

/** Map a value-write refusal without pretending an unconfirmed request was rolled back. */
export function writeRefusalText(error: unknown): string {
  return statusText(error, {
    400: (error) => error.detail ?? 'The server refused this value as invalid.',
    401: 'Your session ended. Sign in again before staging this value.',
    403: 'You are not permitted to stage this value.',
    404: 'This value is no longer here. Reload before trying again.',
    409: (error) => error.detail ?? 'This value changed before your draft could be staged. Reload and try again.',
    429: commonRefusalText.requests,
  }, 'The server did not confirm whether this value was staged. Reload to check before trying again.');
}

/** useRevealOne discloses a single cell. */
export function useRevealOne(env: EnvRef) {
  const queries = useQueryClient();
  const transport = useTransport();
  return useSensitiveMutation({
    mutationFn: (key: string) =>
      parsed(revealValueOp, {
          path: {
            org: env.org,
            project: env.project,
            environment: env.environment,
            key,
          },
          ...transport,
        }),
    // The window slid (or was spent), so the chip's input has moved.
    onSettled: () => queries.invalidateQueries({ queryKey: windowKey(env) }),
  });
}

/** useRevealAll discloses the whole environment in one decision. */
export function useRevealAll(env: EnvRef) {
  const queries = useQueryClient();
  const transport = useTransport();
  return useSensitiveMutation({
    mutationFn: () =>
      parsed(revealValuesOp, {
          path: {
            org: env.org,
            project: env.project,
            environment: env.environment,
          },
          ...transport,
        }),
    onSettled: () => queries.invalidateQueries({ queryKey: windowKey(env) }),
  });
}

/**
 * useSetValue is the write path, including write-only replacement.
 *
 * It STAGES (#51): the edit lands in the caller's own working state and the
 * environment keeps delivering what it delivered, so what comes back is the
 * immutable version id a later publish names, not a cell. The value cache is
 * still invalidated, because the matrix's pending marker moved even though the
 * delivered value did not.
 */
export function useSetValue(env: EnvRef) {
  const queries = useQueryClient();
  const transport = useTransport();
  return useSensitiveMutation({
    mutationFn: (input: { key: string; value: string }) =>
      parsed(setValueOp, {
          path: {
            org: env.org,
            project: env.project,
            environment: env.environment,
            key: input.key,
          },
          body: { value: input.value },
          ...transport,
        }),
    onSuccess: () => queries.invalidateQueries({ queryKey: valuesKey(env) }),
  });
}

/** useCopyValues duplicates stored material into other environments. */
export function useCopyValues(env: EnvRef) {
  const queries = useQueryClient();
  const transport = useTransport();
  return useMutation({
    mutationFn: (input: { keys: readonly string[]; destinations: readonly string[] }) =>
      parsed(copyValuesOp, {
          path: { org: env.org, project: env.project },
          body: {
            source_environment_id: env.environment,
            keys: [...input.keys],
            destination_environment_ids: [...input.destinations],
            confirm_protected: true,
          },
          ...transport,
        }),
    onSuccess: (result, input) =>
      invalidateAfterCopy(queries, env, [
        ...new Set([
          ...input.destinations,
          ...result.copied.map((copied) => copied.destination_environment_id),
        ]),
      ]),
    // Source ceremony state can change even when the mutation refuses.
    onSettled: () => queries.invalidateQueries({ queryKey: windowKey(env) }),
  });
}
