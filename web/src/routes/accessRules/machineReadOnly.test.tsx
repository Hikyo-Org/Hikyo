// @vitest-environment happy-dom
import { client } from '@hikyo/runtime';
import { zAccessResolution } from '@hikyo/zod';
import { afterEach, expect, it, vi } from 'vitest';

import { renderForm, settleTask } from '../../testkit/renderForm.tsx';
import { accessAnswer, IDS, makeWorld } from './fixture.ts';
import { MACHINE_RULE_HINT, type Person, type World } from './model.ts';
import { RulesPanel } from './RulesPanel.tsx';
import { WhoCan } from './WhoCan.tsx';

let unmount: (() => Promise<void>) | null = null;
afterEach(async () => {
  await unmount?.();
  unmount = null;
  vi.unstubAllGlobals();
});

const MACHINE_RULE = 'rul_123e4567-e89b-12d3-a456-426614174999';

/** The fixture's machines hold grants only: give deploy-prod a copy of Alice's first rule. */
function worldWithMachineRule(): { world: World; machine: Person } {
  const world = makeWorld();
  const rule = world.rules.find((r) => r.member === IDS.alice && r.source.kind === 'rule');
  const machine = world.people.find((p) => p.id === IDS.deploy);
  if (rule === undefined || machine === undefined) throw new Error('fixture lacks a rule or machine');
  if (rule.source.kind !== 'rule') throw new Error('not a rule');
  const source = { ...rule.source, parts: [{ perm: 'read' as const, id: MACHINE_RULE }] };
  return { world: { ...world, rules: [...world.rules, { ...rule, id: 'machine-rule', member: IDS.deploy, source }] }, machine };
}

it('shows the machine hint in place of an Edit button in the rules panel', async () => {
  const { world, machine } = worldWithMachineRule();
  const view = await renderForm(<RulesPanel world={world} people={[machine]} you={IDS.sam} canEdit onEdit={vi.fn()} onAdd={vi.fn()} />);
  unmount = view.unmount;
  expect(view.container.textContent).toContain(MACHINE_RULE_HINT);
  expect([...view.container.querySelectorAll('button')]).toHaveLength(0);
});

it('shows the machine hint and no Edit rule action in who can', async () => {
  const { world } = worldWithMachineRule();
  client.setConfig({ baseUrl: 'https://hikyo.test' });
  // The server names the machine's rule as what lets deploy-prod see staging.
  vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input, init) => {
    const answer = zAccessResolution.parse(await accessAnswer(new Request(input, init)).json());
    const can = answer.can.map((holder) => (holder.principal_id === IDS.deploy ? { ...holder, grants: [], rules: [MACHINE_RULE] } : holder));
    return new Response(JSON.stringify({ ...answer, can }), { headers: { 'Content-Type': 'application/json' } });
  }));
  const view = await renderForm(<WhoCan org={IDS.org} world={world} projects={[IDS.payments]} onEditRule={vi.fn()} asked={{ perm: 'read', project: IDS.payments, env: IDS.payStaging }} />);
  unmount = view.unmount;
  await settleTask();
  expect(view.container.textContent).toContain(MACHINE_RULE_HINT);
  const row = [...view.container.querySelectorAll('tr')].find((tr) => tr.textContent?.includes(MACHINE_RULE_HINT));
  expect(row?.querySelector('button')).toBeNull();
});
