// @vitest-environment happy-dom
import { act } from 'react';
import { MemoryRouter, Route, Routes, useNavigate } from 'react-router';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import { renderForm, settleTask } from '../testkit/renderForm.tsx';
import { Matrix } from './Matrix.tsx';
import { matrixProjectFixture } from '../testkit/matrixProject.ts';
import { ToastViewport } from '../app/notifications.tsx';
import type { ScanFinding } from '../api/matrix.ts';

const mocks = vi.hoisted(() => ({
  stage: vi.fn<(input: { value: string }) => Promise<{ readonly findings: readonly ScanFinding[] }>>(),
  reclassify: vi.fn<(input: { key: string; classification: string }) => Promise<void>>(),
  system: false,
  systemMetadataReady: true,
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
  return { ...actual, useWorkspaceContext: () => null };
});

vi.mock('../api/definitions.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/definitions.ts')>();
  return { ...actual, useDefinitionsSettings: () => ({ data: { definitions_source: 'db', can_declare_keys: true, can_edit_definitions: true } }) };
});

vi.mock('../api/selfConfig.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/selfConfig.ts')>();
  return { ...actual, useSelfConfig: () => ({ data: mocks.system && mocks.systemMetadataReady ? { binding: { org_id: 'org_a', project_id: 'project_a' }, state: 'active' } : undefined }) };
});

vi.mock('../api/matrix.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/matrix.ts')>();
  return {
    ...actual,
    useMatrixProject: () => matrixProjectFixture({
      environments: {
        data: {
          items: [{
            id: 'env_a',
            org_id: 'org_a',
            project_id: 'project_a',
            name: 'development',
            display_order: 0,
            created_at: '2026-08-24T08:00:00Z',
          }],
          count: 1,
        },
        isPending: false,
        isError: false,
      },
      keys: {
        data: {
          items: [{
            id: 'key_a',
            org_id: 'org_a',
            project_id: 'project_a',
            name: mocks.system ? 'HIKYO_MAIL_PASSWORD' : 'LOG_LEVEL',
            folder_path: '',
            classification: mocks.system ? 'secret' : 'config',
            description: '',
            deprecated: false,
            deprecation_note: '',
            declaration: { rule: { type: 'string', allow_empty: true } },
            presence: {
              required_in: { mode: 'none' },
              forbidden_in: { mode: 'none' },
            },
            group_id: '',
            created_at: '2026-08-24T08:00:00Z',
          }],
          count: 1,
        },
        isPending: false,
        isError: false,
      },
      groups: { data: { items: [], count: 0 }, isPending: false, isError: false },
      environmentRows: [{
        environmentId: 'env_a',
        environment: {
          id: 'env_a',
          org_id: 'org_a',
          project_id: 'project_a',
          name: 'development',
          display_order: 0,
          created_at: '2026-08-24T08:00:00Z',
        },
        readiness: 'ready',
        values: {
          status: 'ready',
          data: {
            items: [{
              key_id: 'key_a',
              name: mocks.system ? 'HIKYO_MAIL_PASSWORD' : 'LOG_LEVEL',
              classification: mocks.system ? 'secret' : 'config',
              set: true,
              revealed: true,
              value: 'info',
            }],
            count: 1,
          },
        },
        signals: { status: 'ready', data: { environment_id: 'env_a', revision: 1n, cells: [] } },
        settings: { status: 'ready', data: { protected: false } },
        pendingDrafts: { status: 'ready', data: { items: [], count: 0 } },
      }],
    }),
    useStageMatrixValue: () => ({ mutateAsync: mocks.stage, isPending: false }),
    useClearMatrixValue: () => ({ mutateAsync: vi.fn(), isPending: false }),
    usePublishMatrix: () => ({
      mutate: vi.fn(),
      isPending: false,
      isError: false,
      error: null,
    }),
    useCopyMatrixConfig: () => ({ mutate: vi.fn(), isPending: false }),
    useReclassifyKey: () => ({ mutateAsync: mocks.reclassify }),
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

// A warning is the value's, key's and project's it was raised for (secret-scanning
// ADR, Surface 1): timing must never pair it with another.
const finding = (rule: string) => ({ rule_id: rule, surface: 'value_write' as const, locator: 'x', acknowledgement: `ack-${rule}` });
let initialized: (() => void) | undefined;
const writes: string[] = [];

beforeEach(() => {
  mocks.system = false;
  mocks.systemMetadataReady = true;
  mocks.stage.mockReset();
  initialized = undefined;
  writes.length = 0;
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const request = input instanceof Request ? input : new Request(new URL(String(input), 'http://localhost'));
    const url = request.url;
    const json = (body: unknown, status = 200) =>
      new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
    if (url.endsWith('/projects/project_a/keys')) {
      return json({
        id: 'key_01989abc-def0-7123-8123-123456789abc', org_id: 'org_01989abc-def0-7123-8123-123456789abc',
        project_id: 'prj_01989abc-def0-7123-8123-123456789abc', name: 'NEW_KEY', folder_path: '', classification: 'config',
        description: '', deprecated: false, deprecation_note: '', declaration: { rule: { type: 'string' } },
        presence: { required_in: { mode: 'none' }, forbidden_in: { mode: 'none' } }, group_id: '', created_at: '2026-08-24T08:00:00Z',
      }, 201);
    }
    if (url.endsWith('/initialize')) {
      writes.push(`${url.split('/values/')[1] ?? ''} ${await request.text()}`);
      const answer = () => json({
        version_id: 'pcv_01989abc-def0-7123-8123-123456789abc', key_id: 'key_01989abc-def0-7123-8123-123456789abc',
        name: 'NEW_KEY', classification: 'config', operation: 'set', staged_from_revision: 1,
        created_at: '2026-10-05T08:00:00Z', findings: [finding('new-key-rule')],
      });
      return new Promise<Response>((resolve) => { initialized = () => resolve(answer()); });
    }
    return new Response('{}', { status: 404 });
  }));
});

