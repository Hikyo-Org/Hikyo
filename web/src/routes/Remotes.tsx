import { isDemo } from '../demo/config.ts';
import { CeremonyNotice } from '../ui/CeremonyNotice.tsx';
import { QueryClientProvider, useQuery } from '@tanstack/react-query';
import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import { generatePath, Link } from 'react-router';

import { useSensitiveState } from '../api/sensitiveMutation.ts';
import { ApiError } from '../api/client.ts';
import { commonRefusalText, statusText } from '../api/statusText.ts';
import { isoDay } from '../api/identities.ts';
import { useProjects } from '../api/settings.ts';
import {
  duplicateIdentities,
  isPairing,
  remoteKindText,
  remoteRecoveryText,
  remoteStateText,
  safeOriginOf,
  stalenessText,
  type RemoteState,
  useAddRemote,
  useAddWorkspaceOrigin,
  useConnections,
  useInstanceDirectory,
  useMintConnection,
  useRemotes,
  useRemoveRemote,
  useRemoveWorkspaceOrigin,
  useRenameRemote,
  useRevokeConnection,
  useWorkspaceOrigins,
  type InstanceConnection,
  type MintedConnectionValue,
  type Remote,
} from '../api/remotes.ts';
import { useOrgs } from '../api/session.ts';
import { WorkspaceContextProvider, withRemote } from '../api/transport.tsx';
import {
  type InstanceUpdateJob,
  jobReadErrorVisible,
  remoteApplyDisabledReason,
  updateJobOutcome,
  useRemoteUpdateJob,
  useRemoteUpdateStatuses,
  useRequestRemoteUpdate,
} from '../api/updates.ts';
import {
  forgetWorkspace,
  livenessPollMs,
  probeWorkspace,
  useWorkspaces,
  WorkspaceError,
  type WorkspaceBearer,
} from '../api/workspace.ts';
import { createWorkspaceClient } from '../api/workspaceClient.ts';
import { instanceOrigin, isAppMode } from '../app/shell.ts';
import { writeClipboard } from '../app/clipboard.ts';
import { useNavigationGuard } from '../app/useNavigationGuard.ts';
import { makeQueryClient, retireQueryClient } from '../app/queryClient.ts';
import { surfaceById } from '../app/navigation.ts';
import { Alert } from '../ui/Alert.tsx';
import { Badge } from '../ui/Badge.tsx';
import { LIFETIME_TAG } from './lifetimeTag.ts';
import { Button } from '../ui/Button.tsx';
import { Checkbox } from '../ui/Checkbox.tsx';
import { ChoiceGroup } from '../ui/ChoiceGroup.tsx';
import { Dialog } from '../ui/Dialog.tsx';
import { Input } from '../ui/Input.tsx';
import { Radio } from '../ui/Radio.tsx';
import { SidePanel } from '../ui/SidePanel.tsx';
import { PanelForm } from './Sections.tsx';
import { RemotePairing } from './RemotePairing.tsx';
import { NamedId } from '../ui/NamedId.tsx';
import {
  appModeWorkspaceReason,
  continueInBrowserAction,
  useWorkspaceHandoff,
  workspaceHandoffAction,
} from './useWorkspaceHandoff.ts';
import { Glyph, type GlyphName } from '../ui/Glyph.tsx';

/**
 * The multi-instance surface (registry surface `remotes`).
 *
 * Both directions of the relationship live here, because an instance is both at
 * once and there is no "main" anywhere in this design:
 *
 *   - **Directory** (this instance VIEWING others): one card per entry, with
 *     the state, the last-known org and project names, and the "open workspace"
 *     launcher.
 *   - **Consent** (this instance being VIEWED): the origin allowlist, whose
 *     removal is an atomic kill switch rather than a headers change.
 *
 * The cards refresh on a POLL. That is the ADR's own answer and not a
 * simplification: the live channel is `EventSource`, `EventSource` cannot set
 * an `Authorization` header, and weakening SSE authentication to close the gap
 * is forbidden by name.
 */
/** The icon on each remote state's tag; the tone comes from its data-state. */
const REMOTE_ICON: Record<RemoteState, GlyphName> = {
  ok: 'check',
  unreachable: 'disconnected',
  'credential-rejected': 'denied',
  'pin-mismatch': 'alert',
  'redirect-refused': 'denied',
  'identity-conflict': 'alert',
  'self-connected': 'info',
  'duplicate-identity': 'alert',
};

export function Remotes() {
  const remotes = useRemotes();
  const duplicates = duplicateIdentities(remotes.data?.items ?? []);

  return (
    <>
      <section className="card" aria-labelledby="remotes-title">
        <h1 id="remotes-title">Remotes</h1>
        <p>
          Other Hikyo instances this one knows about. The directory is fetched by this server under
          a pinned credential; opening a workspace is your browser talking to that instance
          directly, as you.
        </p>

        {remotes.isError ? (
          <Alert>
            The remote directory could not be read. You may not hold{' '}
            <span className="mono">instance-directory</span> on this instance. The Instance administrator
            template does not include it; an instance member manager grants it under Instance
            members, and the grant ends the current session.
          </Alert>
        ) : null}

        {remotes.isSuccess && remotes.data.items.length === 0 ? (
          <p role="status">
            No remotes yet. Pair using a pairing code below, or add one with its URL, certificate fingerprint and a
            connection credential, which whoever runs that instance mints from the{' '}
            <strong>Connection credentials</strong> section of its own Remotes page.
          </p>
        ) : null}

        <ul className="remotes">
          {(remotes.data?.items ?? []).map((remote) => (
            <RemoteCard
              key={remote.id}
              remote={remote}
              duplicateIdentity={remote.identity !== undefined && duplicates.has(remote.identity)}
            />
          ))}
        </ul>
      </section>

      <ThisInstance />
      <RemotePairing />
      <AddRemoteCard />
      <ConnectionCredentials />
      <OriginAllowlist />
    </>
  );
}

