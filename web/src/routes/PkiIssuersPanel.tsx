import { useId, useState } from 'react';

import { ApiError } from '../api/client.ts';
import {
  fetchIssuerCrl,
  pkiAdminRefusalText,
  useCreatePkiIssuer,
  useInstallPkiIssuerCertificate,
  usePkiIssuers,
  usePublishPkiIssuerCrl,
  useReleasePkiIssuerHold,
  useRetirePkiIssuer,
  useRevokePkiIssuer,
  useRotatePkiIssuer,
  type IssuerDraft,
  type PkiIssuer,
} from '../api/pki.ts';
import { Alert } from '../ui/Alert.tsx';
import { Badge } from '../ui/Badge.tsx';
import { Button } from '../ui/Button.tsx';
import { Input } from '../ui/Input.tsx';
import { Select } from '../ui/Select.tsx';
import { Sep } from '../ui/Sep.tsx';
import { SidePanel } from '../ui/SidePanel.tsx';
import { Textarea } from '../ui/Textarea.tsx';
import { Panel, TypedNameConfirm } from './Sections.tsx';
import { RetiringHint } from './RetiringHint.tsx';
import { retiringHint } from './retiringAlgorithm.ts';
import { selectOption } from './selectOption.ts';

const secondFactor = (error: unknown) => error instanceof ApiError && error.status === 403;

const ALGORITHMS = ['ecdsa-p256', 'ecdsa-p384', 'rsa-3072', 'rsa-4096'] as const;
const OFFLINE = '';

type Feedback = { failure: string | null; done: string | null };

/**
 * PkiIssuersPanel is the private-PKI certificate-authority lifecycle (#154), a
 * panel on `instance-admin`. Every row is one key version of a named issuer.
 * Only certificates, CSRs and public-key fingerprints are ever shown: a CA
 * private key never leaves the server, and there is no route that returns one.
 * Importing an existing CA key is a CLI act (`hikyo pki issuer import`), so a
 * key is never pasted into this page.
 */
export function PkiIssuersPanel() {
  const issuers = usePkiIssuers();
  const [feedback, setFeedback] = useState<Feedback>({ failure: null, done: null });
  const [crl, setCrl] = useState<{ label: string; pem: string } | null>(null);
  const report = (error: unknown, action: string) => setFeedback({ failure: pkiAdminRefusalText(error, action), done: null });
  const ok = (message: string) => setFeedback({ failure: null, done: message });
  const clear = () => setFeedback({ failure: null, done: null });
  // One side panel at a time: the create form, or one version's form.
  const [open, setOpen] = useState<'create' | { id: string; mode: RowMode } | null>(null);
  const rows = issuers.isSuccess ? issuers.data.issuers : [];
  const names = [...new Set(rows.map((issuer) => issuer.name))];

  return (
    <Panel id="instance-pki-issuers" title="Certificate authorities">
      <p>
        Private PKI issuers. Each row is one key version: rotation adds a version and keeps the
        previous one valid while its certificates run out. A root created here is for evaluation;
        in production, create an intermediate without a parent, sign its CSR with an offline root,
        and install the certificate.
      </p>
      {issuers.isPending ? <p role="status">Loading certificate authorities…</p> : null}
      {secondFactor(issuers.error) ? (
        <Alert>
          Reading certificate authorities needs instance-config and a second factor. If you hold
          it, present your authenticator code or passkey in the banner above.
        </Alert>
      ) : null}
      {issuers.isError && !secondFactor(issuers.error) ? (
        <Alert>{pkiAdminRefusalText(issuers.error, 'list the certificate authorities')}</Alert>
      ) : null}
      {open === null && feedback.failure !== null ? <Alert>{feedback.failure}</Alert> : null}
      {feedback.done !== null ? <Alert tone="done">{feedback.done}</Alert> : null}

      {issuers.isSuccess && rows.length === 0 ? (
        <p role="status">No certificate authorities yet. Create one below.</p>
      ) : null}
      {rows.map((issuer) => (
        <IssuerRow
          key={issuer.id}
          issuer={issuer}
          newest={rows.filter((row) => row.name === issuer.name).every((row) => Number(row.version) <= Number(issuer.version))}
          mode={open !== null && open !== 'create' && open.id === issuer.id ? open.mode : 'idle'}
          setMode={(mode) => setOpen(mode === 'idle' ? null : { id: issuer.id, mode })}
          failure={feedback.failure}
          onDone={ok}
          onFailure={report}
          onBusy={clear}
          onCrl={(label, pem) => setCrl({ label, pem })}
        />
      ))}

      {crl !== null ? (
        <Textarea
          label={`CRL of ${crl.label}`}
          mono
          rows={6}
          readOnly
          value={crl.pem}
          hint="Public material. Copy it to your CRL distribution point; Hikyo embeds that URL in the certificates it issues and never fetches it."
        />
      ) : null}

      <div className="actions">
        <Button
          type="button"
          variant="primary"
          onClick={() => {
            clear();
            setOpen('create');
          }}
        >
          Create a certificate authority
        </Button>
      </div>
      {open === 'create' ? (
        <CreateIssuerForm
          names={names}
          failure={feedback.failure}
          onClose={() => setOpen(null)}
          onDone={(message) => {
            setOpen(null);
            ok(message);
          }}
          onFailure={report}
          onBusy={clear}
        />
      ) : null}
      <code className="instance-cli">$ hikyo pki issuer import &lt;issuer&gt; --key-file &lt;path&gt; --cert-file &lt;path&gt;</code>
    </Panel>
  );
}