afterEach(() => {
  vi.unstubAllGlobals();
  document.body.replaceChildren();
});

async function renderMatrix() {
  function Away() {
    const navigate = useNavigate();
    return <button type="button" onClick={() => { void navigate('/orgs/org_a/projects/project_b/matrix'); }}>Other project</button>;
  }
  const view = await renderForm(
    <MemoryRouter initialEntries={['/orgs/org_a/projects/project_a/matrix']}>
      <Away />
      <ToastViewport />
      <Routes>
        <Route path="/orgs/:org/projects/:project/matrix" element={<Matrix />} />
      </Routes>
    </MemoryRouter>,
  );
  const press = async (name: string) => {
    const button = [...document.querySelectorAll('button')].find(
      (candidate) => candidate.getAttribute('aria-label') === name || candidate.textContent?.trim() === name,
    );
    if (button === undefined) throw new Error(`button ${name} is missing`);
    await act(async () => button.click());
    await settleTask();
  };
  const type = (selector: string, value: string) => act(async () => {
    const field = view.container.querySelector<HTMLInputElement | HTMLTextAreaElement>(selector);
    if (field === null) throw new Error(`${selector} is missing`);
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(field), 'value')?.set?.call(field, value);
    field.dispatchEvent(new Event('input', { bubbles: true }));
  });
  const rules = () => [...document.querySelectorAll('.scan-warn__rule')].map((rule) => rule.textContent);
  return { view, press, type, rules };
}

it('keeps an open warning with its own key when a second one arrives', async () => {
  mocks.stage.mockResolvedValue({ findings: [finding('log-level-rule')] });
  const { view, press, type, rules } = await renderMatrix();
  await press('New key');
  await type('#matrix-create-name', 'NEW_KEY');
  await type('#matrix-create-value', 'new-key-value');
  await press('Declare');
  // The opening value is still being written when another cell is saved.
  await press('LOG_LEVEL in development: info');
  await type('textarea', 'log-level-value');
  await press('Save 1 draft');
  expect(rules()).toEqual(['log-level-rule']);
  await act(async () => initialized?.());
  await settleTask();
  expect(rules()).toEqual(['log-level-rule']);
  mocks.stage.mockClear();
  mocks.stage.mockResolvedValue({ findings: [] });
  await press('Keep as config');
  expect(mocks.stage).toHaveBeenCalledWith(expect.objectContaining({ key: 'LOG_LEVEL', value: 'log-level-value' }));
  expect(writes.filter((write) => write.includes('log-level-value'))).toEqual([]);
  // The second warning follows the first.
  expect(rules()).toEqual(['new-key-rule']);
  expect(document.querySelector('dialog')?.textContent).toContain('NEW_KEY');
  await view.unmount();
});

it('raises no warning in the project switched to while the save ran', async () => {
  let saved: (() => void) | undefined;
  mocks.stage.mockReturnValue(new Promise((resolve) => { saved = () => resolve({ findings: [finding('log-level-rule')] }); }));
  const { view, press, type, rules } = await renderMatrix();
  await press('LOG_LEVEL in development: info');
  await type('textarea', 'log-level-value');
  await press('Save 1 draft');
  await press('Other project');
  await act(async () => saved?.());
  await settleTask();
  expect(rules()).toEqual([]);
  // The writer still hears of it, with a way back and nothing that writes.
  const toast = document.querySelector('.toast');
  expect(toast?.textContent).toContain('LOG_LEVEL in project_a: the value you saved looks like a secret.');
  expect(toast?.textContent).not.toContain('log-level-value');
  expect(toast?.querySelector('a')?.getAttribute('href')).toBe('/orgs/org_a/projects/project_a/matrix');
  await view.unmount();
});
