// @vitest-environment happy-dom
import { act } from 'react';
import { MemoryRouter, Route, Routes, useNavigate } from 'react-router';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import { renderForm, settleTask } from '../testkit/renderForm.tsx';
import { Matrix } from './Matrix.tsx';
import { matrixProjectFixture } from '../testkit/matrixProject.ts';
import { clearNotification, ToastViewport } from '../app/notifications.tsx';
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

vi.mock('../api/matrix.ts', async (importActual) => {
  const actual = await importActual<typeof import('../api/matrix.ts')>();
  return {
    ...actual,
    useMatrixProject: () => matrixProjectFixture(withStaging({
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
let saveAnswers: (() => void)[] = [];
/** What each save's response carries, in order. */
let saveFindings: string[] = [];
/** The version of the draft each key holds in development, as the server has it. */
const drafts = new Map<string, string>();
let version = 0;
/** A save whose URL holds this is refused. */
let refused = '';
let savedMeanwhile = false;
/** `never` leaves the draft read before staging's write unanswered. */
let stagingRead: 'answered' | 'never' = 'answered';
/** A second environment in the fixture, for a save that fails part-way. */
const twoEnvironments = vi.hoisted(() => ({ on: false }));
const withStaging = vi.hoisted(() => <P extends {
  environments: { data: { items: MatrixEnvironmentRow['environment'][] } };
  environmentRows: MatrixEnvironmentRow[];
}>(project: P): P => {
  const [row] = project.environmentRows;
  if (!twoEnvironments.on || row === undefined) return project;
  const id = 'env_01989abc-def0-7123-8123-123456789abc';
  const staging = { ...row, environmentId: id, environment: { ...row.environment, id, name: 'staging' } };
  project.environmentRows.push(staging);
  project.environments.data.items.push(staging.environment);
  return project;
});
const nextVersion = () => `pcv_01989abc-def0-7123-8123-${String((version += 1)).padStart(12, '0')}`;

beforeEach(() => {
  mocks.system = false;
  mocks.systemMetadataReady = true;
  saveAnswers = [];
  saveFindings = [];
  drafts.clear();
  refused = '';
  savedMeanwhile = false;
  stagingRead = 'answered';
  twoEnvironments.on = false;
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
    if (request.method === 'GET' && url.endsWith('/pending') && url.includes('env_01989abc')) {
      if (stagingRead === 'never') return new Promise<Response>(() => undefined);
      // Saved by hand in staging while development was still being written.
      const items = savedMeanwhile ? [{
        version_id: nextVersion(), key_id: 'key_01989abc-def0-7123-8123-123456789abc', name: 'NEW_KEY', classification: 'config',
        operation: 'set', staged_from_revision: 1, created_at: '2026-10-05T08:00:00Z', revealed: false,
      }] : [];
      return json({ items, count: items.length });
    }
    if (request.method === 'GET' && url.endsWith('/environments/env_a/pending')) {
      const items = [...drafts].map(([name, held]) => ({
        version_id: held, key_id: 'key_01989abc-def0-7123-8123-123456789abc', name, classification: 'config',
        operation: 'set', staged_from_revision: 1, created_at: '2026-10-05T08:00:00Z', revealed: false,
      }));
      return json({ items, count: items.length });
    }
    if (url.endsWith('/initialize')) {
      writes.push(`${url.split('/values/')[1] ?? ''} ${await request.text()}`);
      const held = nextVersion();
      drafts.set('NEW_KEY', held);
      const answer = () => json({
        version_id: held, key_id: 'key_01989abc-def0-7123-8123-123456789abc',
        name: 'NEW_KEY', classification: 'config', operation: 'set', staged_from_revision: 1,
        created_at: '2026-10-05T08:00:00Z', findings: [finding('new-key-rule')],
      });
      return new Promise<Response>((resolve) => { initialized = () => resolve(answer()); });
    }
    if (request.method === 'PUT' && url.includes('/values/')) {
      if (refused !== '' && url.includes(refused)) return json({ error: { code: 'conflict', message: 'refused' } }, 409);
      writes.push(`${url.split('/values/')[1] ?? ''} ${await request.text()}`);
      const rule = saveFindings.shift();
      const held = nextVersion();
      drafts.set('LOG_LEVEL', held);
      return new Promise<Response>((resolve) => {
        saveAnswers.push(() => resolve(json({
          version_id: held, key_id: 'key_01989abc-def0-7123-8123-123456789abc',
          name: 'LOG_LEVEL', classification: 'config', operation: 'set', staged_from_revision: 1,
          created_at: '2026-10-05T08:00:00Z', findings: rule === undefined ? [] : [finding(rule)],
        })));
      });
    }
    // A clear that is never answered: the save is still running.
    if (request.method === 'DELETE') return new Promise<Response>(() => undefined);
    return new Response('{}', { status: 404 });
  }));
});

afterEach(() => {
  clearNotification();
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

const answerSave = async () => {
  await act(async () => saveAnswers.shift()?.());
  await settleTask();
};

const changed = 'This value has changed since. Open the key to check it.';

async function declareWithOpeningValue(press: (name: string) => Promise<void>, type: (selector: string, value: string) => Promise<void>) {
  await press('New key');
  await type('#matrix-create-name', 'NEW_KEY');
  await type('#matrix-create-value', 'new-key-value');
  await press('Declare');
}

it('keeps an open warning with its own key, and keeps the queued one for after', async () => {
  saveFindings = ['log-level-rule'];
  const { view, press, type, rules } = await renderMatrix();
  await declareWithOpeningValue(press, type);
  // The opening value is still being written when another cell is saved.
  await press('LOG_LEVEL in development: info');
  await type('textarea', 'log-level-value');
  await press('Save 1 draft');
  await answerSave();
  expect(rules()).toEqual(['log-level-rule']);
  await act(async () => initialized?.());
  await settleTask();
  expect(rules()).toEqual(['log-level-rule']);
  writes.length = 0;
  await press('Keep as config');
  await answerSave();
  expect(writes).toEqual([expect.stringMatching(/^LOG_LEVEL .*log-level-value/)]);
  // The second warning follows, for its own key.
  expect(rules()).toEqual(['new-key-rule']);
  expect(document.querySelector('dialog')?.textContent).toContain('NEW_KEY');
  await view.unmount();
});

it.each([
  { since: 'another draft', change: () => drafts.set('NEW_KEY', nextVersion()) },
  { since: 'no draft', change: () => drafts.delete('NEW_KEY') },
])('writes nothing when the cell has $since at the click', async ({ change }) => {
  const { view, press, type, rules } = await renderMatrix();
  await declareWithOpeningValue(press, type);
  await act(async () => initialized?.());
  await settleTask();
  expect(rules()).toEqual(['new-key-rule']);
  change();
  writes.length = 0;
  await press('Keep as config');
  expect(writes).toEqual([]);
  expect(document.querySelector('dialog')?.textContent).toContain(changed);
  await view.unmount();
});

it('does not write the opening value over a draft saved meanwhile', async () => {
  twoEnvironments.on = true;
  const { view, press, type } = await renderMatrix();
  await declareWithOpeningValue(press, type);
  savedMeanwhile = true;
  await act(async () => initialized?.());
  await settleTask();
  expect(writes.map((write) => write.split(' ')[0])).toEqual(['NEW_KEY/initialize']);
  expect(view.container.textContent).toContain('staging already held a newer draft');
  await view.unmount();
});

it('says a save was left between two opening values', async () => {
  twoEnvironments.on = true;
  stagingRead = 'never';
  const { view, press, type } = await renderMatrix();
  await declareWithOpeningValue(press, type);
  await act(async () => initialized?.());
  await settleTask();
  // Development is written; only the read before staging's write is out.
  await press('Other project');
  expect(document.querySelector('.toast')?.textContent).toContain('You left while values were being saved.');
  await view.unmount();
});

it('warns for the value that saved when a later environment fails', async () => {
  twoEnvironments.on = true;
  saveFindings = ['log-level-rule'];
  const { view, press, type, rules } = await renderMatrix();
  await press('LOG_LEVEL in development: info');
  await press('Edit all environments');
  for (const [index, field] of [...view.container.querySelectorAll('textarea')].entries()) {
    field.id = `row-${String(index)}`;
    await type(`#row-${String(index)}`, 'log-level-value');
  }
  refused = 'environments/env_01989abc-def0-7123-8123-123456789abc/';
  await press('Save 2 drafts');
  await answerSave();
  expect(rules()).toEqual(['log-level-rule']);
  await view.unmount();
});

it('says a save was left when it was still clearing a cell', async () => {
  const { view, press } = await renderMatrix();
  await press('LOG_LEVEL in development: info');
  await press('Clear development to absent');
  await press('Save 1 draft');
  await press('Other project');
  expect(document.querySelector('.toast')?.textContent).toContain('You left while values were being saved.');
  await view.unmount();
});

it('raises no warning in the project switched to, and says the save was left', async () => {
  saveFindings = ['log-level-rule'];
  const { view, press, type, rules } = await renderMatrix();
  await press('LOG_LEVEL in development: info');
  await type('textarea', 'log-level-value');
  await press('Save 1 draft');
  await press('Other project');
  await answerSave();
  expect(rules()).toEqual([]);
  const toast = document.querySelector('.toast');
  expect(toast?.textContent).toContain('You left while values were being saved.');
  expect(toast?.textContent).not.toContain('log-level-value');
  expect(toast?.querySelector('a')?.getAttribute('href')).toBe('/orgs/org_a/projects/project_a/matrix');
  await view.unmount();
});
