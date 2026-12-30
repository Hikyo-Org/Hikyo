import { samlStartOp } from '@hikyo/operations';
import { useState } from 'react';
import { Link, useSearchParams } from 'react-router';

import { useAuthMethods } from '../api/account.ts';
import { ApiError, parsed } from '../api/client.ts';
import { readLastSignIn, rememberLastSignIn } from '../api/lastSignIn.ts';
import { rememberSAMLTransaction } from '../api/samlTransaction.ts';
import { useSensitiveMutation } from '../api/sensitiveMutation.ts';
import { loginFailureText, useLogin, useLoginChallengeTotp, useOIDCLogin } from '../api/session.ts';
import {
  passkeySignInFailureText,
  passkeysAvailable,
  stepUpFailureText,
  useLoginChallengePasskey,
  usePasskeyLogin,
} from '../api/stepup.ts';
import { surfaceById } from '../app/navigation.ts';
import { loginReturnTarget } from '../app/loginReturn.ts';
import {
  LoginForm,
  type ProviderIdentity,
  type SignInBusy,
  type SignInIntent,
  type SignupDoor,
} from '../ui/auth/LoginForm.tsx';
import { Alert } from '../ui/Alert.tsx';
import { SecondFactorChallenge } from '../ui/auth/SecondFactorChallenge.tsx';
import { ProviderDiscoveryAlert } from './ProviderDiscoveryAlert.tsx';

/** A SAML provider's login leg: the same artifact as OIDC, over the SP-initiated redirect. */
function useSAMLLogin() {
  return useSensitiveMutation({
    mutationFn: ({ provider }: { provider: string; returnTo?: string }) =>
      parsed(samlStartOp, { path: { provider }, body: { purpose: 'login' } }),
    onSuccess: (result, start) => {
      const state = new URL(result.redirect_url).searchParams.get('RelayState') ?? '';
      rememberSAMLTransaction(state, start.returnTo);
      globalThis.location.assign(result.redirect_url);
    },
  });
}

/**
 * A challenge refusal reads like the factor's own refusal (`otherwise`),
 * except the 404: the challenge is single-use and expiring, so a missing one
 * means this sign-in is over.
 */
function challengeFailureText(error: unknown, otherwise: (error: unknown) => string): string {
  if (error instanceof ApiError && error.status === 404) {
    return 'This sign-in expired or was already completed. Reload the page and sign in again.';
  }
  return otherwise(error);
}

export function isPlaintextLoopback(location: Pick<Location, 'protocol' | 'hostname'>): boolean {
  return location.protocol === 'http:' && ['localhost', '127.0.0.1', '[::1]'].includes(location.hostname);
}

type AuthMethods = NonNullable<ReturnType<typeof useAuthMethods>['data']>;

/** The landing line on the sign-up door and its confirmation step (#585 d5). */
function landingText(landing: AuthMethods['signup_landing']): string | null {
  switch (landing) {
    case 'org-template':
      return 'You’ll join this organisation.';
    case 'none':
      return 'You’ll get an account with no organisation yet. An administrator grants access afterwards.';
    case 'fresh-org':
      return 'You’ll get your own organisation, with you as its first administrator.';
    case undefined:
      return null;
  }
}

/**
 * The page's sign-up door (#607): the open door of the addressed scope,
 * reduced to the configured providers it admits. Only the OIDC kind signs up
 * here; the local email entry is #608, and the OAuth2 kind joins in #609.
 * Returns null until methods arrive, while the policy is closed, or when no
 * admitted entry is available.
 */
function signupDoor(methods: AuthMethods | undefined): SignupDoor | null {
  if (methods === undefined || !methods.signup_open) return null;
  const admitted = methods.providers.filter((provider) =>
    (provider.kind === 'oidc' || provider.kind === 'oauth2') &&
    methods.signup_methods.some((method) => method !== 'local' && method.kind === provider.kind && method.slug === provider.slug),
  );
  const local = methods.signup_methods.includes('local');
  return admitted.length === 0 && !local ? null : { providers: admitted, local, landing: landingText(methods.signup_landing) };
}

/**
 * The staged login page (#587 d1) and, when the addressed registration policy
 * admits a configured OIDC provider, its sign-up door (#607). `intent` selects
 * the initial door: `/login` opens on sign-in; `/signup` opens on sign-up and
 * may address an org with `?org=<id>` (the link the Members panel hands out).
 *
 * Local credentials and configured OIDC or SAML providers establish the same
 * browser session. Their callbacks return through OIDCDone or SAMLDone.
 *
 * Refusal presentation follows the locked rule that no state is carried by
 * colour alone: the message is text, it is announced through `role="alert"`,
 * and it carries a glyph. The wording never distinguishes an unknown account
 * from a wrong password, because the server deliberately does not either.
 *
 * This route owns the transport (the mutations and the discovery query);
 * ui/auth/LoginForm renders the card and invokes their callbacks. Provider
 * discovery, which is about the page rather than the credential, stays outside
 * the card.
 */
