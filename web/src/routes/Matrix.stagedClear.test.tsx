// @vitest-environment happy-dom
import { MemoryRouter, Route, Routes } from 'react-router';
import { describe, expect, it, vi } from 'vitest';

import { renderForm } from '../testkit/renderForm.tsx';
import { Matrix } from './Matrix.tsx';
import { matrixProjectFixture } from '../testkit/matrixProject.ts';

vi.mock('../api/definitions.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/definitions.ts')>();
  return { ...actual, useDefinitionsSettings: () => ({ data: { definitions_source: 'db', can_declare_keys: true, can_edit_definitions: true } }) };
});

const holder = vi.hoisted(() => ({ project: undefined as unknown }));

vi.mock('@tanstack/react-virtual', () => ({
  useVirtualizer: ({ count }: { readonly count: number }) => ({
    getVirtualItems: () =>
      Array.from({ length: count }, (_, index) => ({ index, start: index, end: index + 1 })),
    getTotalSize: () => count,
    measureElement: vi.fn(),
    scrollToIndex: vi.fn(),
  }),
}));

vi.mock('../api/transport.tsx', async (importActual) => {
  const actual = await importActual<typeof import('../api/transport.tsx')>();
  return { ...actual, useWorkspaceContext: () => null };
});

vi.mock('../api/matrix.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/matrix.ts')>();
  return {
    ...actual,
    useMatrixProject: () => holder.project,
    useStageMatrixValue: () => ({ mutateAsync: vi.fn(), isPending: false }),
    useClearMatrixValue: () => ({ mutateAsync: vi.fn(), isPending: false }),
    usePublishMatrix: () => ({ mutate: vi.fn(), isPending: false, isError: false, error: null }),
    useCopyMatrixConfig: () => ({ mutate: vi.fn(), isPending: false }),
    useReclassifyKey: () => ({ mutateAsync: vi.fn() }),
  };
});

const environment = (id: string, name: string, order: number) => ({
  id,
  org_id: 'org_a',
  project_id: 'project_a',
  name,
  display_order: order,
  created_at: '2026-08-24T08:00:00Z',
});

const key = {
  id: 'key_a',
  org_id: 'org_a',
  project_id: 'project_a',
  name: 'LOG_LEVEL',
  folder_path: '',
  classification: 'config' as const,
  description: '',
  deprecated: false,
  deprecation_note: '',
  declaration: { rule: { type: 'string' as const, allow_empty: true } },
  // required_in: all is the case that would fabricate a false "missing value"
  // problem for a forbidden column if it were not excluded from detection.
  presence: { required_in: { mode: 'all' as const }, forbidden_in: { mode: 'none' as const } },
  group_id: '',
  created_at: '2026-08-24T08:00:00Z',
};

const readyCatalogue = {
  environments: {
    data: { items: [environment('env_a', 'development', 0), environment('env_b', 'production', 1)], count: 2 },
    isPending: false,
    isError: false,
    isSuccess: true,
    error: null,
  },
  keys: { data: { items: [key], count: 1 }, isPending: false, isError: false, isSuccess: true, error: null },
  groups: { data: { items: [], count: 0 }, isPending: false, isError: false, isSuccess: true, error: null },
};

const readyRow = {
  environmentId: 'env_a',
  environment: environment('env_a', 'development', 0),
  readiness: 'ready' as const,
  values: {
    status: 'ready' as const,
    data: {
      items: [{ key_id: 'key_a', name: 'LOG_LEVEL', classification: 'config' as const, set: true, revealed: true, value: 'info' }],
      count: 1,
    },
  },
  signals: { status: 'ready' as const, data: { environment_id: 'env_a', revision: 1n, cells: [] } },
  settings: { status: 'ready' as const, data: { protected: false } },
  pendingDrafts: { status: 'ready' as const, data: { items: [], count: 0 } },
};

function renderMatrix() {
  return renderForm(
    <MemoryRouter initialEntries={['/orgs/org_a/projects/project_a/matrix']}>
      <Routes>
        <Route path="/orgs/:org/projects/:project/matrix" element={<Matrix />} />
      </Routes>
    </MemoryRouter>,
  );
}


describe('Matrix staged clear on a required key (#1801)', () => {
  it('keeps the live value, the problem mark and the draft marker', async () => {
    holder.project = matrixProjectFixture({
      ...readyCatalogue,
      environmentRows: [{
        ...readyRow,
        signals: { status: 'ready', data: { environment_id: 'env_a', revision: 1n, cells: [{ key_id: key.id, name: key.name, classification: 'config', pending_by_others: false, pending: { versionId: 'ver_clear', operation: 'unset' } }] } },
        pendingDrafts: { status: 'ready', data: { items: [{ version_id: 'ver_clear', key_id: key.id, name: key.name, classification: 'config', operation: 'unset', staged_from_revision: 1n, created_at: key.created_at, revealed: false }], count: 1 } },
      }],
    });
    const view = await renderMatrix();
    const cell = view.container.querySelector('button[aria-label^="LOG_LEVEL in development:"]');
    expect(cell).not.toBeNull();
    expect(cell?.textContent).toContain('info');
    expect(cell?.textContent).not.toContain('required · absent');
    expect(cell?.getAttribute('aria-label')).toBe('LOG_LEVEL in development: problem, info, unpublished draft clear');
    expect(cell?.querySelector('.matrix-cell__draft')).not.toBeNull();
    await view.unmount();
  });

  it('keeps a secret masked, with the problem mark and the draft marker', async () => {
    holder.project = matrixProjectFixture({
      ...readyCatalogue,
      keys: { ...readyCatalogue.keys, data: { items: [{ ...key, classification: 'secret' }], count: 1 } },
      environmentRows: [{
        ...readyRow,
        values: { status: 'ready', data: { items: [{ key_id: key.id, name: key.name, classification: 'secret', set: true, revealed: false }], count: 1 } },
        signals: { status: 'ready', data: { environment_id: 'env_a', revision: 1n, cells: [{ key_id: key.id, name: key.name, classification: 'secret', pending_by_others: false, pending: { versionId: 'ver_clear', operation: 'unset' } }] } },
        pendingDrafts: { status: 'ready', data: { items: [{ version_id: 'ver_clear', key_id: key.id, name: key.name, classification: 'secret', operation: 'unset', staged_from_revision: 1n, created_at: key.created_at, revealed: false }], count: 1 } },
      }],
    });
    const view = await renderMatrix();
    const cell = view.container.querySelector('button[aria-label^="LOG_LEVEL in development:"]');
    expect(cell?.textContent).toContain('••••••••');
    expect(cell?.textContent).not.toContain('required · absent');
    expect(cell?.getAttribute('aria-label')).toBe('LOG_LEVEL in development: problem, ••••••••, unpublished draft clear');
    expect(cell?.querySelector('.matrix-cell__draft')).not.toBeNull();
    await view.unmount();
  });
});
