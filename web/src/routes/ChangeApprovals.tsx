import { useId, useState } from 'react';
import { useParams } from 'react-router';

import { formatWhen } from '../lib/formatWhen.ts';
import {
  useApprovalPolicies,
  useApprovalRequests,
  useDeletePolicy,
  useResolveRequest,
  useSavePolicy,
  useVote,
  type ApprovalPolicy,
  type ApprovalRequest,
  type PolicyDraft,
} from '../api/approvals.ts';
import { approversToText, parseApprovers, parseList } from '../api/approverText.ts';
import { usePrincipalId } from '../app/AuthProvider.tsx';
import { statusText } from '../api/statusText.ts';
import { useKeyCatalogue } from '../api/identities.ts';
import { querySettled } from '../api/scopeNames.ts';
import { useEnvironments } from '../api/settings.ts';
import { Alert } from '../ui/Alert.tsx';
import { Button } from '../ui/Button.tsx';
import { Checkbox } from '../ui/Checkbox.tsx';
import { Glyph } from '../ui/Glyph.tsx';
import { NamedId } from '../ui/NamedId.tsx';
import { Sep } from '../ui/Sep.tsx';
import { SidePanel } from '../ui/SidePanel.tsx';
import { TableScroll } from '../ui/TableScroll.tsx';
import { CapabilityTag } from './capabilityTags.tsx';
import { Ceremony, type CeremonyPurpose } from './Ceremony.tsx';
import { ConsentKeys, consentKeys, type ConsentKey } from './ConsentScope.tsx';
import { Panel, SectionTabs } from './Sections.tsx';
import { useProtectedPublishCeremony } from './useProtectedPublishCeremony.ts';
import { duration } from '../app/duration.ts';

function refusal(error: unknown): string {
  const auth = 'Re-authentication is required, or you may not perform this action. Present your second factor and retry.';
  return statusText(error, {
    400: (e) => e.detail ?? 'The request is not valid.',
    401: auth,
    403: (e) => e.detail ?? auth,
    404: 'Not found, or you may not see it.',
    409: (e) => e.detail ?? 'This request can no longer be acted on (it was resolved, invalidated, or its quorum is not met).',
  }, 'The action could not be completed.');
}

const emptyDraft: PolicyDraft = {
  environmentId: '',
  minApprovals: 1,
  allowSelfApproval: false,
  requestTtlSeconds: 86400,
  enabled: true,
  approvers: [],
  bypassers: [],
};

export function ChangeApprovals() {
  const params = useParams();
  const org = params.org ?? '';
  const project = params.project ?? '';

  return <ScopedChangeApprovals key={`${org}/${project}`} org={org} project={project} />;
}

