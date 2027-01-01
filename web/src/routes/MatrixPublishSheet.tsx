import { useRef, useState } from 'react';

import { isDemo, demoPreviewable, demoRole } from '../demo/config.ts';
import type { EnvironmentList } from '../api/values.ts';
import { Alert } from '../ui/Alert.tsx';
import { Badge } from '../ui/Badge.tsx';
import { Button } from '../ui/Button.tsx';
import { Checkbox } from '../ui/Checkbox.tsx';
import { ChoiceGroup } from '../ui/ChoiceGroup.tsx';
import { Glyph } from '../ui/Glyph.tsx';
import { Ceremony } from './Ceremony.tsx';
import {
  blockedPublishEnvironmentIds,
  type MatrixProblem,
} from './matrix-state.ts';
import {
  useProtectedPublishCeremony,
  type ProtectedPublishTarget,
} from './useProtectedPublishCeremony.ts';

type Environment = EnvironmentList['items'][number];

export type MatrixPendingEntry = {
  readonly versionId: string;
  readonly keyId: string;
  readonly name: string;
  readonly classification: 'config' | 'secret';
  readonly operation: 'set' | 'unset';
  readonly configPreview?: string;
  readonly validationDeferred?: boolean;
  /** The server's advisory verdict: publishing this draft would be refused. */
  readonly invalid?: boolean;
  /** The server says this caller may not edit the cell, so none is offered. */
  readonly readOnly?: boolean;
  /** A linked key whose draft belongs to someone else: the group cannot publish. */
  readonly blockedByLinkedKey?: string;
  /** The linked-key group this key belongs to, when the matrix knows it. */
  readonly group?: { readonly id: string; readonly name: string };
};

/**
 * Linked keys publish together, so the sheet shows them together: one bucket
 * per group (in first-seen order), then the ungrouped entries. Entries without
 * a group stay flat.
 */
export function groupPendingEntries(
  entries: readonly MatrixPendingEntry[],
): readonly { readonly group: MatrixPendingEntry['group'] | undefined; readonly entries: readonly MatrixPendingEntry[] }[] {
  const buckets = new Map<string, MatrixPendingEntry[]>();
  const ungrouped: MatrixPendingEntry[] = [];
  const groups = new Map<string, NonNullable<MatrixPendingEntry['group']>>();
  for (const entry of entries) {
    if (entry.group === undefined) {
      ungrouped.push(entry);
      continue;
    }
    groups.set(entry.group.id, entry.group);
    buckets.set(entry.group.id, [...(buckets.get(entry.group.id) ?? []), entry]);
  }
  return [
    ...[...buckets].map(([id, grouped]) => ({ group: groups.get(id), entries: grouped })),
    ...(ungrouped.length === 0 ? [] : [{ group: undefined, entries: ungrouped }]),
  ];
}