function stateTone(state: PkiIssuer['state']): 'neutral' | 'danger' {
  return state === 'revoked' || state === 'retired' ? 'danger' : 'neutral';
}

/** Shows one issuer version with actions allowed by its displayed state.
 * The newest flag controls rotation; retirement and revocation require name
 * confirmation, while CRL retrieval reports public PEM through onCrl. */
type RowMode = 'retire' | 'revoke' | 'install';

function IssuerRow({
  issuer,
  newest,
  mode,
  setMode,
  failure,
  onDone,
  onFailure,
  onBusy,
  onCrl,
}: {
  issuer: PkiIssuer;
  newest: boolean;
  mode: 'idle' | RowMode;
  setMode: (mode: 'idle' | RowMode) => void;
  /** The page's refusal sentence, shown inside this row's open panel. */
  failure: string | null;
  onDone: (message: string) => void;
  onFailure: (error: unknown, action: string) => void;
  onBusy: () => void;
  onCrl: (label: string, pem: string) => void;
}) {
  const [certificatePem, setCertificatePem] = useState('');
  const [chainPem, setChainPem] = useState('');
  const rotate = useRotatePkiIssuer();
  const retire = useRetirePkiIssuer();
  const revoke = useRevokePkiIssuer();
  const releaseHold = useReleasePkiIssuerHold();
  const install = useInstallPkiIssuerCertificate();
  const publish = usePublishPkiIssuerCrl();
  const version = Number(issuer.version);
  const label = `${issuer.name} v${String(version)}`;
  const signing = issuer.state === 'active' || issuer.state === 'retiring';
  // The open panel is modal, so a row button only ever runs from idle.
  const show = (next: RowMode) => {
    onBusy();
    setMode(next);
  };
  const failureAlert = failure !== null ? <Alert>{failure}</Alert> : null;

  return (
    <div className="settings-row settings-row--stacked" data-pki-issuer={label}>
      <div className="settings-row__copy">
        <span className="settings-row__title mono">{label}</span>
        <span className="settings-row__detail">
          {issuer.kind}<Sep />{issuer.origin}<Sep />{issuer.key_algorithm}<Sep />{issuer.subject_cn}
        </span>
        <span className="settings-row__detail mono">{issuer.key_fingerprint}</span>
        {issuer.not_after == null ? null : (
          <span className="settings-row__detail mono">valid until {new Date(issuer.not_after).toLocaleString()}</span>
        )}
        {issuer.restore_hold ? (
          <span className="settings-row__detail">
            Held after a restore: it issues nothing until you re-apply revocations made since the
            backup, then release the hold.
          </span>
        ) : null}
      </div>
      <span className="settings-row__spacer" />
      <Badge tone={stateTone(issuer.state)}>{issuer.state}</Badge>
      {issuer.restore_hold ? <Badge tone="danger">held</Badge> : null}
      <div className="actions">
        {newest && issuer.state !== 'pending' && issuer.state !== 'revoked' ? (
          <Button
            type="button"
            disabled={rotate.isPending}
            onClick={() => {
              onBusy();
              rotate.mutate(issuer.name, {
                onSuccess: (next) =>
                  onDone(
                    [
                      next.state === 'pending'
                        ? `Created ${next.name} v${String(Number(next.version))} pending: sign its CSR with the offline root and install it.`
                        : `Rotated ${next.name}: v${String(Number(next.version))} is active and the previous version is retiring.`,
                      // A rotation here keeps the algorithm; only the CLI can change
                      // it, and the server refuses that while a version is pending.
                      retiringHint([next.key_algorithm], `ecdsa-p384: ${next.state === 'pending' ? 'revoke this version, then ' : ''}rotate with the CLI and --key-algorithm`),
                    ].filter(Boolean).join(' '),
                  ),
                onError: (error) => onFailure(error, `rotate ${issuer.name}`),
              });
            }}
          >
            Rotate
          </Button>
        ) : null}
        {issuer.state === 'pending' ? (
          <Button type="button" variant="primary" onClick={() => show('install')}>
            Install certificate
          </Button>
        ) : null}
        {signing ? (
          <>
            <Button
              type="button"
              disabled={publish.isPending}
              onClick={() => {
                onBusy();
                publish.mutate(
                  { issuer: issuer.name, version },
                  {
                    onSuccess: () => onDone(`Published a fresh CRL for ${label}.`),
                    onError: (error) => onFailure(error, `publish the CRL of ${label}`),
                  },
                );
              }}
            >
              Publish CRL
            </Button>
            <Button
              type="button"
              onClick={() => {
                onBusy();
                fetchIssuerCrl(issuer.name, version).then(
                  (pem) => onCrl(label, pem),
                  (error: unknown) => onFailure(error, `read the CRL of ${label}`),
                );
              }}
            >
              View CRL
            </Button>
            <Button type="button" onClick={() => show('retire')}>
              Retire
            </Button>
          </>
        ) : null}
        {issuer.restore_hold ? (
          <Button
            type="button"
            disabled={releaseHold.isPending}
            onClick={() => {
              onBusy();
              releaseHold.mutate(issuer.name, {
                onSuccess: () => onDone(`Released the hold on ${issuer.name}: it issues again.`),
                onError: (error) => onFailure(error, `release the hold on ${issuer.name}`),
              });
            }}
          >
            Release hold
          </Button>
        ) : null}
        {issuer.state !== 'retired' && issuer.state !== 'revoked' ? (
          <Button type="button" variant="danger" onClick={() => show('revoke')}>
            Revoke (compromise)
          </Button>
        ) : null}
      </div>
      {issuer.csr_pem == null ? null : (
        <Textarea
          label={`CSR of ${label}`}
          mono
          rows={5}
          readOnly
          value={issuer.csr_pem}
          hint="Sign this with the offline root as a CA that may sign only leaves (pathlen 0, keyCertSign and cRLSign), then install the certificate."
        />
      )}
      {mode === 'install' ? (
        <SidePanel
          title={`Install certificate of ${label}`}
          onClose={() => {
            if (!install.isPending) setMode('idle');
          }}
        >
        {failureAlert}
        <fieldset className="machine__lock" disabled={install.isPending}>
          <Textarea
            label="Signed CA certificate (PEM)"
            mono
            rows={5}
            value={certificatePem}
            onChange={(event) => setCertificatePem(event.target.value)}
          />
          <Textarea
            label="Signing chain (PEM), ending with the offline root"
            mono
            rows={5}
            value={chainPem}
            onChange={(event) => setChainPem(event.target.value)}
          />
          <div className="actions">
            <Button
              type="button"
              variant="primary"
              disabled={certificatePem.trim() === '' || chainPem.trim() === ''}
              onClick={() =>
                install.mutate(
                  { issuer: issuer.name, certificatePem, chainPem },
                  {
                    onSuccess: () => {
                      setMode('idle');
                      onDone(`Installed ${label}: it is active now.`);
                    },
                    onError: (error) => onFailure(error, `install the certificate of ${label}`),
                  },
                )
              }
            >
              Verify and install
            </Button>
          </div>
        </fieldset>
        </SidePanel>
      ) : null}
      {mode === 'retire' ? (
        <SidePanel
          title={`Retire ${label}`}
          onClose={() => {
            if (!retire.isPending) setMode('idle');
          }}
        >
        {failureAlert}
        <TypedNameConfirm
          label="Retire this version"
          expect={issuer.name}
          action="Retire"
          busy={retire.isPending}
          hint={
            <>
              Retiring destroys the key of {label}. It is refused while the version still has live
              certificates. Type <span className="mono">{issuer.name}</span> to confirm.
            </>
          }
          onConfirm={() =>
            retire.mutate(
              { issuer: issuer.name, version },
              {
                onSuccess: () => {
                  setMode('idle');
                  onDone(`Retired ${label}; its key is destroyed.`);
                },
                onError: (error) => onFailure(error, `retire ${label}`),
              },
            )
          }
        />
        </SidePanel>
      ) : null}
      {mode === 'revoke' ? (
        <SidePanel
          title={`Revoke ${label}`}
          onClose={() => {
            if (!revoke.isPending) setMode('idle');
          }}
        >
        {failureAlert}
        <TypedNameConfirm
          label="Revoke this version as compromised"
          expect={issuer.name}
          action="Revoke"
          busy={revoke.isPending}
          hint={
            <>
              Revoking destroys the key of {label} and revokes every live certificate it signed
              (reason cACompromise). This cannot be undone. Type{' '}
              <span className="mono">{issuer.name}</span> to confirm.
            </>
          }
          onConfirm={() =>
            revoke.mutate(
              { issuer: issuer.name, version },
              {
                onSuccess: () => {
                  setMode('idle');
                  onDone(`Revoked ${label}; its certificates are revoked and its key is destroyed.`);
                },
                onError: (error) => onFailure(error, `revoke ${label}`),
              },
            )
          }
        />
        </SidePanel>
      ) : null}
    </div>
  );
}

