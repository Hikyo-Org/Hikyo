import { useQueryClient } from '@tanstack/react-query';
import { FileInputFallback } from '../app/FileInputFallback.tsx';
import { useEffect, useId, useRef, useState, type ReactNode } from 'react';
import {
  applyBundle,
  bundleRefusalText,
  checkBundle,
  definitionsExportPath,
  planBundle,
  readDefinitionsFile,
  type DefinitionsBundle,
  type DefinitionsDiff,
  type DefinitionsPlan,
} from '../api/definitions-bundle.ts';
import { WideningReauthFailure } from '../api/rules.ts';
import { TIGHTEN_ADVISORY } from '../api/matrix.ts';
import { ApiError, type RefusalFinding } from '../api/client.ts';
import { GIT_DEFINITIONS_NOTICE, type DefinitionsSettings } from '../api/definitions.ts';
import { useEnvironments } from '../api/settings.ts';
import { useTransport, useWorkspaceContext } from '../api/transport.tsx';
import { isDemo } from '../demo/config.ts';
import { Alert } from '../ui/Alert.tsx';
import { Button } from '../ui/Button.tsx';
import { Checkbox } from '../ui/Checkbox.tsx';
import { Dialog } from '../ui/Dialog.tsx';
import { Sep } from '../ui/Sep.tsx';
import { ConsequencesDialog } from './Sections.tsx';
import { ScanBlockDialog } from './ScanBlockDialog.tsx';
import { DEFINITIONS_PLAN_WIDENING_COPY, WideningConfirmDialog, type WideningRefusal } from './accessRules/WideningConfirmDialog.tsx';
import { DownloadLink } from '../app/DownloadLink.tsx';

type Props = { org: string; project: string; settings: DefinitionsSettings };

export function DefinitionsBundlePanel({ org, project, settings }: Props) {
  const [open, setOpen] = useState(false);
  const workspace = useWorkspaceContext();
  const path = definitionsExportPath({ org, project });
  return (
    <>
      {/* Three buttons: one `.actions` row under the copy. */}
      <div className="settings-row settings-row--stacked">
        <div className="settings-row__copy">
          <span className="settings-row__title">Definitions bundle</span>
          <span className="settings-row__detail">
            download, compare and review catalogue changes from a file
          </span>
          {workspace === null ? null : (
            <span className="settings-row__detail">Open settings on the instance itself to download a bundle.</span>
          )}
        </div>
        <div className="actions">
          {workspace === null ? (
            <>
              {isDemo ? (
                <>
                  <Button type="button" disabled title="Downloads are unavailable in the demo">
                    Download definitions bundle
                  </Button>
                  <Button type="button" disabled title="Downloads are unavailable in the demo">
                    Download portable bundle
                  </Button>
                </>
              ) : (
                <>
                  <DownloadLink href={path} filename="definitions.json">
                    Download definitions bundle
                  </DownloadLink>
                  <DownloadLink href={`${path}?portable=true`} filename="definitions-portable.json">
                    Download portable bundle
                  </DownloadLink>
                </>
              )}
            </>
          ) : null}
          <Button type="button" onClick={() => setOpen(true)}>
            Check a bundle
          </Button>
        </div>
      </div>
      {open ? (
        <BundleDialog
          key={`${org}/${project}`}
          org={org}
          project={project}
          settings={settings}
          onClose={() => setOpen(false)}
        />
      ) : null}
    </>
  );
}

