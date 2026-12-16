// @vitest-environment happy-dom
/**
 * The panel shows the server's answer and nothing else. The fixtures are the
 * answers `hikyo access who-can -o json` got from a real server
 * (internal/isolation/access_who_can_cli_e2e_test.go): grants and rules, people
 * and a machine, environment and folder excepts, and Reveal without See.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { client } from '@hikyo/runtime';
import { zAccessResolution } from '@hikyo/zod';
import { afterEach, expect, it, vi } from 'vitest';
import type { z } from 'zod';

import { renderForm, settleTask } from '../../testkit/renderForm.tsx';
import type { World } from './model.ts';
import { WhoCan } from './WhoCan.tsx';

type Answer = z.infer<typeof zAccessResolution>;

let unmount: (() => Promise<void>) | null = null;
afterEach(async () => {
  await unmount?.();
  unmount = null;
  vi.unstubAllGlobals();
});

const fixture = (permission: 'publish' | 'reveal') => {
  // By path, not `new URL(…, import.meta.url)`: under happy-dom Vite reads that as an asset.
  const raw = readFileSync(join(import.meta.dirname, `../../../../internal/cli/testdata/who-can-${permission}.json`), 'utf8');
  return { raw, answer: zAccessResolution.parse(JSON.parse(raw)) };
};

const nameOf = (holder: Answer['can'][number]) => holder.principal_name ?? holder.principal_id;

it.each(['publish', 'reveal'] as const)('lists exactly the server groups for %s', async (permission) => {
  const { raw, answer } = fixture(permission);
  const project = 'prj_0193f0b4-1f2a-7c31-9c1e-000000000062';
  const key = answer.key ?? '';
  const world: World = {
    // No listing names anyone: the answer alone decides who is shown, and where.
    people: [],
    projects: [{ id: project, name: 'payments', envs: [{ id: answer.environment, name: 'prod', protected: true }], keys: [{ id: key, name: 'DB_PASSWORD', folder: 'db', secret: true }] }],
    rules: [],
  };
  client.setConfig({ baseUrl: 'https://hikyo.test' });
  const asked: string[] = [];
  vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input, init) => {
    asked.push(new Request(input, init).url);
    return new Response(raw, { headers: { 'Content-Type': 'application/json' } });
  }));
  const view = await renderForm(<WhoCan org="org_0193f0b4-1f2a-7c31-9c1e-000000000061" world={world} projects={[project]} asked={{ perm: permission, project, env: answer.environment, key }} />);
  unmount = view.unmount;
  await settleTask();

  expect(asked).toHaveLength(1);
  expect(asked[0]).toContain(`/environments/${answer.environment}/access?`);
  expect(asked[0]).toContain(`permission=${permission}`);
  expect(asked[0]).toContain(`key=${key}`);
  const rows = (caption: string) =>
    [...view.container.querySelectorAll('table')]
      .filter((table) => table.querySelector('caption')?.textContent?.trim().startsWith(caption))
      .flatMap((table) => [...table.querySelectorAll('tbody th')].map((th) => th.querySelector('.access-table__member')?.firstChild?.textContent));
  expect(rows('Yes')).toEqual(answer.can.map(nameOf));
  expect(rows('No, left out by an except')).toEqual(answer.excepted.map(nameOf));
  expect(rows('No, has')).toEqual(answer.needs_see.map(nameOf));
  await view.container.querySelector<HTMLButtonElement>('button[aria-expanded="false"]')?.click();
  await settleTask();
  expect([...view.container.querySelectorAll('li strong')].map((el) => el.textContent)).toEqual(answer.none.map(nameOf));
});

it('lists every except the CLI names for a holder several rules leave out', async () => {
  const { raw, answer } = fixture('reveal');
  const holder = answer.excepted.find((h) => h.excepts.length > 1);
  if (holder === undefined) throw new Error('the fixture has no holder with two excepts');
  // The CLI's own VIA column for the same answer: `rule <id> except env:<id>; rule <id> except folder:db`.
  const table = readFileSync(join(import.meta.dirname, '../../../../internal/cli/testdata/who-can-reveal-table.txt'), 'utf8');
  const via = table.split('\n').find((line) => line.includes(holder.principal_id))?.split(/ {2,}/).at(-1) ?? '';
  const printed = via.split('; ').map((part) => part.replace(/^rule \S+ except /, ''));
  expect(printed).toHaveLength(holder.excepts.length);

  const project = 'prj_0193f0b4-1f2a-7c31-9c1e-000000000062';
  const key = answer.key ?? '';
  const world: World = {
    people: [],
    projects: [{ id: project, name: 'payments', envs: [{ id: answer.environment, name: 'prod', protected: true }], keys: [{ id: key, name: 'DB_PASSWORD', folder: 'db', secret: true }] }],
    rules: [],
  };
  client.setConfig({ baseUrl: 'https://hikyo.test' });
  vi.stubGlobal('fetch', vi.fn<typeof fetch>(async () => new Response(raw, { headers: { 'Content-Type': 'application/json' } })));
  const view = await renderForm(<WhoCan org="org_0193f0b4-1f2a-7c31-9c1e-000000000061" world={world} projects={[project]} asked={{ perm: 'reveal', project, env: answer.environment, key }} />);
  unmount = view.unmount;
  await settleTask();

  const row = [...view.container.querySelectorAll('tr')].find((tr) => tr.querySelector('th')?.textContent?.startsWith(nameOf(holder)));
  // The panel spells the CLI's env id as its name and a folder with a slash.
  const spelled = printed.map((item) => (item === `env:${answer.environment}` ? 'prod' : item.replace(/^folder:(.*)$/, '$1/')));
  expect(spelled.sort()).toEqual(['db/', 'prod']);
  for (const item of spelled) expect(row?.textContent).toContain(`has except ${item}.`);
});

it('lists a key-limited holder apart from those an except leaves out (#1912)', async () => {
  const { answer } = fixture('publish');
  const environment = answer.environment;
  const project = 'prj_0193f0b4-1f2a-7c31-9c1e-000000000062';
  const holder = {
    principal_id: 'usr_0193f0b4-1f2a-7c31-9c1e-000000000099', principal_name: 'Dana', kind: 'human', grants: [], rules: [],
    excepts: [{ rule: 'rul_0193f0b4-1f2a-7c31-9c1e-000000000099', environments: [], keys: [], key_limited: true }],
  };
  const world: World = {
    people: [],
    projects: [{ id: project, name: 'payments', envs: [{ id: environment, name: 'prod', protected: true }], keys: null }],
    rules: [],
  };
  client.setConfig({ baseUrl: 'https://hikyo.test' });
  vi.stubGlobal('fetch', vi.fn<typeof fetch>(async () => new Response(JSON.stringify({ permission: 'publish', environment, can: [], excepted: [holder], needs_see: [], none: [] }), { headers: { 'Content-Type': 'application/json' } })));
  const view = await renderForm(<WhoCan org="org_0193f0b4-1f2a-7c31-9c1e-000000000061" world={world} projects={[project]} asked={{ perm: 'publish', project, env: environment, key: '' }} />);
  unmount = view.unmount;
  await settleTask();

  const captions = [...view.container.querySelectorAll('caption')].map((caption) => caption.textContent?.trim());
  expect(captions).toContain('Limited by a folder or key restriction: 1');
  expect(view.container.textContent).toContain('This rule is limited by a folder or key restriction. Pick a key to check its reach.');
  expect(view.container.textContent).not.toContain('Left out');
  expect(view.container.textContent).not.toContain('left out by an except');
  expect(view.container.textContent).not.toContain('limited to some keys');
});

const limitedExcept = (id: string) => ({ rule: id, environments: [], keys: [], key_limited: true });

it.each([
  ['an environment except before a key limit', false, 'This rule is limited by a folder or key restriction. Another rule has except prod. Pick a key to check its reach.'],
  ['two key limits', true, 'This rule is limited by a folder or key restriction. Another rule is limited by a folder or key restriction. Pick a key to check its reach.'],
])('words a key-limited row with %s once (#1912)', async (_name, twoLimits, expected) => {
  const environment = fixture('publish').answer.environment;
  const project = 'prj_0193f0b4-1f2a-7c31-9c1e-000000000062';
  const first = twoLimits
    ? limitedExcept('rul_0193f0b4-1f2a-7c31-9c1e-000000000098')
    : { rule: 'rul_0193f0b4-1f2a-7c31-9c1e-000000000098', environments: [environment], keys: [], key_limited: false };
  const holder = {
    principal_id: 'usr_0193f0b4-1f2a-7c31-9c1e-000000000099', principal_name: 'Dana', kind: 'human', grants: [], rules: [],
    excepts: [first, limitedExcept('rul_0193f0b4-1f2a-7c31-9c1e-000000000099')],
  };
  const world: World = { people: [], projects: [{ id: project, name: 'payments', envs: [{ id: environment, name: 'prod', protected: true }], keys: null }], rules: [] };
  client.setConfig({ baseUrl: 'https://hikyo.test' });
  vi.stubGlobal('fetch', vi.fn<typeof fetch>(async () => new Response(JSON.stringify({ permission: 'publish', environment, can: [], excepted: [holder], needs_see: [], none: [] }), { headers: { 'Content-Type': 'application/json' } })));
  const view = await renderForm(<WhoCan org="org_0193f0b4-1f2a-7c31-9c1e-000000000061" world={world} projects={[project]} asked={{ perm: 'publish', project, env: environment, key: '' }} />);
  unmount = view.unmount;
  await settleTask();

  const row = [...view.container.querySelectorAll('tr')].find((tr) => tr.querySelector('th')?.textContent?.startsWith('Dana'));
  expect(row?.textContent).toContain(expected);
  expect(view.container.textContent).not.toContain('Left out');
});