/** What this instance publishes under instance-directory, never tenant-list surrogates. */
export function ThisInstance() {
  const directory = useInstanceDirectory();
  return (
    <section className="card" aria-labelledby="this-instance-title">
      <h2 id="this-instance-title">This instance</h2>
      <p>The identity and directory this instance shares with connected instances.</p>
      {directory.isPending ? <p role="status">Loading this instance's directory…</p> : null}
      {directory.isError ? (
        <Alert>
          {directory.error instanceof ApiError && directory.error.status === 403
            ? 'You do not hold instance-directory on this instance. Its directory is not available to you. The Instance administrator template does not include it; an instance member manager grants it under Instance members, and the grant ends the current session.'
            : "This instance's directory could not be read. Reload to try again."}
        </Alert>
      ) : directory.data === undefined ? null : (
        <>
          <dl className="remote__facts">
            <dt>Identity</dt><dd className="mono">{directory.data.identity}</dd>
            <dt>Version</dt><dd className="mono">{directory.data.version}</dd>
            <dt>Organisations</dt><dd>{directory.data.org_count}</dd>
            <dt>Projects</dt><dd>{directory.data.project_count}</dd>
          </dl>
          {directory.data.orgs.length === 0 ? <p>No organisations on this instance.</p> : (
            <ul className="remote__orgs">
              {directory.data.orgs.map((org) => (
                <li key={org.name}>
                  <span className="mono">{org.name}</span>
                  <span className="remote__projects">{org.projects.join(', ') || 'no projects'}</span>
                </li>
              ))}
            </ul>
          )}
        </>
      )}
    </section>
  );
}

export function RemoteCard({
  remote,
  duplicateIdentity,
}: {
  remote: Remote;
  /** Two entries resolve to the same identity: both marked, neither served. */
  duplicateIdentity: boolean;
}) {
  const state: RemoteState = duplicateIdentity ? 'duplicate-identity' : remote.state;
  const recovery = remoteRecoveryText(remote, state);
  const rename = useRenameRemote();
  const remove = useRemoveRemote();
  const workspaces = useWorkspaces();
  const [failure, setFailure] = useState<string | null>(null);
  const [ended, setEnded] = useState(false);
  const [renaming, setRenaming] = useState(false);
  const origin = safeOriginOf(remote.url);
  const live = workspaces.find((w) => w.origin === origin);
  const handoff = useWorkspaceHandoff(origin, {
    // A live card hides the launcher and must not stage an unused transaction.
    preparation:
      isDemo
        ? { kind: 'refused', message: 'Remote connections are read-only in this demo.' }
        : duplicateIdentity
        ? { kind: 'refused', message: remoteRecoveryText(remote, 'duplicate-identity') ?? '' }
        : isAppMode()
          ? { kind: 'refused', message: appModeWorkspaceReason }
        : live === undefined
          ? { kind: 'establishment' }
          : { kind: 'refused', message: 'This workspace is already open in another tab.' },
    onFailMessage: (error) =>
      error instanceof WorkspaceError
        ? error.message
        : 'The workspace could not be opened. Check that this instance allowlists this origin.',
  });
  const updateStatuses = useRemoteUpdateStatuses(live === undefined ? [] : [live]);
  const updateProbe = updateStatuses[0];
  const update = updateProbe?.status;
  const requestUpdate = useRequestRemoteUpdate();
  const [updateJobID, setUpdateJobID] = useState<string>();
  const updateJob = useRemoteUpdateJob(origin, updateJobID);
  const updateOutcome =
    updateJob.data === undefined ? undefined : updateJobOutcome(updateJob.data);
  const staleness = stalenessText(remote);
  useWorkspaceLiveness(live, () => setEnded(true));
  // The desktop app cannot run the popup handoff; its only way forward is the browser.
  const handoffAction = isAppMode()
    ? continueInBrowserAction
    : workspaceHandoffAction(
        handoff,
        {
          ready: `Continue to ${origin} to sign in`,
          authorising: 'Waiting for sign-in…',
        },
        () => {
          setEnded(false);
          handoff.retry();
        },
      );

  const applyUpdate = async () => {
    if (update?.latest_version === undefined) {
      return;
    }
    setFailure(null);
    try {
      const job = await requestUpdate.mutateAsync({ origin, version: update.latest_version });
      setUpdateJobID(job.id);
    } catch (error) {
      setFailure(
        error instanceof ApiError && error.status === 403
          ? `Sign out and back in on ${origin}, then reconnect to confirm this update with fresh authentication.`
          : error instanceof ApiError && error.status === 409
            ? 'The remote updater refused the request because another update is active.'
            : error instanceof ApiError
              ? `The remote updater request failed with HTTP ${error.status}.`
              : 'The remote updater request failed. Check the remote instance logs.',
      );
    }
  };

  return (
    <li className="remote">
      <div className="remote__head">
        <h2 className="remote__name">{remote.name}</h2>
        {/* The state is TEXT first. The badge's colour is decoration on top of
            a sentence that already says everything. */}
        <Badge data-state={state} icon={REMOTE_ICON[state]}>
          {remoteStateText(state)}
        </Badge>
      </div>
      <p className="mono remote__url">{remote.url}</p>

      {/* The badge already names the state; this line is the recovery. It is
          an alert only when there is something to do. */}
      {recovery === null ? null : (
        <Alert>
          {recovery}
          {/* A rejected credential is fixed on the PEER's own Connection
              credentials section: link straight to it rather than describe
              where it lives (AC#1). */}
          {state === 'credential-rejected' && !isDemo && !isPairing(remote.connection_kind) ? (
            <>
              {' '}
              <a href={`${origin}/remotes#connection-credentials`} target="_blank" rel="noreferrer">
                Manage connection credentials on {origin}
              </a>
              .
            </>
          ) : null}
        </Alert>
      )}
      {staleness === null ? null : (
        <p className="remote__stale" role="status">
          {staleness}
        </p>
      )}

      <dl className="remote__facts">
        <dt>Connection</dt>
        <dd>{remoteKindText(remote.connection_kind)}</dd>
        <dt>Identity</dt>
        <dd className="mono">{remote.identity ?? <Absent />}</dd>
        <dt>Version</dt>
        <dd className="mono">{remote.version ?? <Absent />}</dd>
        <dt>Organisations</dt>
        <dd>{remote.org_count ?? <Absent />}</dd>
        <dt>Projects</dt>
        <dd>{remote.project_count ?? <Absent />}</dd>
      </dl>

      {remote.orgs === undefined || remote.orgs.length === 0 ? null : (
        <ul className="remote__orgs">
          {remote.orgs.map((org) => (
            <li key={org.name}>
              <span className="mono">{org.name}</span>
              <span className="remote__projects">{org.projects.join(', ') || 'no projects'}</span>
            </li>
          ))}
        </ul>
      )}

      {failure === null ? null : (
        <Alert>{failure}</Alert>
      )}

      {/* A duplicate identity's refusal is the recovery line above; the
          handoff's own failed phase would only repeat it. */}
      {isDemo || live !== undefined || duplicateIdentity || handoff.phase.kind !== 'failed' ? null : (
        <Alert>{handoff.phase.message}</Alert>
      )}

      {updateProbe?.error === null || updateProbe?.error === undefined ? null : (
        <Alert>The remote update check failed. Reload or inspect the remote instance logs.</Alert>
      )}

      {ended && live === undefined ? (
        <Alert>
          Workspace session ended: that instance revoked it, withdrew consent for this origin,
          or became unreachable. Reconnect to continue.
        </Alert>
      ) : null}

      {live !== undefined && update?.available === true ? (
        <div className="remote__update">
          <p>
            Hikyo <span className="mono">{update.latest_version}</span> is available on the{' '}
            {update.channel} channel.
          </p>
          {update.prerelease ? (
            <p>Prerelease builds are notification-only and cannot be remotely applied.</p>
          ) : update.channel === 'stable' && update.apply_supported ? (
            <Button
              variant="primary"
              type="button"
              onClick={applyUpdate}
              disabled={requestUpdate.isPending || updateOutcome?.kind === 'running'}
            >
              {requestUpdate.isPending ? 'Submitting…' : `Update remote to ${update.latest_version}`}
            </Button>
          ) : (
            <p>
              {update.apply_error ??
                remoteApplyDisabledReason}
            </p>
          )}
          {updateJobID === undefined ? null : (
            <UpdateJobStatus jobID={updateJobID} job={updateJob.data} />
          )}
          {jobReadErrorVisible(updateJob.isError, updateJob.data) ? (
            <Alert>The update job status could not be read. Inspect the remote instance logs before retrying.</Alert>
          ) : null}
        </div>
      ) : null}

      <div className="actions remote__actions">
        {live === undefined ? (
          <Button
            variant="primary"
            type="button"
            onClick={handoffAction.onClick}
            disabled={isDemo || handoffAction.disabled || duplicateIdentity}
          >
            {isDemo || duplicateIdentity ? 'Open workspace' : handoffAction.label}
          </Button>
        ) : null}
        {live === undefined ? null : (
          <>
            {/* A duplicate is not served even while a bearer is still held:
                the open badge and picker go, Close stays so it can be dropped. */}
            {duplicateIdentity ? null : (
              <Badge role="status" icon="check">
                Workspace open
              </Badge>
            )}
            <Button type="button" onClick={() => forgetWorkspace(origin)}>
              Close workspace
            </Button>
          </>
        )}
        <Button type="button" onClick={() => setRenaming(true)}>
          Rename
        </Button>
        <Button type="button" onClick={() => remove.mutate(remote.name)}>
          Remove
        </Button>
      </div>
      {live === undefined || duplicateIdentity ? null : (
        <WorkspacePicker origin={origin} remoteName={remote.name} />
      )}
      {renaming ? (
        <RenameRemotePanel remote={remote} rename={rename} onClose={() => setRenaming(false)} />
      ) : null}
      {remove.isError ? <Alert>The removal failed: the remote may still be listed. Reload and try again.</Alert> : null}
      {remove.isSuccess ? (
        <p role="status">
          Removed here. That does <strong>not</strong> revoke the credential. Revoke it in the
          Connection credentials section of{' '}
          <a href={`${origin}/remotes#connection-credentials`} target="_blank" rel="noreferrer">
            {origin}
          </a>{' '}
          too.
        </p>
      ) : null}
    </li>
  );
}

/**
 * Renders a terminal update-job outcome. A `failed` outcome (`failed`,
 * `rolled-back`, or `rollback-failed`) surfaces as an `alert` region carrying
 * the diagnostic `failure_code`, the instance did not reach the requested
 * version and needs an operator. Everything else stays a plain status line.
 * The `isError` alert (query could not read the job) is a separate concern the
 * caller renders, and the caller suppresses it while this shows a `failed`
 * outcome, since a refetch error can arrive with the last terminal `data` still
 * cached and the two must not double up.
 */
export function UpdateJobStatus({
  jobID,
  job,
}: {
  jobID: string;
  job: InstanceUpdateJob | undefined;
}) {
  const outcome = job === undefined ? undefined : updateJobOutcome(job);
  const target = <span title={`Update job ${jobID}`}>{job === undefined ? 'Update' : `Update to ${job.version}`}</span>;
  if (outcome?.kind === 'failed') {
    return (
      <Alert>
        {target} {job?.state}
        {job?.phase === undefined ? '' : ` (${job.phase})`}
        {outcome.failureCode === undefined ? '' : ` (${outcome.failureCode})`}. Inspect the
        remote instance logs for update job <span className="mono">{jobID}</span>.
      </Alert>
    );
  }
  return (
    <p role="status">
      {target}: {job?.state ?? 'queued'}
      {job?.phase === undefined ? '' : ` (${job.phase})`}
    </p>
  );
}

/** One vocabulary for a fact the server has not sent: never "unknown", never 0. */
function Absent() {
  return <span className="values__absent">absent</span>;
}

/** RenameRemotePanel changes a remote's display name here; the remote itself is untouched. */
function RenameRemotePanel({
  remote,
  rename,
  onClose,
}: {
  remote: Remote;
  rename: ReturnType<typeof useRenameRemote>;
  onClose: () => void;
}) {
  const [name, setName] = useState(remote.name);
  // The same request the browser prompt made: the name as typed.
  const unchanged = name === '' || name === remote.name;
  const onSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (unchanged) return;
    rename.mutate({ remote: remote.name, name }, { onSuccess: onClose });
  };
  return (
    <SidePanel title="Rename remote" onClose={onClose}>
      <p className="mono remote__url">{remote.url}</p>
      <form className="form" onSubmit={onSubmit} aria-label="Rename remote" noValidate>
        {rename.isError ? <Alert>The remote could not be renamed. Try again.</Alert> : null}
        <Input
          id="remote-rename"
          label="Display name"
          value={name}
          onChange={(event) => setName(event.target.value)}
          hint="How this instance lists the remote. It changes nothing on the remote."
          required
        />
        <div className="actions">
          <Button variant="primary" type="submit" disabled={rename.isPending || unchanged}>
            {rename.isPending ? 'Saving…' : 'Save name'}
          </Button>
          <Button type="button" variant="quiet" onClick={onClose}>
            Cancel
          </Button>
        </div>
      </form>
    </SidePanel>
  );
}