function BundleDialog({ org, project, settings, onClose }: Props & { onClose: () => void }) {
  const fileId = useId();
  const fileInput = useRef<HTMLInputElement>(null);
  const transport = useTransport();
  const queries = useQueryClient();
  const [bundle, setBundle] = useState<DefinitionsBundle | null>(null);
  const [checked, setChecked] = useState<Awaited<ReturnType<typeof checkBundle>> | null>(null);
  const [plan, setPlan] = useState<DefinitionsPlan | null>(null);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);
  const [done, setDone] = useState<string | null>(null);
  const [confirm, setConfirm] = useState(false);
  const [allowDelete, setAllowDelete] = useState(false);
  const [scan, setScan] = useState<{
    findings: readonly RefusalFinding[];
    action: 'plan' | 'apply';
  } | null>(null);
  // An apply refused because the plan's folder moves give people new access
  // through their access rules (ADR D9): the refusal, the acknowledgement
  // tokens that apply carried (a confirm resends them), and a refused confirm.
  const [widening, setWidening] = useState<{
    refusal: WideningRefusal;
    tokens: readonly string[];
    failure: string | null;
  } | null>(null);
  const active = useRef<AbortController | null>(null);
  useEffect(() => () => active.current?.abort(), []);
  const begin = () => {
    active.current?.abort();
    const controller = new AbortController();
    active.current = controller;
    setBusy(true);
    setFailure(null);
    setDone(null);
    return controller.signal;
  };
  const refused = (error: unknown, action?: 'plan' | 'apply') => {
    if (
      error instanceof ApiError &&
      error.status !== 404 &&
      error.findings.length > 0 &&
      action !== undefined
    )
      setScan({ findings: error.findings, action });
    setFailure(bundleRefusalText(error, action === 'apply' ? 'apply' : 'check'));
  };
  const selectFile = async (file: File | undefined) => {
    const signal = begin();
    setBundle(null);
    setChecked(null);
    setPlan(null);
    setAllowDelete(false);
    setScan(null);
    try {
      if (file === undefined) return;
      const parsed = await readDefinitionsFile(file);
      if (!signal.aborted) setBundle(parsed);
    } catch (error) {
      if (!signal.aborted)
        setFailure(error instanceof Error ? error.message : 'The file could not be read.');
    } finally {
      if (!signal.aborted) setBusy(false);
    }
  };
  const check = async () => {
    if (bundle === null) return;
    const signal = begin();
    setChecked(null);
    setPlan(null);
    setAllowDelete(false);
    try {
      const result = await checkBundle({ org, project }, bundle, transport, signal);
      if (!signal.aborted) setChecked(result);
    } catch (error) {
      if (!signal.aborted) refused(error);
    } finally {
      if (!signal.aborted) setBusy(false);
    }
  };
  const createPlan = async (tokens: readonly string[] = []) => {
    if (bundle === null || checked === null) return;
    const signal = begin();
    setPlan(null);
    setAllowDelete(false);
    try {
      const result = await planBundle({ org, project }, bundle, transport, signal, tokens);
      if (!signal.aborted) {
        setPlan(result.plan);
        setScan(null);
      }
    } catch (error) {
      if (!signal.aborted) refused(error, 'plan');
      if (tokens.length > 0) throw error;
    } finally {
      if (!signal.aborted) setBusy(false);
    }
  };
  const apply = async (tokens: readonly string[] = [], confirmWidening: readonly string[] = []) => {
    if (plan === null) return;
    if (settings.definitions_source !== 'db') {
      setConfirm(false);
      setFailure(
        'Browser apply is refused for this Git-managed project. Apply from the repository.',
      );
      return;
    }
    const signal = begin();
    try {
      const result = await applyBundle(
        { org, project },
        plan,
        allowDelete,
        transport,
        signal,
        tokens,
        confirmWidening,
      );
      if (!signal.aborted) {
        setConfirm(false);
        setWidening(null);
        setPlan(null);
        setChecked(null);
        setBundle(null);
        if (fileInput.current !== null) fileInput.current.value = '';
        setScan(null);
        const tightened = result.tightened ?? [];
        setDone(
          `Definitions applied at revision ${result.revision}. Published environments: ${result.published.join(', ') || 'none (no changes)'}.` +
            (tightened.length === 0 ? '' : ` Reclassified ${tightened.join(', ')} as secret. ${TIGHTEN_ADVISORY}`),
        );
        void queries.invalidateQueries();
      }
    } catch (error) {
      if (signal.aborted) {
        if (tokens.length > 0) throw error;
        return;
      }
      if (error instanceof WideningReauthFailure && confirmWidening.length === 0) {
        // Refused before the ceremony and not resent: the apply dialog stays open and says why.
        setFailure(bundleRefusalText(error, 'apply'));
        if (tokens.length > 0) throw error;
        return;
      }
      setConfirm(false);
      // Widening goes to its own confirmation, whichever apply met it (the
      // first, a scanner override, or a confirm the server refused again).
      if (error instanceof ApiError && error.status === 409 && error.widening !== undefined) {
        setScan(null);
        setWidening({
          refusal: error.widening,
          tokens,
          failure:
            confirmWidening.length === 0
              ? null
              : 'The people gaining access changed since you reviewed them. Review and confirm again.',
        });
        return;
      }
      if (confirmWidening.length > 0) {
        setWidening((current) =>
          current === null ? null : { ...current, failure: bundleRefusalText(error, 'apply') },
        );
        return;
      }
      refused(error, 'apply');
      if (tokens.length > 0) throw error;
    } finally {
      if (!signal.aborted) setBusy(false);
    }
  };
  const git = settings.definitions_source === 'git';
  return (
    <Dialog
      title="Definitions bundle"
      lede="Compare a file, review its immutable impact plan, then publish atomically."
      size="wide"
      onCancel={(event) => {
        event.preventDefault();
        onClose();
      }}
      actions={
        <Button type="button" onClick={onClose}>
          Close
        </Button>
      }
    >
      <div className="definitions-bundle__body">
        {git ? (
          <Alert>
            {monoCommands(GIT_DEFINITIONS_NOTICE)} Checking and planning stay available here;
            browser apply is refused.
          </Alert>
        ) : null}
        {git && settings.last_apply !== undefined ? (
          <LastApplyProvenance lastApply={settings.last_apply} />
        ) : null}
        {failure === null ? null : <Alert>{failure}</Alert>}
        {done === null ? null : <Alert tone="done">{done}</Alert>}
        <div className="field">
          <label htmlFor={fileId}>Definitions bundle file (JSON, up to 1 MiB)</label>
          <input
            id={fileId}
            ref={fileInput}
            type="file"
            accept=".json,application/json"
            disabled={busy}
            onChange={(event) => void selectFile(event.currentTarget.files?.[0])}
          />
          <FileInputFallback what="choose the bundle" />
        </div>
        <p className="settings-note">
          Portable bundles add definitions; a based bundle can rename or delete existing
          definitions. Files remain only in this open dialog.
        </p>
        <div className="actions">
          <Button
            type="button"
            disabled={bundle === null || busy}
            onClick={() => void check()}
          >
            Check bundle
          </Button>
          <Button
            type="button"
            disabled={checked === null || busy}
            onClick={() => void createPlan()}
          >
            Create impact plan
          </Button>
        </div>
        {busy ? <p role="status">Checking the instance…</p> : null}
        {checked === null ? null : (
          <section aria-label="Bundle check">
            <h3>Bundle check</h3>
            <p role="status">
              {driftText(checked.state)} Current revision: {checked.current_revision}. Bundle base:{' '}
              {checked.base_revision ?? 'portable (additive)'}.
            </p>
            <DifferenceList differences={checked.differences} />
            {(checked.findings ?? []).length === 0 ? null : (
              <Alert>
                Credential-shaped content detected. Planning will require review or correction of
                the file.
              </Alert>
            )}
            {(checked.findings ?? []).map((finding, index) => (
              <p className="mono" key={index}>
                {finding.rule_id}: {finding.locator}
              </p>
            ))}
          </section>
        )}
        {plan === null ? null : (
          <section aria-label="Immutable impact plan">
            <h3>Immutable impact plan</h3>
            <dl className="remote__facts">
              <dt>Plan</dt>
              <dd className="mono">{plan.id}</dd>
              <dt>Digest</dt>
              <dd className="mono">{plan.digest}</dd>
              <dt>Current revision</dt>
              <dd>{plan.current_revision}</dd>
              <dt>Expires</dt>
              <dd>{new Date(plan.expires_at).toLocaleString()}</dd>
              <dt>Mode</dt>
              <dd>{plan.additive ? 'Portable (additive)' : 'Based bundle'}</dd>
            </dl>
            <DifferenceList differences={plan.diff} />
            <p>Protected environments: {plan.protected_environments.join(', ') || 'none'}.</p>
            {plan.diff.key_deletions.map((key) => (
              <p key={key.name}>
                Delete key {key.name}; live in: {key.live_in.join(', ') || 'no environments'}.
              </p>
            ))}
            {plan.diff.env_deletions.map((env) => (
              <p key={env.name}>
                Delete environment {env.name}; {env.occurrences} occurrences removed
                {env.personal_values ? `, with ${env.personal_values} personal values at plan time` : ""}.
              </p>
            ))}
            {plan.reveal_required.length === 0 ? null : (
              <Alert>
                Reveal authorization is required for: {plan.reveal_required.join(', ')}.
                Secret-to-config changes require the key detail declassification ceremony.
              </Alert>
            )}
            {plan.deletions_present ? (
              <Checkbox
                label="I reviewed and allow the listed deletions."
                checked={allowDelete}
                disabled={busy || git}
                onChange={(event) => setAllowDelete(event.currentTarget.checked)}
              />
            ) : null}
            <Button
              variant="primary"
              type="button"
              disabled={busy || git || (plan.deletions_present && !allowDelete)}
              onClick={() => {
                setFailure(null);
                setConfirm(true);
              }}
            >
              Review and apply
            </Button>
          </section>
        )}
      </div>
      {confirm && plan !== null ? (
        <ConsequencesDialog
          title="Apply definitions and publish"
          confirmLabel="Apply and publish"
          busyLabel="Applying definitions…"
          busy={busy}
          failure={failure}
          onCancel={() => setConfirm(false)}
          onConfirm={() => void apply()}
        >
          <p>
            This applies the exact reviewed plan and publishes a new schema revision into every
            project environment. Publish permission is checked separately in every environment; any
            refusal rolls back the entire operation.
          </p>
          <p>Protected environments: {plan.protected_environments.join(', ') || 'none'}.</p>
          {plan.deletions_present ? (
            <p>The listed deletions are permanent, including their values and history.</p>
          ) : null}
        </ConsequencesDialog>
      ) : null}
      {widening === null ? null : (
        <WideningConfirm
          org={org}
          project={project}
          widening={widening.refusal}
          busy={busy}
          failure={widening.failure}
          onCancel={() => setWidening(null)}
          onConfirm={(principals) => void apply(widening.tokens, principals)}
        />
      )}
      {scan === null ? null : (
        <ScanBlockDialog
          title="Bundle scanning refused"
          intro="Review these redacted findings. Override only intentional documentation-class content."
          findings={scan.findings}
          onOverride={
            git && scan.action === 'apply'
              ? null
              : (tokens) => (scan.action === 'plan' ? createPlan(tokens) : apply(tokens))
          }
          overrideRefusal={(error) => (error instanceof WideningReauthFailure ? bundleRefusalText(error, 'apply') : undefined)}
          onClose={() => setScan(null)}
        />
      )}
    </Dialog>
  );
}