/** Selective publish review mirrors the frozen per-environment sheet. */
export function MatrixPublishSheet({
  refData,
  environments,
  revisions,
  pendingByEnvironment,
  problems,
  protectedEnvironmentIds,
  approvalEnvironmentIds = [],
  submittedEnvironmentIds = [],
  checkingApprovals = false,
  busy,
  mutationError,
  demo: demoProp = isDemo,
  onPublish,
  onDiscard,
  onClose,
}: {
  refData: { readonly org: string; readonly project: string };
  environments: readonly Environment[];
  revisions: ReadonlyMap<string, bigint>;
  pendingByEnvironment: ReadonlyMap<string, readonly MatrixPendingEntry[]>;
  problems: readonly MatrixProblem[];
  protectedEnvironmentIds: readonly string[];
  /** Environments known to be covered by an approval policy: read, or named by a refusal. */
  approvalEnvironmentIds?: readonly string[];
  /** Environments whose drafts are already under review: unticked until asked for again. */
  submittedEnvironmentIds?: readonly string[];
  /** The policy read is still out, so how to split the publish is not yet known. */
  checkingApprovals?: boolean;
  busy: boolean;
  mutationError: string | null;
  /** The hosted demo's extra explanations; defaults to the build mode so a story can show them. */
  demo?: boolean;
  /** `sent` reports the environments the server acknowledged; the rest keep their ticks. */
  onPublish: (
    environmentIds: readonly string[],
    sent: (landed: readonly string[]) => void,
  ) => void;
  onDiscard: (environmentId: string, entry: MatrixPendingEntry) => void;
  /** Closes the sheet; the caller returns focus to the drafts button. */
  onClose: () => void;
}) {
  const demo = (isDemo || demoPreviewable) && demoProp;
  const pendingEnvironmentIds = environments
    .filter((environment) => (pendingByEnvironment.get(environment.id)?.length ?? 0) > 0)
    .map((environment) => environment.id);
  const heading = useRef<HTMLHeadingElement>(null);
  // Every blocker the matrix can see: its problems, each draft the server
  // judged invalid, and a linked key someone else is editing.
  const blockers = [
    ...problems,
    ...pendingEnvironmentIds.flatMap((environmentId) =>
      (pendingByEnvironment.get(environmentId) ?? []).flatMap((entry) => [
        ...(entry.invalid === true ? [{ environmentId, keyName: entry.name }] : []),
        ...(entry.blockedByLinkedKey === undefined ? [] : [{ environmentId, keyName: entry.blockedByLinkedKey }]),
      ]),
    ),
  ];
  const blockedEnvironmentIds = blockedPublishEnvironmentIds(blockers, pendingEnvironmentIds);
  const selectableEnvironmentIds = pendingEnvironmentIds.filter(
    (environmentId) => !blockedEnvironmentIds.has(environmentId),
  );
  // `null` means "all currently selectable". Signal queries arrive independently,
  // so taking one mount-time snapshot could omit a later environment forever.
  const [selectedEnvironmentIdsState, setSelectedEnvironmentIds] =
    useState<readonly string[] | null>(null);
  const [protectedConfirmed, setProtectedConfirmed] = useState(false);
  // Filing the same drafts again is a second request, so it takes a tick.
  const [resubmittedIds, setResubmittedIds] = useState<readonly string[]>([]);
  const selectedEnvironmentIds = selectableEnvironmentIds.filter((environmentId) =>
    submittedEnvironmentIds.includes(environmentId)
      ? resubmittedIds.includes(environmentId)
      : (selectedEnvironmentIdsState ?? selectableEnvironmentIds).includes(environmentId),
  );
  const selectedEntries = selectedEnvironmentIds.flatMap(
    (environmentId) => pendingByEnvironment.get(environmentId) ?? [],
  );
  const selectedProtectedIds = selectedEnvironmentIds.filter((environmentId) =>
    protectedEnvironmentIds.includes(environmentId),
  );
  const protectedConfirmationRequired = selectedProtectedIds.length > 0;
  // Part of the ceremony's identity: a discard aborts a preflight still running
  // over the drafts as they were.
  const [discards, setDiscards] = useState(0);
  const protectedGuard = useProtectedPublishCeremony(refData, [
    String(discards),
    ...selectedEnvironmentIds.map((environmentId) => [
      environmentId,
      (pendingByEnvironment.get(environmentId) ?? []).map((entry) => entry.keyId),
    ]),
  ]);

  const protectedTargets = (): readonly ProtectedPublishTarget[] =>
    selectedProtectedIds.map((environmentId) => {
      const environment = environments.find((candidate) => candidate.id === environmentId);
      if (environment === undefined) {
        throw new Error(`protected publish environment ${environmentId} is not in the matrix`);
      }
      const entries = pendingByEnvironment.get(environmentId) ?? [];
      return {
        environmentId,
        environmentName: environment.name,
        keys: entries.map((entry) => ({ id: entry.keyId, name: entry.name, classification: entry.classification })),
      };
    });

  return (
    <>
      <section className="matrix__publish" id="matrix-publish" aria-label="Publish drafts">
        <h2 ref={heading} tabIndex={-1}>Publish drafts</h2>
        {/* The legend names the set, so the lede keeps only the fact the legend
            cannot carry: each environment is its own atomic revision. */}
        <p>Each environment publishes as its own atomic revision.</p>
        <ChoiceGroup legend="Environments to publish" variant="rows">
        {environments.map((environment) => {
          const entries = pendingByEnvironment.get(environment.id) ?? [];
          if (entries.length === 0) {
            return null;
          }
          const blockedKeys = [...new Set(blockers
            .filter((blocker) => blocker.environmentId === environment.id)
            .map((blocker) => blocker.keyName))];
          const blocked = blockedEnvironmentIds.has(environment.id);
          const submitted = submittedEnvironmentIds.includes(environment.id);
          // A linked key someone else edits is not a fault of this environment's values.
          const linked = [...new Set(entries.flatMap((entry) => entry.blockedByLinkedKey ?? []))];
          const faulty = blockedKeys.filter((keyName) => !linked.includes(keyName));
          const checked = !blocked && selectedEnvironmentIds.includes(environment.id);
          const revision = revisions.get(environment.id);
          if (revision === undefined) {
            throw new Error(`publish review has no revision for environment ${environment.id}`);
          }
          return (
            <div className="matrix__publish-env" key={environment.id}>
              {/* The checkbox says one thing now: include this environment in
                  the publish. What the row used to crowd into its label (the
                  protected marker, the revision step) sits beside it as its own
                  named piece. */}
              <div className="matrix__publish-heading">
                <Checkbox
                  label={environment.name}
                  checked={checked}
                  disabled={blocked || busy}
                  onChange={() => {
                    setProtectedConfirmed(false);
                    if (submitted) {
                      setResubmittedIds((current) =>
                        checked ? current.filter((id) => id !== environment.id) : [...current, environment.id],
                      );
                      return;
                    }
                    setSelectedEnvironmentIds((current) => {
                      const selected = current ?? selectableEnvironmentIds;
                      return checked
                        ? selected.filter((id) => id !== environment.id)
                        : [...selected, environment.id];
                    });
                  }}
                />
                {protectedEnvironmentIds.includes(environment.id) ? (
                  <>
                    {/* The badge carries the WORD, the way `.matrix__protected`
                        and `.history__protected` do; what the word costs you is
                        the sentence beside it, not more badge. */}
                    <Badge tone="danger" icon="lock">PROTECTED</Badge>
                    <span>confirms before publish</span>
                  </>
                ) : null}
                {submitted ? <span>already submitted for approval</span> : null}
                {approvalEnvironmentIds.includes(environment.id) && !submitted ? (
                  <>
                    <Badge tone="neutral" icon="warn">needs approval</Badge>
                    <span>sends a change request</span>
                  </>
                ) : null}
                <span className="matrix__publish-revision">
                  {`r${String(revision)} → r${String(revision + 1n)}`}
                </span>
              </div>
              <span className="eyebrow">changes</span>
              {groupPendingEntries(entries).map((bucket) => (
                <ul
                  key={bucket.group?.id ?? ''}
                  className={bucket.group === undefined ? undefined : 'matrix__publish-group'}
                  aria-label={bucket.group === undefined ? undefined : `Linked keys: ${bucket.group.name}, publish together`}
                >
                  {bucket.group === undefined ? null : (
                    <li className="matrix__publish-group-name">
                      <Glyph name="link" />{' '}
                      {`Linked keys: ${bucket.group.name}`}
                    </li>
                  )}
                  {bucket.entries.map((entry) => (
                    <li key={entry.versionId} className="mono">
                      <span>
                        {entry.classification === 'secret' ? <><Glyph name="lock" label="secret" /> </> : null}
                        {entry.name}
                      </span>
                      <span>{publishPreview(entry)}</span>
                      {entry.invalid === true ? <Badge tone="danger">invalid</Badge> : null}
                      {entry.readOnly === true ? null : (
                        <Button
                          type="button"
                          disabled={busy}
                          aria-label={`Discard your draft of ${entry.name} in ${environment.name}`}
                          onClick={() => {
                            setProtectedConfirmed(false);
                            setDiscards((count) => count + 1);
                            // This row and its button are about to go.
                            heading.current?.focus();
                            onDiscard(environment.id, entry);
                          }}
                        >
                          Discard
                        </Button>
                      )}
                      {entry.validationDeferred === true ? (
                        <span>Validated at fetch: invalid resolved config refuses delivery.</span>
                      ) : null}
                    </li>
                  ))}
                </ul>
              ))}
              {/* Readiness is a Badge, not coloured text: the word carries the
                  state and the tone only echoes it. */}
              {blocked ? (
                <div role="alert">
                  <Badge tone="danger">blocked</Badge>{' '}
                  {`Publish blocked: ${blockedKeys
                    .map((keyName) => `${keyName} in ${environment.name}`)
                    .join('; ')}.${faulty.length === 0 ? '' : ' This environment has violations or missing required keys.'}`}
                  {linked.map((keyName) => (
                    <p key={keyName}>{`${keyName} is linked and someone else is editing it.`}</p>
                  ))}
                  {demo && faulty.length > 0 ? (
                    <p className="hint-wrap">
                      {`The demo leaves ${faulty.join(', ')} missing or invalid in ${environment.name}, so Hikyo refuses to publish it. Fix the value, or stage changes only in development or staging.`}
                    </p>
                  ) : null}
                </div>
              ) : (
                <div>
                  <Badge tone="ok">ready</Badge>
                  {entries.some((entry) => entry.validationDeferred === true)
                    ? ' Template schemas are checked with each fetch.'
                    : null}
                </div>
              )}
            </div>
          );
        })}
        </ChoiceGroup>
        {selectedEnvironmentIds.length > 1 &&
        selectedEnvironmentIds.some((environmentId) => approvalEnvironmentIds.includes(environmentId)) ? (
          <p className="hint-wrap">
            Each environment that needs approval is sent as its own change request, after the others publish.
          </p>
        ) : null}
        {protectedConfirmationRequired ? (
          <Checkbox
            className="matrix__publish-confirmation"
            label={`I confirm publishing to protected ${selectedProtectedIds
              .map((environmentId) => environmentName(environments, environmentId))
              .join(', ')}.`}
            checked={protectedConfirmed}
            onChange={(event) => setProtectedConfirmed(event.target.checked)}
          />
        ) : null}
        {demo && demoRole() !== 'admin' ? <p className="hint-wrap">Publishing is available to the Demo admin account. This account can stage drafts only.</p> : null}
        {protectedGuard.error === null ? null : (
          <Alert>{protectedGuard.error}</Alert>
        )}
        <Button
          type="button"
          variant="primary"
          disabled={
            (demo && demoRole() !== 'admin') ||
            busy ||
            (checkingApprovals && selectedEnvironmentIds.length > 1) ||
            selectedEnvironmentIds.length === 0 ||
            (protectedConfirmationRequired && !protectedConfirmed)
          }
          onClick={() => {
            if (protectedConfirmationRequired && !protectedConfirmed) {
              throw new Error('protected publish started without explicit confirmation');
            }
            void protectedGuard.run(
              protectedTargets(),
              () => {
                // A re-tick is used up only by a send the server acknowledged.
                onPublish(selectedEnvironmentIds, (landed) => {
                  setResubmittedIds((current) => current.filter((id) => !landed.includes(id)));
                });
              },
              'The protected publish guard could not be read, so nothing was published',
            );
          }}
        >
          {busy
            ? 'Publishing atomically…'
            : `Publish selected · ${String(selectedEntries.length)} draft${selectedEntries.length === 1 ? '' : 's'} · ${String(selectedEnvironmentIds.length)} environment${selectedEnvironmentIds.length === 1 ? '' : 's'}`}
        </Button>
        <Button type="button" onClick={onClose} disabled={busy}>
          Close
        </Button>
        {mutationError === null ? null : (
          <Alert>{mutationError}</Alert>
        )}
        <p>Invalid environments cannot publish. Templates are also checked with each caller's parameters before delivery.</p>
      </section>
      {protectedGuard.request === null ? null : (
        <Ceremony
          key={protectedGuard.requestKey}
          request={protectedGuard.request}
          onAuthorised={protectedGuard.onAuthorised}
          onCancel={protectedGuard.onCancel}
        />
      )}
    </>
  );
}

function publishPreview(entry: MatrixPendingEntry): string {
  if (entry.operation === 'unset') {
    return '(cleared)';
  }
  if (entry.classification === 'secret') {
    return '••••••••';
  }
  return entry.configPreview ?? '(staged value unavailable after reload)';
}

function environmentName(environments: readonly Environment[], environmentId: string): string {
  const environment = environments.find((candidate) => candidate.id === environmentId);
  if (environment === undefined) {
    throw new Error(`selected publish environment ${environmentId} is not in the matrix`);
  }
  return environment.name;
}