/** The "Add a remote" card: what a remote needs, and the button that opens the form. */
function AddRemoteCard() {
  // Authenticated under instance-directory; the pre-auth meta read carries no identity.
  const identity = useInstanceDirectory().data?.identity;
  return (
    <section className="card" aria-labelledby="add-remote-title">
      <h2 id="add-remote-title">Add a remote</h2>
      <p>
        The URL must be <span className="mono">https</span> and the fingerprint is checked on every
        connection. It replaces the certificate authority as the trust root, which is what makes a
        self-signed instance on your own network safe to point at.
      </p>
      {identity === undefined ? null : <p>This instance: <span className="mono">{identity}</span>. The server refuses this identity even through another URL.</p>}
      <PanelForm opener="Add a remote" variant="primary" readOnlySafe={false}>
        {(close) => <AddRemote onAdded={close} />}
      </PanelForm>
    </section>
  );
}

/** AddRemote is the add form itself: it opens in the side panel. */
export function AddRemote({ onAdded }: { onAdded?: () => void } = {}) {
  // Authenticated under instance-directory; the pre-auth meta read carries no identity.
  const identity = useInstanceDirectory().data?.identity;
  const add = useAddRemote();
  const remotes = useRemotes();
  const [name, setName] = useState('');
  const [url, setUrl] = useState('');
  const [pin, setPin] = useState('');
  const [credential, setCredential] = useSensitiveState('');
  const [validationFailure, setValidationFailure] = useState<string | null>(null);

  const onSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();

    // Drop the last server refusal first: it answered a request this submit
    // replaces, and it must not sit above a fresh field error.
    add.reset();

    const trimmedURL = url.trim();
    const submittedOrigin = remoteOriginForSubmit(trimmedURL);
    if (submittedOrigin === null) {
      setValidationFailure(
        'Enter a bare HTTPS origin, for example https://hikyo.example, with no path, query, fragment, or user information.',
      );
      return;
    }
    if (submittedOrigin === instanceOrigin()) {
      setValidationFailure('That is this instance. A remote must be another instance.');
      return;
    }
    const duplicate = remotes.data?.items.find(
      (remote) => safeOriginOf(remote.url) === submittedOrigin,
    );
    if (duplicate !== undefined) {
      setValidationFailure(`This origin is already added as ${duplicate.name}.`);
      return;
    }

    setValidationFailure(null);
    add.mutate(
      { name, url: submittedOrigin, spkiPin: pin, credential },
      {
        onSuccess: () => {
          setName('');
          setUrl('');
          setPin('');
          setCredential('');
          onAdded?.();
        },
      },
    );
    setCredential('');
  };

  return (
    <>
      {identity === undefined ? null : <p>This instance: <span className="mono">{identity}</span>. A URL that reaches it is refused.</p>}
      <form className="form" onSubmit={onSubmit} aria-label="Add a remote" noValidate>
        {/* Whole-form refusals only: a refusal that names the URL is rendered
            under the URL control as its error. */}
        {add.isError ? <Alert>{addFailureText(add.error)}</Alert> : null}
        <div className="field">
          <label htmlFor="remote-name">Name</label>
          <input id="remote-name" value={name} onChange={(e) => setName(e.target.value)} required />
        </div>
        {/* id kept: Remotes.test.tsx selects this control by `#remote-url`. */}
        <Input
          id="remote-url"
          label="URL"
          type="url"
          value={url}
          onChange={(e) => {
            setUrl(e.target.value);
            setValidationFailure(null);
          }}
          placeholder="https://hikyo.example"
          error={validationFailure ?? undefined}
          required
        />
        <div className="field">
          <label htmlFor="remote-pin">Certificate fingerprint</label>
          <input id="remote-pin" value={pin} onChange={(e) => setPin(e.target.value)} required />
        </div>
        <div className="field">
          <label htmlFor="remote-credential">Connection credential</label>
          <input
            id="remote-credential"
            type="password"
            autoComplete="off"
            value={credential}
            onChange={(e) => setCredential(e.target.value)}
            required
          />
        </div>
        <Button variant="primary" type="submit" disabled={add.isPending}>
          {add.isPending ? 'Verifying…' : 'Add remote'}
        </Button>
      </form>
    </>
  );
}

