// @vitest-environment happy-dom
import { act } from 'react';
import { createClient } from '@hikyo/runtime-core';
import type { WorkspaceContextValue } from '../api/transport.tsx';
import { MemoryRouter, Route, Routes } from 'react-router';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { renderForm, settle, typeInto } from '../testkit/renderForm.tsx';
import { Matrix } from './Matrix.tsx';
import { matrixProjectFixture } from '../testkit/matrixProject.ts';

const mocks = vi.hoisted<{
  source: 'db' | 'git';
  workspace: WorkspaceContextValue | null;
  emptyEnvironments: boolean;
  canDeclare: boolean;
  canEdit: boolean;
  groupId: string;
  folder: string;
  foldersSuccess: boolean;
  create: ReturnType<typeof vi.fn>;
  initialize: ReturnType<typeof vi.fn>;
  stage: ReturnType<typeof vi.fn>;
  publish: ReturnType<typeof vi.fn>;
  move: ReturnType<typeof vi.fn>;
}>(() => ({
  source: 'db',
  workspace: null,
  emptyEnvironments: false,
  canDeclare: true,
  canEdit: true,
  groupId: '',
  folder: 'app',
  foldersSuccess: true,
  create: vi.fn(),
  initialize: vi.fn(),
  stage: vi.fn(),
  publish: vi.fn(),
  move: vi.fn(),
}));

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
  return { ...actual, useWorkspaceContext: () => mocks.workspace };
});

vi.mock('../api/definitions.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/definitions.ts')>();
  return {
    ...actual,
    useDefinitionsSettings: () => ({
      data: { definitions_source: mocks.source, can_declare_keys: mocks.canDeclare, can_edit_definitions: mocks.canEdit },
    }),
  };
});

vi.mock('../api/catalogue.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/catalogue.ts')>();
  return {
    ...actual,
    useFolders: () => ({
      isSuccess: mocks.foldersSuccess,
      // React Query can retain this data after a denied or failed refetch.
      data: { items: [{ path: 'empty-folder' }], count: 1 },
    }),
    useMoveKeysToFolders: () => ({ mutateAsync: mocks.move, isPending: false }),
  };
});

vi.mock('../api/matrix.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/matrix.ts')>();
  const environment = {
    id: 'env_a',
    org_id: 'org_a',
    project_id: 'project_a',
    name: 'development',
    display_order: 0,
    created_at: '2026-08-24T08:00:00Z',
  };
  return {
    ...actual,
    useMatrixProject: () => matrixProjectFixture({
      environments: { data: { items: mocks.emptyEnvironments ? [] : [environment], count: mocks.emptyEnvironments ? 0 : 1 }, isPending: false, isError: false },
      keys: {
        data: {
          items: [{
            id: 'key_a',
            org_id: 'org_a',
            project_id: 'project_a',
            name: 'LOG_LEVEL',
            folder_path: mocks.folder,
            classification: 'config',
            description: '',
            deprecated: false,
            deprecation_note: '',
            declaration: { rule: { type: 'string', allow_empty: true } },
            presence: { required_in: { mode: 'none' }, forbidden_in: { mode: 'none' } },
            group_id: mocks.groupId,
            created_at: '2026-08-24T08:00:00Z',
          }],
          count: 1,
        },
        isPending: false,
        isError: false,
      },
      groups: { data: { items: [{ id: 'linked_a', name: 'Database credentials' }], count: 1 }, isPending: false, isError: false },
      environmentRows: mocks.emptyEnvironments ? [] : [{
        environmentId: 'env_a',
        environment,
        readiness: 'ready',
        values: {
          status: 'ready',
          data: {
            items: [{ key_id: 'key_a', name: 'LOG_LEVEL', classification: 'config', set: true, revealed: true, value: 'info' }],
            count: 1,
          },
        },
        signals: { status: 'ready', data: { environment_id: 'env_a', revision: 1n, cells: [] } },
        settings: { status: 'ready', data: { protected: false } },
        pendingDrafts: { status: 'ready', data: { items: [], count: 0 } },
      }],
    }),
    useCreateKey: () => ({ mutateAsync: mocks.create, isPending: false }),
    useInitializeMatrixValue: () => ({ mutateAsync: mocks.initialize, isPending: false }),
    // No draft until the opening value has written one.
    useCurrentDraftVersion: () => async () => (mocks.initialize.mock.calls.length === 0 ? undefined : 'pcv_opening'),
    useStageMatrixValue: () => ({ mutateAsync: mocks.stage, isPending: false }),
    useClearMatrixValue: () => ({ mutateAsync: vi.fn(), isPending: false }),
    usePublishMatrix: () => ({ mutate: mocks.publish, isPending: false, isError: false, error: null }),
    useCopyMatrixConfig: () => ({ mutate: vi.fn(), isPending: false }),
    useReclassifyKey: () => ({ mutateAsync: vi.fn() }),
  };
});

