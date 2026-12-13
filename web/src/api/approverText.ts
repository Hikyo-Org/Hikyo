import type { ApproverSpec } from './approvals.ts';

/** Formats one approver per line, using group:groupId:bindingId for SCIM groups. */
export function approversToText(approvers: readonly ApproverSpec[]): string {
  return approvers
    .map((a) => (a.kind === 'scim_group' ? `group:${a.subject_id}:${a.binding_id ?? ''}` : a.subject_id))
    .join('\n');
}

/**
 * Parses nonblank lines as principal IDs or group:groupId:bindingId entries.
 * Missing group fields become empty strings; validation is left to the server.
 */
export function parseApprovers(text: string): ApproverSpec[] {
  return parseList(text).map((line) => {
    if (!line.startsWith('group:')) return { kind: 'principal', subject_id: line };
    const [, group, binding] = line.split(':');
    return { kind: 'scim_group', subject_id: group ?? '', binding_id: binding ?? '' };
  });
}

/** Trims newline-separated values and removes empty lines, preserving duplicates. */
export function parseList(text: string): string[] {
  return text
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line !== '');
}
