// @vitest-environment happy-dom
import { act } from 'react';
import { MemoryRouter, Route, Routes, useNavigate } from 'react-router';
import { afterEach, expect, it, vi } from 'vitest';

import { renderForm, settleTask } from '../testkit/renderForm.tsx';
import { Matrix } from './Matrix.tsx';
import { matrixProjectFixture } from '../testkit/matrixProject.ts';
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

const STAGING = vi.hoisted(() => 'env_01989abc-def0-7123-8123-123456789abc');

/** The fixture's one environment and row, twice, so there is a destination. */
const twoEnvironments = vi.hoisted(() => <P extends {
  environments: { data: { items: MatrixEnvironmentRow['environment'][] } };
  environmentRows: MatrixEnvironmentRow[];
}>(project: P): P => {
  const [row] = project.environmentRows;
  if (row === undefined) return project;
  const staging = { ...row, environmentId: STAGING, environment: { ...row.environment, id: STAGING, name: 'staging' } };
  project.environmentRows.push(staging);
  project.environments.data.items.push(staging.environment);
  return project;
});

/** Every environment's values read fails. */
const unreadable = vi.hoisted(() => ({ on: false }));
const withUnreadable = vi.hoisted(() => <P extends { environmentRows: MatrixEnvironmentRow[] }>(project: P): P => {
  if (unreadable.on) {
    project.environmentRows = project.environmentRows.map((row) => ({ ...row, readiness: 'error' as const }));
  }
  return project;
});

vi.mock('../api/matrix.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/matrix.ts')>();
  return {
    ...actual,
    useMatrixProject: () => matrixProjectFixture(withUnreadable(twoEnvironments({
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
    }))),
    useStageMatrixValue: () => ({ mutateAsync: mocks.stage, isPending: false }),
    useClearMatrixValue: () => ({ mutateAsync: vi.fn(), isPending: false }),
    usePublishMatrix: () => ({
      mutate: vi.fn(),
      isPending: false,
      isError: false,
      error: null,
    }),
    useReclassifyKey: () => ({ mutateAsync: mocks.reclassify }),
  };
});

vi.mock('./useProtectedPublishCeremony.ts', () => ({
  useProtectedPublishCeremony: () => ({
    request: null,
    error: null,
    // No destination is protected, so the guard runs the copy at once.
    run: async (_targets: unknown, action: () => void) => action(),
    onAuthorised: vi.fn(),
    onCancel: vi.fn(),
  }),
}));

afterEach(() => {
  unreadable.on = false;
  vi.unstubAllGlobals();
  document.body.replaceChildren();
});

// Only the reader removes a copy report (#2338): closing the editor, opening
// another, copying again and leaving the route all keep it.
async function renderMatrixWithHeldCopies() {
  const answers: (() => void)[] = [];
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = input instanceof Request ? input.url : String(input);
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
    // No draft yet, so the opening value is written.
    if (url.endsWith('/pending')) return json({ items: [], count: 0 });
    if (url.endsWith('/values/NEW_KEY/initialize')) {
      return json({
        version_id: 'pcv_01989abc-def0-7123-8123-123456789abc', key_id: 'key_01989abc-def0-7123-8123-123456789abc',
        name: 'NEW_KEY', classification: 'config', operation: 'set', staged_from_revision: 1,
        created_at: '2026-10-05T08:00:00Z',
        findings: [{ rule_id: 'edit-rule', surface: 'value_write', locator: 'NEW_KEY' }],
      });
    }
    if (!url.endsWith('/values/copy')) return new Response('{}', { status: 404 });
    return new Promise<Response>((resolve) => {
      answers.push(() => resolve(new Response(JSON.stringify({
        error: {
          code: 'conflict',
          message: 'refused',
          detail: 'value for "LOG_LEVEL" is invalid (hunter2)',
          partial_copy: {
            copied: [{ key: 'LOG_LEVEL', destination_environment_id: STAGING }],
            findings: [{ rule_id: 'copy-rule', surface: 'value_write', locator: 'LOG_LEVEL' }],
          },
        },
      }), { status: 409, headers: { 'Content-Type': 'application/json' } })));
    });
  }));
  function Away() {
    const navigate = useNavigate();
    return <>
      <button type="button" onClick={() => { void navigate('/elsewhere'); }}>Leave</button>
      <button type="button" onClick={() => { void navigate('/orgs/org_a/projects/project_a/history'); }}>History</button>
      <button type="button" onClick={() => { void navigate('/orgs/org_a/projects/project_a/matrix'); }}>Return</button>
      <button type="button" onClick={() => { void navigate('/orgs/org_a/projects/project_b/matrix'); }}>Other project</button>
    </>;
  }
  const view = await renderForm(
    <MemoryRouter initialEntries={['/orgs/org_a/projects/project_a/matrix']}>
      <Away />
      <Routes>
        <Route path="/orgs/:org/projects/:project/matrix" element={<Matrix />} />
        <Route path="/orgs/:org/projects/:project/history" element={<Matrix historyOpen />} />
        <Route path="/elsewhere" element={<p>elsewhere</p>} />
      </Routes>
    </MemoryRouter>,
  );
  const press = async (name: string) => {
    const button = [...view.container.querySelectorAll('button')].find(
      (candidate) => candidate.getAttribute('aria-label') === name || candidate.textContent?.trim() === name,
    );
    if (button === undefined) throw new Error(`button ${name} is missing`);
    await act(async () => button.click());
    // A task, not only microtasks: the covered-page watch is a mutation observer.
    await settleTask();
  };
  const reports = () => [...view.container.querySelectorAll('.alert')].filter(
    (alert) => alert.textContent?.startsWith('The copy of LOG_LEVEL failed part-way.') === true,
  );
  const announced = () => reports().map((report) => report.getAttribute('role'));
  const startCopy = async () => {
    await press('LOG_LEVEL in development: info');
    await press('Copy published development value to…');
    const staging = view.container.querySelector<HTMLInputElement>('#matrix-editor-copy input[type="checkbox"]');
    if (staging === null) throw new Error('copy destination is missing');
    await act(async () => staging.click());
    await press('Copy to 1 environment');
    await press('Close');
  };
  return { view, answers, press, reports, announced, startCopy };
}

