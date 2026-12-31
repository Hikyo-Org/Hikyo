import type { Meta, StoryObj } from '@storybook/react-vite';
import { zAuthMethods, zIncident, zIncidentItemList } from '@hikyo/zod';
import { expect, spyOn, userEvent, waitFor, within } from 'storybook/test';
import type { z } from 'zod';

import type { MockRoute } from '../../.storybook/withApp.tsx';
import { expectLeftAlignedPage } from '../../.storybook/layout.ts';
import { topLayerDocs } from '../../.storybook/topLayerDocs.ts';
import { authenticatedIdentity } from '../testkit/identity.ts';
import { Incidents } from './Incidents.tsx';

const incidentId = 'inc_00000000-0000-0000-0000-000000000001';

const incident = {
  id: incidentId,
  scope_kind: 'account',
  scope_id: 'usr_00000000-0000-0000-0000-00000000000b',
  org: 'org_00000000-0000-0000-0000-000000000001',
  status: 'open',
  opened_by: 'usr_00000000-0000-0000-0000-00000000000a',
  opened_at: '2026-11-23T09:00:00Z',
  counts: { pending: 3, refused: 1, done: 2, unknown: 1, attested: 0, blocked: 0, out_of_scope: 0 },
} satisfies z.input<typeof zIncident>;

// One item per state the page must tell apart: a refused containment (pending
// with owner_failed), one that has not run yet, a rotation whose live state is
// halted and one the server could no longer find, and a confirmed revoke.
const items = {
  items: [
    {
      id: 'itm_00000000-0000-0000-0000-000000000001', owner_function: 'account.contain', object_kind: 'account',
      object_id: 'usr_00000000-0000-0000-0000-00000000000b', outcome: 'pending', reason: 'owner_failed', refused: true, attestable: false,
      updated_at: '2026-11-23T09:01:00Z',
    },
    {
      id: 'itm_00000000-0000-0000-0000-000000000002', owner_function: 'session.revoke', object_kind: 'session',
      object_id: 'ses_00000000-0000-0000-0000-000000000001', outcome: 'pending', refused: false, attestable: false,
      updated_at: '2026-11-23T09:00:00Z',
    },
    {
      id: 'itm_00000000-0000-0000-0000-000000000003', owner_function: 'rotation.halt', object_kind: 'rotation',
      object_id: 'rot_00000000-0000-0000-0000-000000000001', outcome: 'done', refused: false, attestable: false, object_state: 'halted',
      updated_at: '2026-11-23T09:02:00Z',
    },
    {
      id: 'itm_00000000-0000-0000-0000-000000000004', owner_function: 'rotation.halt', object_kind: 'rotation',
      object_id: 'rot_00000000-0000-0000-0000-000000000002', outcome: 'unknown', reason: 'owner_unconfirmed', refused: false, attestable: false,
      object_state: 'gone', updated_at: '2026-11-23T09:02:00Z',
    },
    {
      id: 'itm_00000000-0000-0000-0000-000000000005', owner_function: 'developer_credential.revoke', object_kind: 'developer_credential',
      object_id: 'devc_00000000-0000-0000-0000-000000000001', outcome: 'done', refused: false, attestable: false,
      updated_at: '2026-11-23T09:02:00Z',
    },
    {
      id: 'itm_00000000-0000-0000-0000-000000000006', owner_function: 'dynamic_provider.upstream_revoke', object_kind: 'dynamic_lease',
      object_id: 'dyl_00000000-0000-0000-0000-000000000001', outcome: 'pending', reason: 'upstream_not_observable', refused: false, attestable: true,
      updated_at: '2026-11-23T09:02:00Z',
    },
  ],
} satisfies z.input<typeof zIncidentItemList>;

const incidentRoute = (rest: Partial<MockRoute>): MockRoute => ({ url: /\/api\/v1\/incidents\/[^/]+(\?|$)/, ...rest });
const itemsRoute = (rest: Partial<MockRoute>): MockRoute => ({ url: /\/incidents\/[^/]+\/items(\?|$)/, ...rest });

const path = '/orgs/acme/incidents';
const routePath = '/orgs/:org/incidents';

const meta = {
  title: 'Pages/Incidents',
  id: 'routes-incidents',
  component: Incidents,
  tags: ['ai-generated'],
  parameters: { ...topLayerDocs, app: { auth: true, path, routePath, responses: [] } },
} satisfies Meta<typeof Incidents>;

