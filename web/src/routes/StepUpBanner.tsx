import { type FormEvent } from 'react';

import { useSensitiveState } from '../api/sensitiveMutation.ts';
import { usePasskeys, useTotpStatus } from '../api/account.ts';
import type { WhoAmI } from '../api/session.ts';
import {
  hasSecondFactor,
  passkeyFailureText,
  passkeysAvailable,
  stepUpFailureText,
  useStepUpPasskey,
  useStepUpTotp,
} from '../api/stepup.ts';
import { Alert } from '../ui/Alert.tsx';
import { Button } from '../ui/Button.tsx';

/**
 * StepUpBanner is the shell's second-factor affordance.
 *
 * A browser session is minted at password assurance (the login page asks for
 * nothing else, by design: the local floor must work with no second factor
 * enrolled). Every MFA-mandatory surface then refuses it, instance
 * administration, grants, reveal, and the refusal used to say "sign in again
 * and present a passkey or authenticator code", an instruction no page could
 * satisfy. This banner is that page: it sits above the content while the
 * session is short of a second factor AND the account has one to present, and
 * disappears once the step-up lands. An account with no factor enrolled sees
 * nothing here; Account & security is where a factor is enrolled, and the
 * banner must not send people there pretending a code exists.
 *
 * An instance administrator whose authority the server withholds (DEC-24) sees
 * it even with a second factor: a federated, password-and-ES256-passkey or
 * passkey-only session still owes a factor hikyo verifies itself.
 */
export function StepUpBanner({ session }: { session: WhoAmI }) {
  const withheld = session.instance_authority_withheld;
  const refused = withheld === 'admin-channel';
  // A refused channel withholds instance grants only; tenant MFA still steps up.
  const offer = !(refused && hasSecondFactor(session));
  const adminStepUp = withheld === 'instance-step-up';
  const elevated = hasSecondFactor(session) && withheld === undefined;
  const totp = useTotpStatus();
  const passkeys = usePasskeys();
  const stepUpTotp = useStepUpTotp();
  const stepUpPasskey = useStepUpPasskey();
  const [code, setCode] = useSensitiveState('');

  if (elevated) {
    return null;
  }
  const hasTotp = offer && totp.isSuccess && totp.data.confirmed;
  // The admin step-up accepts only an ML-DSA passkey, which the server reports.
  const hasPasskey =
    offer &&
    passkeys.isSuccess &&
    passkeys.data.passkeys.length > 0 &&
    passkeysAvailable() &&
    (!adminStepUp || session.instance_step_up_passkey === true);
  // An administrator with nothing to present is told where to enrol.
  const enrol = adminStepUp && totp.isSuccess && !totp.data.confirmed && !hasPasskey;
  const federated = !session.session.assurance.method.startsWith('local-');
  // A failed lookup must not hide that instance authority is withheld.
  const lookupFailed = adminStepUp && (totp.isError || passkeys.isError);
  if (!refused && !hasTotp && !hasPasskey && !enrol && !lookupFailed) {
    return null;
  }
  const busy = stepUpTotp.isPending || stepUpPasskey.isPending;
  const failure = stepUpTotp.isError
    ? stepUpFailureText(stepUpTotp.error)
    : stepUpPasskey.isError
      ? passkeyFailureText(stepUpPasskey.error)
      : null;

  const onSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    stepUpTotp.mutate(code.trim());
    setCode('');
  };

  return (
    <section className="stepup" aria-labelledby="stepup-title">
      <div className="stepup__text">
        <h2 className="stepup__title" id="stepup-title">
          {refused
            ? 'Instance administration is not available over this connection'
            : adminStepUp
              ? 'Instance administration needs a step-up'
              : 'Unlock admin actions with your second factor'}
        </h2>
        <p className="stepup__lede">
          {refused
            ? 'The operator limits it to local access on the server host.'
            : adminStepUp
              ? 'Present an authenticator code, or an ML-DSA passkey. Other passkeys and your identity provider do not count.'
              : 'Instance settings, grants and secret disclosure need a second factor presented in this session. Enter a fresh code or use a passkey here, even straight after enrolling; nothing else about the session changes.'}
          {refused && (hasTotp || hasPasskey)
            ? ' Organization, project and environment actions that need a second factor still accept one here.'
            : null}
          {enrol ? ' No authenticator is enrolled yet: enrol one under Account & security.' : null}
          {enrol && federated
            ? ' A federated session cannot create an administrator’s first credential: if this account has none, run hikyo admin reset-credential on the server host.'
            : null}
        </p>
      </div>
      <div className="stepup__controls">
        {hasTotp ? (
          <form className="stepup__form" onSubmit={onSubmit}>
            <label htmlFor="stepup-code">Authenticator code</label>
            <input
              id="stepup-code"
              name="code"
              aria-label="Authenticator code"
              inputMode="numeric"
              autoComplete="one-time-code"
              pattern="[0-9]{6,10}"
              required
              value={code}
              onChange={(event) => setCode(event.target.value)}
              disabled={busy}
            />
            <Button variant="primary" type="submit" disabled={busy || code.trim() === ''}>
              {stepUpTotp.isPending ? 'Checking…' : 'Present code'}
            </Button>
          </form>
        ) : null}
        {hasPasskey ? (
          <Button
            type="button"
            onClick={() => stepUpPasskey.mutate()}
            disabled={busy}
          >
            {stepUpPasskey.isPending ? 'Waiting for the passkey…' : 'Use a passkey'}
          </Button>
        ) : null}
      </div>
      {failure !== null ? (
        <Alert>{failure}</Alert>
      ) : null}
      {lookupFailed ? (
        <>
          <Alert>Could not check which factors this account holds.</Alert>
          <Button
            type="button"
            onClick={() => void Promise.all([totp.refetch(), passkeys.refetch()])}
          >
            Try again
          </Button>
        </>
      ) : null}
    </section>
  );
}
