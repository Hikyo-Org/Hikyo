import type { ApproverSpec } from './approvals.ts';

/** The wire fields both approval and temporary-access policies carry. */
export function quorumBody(draft: {
  readonly minApprovals: number;
  readonly allowSelfApproval: boolean;
  readonly requestTtlSeconds: number;
  readonly enabled: boolean;
  readonly approvers: readonly ApproverSpec[];
  readonly bypassers: readonly string[];
}) {
  return {
    min_approvals: draft.minApprovals,
    allow_self_approval: draft.allowSelfApproval,
    request_ttl_seconds: draft.requestTtlSeconds,
    enabled: draft.enabled,
    approvers: draft.approvers.map((a) => ({
      kind: a.kind,
      subject_id: a.subject_id,
      ...(a.binding_id === undefined ? {} : { binding_id: a.binding_id }),
    })),
    bypassers: [...draft.bypassers],
  };
}