/** The widening confirmation for an apply, with environment names from the
 *  project's environment list (the settings page already holds it). */
function WideningConfirm({
  org,
  project,
  ...props
}: Omit<Parameters<typeof WideningConfirmDialog>[0], 'change' | 'envName' | 'copy'> & {
  org: string;
  project: string;
}) {
  const environments = useEnvironments(org, project);
  return (
    <WideningConfirmDialog
      {...props}
      change="Apply this definitions plan"
      copy={DEFINITIONS_PLAN_WIDENING_COPY}
      envName={(id) => environments.data?.items.find((environment) => environment.id === id)?.name ?? id}
    />
  );
}

/**
 * monoCommands renders the spec's notice sentence with its backtick-quoted
 * command names in `.mono`, so the text stays the normative one verbatim and
 * the commands still read as commands.
 */
export function monoCommands(text: string): ReactNode[] {
  return text.split('`').map((part, index) =>
    index % 2 === 1 ? <span className="mono" key={index}>{part}</span> : part,
  );
}

/**
 * The last-applied provenance labels. They are whatever the applying CLI
 * said about itself; Hikyo never verifies them against a repository, and the
 * note says so beside them rather than leaving a commit hash to look like proof.
 */
export function LastApplyProvenance({
  lastApply,
}: {
  lastApply: NonNullable<DefinitionsSettings['last_apply']>;
}) {
  const labels = [
    ['Commit', lastApply.commit],
    ['Ref', lastApply.ref],
    ['Actor', lastApply.actor],
  ].filter((entry): entry is [string, string] => entry[1] !== undefined && entry[1] !== '');
  return (
    <p className="definitions-bundle__provenance">
      Last applied{' '}
      <time dateTime={lastApply.applied_at}>{new Date(lastApply.applied_at).toLocaleString()}</time>
      {labels.map(([label, value]) => (
        <span key={label}>
          <Sep />
          {label} <span className="mono">{value}</span>
        </span>
      ))}
      {labels.length === 0 ? null : (
        <span className="settings-row__detail"> (display only, not verified)</span>
      )}
    </p>
  );
}