/** Creates a root or intermediate, defaulting to a pending intermediate for
 * offline signing. names supplies the selectable online parents. */
function CreateIssuerForm({
  names,
  failure,
  onClose,
  onDone,
  onFailure,
  onBusy,
}: {
  names: readonly string[];
  failure: string | null;
  onClose: () => void;
  onDone: (message: string) => void;
  onFailure: (error: unknown, action: string) => void;
  onBusy: () => void;
}) {
  const create = useCreatePkiIssuer();
  const modeId = useId();
  const parentId = useId();
  const [draft, setDraft] = useState<IssuerDraft>({
    mode: 'intermediate',
    name: '',
    commonName: '',
    organization: '',
    keyAlgorithm: 'ecdsa-p384',
    ttlDays: 365,
    parent: OFFLINE,
    crlUrl: '',
  });
  const set = <K extends keyof IssuerDraft>(key: K, value: IssuerDraft[K]) => setDraft((current) => ({ ...current, [key]: value }));
  const ready = draft.name.trim() !== '' && draft.commonName.trim() !== '' && draft.ttlDays >= 1;

  return (
    <SidePanel
      title="Create a certificate authority"
      onClose={() => {
        if (!create.isPending) onClose();
      }}
    >
    {failure !== null ? <Alert>{failure}</Alert> : null}
    <fieldset className="machine__lock" disabled={create.isPending}>
      <div className="field">
        <label htmlFor={modeId}>Kind</label>
        <select id={modeId} value={draft.mode} onChange={(event) => set('mode', selectOption(['root', 'intermediate'] as const, event.target.value))}>
          <option value="intermediate">Intermediate</option>
          <option value="root">Evaluation root</option>
        </select>
      </div>
      <Input label="Name" mono value={draft.name} placeholder="issuing" onChange={(event) => set('name', event.target.value)} hint="Lowercase letters, digits and hyphens. Profiles name issuers by this." />
      <Input label="Common name" value={draft.commonName} onChange={(event) => set('commonName', event.target.value)} />
      <Input label="Organization (optional)" value={draft.organization} onChange={(event) => set('organization', event.target.value)} />
      <Select
        label="Key algorithm"
        value={draft.keyAlgorithm}
        hint={<RetiringHint chosen={[draft.keyAlgorithm]} replacement="ecdsa-p384" />}
        onChange={(event) => set('keyAlgorithm', selectOption(ALGORITHMS, event.target.value))}
      >
        {ALGORITHMS.map((algorithm) => (
          <option key={algorithm} value={algorithm}>
            {algorithm}
          </option>
        ))}
      </Select>
      <Input label="Lifetime (days)" inputMode="numeric" value={String(draft.ttlDays)} onChange={(event) => set('ttlDays', Number(event.target.value) || 0)} />
      {draft.mode === 'intermediate' ? (
        <div className="field">
          <label htmlFor={parentId}>Signed by</label>
          <select id={parentId} value={draft.parent} onChange={(event) => set('parent', event.target.value)}>
            <option value={OFFLINE}>An offline root (create a CSR)</option>
            {names.map((name) => (
              <option key={name} value={name}>
                {name}
              </option>
            ))}
          </select>
        </div>
      ) : null}
      <Input label="CRL distribution URL (optional)" mono value={draft.crlUrl} placeholder="https://pki.example.com/issuing.crl" onChange={(event) => set('crlUrl', event.target.value)} />
      <div className="actions">
        <Button
          type="button"
          variant="primary"
          disabled={!ready}
          onClick={() => {
            onBusy();
            create.mutate(draft, {
              onSuccess: (issuer) => {
                setDraft((current) => ({ ...current, name: '', commonName: '' }));
                onDone(
                  issuer.state === 'pending'
                    ? `Created ${issuer.name} pending: sign its CSR with the offline root, then install the certificate.`
                    : `Created ${issuer.name}; it is active.`,
                );
              },
              onError: (error) => onFailure(error, 'create the certificate authority'),
            });
          }}
        >
          Create
        </Button>
      </div>
    </fieldset>
    </SidePanel>
  );
}
