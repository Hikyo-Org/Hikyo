// @vitest-environment happy-dom
import { act } from 'react';
import { MemoryRouter, Route, Routes } from 'react-router';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { ApiError } from '../api/client.ts';
import type { Grant } from '../api/identities.ts';
import { renderForm } from '../testkit/renderForm.tsx';
import { Members } from './Members.tsx';

type GrantsQuery = {
  data: { items: Grant[]; count: number; can_reset_credential?: boolean } | undefined;
  error: unknown;
  isError: boolean;
  isPending: boolean;
  isSuccess: boolean;
  refetch: ReturnType<typeof vi.fn>;
};

type Mocks = { instanceGrants: GrantsQuery; orgGrants: GrantsQuery; orgGrantsCalls: string[]; revoke: ReturnType<typeof vi.fn> };

const idle = (): GrantsQuery => ({
  data: undefined,
  error: null,
  isError: false,
  isPending: false,
  isSuccess: false,
  refetch: vi.fn(),
});

const mocks = vi.hoisted(
  (): Mocks => ({
    instanceGrants: {
      data: undefined,
      error: null,
      isError: false,
      isPending: true,
      isSuccess: false,
      refetch: vi.fn(),
    },
    orgGrants: {
      data: undefined,
      error: null,
      isError: false,
      isPending: false,
      isSuccess: false,
      refetch: vi.fn(),
    },
    orgGrantsCalls: [],
    revoke: vi.fn(),
  }),
);

vi.mock('../api/access.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/access.ts')>();
  return {
    ...actual,
    useInstanceGrants: () => mocks.instanceGrants,
    useOrgGrants: (org: string) => {
      mocks.orgGrantsCalls.push(org);
      return mocks.orgGrants;
    },
    useRevokeGrant: () => ({ isPending: false, variables: undefined, mutate: mocks.revoke }),
    useCreateGrants: () => ({ isPending: false, mutate: vi.fn() }),
    useApplyTemplate: () => ({ isPending: false, mutate: vi.fn() }),
  };
});

vi.mock('../api/settings.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/settings.ts')>();
  return {
    ...actual,
    useOrg: () => ({ data: undefined, isError: false }),
    useOrgTopology: () => ({ projects: [], isError: false, isPending: false, ready: false }),
    useInstanceOrgs: () => ({
      data: { items: [{ id: 'org_acme', name: 'Acme', active: true, created_at: '2026-08-24T08:00:00Z', origin: 'manual' }], count: 1 },
      isError: false,
      isPending: false,
      isSuccess: true,
    }),
  };
});

vi.mock('../app/AuthProvider.tsx', () => ({
  useInstanceOperator: () => false,
  useAuth: () => ({ identity: { principal: { id: 'usr_current' } } }),
}));

vi.mock('../ui/useModalDialog.ts', async (importActual) => {
  const actual = await importActual<typeof import('../ui/useModalDialog.ts')>();
  return { ...actual, useModalDialog: () => ({ current: null }) };
});

const instanceGrant: Grant = {
  id: 'grn_1',
  principal_id: 'prn_1',
  capability: 'instance-config',
  scope: {},
  origins: [{ kind: 'break-glass', subject: 'host' }],
  created_at: '2026-08-24T08:00:00Z',
};

async function renderInstanceMembers() {
  return renderForm(
    <MemoryRouter initialEntries={['/instance/members']}>
      <Routes>
        <Route path="/instance/members" element={<Members scope={{ kind: 'instance' }} />} />
      </Routes>
    </MemoryRouter>,
  );
}

function text(container: HTMLElement, selector: string): string {
  return container.querySelector(selector)?.textContent ?? '';
}

describe('Members at instance scope', () => {
  beforeEach(() => {
    mocks.orgGrantsCalls.length = 0;
    mocks.revoke.mockClear();
    mocks.orgGrants = idle();
    mocks.instanceGrants = {
      data: { items: [instanceGrant], count: 1 },
      error: null,
      isError: false,
      isPending: false,
      isSuccess: true,
      refetch: vi.fn(),
    };
  });

  it('lists instance grants under an instance heading and offers only the instance scope', async () => {
    const view = await renderInstanceMembers();
    expect(text(view.container, 'h1')).toMatch(/^Members\s*·\s*Instance$/);
    expect(view.container.querySelector('#members-list')?.textContent).toContain('instance-config');
    expect(view.container.querySelector('#members-list')?.textContent).toContain('break-glass: host');
    expect(text(view.container, '#members-list')).toContain('inherit downward into every organisation');
    // The org read is disabled: no organisation is addressed.
    expect(mocks.orgGrantsCalls).toEqual(['']);

    const open = [...view.container.querySelectorAll('button')].find((b) => b.textContent === 'Add access');
    if (open === undefined) throw new Error('no Add access button');
    expect(open.disabled).toBe(false);
    await act(async () => open.click());
    const scope = [...view.container.querySelectorAll('select')].find(
      (s) => view.container.querySelector(`label[for="${s.id}"]`)?.textContent === 'Scope',
    );
    if (scope === undefined) throw new Error('no Scope select');
    expect([...scope.options].map((o) => o.textContent)).toEqual([
      'Choose a scope…',
      'This instance (every organisation)',
    ]);
    expect(view.container.textContent).toContain('Instance scope reaches every organisation');
    await view.unmount();
  });

  it('renders member names and selects grants using the underlying principal ID', async () => {
    mocks.instanceGrants.data = { items: [{ ...instanceGrant, principal_name: 'Dana Jacobs' }], count: 1 };
    const view = await renderInstanceMembers();
    try {
      expect(view.container.querySelector('.member-name')?.textContent?.trim()).toBe('Dana Jacobs');
      // Membership is an organisation fact: this page has none to remove from.
      expect(view.container.textContent).not.toContain('Remove member');
      const open = [...view.container.querySelectorAll('button')].find((b) => b.textContent === 'Add access');
      if (open === undefined) throw new Error('no Add access button');
      await act(async () => open.click());
      const option = [...view.container.querySelectorAll('option')].find((o) => o.textContent === 'Dana Jacobs');
      expect(option?.value).toBe('prn_1');
    } finally { await view.unmount(); }
  });

  it('renders a second-factor refusal as its own state', async () => {
    mocks.instanceGrants = {
      data: undefined,
      error: new ApiError(403, 'forbidden'),
      isError: true,
      isPending: false,
      isSuccess: false,
      refetch: vi.fn(),
    };
    const view = await renderInstanceMembers();
    expect(text(view.container, '[role="alert"]')).toContain('Instance grants require a second factor');
    await view.unmount();
  });
});