/**
 * The origin allowlist: what THIS instance consents to be operated from.
 *
 * Removal is presented as what it is. De-allowlisting revokes every workspace
 * session bound to that origin in the same transaction, so the confirmation
 * says "kill" rather than "remove" and the result reports the body count.
 */
function OriginAllowlist() {
  const origins = useWorkspaceOrigins();
  const add = useAddWorkspaceOrigin();
  const remove = useRemoveWorkspaceOrigin();
  const [origin, setOrigin] = useState('');

  const onSubmit = (event: FormEvent<HTMLFormElement>, close: () => void) => {
    event.preventDefault();
    add.mutate(origin, {
      onSuccess: () => {
        setOrigin('');
        close();
      },
    });
  };

  return (
    <section className="card" aria-labelledby="allowlist-title">
      <h2 id="allowlist-title">Workspace origins</h2>
      <p>
        The sites allowed to operate <strong>this</strong> instance from a browser. Exact origins
        only: no wildcards, no subdomain matching. What you are trusting is the code served at that
        origin.
      </p>

      {origins.isError ? (
        <Alert>
          The allowlist could not be read. It is gated on{' '}
          <span className="mono">instance-config</span>.
        </Alert>
      ) : null}

      {origins.isSuccess && origins.data.items.length === 0 ? (
        <p role="status">No origins allowlisted. No browser can operate this instance remotely.</p>
      ) : null}

      <ul className="origins">
        {(origins.data?.items ?? []).map((entry) => (
          <li key={entry.origin} className="origin">
            <span className="mono">{entry.origin}</span>
            <Button
              type="button"
              aria-label={`Remove ${entry.origin} and kill its workspace sessions`}
              onClick={() => remove.mutate(entry.origin)}
            >
              Remove
            </Button>
          </li>
        ))}
      </ul>

      {remove.isError ? (
        <Alert>The removal failed: the origin may still be allowlisted and its sessions live. Try again.</Alert>
      ) : null}
      {remove.isSuccess ? (
        <p role="status">
          Removed <span className="mono">{remove.data.origin}</span> and revoked{' '}
          {remove.data.sessions_revoked} workspace session
          {remove.data.sessions_revoked === 1 ? '' : 's'} bound to it.
        </p>
      ) : null}

      <PanelForm opener="Allow an origin" readOnlySafe={false}>
        {(close) => (
          <>
          <p>
            A browser at this origin may then operate <strong>this</strong> instance. Exact origin
            only: a bare scheme, host and port.
          </p>
          <form className="form" onSubmit={(event) => onSubmit(event, close)} aria-label="Allow an origin" noValidate>
            {add.isError ? (
              <Alert>That origin was refused. It must be a bare scheme, host and port.</Alert>
            ) : null}
            <div className="field">
              <label htmlFor="origin">Origin</label>
              <input
                id="origin"
                value={origin}
                onChange={(e) => setOrigin(e.target.value)}
                placeholder="https://shell.example"
                required
              />
            </div>
            <Button variant="primary" type="submit" disabled={add.isPending}>
              Allow origin
            </Button>
          </form>
          </>
        )}
      </PanelForm>
    </section>
  );
}

