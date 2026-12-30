// @vitest-environment happy-dom
import { act } from 'react';
import { afterEach, expect, it, vi } from 'vitest';

import { renderForm, typeInto } from '../../testkit/renderForm.tsx';
import { IDS, makeWorld } from './fixture.ts';
import { envNameRefusal, newRule, type Rule } from './model.ts';
import { RuleWhere } from './parts.tsx';
import { RuleEditorDialog } from './RuleEditorDialog.tsx';

vi.mock('../../ui/useModalDialog.ts', () => ({ useModalDialog: () => ({ current: null }) }));

let unmount: (() => Promise<void>) | null = null;
afterEach(async () => {
  await unmount?.();
  unmount = null;
});

const button = (root: HTMLElement, text: string) => [...root.querySelectorAll('button')].find((b) => b.querySelector('.toggle-chip__label')?.textContent === text);

it('lists a named selector by its names, not by the projects that carry them (#1447)', async () => {
  // staging exists only in payments, yet selects across both projects.
  const rule: Rule = {
    ...newRule(IDS.chen),
    projects: [IDS.payments, IDS.web],
    envs: {
      mode: 'only',
      names: ['prod', 'staging'],
      items: [
        { project: IDS.payments, environment: IDS.payStaging },
        { project: IDS.payments, environment: IDS.payProd },
        { project: IDS.web, environment: IDS.webProd },
      ],
    },
  };
  const view = await renderForm(<RuleWhere world={makeWorld()} rule={rule} />);
  unmount = view.unmount;
  const envs = [...view.container.querySelectorAll('.access-where__value')][1];
  expect(envs?.getAttribute('title')).toBe('prod (protected), staging');
  expect(view.container.textContent).not.toContain('payments/');
});

it('marks a name protected where any covered project protects it, not only the listed items (#1447)', async () => {
  // A project-scoped listing returns payments/prod alone, yet the name also reaches web/prod.
  const world = makeWorld();
  const flipped = {
    ...world,
    projects: world.projects.map((p) => ({ ...p, envs: p.envs.map((e) => (e.name === 'prod' ? { ...e, protected: p.id === IDS.web } : e)) })),
  };
  const rule: Rule = {
    ...newRule(IDS.chen),
    projects: [IDS.payments, IDS.web],
    envs: { mode: 'only', names: ['prod'], items: [{ project: IDS.payments, environment: IDS.payProd }] },
  };
  const view = await renderForm(<RuleWhere world={flipped} rule={rule} />);
  unmount = view.unmount;
  const envs = [...view.container.querySelectorAll('.access-where__value')][1];
  expect(envs?.getAttribute('title')).toBe('prod (protected)');
});

it('removes one unmatched name and keeps the others (#1447)', async () => {
  const onSave = vi.fn();
  const rule: Rule = { ...newRule(IDS.chen), projects: [IDS.payments], envs: { mode: 'all', names: ['qa', 'retired'], items: [] } };
  const view = await renderForm(
    <RuleEditorDialog world={makeWorld()} rule={rule} projects={[IDS.payments, IDS.web]} allProjects={false} showReach={false} onSave={onSave} onCancel={vi.fn()} />,
  );
  unmount = view.unmount;
  const root = view.container;
  await act(async () => button(root, 'retired')?.click());
  expect(button(root, 'retired')).toBeUndefined();
  expect(button(root, 'qa')).toBeDefined();
  await act(async () => [...root.querySelectorAll('button')].find((b) => b.textContent === 'Save')?.click());
  expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ envs: expect.objectContaining({ mode: 'all', names: ['qa'] }) }));
});

const saveButton = (root: HTMLElement) => [...root.querySelectorAll('button')].find((b) => b.textContent === 'Save');

it('offers only Remove for a rule the upgrade disabled: its Where was stripped, so a save would widen it (#1447)', async () => {
  const onSave = vi.fn();
  const onRemove = vi.fn();
  const fault = 'Disabled by the upgrade to environment names: it names an environment that no longer exists. It reaches no environment; revoke it and create it again.';
  const rule: Rule = {
    ...newRule(IDS.chen),
    perms: ['read'],
    projects: [IDS.payments],
    envs: { mode: 'all', names: [], items: [] },
    source: { kind: 'rule', parts: [{ perm: 'read', id: 'rul_faulted' }], otherProjects: false },
    fault,
  };
  const view = await renderForm(
    <RuleEditorDialog world={makeWorld()} rule={rule} projects={[IDS.payments]} showReach={false} onSave={onSave} onRemove={onRemove} onCancel={vi.fn()} />,
  );
  unmount = view.unmount;
  const root = view.container;
  expect(root.textContent).toContain(fault);
  expect(saveButton(root)?.disabled).toBe(true);
  // Where and Permissions are read-only: no pick, preset or permission can change the draft.
  const sections = [...root.querySelectorAll('fieldset.access-editor__section')];
  expect(sections).toHaveLength(2);
  expect(sections.every((s) => s instanceof HTMLFieldSetElement && s.disabled)).toBe(true);
  await act(async () => saveButton(root)?.click());
  expect(onSave).not.toHaveBeenCalled();
  const remove = [...root.querySelectorAll('button')].find((b) => b.textContent === 'Remove rule');
  expect(remove?.disabled).toBe(false);
  await act(async () => remove?.click());
  expect(onRemove).toHaveBeenCalledWith(rule);
});

