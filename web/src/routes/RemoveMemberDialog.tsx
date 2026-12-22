import { generatePath, Link } from 'react-router';

import { grantFailureText, useRemoveMember } from '../api/access.ts';
import { ApiError } from '../api/client.ts';
import { surfaceById } from '../app/navigation.ts';
import { formatWhen } from '../lib/formatWhen.ts';
import { Alert } from '../ui/Alert.tsx';
import { Button } from '../ui/Button.tsx';
import { Dialog } from '../ui/Dialog.tsx';

const counted = (n: number, one: string, many: string) => `${String(n)} ${n === 1 ? one : many}`;

function failureText(error: unknown): string {
  return error instanceof ApiError && error.status === 404
    ? 'This person has nothing here to remove, or you may not remove them. An earlier attempt may have removed them. A key’s page still lists who has a personal value for it.'
    : grantFailureText(error, { operation: 'revoke', scope: 'org' });
}

// A refusal keeps the page as it is, so focus can return to the button that opened the dialog.
const changedNothing = (error: unknown) =>
  error instanceof ApiError && error.status >= 400 && error.status < 500 && error.status !== 404;

/**
 * Removes a member from an organisation (#1832): states what ends, then what
 * was revoked and which personal values the person leaves behind, by name and
 * place and never their contents.
 */
export function RemoveMemberDialog({
  org,
  orgName,
  member,
  self,
  onChanged,
  onClose,
}: {
  readonly org: string;
  readonly orgName: string;
  readonly member: { readonly id: string; readonly name: string };
  readonly self: boolean;
  /** The member may be gone: after success, a 404, or an answer that was lost. */
  readonly onChanged: () => void;
  readonly onClose: (done: boolean) => void;
}) {
  const removal = useRemoveMember(org);
  const done = removal.data;
  if (done !== undefined) {
    const values = done.personal_values;
    return (
      <Dialog
        key="result"
        title={`Removed ${member.name}`}
        lede={`Revoked ${counted(done.grants, 'grant', 'grants')}, ${counted(done.rules, 'access rule', 'access rules')}, ${counted(done.temporary_access, 'temporary access', 'temporary accesses')} and ${counted(done.developer_credentials, 'developer credential', 'developer credentials')}. Their sessions have ended.`}
        onCancel={() => onClose(true)}
        actions={<Button type="button" variant="primary" onClick={() => onClose(true)}>Done</Button>}
      >
        {values.length === 0 ? (
          <p>They have no personal values here.</p>
        ) : (
          <>
            <p>
              They still have {counted(values.length, 'personal value', 'personal values')} here. Hikyo stops delivering
              them when the person’s access ends and deletes them 14 days later, unless they regain access. Open a key to delete one now.
            </p>
            <ul className="personal-members__list" aria-label={`Personal values of ${member.name}`}>
              {values.map((value) => (
                <li key={`${value.environment_id}:${value.key_id}`} className="personal-members__row">
                  <Link className="mono" to={generatePath(surfaceById('key-detail').path, { org, project: value.project_id, key: value.key_id })}>
                    {value.key_name}
                  </Link>
                  <span>{value.project_name} / {value.environment_name}, changed {formatWhen(value.updated_at)}</span>
                </li>
              ))}
            </ul>
          </>
        )}
        <p>Rotate the shared secrets they could read. A project’s offboarding report lists them.</p>
      </Dialog>
    );
  }
  return (
    <Dialog
      key="confirm"
      title={self ? `Remove yourself from ${orgName}?` : `Remove ${member.name} from ${orgName}?`}
      lede={self
        ? 'You lose every permission, access rule, temporary access and developer credential here, all at once, and you are signed out.'
        : 'They lose every permission, access rule, temporary access and developer credential here, all at once, and they are signed out.'}
      onCancel={(event) => {
        event.preventDefault();
        if (!removal.isPending) onClose(false);
      }}
      actions={
        <>
          <Button type="button" disabled={removal.isPending} onClick={() => onClose(false)}>Cancel</Button>
          <Button
            type="button"
            variant="danger"
            disabled={removal.isPending}
            onClick={() => removal.mutate(member.id, {
              onSettled: (_data, error) => { if (!changedNothing(error)) onChanged(); },
            })}
          >
            {removal.isPending ? 'Removing…' : 'Remove member'}
          </Button>
        </>
      }
    >
      {removal.isError ? <Alert>{failureText(removal.error)}</Alert> : null}
      <p>
        {self ? 'Your' : 'Their'} account and grants elsewhere stay, but developer credentials in other organisations stop
        working and must be minted again. Personal values are not deleted now: {self ? 'an administrator can still delete them by name.' : 'the next step lists them by name.'}
      </p>
    </Dialog>
  );
}