/**
 * The receiving-side credential surface (#498): mint, inventory and revoke the
 * connection credentials THIS instance issues for a peer to hold.
 *
 * It is deliberately NOT the same thing as a directory card. A card is this
 * instance VIEWING a peer, holding a credential minted over there. This is the
 * SERVING side: the write-only credentials a peer presents at our own directory
 * fetch. The two look alike, both say "credential", so the copy names the
 * distinction rather than trusting the layout to carry it.
 */
/** A minted value paired with the label the operator typed for it. */
type Disclosed = MintedConnectionValue & { readonly label: string };

export function ConnectionCredentials() {
  const connections = useConnections();
  const mint = useMintConnection();
  const [disclosed, setDisclosed] = useSensitiveState<Disclosed | null>(null);
  const [revoking, setRevoking] = useState<InstanceConnection | null>(null);

  const items = connections.data?.items ?? [];

  return (
    <section className="card" id="connection-credentials" aria-labelledby="connections-title">
      <h2 id="connections-title">Connection credentials</h2>
      <p>
        The credentials <strong>this</strong> instance issues for another to hold. A peer presents
        one at this instance&apos;s server-side directory fetch. It is the write-only counterpart to
        the connection credential you paste into <strong>Add a remote</strong> over on the viewing
        instance. It is <strong>not</strong> a directory card: a card is this instance reading a
        peer, this is a peer reading us.
      </p>

      {connections.isError ? (
        <Alert>
          The connection credentials could not be read. It is gated on{' '}
          <span className="mono">instance-config</span>.
        </Alert>
      ) : null}

      {connections.isSuccess && items.length === 0 ? (
        <p role="status">
          None minted. A peer cannot fetch this instance&apos;s directory until you mint one here and
          hand the value over.
        </p>
      ) : null}

      <ul className="connections">
        {items.map((connection) => (
          <ConnectionRow
            key={connection.id}
            connection={connection}
            onRevoke={() => setRevoking(connection)}
          />
        ))}
      </ul>

      <PanelForm opener="Mint a credential" readOnlySafe={false}>
        {(close) => (
          <MintConnectionForm
            mint={mint}
            onMinted={(minted) => {
              close();
              setDisclosed(minted);
            }}
          />
        )}
      </PanelForm>

      {disclosed === null ? null : (
        <ConnectionMintDialog minted={disclosed} onClose={() => setDisclosed(null)} />
      )}
      {revoking === null ? null : (
        <RevokeConnectionDialog connection={revoking} onClose={() => setRevoking(null)} />
      )}
    </section>
  );
}