function driftText(state: 'equal' | 'file_ahead' | 'db_ahead' | 'diverged'): string {
  switch (state) {
    case 'equal':
      return 'Equal: the file matches the database.';
    case 'file_ahead':
      return 'File ahead: the file contains changes.';
    case 'db_ahead':
      return 'Database ahead: download the current bundle before editing.';
    case 'diverged':
      return 'Diverged: reconcile file and database changes before planning.';
  }
}
function DifferenceList({ differences }: { differences: DefinitionsDiff }) {
  const kinds = [
    { name: 'Keys', diff: differences.keys },
    { name: 'Environments', diff: differences.environments },
    { name: 'Key groups', diff: differences.key_groups },
  ];
  return (
    <>
      {kinds.map(({ name, diff }) => (
        <div key={name}>
          <h4>{name}</h4>
          {diff.creates.length + diff.updates.length + diff.renames.length + diff.deletes.length ===
          0 ? (
            <p>No differences.</p>
          ) : (
            <ul>
              {diff.creates.map((item) => (
                <li key={`create:${item}`}>
                  Create <span className="mono">{item}</span>
                </li>
              ))}
              {diff.updates.map((item) => (
                <li key={`update:${item}`}>
                  Update <span className="mono">{item}</span>
                </li>
              ))}
              {diff.renames.map((item) => (
                <li key={`rename:${item.id}`}>
                  Rename <span className="mono">{item.from}</span> to{' '}
                  <span className="mono">{item.to}</span>
                </li>
              ))}
              {diff.deletes.map((item) => (
                <li key={`delete:${item}`}>
                  Delete <span className="mono">{item}</span>
                </li>
              ))}
            </ul>
          )}
        </div>
      ))}
    </>
  );
}