vi.mock('./useProtectedPublishCeremony.ts', () => ({
  useProtectedPublishCeremony: () => ({
    request: null,
    error: null,
    run: vi.fn(),
    onAuthorised: vi.fn(),
    onCancel: vi.fn(),
  }),
}));

afterEach(() => {
  mocks.source = 'db';
  mocks.workspace = null;
  mocks.emptyEnvironments = false;
  mocks.canDeclare = true;
  mocks.canEdit = true;
  mocks.groupId = '';
  mocks.folder = 'app';
  mocks.foldersSuccess = true;
  mocks.create.mockReset();
  mocks.initialize.mockReset();
  mocks.stage.mockReset();
  mocks.publish.mockReset();
  mocks.move.mockReset();
});

function render() {
  return renderForm(
    <MemoryRouter initialEntries={['/orgs/org_a/projects/project_a/matrix']}>
      <Routes>
        <Route path="/orgs/:org/projects/:project/matrix" element={<Matrix />} />
      </Routes>
    </MemoryRouter>,
  );
}

function hasButton(container: HTMLElement, text: string): boolean {
  return [...container.querySelectorAll('button')].some((button) => button.textContent?.trim() === text);
}

describe('Matrix declaration availability by definitions source', () => {
  it.each([
    { state: 'successful', successful: true, expected: ['empty-folder'] },
    { state: 'failed with retained data', successful: false, expected: [] },
  ])('passes only a $state catalogue to cleanup moves', async ({ successful, expected }) => {
    mocks.folder = '';
    mocks.foldersSuccess = successful;
    mocks.move.mockResolvedValue([{ id: 'key_a', error: null }]);
    const view = await render();
    const cleanup = [...view.container.querySelectorAll('button')].find((node) => node.textContent?.trim() === 'Cleanup');
    if (cleanup === undefined) throw new Error('Cleanup action missing');
    await act(async () => cleanup.click());
    const folder = view.container.querySelector<HTMLInputElement>('input[aria-label="Folder for LOG_LEVEL"]');
    if (folder === null) throw new Error('Cleanup folder input missing');
    await act(async () => typeInto(folder, 'empty-folder'));
    const move = [...view.container.querySelectorAll('button')].find((node) => node.textContent?.trim() === 'Move 1 key(s)');
    if (move === undefined) throw new Error('Move action missing');
    await act(async () => move.click());
    expect(mocks.move).toHaveBeenCalledExactlyOnceWith({
      moves: [{ id: 'key_a', name: 'LOG_LEVEL', folder: 'empty-folder' }],
      existingFolders: expected,
    });
    await view.unmount();
  });

  it('suggests empty catalogue folders only while their query is successful', async () => {
    const view = await render();
    const click = async (label: string) => {
      const button = [...view.container.querySelectorAll('button')].find((node) => node.textContent?.trim() === label);
      if (button === undefined) throw new Error(`Missing ${label} action`);
      await act(async () => button.click());
    };
    const options = () => [...view.container.querySelectorAll('.combobox [role="option"]')].map((node) => node.textContent);
    await click('New key');
    expect(options()).toEqual(['app', 'empty-folder']);
    await click('Cancel');
    mocks.foldersSuccess = false;
    await click('New key');
    expect(options()).toEqual(['app']);
    await click('Cancel');
    mocks.foldersSuccess = true;
    await click('New key');
    expect(options()).toEqual(['app', 'empty-folder']);
    await view.unmount();
  });

  it('stages supplied first values through initialization without publishing them', async () => {
    mocks.create.mockResolvedValue({ id: 'key_new' });
    mocks.initialize.mockResolvedValueOnce({ version_id: 'pcv_opening', findings: [{ rule_id: 'test-rule', locator: 'NEW_KEY', acknowledgement: 'keep-token' }] });
    mocks.initialize.mockResolvedValue({ findings: [] });
    const view = await render();
    const open = [...view.container.querySelectorAll('button')].find((button) => button.textContent?.trim() === 'New key');
    if (open === undefined) throw new Error('New key action missing');
    await act(async () => open.click());
    const folder = view.container.querySelector<HTMLInputElement>('#matrix-create-folder');
    const name = view.container.querySelector<HTMLInputElement>('#matrix-create-name');
    const value = view.container.querySelector<HTMLTextAreaElement>('#matrix-create-value');
    const form = view.container.querySelector<HTMLFormElement>('form');
    if (folder === null || name === null || value === null || form === null) throw new Error('Declaration form missing');
    await act(async () => {
      typeInto(folder, 'app');
      typeInto(name, 'NEW_KEY');
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')?.set;
      if (setter === undefined) throw new Error('Textarea value setter missing');
      setter.call(value, 'first value');
      value.dispatchEvent(new Event('input', { bubbles: true }));
    });
    await act(async () => form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })));
    await settle();
    expect(mocks.create).toHaveBeenCalledOnce();
    expect(mocks.initialize).toHaveBeenCalledExactlyOnceWith({ environment: 'env_a', key: 'NEW_KEY', value: 'first value' });
    expect(mocks.stage).not.toHaveBeenCalled();
    expect(mocks.publish).not.toHaveBeenCalled();
    expect(view.container.textContent).toContain('draft');
    const keep = [...view.container.querySelectorAll('button')].find((button) => button.textContent === 'Keep as config');
    if (keep === undefined) throw new Error('Opening-value warning missing');
    await act(async () => keep.click());
    await settle();
    expect(mocks.initialize).toHaveBeenLastCalledWith({ environment: 'env_a', key: 'NEW_KEY', value: 'first value', acknowledgements: ['keep-token'] });
    expect(mocks.stage).not.toHaveBeenCalled();
    expect(mocks.publish).not.toHaveBeenCalled();
    await view.unmount();
  });

  it('offers the declare actions when definitions live in the database', async () => {
    mocks.source = 'db';
    const view = await render();
    expect(hasButton(view.container, 'New key')).toBe(true);
    expect(hasButton(view.container, 'Key')).toBe(true);
    expect(view.container.textContent ?? '').not.toContain('managed in Git');
    await view.unmount();
  });

  it('offers Cleanup only when a key sits at the root and definitions live in the database', async () => {
    mocks.source = 'db';
    const foldered = await render();
    expect(hasButton(foldered.container, 'Cleanup')).toBe(false);
    await foldered.unmount();

    mocks.folder = '';
    const root = await render();
    expect(hasButton(root.container, 'Cleanup')).toBe(true);
    await root.unmount();

    mocks.source = 'git';
    const locked = await render();
    expect(hasButton(locked.container, 'Cleanup')).toBe(false);
    await locked.unmount();
  });

  it('withdraws every declare action from a caller who may not declare', async () => {
    mocks.canDeclare = false;
    mocks.canEdit = false;
    mocks.folder = '';
    const view = await render();
    expect(hasButton(view.container, 'New key')).toBe(false);
    expect(hasButton(view.container, 'Key')).toBe(false);
    expect(hasButton(view.container, 'Cleanup')).toBe(false);
    // Not a Git project, so the Git explanation would be a lie.
    expect(view.container.textContent ?? '').not.toContain('managed in Git');
    await view.unmount();
  });

  it('keeps Cleanup for a caller who may edit definitions but not republish', async () => {
    mocks.canDeclare = false;
    mocks.folder = '';
    const view = await render();
    expect(hasButton(view.container, 'New key')).toBe(false);
    expect(hasButton(view.container, 'Cleanup')).toBe(true);
    await view.unmount();
  });

  it('withdraws every declare action and explains why when git-managed', async () => {
    mocks.source = 'git';
    const view = await render();
    expect(hasButton(view.container, 'New key')).toBe(false);
    expect(hasButton(view.container, 'Key')).toBe(false);
    expect(view.container.textContent ?? '').toContain('managed in Git');
    // Value actions stay live: the cell is still an open control.
    expect(hasButton(view.container, 'New key')).toBe(false);
    expect(
      [...view.container.querySelectorAll('button')].some((button) =>
        (button.getAttribute('aria-label') ?? '').startsWith('LOG_LEVEL in development'),
      ),
    ).toBe(true);
    await view.unmount();
  });
});

it('keeps linked keys in their folder and shows their relationship separately', async () => {
  mocks.groupId = 'linked_a';
  const view = await render();
  const sections = [...view.container.querySelectorAll('.matrix__group-toggle')];
  expect(sections).toHaveLength(1);
  expect(sections[0]?.textContent).toContain('app');
  expect(sections[0]?.textContent).not.toContain('Database credentials');
  expect(view.container.querySelector('.matrix__linked-keys')?.textContent).toContain(
    'Linked keys: Database credentials',
  );
  expect(view.container.querySelector('.matrix__linked-keys')?.getAttribute('title')).toContain(
    'Pending changes publish together',
  );
  await view.unmount();
});

it('takes the remote empty-matrix environment link to that instance settings', async () => {
  mocks.emptyEnvironments = true;
  mocks.workspace = { origin: 'https://remote.example', remote: 'other', client: createClient() };
  const view = await render();
  const link = [...view.container.querySelectorAll('a')].find((link) => link.textContent === 'Project settings › New environment');
  expect(link?.href).toBe('https://remote.example/orgs/org_a/projects/project_a/settings');
  await view.unmount();
});