it('offers no placeholder environment as a choice when names are unknown, and keeps the rule names removable (#1447)', async () => {
  // Without See, the Members page lists the rule's environments by id as placeholder names.
  const world = makeWorld();
  const placeholders = {
    ...world,
    projects: [{ id: IDS.payments, name: IDS.payments, keys: null, envs: [{ id: IDS.payProd, name: IDS.payProd, protected: null }] }],
  };
  const onSave = vi.fn();
  const rule: Rule = {
    ...newRule(IDS.chen),
    perms: ['read'],
    projects: [IDS.payments],
    envs: { mode: 'only', names: ['prod', 'staging'], items: [{ project: IDS.payments, environment: IDS.payProd }] },
  };
  const view = await renderForm(
    <RuleEditorDialog world={placeholders} rule={rule} projects={[IDS.payments]} showReach={false} topologyOnly onSave={onSave} onCancel={vi.fn()} />,
  );
  unmount = view.unmount;
  const root = view.container;
  expect(button(root, IDS.payProd)).toBeUndefined();
  expect(button(root, 'prod')).toBeDefined();
  await act(async () => button(root, 'staging')?.click());
  expect(button(root, 'staging')).toBeUndefined();
  await act(async () => saveButton(root)?.click());
  expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ envs: expect.objectContaining({ mode: 'only', names: ['prod'] }) }));
});

it('lets a manager without See type the names of an Only… rule (#1712)', async () => {
  const world = makeWorld();
  const placeholders = {
    ...world,
    projects: [{ id: IDS.payments, name: IDS.payments, keys: null, envs: [{ id: IDS.payProd, name: IDS.payProd, protected: null }] }],
  };
  const onSave = vi.fn();
  const rule: Rule = { ...newRule(IDS.chen), perms: ['read'], projects: [IDS.payments], envs: { mode: 'all', names: ['prod'], items: [] } };
  const view = await renderForm(
    <RuleEditorDialog world={placeholders} rule={rule} projects={[IDS.payments]} showReach={false} topologyOnly onSave={onSave} onCancel={vi.fn()} />,
  );
  unmount = view.unmount;
  const root = view.container;
  const only = [...root.querySelectorAll('input')].find((r) => r.labels?.[0]?.textContent === 'Only…');
  await act(async () => only?.click());
  // Only… starts empty: the except names never turn into picked ones.
  expect(saveButton(root)?.disabled).toBe(true);
  const addName = () => [...root.querySelectorAll('button')].find((b) => b.textContent === 'Add name');
  const input = [...root.querySelectorAll('input')].find((i) => i.labels?.[0]?.textContent === 'Environment name');
  if (input === undefined) throw new Error('no name input');
  await act(async () => typeInto(input, ' staging'));
  expect(addName()?.disabled).toBe(true);
  await act(async () => typeInto(input, 'staging'));
  await act(async () => addName()?.click());
  // A typed id is a name like any other, and stays removable.
  await act(async () => typeInto(input, IDS.payProd));
  await act(async () => addName()?.click());
  await act(async () => button(root, IDS.payProd)?.click());
  // Text not yet added blocks Save, so it cannot be dropped.
  await act(async () => typeInto(input, 'qa'));
  expect(saveButton(root)?.disabled).toBe(true);
  await act(async () => addName()?.click());
  await act(async () => saveButton(root)?.click());
  expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ envs: { mode: 'only', names: ['qa', 'staging'], items: [] } }));
});

it('keeps a name typed but not added when the environments arrive (#1712)', async () => {
  const onSave = vi.fn();
  const rule: Rule = { ...newRule(IDS.chen), perms: ['read'], projects: [IDS.payments], envs: { mode: 'only', names: ['prod'], items: [] } };
  const editor = (topologyOnly: boolean) => (
    <RuleEditorDialog world={makeWorld()} rule={rule} projects={[IDS.payments]} showReach={false} topologyOnly={topologyOnly} onSave={onSave} onCancel={vi.fn()} />
  );
  const view = await renderForm(editor(true));
  unmount = view.unmount;
  const root = view.container;
  const input = () => [...root.querySelectorAll('input')].find((i) => i.labels?.[0]?.textContent === 'Environment name');
  const field = input();
  if (field === undefined) throw new Error('no name input');
  await act(async () => typeInto(field, 'qa'));
  await view.rerender(editor(false));
  expect(input()?.value).toBe('qa');
  expect(saveButton(root)?.disabled).toBe(true);
});

it('refuses the edge whitespace the server refuses, and no other (#1712)', () => {
  for (const name of [' prod', 'prod\u00a0', '\u2028prod']) expect(envNameRefusal(name)).toBeDefined();
  expect(envNameRefusal('\ufeffprod')).toBeUndefined();
});
