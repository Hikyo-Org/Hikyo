// @vitest-environment happy-dom
import { act } from 'react';
import { beforeEach, expect, it, vi } from 'vitest';

import { GrantPartialFailure } from '../api/access.ts';
import { ApiError } from '../api/client.ts';
import { renderForm, settleTask } from '../testkit/renderForm.tsx';
import { GrantModal } from './Members.tsx';

const mocks = vi.hoisted(() => ({ create: vi.fn(), passkey: vi.fn(), template: vi.fn() }));
vi.mock('../api/access.ts', async (original) => ({
  ...(await original<typeof import('../api/access.ts')>()),
  useCreateGrants: () => ({ isPending: false, mutateAsync: mocks.create }),
  useApplyTemplate: () => ({ isPending: false, mutate: mocks.template }),
}));
vi.mock('../api/values.ts', async (original) => ({
  ...(await original<typeof import('../api/values.ts')>()), runPasskeyCeremony: mocks.passkey,
}));

const scope = { kind: 'environment' as const, org: 'org_a', project: 'prj_a', environment: 'env_a' };
const option = { value: 'environment', label: 'production', scope, level: 'environment' as const, group: 'project', isProtected: true };
const draft = { principal: 'mch_a', capabilities: ['read'], template: '', mode: 'capabilities' as const, scope: option.value };

beforeEach(() => {
  mocks.create.mockReset();
  mocks.passkey.mockReset();
  mocks.template.mockReset();
  mocks.create.mockRejectedValueOnce(new ApiError(409, 'reauth_required',
    'reauthenticate over the environments this operation makes reachable, then retry (env_a)',
  ));
});

it('keeps Cancel and draft controls disabled throughout reauthentication and never retries after unmount', async () => {
  let finish: () => void = () => {};
  mocks.passkey.mockImplementation(() => new Promise<void>((resolve) => { finish = resolve; }));
  const done = vi.fn();
  const { container, unmount } = await renderForm(<GrantModal orgName="Acme" options={[option]} draft={draft}
    effectiveScope={option.value} stage="grant" projects={[]} topologyReady topologyPending={false} topologyError={false}
    known={['mch_a']} principalName={(id) => id} onDraft={vi.fn()} onStage={vi.fn()} onDone={done} projectContext={false} />);
  const confirm = [...container.querySelectorAll('button')].find((button) => button.textContent?.startsWith('Grant'));
  if (confirm === undefined) throw new Error('No grant confirmation.');
  await act(async () => confirm.click());
  await settleTask();
  expect(mocks.passkey).toHaveBeenCalledOnce();
  const cancel = [...container.querySelectorAll('button')].find((button) => button.textContent === 'Cancel');
  expect(cancel?.disabled).toBe(true);
  expect([...container.querySelectorAll('select')].every((select) => select.disabled)).toBe(true);
  await unmount();
  await act(async () => finish());
  await settleTask();
  expect(mocks.create).toHaveBeenCalledOnce();
  expect(done).not.toHaveBeenCalled();
});

it('asks for a passkey for each capability of a machine grant that needs its own', async () => {
  const refusal = new ApiError(409, 'reauth_required',
    'reauthenticate over the environments this operation makes reachable, then retry (env_a)');
  mocks.passkey.mockResolvedValue(undefined);
  mocks.create
    .mockRejectedValueOnce(new GrantPartialFailure([{ capability: 'read', outcome: 'created' }], 'reveal', 2, refusal))
    .mockResolvedValueOnce([{ capability: 'reveal', outcome: 'created' }]);
  const done = vi.fn();
  const { container, unmount } = await renderForm(<GrantModal orgName="Acme" options={[option]}
    draft={{ ...draft, capabilities: ['read', 'reveal'] }}
    effectiveScope={option.value} stage="grant" projects={[]} topologyReady topologyPending={false} topologyError={false}
    known={['mch_a']} principalName={(id) => id} onDraft={vi.fn()} onStage={vi.fn()} onDone={done} projectContext={false} />);
  const confirm = [...container.querySelectorAll('button')].find((button) => button.textContent?.startsWith('Grant'));
  if (confirm === undefined) throw new Error('No grant confirmation.');
  await act(async () => confirm.click());
  await settleTask();
  expect(mocks.passkey).toHaveBeenCalledTimes(2);
  expect(mocks.create.mock.calls.map(([input]) => input.capabilities)).toEqual([['read', 'reveal'], ['read', 'reveal'], ['reveal']]);
  expect(done).toHaveBeenCalledOnce();
  await unmount();
});

