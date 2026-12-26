import { useEffect, useRef, useState, type FormEvent } from 'react';
import { CeremonyNotice } from '../ui/CeremonyNotice.tsx';

import { useSensitiveState } from '../api/sensitiveMutation.ts';
import { useWorkspaceContext } from '../api/transport.tsx';
import { useAuthMethods, useSessionOIDCProvider, useTotpStatus } from '../api/account.ts';
import { useAuth } from '../app/AuthProvider.tsx';
import { isAppMode } from '../app/shell.ts';
import {
  ceremonyRefusalText,
  runAppReauth,
  runPasskeyCeremony,
  runOIDCCeremony,
  runTOTPCeremony,
  type RevealWindow,
} from '../api/values.ts';
import {
  workspaceBearer,
  WorkspaceError,
} from '../api/workspace.ts';
import { Alert } from '../ui/Alert.tsx';
import { Button } from '../ui/Button.tsx';
import { Dialog } from '../ui/Dialog.tsx';
import { Glyph } from '../ui/Glyph.tsx';
import { ProviderDiscoveryAlert } from './ProviderDiscoveryAlert.tsx';
import { useWorkspaceHandoff, workspaceHandoffAction } from './useWorkspaceHandoff.ts';

/**
 * The purpose-bound ceremony modal (#58, locked prototype #21 iteration 6,
 * approach **a**, the centred ceremony modal; the inline popover, the
 * hold-to-reveal cell and the session drawer were all rejected).
 *
 * Four properties are load-bearing and none of them is decoration:
 *
 *  1. **Purpose-bound.** The title names the ACT and the environment
 *     (`reveal · production`), so the human is not agreeing to "authenticate"
 *     in the abstract.
 *  2. **Enumerated key set.** The modal lists exactly the keys the decision
 *     carries, under the sentence that says so, and the same list is what the
 *     challenge is bound to. What is signed and what is shown are one list.
 *  3. **Disclosure reauth is not account step-up.** Said in the modal, because
 *     the two look identical to a human and only one of them ends with a
 *     secret on screen.
 *  4. **A protected environment offers no TOTP option at all.** Not disabled, 
 *     absent, with the reason stated. A greyed-out control invites a support
 *     ticket; a sentence explaining that this environment takes a passkey
 *     every time is the answer to the question that ticket would ask.
 *
 * It is a NATIVE `<dialog>` opened with `showModal()`. That is the whole
 * accessibility story rather than a starting point for one: the platform gives
 * a real focus trap (Tab cannot leave), inert content behind it, Escape, and
 * the top layer, every part of which a hand-rolled `role="dialog"` has to
 * reimplement, and the focus trap is the part everyone gets wrong. A ceremony
 * a keyboard user can Tab out of while it is "modal" is a ceremony they can
 * answer without seeing what they are answering about.
 *
 * `<dialog>` already exposes `role="dialog"` and `aria-modal="true"`; both are
 * left implicit rather than restated, because a redundant explicit role is one
 * more thing that can drift from what the element actually is.
 */

/**
 * CeremonyPurpose is what the human is TOLD they are authorising.
 *
 * It is deliberately finer than the operation the assertion signs: taking a
 * secret to the clipboard and putting it on screen are the same disclosure to
 * the server, the same route, the same audit surface, but they are not the
 * same sentence to a person, and the modal owes them the true one.
 */
export type CeremonyPurpose =
  | 'reveal'
  | 'clipboard'
  | 'copy'
  | 'publish'
  | 'restore'
  | 'pin'
  | 'approve'
  | 'reject'
  | 'bypass'
  | 'access'
  | 'personal'
  | 'rotation'
  | 'rotation-run'
  | 'rotation-release';

const PURPOSE_VERB: Record<CeremonyPurpose, string> = {
  reveal: 'reveal',
  clipboard: 'copy to clipboard',
  copy: 'copy',
  publish: 'publish into',
  restore: 'restore an earlier revision of',
  pin: 'pin a historical revision of',
  approve: 'approve changes in',
  reject: 'reject changes in',
  bypass: 'bypass approvals in',
  access: 'take emergency access in',
  personal: 'set your personal value in',
  rotation: 'hand scheduled publishing to a rotation in',
  'rotation-run': 'publish a new credential now for a rotation in',
  'rotation-release': 'release a restore hold on a rotation in',
};