function ScopedChangeApprovals({ org, project }: { org: string; project: string }) {
  const policiesCaptionId = useId();
  const ref = { org, project };

  const environments = useEnvironments(org, project);
  // Names are display only: the ceremony still binds the IDs, and a key the
  // catalogue cannot name stays listed by its ID.
  const catalogue = useKeyCatalogue(ref);
  // Votes wait for it to settle, because the ceremony copies this list when it opens.
  const keysOf = (ids: readonly string[]) => consentKeys(catalogue.data?.items, ids);
  const policies = useApprovalPolicies(ref);
  const me = usePrincipalId();
  // A reader without project settings cannot read policies, so for them the
  // self-approval rule stays unknown and the server alone decides.
  const selfApprovalOf = (policyId: string) =>
    policies.isError ? undefined : policies.data?.items.find((policy) => policy.id === policyId)?.allow_self_approval;
  const [selectedEnv, setSelectedEnv] = useState('');
  const requests = useApprovalRequests(ref, selectedEnv);

  const savePolicy = useSavePolicy(ref);
  const deletePolicy = useDeletePolicy(ref);
  const vote = useVote(ref, selectedEnv);
  const resolve = useResolveRequest(ref, selectedEnv);
  const approvalGuard = useProtectedPublishCeremony(ref, ['change-approvals', selectedEnv]);

  const [editingId, setEditingId] = useState<string | null>(null);
  const [draft, setDraft] = useState<PolicyDraft>(emptyDraft);
  const [approversText, setApproversText] = useState('');
  const [bypassersText, setBypassersText] = useState('');
  const [formOpen, setFormOpen] = useState(false);
  const [bypassReasons, setBypassReasons] = useState<Record<string, string>>({});
  const [actionError, setActionError] = useState<string | null>(null);

  const envItems = environments.data?.items ?? [];
  // Names come only from authorized policies and the selected review queue.
  const knownPrincipals = new Map<string, string>();
  for (const policy of policies.isError ? [] : policies.data?.items ?? []) {
    for (const [id, name] of Object.entries(policy.principal_names ?? {})) knownPrincipals.set(id, name);
  }
  for (const request of requests.isError ? [] : requests.data?.items ?? []) {
    if (request.requester_name !== undefined) knownPrincipals.set(request.requester, request.requester_name);
    for (const vote of request.votes) {
      if (vote.principal_name !== undefined) knownPrincipals.set(vote.principal_id, vote.principal_name);
    }
  }

  const openEditor = (policy: ApprovalPolicy | null) => {
    setActionError(null);
    if (policy === null) {
      setEditingId(null);
      setDraft(emptyDraft);
      setApproversText('');
      setBypassersText('');
    } else {
      setEditingId(policy.id);
      setDraft({
        environmentId: policy.environment_id,
        minApprovals: policy.min_approvals,
        allowSelfApproval: policy.allow_self_approval,
        requestTtlSeconds: policy.request_ttl_seconds,
        enabled: policy.enabled,
        approvers: policy.approvers,
        bypassers: policy.bypassers,
      });
      setApproversText(approversToText(policy.approvers));
      setBypassersText(policy.bypassers.join('\n'));
    }
    setFormOpen(true);
  };

  const submitPolicy = () => {
    setActionError(null);
    savePolicy.mutate(
      {
        id: editingId,
        draft: {
          ...draft,
          approvers: parseApprovers(approversText),
          bypassers: parseList(bypassersText),
        },
      },
      {
        onSuccess: () => setFormOpen(false),
        onError: (error) => setActionError(refusal(error)),
      },
    );
  };

  const act = (fn: () => void) => {
    setActionError(null);
    fn();
  };

  const guardedAct = (
    request: ApprovalRequest,
    purpose: Extract<CeremonyPurpose, 'approve' | 'reject' | 'bypass' | 'publish'>,
    fn: () => void,
  ) => {
    const environment = envItems.find((item) => item.id === request.environment_id);
    void approvalGuard.run(
      [
        {
          environmentId: request.environment_id,
          environmentName: environment?.name ?? request.environment_id,
          keys: keysOf(request.key_ids),
          purpose,
          approvalRequestId: request.id,
        },
      ],
      () => act(fn),
      'The approval ceremony could not be prepared, so no action was taken',
    );
  };

  return (
    <div className="page page--chrome change-approvals">
      <h1>Change approvals</h1>
      <p className="page__lede">
        Policy-bound review and merge for changes in sensitive environments. Staging stays open;
        publishing a covered environment submits a request for review instead.
      </p>

      {actionError !== null && !formOpen ? <Alert>{actionError}</Alert> : null}

      <SectionTabs
        label="Change approvals sections"
        idPrefix="ca"
        sections={[
          { id: 'ca-policies', label: 'Policies', content: (
            <Panel id="ca-policies" title="Policies">
              <div className="change-approvals__section-head">
                <Button type="button" onClick={() => openEditor(null)}>
                  New policy
                </Button>
              </div>
              {policies.isLoading ? <p role="status">Loading policies…</p> : null}
              {policies.isError ? (
                <Alert>{refusal(policies.error)}</Alert>
              ) : null}
              {policies.data !== undefined && policies.data.items.length === 0 ? (
                <p>No approval policies. Changes in every environment publish directly.</p>
              ) : null}
              {policies.data !== undefined && policies.data.items.length > 0 ? (
                <TableScroll aria-labelledby={policiesCaptionId}>
                  <table className="change-approvals__policies">
                    <caption id={policiesCaptionId} className="visually-hidden">Approval policies for this project</caption>
                    <thead>
                      <tr>
                        <th>Environment</th>
                        <th>Capability</th>
                        <th>Approvals</th>
                        <th>Self-approval</th>
                        <th>Expiry</th>
                        <th>State</th>
                        <th>Actions</th>
                      </tr>
                    </thead>
                    <tbody>
                      {policies.data.items.map((policy) => {
                        const env = envItems.find((e) => e.id === policy.environment_id);
                        return (
                          <tr key={policy.id}>
                            <td>{policy.environment_id === '' ? 'All environments' : env?.name ?? policy.environment_id}</td>
                            <td><CapabilityTag id="publish" /></td>
                            <td>{policy.min_approvals}</td>
                            <td>{policy.allow_self_approval ? 'allowed' : 'not allowed'}</td>
                            <td>{duration(policy.request_ttl_seconds)}</td>
                            <td>{policy.enabled ? 'enabled' : 'disabled'}</td>
                            <td>
                              <div className="actions">
                                <Button type="button" onClick={() => openEditor(policy)}>
                                  Edit
                                </Button>
                                <Button
                                  type="button"
                                  variant="danger"
                                  onClick={() =>
                                    act(() =>
                                      deletePolicy.mutate(policy.id, {
                                        onError: (error) => setActionError(refusal(error)),
                                      }),
                                    )
                                  }
                                >
                                  Delete
                                </Button>
                              </div>
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </TableScroll>
              ) : null}

              {formOpen ? (
                <SidePanel
                  title={editingId === null ? 'New policy' : 'Edit policy'}
                  onClose={() => setFormOpen(false)}
                >
                  {actionError === null ? null : <Alert>{actionError}</Alert>}
                  <form
                    className="form"
                    aria-label={editingId === null ? 'New policy' : 'Edit policy'}
                    onSubmit={(event) => {
                      event.preventDefault();
                      submitPolicy();
                    }}
                  >
                    <label htmlFor="ca-env">Environment</label>
                    <select
                      id="ca-env"
                      value={draft.environmentId}
                      disabled={editingId !== null}
                      onChange={(event) => setDraft({ ...draft, environmentId: event.target.value })}
                    >
                      <option value="">All environments in the project</option>
                      {envItems.map((env) => (
                        <option key={env.id} value={env.id}>
                          {env.name}
                        </option>
                      ))}
                    </select>

                    <label htmlFor="ca-min">Approvals required</label>
                    <input
                      id="ca-min"
                      type="number"
                      min={1}
                      value={draft.minApprovals}
                      onChange={(event) => setDraft({ ...draft, minApprovals: Number(event.target.value) })}
                    />

                    <label htmlFor="ca-ttl">Request expiry (hours)</label>
                    <input
                      id="ca-ttl"
                      type="number"
                      min={1}
                      value={Math.round(draft.requestTtlSeconds / 3600)}
                      onChange={(event) =>
                        setDraft({ ...draft, requestTtlSeconds: Math.max(1, Number(event.target.value)) * 3600 })
                      }
                    />

                    <Checkbox
                      label="Allow the requester to approve their own change"
                      checked={draft.allowSelfApproval}
                      onChange={(event) => setDraft({ ...draft, allowSelfApproval: event.target.checked })}
                    />
                    <Checkbox
                      label="Enabled"
                      checked={draft.enabled}
                      onChange={(event) => setDraft({ ...draft, enabled: event.target.checked })}
                    />

                    <fieldset>
                      <legend>Approvers</legend>
                      <PolicyPeople names={knownPrincipals} selected={parseApprovers(approversText).filter((entry) => entry.kind === 'principal').map((entry) => entry.subject_id)} onChange={(id, checked) => {
                        const next = parseApprovers(approversText).filter((entry) => entry.kind !== 'principal' || entry.subject_id !== id);
                        if (checked) next.push({ kind: 'principal', subject_id: id });
                        setApproversText(approversToText(next));
                      }} />
                    </fieldset>
                    <fieldset>
                      <legend>Emergency bypassers</legend>
                      <PolicyPeople names={knownPrincipals} selected={parseList(bypassersText)} onChange={(id, checked) => {
                        const next = parseList(bypassersText).filter((entry) => entry !== id);
                        if (checked) next.push(id);
                        setBypassersText(next.join('\n'));
                      }} />
                    </fieldset>
                    <p className="field__hint">Names shown here come from policies and the selected review queue. This list does not grant or confirm permission to approve a change.</p>
                    <details className="change-approvals__advanced">
                      {/* A bare summary reads as a label, not as something to
                          press (ProjectSettings' environment-lifecycle disclosure). */}
                      <summary className="btn">
                        <Glyph name="chevron" />
                        Advanced: other people and provider groups
                      </summary>
                      <p>For someone not listed above, enter their exact principal ID. Provider groups require their group and binding IDs. This page cannot search the user directory.</p>
                      <label htmlFor="ca-approvers">Approver IDs (one per line, or group:groupId:bindingId)</label>
                      <textarea id="ca-approvers" value={approversText} onChange={(event) => setApproversText(event.target.value)} rows={3} />
                      <label htmlFor="ca-bypassers">Emergency bypasser IDs (one per line)</label>
                      <textarea id="ca-bypassers" value={bypassersText} onChange={(event) => setBypassersText(event.target.value)} rows={2} />
                    </details>

                    <div className="actions">
                      <Button type="submit" variant="primary" disabled={savePolicy.isPending}>
                        {savePolicy.isPending ? 'Saving…' : 'Save policy'}
                      </Button>
                      <Button type="button" onClick={() => setFormOpen(false)}>
                        Cancel
                      </Button>
                    </div>
                  </form>
                </SidePanel>
              ) : null}
            </Panel>
          ) },

          { id: 'ca-requests', label: 'Review queue', content: (
            <Panel id="ca-requests" title="Review queue">
              <label htmlFor="ca-review-env">Environment</label>
              <select
                id="ca-review-env"
                value={selectedEnv}
                onChange={(event) => setSelectedEnv(event.target.value)}
              >
                <option value="">Choose an environment</option>
                {envItems.map((env) => (
                  <option key={env.id} value={env.id}>
                    {env.name}
                  </option>
                ))}
              </select>

              {approvalGuard.error === null ? null : (
                <Alert>{approvalGuard.error}</Alert>
              )}

              {selectedEnv === '' ? (
                <p role="status">Choose an environment to see its queue.</p>
              ) : null}

              {selectedEnv !== '' && requests.isPending ? (
                <p role="status">Loading the review queue…</p>
              ) : null}

              {selectedEnv !== '' && requests.isError ? (
                <Alert>{refusal(requests.error)}</Alert>
              ) : null}

              {selectedEnv !== '' && requests.data !== undefined && requests.data.items.length === 0 ? (
                <p role="status">
                  No requests in this environment. A policy on this environment creates one when a
                  protected change is staged.
                </p>
              ) : null}

              {selectedEnv !== '' && requests.isSuccess && requests.data.history_truncated === true ? (
                <p role="status" className="field__hint">
                  Older finished requests are not shown. Every open or approved request is listed.
                </p>
              ) : null}

              {selectedEnv !== '' && requests.data !== undefined && requests.data.items.length > 0 ? (
                <ul className="change-approvals__requests">
                  {requests.data.items.map((request) => (
                    <ApprovalRequestRow
                      key={request.id}
                      request={request}
                      keys={keysOf(request.key_ids)}
                      own={request.requester === me}
                      selfApproval={request.self_approval_refused === true ? false : selfApprovalOf(request.policy_id)}
                      bypassReason={bypassReasons[request.id] ?? ''}
                      onBypassReasonChange={(value) =>
                        setBypassReasons((current) => ({ ...current, [request.id]: value }))
                      }
                      onVote={(decision) =>
                        guardedAct(request, decision, () =>
                          vote.mutate(
                            { request: request.id, decision },
                            { onError: (error) => setActionError(refusal(error)) },
                          ),
                        )
                      }
                      onMerge={() =>
                        guardedAct(request, 'publish', () =>
                          resolve.mutate(
                            { request: request.id },
                            { onError: (error) => setActionError(refusal(error)) },
                          ),
                        )
                      }
                      onBypass={() =>
                        guardedAct(request, 'bypass', () =>
                          resolve.mutate(
                            { request: request.id, bypassReason: bypassReasons[request.id] ?? '' },
                            { onError: (error) => setActionError(refusal(error)) },
                          ),
                        )
                      }
                      busy={vote.isPending || resolve.isPending || !querySettled(catalogue)}
                    />
                  ))}
                </ul>
              ) : null}
            </Panel>
          ) },
        ]}
      />
      {approvalGuard.request === null ? null : (
        <Ceremony
          key={approvalGuard.requestKey}
          request={approvalGuard.request}
          onAuthorised={approvalGuard.onAuthorised}
          onCancel={approvalGuard.onCancel}
        />
      )}
    </div>
  );
}

function ApprovalRequestRow({
  request,
  keys,
  own,
  selfApproval,
  bypassReason,
  onBypassReasonChange,
  onVote,
  onMerge,
  onBypass,
  busy,
}: {
  readonly request: ApprovalRequest;
  readonly keys: readonly ConsentKey[];
  /** The signed-in principal is the requester. */
  readonly own: boolean;
  /** The policy's self-approval setting, undefined when it cannot be read. */
  readonly selfApproval: boolean | undefined;
  readonly bypassReason: string;
  readonly onBypassReasonChange: (value: string) => void;
  readonly onVote: (decision: 'approve' | 'reject') => void;
  readonly onMerge: () => void;
  readonly onBypass: () => void;
  readonly busy: boolean;
}) {
  const active = request.state === 'open' || request.state === 'approved';
  const quorumMet = request.approvals >= request.min_approvals;
  return (
    <li className="change-approvals__request">
      <div className="change-approvals__request-head">
        <span>Change request by <bdi>{request.requester_name ?? request.requester}</bdi></span>
        <span className="change-approvals__request-state">
          {request.state}<Sep />{request.approvals}/{request.min_approvals} approvals
        </span>
      </div>
      <dl className="change-approvals__request-meta">
        <div>
          <dt>Request ID</dt>
          <dd className="mono">{request.id}</dd>
        </div>
        <div>
          <dt>Requester</dt>
          <dd><NamedId id={request.requester} name={request.requester_name} tail /></dd>
        </div>
        {/* Free text from the requester, so it never stands unlabelled as the heading. */}
        {request.purpose === '' ? null : (
          <div>
            <dt>Purpose</dt>
            <dd><bdi>{request.purpose}</bdi></dd>
          </div>
        )}
        <div>
          <dt>Changes</dt>
          <dd>{request.change_count}</dd>
        </div>
        <div>
          <dt>Keys</dt>
          <dd><ConsentKeys keys={keys} label={`Keys this decision covers, request ending ${request.id.slice(-6)}`} /></dd>
        </div>
        <div>
          <dt>Expires</dt>
          <dd>{formatWhen(request.expires_at)}</dd>
        </div>
      </dl>
      {request.votes.length > 0 ? <ul aria-label="Recorded votes">
        {request.votes.map((entry) => <li key={entry.principal_id}>
          <NamedId id={entry.principal_id} name={entry.principal_name} tail />: {entry.decision}
        </li>)}
      </ul> : null}
      {active && own && selfApproval !== true ? (
        <p className="field__hint">
          {selfApproval === false
            ? 'You cannot approve your own request under this policy.'
            : 'This is your own request. Unless its policy allows self-approval, your approval is refused.'}
        </p>
      ) : null}
      {active ? (
        <div className="actions">
          {own && selfApproval === false ? null : (
            <Button type="button" disabled={busy} onClick={() => onVote('approve')}>
              Approve
            </Button>
          )}
          <Button type="button" disabled={busy} onClick={() => onVote('reject')}>
            Reject
          </Button>
          <Button
            type="button"
            variant="primary"
            disabled={busy || !quorumMet}
            onClick={onMerge}
            title={quorumMet ? '' : 'Waiting for the required approvals'}
          >
            Merge
          </Button>
          <div className="change-approvals__bypass">
            <label htmlFor={`bypass-${request.id}`}>Bypass reason</label>
            <input
              id={`bypass-${request.id}`}
              type="text"
              value={bypassReason}
              onChange={(event) => onBypassReasonChange(event.target.value)}
            />
            <Button
              type="button"
              variant="danger"
              disabled={busy || bypassReason.trim() === ''}
              onClick={onBypass}
            >
              Emergency bypass
            </Button>
          </div>
        </div>
      ) : null}
    </li>
  );
}

function PolicyPeople({ names, selected, onChange }: {
  readonly names: ReadonlyMap<string, string>;
  readonly selected: readonly string[];
  readonly onChange: (id: string, checked: boolean) => void;
}) {
  const ids = [...new Set([...names.keys(), ...selected])];
  if (ids.length === 0) return <p>No people are named in the current policies or review queue. Use Advanced to add the first person.</p>;
  // markup-check: the row's `title` disambiguates two people with the same
  // display name; ui/Checkbox spreads rest onto the input, which would shrink
  // that tooltip to the box, so this row stays hand-written.
  return <div>{ids.map((id) => <label key={id} title={id}>
    <input type="checkbox" checked={selected.includes(id)} onChange={(event) => onChange(id, event.target.checked)} />
    {names.get(id) ?? id}
    {[...names].some(([other, name]) => other !== id && name === names.get(id)) ? ` (${id})` : ''}
  </label>)}</div>;
}
