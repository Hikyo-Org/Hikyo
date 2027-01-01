import { useEffect, useId, useState, type FormEvent } from 'react';
import { useParams, useSearchParams } from 'react-router';

import {
  INCIDENT_SCOPES,
  incidentFailureText,
  isOpenItem,
  isReplacement,
  itemStateLabel,
  useIncident,
  useIncidentActions,
  useIncidentItems,
  useOpenIncident,
  useOpenIncidents,
  type Incident,
  type IncidentItem,
  type IncidentScope,
  notYetRun,
} from '../api/incidents.ts';
import { useSessionOIDCProvider, useTotpStatus } from '../api/account.ts';
import { isAppMode } from '../app/shell.ts';
import { runOIDCCeremony } from '../api/values.ts';
import { ApiError } from '../api/client.ts';
import { useSensitiveState } from '../api/sensitiveMutation.ts';
import { formatWhen } from '../lib/formatWhen.ts';
import { Alert } from '../ui/Alert.tsx';
import { Badge, type BadgeTone } from '../ui/Badge.tsx';
import { Button } from '../ui/Button.tsx';
import { Input } from '../ui/Input.tsx';
import { Select } from '../ui/Select.tsx';
import { TableScroll } from '../ui/TableScroll.tsx';
import { ConsequencesDialog, Panel } from './Sections.tsx';
import { useFeedback } from './useFeedback.ts';

/**
 * Incident containment (#1039): open an incident on an account, organisation,
 * project or adapter, then work its ledger. The page shows what the server
 * names: an item refused by its owner reads differently from one that has not
 * run yet, and a rotation item shows the rotation's own state as the server
 * read it when the page loaded.
 */

const SCOPE_LABEL: Readonly<Record<IncidentScope, string>> = {
  account: 'Account',
  org: 'Organisation',
  project: 'Project',
  adapter: 'Deployment adapter',
};

function narrowScope(value: string): IncidentScope {
  return INCIDENT_SCOPES.find((scope) => scope === value) ?? 'account';
}

/** The label for a server scope kind; an unknown kind (the enum is open) shows as its own word. */
export function scopeLabel(value: string): string {
  const known = INCIDENT_SCOPES.find((scope) => scope === value);
  return known === undefined ? value : SCOPE_LABEL[known];
}

/** A ledger closed with residuals still has unresolved items: it is not the green of a clean close. */
function statusTone(status: string): BadgeTone {
  if (status === 'closed') return 'ok';
  if (status === 'closed_with_residuals') return 'danger';
  return 'changed';
}

/** An account the incident contained and still holds, by the server's live read: the one place a release is offered. */
function isHeldContainment(item: IncidentItem): boolean {
  return item.owner_function === 'account.contain' && item.object_kind === 'account' && item.outcome === 'done' && item.held === true;
}

function itemTone(item: IncidentItem): BadgeTone {
  if (item.refused || item.outcome === 'blocked') return 'danger';
  if (item.outcome === 'done' || item.outcome === 'attested') return 'ok';
  if (item.outcome === 'out_of_scope') return 'neutral';
  return 'changed';
}

const REASON_TEXT: Readonly<Record<string, string>> = {
  owner_failed: 'The owner refused this item.',
  owner_unconfirmed: 'The owner did not confirm it.',
  needs_another_operator: 'Another operator must act.',
  enumeration_truncated: 'The enumeration was cut short.',
  upstream_not_observable: 'The upstream cannot be observed.',
  no_revoke_owner: 'Nothing here can revoke it.',
};

/** One answer for an unknown account and for missing authority, so it says nothing about which accounts exist. */
const ACCOUNT_REFUSED =
  'No such account, or you lack credential-reset where it holds access: its organisation, or the instance when it spans several. A session that did not pass multi-factor sign-in is answered the same way.';

function IncidentLinks({ incidents, onSelect }: { incidents: readonly Incident[]; onSelect: (id: string) => void }) {
  return (
    <ul className="incident__resume-items">
      {incidents.map((incident) => (
        <li key={incident.id}>
          <Button type="button" onClick={() => onSelect(incident.id)}>
            {scopeLabel(incident.scope_kind)} <span className="mono">{incident.scope_id}</span>
          </Button>
          {' '}opened <time dateTime={incident.opened_at}>{formatWhen(incident.opened_at)}</time>
        </li>
      ))}
    </ul>
  );
}

