import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor } from 'storybook/test';

import { MatrixPublishSheet } from './MatrixPublishSheet.tsx';

// Every story reuses one publish target (env `env_a`, revision r1) and varies
// only problems/protectedEnvironmentIds.
const meta = {
  title: 'Features/Values/MatrixPublishSheet',
  id: 'routes-matrixpublishsheet',
  component: MatrixPublishSheet,
  tags: ['ai-generated'],
  args: {
    refData: { org: 'org_a', project: 'prj_a' },
    environments: [
      {
        id: 'env_a',
        org_id: 'org_a',
        project_id: 'prj_a',
        name: 'preview',
        display_order: 0,
        created_at: '2026-09-12T00:00:00Z',
      },
    ],
    revisions: new Map([['env_a', 1n]]),
    pendingByEnvironment: new Map([
      [
        'env_a',
        [
          {
            versionId: 'pcv_a',
            keyId: 'key_a',
            name: 'PORT',
            classification: 'config',
            operation: 'set',
            configPreview: '8080',
          },
        ],
      ],
    ]),
    problems: [],
    protectedEnvironmentIds: [],
    busy: false,
    mutationError: null,
    onPublish: fn(),
    onDiscard: fn(),
    onClose: fn(),
  },
} satisfies Meta<typeof MatrixPublishSheet>;

export default meta;
type Story = StoryObj<typeof meta>;

// Unprotected, no problems: the environment is ready and publishing fires the
// callback with its id. No protected targets means `run` resolves without a
// reveal fetch, so clicking Publish here is safe.
export const Default: Story = {
  play: async ({ args, canvas }) => {
    args.onPublish.mockClear();
    // The row says what it is: a checkbox named for the environment it includes,
    // the eyebrow over its key list, and readiness as a word in a badge.
    await expect(
      canvas.getByRole('group', { name: 'Environments to publish' }),
    ).toBeVisible();
    await expect(canvas.getByRole('checkbox', { name: 'preview' })).toBeChecked();
    await expect(canvas.getByText('changes')).toBeVisible();
    await expect(canvas.getByText('ready')).toBeVisible();
    await userEvent.click(canvas.getByRole('button', { name: /Publish selected/ }));
    await waitFor(() => expect(args.onPublish).toHaveBeenCalledWith(['env_a'], expect.any(Function)));
  },
};

// A validation problem on the environment blocks its checkbox and disables
// Publish; the sheet names the offending key.
export const Blocked: Story = {
  args: {
    problems: [
      {
        keyId: 'key_a',
        keyName: 'PORT',
        groupId: '',
        environmentId: 'env_a',
        kind: 'validation',
        message: 'PORT must be a valid port number',
      },
    ],
  },
  play: async ({ canvas }) => {
    await expect(canvas.getByText('blocked')).toBeVisible();
    await expect(canvas.getByRole('checkbox', { name: 'preview' })).toBeDisabled();
    await expect(canvas.getByRole('alert')).toHaveTextContent('Publish blocked: PORT in preview');
    await expect(canvas.getByRole('button', { name: /Publish selected/ })).toBeDisabled();
  },
};

// In the hosted demo a blocked environment says the block is deliberate and
// names the key that is missing, whichever key the demo admin made required.
export const DemoBlocked: Story = {
  args: {
    demo: true,
    problems: [
      {
        keyId: 'key_a',
        keyName: 'AUTH_SECRET',
        groupId: '',
        environmentId: 'env_a',
        kind: 'required-absent',
        message: 'AUTH_SECRET is required in preview',
      },
    ],
  },
  play: async ({ canvas }) => {
    await expect(canvas.getByRole('alert')).toHaveTextContent('Publish blocked: AUTH_SECRET in preview');
    await expect(canvas.getByText(/The demo leaves AUTH_SECRET missing or invalid in preview/)).toBeVisible();
  },
};

// A protected environment gates Publish behind an explicit confirmation; ticking
// it enables the button. We stop at enabling — clicking would open the reveal
// ceremony and fetch, which this pure-props story does not stub.
export const Protected: Story = {
  args: {
    protectedEnvironmentIds: ['env_a'],
  },
  play: async ({ canvas, canvasElement }) => {
    const publish = canvas.getByRole('button', { name: /Publish selected/ });
    await expect(publish).toBeDisabled();
    // The protected column is named by a danger tag carrying the lock.
    const tag = canvasElement.querySelector('.badge--danger');
    await expect(tag).toHaveTextContent('PROTECTED');
    await expect(tag?.querySelector('svg')?.getAttribute('data-glyph')).toBe('lock');
    await userEvent.click(
      canvas.getByRole('checkbox', { name: /I confirm publishing to protected/ }),
    );
    await expect(publish).toBeEnabled();
  },
};

// A policy covers the environment: the row says a publish becomes a request.
export const NeedsApproval: Story = {
  args: {
    approvalEnvironmentIds: ['env_a'],
  },
  play: async ({ canvas }) => {
    await expect(canvas.getByText('needs approval')).toBeVisible();
    await expect(canvas.getByText('sends a change request')).toBeVisible();
  },
};

// Drafts already under review are left out until ticked again.
export const AlreadySubmitted: Story = {
  args: {
    submittedEnvironmentIds: ['env_a'],
  },
  play: async ({ canvas }) => {
    await expect(canvas.getByText('already submitted for approval')).toBeVisible();
    await expect(canvas.getByRole('checkbox', { name: 'preview' })).not.toBeChecked();
    await expect(canvas.getByRole('button', { name: /Publish selected/ })).toBeDisabled();
    await userEvent.click(canvas.getByRole('checkbox', { name: 'preview' }));
    await expect(canvas.getByRole('button', { name: /Publish selected/ })).toBeEnabled();
  },
};

// Nothing is sent until it is known which environments need their own request.
export const CheckingApprovals: Story = {
  args: {
    checkingApprovals: true,
    environments: ['env_a', 'env_b'].map((id, order) => ({
      id,
      org_id: 'org_a',
      project_id: 'prj_a',
      name: id,
      display_order: order,
      created_at: '2026-09-12T00:00:00Z',
    })),
    revisions: new Map([
      ['env_a', 1n],
      ['env_b', 1n],
    ]),
    pendingByEnvironment: new Map(
      ['env_a', 'env_b'].map((id) => [
        id,
        [
          {
            versionId: `pcv_${id}`,
            keyId: 'key_a',
            name: 'PORT',
            classification: 'config' as const,
            operation: 'set' as const,
            configPreview: '8080',
          },
        ],
      ]),
    ),
  },
  play: async ({ canvas }) => {
    await expect(canvas.getByRole('button', { name: /Publish selected/ })).toBeDisabled();
  },
};