/** ConnectionRow is one inventory entry: bounded metadata, no plaintext. */
export function ConnectionRow({
  connection,
  onRevoke,
}: {
  connection: InstanceConnection;
  onRevoke: () => void;
}) {
  const revokedAt = connection.revoked_at;
  const revoked = revokedAt !== undefined;
  const state = revoked ? 'revoked' : connection.live ? 'live' : 'expired';
  return (
    <li className="connection">
      <div className="connection__head">
        <h3 className="connection__label">{connection.label}</h3>
        {/* State as text first; the badge colour is decoration on a word. */}
        <Badge data-state={state} {...LIFETIME_TAG[state]}>
          {state}
        </Badge>
      </div>
      <p className="mono connection__prefix">{connection.prefix_hint}…</p>
      <dl className="connection__facts">
        <dt>Kind</dt>
        <dd className="mono">{connection.kind}</dd>
        <dt>Lifetime</dt>
        <dd>
          {connection.lifetime === 'indefinite'
            ? 'indefinite'
            : connection.expires_at === undefined
              ? 'finite'
              : `expires ${isoDay(connection.expires_at)}`}
        </dd>
        <dt>Created</dt>
        <dd>
          {isoDay(connection.created_at)} by <NamedId id={connection.created_by} name={connection.created_by_name} />
        </dd>
        <dt>Last used</dt>
        <dd>{connection.last_used_at === undefined ? 'never used' : isoDay(connection.last_used_at)}</dd>
        {revokedAt === undefined ? null : (
          <>
            <dt>Revoked</dt>
            <dd>{isoDay(revokedAt)}</dd>
          </>
        )}
      </dl>
      {revoked ? null : (
        <div className="actions">
          <Button
            type="button"
            aria-label={`Revoke ${connection.label}`}
            onClick={onRevoke}
          >
            Revoke
          </Button>
        </div>
      )}
    </li>
  );
}

type LifetimeChoice = 'default' | 'custom' | 'indefinite';

/**
 * MintConnectionForm names lifetime as a RADIO so the both-named 400 is
 * unreachable: the contract refuses a request that carries `lifetime_seconds`
 * and `indefinite` at once, so the UI can only ever send one of them.
 */
export function MintConnectionForm({
  mint,
  onMinted,
}: {
  mint: ReturnType<typeof useMintConnection>;
  onMinted: (result: Disclosed) => void;
}) {
  const [label, setLabel] = useState('');
  const [choice, setChoice] = useState<LifetimeChoice>('default');
  const [days, setDays] = useState('30');

  // The converted seconds, or null when the custom field is not a positive
  // whole-second lifetime the contract (minimum 1) would accept. `0.0001` days
  // rounds to zero and a huge value overflows to non-finite; both are refused
  // here rather than sent for the server to 400.
  const customSeconds = customLifetimeSeconds(days);
  const customInvalid = choice === 'custom' && customSeconds === null;

  const onSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const trimmed = label.trim();
    if (trimmed === '' || mint.pending || customInvalid) {
      return;
    }
    const input =
      choice === 'indefinite'
        ? { label: trimmed, indefinite: true }
        : choice === 'custom' && customSeconds !== null
          ? { label: trimmed, lifetimeSeconds: customSeconds }
          : { label: trimmed };
    void mint.mint(input).then(
      (result) => {
        onMinted({ ...result, label: trimmed });
        setLabel('');
        setChoice('default');
        setDays('30');
      },
      () => {
        // The failure is surfaced from mint.error; nothing to do here.
      },
    );
  };

  return (
    <form className="form" onSubmit={onSubmit} aria-label="Mint a credential" noValidate>
      <p>
        The label names the peer for the audit trail. It is descriptive, not enforced; this
        instance cannot verify who holds the value.
      </p>
      {mint.error !== null ? (
        <Alert>{mintFailureText(mint.error)}</Alert>
      ) : null}
      <div className="field">
        <label htmlFor="connection-label">Label</label>
        <input
          id="connection-label"
          value={label}
          onChange={(e) => setLabel(e.target.value)}
          maxLength={200}
          required
        />
      </div>
      <ChoiceGroup legend="Lifetime">
        <Radio
          name="lifetime"
          label="Instance default"
          checked={choice === 'default'}
          onChange={() => setChoice('default')}
        />
        <Radio
          id="lifetime-custom"
          name="lifetime"
          label="Expires after"
          checked={choice === 'custom'}
          onChange={() => setChoice('custom')}
        />
        {/* The number reveals on its own line under the radio that asks for it,
            instead of wrapping the sentence around the control. */}
        {choice === 'custom' ? (
          <Input
            id="lifetime-days"
            className="mint__lifetime-days"
            type="number"
            label="Days"
            min={1}
            value={days}
            onChange={(e) => setDays(e.target.value)}
            hint="Clamped to the instance ceiling."
            error={customInvalid ? 'Enter a whole number of days, at least 1.' : undefined}
          />
        ) : null}
        <Radio
          id="lifetime-indefinite"
          name="lifetime"
          label="Never expires (only if this instance allows it)"
          checked={choice === 'indefinite'}
          onChange={() => setChoice('indefinite')}
        />
      </ChoiceGroup>
      <Button
        variant="primary"
        type="submit"
        disabled={mint.pending || label.trim() === '' || customInvalid}
      >
        {mint.pending ? 'Minting…' : 'Mint credential'}
      </Button>
    </form>
  );
}

