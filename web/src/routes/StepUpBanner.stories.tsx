import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, waitFor } from 'storybook/test';

import type { WhoAmI } from '../api/session.ts';
import { authenticatedIdentity } from '../testkit/identity.ts';
import { StepUpBanner } from './StepUpBanner.tsx';

import { topLayerDocs } from '../../.storybook/topLayerDocs.ts';

// A browser session minted at password assurance: the login floor enrols no
// second factor, so the banner's whole reason to exist is this shape.
const passwordOnly: WhoAmI = {
  ...authenticatedIdentity,
  session: {
    ...authenticatedIdentity.session,
    assurance: { ...authenticatedIdentity.session.assurance, factors: ['password'] },
  },
};

const totpConfirmed = { url: '/api/v1/auth/totp', body: { confirmed: true, pending: false, has_password: true, has_passkey: true, can_reauth_oidc: true } };
const noTotp = { url: '/api/v1/auth/totp', body: { confirmed: false, pending: false, has_password: true, has_passkey: true, can_reauth_oidc: true } };
const noPasskeys = { url: '/api/v1/auth/webauthn/credentials', body: { passkeys: [] } };
const onePasskey = {
  url: '/api/v1/auth/webauthn/credentials',
  body: {
    passkeys: [
      {
        id: 'pk_01989abc-def0-7123-8123-000000000001',
        label: 'YubiKey 5C',
        discoverable: true,
        disabled: false,
        created_at: '2026-08-22T10:00:00Z',
        last_used_at: '2026-09-01T09:00:00Z',
      },
    ],
  },
};

const meta = {
  title: 'Shared/StepUpBanner',
  id: 'routes-stepupbanner',
  component: StepUpBanner,
  tags: ['ai-generated'],
  args: { session: passwordOnly },
  parameters: topLayerDocs,
} satisfies Meta<typeof StepUpBanner>;

export default meta;
type Story = StoryObj<typeof meta>;

// A confirmed authenticator with no passkey: the banner offers the code form.
export const AuthenticatorCode: Story = {
  parameters: { app: { auth: true, responses: [totpConfirmed, noPasskeys] } },
  play: async ({ canvas }) => {
    await expect(
      await canvas.findByRole('heading', { name: /unlock admin actions with your second factor/i }),
    ).toBeVisible();
    await expect(canvas.getByLabelText(/authenticator code/i)).toBeVisible();
    await expect(canvas.getByRole('button', { name: /present code/i })).toBeDisabled();
  },
};

// A registered passkey and no authenticator: the banner offers the passkey button.
export const Passkey: Story = {
  parameters: { app: { auth: true, responses: [noTotp, onePasskey] } },
  play: async ({ canvas }) => {
    await expect(await canvas.findByRole('button', { name: /use a passkey/i })).toBeVisible();
  },
};

// A federated or passkey session holding instance authority the server withholds.
export const InstanceAdminStepUp: Story = {
  args: { session: { ...passwordOnly, instance_authority_withheld: 'instance-step-up' } },
  parameters: { app: { auth: true, responses: [noTotp, noPasskeys] } },
  play: async ({ canvas }) => {
    await expect(
      await canvas.findByRole('heading', { name: /instance administration needs a step-up/i }),
    ).toBeVisible();
    await expect(await canvas.findByText(/enrol one under account & security/i)).toBeVisible();
  },
};

// A classical passkey cannot restore instance authority, so it is not offered.
export const InstanceAdminStepUpClassicalPasskey: Story = {
  args: { session: { ...passwordOnly, instance_authority_withheld: 'instance-step-up' } },
  parameters: { app: { auth: true, responses: [totpConfirmed, onePasskey] } },
  play: async ({ canvas }) => {
    await expect(await canvas.findByLabelText(/authenticator code/i)).toBeVisible();
    await expect(canvas.queryByRole('button', { name: /use a passkey/i })).toBeNull();
  },
};

export const InstanceAdminStepUpMLDSAPasskey: Story = {
  args: {
    session: { ...passwordOnly, instance_authority_withheld: 'instance-step-up', instance_step_up_passkey: true },
  },
  parameters: { app: { auth: true, responses: [noTotp, onePasskey] } },
  play: async ({ canvas }) => {
    await expect(await canvas.findByRole('button', { name: /use a passkey/i })).toBeVisible();
  },
};

// The channel refusal stays, and the tenant MFA step-up stays reachable.
export const RefusedAdminChannel: Story = {
  args: { session: { ...passwordOnly, instance_authority_withheld: 'admin-channel' } },
  parameters: { app: { auth: true, responses: [totpConfirmed, noPasskeys] } },
  play: async ({ canvas }) => {
    await expect(await canvas.findByLabelText(/authenticator code/i)).toBeVisible();
    await expect(
      canvas.getByRole('heading', { name: /not available over this connection/i }),
    ).toBeVisible();
  },
};

export const RefusedAdminChannelWithSecondFactor: Story = {
  args: {
    session: {
      ...passwordOnly,
      instance_authority_withheld: 'admin-channel',
      session: {
        ...passwordOnly.session,
        assurance: { ...passwordOnly.session.assurance, factors: ['password', 'totp'] },
      },
    },
  },
  parameters: { app: { auth: true, responses: [totpConfirmed, noPasskeys] } },
  play: async ({ canvas }) => {
    // Nothing here waits on a query, so the first match can be the tree the
    // app shell replaces once its identity settles.
    await waitFor(() =>
      expect(
        canvas.getByRole('heading', { name: /not available over this connection/i }),
      ).toBeVisible(),
    );
    await expect(canvas.queryByLabelText(/authenticator code/i)).toBeNull();
  },
};

// A failed factor lookup keeps the notice and offers a retry, not a factor.
export const InstanceAdminStepUpLookupFailed: Story = {
  args: { session: { ...passwordOnly, instance_authority_withheld: 'instance-step-up' } },
  parameters: {
    app: {
      auth: true,
      responses: [{ url: totpConfirmed.url, status: 500, body: { error: { code: 'internal', message: 'Internal' } } }, noPasskeys],
    },
  },
  play: async ({ canvas }) => {
    await expect(await canvas.findByRole('button', { name: /try again/i })).toBeVisible();
    await expect(canvas.getByRole('heading', { name: /instance administration needs a step-up/i })).toBeVisible();
    await expect(canvas.queryByLabelText(/authenticator code/i)).toBeNull();
  },
};