describe('Members at organisation scope without manage-members', () => {
  beforeEach(() => {
    mocks.instanceGrants = idle();
  });

  const staleRows = {
    items: [
      {
        id: 'grn_stale',
        principal_id: 'usr_stale',
        capability: 'read',
        scope: { org_id: 'org_acme' },
        origins: [{ kind: 'manual', subject: 'usr_admin' }],
        created_at: '2026-08-24T08:00:00Z',
      },
    ],
    count: 1,
  };

  const renderOrg = () =>
    renderForm(
      <MemoryRouter initialEntries={['/orgs/org_acme/members']}>
        <Routes>
          <Route path="/orgs/:org/members" element={<Members scope={{ kind: 'org' }} />} />
        </Routes>
      </MemoryRouter>,
    );

  it('treats a 403 as the second-factor refusal it is, keeping the recovery path', async () => {
    mocks.orgGrants = { ...idle(), data: staleRows, error: new ApiError(403, 'refused'), isError: true };
    const view = await renderOrg();
    expect(text(view.container, '[role="alert"]')).toContain('Managing members requires a second factor');
    // A refused refetch must not keep showing the last page or its controls.
    expect(view.container.textContent).not.toContain('usr_stale');
    const buttons = [...view.container.querySelectorAll('button')].map((b) => b.textContent);
    expect(buttons).not.toContain('Add access');
    expect(buttons).not.toContain('Invite');
    expect(buttons.some((b) => b?.startsWith('Reset credential'))).toBe(false);
    expect(buttons.some((b) => b?.startsWith('Revoke'))).toBe(false);
    await view.unmount();
  });

  it('hides the grant, invite and reset actions on a 404 listing refusal and says why', async () => {
    mocks.orgGrants = { ...idle(), data: staleRows, error: new ApiError(404, 'refused'), isError: true };
    const view = await renderOrg();
    expect(view.container.querySelector('[role="alert"]')).toBeNull();
    const statuses = [...view.container.querySelectorAll('[role="status"]')].map((s) => s.textContent);
    expect(statuses).toContain(
      'You hold no manage-members here: this list shows only what you are allowed to see.',
    );
    expect(view.container.textContent).not.toContain('usr_stale');
    const buttons = [...view.container.querySelectorAll('button')].map((b) => b.textContent);
    expect(buttons).not.toContain('Add access');
    expect(buttons).not.toContain('Invite');
    expect(buttons.some((b) => b?.startsWith('Reset credential'))).toBe(false);
    await view.unmount();
  });
});

// This permission is outside the narrowed-rule vocabulary. The card must
// still offer its original revoke operation, with its original stored ID.
it('edits and revokes an instance permission from its access card without migrating it', async () => {
  mocks.instanceGrants = {
    ...idle(), isSuccess: true,
    data: { items: [instanceGrant], count: 1 },
  };
  const view = await renderInstanceMembers();
  try {
    expect(view.container.querySelector('#members-list table')).toBeNull();
    expect(view.container.querySelectorAll('#members-list .access-rule')).toHaveLength(1);
    const edit = [...view.container.querySelectorAll('button')].find((b) => b.textContent?.startsWith('Edit access'));
    if (edit === undefined) throw new Error('No access card editor.');
    await act(async () => edit.click());
    const dialog = view.container.querySelector('dialog');
    expect(dialog?.textContent).toContain('instance-config');
    expect(dialog?.textContent).toContain('break-glass: host');
    const revoke = dialog?.querySelector<HTMLButtonElement>('button[aria-label^="Revoke instance-config"]');
    if (revoke === null || revoke === undefined) throw new Error('No instance-config revoke.');
    await act(async () => revoke.click());
    expect(mocks.revoke).toHaveBeenCalledWith({ grant: instanceGrant }, expect.objectContaining({ onSuccess: expect.any(Function) }));
    expect(view.container.querySelector('dialog')).toBeNull();
  } finally { await view.unmount(); }
});

it.each([
  { held: true, offered: true },
  { held: false, offered: false },
  { held: undefined, offered: true },
])('offers Reset credential only when the listing says it is held: $held', async ({ held, offered }) => {
  mocks.instanceGrants = {
    ...idle(),
    isSuccess: true,
    data: { items: [instanceGrant], count: 1, ...(held === undefined ? {} : { can_reset_credential: held }) },
  };
  const view = await renderInstanceMembers();
  try {
    const labels = [...view.container.querySelectorAll('button')].map((button) => button.getAttribute('aria-label'));
    expect(labels.some((label) => label?.startsWith('Reset credential for'))).toBe(offered);
  } finally {
    await view.unmount();
  }
});