/**
 * ConnectionMintDialog is the display-once ceremony. The value exists only in
 * this dialog's props for as long as it is open: copy is best-effort, the
 * stored-confirmation gates dismissal, and a navigation while unstored is
 * routed through the same guard as Escape so the one disclosure is not lost to
 * a Back press or a reload.
 */
export function ConnectionMintDialog({
  minted,
  onClose,
}: {
  minted: Disclosed;
  onClose: () => void;
}) {
  const confirmation = useRef<HTMLInputElement>(null);
  const [stored, setStored] = useState(false);
  const [heldBack, setHeldBack] = useState(false);
  const [copyStatus, setCopyStatus] = useState<string | null>(null);

  const dismiss = () => {
    if (!stored) {
      setHeldBack(true);
      return;
    }
    onClose();
  };

  // Back, reload and tab close must not silently lose a value nothing returns.
  useNavigationGuard(!stored, dismiss);

  return (
    <Dialog
      title="Connection credential minted, shown exactly once"
      initialFocus={confirmation}
      onCancel={(event) => {
        event.preventDefault();
        dismiss();
      }}
      actions={
        <Button variant="primary" type="button" onClick={dismiss}>
          Done
        </Button>
      }
    >
      <p className="ceremony__scope">
        For <strong>{minted.label}</strong>. Hand this value to that peer; it goes into its{' '}
        <strong>Add a remote</strong> form as the connection credential.
      </p>
      <p className="mono machine__token">{minted.value}</p>
      {minted.clamped ? (
        <Alert tone="warn">
          The instance lifetime ceiling shortened this credential. It expires earlier than asked
          for, said now rather than discovered when it dies.
        </Alert>
      ) : null}
      <CeremonyNotice>
        This value is never retrievable again. The list shows metadata only. Store it in the
        consuming instance now; if it is lost, revoke this credential and mint a fresh one.
      </CeremonyNotice>
      <Button
        type="button"
        onClick={async () => {
          const result = await writeClipboard(minted.value);
          setCopyStatus(
            result === 'ok'
              ? 'Copied. The clipboard is now the only copy outside its target instance.'
              : 'This browser refused clipboard access, so nothing was copied.',
          );
        }}
      >
        Copy to clipboard
      </Button>
      {copyStatus === null ? null : (
        <p className="notice" role="status">{/* markup-check: copy receipt, not feedback */}
          <Glyph name="copy" className="alert__glyph" />
          <span>{copyStatus}</span>
        </p>
      )}
      <Checkbox
        id="connection-stored"
        label="I have stored this credential in its target instance."
        ref={confirmation}
        checked={stored}
        onChange={(event) => {
          setStored(event.target.checked);
          if (event.target.checked) {
            setHeldBack(false);
          }
        }}
      />
      {heldBack ? (
        <Alert>Confirm you have stored it. There is no second look at this value.</Alert>
      ) : null}
    </Dialog>
  );
}

/**
 * RevokeConnectionDialog states the consequence before it commits (AC#4).
 *
 * Revocation retires the credential and its principal. It does NOT touch
 * workspace sessions, those are governed by the origin allowlist, not this
 * credential, so the copy says exactly what it does and does not do, and a
 * double revoke surfaces the 409 rather than pretending a second act happened.
 */
export function RevokeConnectionDialog({
  connection,
  onClose,
}: {
  connection: InstanceConnection;
  onClose: () => void;
}) {
  const cancel = useRef<HTMLButtonElement>(null);
  const revoke = useRevokeConnection();

  const run = () => {
    revoke.mutate(connection.id, { onSuccess: onClose });
  };

  return (
    <Dialog
      title={`Revoke ${connection.label}?`}
      initialFocus={cancel}
      onCancel={(event) => {
        event.preventDefault();
        if (!revoke.isPending) {
          onClose();
        }
      }}
      actions={
        <>
          <Button
            type="button"
            ref={cancel}
            onClick={onClose}
            disabled={revoke.isPending}
          >
            Cancel
          </Button>
          <Button
            variant="primary"
            type="button"
            onClick={run}
            disabled={revoke.isPending}
          >
            {revoke.isPending ? 'Revoking…' : 'Revoke credential'}
          </Button>
        </>
      }
    >
      <p className="ceremony__scope">
        The credential and its principal are retired together. The peer holding it loses this
        instance&apos;s directory fetch at its <strong>next</strong> presentation; its card over
        there flips to <span className="mono">credential rejected</span>. Active workspace sessions
        are <strong>unaffected</strong>: those follow the origin allowlist, not this credential.
      </p>
      {revoke.isError ? (
        <Alert>{revokeFailureText(revoke.error)}</Alert>
      ) : null}
    </Dialog>
  );
}

/**
 * customLifetimeSeconds converts the days field to seconds, or null when the
 * result is not a lifetime the contract accepts. The contract's floor is one
 * second; the field's floor is one day, so this also mirrors `min={1}`. It
 * refuses fractional-day inputs that round below a second and any value large
 * enough to overflow a safe integer.
 */
function customLifetimeSeconds(days: string): number | null {
  const parsed = Number(days);
  if (!Number.isFinite(parsed) || parsed < 1) {
    return null;
  }
  const seconds = Math.round(parsed * 86_400);
  return Number.isSafeInteger(seconds) && seconds >= 1 ? seconds : null;
}