/**
 * SIGNED_OPERATION maps what the human is told to what the assertion COMMITS
 * TO, which must be the operation the server will consume, otherwise the
 * ceremony is spent against a binding that does not match and the disclosure
 * is refused for a reason nobody can act on.
 *
 * Clipboard copy signs `reveal` because that is the route it takes: the ADR
 * gates and audits it exactly like a reveal ("clipboard copy is gated and
 * audited exactly like reveal, including copy without display"), and the
 * server cannot tell the two apart because there is nothing to tell apart.
 * `copy` is the source leg of moving material INTO another environment, which
 * is a different route and a different decision.
 */
const SIGNED_OPERATION: Record<
  CeremonyPurpose,
  'reveal' | 'copy' | 'publish' | 'approve' | 'reject' | 'bypass' | 'access'
> = {
  reveal: 'reveal',
  clipboard: 'reveal',
  copy: 'copy',
  publish: 'publish',
  // Restore and pin both READ historical secret material: staging an earlier
  // value decrypts it, and pinning a non-current revision routes it to a
  // workload. The service gates both with `PurposeReveal` over the enumerated
  // secret-key unit (`internal/service/{rollback,pins}.go`), so that is what the
  // assertion has to commit to, while the modal still tells the human which of
  // the two decisions they are actually taking.
  restore: 'reveal',
  pin: 'reveal',
  approve: 'approve',
  reject: 'reject',
  bypass: 'bypass',
  // Emergency temporary access (#152) is its own signed decision, bound to the
  // environment alone: consent to force a change through is not consent to
  // take standing authority.
  access: 'access',
  // A personal value uses the environment's reveal gate (personal-values ADR).
  personal: 'reveal',
  // A scheduled rotation (#148) consumes the publish window over the environment
  // and both its keys: it delegates publish authority to an unattended worker.
  rotation: 'publish',
  // Run-now and release-hold consume the same window, but are one act each, not a schedule.
  'rotation-run': 'publish',
  'rotation-release': 'publish',
};

/**
 * LEDE_NOUN is what the sentence "This confirms a …" names, by what the
 * assertion signs: a reveal is a disclosure, a publish is a publish, and a
 * change decision is neither.
 */
const LEDE_NOUN: Record<(typeof SIGNED_OPERATION)[CeremonyPurpose], string> = {
  reveal: 'disclosure',
  copy: 'copy of secret material out of this environment',
  publish: 'publish into a protected environment',
  approve: 'change decision',
  reject: 'change decision',
  bypass: 'change decision',
  access: 'emergency access decision',
};

/**
 * PURPOSE_LEDE overrides LEDE_NOUN where the signed operation's noun would be
 * false: a rotation signs `publish`, but its environment is never protected.
 */
const PURPOSE_LEDE: Partial<Record<CeremonyPurpose, string>> = {
  personal: 'change to your personal value',
  rotation: 'standing publish authority over these keys for a scheduled rotation',
  'rotation-run': 'one unscheduled publish of a new credential into these keys',
  'rotation-release': 'lifting a restore hold: held runs are settled and an active rotation publishes on its schedule again; a paused or halted one stays stopped',
};

export type CeremonyRequest = {
  purpose: CeremonyPurpose;
  /** Each key's classification, so the list can mark the secrets. */
  /** The environment the decision authorises, by id. */
  environmentId: string;
  /** The environment's human name, for the title. */
  environmentName: string;
  /** The historical revision a restore or pin reads, named in the title. */
  revision?: bigint;
  /** The enumerated unit: what the modal lists and what the challenge binds. */
  keys: ReadonlyArray<{ id: string; name: string; classification?: 'secret' | 'config' }>;
  /** The guard's state, which decides whether TOTP is on the table. */
  window: RevealWindow;
  /**
   * Only the account's own passkey or authenticator app may approve
   * (personal values): an identity provider approval is not offered.
   */
  possessionOnly?: boolean;
};