export function Login({ intent = 'sign-in', returnTo: explicitReturnTo, signInOnly = false, providerHint }: { intent?: SignInIntent; returnTo?: string; signInOnly?: boolean; providerHint?: string } = {}) {
  const [search] = useSearchParams();
  const returnTo = loginReturnTarget(explicitReturnTo ?? search.get('returnTo'));
  const signupOrg = !signInOnly && intent === 'sign-up' ? (search.get('org') ?? undefined) : undefined;
  const login = useLogin();
  const passkey = usePasskeyLogin();
  const oidc = useOIDCLogin();
  const saml = useSAMLLogin();
  const methods = useAuthMethods(signupOrg);
  const door = signInOnly ? null : signupDoor(methods.data);
  // A password login on an account with an enrolled factor answers a challenge,
  // not a session (#760): the route then presents the second factor. The
  // sensitive-mutation surface retains no result, so the challenge is captured
  // from the mutate callback into route state. Either enrolled factor finishes
  // it (#785); the enrolment gate for an account with none is EnrolmentGate.
  const [challenge, setChallenge] = useState<{
    id: string;
    factors: string[];
    username: string;
  } | null>(null);
  const challengeTotp = useLoginChallengeTotp(challenge?.id ?? '');
  const challengePasskey = useLoginChallengePasskey(challenge?.id ?? '');
  const finishLogin = () => {
    // Cookie authentication changes document CSP authority. API responses and
    // SPA navigation cannot refresh the active document's connect-src policy.
    globalThis.location.assign(returnTo ?? '/');
  };
  // The provider being contacted, so only ITS button shows the busy label.
  const [contacting, setContacting] = useState<ProviderIdentity | null>(null);
  // Read once per mount: the badge describes the previous visit, and the row
  // being remembered right now is the one the person just chose.
  const [lastUsed] = useState(readLastSignIn);
  // The kind discriminator is open (zIdentityProviderKind is a string), so the
  // card is only offered the two protocols this route can actually start.
  const providers = (methods.data?.providers ?? []).filter(
    (provider) => (provider.kind === 'oidc' || provider.kind === 'oauth2') || provider.kind === 'saml',
  );
  const hintedProviders = providerHint === undefined ? [] : providers.filter((provider) =>
    providerHint.includes(':') ? `${provider.kind}:${provider.slug}` === providerHint : provider.slug === providerHint);
  const selectedProvider = hintedProviders.length === 1 ? hintedProviders[0] : undefined;
  const invalidHint = providerHint !== undefined && methods.isSuccess && selectedProvider === undefined;
  const providerPending = oidc.isPending || saml.isPending;
  // A provider ceremony ends in a redirect or a session change, so every
  // control is barred while one is in flight, even before the row is known;
  // an unknown row marks no provider, so nothing wears a label it did not earn.
  const busy: SignInBusy = login.isPending
    ? 'password'
    : passkey.isPending
      ? 'passkey'
      : providerPending
        ? { provider: contacting }
        : null;
  // The card has one refusal slot, and the latest attempt is what the person
  // is waiting on: starting ANY leg retires every leg's refusal, so a stale
  // one cannot outlive the attempt it described or mask a fresh failure. That
  // includes the sibling protocol (a SAML refusal must not sit in the slot
  // while an OIDC attempt runs) and the leg about to start, where the reset is
  // a no-op: mutateAsync bumps the operation counter and sets pending anyway.
  const retireEveryLeg = () => {
    login.reset();
    passkey.reset();
    oidc.reset();
    saml.reset();
  };
  const error = login.isError
    ? loginFailureText(login.error)
    : passkey.isError
      ? passkeySignInFailureText(passkey.error)
      : oidc.isError || saml.isError
        ? loginFailureText(oidc.isError ? oidc.error : saml.error)
        : null;

  if (challenge !== null) {
    // One refusal slot again: presenting either factor retires the other's.
    const retireChallengeLegs = () => {
      challengeTotp.reset();
      challengePasskey.reset();
    };
    return (
      <main className="login">
        <SecondFactorChallenge
          username={challenge.username}
          totp={challenge.factors.includes('totp')}
          passkey={challenge.factors.includes('webauthn') && passkeysAvailable()}
          busy={challengeTotp.isPending ? 'code' : challengePasskey.isPending ? 'passkey' : null}
          error={
            challengeTotp.isError
              ? challengeFailureText(challengeTotp.error, stepUpFailureText)
              : challengePasskey.isError
                ? challengeFailureText(challengePasskey.error, passkeySignInFailureText)
                : null
          }
          onCode={(code) => {
            retireChallengeLegs();
            challengeTotp.mutate(code, { onSuccess: finishLogin });
          }}
          onPasskey={() => {
            retireChallengeLegs();
            challengePasskey.mutate(undefined, { onSuccess: finishLogin });
          }}
        />
      </main>
    );
  }

  if (providerHint !== undefined && methods.isPending) return <p className="login" role="status">Loading sign-in methods…</p>;
  if (providerHint !== undefined && methods.isError) return <main className="login"><div className="login__card">
    <h1 className="login__title">Sign-in provider unavailable</h1>
    <ProviderDiscoveryAlert onRetry={() => void methods.refetch()} />
  </div></main>;

  if (invalidHint) return (
    <main className="login"><div className="login__card">
      <h1 className="login__title">Sign-in provider unavailable</h1>
      <Alert>The requested provider is unknown or ambiguous. Start again from the CLI with a configured provider.</Alert>
    </div></main>
  );

  return (
    <main className="login">
      <LoginForm
        providers={providers}
        passkeys={passkeysAvailable()}
        /* The open door of the addressed scope (#607). Paused is #606's one
           public fact about an inactive policy, said and never explained
           (#587 d3); the cause renders on the Members panel. */
        signup={door === null ? null : { ...door, org: signupOrg }}
        initialIntent={signInOnly ? 'sign-in' : intent}
        preselectedProvider={selectedProvider}
        paused={!signInOnly && methods.data?.signup_paused === true}
        lastUsed={lastUsed}
        busy={busy}
        error={error}
        onPassword={(credentials) => {
          retireEveryLeg();
          login.mutate(credentials, {
            onSuccess: (outcome) => {
              rememberLastSignIn({ kind: 'password' });
              if (outcome.kind === 'challenge') {
                setChallenge({
                  id: outcome.challenge.challenge_id,
                  factors: outcome.challenge.factors,
                  username: outcome.username,
                });
              } else {
                finishLogin();
              }
            },
          });
        }}
        onPasskey={() => {
          retireEveryLeg();
          passkey.mutate(undefined, { onSuccess: () => {
            rememberLastSignIn({ kind: 'passkey' });
            finishLogin();
          } });
        }}
        onProvider={(provider, startIntent) => {
          retireEveryLeg();
          setContacting(provider);
          // The round-trip leaves no later moment: remembered at the start.
          rememberLastSignIn({ kind: 'provider', providerKind: provider.kind, slug: provider.slug });
          // The row names its protocol (a slug is unique per kind only); the
          // sign-up door admits the OIDC kind alone, so a SAML start signs in.
          if (provider.kind === 'saml') saml.mutate({ provider: provider.slug, ...(returnTo === undefined ? {} : { returnTo }) });
          else if (provider.kind === 'oidc' || provider.kind === 'oauth2') oidc.mutate({
            provider: provider.slug,
            kind: provider.kind,
            intent: signInOnly ? 'sign-in' : startIntent,
            signupOrg,
            ...(returnTo === undefined ? {} : { returnTo }),
          });
        }}
        /* Quiet links, demoted from buttons: the CSS keeps them on the 44px
           touch floor (#567) without reading as a third way to sign in. */
        links={signInOnly ? undefined : (
          <>
            <Link to={surfaceById('establish-credential').path}>
              Have a setup authority? Establish your credential
            </Link>
            <Link to={`${surfaceById('establish-credential').path}?mode=recover`}>
              Lost your second factor? Recover with a code
            </Link>
            {/* Plaintext loopback is the `--dev` evaluation origin. The hint is the same with or
                without an administrator: the page learns no account state. */}
            {isPlaintextLoopback(globalThis.location) ? (
              <span className="login__dev-hint">
                No administrator yet? On the server host, in the directory the server runs from, run <code>hikyo admin --dev create --username &lt;name&gt;</code>
              </span>
            ) : null}
          </>
        )}
      />
      {methods.isPending ? <p role="status">Loading sign-in methods…</p> : null}
      {methods.isError ? <ProviderDiscoveryAlert onRetry={() => void methods.refetch()} /> : null}
    </main>
  );
}
