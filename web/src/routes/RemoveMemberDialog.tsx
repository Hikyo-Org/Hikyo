import { generatePath } from 'react-router';

import { grantFailureText, useRemoveMember } from '../api/access.ts';
import { ApiError } from '../api/client.ts';
import { surfaceById } from '../app/navigation.ts';
import { newWindowHref } from '../app/notifications.tsx';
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
  onClose,
}: {
  readonly org: string;
  readonly orgName: string;
  readonly member: { readonly id: string; readonly name: string };
  readonly self: boolean;
  readonly onClose: (done: boolean) => void;
}) {
  const removal = useRemoveMember(org);
  const done = removal.data;
  if (done !== undefined) {
    const values = done.personal_values;
    const revoked = done.grants + done.rules + done.temporary_access > 0;
    return (
      <Dialog
        key="result"
        title={`Removed ${member.name}`}
        lede={!revoked ? 'Their open access requests are cancelled. They held no other access given here, so they stay signed in.' : `Revoked ${counted(done.grants, 'grant', 'grants')}, ${counted(done.rules, 'access rule', 'access rules')}, ${counted(done.temporary_access, 'temporary access', 'temporary accesses')} and ${counted(done.developer_credentials, 'developer credential', 'developer credentials')}. They may have to sign in again.`}
        onCancel={() => onClose(true)}
        actions={<Button type="button" variant="primary" onClick={() => onClose(true)}>Done</Button>}
      >
        {values.length === 0 ? (
          <p>They have no personal values here.</p>
        ) : (
          <>
            <p>
              They still have {counted(values.length, 'personal value', 'personal values')} here. Hikyo stops delivering
              them when the person’s access ends and deletes them 14 days later, unless they regain access. Open a key to delete one now; it opens in a new window.
            </p>
            <ul className="personal-members__list" aria-label={`Personal values of ${member.name}`}>
              {values.map((value) => (
                <li key={`${value.environment_id}:${value.key_id}`} className="personal-members__row">
                  <a className="mono" target="_blank" rel="noreferrer" href={newWindowHref(generatePath(surfaceById('key-detail').path, { org, project: value.project_id, key: value.key_id }))}>
                    {value.key_name}
                  </a>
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
        ? 'You lose every grant, access rule, temporary access and developer credential given in this organisation, all at once, and you are signed out.'
        : 'They lose every grant, access rule, temporary access and developer credential given in this organisation, all at once, and may have to sign in again.'}
      onCancel={(event) => {
        event.preventDefault();
        if (!removal.isPending) onClose(false);
      }}
      // No second try from here: a lost answer may hide a finished removal, and
      // the person may have been given access again since. The list shows it.
      actions={removal.isError ? <Button key="close" type="button" autoFocus onClick={() => onClose(false)}>Close</Button> : (
        <>
          <Button type="button" disabled={removal.isPending} onClick={() => onClose(false)}>Cancel</Button>
          <Button
            type="button"
            variant="danger"
            disabled={removal.isPending}
            onClick={() => removal.mutate(member.id)}
          >
            {removal.isPending ? 'Removing…' : 'Remove member'}
          </Button>
        </>
      )}
    >
      {removal.isError ? <Alert>{failureText(removal.error)}</Alert> : null}
      <p>
        {self ? 'Your' : 'Their'} account and grants elsewhere stay, and an instance-wide grant can still give access here.
        {self ? 'Developer credentials in other organisations stop working and must be minted again.' : 'If they are signed out, their developer credentials in other organisations stop working too.'} Personal values are not deleted now: {self ? 'an administrator can still delete them by name.' : 'the next step lists them by name.'}
      </p>
    </Dialog>
  );
}
