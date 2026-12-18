// @vitest-environment happy-dom
/** The "Who can...?" tab: where it asks the server, and what it says of Reveal without See. */
import { client } from '@hikyo/runtime';
import { act } from 'react';
import { MemoryRouter, Route, Routes } from 'react-router';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

import { renderForm, settleTask } from '../testkit/renderForm.tsx';
import { Members } from './Members.tsx';

const org = 'org_11111111-1111-4111-8111-111111111111';
const project = 'prj_22222222-2222-4222-8222-222222222222';
const member = 'prn_33333333-3333-4333-8333-333333333333';
const development = 'env_77777777-7777-4777-8777-777777777777';
const production = 'env_88888888-8888-4888-8888-888888888888';
const mocks = vi.hoisted(() => ({ systemOrg: false }));

vi.mock('../app/AuthProvider.tsx', () => ({
  useInstanceOperator: () => false,
  useAuth: () => ({ identity: { principal: { id: 'prn_44444444-4444-4444-8444-444444444444' } }, refreshSession: vi.fn() }),
}));
vi.mock('../api/settings.ts', async (original) => ({
  ...(await original<typeof import('../api/settings.ts')>()),
  useOrg: () => ({ data: { id: org, name: 'Acme' } }),
  useOrgTopology: () => ({ projects: [{ id: project, name: 'Application', environments: [{ id: development, name: 'development', isProtected: false }, { id: production, name: 'production', isProtected: true }] }], isError: false, isPending: false, ready: true }),
}));
vi.mock('../api/access.ts', async (original) => ({
  ...(await original<typeof import('../api/access.ts')>()),
  useOrgGrants: () => ({ data: { items: [{ id: 'grn_member', principal_id: member, principal_name: 'Dana', capability: 'reveal', scope: { org_id: org, project_id: project }, origins: [], created_at: '2026-10-01T12:00:00Z' }], count: 1 }, isSuccess: true, isError: false }),
  useInstanceGrants: () => ({ isSuccess: false }),
  useRevokeGrant: () => ({ isPending: false, mutate: vi.fn() }),
}));
vi.mock('../ui/useModalDialog.ts', () => ({ useModalDialog: () => ({ current: null }) }));
vi.mock('./SystemScope.tsx', () => ({ useInSystemScope: () => (mocks.systemOrg ? 'system' : 'ordinary') }));

let asked: string[] = [];
/** A test's own `rule.resolve` groups per environment; null is the default answer. */
let groups: ((environment: string) => object) | null = null;
/** An environment whose read the server refuses. */
let failing = '';
const json = (data: object, status = 200) => new Response(JSON.stringify(data), { status, headers: { 'Content-Type': 'application/json' } });
// Reveal over the whole project, See in development only.
const dana = { principal_id: member, principal_name: 'Dana', kind: 'human', grants: [{ org_id: org, project_id: project }], rules: [], excepts: [] };

beforeEach(() => {
  asked = [];
  groups = null;
  failing = '';
  mocks.systemOrg = false;
  client.setConfig({ baseUrl: 'https://hikyo.test' });
  vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input, init) => {
    const path = new URL(new Request(input, init).url).pathname;
    if (path.endsWith('/access')) {
      asked.push(path);
      const environment = path.split('/').at(-2) ?? '';
      if (environment === failing) return json({ error: 'forbidden' }, 403);
      const sees = environment === development;
      return json({ permission: 'reveal', environment, can: sees ? [dana] : [], excepted: [], needs_see: sees ? [] : [dana], none: [], ...groups?.(environment) });
    }
    if (path.endsWith('/rules')) return mocks.systemOrg ? json({ error: 'not_found' }, 404) : json({ items: [], count: 0 });
    if (path.endsWith('/keys')) return json({ items: [], count: 0, schema_revision: 0 });
    return json({ error: 'not_found' }, 404);
  }));
});
afterEach(() => {
  client.setConfig({ baseUrl: '' });
  vi.unstubAllGlobals();
});

