// @vitest-environment happy-dom
import { getIncidentOp, listIncidentItemsOp, openIncidentOp } from '@hikyo/operations';
import { act } from 'react';
import { MemoryRouter } from 'react-router';
import { afterEach, expect, it, vi } from 'vitest';

import type { Incident, IncidentItem } from '../api/incidents.ts';
import { renderForm, settleTask, typeInto } from '../testkit/renderForm.tsx';
import { Incidents } from './Incidents.tsx';

// These pages render without an auth provider: no OIDC session.
vi.mock('../api/account.ts', async (importActual) => ({
  ...(await importActual<typeof import('../api/account.ts')>()), useSessionOIDCProvider: () => null,
}));

const mocks = vi.hoisted(() => ({ parsed: vi.fn() }));
vi.mock('../api/client.ts', async (importActual) => ({
  ...(await importActual<typeof import('../api/client.ts')>()), parsed: mocks.parsed,
}));
afterEach(() => vi.clearAllMocks());

function item(id: string, outcome: IncidentItem['outcome']): IncidentItem {
  return { id, owner_function: 'session.revoke', object_kind: 'session', object_id: `obj_${id}`, outcome, refused: false, attestable: false, updated_at: '2026-11-23T09:00:00Z' };
}

function incident(pending: number, done: number): Incident {
  return {
    id: 'inc_1', scope_kind: 'account', scope_id: 'usr_1', status: 'open', opened_by: 'usr_1', opened_at: '2026-11-23T09:00:00Z',
    counts: { pending, refused: 0, unknown: 0, blocked: 0, done, attested: 0, out_of_scope: 0 },
  };
}

function resumeButton(root: HTMLElement): HTMLButtonElement {
  const found = [...root.querySelectorAll('button')].find((candidate) => candidate.textContent?.trim() === 'Resume open items');
  if (found === undefined) throw new Error('no resume button');
  return found;
}

// Opening the scope of the incident on screen enumerates it again and returns the same
// incident with any objects it missed added. The ledger must show them.
it('refreshes the displayed ledger when opening its scope again adds items', async () => {
  let current = incident(0, 1);
  let items = [item('itm_a', 'done')];
  mocks.parsed.mockImplementation(async (operation: object) => {
    if (operation === getIncidentOp) return current;
    if (operation === listIncidentItemsOp) return { items };
    if (operation === openIncidentOp) {
      current = incident(1, 1);
      items = [item('itm_a', 'done'), item('itm_b', 'pending')];
      return current;
    }
    throw new Error('unexpected operation');
  });
  const view = await renderForm(<MemoryRouter initialEntries={['/?incident=inc_1']}><Incidents /></MemoryRouter>);
  try {
    await settleTask();
    expect(resumeButton(view.container).disabled).toBe(true);

    const principal = view.container.querySelector<HTMLInputElement>('#incident-open input');
    if (principal === null) throw new Error('principal input missing');
    await act(async () => typeInto(principal, 'usr_1'));
    const form = view.container.querySelector<HTMLFormElement>('#incident-open form');
    if (form === null) throw new Error('open form missing');
    await act(async () => form.requestSubmit());
    await settleTask();

    expect(view.container.textContent).toContain('obj_itm_b');
    expect(resumeButton(view.container).disabled).toBe(false);
  } finally { await view.unmount(); }
});