function mintFailureText(error: unknown): string {
  return statusText(error, {
    400: 'That mint was refused: the label must be present, and a finite lifetime and “never expires” cannot both be named. “Never expires” also requires this instance to allow indefinite credentials.',
    429: commonRefusalText.attempts,
  }, 'The credential could not be minted: the server could not be reached, or it answered something this client does not understand.', (e) => `The credential could not be minted (server error ${e.status}).`);
}

function revokeFailureText(error: unknown): string {
  return statusText(error, {
    409: 'This credential was already revoked. Nothing more to do, and no second event recorded.',
    429: commonRefusalText.attempts,
  }, 'The credential could not be revoked: the server could not be reached, or it answered something this client does not understand.', (e) => `The credential could not be revoked (server error ${e.status}).`);
}

/**
 * useWorkspaceLiveness keeps the card honest about a session it does not own.
 *
 * Both of the remote's kill switches, de-allowlisting this origin and revoking
 * the session in its own active-session list, take effect at the remote's next
 * request. This IS that request, so a workspace killed over there stops
 * claiming to be open over here within one poll rather than at the next thing
 * the human tries to do.
 */
function useWorkspaceLiveness(bearer: WorkspaceBearer | undefined, onEnded: () => void): void {
  useQuery({
    queryKey: ['workspace-liveness', bearer?.origin ?? '', bearer?.session ?? ''],
    queryFn: async () => {
      if (bearer === undefined) {
        return true;
      }
      const alive = await probeWorkspace(bearer);
      if (!alive) {
        onEnded();
      }
      return alive;
    },
    enabled: bearer !== undefined,
    refetchInterval: livenessPollMs,
    staleTime: 0,
  });
}

/**
 * WorkspacePicker is the bridge from "workspace open" to "operating a project":
 * it reads the REMOTE's own orgs and projects over the bearer and renders each
 * as a deep link into the matrix, tagged `?remote=<name>`.
 *
 * It reads live rather than from the directory snapshot for a load-bearing
 * reason: the matrix is addressed by org and project IDS, and the snapshot
 * carries only names. The ids exist only on the remote, so the shell resolves
 * them there, over the same bearer everything else in the workspace uses, which
 * is why this renders inside the workspace transport with its own isolated
 * cache, exactly like the surfaces it links to.
 */
function WorkspacePicker({ origin, remoteName }: { origin: string; remoteName: string }) {
  const [queries] = useState(() => makeQueryClient());
  const client = useMemo(() => createWorkspaceClient(origin), [origin]);
  // The picker's cache dies with the picker, the same way the connected
  // workspace retires its own: nothing read over the workspace bearer may
  // outlive the surface that read it.
  useEffect(() => () => retireQueryClient(queries), [queries]);
  return (
    <QueryClientProvider client={queries}>
      <WorkspaceContextProvider value={{ origin, remote: remoteName, client }}>
        <PickerBody remoteName={remoteName} />
      </WorkspaceContextProvider>
    </QueryClientProvider>
  );
}

function PickerBody({ remoteName }: { remoteName: string }) {
  const orgs = useOrgs(true);
  if (orgs.isPending) {
    return (
      <p role="status" className="remote__picker">
        Loading this instance&apos;s projects…
      </p>
    );
  }
  if (orgs.isError) {
    return (
      <Alert>The remote&apos;s projects could not be read. Your grants over there may not cover them.</Alert>
    );
  }
  if (orgs.data.items.length === 0) {
    return (
      <p role="status" className="remote__picker">
        You have access to no organisations on this remote.
      </p>
    );
  }
  return (
    <div className="remote__picker">
      <h3>Open a project</h3>
      {orgs.data.items.map((org) => (
        <OrgProjects key={org.id} orgId={org.id} orgName={org.name} remoteName={remoteName} />
      ))}
    </div>
  );
}

function OrgProjects({
  orgId,
  orgName,
  remoteName,
}: {
  orgId: string;
  orgName: string;
  remoteName: string;
}) {
  const projects = useProjects(orgId);
  const items = projects.data?.items ?? [];
  if (items.length === 0) {
    return null;
  }
  return (
    <div className="remote__picker-org">
      <p className="mono">{orgName}</p>
      <ul>
        {items.map((project) => (
          <li key={project.id}>
            <Link
              className="btn"
              to={withRemote(
                generatePath(surfaceById('matrix').path, { org: orgId, project: project.id }),
                remoteName,
              )}
            >
              {project.name}
            </Link>
          </li>
        ))}
      </ul>
    </div>
  );
}

/** Mirror the server's bare-HTTPS-origin grammar for client pre-flight checks. */
function remoteOriginForSubmit(url: string): string | null {
  if (!/^https:\/\/[^\s/?#@]+\/?$/.test(url)) {
    return null;
  }
  try {
    const parsed = new URL(url);
    if (
      parsed.protocol !== 'https:' ||
      parsed.hostname === '' ||
      parsed.username !== '' ||
      parsed.password !== '' ||
      parsed.pathname !== '/' ||
      parsed.search !== '' ||
      parsed.hash !== ''
    ) {
      return null;
    }
    return parsed.origin;
  } catch {
    return null;
  }
}

function addFailureText(error: unknown): string {
  return statusText(error, {
    400: 'That entry was refused: the URL must be a bare https origin and the fingerprint must be the base64 SHA-256 of the public key.',
    409: (e) => e.detail === 'self_connected'
      ? 'That is this instance. A remote must be another instance.'
      : 'The server could not verify this remote. Check that it is reachable, its credential and fingerprint are current, and it is not this instance or an instance already listed under another URL.',
    429: commonRefusalText.attempts,
  }, 'The remote could not be added: the server could not be reached, or it answered something this client does not understand.', (e) => `The remote could not be added (server error ${e.status}).`);
}