it('keeps every copy report until it is dismissed', async () => {
  const { view, answers, press, reports, announced, startCopy } = await renderMatrixWithHeldCopies();
  await startCopy();
  // Another editor is open when the first copy fails; a second copy follows.
  await press('LOG_LEVEL in staging: info');
  await act(async () => answers[0]?.());
  await settleTask();
  // Nothing behind a dialog is announced, so the report waits for it to close.
  expect(reports()).toHaveLength(0);
  await press('Close');
  // The copy's own scan warning is a dialog as well.
  expect(reports()).toHaveLength(0);
  await press('Close');
  expect(reports()).toHaveLength(1);
  await startCopy();
  expect(reports()).toHaveLength(1);
  // The second fails while the matrix is not mounted.
  await press('Leave');
  await act(async () => answers[1]?.());
  await settleTask();
  await press('Return');
  expect(reports()).toHaveLength(2);
  // Only the one not yet seen is announced; another visit announces neither.
  expect(announced()).toEqual([null, 'alert']);
  await press('Leave');
  await press('Return');
  expect(announced()).toEqual([null, null]);
  expect(view.container.textContent).toContain('already copied to staging');
  // The server's detail may quote a value, so no report keeps it.
  expect(view.container.textContent).not.toContain('hunter2');

  await press('Dismiss copy report for LOG_LEVEL');
  expect(reports()).toHaveLength(1);
  await view.unmount();
});

it('keeps a report with the project the copy started in', async () => {
  const { view, answers, press, reports, startCopy } = await renderMatrixWithHeldCopies();
  await startCopy();
  await press('Other project');
  await act(async () => answers[0]?.());
  await settleTask();
  expect(reports()).toHaveLength(0);
  expect(document.querySelector('dialog[open]')).toBeNull();
  await press('Return');
  expect(reports()).toHaveLength(1);
  await view.unmount();
});

it('leaves an open scan warning alone when a copy settles with its own findings', async () => {
  const { view, answers, press, startCopy } = await renderMatrixWithHeldCopies();
  await startCopy();
  await press('New key');
  const type = (selector: string, value: string) => act(async () => {
    const field = view.container.querySelector<HTMLInputElement | HTMLTextAreaElement>(selector);
    if (field === null) throw new Error(`${selector} is missing`);
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(field), 'value')?.set?.call(field, value);
    field.dispatchEvent(new Event('input', { bubbles: true }));
  });
  await type('#matrix-create-name', 'NEW_KEY');
  await type('#matrix-create-value', 'typed');
  await press('Declare');
  await act(async () => answers[0]?.());
  await settleTask();
  const rules = [...document.querySelectorAll('.scan-warn__rule')].map((rule) => rule.textContent);
  expect(rules.length).toBeGreaterThan(0);
  expect(new Set(rules)).toEqual(new Set(['edit-rule']));
  await view.unmount();
});

it('holds a report back while the warning it arrives with covers the page', async () => {
  const { view, answers, press, reports, announced, startCopy } = await renderMatrixWithHeldCopies();
  await startCopy();
  // The copy fails with a finding while no dialog is open.
  await act(async () => answers[0]?.());
  await settleTask();
  expect(reports()).toHaveLength(0);
  await press('Close');
  expect(announced()).toEqual(['alert']);
  await view.unmount();
});

it('holds a report back on the history route, behind its panel', async () => {
  const { view, answers, press, reports, announced, startCopy } = await renderMatrixWithHeldCopies();
  await startCopy();
  await press('Leave');
  await act(async () => answers[0]?.());
  await settleTask();
  await press('History');
  expect(reports()).toHaveLength(0);
  await press('Return');
  expect(announced()).toEqual(['alert']);
  await view.unmount();
});

it('shows a report on the history route when it has no panel', async () => {
  const { view, answers, press, reports, startCopy } = await renderMatrixWithHeldCopies();
  await startCopy();
  await press('Leave');
  await act(async () => answers[0]?.());
  await settleTask();
  // No environment can be read any more, so the history route draws no panel.
  unreadable.on = true;
  await press('History');
  expect(reports()).toHaveLength(1);
  await view.unmount();
});
