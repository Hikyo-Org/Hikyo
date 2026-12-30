import { isDemo } from '../demo/config.ts';
import { useEffect, useRef, useState, type FormEvent } from 'react';
import { useParams } from 'react-router';

import { formatWhen } from '../lib/formatWhen.ts';
import { useProjectEnvironments } from '../api/adapters.ts';
import {
  AUDIT_OUTCOMES,
  auditExportFilename,
  auditExportUrl,
  downloadAuditExport,
  emptyAuditFilter,
  useAuditTrail,
  type AuditEvent,
  type AuditFilter,
  type AuditScope,
} from '../api/audit.ts';
import { ApiError } from '../api/client.ts';
import { useScopeNames } from '../api/scopeNames.ts';
import { useAuth } from '../app/AuthProvider.tsx';
import { Alert } from '../ui/Alert.tsx';
import { Badge, type BadgeTone } from '../ui/Badge.tsx';
import { Button } from '../ui/Button.tsx';
import { Checkbox } from '../ui/Checkbox.tsx';
import { ChoiceGroup } from '../ui/ChoiceGroup.tsx';
import type { GlyphName } from '../ui/Glyph.tsx';
import { SidePanel } from '../ui/SidePanel.tsx';
import { Panel } from './Sections.tsx';
import { isAppMode, shellDownloadBytes } from '../app/shell.ts';

/** The tag each outcome wears, in the events list and the filter alike. */
const OUTCOME_TAG: Record<AuditEvent['outcome'], { tone: BadgeTone; icon: GlyphName }> = {
  intent: { tone: 'neutral', icon: 'arrow-right' },
  success: { tone: 'ok', icon: 'check' },
  denied: { tone: 'danger', icon: 'denied' },
  failure: { tone: 'danger', icon: 'alert' },
  unknown: { tone: 'neutral', icon: 'question' },
  disconnected: { tone: 'danger', icon: 'disconnected' },
};

function Outcome({ outcome }: { readonly outcome: AuditEvent['outcome'] }) {
  return (
    <Badge className="audit__outcome" {...OUTCOME_TAG[outcome]}>
      {outcome}
    </Badge>
  );
}

function refusalText(error: unknown, scope: AuditScope): string {
  if (error instanceof ApiError) {
    if (error.status === 404 || error.status === 403) {
      const where =
        scope.instance === true
          ? 'this instance'
          : scope.project === undefined
          ? 'this organisation'
          : scope.environment === undefined || scope.environment === ''
            ? 'this project'
            : 'this environment';
      // Grants inherit downward only: the scope dialog preselects an environment,
      // and that grant never satisfies the whole-project trail.
      const environmentHint = where === 'this project'
        ? " A grant on one environment reaches only that environment's trail, not the whole project."
        : '';
      // An organisation grant never reaches the instance trail: only an instance-scope grant does.
      const remedy = scope.instance === true
        ? 'An organisation grant does not reach it; an instance member manager can grant it under Instance members.'
        : 'A member manager can grant it under Members.';
      return `This trail is not available, or you may not read it. Reading it needs the audit-read grant on ${where} with a second factor in this session.${environmentHint} ${remedy}`;
    }
    if (error.status === 400) {
      return error.detail ?? 'The filter is not valid.';
    }
    if (error.status === 429) {
      return 'The instance is busy. Try again shortly.';
    }
  }
  return 'The trail could not be read.';
}

/**
 * Audit serves two registry surfaces: the org trail (`audit`, #502) and the
 * project trail (`project-audit`, #572). The project route carries `:project`;
 * the environment is a filter on that page, because an environment trail is a
 * slice of its project's and a holder who can read one can pick which. The
 * scope is state alongside the filter so a picked environment survives the
 * same apply/clear discipline as every other control.
 */
export function Audit() {
  const params = useParams();
  const org = params.org ?? '';
  const project = params.project ?? '';
  // Keyed by scope so a client-side move between organisations or projects
  // remounts the page: a picked environment or an applied filter belongs to
  // the scope it was picked in and must not follow the route to another.
  return <AuditTrail key={`${org}/${project}`} org={org} project={project} />;
}

export function InstanceAudit() {
  return <AuditTrail org="" project="" instance />;
}

/** The text filter fields: every field but the `outcomes` set, which has its own toggle. */
type AuditTextField = Exclude<keyof AuditFilter, 'outcomes' | 'newestFirst'>;