/**
 * Runs reauthentication for the requested purpose and calls onAuthorised after
 * success; ceremony failures are displayed in the dialog. For emergency access,
 * callers supply an empty key list. It must run on the owning instance, so a
 * workspace context shows guidance instead of a handoff.
 */
export function Ceremony({
  request,
  onAuthorised,
  onCancel,
}: {
  request: CeremonyRequest;
  onAuthorised: () => void;
  onCancel: () => void;
}) {
  const [code, setCode] = useSensitiveState('');
  // Which factor is mid-flight: every factor disables while one runs, but only
  // the running one relabels, so pressing the passkey never says "waiting for
  // your identity provider" on the OIDC button.
  const [pending, setPending] = useState<'passkey' | 'oidc' | 'totp' | null>(null);
  const busy = pending !== null;
  const [failure, setFailure] = useState<string | null>(null);
  const first = useRef<HTMLButtonElement>(null);
	const attemptGeneration = useRef(0);
	useEffect(() => () => {
		attemptGeneration.current += 1;
	}, []);
  // A workspace disclosure cannot run its ceremony here: a passkey assertion is
  // bound to THIS origin's relying-party id, and the remote would reject it. So
  // inside a workspace the modal hands off to the remote's own origin in a
  // popup (#71), where the remote runs its own locked ceremony and elevates the
  // workspace session, the same modal, a different executor.
  const workspace = useWorkspaceContext();
  const auth = useAuth();
  const assurance = auth.identity?.session.assurance;
  const oidcSession = assurance?.method.startsWith('oidc:') === true;
  const methods = useAuthMethods();
  const oidcProvider = useSessionOIDCProvider();
  const inventory = useTotpStatus();
  const possessionOnly = request.possessionOnly === true;
  const offersOIDC = !possessionOnly && request.window.totp_offered && oidcProvider !== null && inventory.data?.can_reauth_oidc === true;
  const offersTOTP = request.window.totp_offered && inventory.data?.confirmed === true;
  const noProof = inventory.isSuccess && !inventory.data.has_passkey && !offersTOTP && !offersOIDC &&
    (possessionOnly || !request.window.totp_offered || !inventory.data.can_reauth_oidc || methods.isSuccess);
  const signed = SIGNED_OPERATION[request.purpose];

  const attempt = async (factor: 'passkey' | 'oidc' | 'totp', run: () => Promise<void>) => {
	const generation = ++attemptGeneration.current;
    setPending(factor);
    setFailure(null);
    try {
      await run();
	  if (generation !== attemptGeneration.current) return;
      onAuthorised();
    } catch (err) {
	  if (generation !== attemptGeneration.current) return;
      setFailure(ceremonyRefusalText(err));
    } finally {
	  if (generation === attemptGeneration.current) setPending(null);
    }
  };

  /** Runs a passkey ceremony bound to the request's signed purpose, environment, and key IDs. */
  const onPasskey = () =>
    void attempt('passkey', () =>
      runPasskeyCeremony({
        operation: signed,
        environmentId: request.environmentId,
        keyIds: request.keys.map((k) => k.id),
      }),
    );

  const onCode = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    void attempt('totp', () => runTOTPCeremony(request.environmentId, code));
    setCode('');
  };

  const onOIDC = () => {
    if (oidcProvider === null) return;
    void attempt('oidc', async () => {
      // The popup's BroadcastChannel cannot cross into the app window; the
      // browser hop offers the identity provider at its far end.
      if (isAppMode()) await runAppReauth({ operation: signed, environmentId: request.environmentId, keyIds: request.keys.map((k) => k.id) });
      else await runOIDCCeremony(oidcProvider.slug, request.environmentId);
      await auth.refreshSession();
    });
  };

  const named = request.revision === undefined ? '' : ` r${String(request.revision)},`;
  const title = `${request.purpose === 'restore' && named !== '' ? `restore${named} an earlier revision of` : PURPOSE_VERB[request.purpose]} · ${request.environmentName}`;

  return (
    <Dialog
      title={title}
      lede={
        <>
          This confirms a <strong>{PURPOSE_LEDE[request.purpose] ?? LEDE_NOUN[signed]}</strong>, not your account security. It is separate from
          signing in and from any step-up you have already done.
          {workspace === null ? null : (
            <>
              {' '}
              You will authorise it on <span className="mono">{workspace.origin}</span>, the instance
              that holds this value, in a popup on its own origin.
            </>
          )}
        </>
      }
      initialFocus={first}
      // Escape is the platform's, not ours, but the close it fires has to
      // reach the caller, or the modal disappears while the act stays staged.
      onCancel={(event) => {
        event.preventDefault();
		if (busy) return;
		attemptGeneration.current += 1;
        onCancel();
      }}
    >
      {request.purpose === 'access' ? (
        <p className="ceremony__scope">
          One decision to take time-bound access in this environment without the required
          approvals. It is recorded as emergency access.
        </p>
      ) : (
        <>
          <p className="ceremony__scope">
            One decision over exactly the {request.keys.length}{' '}
            {request.keys.length === 1 ? 'key' : 'keys'} below.
            {request.purpose === 'restore' && request.keys.length > 1
              ? ' A restore compares the whole revision with what is published now, so this covers each secret key in either, changed or not.'
              : null}
          </p>
          <ul className="ceremony__keys" aria-label="Keys this decision covers">
            {request.keys.map((key) => (
              <li className="mono" key={key.id}>
                {key.classification === 'secret' ? (
                  <>
                    <Glyph name="lock" />{' '}
                    <span className="visually-hidden">secret </span>
                  </>
                ) : null}
                {key.name}
              </li>
            ))}
          </ul>
        </>
      )}

      {failure !== null ? (
        <Alert>{failure}</Alert>
      ) : null}

      {workspace === null ? (
        <>
          {noProof && possessionOnly ? (
            <Alert>
              This needs an authenticator app or passkey on your account. Add one under{' '}
              <a href="/settings?tab=factors">Settings › Security</a>, then try again.
            </Alert>
          ) : null}
          {possessionOnly ? (
            <CeremonyNotice glyph="passkey">
              Personal values take your own passkey or authenticator app. An identity provider approval cannot authorise them.
            </CeremonyNotice>
          ) : null}
          {noProof && !possessionOnly ? <Alert>This needs a second factor. Sign in through a provider that asserts one, or add an authenticator or password under <a href="/settings?tab=factors">Settings › Security</a>. {request.window.totp_offered ? 'Provider sign-in alone cannot authorise this operation.' : 'This policy requires an enrolled passkey.'}</Alert> : null}
          {inventory.isError ? <Alert>Your credential inventory could not be loaded. Close this dialog and try again.</Alert> : null}
          {oidcSession && request.window.totp_offered && methods.isError ? (
            <ProviderDiscoveryAlert onRetry={() => void methods.refetch()} />
          ) : null}
          {request.window.totp_offered ? null : (
            // Stated, never a disabled control. "Protected" and "the window is
            // set to 0" are different sentences and the human is owed whichever
            // one is true.
            <CeremonyNotice glyph="passkey">
              {request.window.protected
                ? 'This environment is protected, so every disclosure takes its own passkey ceremony. A code cannot authorise it.'
                : 'This environment allows no reauthentication window, so every disclosure takes its own passkey ceremony. A code cannot authorise it.'}
              {oidcSession && !possessionOnly
                ? ' Your identity provider cannot satisfy a per-disclosure gate; use a passkey.'
                : ''}
            </CeremonyNotice>
          )}

          {/* The row stays in the body, not in Dialog's `actions` slot: the
              window sentence and the code form sit BELOW it, and the slot
              would put the buttons under the form. Primary is still last. */}
          <div className="dialog__actions">
            <Button type="button" onClick={onCancel} disabled={busy}>
              Cancel
            </Button>
            {offersOIDC ? (
              <Button type="button" onClick={onOIDC} disabled={busy}>
                {pending === 'oidc' ? 'Waiting for your identity provider…' : `Re-authenticate with ${oidcProvider.display_name}`}
              </Button>
            ) : null}
            <Button
              variant="primary"
              type="button"
              ref={first}
              onClick={onPasskey}
              disabled={busy || !inventory.isSuccess || !inventory.data.has_passkey}
            >
              {pending === 'passkey' ? 'Waiting for your passkey…' : 'Use a passkey'}
            </Button>
          </div>

          {request.window.totp_offered && !request.window.single_decision ? (
            <p className="ceremony__window">
              Success opens a sliding reveal window. While it runs, non-protected disclosures skip
              this prompt; the permission check still runs on every disclosure.
            </p>
          ) : null}

          {offersTOTP ? (
            <form className="ceremony__totp" onSubmit={onCode}>
              <div className="field">
                <label htmlFor="ceremony-code">Or a code from your authenticator</label>
                <input
                  id="ceremony-code"
                  name="code"
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  value={code}
                  onChange={(e) => setCode(e.target.value)}
                />
              </div>
              <Button type="submit" disabled={busy || code.length < 6}>
                Authorise with a code
              </Button>
            </form>
          ) : null}
        </>
      ) : signed === 'access' ? (
        // Emergency access is taken on the instance that holds the policy, in
        // its own browser session; a workspace does not carry it.
        <Alert>Emergency access is taken on {workspace.origin} directly, not through a workspace.</Alert>
      ) : (
        <WorkspaceStepUp
          origin={workspace.origin}
          operation={signed}
          environmentId={request.environmentId}
          keyIds={request.keys.map((k) => k.id)}
          firstRef={first}
          onAuthorised={onAuthorised}
          onCancel={onCancel}
        />
      )}
    </Dialog>
  );
}

