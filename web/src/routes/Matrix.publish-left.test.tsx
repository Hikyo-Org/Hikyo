// @vitest-environment happy-dom
import { act } from 'react';
import { MemoryRouter, Route, Routes, useNavigate } from 'react-router';
import { afterEach, expect, it, vi } from 'vitest';

import { renderForm, settleTask } from '../testkit/renderForm.tsx';
import { Matrix } from './Matrix.tsx';
import { matrixProjectFixture } from '../testkit/matrixProject.ts';
import { clearNotification, ToastViewport } from '../app/notifications.tsx';
import { ApiError } from '../api/client.ts';
import type { MatrixEnvironmentRow, ScanFinding } from '../api/matrix.ts';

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

/** A cell save still running while the publish does. */
const saving = vi.hoisted(() => ({ on: false }));
const withDrafts = vi.hoisted(() => <P extends {
  environments: { data: { items: MatrixEnvironmentRow['environment'][] } };
  environmentRows: MatrixEnvironmentRow[];
}>(project: P): P => {
  const [row] = project.environmentRows;
  if (row === undefined || row.signals.data === undefined) return project;
  const data = row.signals.data;
  const edited = (environmentId: string, environment: MatrixEnvironmentRow['environment']): MatrixEnvironmentRow => ({
    ...row,
    environmentId,
    environment,
    signals: {
      status: 'ready',
      data: {
        ...data,
        environment_id: environmentId,
        cells: [{
          key_id: 'key_a', name: 'LOG_LEVEL', classification: 'config', pending_by_others: false,
          pending: { versionId: `pcv_${environmentId}`, operation: 'set' },
        }],
      },
    },
  });
  const staging = { ...row.environment, id: 'env_b', name: 'staging' };
  project.environmentRows.splice(0, 1, edited(row.environmentId, row.environment), edited('env_b', staging));
  project.environments.data.items.push(staging);
  return project;
});

/** What the policy read returns and how a publish batch is answered. */
const publishing = vi.hoisted(() => ({
  policies: [{ enabled: true, environment_id: 'env_b' }],
  // By default the first batch is never answered: the second is still to be sent.
  send: (_input: { readonly environmentIds: readonly string[] }): Promise<unknown> => new Promise(() => undefined),
}));

// The second environment takes approval, so it publishes in a batch of its own.
vi.mock('../api/approvals.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/approvals.ts')>();
  return { ...actual, useApprovalPolicies: () => ({ data: { items: publishing.policies }, isError: false }) };
});

vi.mock('./MatrixPublishSheet.tsx', () => ({
  MatrixPublishSheet: ({ onPublish }: { onPublish: (ids: readonly string[], acknowledge: () => void) => void }) => (
    <button type="button" onClick={() => onPublish(['env_a', 'env_b'], () => undefined)}>Publish both</button>
  ),
}));

vi.mock('../api/matrix.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/matrix.ts')>();
  return {
    ...actual,
    useMatrixProject: () => matrixProjectFixture(withDrafts({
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
    })),
    useStageMatrixValue: () => ({ mutateAsync: mocks.stage, isPending: saving.on }),
    useClearMatrixValue: () => ({ mutateAsync: vi.fn(), isPending: false }),
    usePublishMatrix: () => ({
      mutateAsync: (input: { readonly environmentIds: readonly string[] }) => publishing.send(input),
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

afterEach(() => {
  clearNotification();
  document.body.replaceChildren();
});

it.each([
  { running: false, says: ['You left while publishing. Part of it was not sent.'] },
  {
    running: true,
    says: ['You left while publishing. Part of it was not sent.', 'no secret warning will be shown'],
  },
])('says what was left, with a save running: $running', async ({ running, says }) => {
  saving.on = running;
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
    const button = [...document.querySelectorAll('button')].find((candidate) => candidate.textContent?.trim().endsWith(name) === true);
    if (button === undefined) throw new Error(`button ${name} is missing`);
    await act(async () => button.click());
    await settleTask();
  };
  await press('Publish drafts');
  await press('Publish both');
  await press('Other project');
  for (const fact of says) expect(document.querySelector('.toast')?.textContent).toContain(fact);
  await view.unmount();
});

it('splits a publish refused for a covered environment, until that one publishes directly', async () => {
  saving.on = false;
  const sent: (readonly string[])[] = [];
  const revision = (ids: readonly string[]) => ({ environments: ids.map((id) => ({ environment_id: id, revision: 2n })) });
  let answer = (ids: readonly string[]): Promise<unknown> =>
    Promise.reject(new ApiError(400, 'bad request', `environment ${ids[1] ?? ''} is covered by an approval policy and must be published on its own`));
  publishing.policies = [];
  publishing.send = ({ environmentIds }) => {
    sent.push(environmentIds);
    return answer(environmentIds);
  };
  const view = await renderForm(
    <MemoryRouter initialEntries={['/orgs/org_a/projects/project_a/matrix']}>
      <Routes>
        <Route path="/orgs/:org/projects/:project/matrix" element={<Matrix />} />
      </Routes>
    </MemoryRouter>,
  );
  const press = async (name: string) => {
    const button = [...document.querySelectorAll('button')].find((candidate) => candidate.textContent?.trim().endsWith(name) === true);
    if (button === undefined) throw new Error(`button ${name} is missing`);
    await act(async () => button.click());
    await settleTask();
  };
  await press('Publish drafts');
  await press('Publish both');
  // The first environment files a request, so its draft stays; the second publishes.
  answer = (ids) => Promise.resolve(ids[0] === 'env_a' ? { environment_id: 'env_a' } : revision(ids));
  await press('Publish both');
  answer = () => new Promise(() => undefined);
  await press('Publish drafts');
  await press('Publish both');
  expect(sent).toEqual([['env_a', 'env_b'], ['env_a'], ['env_b'], ['env_a', 'env_b']]);
  await view.unmount();
});