function AuditTrail({ org, project, instance = false }: { readonly org: string; readonly project: string; readonly instance?: boolean }) {
  const auth = useAuth();
  const selfId = auth.identity?.principal.id ?? '';
  const [draft, setDraft] = useState<AuditFilter>(emptyAuditFilter);
  const [applied, setApplied] = useState<AuditFilter>(emptyAuditFilter);
  const [environmentDraft, setEnvironmentDraft] = useState('');
  const [environment, setEnvironment] = useState('');
  const [selected, setSelected] = useState<AuditEvent | null>(null);
  const [exporting, setExporting] = useState(false);
  const [exportError, setExportError] = useState<string | null>(null);
  const exportAbort = useRef<AbortController | null>(null);
  useEffect(() => () => exportAbort.current?.abort(), []);
  const scope: AuditScope = instance ? { instance: true } : project === '' ? { org } : { org, project, environment };
  const trail = useAuditTrail(scope, applied);
  const environments = useProjectEnvironments({ org, project }, project !== '');

  const events = trail.data?.pages.flatMap((page) => page.items) ?? [];
  const scannedEnd = trail.hasNextPage !== true;
  const emptyResult = trail.isSuccess && events.length === 0;
  const clearButton = (
    <Button type="button" variant="quiet" onClick={() => apply(emptyAuditFilter, '')}>
      Clear
    </Button>
  );

  function apply(next: AuditFilter, nextEnvironment = environmentDraft) {
    exportAbort.current?.abort();
    setExporting(false);
    setExportError(null);
    setSelected(null);
    setDraft(next);
    setApplied(next);
    setEnvironmentDraft(nextEnvironment);
    setEnvironment(nextEnvironment);
  }

  function onSubmit(event: FormEvent) {
    event.preventDefault();
    apply(draft);
  }

  async function exportTrail() {
    const controller = new AbortController();
    exportAbort.current = controller;
    setExporting(true);
    setExportError(null);
    try {
      const blob = await downloadAuditExport(auditExportUrl(scope, applied), controller.signal);
      if (controller.signal.aborted) return;
      if (isAppMode()) {
        // The save panel is the consent; the blob was verified complete above.
        const bytes = new Uint8Array(await blob.arrayBuffer());
        if (controller.signal.aborted) return;
        await shellDownloadBytes(bytes, auditExportFilename(scope), blob.type === '' ? 'application/x-ndjson' : blob.type);
        return;
      }
      const url = URL.createObjectURL(blob);
      const anchor = document.createElement('a');
      anchor.href = url;
      anchor.download = auditExportFilename(scope);
      anchor.click();
      setTimeout(() => URL.revokeObjectURL(url), 0);
    } catch {
      if (!controller.signal.aborted) setExportError('Export could not be completed and verified. No download was saved. Check your audit-read grant and second factor, then retry. Use the CLI for exports larger than 64 MiB.');
    } finally {
      if (!controller.signal.aborted) setExporting(false);
    }
  }

  function set(key: AuditTextField, value: string) {
    setDraft((current) => ({ ...current, [key]: value }));
  }

  /** Toggle one outcome in the set; the set filter matches any listed outcome. */
  function toggleOutcome(outcome: string, checked: boolean) {
    setDraft((current) => ({
      ...current,
      outcomes: checked
        ? [...current.outcomes, outcome]
        : current.outcomes.filter((o) => o !== outcome),
    }));
  }

  return (
    <div className="page page--chrome page--audit">
      <h1>{instance ? 'Instance audit' : project === '' ? 'Audit' : 'Project audit'}</h1>
      <p className="page__lede">
        {instance
          ? 'Authentication and instance security events. Reading the trail is itself audited. An instance audit-read grant and a second factor are required.'
          : project === ''
          ? 'Every recorded event in this organisation. Reading the trail is itself audited.'
          : 'Every recorded event in this project, or one environment of it. Reading the trail is itself audited.'}
      </p>
      {instance ? <p>Tenant activity stays in organisation and project trails. Project automation cannot collect this instance trail.</p> : <p>Login failures and other instance security events are available in Instance settings, under Instance audit.</p>}

      <Panel id="audit-filter" title="Filter">
      <form className="audit__filter" onSubmit={onSubmit} aria-label="Filter the audit trail">
        <div className="audit__filter-grid">
          {project === '' ? null : (
            <label className="field">
              <span className="field__label">Environment</span>
              <select
                value={environmentDraft}
                onChange={(event) => setEnvironmentDraft(event.target.value)}
              >
                <option value="">Whole project</option>
                {(environments.data?.items ?? []).map((item) => (
                  <option key={item.id} value={item.id}>
                    {item.name}
                  </option>
                ))}
              </select>
            </label>
          )}
          <label className="field">
            <span className="field__label">From</span>
            <input
              type="datetime-local"
              value={draft.from}
              onChange={(event) => set('from', event.target.value)}
            />
          </label>
          <label className="field">
            <span className="field__label">To</span>
            <input
              type="datetime-local"
              value={draft.to}
              onChange={(event) => set('to', event.target.value)}
            />
          </label>
          <label className="field">
            <span className="field__label">Principal</span>
            {/* An exact principal id. "Self" fills it with the current session's
                own id, no server lookup, just the id whoami already returned. */}
            <div className="field__inline">
              <input
                value={draft.actor}
                onChange={(event) => set('actor', event.target.value)}
                placeholder="usr_…"
              />
              {selfId === '' ? null : (
                <Button
                  type="button"
                  variant="quiet"
                  onClick={() => set('actor', selfId)}
                  disabled={draft.actor === selfId}
                >
                  Self
                </Button>
              )}
            </div>
          </label>
          <label className="field">
            <span className="field__label">Principal name</span>
            {/* A glob over the acting principal's display name; the server
                resolves ids to names on rows you may already read. */}
            <input
              value={draft.actorName}
              onChange={(event) => set('actorName', event.target.value)}
              placeholder="Ada* (name, * wildcards)"
            />
          </label>
          <label className="field">
            <span className="field__label">Operation</span>
            <input
              value={draft.operation}
              onChange={(event) => set('operation', event.target.value)}
              placeholder="value.* (* wildcards)"
            />
          </label>
          {/* A set: check several to match any of them; none checked means any
              outcome. Checkboxes, not a multi-select: three values read
              cleaner and stay keyboard-reachable. */}
          <ChoiceGroup legend="Outcomes" layout="wrap" className="audit__outcomes">
            {AUDIT_OUTCOMES.map((outcome) => (
              <Checkbox
                key={outcome}
                label={<Outcome outcome={outcome} />}
                checked={draft.outcomes.includes(outcome)}
                onChange={(event) => toggleOutcome(outcome, event.target.checked)}
              />
            ))}
          </ChoiceGroup>
          <label className="field">
            <span className="field__label">Resource type</span>
            <input
              value={draft.objectType}
              onChange={(event) => set('objectType', event.target.value)}
              placeholder="key (* wildcards)"
            />
          </label>
          <label className="field">
            <span className="field__label">Resource id</span>
            <input
              value={draft.objectId}
              onChange={(event) => set('objectId', event.target.value)}
              placeholder="* wildcards"
            />
          </label>
          <label className="field">
            <span className="field__label">Key</span>
            <input
              value={draft.key}
              onChange={(event) => set('key', event.target.value)}
              placeholder="DB_PASSWORD or key id"
            />
          </label>
          <Checkbox
            label="Newest first"
            checked={draft.newestFirst}
            onChange={(event) => setDraft((current) => ({ ...current, newestFirst: event.target.checked }))}
          />
          <label className="field">
            <span className="field__label">Correlation id</span>
            <input
              value={draft.correlationId}
              onChange={(event) => set('correlationId', event.target.value)}
            />
          </label>
        </div>
        <div className="actions">
          <Button type="submit" variant="primary">
            Apply filter
          </Button>
          {/* Clear lives in ONE place: here while there are events, inside the
              empty state when the filter matched nothing. */}
          {emptyResult ? null : clearButton}
          {isDemo ? <Button type="button" disabled title="Export is not available in the demo">Export JSONL</Button> : (
            <Button type="button" disabled={exporting || trail.isPending || trail.isError} onClick={() => void exportTrail()}>
              {exporting ? 'Verifying export…' : 'Export JSONL'}
            </Button>
          )}
        </div>
      </form>
      </Panel>
      {exporting ? <p role="status">Verifying the complete export before download…</p> : null}
      {exportError === null ? null : <Alert>{exportError}</Alert>}

      <Panel id="audit-events" title="Events">
        {trail.isPending ? <p role="status">Loading events…</p> : null}
        {trail.isError ? (
          <Alert>{refusalText(trail.error, scope)}</Alert>
        ) : emptyResult ? (
          <div className="audit__empty" role="status">
            <p>
              {scannedEnd
                ? 'No events match this filter.'
                : 'No matches in the pages scanned so far. Keep scanning for more.'}
            </p>
            {clearButton}
          </div>
        ) : (
          <ol className="audit__list" aria-label={applied.newestFirst ? 'Audit events, newest first' : 'Audit events, oldest first'}>
            {events.map((event) => (
              <li key={String(event.seq)}>
                <button
                  type="button"
                  className="audit__row"
                  aria-pressed={selected?.seq === event.seq}
                  onClick={() => setSelected(event)}
                >
                  <span className="audit__row-op mono">{event.type}</span>
                  <Outcome outcome={event.outcome} />
                  <span className="audit__row-actor">{event.actor_name ?? event.actor_id ?? event.actor_class}</span>
                  <span className="audit__row-when">{formatWhen(event.recorded_at)}</span>
                </button>
              </li>
            ))}
          </ol>
        )}

        {!scannedEnd && !trail.isError ? (
          <Button
            type="button"
            className="audit__more"
            onClick={() => void trail.fetchNextPage()}
            disabled={trail.isFetchingNextPage}
          >
            {trail.isFetchingNextPage ? 'Scanning…' : 'Load more'}
          </Button>
        ) : events.length > 0 && !trail.isError ? (
          <p className="audit__end" role="status">
            End of the trail.
          </p>
        ) : null}
      </Panel>

      {/* An event's detail opens in the side panel over the page; applying a
          filter (Show correlated events included) closes it. */}
      {selected === null ? null : (
        <SidePanel
          label="Event detail"
          title={<span className="mono">{selected.type}</span>}
          onClose={() => setSelected(null)}
        >
          <dl className="audit__facts">
            <AuditFact label="Sequence" value={String(selected.seq)} />
            <AuditFact label="Event id" value={selected.id} />
            <div className="audit__fact">
              <dt>Outcome</dt>
              <dd>
                <Outcome outcome={selected.outcome} />
              </dd>
            </div>
            <AuditFact label="Recorded" value={formatWhen(selected.recorded_at)} />
            <AuditFact label="Occurred" value={formatWhen(selected.occurred_at)} />
            <AuditFact label="Principal" value={selected.actor_name ?? selected.actor_id ?? 'absent'} />
            {selected.actor_name !== undefined ? <AuditFact label="Principal ID" value={selected.actor_id ?? 'absent'} /> : null}
            <AuditFact label="Actor class" value={selected.actor_class} />
            <AuditFact label="Credential" value={selected.actor_credential_id ?? 'absent'} />
            <AuditFact label="Source IP" value={selected.source_ip ?? 'absent'} />
            <AuditFact label="User agent" value={selected.user_agent ?? 'absent'} />
            <AuditFact label="Origin" value={selected.origin} />
            <AuditFact label="Authority" value={selected.authority_id ?? 'absent'} />
            <AuditFact label="Scope" value={selected.scope_class} />
            <AuditScopeFacts event={selected} />
            {selected.object_type !== undefined ? (
              <AuditFact label="Resource type" value={selected.object_type} />
            ) : null}
            {selected.object_id !== undefined ? (
              <AuditFact label="Resource id" value={selected.object_id} />
            ) : null}
            {selected.correlation_id !== undefined ? (
              <div className="audit__fact">
                <dt>Correlation</dt>
                <dd>
                  <span className="audit__fact-value">{selected.correlation_id}</span>{' '}
                  {/* Following the correlation id is how INTENT and its OUTCOME are
                      read together: it filters to exactly the events of one act. */}
                  <Button
                    type="button"
                    variant="quiet"
                    className="audit__correlate"
                    onClick={() =>
                      apply({ ...emptyAuditFilter, correlationId: selected.correlation_id ?? '' })
                    }
                  >
                    Show correlated events
                  </Button>
                </dd>
              </div>
            ) : null}
          </dl>
          <h3 className="audit__payload-title">Payload</h3>
          <pre className="audit__payload">{JSON.stringify(selected.payload, null, 2)}</pre>
        </SidePanel>
      )}
    </div>
  );
}

function AuditFact({ label, value }: { readonly label: string; readonly value: string }) {
  return (
    <div className="audit__fact">
      <dt>{label}</dt>
      <dd>
        <span className="audit__fact-value">{value}</span>
      </dd>
    </div>
  );
}

function AuditScopeFacts({ event }: { readonly event: AuditEvent }) {
  const names = useScopeNames(event.org_id ?? '', event.project_id ?? '', event.env_id ?? '');
  return <>
    {event.org_id !== undefined ? <AuditFact label="Org" value={names.org} /> : null}
    {event.project_id !== undefined ? <AuditFact label="Project" value={names.project} /> : null}
    {event.env_id !== undefined ? <AuditFact label="Environment" value={names.environment} /> : null}
  </>;
}