/**
 * WorkspaceStepUp is the modal's executor when the disclosure is a remote's.
 *
 * The elevation transaction is opened EAGERLY on mount, because the window that
 * completes it can only be opened from a real user gesture, a `window.open`
 * after an `await` is a blocked popup, so the network round trip happens first
 * and the button that opens the popup is synchronous to the click. On approval
 * the remote elevates this very workspace session in place (a rotated bearer,
 * the same session id), `openPrepared` installs it, and the caller resumes the
 * disclosure over the now-elevated transport.
 */
export function WorkspaceStepUp({
  origin,
  operation,
  environmentId,
  keyIds,
  firstRef,
  onAuthorised,
  onCancel,
}: {
  origin: string;
  operation: 'reveal' | 'copy' | 'publish' | 'approve' | 'reject' | 'bypass';
  environmentId: string;
  keyIds: readonly string[];
  firstRef: React.RefObject<HTMLButtonElement | null>;
  onAuthorised: () => void;
  onCancel: () => void;
}) {
  // The decision's key set as a STABLE dependency. `keyIds` is a fresh array on
  // every parent render, Ceremony rebuilds it from `request.keys.map(...)`, and
  // the matrix behind it re-renders every couple of seconds as signals poll, so
  // depending on the array identity would open a fresh handoff transaction on
  // the remote on every one of those renders and rate-limit the human out of
  // their own ceremony. The content, joined, changes only when the target does.
  const keySetKey = keyIds.join(',');
  const bearer = workspaceBearer(origin);
  const handoff = useWorkspaceHandoff(origin, {
    preparation:
      bearer === undefined
        ? {
            kind: 'refused',
            message:
              'This workspace is no longer connected. Reconnect to the remote and try again.',
          }
        : {
            kind: 'step-up',
            params: {
              session: bearer.session,
              operation,
              environment: environmentId,
              keySet: keySetKey === '' ? [] : keySetKey.split(','),
            },
          },
    onFailMessage: (error, stage) =>
      error instanceof WorkspaceError
        ? error.message
        : stage === 'prepare'
          ? 'The remote could not be reached to authorise this disclosure.'
          : 'The authorisation did not complete. Nothing was disclosed.',
    onAuthorised,
  });
  const { phase } = handoff;
  const authorising = phase.kind === 'authorising';
  const action = workspaceHandoffAction(handoff, {
    ready: `Continue to ${origin} to authorise`,
    authorising: 'Authorising…',
  });

  return (
    <>
      {phase.kind !== 'failed' ? null : (
        <Alert>{phase.message}</Alert>
      )}
      <div className="dialog__actions">
        <Button type="button" onClick={onCancel} disabled={authorising}>
          Cancel
        </Button>
        <Button
          variant="primary"
          type="button"
          ref={firstRef}
          onClick={action.onClick}
          disabled={action.disabled}
        >
          {action.label}
        </Button>
      </div>
    </>
  );
}