function OpenIncidents({ org, onSelect }: { org: string; onSelect: (id: string) => void }) {
  const list = useOpenIncidents(org);
  const [instanceAsked, setInstanceAsked] = useState(false);
  const instance = useOpenIncidents(undefined, instanceAsked);
  return (
    <Panel id="incident-list" title="Open incidents">
      {list.isPending ? <p role="status">Loading open incidents…</p> : null}
      {list.isError ? <Alert>{incidentFailureText(list.error)}</Alert> : null}
      {list.data === undefined || list.isError ? null : list.data === null || list.data.length === 0
        ? <p role="status">No open incident in this organisation that you may work.</p>
        : <IncidentLinks incidents={list.data} onSelect={onSelect} />}
      {!instanceAsked ? (
        <div className="actions">
          <Button type="button" onClick={() => setInstanceAsked(true)}>Show instance-wide incidents</Button>
        </div>
      ) : (
        <>
          <h3>Instance-wide</h3>
          {instance.isPending ? <p role="status">Loading instance-wide incidents…</p> : null}
          {instance.isError ? <Alert>{incidentFailureText(instance.error)}</Alert> : null}
          {instance.data === undefined || instance.isError ? null : instance.data === null || instance.data.length === 0
            ? <p role="status">No instance-wide incident that you may work.</p>
            : <IncidentLinks incidents={instance.data} onSelect={onSelect} />}
        </>
      )}
    </Panel>
  );
}

/** What to do about values already delivered, which nothing here can recall. */
function RotationSteps() {
  return (
    <section aria-labelledby="incident-rotate">
      <h3 id="incident-rotate">Rotate delivered values</h3>
      <p>Nothing recalls a value already delivered. For each secret the scope could read:</p>
      <ol>
        <li>List the keys of every environment in scope, and check deliveries and reveals in the audit log.</li>
        <li>Issue a new value at the system that accepts it, and revoke the old one there.</li>
        <li>Store the new value and publish it, or run the key&apos;s scheduled rotation now.</li>
        <li>Restart the consumers so they fetch it.</li>
      </ol>
    </section>
  );
}

function OpenForm({ org, onOpened }: { org: string; onOpened: (id: string) => void }) {
  const open = useOpenIncident();
  const [scope, setScope] = useState<IncidentScope>('account');
  const [principal, setPrincipal] = useState('');
  const [project, setProject] = useState('');
  const [adapter, setAdapter] = useState('');
  const submit = (event: FormEvent) => {
    event.preventDefault();
    open.mutate({ scope, principal: principal.trim(), org, project: project.trim(), adapter: adapter.trim() }, {
      onSuccess: (incident) => onOpened(incident.id),
    });
  };
  return (
    <Panel id="incident-open" title="Open an incident">
      <p className="settings-note">
        Opening lists what the scope leaves behind. A scope with an open incident is enumerated again and only the missing
        objects are added.
      </p>
      <form className="form" onSubmit={submit}>
        <Select label="Scope" value={scope} onChange={(event) => setScope(narrowScope(event.target.value))}>
          {INCIDENT_SCOPES.map((value) => <option key={value} value={value}>{SCOPE_LABEL[value]}</option>)}
        </Select>
        {scope === 'account' ? <Input label="Account principal" mono value={principal} onChange={(event) => setPrincipal(event.target.value)} required /> : null}
        {scope === 'project' || scope === 'adapter' ? <Input label="Project" mono value={project} onChange={(event) => setProject(event.target.value)} required /> : null}
        {scope === 'adapter' ? <Input label="Adapter" mono value={adapter} onChange={(event) => setAdapter(event.target.value)} required /> : null}
        {scope === 'account' ? null : <p className="field__hint">Organisation: <span className="mono">{org}</span></p>}
        {open.isError ? <Alert>{scope === 'account' && open.error instanceof ApiError && open.error.status === 404 ? ACCOUNT_REFUSED : incidentFailureText(open.error)}</Alert> : null}
        <div className="actions">
          <Button type="submit" variant="primary" disabled={open.isPending}>{open.isPending ? 'Opening…' : 'Open incident'}</Button>
        </div>
      </form>
    </Panel>
  );
}

export function Counts({ incident }: { incident: Incident }) {
  const counts = incident.counts;
  const entries: readonly (readonly [string, number])[] = [
    ['Not yet run', notYetRun(counts)],
    ['Refused', counts.refused],
    ['Unconfirmed', counts.unknown],
    ['Blocked', counts.blocked],
    ['Done', counts.done],
    ['Attested', counts.attested],
    ['Out of scope', counts.out_of_scope],
  ];
  return (
    <dl className="incident__counts">
      {entries.map(([label, value]) => (
        <div key={label}><dt>{label}</dt><dd>{value}</dd></div>
      ))}
    </dl>
  );
}