/** The tab, asked about reveal on the whole project. */
async function inspectProject() {
  const view = await renderForm(<MemoryRouter initialEntries={[`/orgs/${org}/members?tab=inspect`]}>
    <Routes><Route path="/orgs/:org/members" element={<Members scope={{ kind: 'org' }} />} /></Routes>
  </MemoryRouter>);
  await settleTask();
  // The scope select is the control its "On scope" / "On" label names.
  const label = [...view.container.querySelectorAll('label')].find((l) => /^On( scope)?$/.test(l.textContent?.trim() ?? ''));
  const scope = label === undefined ? null : view.container.querySelector<HTMLSelectElement>(`select#${CSS.escape(label.htmlFor)}`);
  if (scope === null) throw new Error('no scope select');
  await act(async () => {
    scope.value = `project:${project}`;
    scope.dispatchEvent(new Event('change', { bubbles: true }));
  });
  await settleTask();
  await settleTask();
  const panel = view.container.querySelector('#members-inspect');
  return { view, panel };
}

it('answers from grant lines alone in the system organisation, without asking or failing', async () => {
  mocks.systemOrg = true;
  const { view, panel } = await inspectProject();
  try {
    expect(asked).toEqual([]);
    expect(panel?.querySelector('[role="alert"]')).toBeNull();
    const answers = panel?.querySelectorAll('[role="status"]') ?? [];
    expect(answers).toHaveLength(1);
    expect(answers[0]?.textContent).toContain('1 grant line give reveal');
    // The guidance renders outside the status region, so the absence is a panel-level claim.
    expect(panel?.textContent).not.toContain('the server answers');
  } finally { await view.unmount(); }
});

/** Each environment's answer, read by its group role. */
const lines = (panel: Element | null) => [...(panel?.querySelectorAll('[role="group"]') ?? [])].map((line) => line.textContent);

const group = (panel: Element | null, environment: string) => panel?.querySelector(`[role="group"][aria-label="${environment}"]`)?.textContent ?? '';

it('keeps one environment\'s answer when another read fails', async () => {
  failing = production;
  const { view, panel } = await inspectProject();
  try {
    expect(group(panel, 'development')).toContain('development → Dana (via ');
    const refused = panel?.querySelector('[role="group"][aria-label="production"]');
    expect(refused?.textContent).toContain('production: ');
    expect(panel?.querySelector('[role="alert"]')).toBeNull();
    expect(panel?.querySelectorAll('[role="status"]')).toHaveLength(1);
    expect(refused?.textContent).not.toContain('→');
  } finally { await view.unmount(); }
});

it('names the environment where Reveal comes without See', async () => {
  const { view, panel } = await inspectProject();
  try {
    // The default scope asked once; the project asks once per environment.
    expect(asked.slice(-2).map((path) => path.split('/').at(-2)).sort()).toEqual([development, production].sort());
    expect(lines(panel)[0]).toContain('development → Dana (via ');
    expect(group(panel, 'production')).toContain('Has reveal without See in production, so cannot show a value there: Dana.');
    expect(group(panel, 'development')).not.toContain('without See');
    expect(panel?.querySelectorAll('[role="status"]')).toHaveLength(1);
  } finally { await view.unmount(); }
});

it('claims nothing project-wide when a rule moved between the two environment reads (#1912)', async () => {
  // Development was read before the move and production after it: each says yes.
  groups = () => ({ can: [dana], needs_see: [] });
  const { view, panel } = await inspectProject();
  try {
    expect(lines(panel)).toEqual([
      expect.stringMatching(/on development → Dana/),
      expect.stringMatching(/on production \(protected\) → Dana/),
    ]);
    expect(panel?.textContent).not.toContain('(every environment) →');
    expect(panel?.textContent).toContain('asked separately');
  } finally { await view.unmount(); }
});

it('lists a rule limited to an empty folder as restricted, not as partial access (#1912)', async () => {
  const limited = { ...dana, grants: [], excepts: [{ rule: 'rul_55555555-5555-4555-8555-555555555555', environments: [], keys: [], key_limited: true }] };
  groups = () => ({ can: [], excepted: [limited], needs_see: [] });
  const { view, panel } = await inspectProject();
  try {
    expect(group(panel, 'production')).toContain('Limited by a folder or key restriction in production: Dana. Use Who can reach one key?');
    expect(group(panel, 'production')).not.toContain('Only part of it');
  } finally { await view.unmount(); }
});