it('says that a dismissed passkey prompt made no grant', async () => {
  mocks.passkey.mockRejectedValue(new DOMException('dismissed', 'NotAllowedError'));
  const { container, unmount } = await renderForm(<GrantModal orgName="Acme" options={[option]} draft={draft}
    effectiveScope={option.value} stage="grant" projects={[]} topologyReady topologyPending={false} topologyError={false}
    known={['mch_a']} principalName={(id) => id} onDraft={vi.fn()} onStage={vi.fn()} onDone={vi.fn()} projectContext={false} />);
  const confirm = [...container.querySelectorAll('button')].find((button) => button.textContent?.startsWith('Grant'));
  if (confirm === undefined) throw new Error('No grant confirmation.');
  await act(async () => confirm.click());
  await settleTask();
  expect(container.textContent).toContain('The passkey prompt was dismissed or timed out. This grant was not made.');
  expect(mocks.create).toHaveBeenCalledOnce();
  await unmount();
});

it('stops when the server names the same environment again', async () => {
  mocks.passkey.mockResolvedValue(undefined);
  mocks.create.mockRejectedValue(new ApiError(409, 'reauth_required',
    'reauthenticate over the environments this operation makes reachable, then retry (env_a)'));
  const { container, unmount } = await renderForm(<GrantModal orgName="Acme" options={[option]} draft={draft}
    effectiveScope={option.value} stage="grant" projects={[]} topologyReady topologyPending={false} topologyError={false}
    known={['mch_a']} principalName={(id) => id} onDraft={vi.fn()} onStage={vi.fn()} onDone={vi.fn()} projectContext={false} />);
  const confirm = [...container.querySelectorAll('button')].find((button) => button.textContent?.startsWith('Grant'));
  if (confirm === undefined) throw new Error('No grant confirmation.');
  await act(async () => confirm.click());
  await settleTask();
  expect(mocks.passkey).toHaveBeenCalledOnce();
  expect(mocks.create).toHaveBeenCalledTimes(2);
  expect(container.textContent).toContain('was not accepted for this grant');
  await unmount();
});

it.each([
  ['a needed passkey', 'reauthenticate over the environments this operation makes reachable, then retry (env_a)', 'Choose the capabilities one by one instead.'],
  ['any other reason', 'the server said no', 'the server said no'],
])('names the way on after a template was refused for %s', async (_name, detail, text) => {
  mocks.template.mockImplementation((_input: unknown, handlers: { onError: (error: unknown) => void }) => {
    handlers.onError(new ApiError(409, 'conflict', detail));
  });
  const { container, unmount } = await renderForm(<GrantModal orgName="Acme" options={[option]}
    draft={{ ...draft, mode: 'template', template: 'viewer', capabilities: [] }}
    effectiveScope={option.value} stage="grant" projects={[]} topologyReady topologyPending={false} topologyError={false}
    known={['mch_a']} principalName={(id) => id} onDraft={vi.fn()} onStage={vi.fn()} onDone={vi.fn()} projectContext={false} />);
  const confirm = [...container.querySelectorAll('button')].find((button) => /^(Grant|Apply)/.test(button.textContent ?? ''));
  if (confirm === undefined) throw new Error('No template confirmation.');
  await act(async () => confirm.click());
  await settleTask();
  expect(mocks.template).toHaveBeenCalledOnce();
  expect(container.textContent).toContain(text);
  expect(mocks.passkey).not.toHaveBeenCalled();
  await unmount();
});
