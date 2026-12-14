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
