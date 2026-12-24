import { useState } from 'react';

import {
  allowedNetworksFailureText,
  lockoutWarning,
  parseNetworks,
  useSetAllowedNetworks,
  type ProjectRef,
  type ServiceAccount,
} from '../../api/identities.ts';
import { useNavigationGuard } from '../../app/useNavigationGuard.ts';
import { Alert } from '../../ui/Alert.tsx';
import { Button } from '../../ui/Button.tsx';
import { CeremonyNotice } from '../../ui/CeremonyNotice.tsx';
import { Dialog } from '../../ui/Dialog.tsx';
import { Textarea } from '../../ui/Textarea.tsx';

/**
 * AllowedNetworksDialog replaces the whole list of networks a service account's
 * credentials authenticate from.
 *
 * Which direction a change goes is the server's call, not this dialog's: a
 * widening is refused until the passkey reauthentication happens (run by the
 * mutation), and a change that may stop a live credential is refused until it
 * is confirmed here.
 */
export function AllowedNetworksDialog({
  project,
  account,
  callerAddress,
  onClose,
  onSaved,
}: {
  project: ProjectRef;
  account: ServiceAccount;
  /** The address the server sees for the person editing. */
  callerAddress: string | undefined;
  onClose: () => void;
  onSaved: (message: string) => void;
}) {
  const save = useSetAllowedNetworks(project);
  const [text, setText] = useState((account.allowed_networks ?? []).join('\n'));
  const [failure, setFailure] = useState<string | null>(null);
  const [warning, setWarning] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const submit = async () => {
    const networks = parseNetworks(text);
    setBusy(true);
    setFailure(null);
    try {
      await save.mutateAsync({ serviceAccount: account.id, networks, confirm: warning !== null });
      onSaved(
        networks.length === 0
          ? `${account.name} now authenticates from any network.`
          : `${account.name} now authenticates only from ${networks.join(', ')}.`,
      );
    } catch (error) {
      const lockout = lockoutWarning(error);
      setWarning(lockout);
      if (lockout === null) setFailure(allowedNetworksFailureText(error));
    } finally {
      setBusy(false);
    }
  };

  // An in-flight save is not dismissible by Escape, Back or unload.
  useNavigationGuard(busy, () => {});

  return (
    <Dialog
      title={`Allowed networks · ${account.name}`}
      lede="Tokens and federation bindings of this account authenticate only from these networks. An empty list means any network. Widening the list takes the same rights and reauthentication as minting a credential."
      onCancel={(event) => {
        event.preventDefault();
        if (!busy) {
          onClose();
        }
      }}
      actions={
        <>
          <Button type="button" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button
            variant={warning === null ? 'primary' : 'danger'}
            type="button"
            disabled={busy}
            onClick={() => void submit()}
          >
            {busy ? 'Saving…' : warning === null ? 'Save networks' : 'Save anyway'}
          </Button>
        </>
      }
    >
      <fieldset className="machine__lock" disabled={busy}>
        <Textarea
          label="Networks (one CIDR per line)"
          hint={
            callerAddress === undefined
              ? 'Hikyo could not read your own address.'
              : `Hikyo sees your address as ${callerAddress}. If that is your proxy's address, fix the trusted proxy setting before using a list.`
          }
          mono
          rows={6}
          value={text}
          autoComplete="off"
          spellCheck={false}
          onChange={(event) => {
            setText(event.target.value);
            setWarning(null);
            setFailure(null);
          }}
        />
      </fieldset>

      {warning === null ? null : (
        <CeremonyNotice>{`This may lock out a workload: ${warning}.`}</CeremonyNotice>
      )}
      {failure !== null ? <Alert>{failure}</Alert> : null}
    </Dialog>
  );
}