export default meta;
type Story = StoryObj<typeof meta>;

// No incident chosen yet: the open incidents, then the open form.
export const OpenForm: Story = {
  parameters: {
    app: {
      auth: true,
      path,
      routePath,
      responses: [{ url: /\/api\/v1\/incidents\?/, query: { org: 'acme' }, body: { items: [incident] } }],
    },
  },
  play: async ({ canvas }) => {
    await waitFor(() => expect(canvas.getByRole('button', { name: /^Account usr_/ })).toBeVisible());
    await waitFor(() => expect(canvas.getByRole('button', { name: 'Open incident' })).toBeVisible());
    await expectLeftAlignedPage(canvas.getByRole('heading', { level: 1 }));
    await userEvent.selectOptions(canvas.getByRole('combobox', { name: 'Scope' }), 'project');
    await expect(canvas.getByRole('textbox', { name: 'Project' })).toBeVisible();
  },
};

// An incident with a refused item, a not-yet-run item and two rotation items
// showing the rotation's own live state.
export const Ledger: Story = {
  parameters: {
    app: {
      auth: true,
      path: `${path}?incident=${incidentId}`,
      routePath,
      responses: [itemsRoute({ body: items }), incidentRoute({ body: incident })],
    },
  },
  play: async ({ canvas }) => {
    const table = await canvas.findByRole('table');
    // A refused item and a not-yet-run item read differently.
    await expect(within(table).getByText('Refused by its owner')).toBeVisible();
    await expect(within(table).getByText('The owner refused this item.')).toBeVisible();
    await expect(within(table).getAllByText('Not yet run')).toHaveLength(2);
    // The rotation's own state, as the server read it.
    await expect(within(table).getByText('halted')).toBeVisible();
    await expect(within(table).getByText('gone')).toBeVisible();
    // Attest is offered only where the server says it would be accepted.
    await expect(within(table).getAllByRole('button', { name: /^Attest/ })).toHaveLength(1);
    await expect(canvas.getByRole('button', { name: 'Resume open items' })).toBeVisible();
    await expect(canvas.getByRole('button', { name: 'Close with residuals' })).toBeVisible();
  },
};

// Attesting names who states it and is never offered as a confirmation.
export const AttestDialog: Story = {
  parameters: Ledger.parameters,
  play: async ({ canvas }) => {
    await canvas.findByRole('table');
    await userEvent.click(canvas.getAllByRole('button', { name: /^Attest/ })[0] ?? canvas.getByRole('table'));
    await waitFor(() => expect(canvas.getByText(/An attestation is your statement/)).toBeVisible());
  },
};

const factors = { url: '/api/v1/auth/totp', body: { confirmed: true, pending: false, has_password: true, has_passkey: false, can_reauth_oidc: false } };

// Resume lists the open items and asks for the proof before anything runs.
export const ResumeDialog: Story = {
  parameters: { app: { ...Ledger.parameters?.['app'], responses: [itemsRoute({ body: items }), incidentRoute({ body: incident }), factors] } },
  play: async ({ canvas }) => {
    await canvas.findByRole('table');
    await userEvent.click(canvas.getByRole('button', { name: 'Resume open items' }));
    await waitFor(() => expect(canvas.getByText(/Resume runs each open item below/)).toBeVisible());
    await expect(canvas.getByLabelText('Code or password')).toBeVisible();
  },
};

const signInApp = (status: MockRoute, ...more: MockRoute[]) => ({
  app: {
    ...Ledger.parameters?.['app'],
    identity: {
      ...authenticatedIdentity,
      session: { ...authenticatedIdentity.session, assurance: { ...authenticatedIdentity.session.assurance, method: 'oidc:corp', provider: 'corp' } },
    },
    responses: [
      itemsRoute({ body: items }), incidentRoute({ body: incident }), status, ...more,
      {
        url: '/api/v1/auth/methods',
        body: {
          local_login_enabled: true, signup_open: false, signup_paused: false, signup_methods: [],
          providers: [{ slug: 'corp', display_name: 'Corporate IdP', kind: 'oidc' }],
        } satisfies z.input<typeof zAuthMethods>,
      },
    ],
  },
});
const federatedOnly = { url: '/api/v1/auth/totp', body: { ...factors.body, confirmed: false, has_password: false, can_reauth_oidc: true } };