function Ledger({ id }: { id: string }) {
  const incident = useIncident(id);
  const items = useIncidentItems(id);
  const actions = useIncidentActions(id);
  const [releasing, setReleasing] = useState<IncidentItem | null>(null);
  const [attesting, setAttesting] = useState<IncidentItem | null>(null);
  // The open items when the close dialog opened. A refused close can add items, and the
  // same dialog must not accept those.
  const [closing, setClosing] = useState<readonly IncidentItem[] | null>(null);
  const feedback = useFeedback((error) => (releasing === null && closing === null && error instanceof ApiError && error.detail === 'no_proof_credential' && (signInProvider !== null || inventory === undefined)
    ? signInProvider !== null
      ? 'Your sign-in for this incident no longer counts. Confirm again to sign in afresh.'
      // The factor read failed, so the dialog could not offer the sign-in.
      : 'Your account has no password or authenticator to confirm this. Reload the page: it may offer a new sign-in at your identity provider. Otherwise ask another responder with one to resume the incident.'
    : incidentFailureText(error, closing !== null ? 'close' : releasing === null ? 'resume' : 'release')));
  // The open items the operator is shown while confirming, frozen when the dialog opens.
  const [resuming, setResuming] = useState<readonly IncidentItem[] | null>(null);
  const [proof, setProof] = useSensitiveState('');
  // With no password and no authenticator, a fresh sign-in at the OIDC provider
  // is the resume proof (#1590). Release still needs one of the two.
  const oidcProvider = useSessionOIDCProvider();
  const factors = useTotpStatus();
  const inventory = factors.data;
  const needsSignIn = inventory?.has_password === false && !inventory.confirmed && !inventory.has_passkey && inventory.can_reauth_oidc;
  const signInProvider = !isAppMode() && needsSignIn ? oidcProvider : null;
  // What the dialog cannot ask for yet, or never here: no proof field is shown then. A failed
  // read shows the field: an account may have a proof, and the server decides.
  const proofBlocked = factors.isPending || (needsSignIn && !isAppMode() && oidcProvider === null)
    ? 'Checking how your account confirms this. If this does not finish, reload the page.'
    : needsSignIn && isAppMode()
      ? 'Your account confirms this with a new sign-in at your identity provider. The desktop app cannot do that: open this incident in a browser.'
      : null;
  // The running sign-in, so Cancel can end it.
  const [signingIn, setSigningIn] = useState<AbortController | null>(null);
  // Leaving the page ends it too.
  useEffect(() => () => signingIn?.abort(), [signingIn]);
  const proofId = useId();

  const confirmResume = async (shown: readonly IncidentItem[]) => {
    if (signingIn !== null || proofBlocked !== null || (signInProvider === null && proof === '')) return;
    const sent = signInProvider === null ? proof : '';
    setProof('');
    if (signInProvider !== null) {
      feedback.clear();
      const cancel = new AbortController();
      setSigningIn(cancel);
      try {
        // A full-page redirect would lose this dialog, so a popup is required.
        await runOIDCCeremony(signInProvider.slug, `incident:${id}`, { requirePopup: true, signal: cancel.signal });
      } catch (error) {
        if (!cancel.signal.aborted) feedback.report(error);
        return;
      } finally {
        setSigningIn(null);
      }
      // Cancel can land after the popup returned, while the session is still
      // being re-read; resume cannot be undone.
      if (cancel.signal.aborted) return;
    }
    actions.resume.mutate({ proof: sent, items: shown }, {
      onSuccess: (r) => {
        setResuming(null);
        feedback.ok(`Resume ran ${r.examined} items: ${r.confirmed} confirmed, ${r.failed} refused, ${r.blocked} blocked, ${r.unconfirmed} unconfirmed.${r.stale > 0 ? ` Not recorded, because the item or incident changed: ${r.stale}. Check the ledger below.` : ''}`);
      },
      onError: (error) => {
        feedback.report(error);
        // The open items changed since they were listed: show the current ones and
        // make the operator confirm them again; nothing is retried automatically.
        if (error instanceof ApiError && error.status === 409) {
          void items.refetch().then((fresh) => {
            const current = (fresh.data ?? []).filter(isOpenItem);
            setResuming(current.length === 0 ? null : current);
          });
        }
      },
    });
  };

  if (incident.isPending || items.isPending) return <p role="status">Loading the incident…</p>;
  if (incident.isError) return <Alert>{incidentFailureText(incident.error)}</Alert>;
  if (items.isError) return <Alert>{incidentFailureText(items.error)}</Alert>;
  const live = incident.data.status === 'open';
  const open = items.data.filter(isOpenItem);
  const closingStale = closing !== null && !sameItems(closing, open);

  return (
    <Panel id="incident-ledger" title="Incident ledger">
      <p>
        <Badge tone={statusTone(incident.data.status)}>{incident.data.status.replaceAll('_', ' ')}</Badge>{' '}
        {scopeLabel(incident.data.scope_kind)} <span className="mono">{incident.data.scope_id}</span>
        {' '}opened <time dateTime={incident.data.opened_at}>{formatWhen(incident.data.opened_at)}</time>
      </p>
      <Counts incident={incident.data} />
      {feedback.done === null ? null : <Alert tone="done">{feedback.done}</Alert>}
      {feedback.failure === null ? null : <Alert>{feedback.failure}</Alert>}
      {live ? (
        <div className="actions">
          <Button
            type="button"
            variant="primary"
            disabled={actions.resume.isPending || open.length === 0}
            onClick={() => { feedback.clear(); setProof(''); setResuming(open); }}
          >
            {actions.resume.isPending ? 'Resuming…' : 'Resume open items'}
          </Button>
          <Button type="button" variant="danger" disabled={actions.close.isPending} onClick={() => { feedback.clear(); setClosing(open); }}>
            {open.length === 0 ? 'Close incident' : 'Close with residuals'}
          </Button>
        </div>
      ) : null}
      {items.data.length === 0 ? <p role="status">This incident has no items.</p> : (
        <TableScroll aria-label="Incident items">
          <table className="values__table incident__items">
            <caption className="visually-hidden">Ledger items of the incident</caption>
            <thead><tr>
              <th scope="col">Object</th><th scope="col">State</th><th scope="col">Rotation</th><th scope="col">Detail</th><th scope="col"><span className="visually-hidden">Actions</span></th>
            </tr></thead>
            <tbody>
              {items.data.map((item) => (
                <tr key={item.id}>
                  <td>{item.object_kind}{item.object_name === undefined ? null : <p>{item.object_name}</p>}<p className="field__hint mono" title={item.id}>{item.object_id}</p></td>
                  <td><Badge tone={itemTone(item)}>{itemStateLabel(item)}</Badge></td>
                  <td>{item.object_state === undefined ? '' : <Badge tone={item.object_state === 'active' ? 'ok' : item.object_state === 'gone' ? 'neutral' : 'danger'} mono>{item.object_state}</Badge>}</td>
                  <td>{live && isReplacement(item) ? 'Attest it if you know it, or revoke it by hand.' : item.reason === undefined ? '' : (REASON_TEXT[item.reason] ?? item.reason)}</td>
                  <td>
                    {live && isHeldContainment(item) ? (
                      <Button type="button" disabled={actions.release.isPending} onClick={() => { feedback.clear(); setProof(''); setReleasing(item); }}>
                        Release <span className="visually-hidden">{item.object_id}</span>
                      </Button>
                    ) : null}
                    {live && item.attestable ? (
                      <Button type="button" disabled={actions.attest.isPending} onClick={() => { feedback.clear(); setAttesting(item); }}>
                        Attest <span className="visually-hidden">{item.object_id}</span>
                      </Button>
                    ) : null}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </TableScroll>
      )}
      {items.data.some((item) => item.object_kind === 'delivered_plaintext') ? <RotationSteps /> : null}
      {resuming === null ? null : (
        <ConsequencesDialog
          title="Resume these items?"
          confirmLabel="Run open items"
          waiting={signingIn === null ? proofBlocked : 'Signing in…'}
          busyLabel="Resuming…"
          busy={actions.resume.isPending}
          failure={feedback.failure}
          onCancel={() => { signingIn?.abort(); setResuming(null); setProof(''); feedback.clear(); }}
          onConfirm={() => { void confirmResume(resuming); }}
        >
          <p>Resume runs each open item below through its owner function once. It contains the affected scope and cannot be undone.</p>
          <ul className="incident__resume-items">
            {resuming.map((item) => (
              <li key={item.id}>{item.object_kind} {item.object_name === undefined ? null : `${item.object_name} `}<span className="mono">{item.object_id}</span>: {itemStateLabel(item)}</li>
            ))}
          </ul>
          {proofBlocked !== null ? null : signInProvider === null ? (
            <div className="field">
              <label htmlFor={`${proofId}-proof`}>Code or password</label>
              <input id={`${proofId}-proof`} name="proof" type="password" autoComplete="one-time-code" required
                value={proof} onChange={(event) => setProof(event.target.value)} />
              <p className="settings-note">Confirm with your authenticator code if you have one, otherwise your password. A one-time code is spent by this resume; a password is checked fresh each time.</p>
            </div>
          ) : (
            <p className="settings-note">Confirming opens {signInProvider.display_name} to sign you in again. That sign-in is spent by this resume.</p>
          )}
        </ConsequencesDialog>
      )}
      {releasing === null ? null : (
        <ConsequencesDialog
          title="Release this account?"
          confirmLabel="Release account"
          busyLabel="Releasing…"
          busy={actions.release.isPending}
          failure={feedback.failure}
          onCancel={() => { setReleasing(null); setProof(''); feedback.clear(); }}
          onConfirm={() => {
            if (proof === '') return;
            const sent = proof;
            setProof('');
            actions.release.mutate({ proof: sent, principal: releasing.object_id }, {
              onSuccess: () => {
                setReleasing(null);
                feedback.ok('Account released. It restores no session or grant: the person signs in again.');
              },
              onError: feedback.report,
            });
          }}
        >
          <p>Release lifts the containment of <span className="mono">{releasing.object_id}</span>. A password account needs a credential established while this incident holds it, and every linked identity needs an attested item; it restores no session, grant or delegation.</p>
          <div className="field">
            <label htmlFor={`${proofId}-release-proof`}>Code or password</label>
            <input id={`${proofId}-release-proof`} name="proof" type="password" autoComplete="one-time-code" required
              value={proof} onChange={(event) => setProof(event.target.value)} />
            <p className="settings-note">Confirm with your authenticator code if you have one, otherwise your password. A one-time code is spent by this release; a password is checked fresh each time.</p>
          </div>
        </ConsequencesDialog>
      )}
      {attesting === null ? null : (
        <ConsequencesDialog
          title="Attest this item?"
          confirmLabel="Attest item"
          busyLabel="Attesting…"
          busy={actions.attest.isPending}
          failure={feedback.failure}
          onCancel={() => { setAttesting(null); feedback.clear(); }}
          onConfirm={() => actions.attest.mutate(attesting.id, {
            onSuccess: () => { setAttesting(null); feedback.ok('Item attested. It is recorded as stated by you, not confirmed by its owner.'); },
            onError: feedback.report,
          })}
        >
          <p>Record that <span className="mono">{attesting.object_id}</span> ({attesting.object_kind}) was dealt with outside this system.</p>
          <p>An attestation is your statement. The owner function did not confirm it, and the ledger names you as the one who stated it.</p>
        </ConsequencesDialog>
      )}
      {closing === null ? null : (
        <ConsequencesDialog
          title={closing.length === 0 ? 'Close this incident?' : 'Close with residuals?'}
          confirmLabel={closing.length === 0 ? 'Close incident' : 'Close with residuals'}
          busyLabel="Closing…"
          busy={actions.close.isPending}
          stale={closingStale}
          failure={feedback.failure}
          onCancel={() => { setClosing(null); feedback.clear(); }}
          onConfirm={() => actions.close.mutate(closing.length > 0, {
            onSuccess: () => { setClosing(null); feedback.ok('Incident closed.'); },
            onError: feedback.report,
          })}
        >
          {closingStale
            ? <p>The open items changed. Cancel and check them first.</p>
            : closing.length === 0
            ? <p>Every item is resolved. Closing ends the ledger.</p>
            : <p>{open.length} items are still open. They stay listed as residuals and the incident is recorded as closed with residuals.</p>}
        </ConsequencesDialog>
      )}
    </Panel>
  );
}

function sameItems(a: readonly IncidentItem[], b: readonly IncidentItem[]): boolean {
  // The server lists items in id order.
  return a.length === b.length && a.every((item, i) => item.id === b[i]?.id);
}

export function Incidents() {
  const { org = '' } = useParams();
  const [params, setParams] = useSearchParams();
  const id = params.get('incident') ?? '';
  return (
    <div className="page page--chrome incident">
      <h1>Incident containment</h1>
      <p className="page__lede">
        Contain an affected scope and follow what remains. Opening lists what the scope leaves behind. Until you
        close an account, organisation or project incident, new grants, access rules, credentials and some settings there need a responder. Resuming does the work, after you confirm the listed items and prove your account again. Requires credential-reset at the incident&apos;s
        organisation, or at the instance for an incident that spans several organisations or none, and a session that passed
        multi-factor sign-in: a weaker session sees the same answer as for an incident that does not exist. Session reset and
        local secret removal are not full containment: unresolved items stay listed until an owner confirms them or you
        attest them.
      </p>
      <OpenIncidents org={org} onSelect={(chosen) => setParams({ incident: chosen })} />
      <OpenForm org={org} onOpened={(opened) => setParams({ incident: opened })} />
      {id === '' ? null : <Ledger key={id} id={id} />}
    </div>
  );
}