// An account with no local credential confirms with a new sign-in at its provider.
export const ResumeDialogSignIn: Story = {
  parameters: signInApp(federatedOnly),
  play: async ({ canvas }) => {
    await canvas.findByRole('table');
    await userEvent.click(canvas.getByRole('button', { name: 'Resume open items' }));
    await waitFor(() => expect(canvas.getByText(/Confirming opens Corporate IdP to sign you in again/)).toBeVisible());
    await expect(canvas.queryByLabelText('Code or password')).toBeNull();
    await expect(canvas.getByRole('button', { name: 'Run open items' })).toBeEnabled();
  },
};

// How the account confirms is not known yet: nothing can be confirmed.
export const ResumeDialogChecking: Story = {
  parameters: signInApp({ url: '/api/v1/auth/totp', pending: true }),
  play: async ({ canvas }) => {
    await canvas.findByRole('table');
    await userEvent.click(canvas.getByRole('button', { name: 'Resume open items' }));
    await waitFor(() => expect(canvas.getByText(/Checking how your account confirms this/)).toBeVisible());
    await expect(canvas.getByRole('button', { name: 'Run open items' })).toBeDisabled();
  },
};

// The provider's window is open and the dialog waits for it.
export const ResumeDialogSigningIn: Story = {
  parameters: signInApp(federatedOnly, { url: '/api/v1/auth/oidc/corp/start', method: 'POST', pending: true }),
  beforeEach: () => {
    // A frame stands in for the popup: the start never answers, so nothing loads in it.
    const frame = document.createElement('iframe');
    frame.hidden = true;
    document.body.append(frame);
    const open = spyOn(globalThis, 'open').mockReturnValue(frame.contentWindow);
    return () => { open.mockRestore(); frame.remove(); };
  },
  play: async ({ canvas }) => {
    await canvas.findByRole('table');
    await userEvent.click(canvas.getByRole('button', { name: 'Resume open items' }));
    await waitFor(() => expect(canvas.getByRole('button', { name: 'Run open items' })).toBeEnabled());
    await userEvent.click(canvas.getByRole('button', { name: 'Run open items' }));
    await waitFor(() => expect(canvas.getByText('Signing in…')).toBeVisible());
    await expect(canvas.getByRole('button', { name: 'Run open items' })).toBeDisabled();
  },
};

// The sign-in could not start: the dialog keeps the list, and names another way.
export const ResumeDialogSignInFailed: Story = {
  parameters: signInApp(federatedOnly),
  beforeEach: () => {
    const open = spyOn(globalThis, 'open').mockReturnValue(null);
    return () => { open.mockRestore(); };
  },
  play: async ({ canvas }) => {
    await canvas.findByRole('table');
    await userEvent.click(canvas.getByRole('button', { name: 'Resume open items' }));
    await waitFor(() => expect(canvas.getByRole('button', { name: 'Run open items' })).toBeEnabled());
    await userEvent.click(canvas.getByRole('button', { name: 'Run open items' }));
    await waitFor(() => expect(within(canvas.getByRole('dialog')).getByRole('alert')).toHaveTextContent(/Allow popups.*Another responder/));
    await expect(canvas.getByRole('button', { name: 'Run open items' })).toBeEnabled();
  },
};

// The ledger read is refused: one sentence, never the raw status.
export const NotFound: Story = {
  parameters: {
    app: {
      auth: true,
      path: `${path}?incident=${incidentId}`,
      routePath,
      responses: [itemsRoute({ status: 404, body: { error: 'not found' } }), incidentRoute({ status: 404, body: { error: 'not found' } })],
    },
  },
  play: async ({ canvas }) => {
    await waitFor(() => expect(canvas.getByText(/No such incident, or you may not work it/)).toBeVisible());
  },
};

// The ledger read never settles: the loading status stands.
export const Loading: Story = {
  parameters: {
    app: {
      auth: true,
      path: `${path}?incident=${incidentId}`,
      routePath,
      responses: [itemsRoute({ pending: true }), incidentRoute({ pending: true })],
    },
  },
  play: async ({ canvas }) => {
    await waitFor(() => expect(canvas.getByText(/loading the incident/i)).toBeVisible());
  },
};
